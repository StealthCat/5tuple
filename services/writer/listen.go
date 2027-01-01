package main

import (
	"context"
	"errors"
	"net"
	"sync"
	"time"
)

const (
	// backlog connections may wait in the kernel, and maxWaiting more in this process.
	backlog    = 32
	maxWaiting = 32
	// liveWait is how long a new connection may wait while its other end stays open.
	liveWait = 5 * time.Second
	// drainWait is how long a normal stop goes on reading what the collector left.
	drainWait  = time.Second
	acceptTick = 100 * time.Millisecond
)

// errCut as the cause of a cancelled context means: stop at once and drop what waits.
var errCut = errors.New("storage has ended")

// Connections are timed by the real monotonic clock.
var started = time.Now()

type peer struct {
	conn   *net.UnixConn
	since  time.Duration
	closed bool // at its other end
}

// intake holds the connections. One is read at a time, in the order in which they were
// made. After a pause several may wait, all from the one collector and closed at its
// end except perhaps the last. Those are read in turn.
type intake struct {
	w       *writer
	mu      sync.Mutex
	reading *peer
	waiting []*peer
	ended   bool
	changed chan struct{} // holds a signal after add and end
}

// review notes which peers have closed, and refuses open ones that are too many or have
// waited too long. One open peer has its turn: the one being read or, once that has
// closed, the next. It is never refused. One more may wait.
func (in *intake) review() {
	in.mu.Lock()
	defer in.mu.Unlock()
	now := time.Since(started)
	turn, waits := in.reading != nil && !peerClosed(in.reading.conn), false // taken
	kept := in.waiting[:0]
	for _, p := range in.waiting {
		p.closed = p.closed || peerClosed(p.conn)
		switch {
		case p.closed:
		case !turn:
			turn = true
		case waits, now-p.since >= in.w.liveWait:
			in.w.count(func(m *metrics) { m.Refused++ })
			p.conn.Close()
			continue
		default:
			waits = true
		}
		kept = append(kept, p)
	}
	clear(in.waiting[len(kept):])
	in.waiting = kept
}

func (in *intake) add(conn *net.UnixConn) {
	in.mu.Lock()
	in.waiting = append(in.waiting, &peer{conn: conn, since: time.Since(started)})
	in.mu.Unlock()
	notify(in.changed)
}

func (in *intake) full() bool {
	in.mu.Lock()
	defer in.mu.Unlock()
	return len(in.waiting) >= maxWaiting
}

// end closes every connection whose other end is open, or all of them. Nothing may be
// added afterwards.
func (in *intake) end(all bool) {
	in.mu.Lock()
	in.ended = true
	kept := in.waiting[:0]
	for _, p := range in.waiting {
		if all || !peerClosed(p.conn) {
			p.conn.Close()
		} else {
			kept = append(kept, p)
		}
	}
	clear(in.waiting[len(kept):])
	in.waiting = kept
	if p := in.reading; p != nil && (all || !peerClosed(p.conn)) {
		p.conn.Close()
	}
	in.mu.Unlock()
	notify(in.changed)
}

// next returns the connection to read, or nil when there will be none.
func (in *intake) next() *peer {
	for {
		in.mu.Lock()
		in.reading = nil
		if len(in.waiting) > 0 {
			p := in.waiting[0]
			copy(in.waiting, in.waiting[1:])
			in.waiting[len(in.waiting)-1] = nil
			in.waiting = in.waiting[:len(in.waiting)-1]
			in.reading = p
			in.mu.Unlock()
			return p
		}
		ended := in.ended
		in.mu.Unlock()
		if ended {
			return nil
		}
		<-in.changed
	}
}

// serve reads rows from connections until ctx is cancelled. The socket's path goes
// first. Then, unless the cause is errCut, what the collector has already closed is
// still read for a moment.
func (w *writer) serve(ctx context.Context, s *socket) error {
	defer s.close()
	defer w.queue.close()
	reading, cut := context.WithCancel(context.WithoutCancel(ctx))
	defer cut()
	in := &intake{w: w, changed: make(chan struct{}, 1)}
	read := make(chan struct{})
	go func() {
		defer close(read)
		for p := in.next(); p != nil; p = in.next() {
			w.count(func(m *metrics) { m.Connections++ })
			_ = w.readRows(reading, p.conn, p.conn)
			p.conn.Close()
		}
	}()

	err := in.accept(ctx, s, time.Time{})
	s.remove()
	hard := err != nil || context.Cause(ctx) == errCut
	if !hard { // nobody can connect any more, so this ends
		until := time.Now().Add(w.drainWait)
		time.AfterFunc(w.drainWait, cut)
		err = in.accept(reading, s, until)
	}
	s.listener.Close()
	in.end(hard)
	if hard {
		cut()
	}
	<-read
	return err
}

// accept takes connections until ctx is cancelled. If until is set, it also returns
// then, or as soon as none is waiting.
func (in *intake) accept(ctx context.Context, s *socket, until time.Time) error {
	for ctx.Err() == nil && (until.IsZero() || time.Now().Before(until)) {
		in.review()
		if in.full() { // the kernel holds the others
			time.Sleep(acceptTick / 10)
			continue
		}
		_ = s.listener.SetDeadline(time.Now().Add(acceptTick))
		conn, err := s.listener.AcceptUnix()
		if timeout := net.Error(nil); errors.As(err, &timeout) && timeout.Timeout() {
			if !until.IsZero() {
				return nil
			}
			continue
		} else if err != nil {
			return errors.New("cannot accept connections")
		}
		in.add(conn)
	}
	return nil
}
