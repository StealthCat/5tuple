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
	// Between these two, record which exports the hour contains. The writer checks
	// that record before every try, so after closeWait no try can have missed it.
	closeMargin = 8 * time.Minute
	closeWait   = 2 * time.Minute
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
	// Exported before a deleted hour ended, so it may repeat a deleted event.
	RejectedUndecidable uint64 `json:"rejected_possible_replay_of_deleted"`

	DroppedQueueFull uint64 `json:"dropped_queue_full"`
	DroppedTooOld    uint64 `json:"dropped_too_long_in_queue"`
	DroppedRefused   uint64 `json:"dropped_refused_by_database"`
	DroppedDisabled  uint64 `json:"dropped_disabled_or_stopped"`

	Batches uint64 `json:"batches"`
	Retries uint64 `json:"retries"`
}

type queued struct {
	event
	at time.Time // when it entered the queue
}

type writer struct {
	db     *client
	schema *jsonschema.Schema
	now    func() time.Time

	batchSize int
	batchWait time.Duration
	queueAge  time.Duration // events are dropped after waiting this long
	timeout   time.Duration // per request
	backoff   time.Duration // first retry delay
	block     bool          // wait for room instead of dropping, for offline files

	queue chan queued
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
		timeout: 10 * time.Second, backoff: 250 * time.Millisecond, queue: make(chan queued, 50000), stop: make(chan struct{})}, nil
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
	defer close(w.queue)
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
		case w.block:
			select {
			case w.queue <- queued{e, w.now()}:
			case <-ctx.Done():
				w.count(func(m *metrics) { m.DroppedDisabled++ })
			}
		default:
			select {
			case w.queue <- queued{e, w.now()}:
			default:
				w.count(func(m *metrics) { m.DroppedQueueFull++ })
			}
		}
		if err != nil && err != io.EOF {
			return errors.New("cannot read input")
		}
	}
	return nil
}

var errDisabled = errors.New("detailed storage is disabled")

// rules decide which events may be stored.
type rules struct {
	policy
	closedUntil time.Time // see flowwatch.closed
}

// permitted returns the current rules, or an error if writing must stop. A database that
// cannot be reached is a different error and may be retried.
func (w *writer) permitted(ctx context.Context) (rules, error) {
	ctx, cancel := context.WithTimeout(ctx, w.timeout)
	defer cancel()
	var p rules
	var err error
	if p.policy, err = loadPolicy(ctx, w.db); err != nil {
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
	type closed struct {
		Until int64 `json:"until"`
	}
	until, err := query[closed](ctx, w.db, "SELECT toInt64(toUnixTimestamp(max(exported_until))) AS until FROM flowwatch.closed", nil)
	if err != nil {
		return p, err
	}
	if len(until) != 1 {
		return p, errors.New("unexpected reply from ClickHouse")
	}
	p.closedUntil = time.Unix(until[0].Until, 0)
	return p, nil
}

// run writes batches until the queue is closed or stopped, and empty. If storage is or becomes
// disabled it discards the queue and returns an error.
func (w *writer) run(ctx context.Context) error {
	for open := true; open; {
		var batch []queued
		timer := time.NewTimer(w.batchWait)
	fill:
		for len(batch) < w.batchSize {
			select {
			case q, ok := <-w.queue:
				if !ok {
					open = false
					break fill
				}
				batch = append(batch, q)
			case <-timer.C:
				break fill
			case <-w.stop:
				select {
				case q, ok := <-w.queue:
					if ok {
						batch = append(batch, q)
						continue
					}
				default:
				}
				open = false
				break fill
			}
		}
		timer.Stop()
		if len(batch) == 0 {
			continue
		}
		if err := w.deliver(ctx, batch); err != nil {
			return err
		}
	}
	return nil
}

// settle counts everything not otherwise accounted for as dropped. Call it once,
// after run has returned.
func (w *writer) settle() {
	w.count(func(m *metrics) {
		m.DroppedDisabled += m.Received - m.Written - m.Capabilities - m.RejectedInvalid - m.RejectedExpired -
			m.RejectedFuture - m.RejectedBeforeEnable - m.RejectedUndecidable - m.DroppedQueueFull - m.DroppedTooOld - m.DroppedRefused - m.DroppedDisabled
	})
}

// deliver retries one batch until it is stored, refused or too old. A retry sends
// identical rows, which the database collapses if an earlier try did succeed.
func (w *writer) deliver(ctx context.Context, batch []queued) error {
	rows := make([][]byte, len(batch)) // encoded once, so that retries are identical
	delay := w.backoff
	for {
		p, err := w.permitted(ctx)
		if errors.Is(err, errDisabled) {
			w.count(func(m *metrics) { m.DroppedDisabled += uint64(len(batch)) })
			return err
		}
		if batch, rows = w.expire(batch, rows); len(batch) == 0 {
			return nil
		}
		if err == nil {
			if batch, rows = w.admit(p, batch, rows); len(batch) == 0 {
				return nil
			}
			attempt, cancel := context.WithTimeout(ctx, w.timeout)
			_, err = w.db.do(attempt, "INSERT INTO flowwatch.events FORMAT JSONEachRow", nil, bytes.Join(rows, nil))
			cancel()
			if err == nil {
				w.count(func(m *metrics) { m.Batches++; m.Written += uint64(len(batch)) })
				return nil
			}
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
		select {
		case <-time.After(delay/2 + rand.N(delay/2+1)):
		case <-ctx.Done():
		}
		delay = min(2*delay, 10*time.Second)
	}
}

// expire drops events that have waited too long.
func (w *writer) expire(batch []queued, rows [][]byte) ([]queued, [][]byte) {
	n, now := 0, w.now()
	for i, q := range batch {
		if now.Sub(q.at) > w.queueAge {
			w.count(func(m *metrics) { m.DroppedTooOld++ })
			continue
		}
		batch[n], rows[n] = q, rows[i]
		n++
	}
	return batch[:n], rows[:n]
}

// admit applies the retention policy and encodes the rows that pass.
func (w *writer) admit(p rules, batch []queued, rows [][]byte) ([]queued, [][]byte) {
	n, now := 0, w.now()
	for i, q := range batch {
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
		case !q.exported.After(p.closedUntil):
			w.count(func(m *metrics) { m.RejectedUndecidable++ })
			continue
		}
		if rows[i] == nil {
			w.order = max(w.order+1, uint64(now.UnixNano()))
			q.row["ingest_order"], q.row["expires_at"] = w.order, dateTime(expires)
			b, err := json.Marshal(q.row)
			if err != nil {
				w.count(func(m *metrics) { m.RejectedInvalid++ })
				continue
			}
			rows[i] = append(b, '\n')
		}
		batch[n], rows[n] = q, rows[i]
		n++
	}
	return batch[:n], rows[:n]
}
