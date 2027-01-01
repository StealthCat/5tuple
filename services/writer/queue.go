package main

import (
	"context"
	"errors"
	"sync"
	"time"
)

var errQueueFull = errors.New("queue full")

// queue is a bounded list of events in memory. Its order is that of arrival, not of
// the deadlines.
type queue struct {
	mu     sync.Mutex
	items  []queued
	limit  int
	closed bool

	added chan struct{} // holds a signal after put or close
	room  chan struct{} // holds a signal after take or expire
}

func newQueue(limit int) *queue {
	return &queue{limit: limit, added: make(chan struct{}, 1), room: make(chan struct{}, 1)}
}

func notify(c chan struct{}) {
	select {
	case c <- struct{}{}:
	default:
	}
}

// put adds an event. If the queue is full it waits for room for at most the given time
// and then returns errQueueFull. Only one goroutine may call it.
func (q *queue) put(ctx context.Context, e queued, wait time.Duration) error {
	timer := time.NewTimer(wait)
	defer timer.Stop()
	for {
		q.mu.Lock()
		if len(q.items) < q.limit {
			q.items = append(q.items, e)
			q.mu.Unlock()
			notify(q.added)
			return nil
		}
		q.mu.Unlock()
		if wait <= 0 {
			return errQueueFull
		}
		select {
		case <-q.room:
		case <-timer.C:
			return errQueueFull
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (q *queue) close() {
	q.mu.Lock()
	q.closed = true
	q.mu.Unlock()
	notify(q.added)
}

// take returns up to n events, waiting for them for at most the given time. Once stop
// is closed it does not wait. The second result is false after the last events.
func (q *queue) take(n int, wait time.Duration, stop <-chan struct{}) ([]queued, bool) {
	timer := time.NewTimer(wait)
	defer timer.Stop()
	stopped, due := false, false
	for {
		q.mu.Lock()
		last := q.closed || stopped
		if len(q.items) >= n || last || due {
			n = min(n, len(q.items))
			batch := append([]queued(nil), q.items[:n]...)
			rest := copy(q.items, q.items[n:])
			clear(q.items[rest:]) // release the events
			q.items = q.items[:rest]
			q.mu.Unlock()
			notify(q.room)
			return batch, rest > 0 || !last
		}
		q.mu.Unlock()
		select {
		case <-q.added:
		case <-timer.C:
			due = true
		case <-stop:
			stopped = true
		}
	}
}

// expire removes every event whose deadline has come and returns their number.
func (q *queue) expire(now time.Duration) int {
	q.mu.Lock()
	defer q.mu.Unlock()
	kept := q.items[:0]
	for _, e := range q.items {
		if now < e.deadline {
			kept = append(kept, e)
		}
	}
	expired := len(q.items) - len(kept)
	clear(q.items[len(kept):])
	q.items = kept
	if expired > 0 {
		notify(q.room)
	}
	return expired
}
