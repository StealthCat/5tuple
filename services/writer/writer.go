package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"strings"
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
	// quietStart is how long the writer discards everything once the grant service has
	// first permitted storage. What waited in the socket or the collector goes with it, and
	// so does every row that a deletion from before this opt-in could still hit.
	quietStart = time.Minute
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

	DroppedAtStart   uint64 `json:"dropped_at_start"`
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
	ask    authority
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
	quiet time.Duration // see quietStart
	// opens is when rows are first accepted, by the monotonic clock. 0 means not yet known.
	opens atomic.Int64
	// bound is the one grant that this process writes for. Under another one it ends, and
	// its queue with it.
	bound atomic.Pointer[string]
	// terms is the policy of that grant. The record does not contain the limits.
	terms atomic.Pointer[policy]
	// found is the newest maintenance run at the first permission, in Unix milliseconds, also
	// if it lies in the future. If the clock was set back, it can be from before the opt-in and
	// later than it. So rows are accepted only after one that is later than this.
	found atomic.Pointer[int64]
	// lastRun is when maintenance last completed, as far as known, by the monotonic clock.
	lastRun atomic.Int64
	// seen is that run, by the database's clock, or 0 while waiting for the first one.
	seen   int64
	seenMu sync.Mutex

	mu    sync.Mutex
	stats metrics
}

// detailRecord is the local proof that detail has not been withdrawn.
type detailRecord interface {
	permits() (record, error)
	authorize(policy) error
}

func newWriter(db *client, d detailRecord, ask authority) (*writer, error) {
	schema, err := compileSchema()
	if err != nil {
		return nil, err
	}
	start := time.Now()
	return &writer{db: db, record: d, ask: ask, schema: schema, now: time.Now, mono: func() time.Duration { return time.Since(start) }, batchSize: 5000, batchWait: time.Second, queueAge: time.Minute,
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
	if opens := time.Duration(w.opens.Load()); w.quiet > 0 && (opens == 0 || mono < opens) {
		w.count(func(m *metrics) { m.DroppedAtStart++ })
		return queued{}, false
	}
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
	r, err := w.record.permits()
	if err != nil {
		return policy{}, err
	}
	if g := r.generation(); !w.bound.CompareAndSwap(nil, &g) && *w.bound.Load() != g {
		return policy{}, fmt.Errorf("%w: storage was turned off and on again", errDisabled)
	}
	p, err := loadPolicy(ctx, w.db)
	if err != nil {
		return p, err
	}
	if !p.on() {
		return p, errDisabled
	}
	type run struct {
		At     int64 `json:"at"`
		Newest int64 `json:"newest"`
	}
	after := int64(-1)
	if w.found.Load() != nil {
		after = *w.found.Load()
	}
	rows, err := query[run](ctx, w.db, `SELECT toUnixTimestamp64Milli(max(completed_at)) AS newest,
		toUnixTimestamp64Milli(maxIf(completed_at, completed_at <= fromUnixTimestamp64Milli({latest:Int64}, 'UTC')
			AND completed_at >= fromUnixTimestamp64Milli({changed:Int64}, 'UTC')
			AND toUnixTimestamp64Milli(completed_at) > {after:Int64})) AS at FROM flowwatch.maintenance`,
		// A run in the future proves nothing, and neither does one from before this opt-in.
		params{"latest": w.now().Add(time.Minute).UnixMilli(), "changed": p.Changed, "after": after})
	if err != nil {
		return p, err
	}
	if len(rows) != 1 {
		return p, errors.New("unexpected reply from ClickHouse")
	}
	first := w.quiet > 0 && w.found.CompareAndSwap(nil, &rows[0].Newest)
	if err := w.record.authorize(p); err != nil { // read again, after waiting for the database
		return p, err
	}
	if !w.terms.CompareAndSwap(nil, &p) && !w.terms.Load().same(p) {
		return p, fmt.Errorf("%w: the limits were changed while storage was on", errDisabled)
	}
	if first {
		return p, w.sees(0) // whatever it found only sets the mark for the next one
	}
	return p, w.sees(rows[0].At)
}

// store asks the grant service whether this process may store right now. Each answer is
// good for one insert.
func (w *writer) store(ctx context.Context) error {
	g := w.bound.Load()
	if g == nil || w.ask == nil {
		return errNotGranted
	}
	return w.ask(ctx, askStore, *g)
}

// sees takes the latest run that counts, or 0. Until the first one, the writer waits for as
// long as its checks succeed. From then on, a run only gets older, however often it is read
// and also if the wall clock is set back.
func (w *writer) sees(run int64) error {
	w.seenMu.Lock()
	defer w.seenMu.Unlock()
	now := w.mono()
	if run == 0 && w.seen == 0 && w.quiet > 0 {
		w.lastRun.Store(int64(now)) // see watch: the time since the last check that succeeded
		return errNoRun
	}
	at := int64(now - max(0, w.now().Sub(time.UnixMilli(run))))
	if run > w.seen {
		w.seen = run
		w.lastRun.Store(at)
	} else if run > 0 {
		w.lastRun.Store(min(at, w.lastRun.Load()))
	}
	if run == 0 || now-time.Duration(w.lastRun.Load()) > maintenanceLimit {
		return errors.Join(errDisabled, errors.New("maintenance has not run in the last 5 minutes, so expiry is not enforced"))
	}
	return nil
}

// errNoRun is normal for some seconds after every start.
var errNoRun = errors.New("waiting until maintenance has finished another run")

// begin checks everything, and starts the time in which rows are still discarded.
func (w *writer) begin(ctx context.Context) error {
	if _, err := w.permitted(ctx); err != nil {
		return err
	}
	if w.opens.Load() > 0 || w.quiet == 0 {
		return nil
	}
	if err := w.store(ctx); err != nil {
		return err
	}
	w.opens.Store(int64(w.mono() + w.quiet))
	return nil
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
		err := w.begin(attempt)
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
			m.RejectedFuture - m.RejectedBeforeEnable - m.RejectedReceiptFuture - m.RejectedReceiptOld - m.Unconfirmed - m.DroppedAtStart - m.DroppedQueueFull - m.DroppedTooOld - m.DroppedRefused - m.DroppedDisabled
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
			var sure bool
			if sure, err = w.insert(attempt, p, batch); err != nil && !sure {
				for i := range batch {
					batch[i].maybeStored = true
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

// insert sends the batch once. If it fails, sure says that nothing was stored.
func (w *writer) insert(ctx context.Context, p policy, batch []queued) (sure bool, err error) {
	sql, first := conditional(batch), true
	db := w.db.as(insertID).with("max_query_size", fmt.Sprint(len(sql)+1000))
	err = whenFree(ctx, func() error {
		sure = true // until it is really sent
		if !first {
			if now, err := w.permitted(ctx); err != nil {
				return err
			} else if !now.same(p) {
				return errDisabled
			}
		}
		first = false
		return w.store(ctx)
	}, func() error {
		n, err := db.insert(ctx, sql, p.bind(params{}))
		sure = busy(err) || surelyNotStored(err, hours(batch))
		if err == nil && n != uint64(len(batch)) {
			sure, err = n == 0, errors.New("the policy changed before the rows were stored")
		}
		return err
	})
	if busy(err) { // may be sent again later, unlike other refusals
		err = errors.New("another insert is still running")
	}
	return sure, err
}

// columns are those of flowwatch.incoming, with the same order and types.
var columns = strings.Split(`exporter_id UUID;
	session_id UUID;
	observation_domain UInt32;
	export_at DateTime('UTC');
	sequence UInt32;
	set_index UInt16;
	record_index UInt16;
	template_id UInt16;
	template_revision UInt32;
	received_at DateTime64(9, 'UTC');
	observed_at DateTime64(3, 'UTC');
	observed_from Enum8('end' = 1, 'start' = 2, 'export' = 3);
	hour DateTime('UTC');
	start_utc Nullable(DateTime64(3, 'UTC'));
	end_utc Nullable(DateTime64(3, 'UTC'));
	family Nullable(UInt8);
	src_addr Nullable(IPv6);
	dst_addr Nullable(IPv6);
	src_port Nullable(UInt16);
	dst_port Nullable(UInt16);
	protocol Nullable(UInt8);
	ingress_interface Nullable(UInt32);
	egress_interface Nullable(UInt32);
	ingress_vlan Nullable(UInt16);
	egress_vlan Nullable(UInt16);
	bytes_delta Nullable(UInt64);
	packets_delta Nullable(UInt64);
	bytes_total Nullable(UInt64);
	packets_total Nullable(UInt64);
	direction Enum8('absent' = 0, 'ingress' = 1, 'egress' = 2, 'unknown' = 3, 'unsupported' = 4);
	nat_evidence Enum8('absent' = 0, 'post_translation_fields' = 1, 'unknown' = 3, 'unsupported' = 4);
	sampling Enum8('absent' = 0, 'record' = 1, 'options' = 2, 'unknown' = 3, 'unsupported' = 4);
	sampling_legacy_interval Nullable(UInt32);
	sampling_legacy_algorithm Nullable(UInt8);
	sampling_selector_algorithm Nullable(UInt16);
	sampling_packet_interval Nullable(UInt32);
	sampling_packet_space Nullable(UInt32);
	unknown_fields Array(LowCardinality(String));
	unsupported_fields Array(LowCardinality(String));
	content_hash UInt64;
	ingest_order UInt64;
	expires_at DateTime('UTC')`, ";\n\t")

// escape is for texts inside quotes in SQL.
var escape = strings.NewReplacer(`\`, `\\`, `'`, `\'`)

func literal(b *strings.Builder, name, kind string, v any) {
	number := strings.Contains(kind, "UInt")
	switch v := v.(type) {
	case nil:
		b.WriteString("NULL")
	case []string:
		b.WriteByte('[')
		for i, s := range v {
			if i > 0 {
				b.WriteByte(',')
			}
			b.WriteString("'" + escape.Replace(s) + "'")
		}
		b.WriteByte(']')
	default:
		if s := fmt.Sprint(v); number {
			b.WriteString(s)
		} else {
			b.WriteString("'" + escape.Replace(s) + "'")
		}
	}
}

// conditional is an insert that stores either the whole batch or, if the policy is not the
// given one any more, nothing. A plain INSERT with rows cannot have a condition, and
// input() needs a right that the writer does not have.
func conditional(batch []queued) string {
	var b strings.Builder
	var names, picks []string
	b.WriteByte('[')
	for i, q := range batch {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteByte('(')
		for j, c := range columns {
			name, kind, _ := strings.Cut(c, " ")
			if i == 0 {
				names, picks = append(names, name), append(picks, fmt.Sprintf("r.%d", j+1))
			}
			if j > 0 {
				b.WriteByte(',')
			}
			literal(&b, name, kind, q.row[name])
		}
		b.WriteByte(')')
	}
	b.WriteByte(']')
	return "INSERT INTO flowwatch.incoming (" + strings.Join(names, ", ") + ") SELECT " + strings.Join(picks, ", ") +
		" FROM (SELECT arrayJoin(CAST('" + escape.Replace(b.String()) + "' AS Array(Tuple(" + strings.Join(columns, ", ") + ")))) AS r) WHERE " + unchanged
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
