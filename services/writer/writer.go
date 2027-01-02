package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math/rand/v2"
	"sync"
	"sync/atomic"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

const (
	maxLine = 64 << 10        // flow v1 limit, including the line ending
	maxSkew = 5 * time.Minute // of the exporter
	// The collector runs on the same host, so its clock should be the same.
	maxReceiptSkew = time.Second
	// sealMargin is how long before expiry an hour is deleted. It leaves time to
	// remove the files.
	sealMargin = 5 * time.Minute
	// Refuse events earlier than that, so that they still get rolled up.
	acceptMargin = 2 * sealMargin
	// The writer stops if expiry has not been enforced for this long.
	maintenanceLimit = 5 * time.Minute
)

// metrics are totals since start. Received always equals the sum of the others,
// down to Unconfirmed, once the writer has stopped.
type metrics struct {
	Received     uint64 `json:"received"`
	Written      uint64 `json:"written"`
	Capabilities uint64 `json:"capabilities_skipped"`

	RejectedInvalid      uint64 `json:"rejected_invalid"`
	RejectedExpired      uint64 `json:"rejected_expired"`
	RejectedFuture       uint64 `json:"rejected_future"`
	RejectedBeforeEnable uint64 `json:"rejected_before_enable"`
	// Judged by the collector's receipt time on arrival.
	RejectedReceiptFuture uint64 `json:"rejected_receipt_in_future"`
	RejectedReceiptOld    uint64 `json:"rejected_receipt_too_old"`

	DroppedQueueFull uint64 `json:"dropped_queue_full"`
	DroppedTooOld    uint64 `json:"dropped_too_long_in_queue"`
	DroppedRefused   uint64 `json:"dropped_refused_by_database"`
	DroppedDisabled  uint64 `json:"dropped_disabled_or_stopped"`

	// Sent at least once without a definite answer, and never confirmed. These may or
	// may not be stored. The dropped and rejected events above certainly are not.
	Unconfirmed uint64 `json:"unconfirmed"`

	// Connections were read, and refused ones were not. Unfinished rows ended without
	// their line ending. They are not in Received.
	Connections uint64 `json:"connections"`
	Refused     uint64 `json:"refused_connections"`
	Unfinished  uint64 `json:"unfinished_rows"`

	Batches uint64 `json:"batches"`
	Retries uint64 `json:"retries"`
}

type queued struct {
	event
	arrived  time.Time     // by the host's clock
	since    time.Duration // the same moment by the monotonic clock
	deadline time.Duration // when it must have left memory, by the monotonic clock
	// maybeStored is set once a try ended without a definite answer.
	maybeStored bool
}

// clock returns the host's time, but never an earlier one than its arrival time plus
// the time that has really passed. Setting the clock back extends nothing.
func (q queued) clock(now time.Time, mono time.Duration) time.Time {
	if least := q.arrived.Add(mono - q.since); least.After(now) {
		return least
	}
	return now
}

type writer struct {
	db     *client
	record detailRecord
	schema *jsonschema.Schema
	now    func() time.Time     // may be set back or forward at any time
	mono   func() time.Duration // only ever moves forward

	batchSize int
	batchWait time.Duration
	queueAge  time.Duration // time in memory since the collector received the record
	timeout   time.Duration // per request
	backoff   time.Duration // first retry delay
	block     bool          // wait for room instead of dropping

	rowWait    time.Duration // for the rest of an unfinished row
	liveWait   time.Duration // for a second open connection
	drainWait  time.Duration // for closed connections on a normal stop
	checkEvery time.Duration // for the policy, also without traffic

	queue *queue
	stop  chan struct{} // closed to finish what is queued and return
	order uint64
	// lastRun is when maintenance last completed, as far as known, by the monotonic clock.
	lastRun atomic.Int64

	mu    sync.Mutex
	stats metrics
}

// detailRecord is the local proof that detail has not been withdrawn.
type detailRecord interface {
	permits() (record, error)
	authorize(policy) error
}

func newWriter(db *client, d detailRecord) (*writer, error) {
	schema, err := compileSchema()
	if err != nil {
		return nil, err
	}
	start := time.Now()
	return &writer{db: db, record: d, schema: schema, now: time.Now, mono: func() time.Duration { return time.Since(start) }, batchSize: 5000, batchWait: time.Second, queueAge: time.Minute,
		timeout: 10 * time.Second, backoff: 250 * time.Millisecond, rowWait: 5 * time.Second, liveWait: liveWait, drainWait: drainWait, checkEvery: 3 * time.Second, queue: newQueue(50000), stop: make(chan struct{})}, nil
}

func (w *writer) count(update func(*metrics)) {
	w.mu.Lock()
	update(&w.stats)
	w.mu.Unlock()
}

func (w *writer) metrics() metrics {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.stats
}

// read fills the queue until the input ends or ctx is cancelled.
func (w *writer) read(ctx context.Context, r io.Reader) error {
	defer w.queue.close()
	return w.readRows(ctx, r, nil)
}

// arrive gives an event its deadline. The limit covers the collector's queue too, so it
// counts from the original receipt. The time left is worked out once, here, and from
// then on measured by the monotonic clock.
func (w *writer) arrive(e event) (queued, bool) {
	now, mono := w.now(), w.mono()
	age := max(now.Sub(e.received), 0) // a receipt slightly in the future gains nothing
	switch {
	case e.received.After(now.Add(maxReceiptSkew)):
		w.count(func(m *metrics) { m.RejectedReceiptFuture++ })
		return queued{}, false
	case age >= w.queueAge:
		w.count(func(m *metrics) { m.RejectedReceiptOld++ })
		return queued{}, false
	}
	return queued{event: e, arrived: now, since: mono, deadline: mono + w.queueAge - age}, true
}

// enqueue adds events to the queue. With block it waits for room, but for no event
// beyond its deadline, whatever its place.
func (w *writer) enqueue(ctx context.Context, events []queued) {
	for len(events) > 0 {
		wait := time.Duration(0)
		if w.block {
			wait = w.untilDeadline(events)
		}
		switch err := w.queue.put(ctx, events[0], wait); {
		case err == nil:
		case ctx.Err() != nil:
			w.count(func(m *metrics) { m.DroppedDisabled += uint64(len(events)) })
			return
		case w.block:
			events = w.expire(events)
			continue
		default:
			w.count(func(m *metrics) { m.DroppedQueueFull++ })
		}
		events[0] = queued{}
		events = events[1:]
	}
}

var errDisabled = errors.New("detailed storage is disabled")

// permitted returns the policy, or an error if writing must stop. A database that
// cannot be reached is a different error and may be retried.
// The local record is asked first, so a withdrawal ends writing also without the database.
func (w *writer) permitted(ctx context.Context) (policy, error) {
	if _, err := w.record.permits(); err != nil {
		return policy{}, err
	}
	p, err := loadPolicy(ctx, w.db)
	if err != nil {
		return p, err
	}
	if !p.Enabled || p.check() != nil {
		return p, errDisabled
	}
	type run struct {
		At int64 `json:"at"`
	}
	rows, err := query[run](ctx, w.db, `SELECT toUnixTimestamp64Milli(max(completed_at)) AS at
		FROM flowwatch.maintenance WHERE completed_at <= fromUnixTimestamp64Milli({latest:Int64}, 'UTC')`,
		params{"latest": w.now().Add(time.Minute).UnixMilli()}) // a run in the future proves nothing
	if err != nil {
		return p, err
	}
	if len(rows) != 1 || w.now().Sub(time.UnixMilli(rows[0].At)) > maintenanceLimit {
		return p, errors.Join(errDisabled, errors.New("maintenance has not run in the last 5 minutes, so expiry is not enforced"))
	}
	w.lastRun.Store(int64(w.mono() - w.now().Sub(time.UnixMilli(rows[0].At))))
	return p, w.record.authorize(p) // read again, after waiting for the database
}

// watch checks the policy without waiting for events, and returns an error once writing
// must stop. If the database cannot be asked, that is when maintenance would be overdue.
func (w *writer) watch(ctx context.Context) error {
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(w.checkEvery):
		}
		attempt, cancel := context.WithTimeout(ctx, w.checkEvery)
		_, err := w.permitted(attempt)
		cancel()
		if errors.Is(err, errDisabled) {
			return err
		}
		if err != nil && ctx.Err() == nil && w.mono()-time.Duration(w.lastRun.Load()) > maintenanceLimit {
			return errors.Join(errDisabled, errors.New("the database has not confirmed maintenance in the last 5 minutes"))
		}
	}
}

// pump runs source, which fills the queue, and writes until source ends, ctx is
// cancelled or storage ends. It returns after source has.
func (w *writer) pump(ctx context.Context, source func(context.Context) error) error {
	reading, stopReading := context.WithCancelCause(ctx)
	defer stopReading(errCut)
	sending, stopSending := context.WithCancel(context.WithoutCancel(ctx))
	defer stopSending()
	read, done, ended := make(chan error, 1), make(chan error, 1), make(chan error, 1)
	go func() { read <- source(reading) }()
	go func() { done <- w.run(sending) }()
	go func() { ended <- w.watch(sending) }()
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for {
		select {
		case err := <-ended: // only with an error, as sending goes on
			stopReading(errCut)
			stopSending()
			<-read
			<-done
			return err
		case err := <-done:
			stopReading(errCut)
			return errors.Join(err, <-read)
		case <-ctx.Done():
			// What is queued gets five seconds to be written.
			limit := time.AfterFunc(5*time.Second, stopSending)
			defer limit.Stop()
			<-read
			close(w.stop)
			<-done
			return nil
		case <-tick.C:
			report("writer", w.metrics())
		}
	}
}

// run writes batches until the queue is closed or stopped, and empty. If storage is or becomes
// disabled it discards the queue and returns an error.
func (w *writer) run(ctx context.Context) error {
	// Events also expire while an earlier batch is being retried.
	sweeping, cancel := context.WithCancel(ctx)
	swept := make(chan struct{})
	defer func() { cancel(); <-swept }()
	go func() {
		defer close(swept)
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for {
			select {
			case <-tick.C:
				n := w.queue.expire(w.mono()) // nothing in the queue was ever sent
				w.count(func(m *metrics) { m.DroppedTooOld += uint64(n) })
			case <-sweeping.Done():
				return
			}
		}
	}()
	for ctx.Err() == nil {
		batch, more := w.queue.take(w.batchSize, w.batchWait, w.stop)
		if len(batch) > 0 {
			if err := w.deliver(ctx, batch); err != nil {
				return err
			}
		}
		if !more {
			return nil
		}
	}
	return ctx.Err()
}

// settle counts everything not otherwise accounted for as dropped. Call it once,
// after run has returned.
func (w *writer) settle() {
	w.count(func(m *metrics) {
		m.DroppedDisabled += m.Received - m.Written - m.Capabilities - m.RejectedInvalid - m.RejectedExpired -
			m.RejectedFuture - m.RejectedBeforeEnable - m.RejectedReceiptFuture - m.RejectedReceiptOld - m.Unconfirmed - m.DroppedQueueFull - m.DroppedTooOld - m.DroppedRefused - m.DroppedDisabled
	})
}

// deliver retries one batch until it is stored, refused or too old. Neither a wait nor
// a request outlasts the first deadline in the batch. Trying again after a lost answer is
// harmless: maintenance ignores repeats.
func (w *writer) deliver(ctx context.Context, batch []queued) error {
	delay := w.backoff
	for {
		if batch = w.expire(batch); len(batch) == 0 {
			return nil
		}
		attempt, cancel := context.WithTimeout(ctx, min(w.timeout, w.untilDeadline(batch)))
		p, err := w.permitted(attempt)
		if errors.Is(err, errDisabled) {
			cancel()
			w.lose(batch, func(m *metrics) *uint64 { return &m.DroppedDisabled })
			return err
		}
		if err == nil {
			// The policy is new on every try, and so is the expiry stored with a row.
			// Checking the policy took time, so look at the deadlines again.
			if batch = w.admit(p, w.expire(batch)); len(batch) == 0 {
				cancel()
				return nil
			}
			var body []byte
			if body, err = encode(batch); err == nil {
				_, err = w.db.do(attempt, "INSERT INTO flowwatch.incoming FORMAT JSONEachRow", nil, body)
				if err != nil && !surelyNotStored(err, hours(batch)) {
					for i := range batch {
						batch[i].maybeStored = true
					}
				}
			}
		}
		cancel()
		if err == nil {
			w.count(func(m *metrics) { m.Batches++; m.Written += uint64(len(batch)) })
			return nil
		}
		if ctx.Err() != nil {
			w.lose(batch, func(m *metrics) *uint64 { return &m.DroppedDisabled })
			return ctx.Err()
		}
		if !retryable(err) {
			w.lose(batch, func(m *metrics) *uint64 { return &m.DroppedRefused })
			return err
		}
		w.count(func(m *metrics) { m.Retries++ })
		// Drop events when their time comes, not when the pause ends.
		for pause := delay/2 + rand.N(delay/2+1); pause > 0; {
			step := min(pause, max(w.untilDeadline(batch), time.Millisecond))
			select {
			case <-time.After(step):
			case <-ctx.Done():
			}
			pause -= step
			if batch = w.expire(batch); len(batch) == 0 || ctx.Err() != nil {
				break
			}
		}
		delay = min(2*delay, 10*time.Second)
	}
}

// untilDeadline is the time left for the batch as a whole.
func (w *writer) untilDeadline(batch []queued) time.Duration {
	first := batch[0].deadline
	for _, q := range batch {
		first = min(first, q.deadline)
	}
	return first - w.mono()
}

// expire drops events that have reached their deadline.
func (w *writer) expire(batch []queued) []queued {
	now, kept := w.mono(), batch[:0]
	for _, q := range batch {
		if now < q.deadline {
			kept = append(kept, q)
		} else {
			w.lose([]queued{q}, func(m *metrics) *uint64 { return &m.DroppedTooOld })
		}
	}
	clear(batch[len(kept):]) // release the events
	return kept
}

// lose gives events their final count: the given one, or unconfirmed if an earlier try
// may have stored them.
func (w *writer) lose(lost []queued, counter func(*metrics) *uint64) {
	w.count(func(m *metrics) {
		for _, q := range lost {
			if q.maybeStored {
				m.Unconfirmed++
			} else {
				*counter(m)++
			}
		}
	})
}

func hours(batch []queued) int {
	seen := map[time.Time]bool{}
	for _, q := range batch {
		seen[q.hour()] = true
	}
	return len(seen)
}

func encode(batch []queued) ([]byte, error) {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	for _, q := range batch {
		if err := e.Encode(q.row); err != nil {
			return nil, &dbError{} // cannot happen with validated rows; do not retry
		}
	}
	return b.Bytes(), nil
}

// admit applies the retention policy and completes the rows that pass.
func (w *writer) admit(p policy, batch []queued) []queued {
	kept, wall, mono := batch[:0], w.now(), w.mono()
	for _, q := range batch {
		now := q.clock(wall, mono)
		expires := p.deadline(events, q.hour())
		switch {
		case q.observed.After(now.Add(maxSkew)), q.exported.After(now.Add(maxSkew)):
			w.lose([]queued{q}, func(m *metrics) *uint64 { return &m.RejectedFuture })
			continue
		case !now.Before(expires.Add(-acceptMargin)):
			w.lose([]queued{q}, func(m *metrics) *uint64 { return &m.RejectedExpired })
			continue
		case q.received.Before(p.since()), q.observed.Before(p.since()), q.exported.Before(p.since().Truncate(time.Second)):
			w.lose([]queued{q}, func(m *metrics) *uint64 { return &m.RejectedBeforeEnable })
			continue
		}
		if q.row["ingest_order"] == nil { // the same on every retry
			w.order = max(w.order+1, uint64(wall.UnixNano()))
			q.row["ingest_order"] = w.order
		}
		q.row["expires_at"] = dateTime(expires)
		kept = append(kept, q)
	}
	clear(batch[len(kept):]) // release the events
	return kept
}
