package main

import (
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"
)

const (
	flowQueue = 65536 // events, about 28 MB
	flowBatch = 256

	// The privacy limit is 60 seconds in memory. This leaves room for a write
	// that is already under way.
	flowMaxAge       = 55 * time.Second
	flowWriteTimeout = 2 * time.Second
	flowDialTimeout  = time.Second
	flowMinBackoff   = 100 * time.Millisecond
	flowMaxBackoff   = 5 * time.Second
)

type flowCounts struct {
	produced, sent              atomic.Uint64
	full, aged, stopped         atomic.Uint64
	unmapped, uncertain         atomic.Uint64
	untimely                    atomic.Uint64
	writeFailures, dialFailures atomic.Uint64
}

// flowOutput owns the queue between the receive loop and the sink. The receive
// loop only ever takes a short lock. All sink and log I/O is in run.
type flowOutput struct {
	exporter  string
	path      string
	retention time.Duration
	log       io.Writer
	counts    flowCounts
	epoch     atomic.Uint32 // grows when the sink may have missed capabilities
	scratch   []event       // receive loop only

	mu    sync.Mutex
	ring  []event
	head  int
	count int
	wake  chan struct{}

	stop chan struct{}
	done chan struct{}
}

// flowConfig returns nil without an error when the output is off. An error
// disables only this output. Messages never repeat a configured value.
func flowConfig(getenv func(string) string) (*flowOutput, error) {
	output, storage := getenv("FLOWWATCH_FLOW_OUTPUT"), getenv("FLOWWATCH_DETAIL_STORAGE")
	off := func(v string) bool { return v == "" || v == "off" }
	if off(output) && off(storage) {
		return nil, nil
	}
	if output != "on" || storage != "on" {
		return nil, errors.New("FLOWWATCH_FLOW_OUTPUT and FLOWWATCH_DETAIL_STORAGE must both be on")
	}
	retention, err := time.ParseDuration(getenv("FLOWWATCH_DETAIL_RETENTION"))
	if err != nil || retention < time.Minute || retention > 24*time.Hour {
		return nil, errors.New("FLOWWATCH_DETAIL_RETENTION must be between 1m and 24h")
	}
	id := getenv("FLOWWATCH_FLOW_EXPORTER_ID")
	if raw, err := hex.DecodeString(id); err != nil || len(raw) != 16 || hex.EncodeToString(raw) != id {
		return nil, errors.New("FLOWWATCH_FLOW_EXPORTER_ID must be 32 lowercase hex digits")
	}
	path := getenv("FLOWWATCH_FLOW_SOCKET")
	if !filepath.IsAbs(path) {
		return nil, errors.New("FLOWWATCH_FLOW_SOCKET must be an absolute path")
	}
	return newFlowOutput(id, path, retention, os.Stderr), nil
}

func newFlowOutput(exporter, path string, retention time.Duration, log io.Writer) *flowOutput {
	return &flowOutput{exporter: exporter, path: path, retention: retention, log: log,
		ring: make([]event, flowQueue), wake: make(chan struct{}, 1), stop: make(chan struct{}), done: make(chan struct{})}
}

// push never waits for the sink. When the queue is full the newest rows go.
func (o *flowOutput) push(events []event, session string, excess uint64) {
	o.counts.produced.Add(uint64(len(events)) + excess)
	o.counts.full.Add(excess)
	if len(events) == 0 {
		return
	}
	o.mu.Lock()
	n := min(len(events), len(o.ring)-o.count)
	for i := range n {
		slot := &o.ring[(o.head+o.count+i)%len(o.ring)]
		*slot = events[i]
		slot.session = session
	}
	o.count += n
	o.mu.Unlock()
	o.lose(events[n:], &o.counts.full)
	select {
	case o.wake <- struct{}{}:
	default:
	}
}

// lose counts rows that will not be sent. If the sink misses a capabilities
// row, templates are announced again at their next refresh.
func (o *flowOutput) lose(events []event, counter *atomic.Uint64) {
	counter.Add(uint64(len(events)))
	for i := range events {
		if events[i].capabilities != nil {
			o.epoch.Add(1)
			return
		}
	}
}

// pop moves up to max events into batch and clears their slots.
func (o *flowOutput) pop(batch []event, max int) []event {
	o.mu.Lock()
	defer o.mu.Unlock()
	for range min(max, o.count) {
		batch = append(batch, o.ring[o.head])
		o.ring[o.head] = event{}
		o.head = (o.head + 1) % len(o.ring)
		o.count--
	}
	return batch
}

// expire discards queued events that have waited too long. Receipt times rise
// along the queue, so it can stop at the first young one.
func (o *flowOutput) expire(now time.Time) {
	for {
		o.mu.Lock()
		n := 0
		var old []event
		for n < min(o.count, flowBatch) && now.Sub(o.ring[(o.head+n)%len(o.ring)].received) > flowMaxAge {
			n++
		}
		o.mu.Unlock()
		if n == 0 {
			return
		}
		old = o.pop(old, n) // only this goroutine removes events
		o.lose(old, &o.counts.aged)
	}
}

func (o *flowOutput) queued() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.count
}

// close discards the queue. Stopping is also how detail is turned off, so
// nothing more may be sent afterwards.
func (o *flowOutput) close() {
	close(o.stop)
	<-o.done
}

// run sends batches until close. A report goes to the log every interval.
func (o *flowOutput) run(interval time.Duration) {
	defer close(o.done)
	var (
		conn     net.Conn
		batch    []event
		buf      []byte
		backoff  = flowMinBackoff
		nextDial time.Time
		lost     bool // a connection has failed before
		tick     = time.NewTicker(min(interval, time.Second))
		reported = time.Now()
	)
	defer tick.Stop()
	fail := func() {
		if conn != nil {
			conn.Close()
			conn, lost = nil, true
		}
		nextDial = time.Now().Add(backoff)
		backoff = min(2*backoff, flowMaxBackoff)
	}
	for {
		select {
		case <-o.stop:
			if conn != nil {
				conn.Close()
			}
			o.lose(batch, &o.counts.stopped)
			clear(batch)
			for batch = o.pop(nil, flowBatch); len(batch) > 0; batch = o.pop(batch[:0], flowBatch) {
				o.lose(batch, &o.counts.stopped)
			}
			o.report(false, 0)
			return
		default:
		}
		now := time.Now()
		o.expire(now)
		if now.Sub(reported) >= interval {
			o.report(conn != nil, len(batch))
			reported = now
		}
		if len(batch) == 0 {
			batch = o.pop(batch[:0], flowBatch)
		}
		aged := 0
		for aged < len(batch) && now.Sub(batch[aged].received) > flowMaxAge {
			aged++
		}
		o.lose(batch[:aged], &o.counts.aged)
		batch = remove(batch, aged)
		if len(batch) == 0 {
			select {
			case <-o.wake:
			case <-tick.C:
			case <-o.stop:
			}
			continue
		}
		if conn == nil {
			if now.Before(nextDial) {
				retry := time.NewTimer(nextDial.Sub(now))
				select {
				case <-retry.C:
				case <-tick.C:
				case <-o.stop:
				}
				retry.Stop()
				continue
			}
			c, err := dialSink(o.path)
			if err != nil {
				o.counts.dialFailures.Add(1)
				fail()
				continue
			}
			conn = c
			if lost {
				o.epoch.Add(1) // the sink may have lost what it knew
			}
		}
		buf = buf[:0]
		for i := range batch {
			buf = batch[i].appendJSON(buf, o.exporter)
		}
		sent, ok := o.write(conn, buf, batch[0].received)
		o.counts.sent.Add(uint64(sent))
		batch = remove(batch, sent)
		if ok {
			backoff = flowMinBackoff
		} else {
			o.counts.writeFailures.Add(1)
			fail()
		}
		clear(buf[:cap(buf)])
	}
}

// remove drops the first n events and clears the slots they leave behind.
func remove(batch []event, n int) []event {
	if n == 0 {
		return batch
	}
	kept := copy(batch, batch[n:])
	clear(batch[kept:])
	return batch[:kept]
}

// write returns how many whole lines were handed over. A slow sink may take
// several rounds, as long as each makes progress and the rows are not too old.
func (o *flowOutput) write(conn net.Conn, buf []byte, oldest time.Time) (lines int, ok bool) {
	for len(buf) > 0 {
		conn.SetWriteDeadline(time.Now().Add(flowWriteTimeout))
		n, err := conn.Write(buf)
		for _, b := range buf[:n] {
			if b == '\n' {
				lines++
			}
		}
		buf = buf[n:]
		stopping := false
		select {
		case <-o.stop:
			stopping = true
		default:
		}
		if err != nil && (n == 0 || stopping || !errors.Is(err, os.ErrDeadlineExceeded) || time.Since(oldest) > flowMaxAge) {
			return lines, false
		}
	}
	return lines, true
}

// dialSink connects to a local socket that other users cannot reach. There is
// no fallback to a network address.
func dialSink(path string) (net.Conn, error) {
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&os.ModeSocket == 0 || info.Mode().Perm()&0o007 != 0 {
		return nil, errors.New("sink is not a private socket")
	}
	dir, err := os.Stat(filepath.Dir(path))
	if err != nil || dir.Mode().Perm()&0o002 != 0 {
		return nil, errors.New("sink directory is open to other users")
	}
	return net.DialTimeout("unix", path, flowDialTimeout)
}

// report writes totals since start. It holds counts only.
func (o *flowOutput) report(up bool, inFlight int) {
	state, c := "down", &o.counts
	if up {
		state = "up"
	}
	fmt.Fprintf(o.log, "flow output: sink=%s queued=%d produced=%d sent=%d lost_full=%d lost_aged=%d lost_shutdown=%d "+
		"skipped_unmapped=%d skipped_uncertain=%d skipped_time=%d write_failures=%d connect_failures=%d\n",
		state, o.queued()+inFlight, c.produced.Load(), c.sent.Load(), c.full.Load(), c.aged.Load(), c.stopped.Load(),
		c.unmapped.Load(), c.uncertain.Load(), c.untimely.Load(), c.writeFailures.Load(), c.dialFailures.Load())
}
