package main

import (
	"reflect"
	"testing"
	"time"
)

// An event that leaves a batch is released at once. The rest of the batch may stay in
// memory for much longer, and must not keep it there.
func TestDiscardedEventsAreReleased(t *testing.T) {
	now := time.Date(2026, 1, 2, 12, 30, 0, 0, time.UTC)
	p := policy{RawHours: 24, SinceMilli: now.Add(-20 * time.Hour).UnixMilli()}
	fresh := func(id int) queued {
		return queued{event: event{observed: now, exported: now, received: now, row: map[string]any{"id": id}}, arrived: now, deadline: time.Minute}
	}
	for _, path := range []struct {
		name    string
		drop    func(*writer, []queued) []queued
		spoil   func(*queued)
		counter func(*metrics) *uint64
	}{
		{"deadline", (*writer).expire, func(q *queued) { q.deadline = 0 }, func(m *metrics) *uint64 { return &m.DroppedTooOld }},
		{"policy, expired", func(w *writer, b []queued) []queued { return w.admit(p, b) },
			func(q *queued) { q.observed = now.Add(-25 * time.Hour) }, func(m *metrics) *uint64 { return &m.RejectedExpired }},
		{"policy, future", func(w *writer, b []queued) []queued { return w.admit(p, b) },
			func(q *queued) { q.observed = now.Add(time.Hour) }, func(m *metrics) *uint64 { return &m.RejectedFuture }},
		{"policy, before enable", func(w *writer, b []queued) []queued { return w.admit(p, b) },
			func(q *queued) { q.received = now.Add(-21 * time.Hour) }, func(m *metrics) *uint64 { return &m.RejectedBeforeEnable }},
	} {
		for _, c := range []struct {
			name string
			drop []bool // by place in the batch
			live []int
		}{
			{"none", []bool{false, false}, []int{0, 1}},
			{"last", []bool{false, true}, []int{0}},
			{"first", []bool{true, false}, []int{1}},
			{"middle", []bool{false, true, true, false}, []int{0, 3}},
			{"all", []bool{true, true}, nil},
		} {
			for _, sent := range []bool{false, true} { // an earlier try may have stored them
				w, err := newWriter(nil, anyPolicy{}, granted)
				if err != nil {
					t.Fatal(err)
				}
				w.now, w.mono = func() time.Time { return now }, func() time.Duration { return 0 }
				var batch []queued // the original slice, as deliver's caller holds it
				var rows []map[string]any
				var want metrics
				for id, drop := range c.drop {
					q := fresh(id)
					q.maybeStored = sent
					if drop {
						path.spoil(&q)
						if sent {
							want.Unconfirmed++
						} else {
							*path.counter(&want)++
						}
					}
					batch, rows = append(batch, q), append(rows, q.row)
				}

				kept := path.drop(w, batch)

				if len(kept) != len(c.live) {
					t.Fatalf("%s, %s: %d kept", path.name, c.name, len(kept))
				}
				for i, id := range c.live {
					q, whole := kept[i], fresh(id)
					if reflect.ValueOf(q.row).Pointer() != reflect.ValueOf(rows[id]).Pointer() || q.row["id"] != id ||
						q.deadline != whole.deadline || q.received != whole.received || q.maybeStored != sent {
						t.Errorf("%s, %s: event %d changed: %+v", path.name, c.name, id, q)
					}
				}
				for i := len(kept); i < len(batch); i++ {
					if !reflect.ValueOf(batch[i]).IsZero() {
						t.Errorf("%s, %s: place %d still holds an event", path.name, c.name, i)
					}
				}
				if got := w.metrics(); got != want {
					t.Errorf("%s, %s: got %+v, want %+v", path.name, c.name, got, want)
				}
			}
		}
	}
}
