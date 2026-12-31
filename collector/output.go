package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"sync/atomic"
	"time"
)

const (
	maxQueue      = 8192 // rows, under 16 MB
	maxBatch      = 256
	queueLifetime = 50 * time.Second // the policy limit is 60
	maxFuture     = 5 * time.Minute  // tolerated clock skew

	sinkTimeout = 2 * time.Second // for one connection attempt or batch
	drainTime   = 2 * time.Second // on shutdown
	minBackoff  = 100 * time.Millisecond
	maxBackoff  = 5 * time.Second
)

// flowOutput sends flow v1 rows to a private sink. The collector only ever
// appends to the bounded queue, a separate goroutine does everything that can
// block. Rows stay in memory until the sink confirms them or they expire.
type flowOutput struct {
	exporter  string
	retention time.Duration
	dial      func() (net.Conn, error)

	mu    sync.Mutex
	queue []*row
	wake  chan struct{}
	stop  chan struct{}
	done  chan struct{}

	queued, sent, attempts        atomic.Uint64
	queueFull, expired, discarded atomic.Uint64
	withheld, outdated, unmapped  atomic.Uint64
	lostSnapshots                 atomic.Uint64
}

var exporterID = regexp.MustCompile(`^[0-9a-f]{32}$`)

// flowOutputFromEnv returns nil unless both switches are on and everything
// they depend on is valid. Errors never repeat a configured value.
func flowOutputFromEnv() (*flowOutput, error) {
	on := 0
	for _, key := range []string{"FLOWWATCH_FLOW_OUTPUT", "FLOWWATCH_DETAIL_STORAGE"} {
		switch os.Getenv(key) {
		case "on":
			on++
		case "", "off":
		default:
			return nil, fmt.Errorf("%s must be on or off", key)
		}
	}
	if on == 0 {
		return nil, nil
	}
	if on == 1 {
		return nil, errors.New("FLOWWATCH_FLOW_OUTPUT and FLOWWATCH_DETAIL_STORAGE must both be on")
	}
	id := os.Getenv("FLOWWATCH_EXPORTER_ID")
	if !exporterID.MatchString(id) {
		return nil, errors.New("FLOWWATCH_EXPORTER_ID must be 32 lowercase hex digits")
	}
	retention, err := time.ParseDuration(os.Getenv("FLOWWATCH_FLOW_RETENTION"))
	if err != nil || retention < time.Minute || retention > 24*time.Hour {
		return nil, errors.New("FLOWWATCH_FLOW_RETENTION must be between 1m and 24h")
	}
	path := os.Getenv("FLOWWATCH_FLOW_SOCKET")
	if !filepath.IsAbs(path) {
		return nil, errors.New("FLOWWATCH_FLOW_SOCKET must be an absolute path")
	}
	if !socketsSupported {
		return nil, errors.New("the flow socket needs Linux")
	}
	return newFlowOutput(id, retention, func() (net.Conn, error) { return dialSink(path) }), nil
}

func newFlowOutput(exporter string, retention time.Duration, dial func() (net.Conn, error)) *flowOutput {
	return &flowOutput{
		exporter: exporter, retention: retention, dial: dial,
		wake: make(chan struct{}, 1), stop: make(chan struct{}), done: make(chan struct{}),
	}
}

func (o *flowOutput) full() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return len(o.queue) >= maxQueue
}

func (o *flowOutput) push(r *row) bool {
	o.mu.Lock()
	ok := len(o.queue) < maxQueue
	if ok {
		o.queue = append(o.queue, r)
	}
	o.mu.Unlock()
	if !ok {
		o.queueFull.Add(1)
		return false
	}
	o.queued.Add(1)
	select {
	case o.wake <- struct{}{}:
	default:
	}
	return true
}

// next returns the oldest rows without removing them. Expired rows go first.
func (o *flowOutput) next(now time.Time) []*row {
	o.mu.Lock()
	defer o.mu.Unlock()
	kept := o.queue[:0]
	for _, r := range o.queue {
		if now.Before(r.expires) {
			kept = append(kept, r)
			continue
		}
		o.expired.Add(1)
		o.lose(r)
	}
	clear(o.queue[len(kept):])
	o.queue = kept
	return append([]*row(nil), kept[:min(len(kept), maxBatch)]...)
}

func (o *flowOutput) remove(n int) {
	o.mu.Lock()
	defer o.mu.Unlock()
	kept := copy(o.queue, o.queue[n:])
	clear(o.queue[kept:])
	o.queue = o.queue[:kept]
}

// lose notes that a snapshot must be sent again.
func (o *flowOutput) lose(r *row) {
	if r.Capabilities != nil {
		o.lostSnapshots.Add(1)
	}
}

func (o *flowOutput) start() { go o.deliver() }

// close gives the sink a moment to take what is queued and discards the rest.
func (o *flowOutput) close() {
	close(o.stop)
	<-o.done
}

func (o *flowOutput) deliver() {
	defer close(o.done)
	var conn net.Conn
	defer func() {
		if conn != nil {
			conn.Close()
		}
		o.mu.Lock()
		o.discarded.Add(uint64(len(o.queue)))
		o.queue = nil
		o.mu.Unlock()
	}()
	stop := o.stop
	var deadline time.Time // set once stopping
	backoff := minBackoff
	for {
		if stop != nil {
			select {
			case <-stop:
				stop, deadline = nil, time.Now().Add(drainTime)
			default:
			}
		}
		now := time.Now()
		if !deadline.IsZero() && !now.Before(deadline) {
			return
		}
		rows := o.next(now)
		if len(rows) == 0 {
			if stop == nil {
				return
			}
			select {
			case <-o.wake:
			case <-stop:
			}
			continue
		}
		var err error
		if conn == nil {
			o.attempts.Add(1)
			if conn, err = o.dial(); err != nil {
				conn = nil
			}
		}
		if conn != nil {
			limit := now.Add(sinkTimeout)
			if !deadline.IsZero() && deadline.Before(limit) {
				limit = deadline
			}
			var n int
			n, err = send(conn, rows, limit)
			o.remove(n)
			o.sent.Add(uint64(n))
			if n > 0 {
				backoff = minBackoff
			}
			if err != nil {
				conn.Close()
				conn = nil
			}
		}
		if err == nil {
			continue
		}
		if !deadline.IsZero() {
			backoff = min(backoff, max(time.Until(deadline), 0))
		}
		wait := time.NewTimer(backoff)
		select {
		case <-wait.C:
		case <-stop:
			wait.Stop()
		}
		backoff = min(2*backoff, maxBackoff)
	}
}

// send writes rows as JSON Lines and returns how many the sink confirmed. The
// sink answers one newline per row, in order, once it is responsible for it.
// Unconfirmed rows are sent again unchanged, so it must drop duplicates.
func send(conn net.Conn, rows []*row, limit time.Time) (int, error) {
	if err := conn.SetDeadline(limit); err != nil {
		return 0, err
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	for _, r := range rows {
		if err := enc.Encode(r); err != nil {
			return 0, err
		}
	}
	// Read while writing, or a sink that confirms each row could deadlock us.
	wrote := make(chan struct{})
	go func() {
		defer close(wrote)
		if _, err := conn.Write(buf.Bytes()); err != nil {
			conn.SetReadDeadline(time.Now().Add(sinkTimeout / 10))
		}
	}()
	acks := make([]byte, len(rows))
	n, err := io.ReadFull(conn, acks)
	if i := bytes.IndexFunc(acks[:n], func(c rune) bool { return c != '\n' }); i >= 0 {
		n, err = i, errors.New("unexpected answer")
	}
	if err != nil {
		conn.Close() // ends the write
	}
	<-wrote
	return n, err
}

// report prints totals since the start. It must stay free of flow contents.
func (o *flowOutput) report(w io.Writer) {
	o.mu.Lock()
	waiting := len(o.queue)
	o.mu.Unlock()
	fmt.Fprintf(w, "flow output: waiting=%d queued=%d sent=%d queue_full=%d expired=%d discarded=%d withheld=%d outdated=%d unmapped=%d connects=%d\n",
		waiting, o.queued.Load(), o.sent.Load(), o.queueFull.Load(), o.expired.Load(), o.discarded.Load(),
		o.withheld.Load(), o.outdated.Load(), o.unmapped.Load(), o.attempts.Load())
}
