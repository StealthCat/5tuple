package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

const (
	maxLine = 64 << 10 // flow v1 limit, including the line ending
	maxSkew = 5 * time.Minute
	// sealMargin is how long before expiry an hour is deleted. It leaves time to
	// remove the files.
	sealMargin = 5 * time.Minute
	// Refuse events earlier than that, so that they still get rolled up.
	acceptMargin = 2 * sealMargin
	// The writer stops if expiry has not been enforced for this long.
	maintenanceLimit = 5 * time.Minute
)

// metrics are totals since start. Received always equals the sum of the others,
// apart from Retries and Batches, once the writer has stopped.
type metrics struct {
	Received     uint64 `json:"received"`
	Written      uint64 `json:"written"`
	Capabilities uint64 `json:"capabilities_skipped"`

	RejectedInvalid      uint64 `json:"rejected_invalid"`
	RejectedExpired      uint64 `json:"rejected_expired"`
	RejectedFuture       uint64 `json:"rejected_future"`
	RejectedBeforeEnable uint64 `json:"rejected_before_enable"`

	DroppedQueueFull uint64 `json:"dropped_queue_full"`
	DroppedTooOld    uint64 `json:"dropped_too_long_in_queue"`
	DroppedRefused   uint64 `json:"dropped_refused_by_database"`
	DroppedDisabled  uint64 `json:"dropped_disabled_or_stopped"`

	Batches uint64 `json:"batches"`
	Retries uint64 `json:"retries"`
}

type queued struct {
	event
	deadline time.Time // when it must have left memory
}

type writer struct {
	db     *client
	schema *jsonschema.Schema
	now    func() time.Time

	batchSize int
	batchWait time.Duration
	queueAge  time.Duration // time in memory since the collector received the record
	timeout   time.Duration // per request
	backoff   time.Duration // first retry delay
	block     bool          // wait for room instead of dropping, for offline files

	queue *queue
	stop  chan struct{} // closed to finish what is queued and return
	order uint64

	mu    sync.Mutex
	stats metrics
}

func newWriter(db *client) (*writer, error) {
	schema, err := compileSchema()
	if err != nil {
		return nil, err
	}
	return &writer{db: db, schema: schema, now: time.Now, batchSize: 5000, batchWait: time.Second, queueAge: time.Minute,
		timeout: 10 * time.Second, backoff: 250 * time.Millisecond, queue: newQueue(50000), stop: make(chan struct{})}, nil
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
	b := bufio.NewReaderSize(r, maxLine)
	for ctx.Err() == nil {
		line, err := b.ReadSlice('\n')
		if len(line) == 0 && err == io.EOF {
			return nil
		}
		long := false
		for errors.Is(err, bufio.ErrBufferFull) { // skip the rest of an oversized line
			long = true
			line, err = b.ReadSlice('\n')
		}
		w.count(func(m *metrics) { m.Received++ })
		var e event
		parsed := errInvalid
		if !long {
			e, parsed = parseEvent(w.schema, line)
		}
		switch {
		case errors.Is(parsed, errCapabilities):
			w.count(func(m *metrics) { m.Capabilities++ })
		case parsed != nil:
			w.count(func(m *metrics) { m.RejectedInvalid++ })
		default:
			w.enqueue(ctx, e)
		}
		if err != nil && err != io.EOF {
			return errors.New("cannot read input")
		}
	}
	return nil
}

// enqueue adds an event with its deadline. The limit covers the collector's queue too,
// so it counts from the original receipt. A receipt time in the future gains nothing.
func (w *writer) enqueue(ctx context.Context, e event) {
	now := w.now()
	from := now
	if e.received.Before(now) {
		from = e.received
	}
	q := queued{e, from.Add(w.queueAge)}
	if !now.Before(q.deadline) {
		w.count(func(m *metrics) { m.DroppedTooOld++ })
		return
	}
	switch w.queue.put(ctx, q, w.block) {
	case errQueueFull:
		w.count(func(m *metrics) { m.DroppedQueueFull++ })
	case nil:
	default:
		w.count(func(m *metrics) { m.DroppedDisabled++ })
	}
}

var errDisabled = errors.New("detailed storage is disabled")

// permitted returns the policy, or an error if writing must stop. A database that
// cannot be reached is a different error and may be retried.
func (w *writer) permitted(ctx context.Context) (policy, error) {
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
	return p, nil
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
				n := w.queue.expire(w.now())
				w.count(func(m *metrics) { m.DroppedTooOld += uint64(n) })
			case <-sweeping.Done():
				return
			}
		}
	}()
	for {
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
}

// settle counts everything not otherwise accounted for as dropped. Call it once,
// after run has returned.
func (w *writer) settle() {
	w.count(func(m *metrics) {
		m.DroppedDisabled += m.Received - m.Written - m.Capabilities - m.RejectedInvalid - m.RejectedExpired -
			m.RejectedFuture - m.RejectedBeforeEnable - m.DroppedQueueFull - m.DroppedTooOld - m.DroppedRefused - m.DroppedDisabled
	})
}

// deliver retries one batch until it is stored, refused or too old. Neither a wait nor
// a request outlasts the first deadline in the batch. An event whose request was cut
// off may still have been stored. That is harmless: maintenance ignores repeats.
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
			w.count(func(m *metrics) { m.DroppedDisabled += uint64(len(batch)) })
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
			}
		}
		cancel()
		if err == nil {
			w.count(func(m *metrics) { m.Batches++; m.Written += uint64(len(batch)) })
			return nil
		}
		if ctx.Err() != nil {
			w.count(func(m *metrics) { m.DroppedDisabled += uint64(len(batch)) })
			return ctx.Err()
		}
		if !retryable(err) {
			w.count(func(m *metrics) { m.DroppedRefused += uint64(len(batch)) })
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
		if q.deadline.Before(first) {
			first = q.deadline
		}
	}
	return first.Sub(w.now())
}

// expire drops events that have reached their deadline.
func (w *writer) expire(batch []queued) []queued {
	kept := keepFresh(batch, w.now())
	w.count(func(m *metrics) { m.DroppedTooOld += uint64(len(batch) - len(kept)) })
	return kept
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
	kept, now := batch[:0], w.now()
	for _, q := range batch {
		expires := p.deadline(events, q.hour())
		switch {
		case q.observed.After(now.Add(maxSkew)), q.exported.After(now.Add(maxSkew)):
			w.count(func(m *metrics) { m.RejectedFuture++ })
			continue
		case !now.Before(expires.Add(-acceptMargin)):
			w.count(func(m *metrics) { m.RejectedExpired++ })
			continue
		case q.observed.Before(p.since()), q.exported.Before(p.since().Truncate(time.Second)):
			w.count(func(m *metrics) { m.RejectedBeforeEnable++ })
			continue
		}
		if q.row["ingest_order"] == nil { // the same on every retry
			w.order = max(w.order+1, uint64(now.UnixNano()))
			q.row["ingest_order"] = w.order
		}
		q.row["expires_at"] = dateTime(expires)
		kept = append(kept, q)
	}
	return kept
}
