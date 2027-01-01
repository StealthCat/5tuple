package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"time"
)

type nothing struct{}

func (nothing) Close() error { return nil }

// pieces returns one piece per read.
type pieces [][]byte

func (p *pieces) Read(b []byte) (int, error) {
	if len(*p) == 0 {
		return 0, io.EOF
	}
	n := copy(b, (*p)[0])
	if (*p)[0] = (*p)[0][n:]; len((*p)[0]) == 0 {
		*p = (*p)[1:]
	}
	return n, nil
}

func queuedSequences(w *writer) (out []string) {
	w.queue.mu.Lock()
	defer w.queue.mu.Unlock()
	for _, q := range w.queue.items {
		out = append(out, fmt.Sprint(q.row["sequence"]))
	}
	return out
}

// F1: rows are the same however the bytes arrive, on a connection as on stdin.
func TestRowsSplitAnywhere(t *testing.T) {
	s := startStandIn(t)
	text := s.flow(1, 0) + strings.TrimSuffix(s.flow(2, 0), "\n") + "\r\n" + s.flow(3, 0)
	w := s.writer(t)
	for _, conn := range []io.Closer{nil, nothing{}} {
		for at := range len(text) + 1 { // at 0, every byte arrives alone
			var p pieces
			if at == 0 {
				for i := range len(text) {
					p = append(p, []byte(text[i:i+1]))
				}
			} else {
				p = pieces{[]byte(text[:at])}
				if at < len(text) {
					p = append(p, []byte(text[at:]))
				}
			}
			w.stats, w.queue = metrics{}, newQueue(10)
			if err := w.readRows(context.Background(), &p, conn); err != nil {
				t.Fatal(err)
			}
			if got := queuedSequences(w); !slices.Equal(got, []string{"1", "2", "3"}) || w.metrics() != (metrics{Received: 3}) {
				t.Fatalf("cut at %d: %v, %+v", at, got, w.metrics())
			}
		}
	}
}

// F2 and F3: a connection is cut at every byte of a row, and the row is sent again.
func TestConnectionCutAnywhere(t *testing.T) {
	s := startStandIn(t)
	first, row := s.flow(1, 0), s.flow(2, 0)
	w := s.writer(t)
	for at := range len(row) + 1 {
		w.stats, w.queue = metrics{}, newQueue(10)
		for _, text := range []string{first + row[:at], row} {
			if err := w.readRows(context.Background(), strings.NewReader(text), nothing{}); err != nil {
				t.Fatal(err)
			}
		}
		want, rows := metrics{Received: 2, Unfinished: 1}, 2
		if at == 0 {
			want.Unfinished = 0
		} else if at == len(row) {
			want, rows = metrics{Received: 3}, 3 // the first one was complete
		}
		if got := w.metrics(); got != want || len(w.queue.items) != rows {
			t.Fatalf("cut at %d: %+v, %d queued", at, got, len(w.queue.items))
		}
	}
	// On stdin the last line ending is optional.
	w.queue = newQueue(10)
	if err := w.readRows(context.Background(), strings.NewReader(first+row[:len(row)-1]), nil); err != nil || len(w.queue.items) != 2 {
		t.Errorf("%v, %+v", err, w.metrics())
	}
}

// F4 and F5: bad rows are counted, and their neighbors are kept.
func TestBadRowsBetweenGoodOnes(t *testing.T) {
	s := startStandIn(t)
	good, next := s.flow(1, 0), s.flow(2, 0)
	padded := func(size int) string {
		row := strings.TrimSuffix(s.flow(3, 0), "\n")
		return row + strings.Repeat(" ", size-len(row)-1) + "\n"
	}
	for _, c := range []struct {
		name, text  string
		stdin, conn metrics
		queued      int
	}{
		{"longest", good + padded(maxLine) + next, metrics{Received: 3}, metrics{Received: 3}, 3},
		{"too long", good + padded(maxLine+1) + next, metrics{Received: 3, RejectedInvalid: 1}, metrics{Received: 3, RejectedInvalid: 1}, 2},
		{"much too long", good + padded(5*maxLine) + next, metrics{Received: 3, RejectedInvalid: 1}, metrics{Received: 3, RejectedInvalid: 1}, 2},
		{"blank", good + "\n" + next, metrics{Received: 3, RejectedInvalid: 1}, metrics{Received: 3, RejectedInvalid: 1}, 2},
		{"bad UTF-8", good + "{\"\xff\":1}\n" + next, metrics{Received: 3, RejectedInvalid: 1}, metrics{Received: 3, RejectedInvalid: 1}, 2},
		{"duplicate key", good + `{"schema":"flow-v1","schema":"flow-v1"}` + "\n" + next, metrics{Received: 3, RejectedInvalid: 1}, metrics{Received: 3, RejectedInvalid: 1}, 2},
		{"too long and unfinished", good + strings.Repeat("x", maxLine+1), metrics{Received: 2, RejectedInvalid: 1}, metrics{Received: 1, Unfinished: 1}, 1},
	} {
		for _, conn := range []io.Closer{nil, nothing{}} {
			want := c.stdin
			if conn != nil {
				want = c.conn
			}
			w := s.writer(t)
			if err := w.readRows(context.Background(), strings.NewReader(c.text), conn); err != nil {
				t.Fatal(err)
			}
			if got := w.metrics(); got != want || len(w.queue.items) != c.queued {
				t.Errorf("%s, connection %v: %+v, %d queued", c.name, conn != nil, got, len(w.queue.items))
			}
		}
	}
}

type closing struct {
	io.Closer
	closed chan struct{}
}

func (c closing) Close() error { close(c.closed); return c.Closer.Close() }

// Bytes of a row are cleared once it is parsed, and those of an unfinished one after
// rowWait or on cancellation, while the reader waits for more.
func TestInputIsCleared(t *testing.T) {
	const marker = "TEST-ONLY-MARKER"
	s := startStandIn(t)
	marked := `{"` + marker + `":1}` + "\n"
	for _, onConnection := range []bool{false, true} {
		name := map[bool]string{false: "stdin", true: "connection"}[onConnection]
		// start sends text and returns once the reader waits for more.
		start := func(t *testing.T, rowWait time.Duration) (w *writer, send func(string), holds func() string, closed chan struct{}, cancel func(), done chan error) {
			w = s.writer(t)
			w.rowWait = rowWait
			in := &input{buf: make([]byte, maxLine)}
			r, pipe := io.Pipe()
			var conn io.Closer
			closed = make(chan struct{})
			if onConnection {
				conn = closing{r, closed}
			}
			ctx, stop := context.WithCancel(context.Background())
			done = make(chan error, 1)
			go func() { done <- w.readInput(ctx, in, r, conn) }()
			t.Cleanup(func() { stop(); pipe.Close() })
			return w, func(text string) { _, _ = io.WriteString(pipe, text) },
				func() string { // what the buffer holds, without the zeros
					in.mu.Lock()
					defer in.mu.Unlock()
					return string(bytes.Trim(in.buf, "\x00"))
				}, closed, stop, done
		}
		t.Run(name+", finished rows", func(t *testing.T) {
			w, send, holds, _, _, _ := start(t, time.Hour)
			for i, text := range []string{
				s.flow(1, 0), marked, marked + marked + s.flow(2, 0), contractLines(t)[0] + "\n",
				strings.Repeat(marker, maxLine/len(marker)*2) + "\n",
			} {
				send(text)
				waitFor(t, func() bool { return holds() == "" })
				waitFor(t, func() bool { return len(queuedSequences(w)) == []int{1, 1, 2, 2, 2}[i] })
			}
			// Too long and not finished either.
			send(strings.Repeat(marker, maxLine/len(marker)*2))
			waitFor(t, func() bool { return holds() == "" })
		})
		t.Run(name+", rest of a row is kept", func(t *testing.T) {
			w, send, holds, _, _, _ := start(t, time.Hour)
			row := s.flow(1, 0)
			send(marked + row[:100])
			waitFor(t, func() bool { return holds() == row[:100] })
			send(row[100:])
			waitFor(t, func() bool { return holds() == "" && slices.Equal(queuedSequences(w), []string{"1"}) })
		})
		t.Run(name+", unfinished row", func(t *testing.T) {
			w, send, holds, closed, _, done := start(t, 200*time.Millisecond)
			send(s.flow(1, 0) + marker)
			waitFor(t, func() bool { return holds() == marker })
			began := time.Now()
			waitFor(t, func() bool { return holds() == "" })
			if took := time.Since(began); took < 100*time.Millisecond || took > 2*time.Second {
				t.Errorf("cleared after %s", took)
			}
			if onConnection {
				<-closed
				if err := <-done; err != nil || w.metrics() != (metrics{Received: 1, Unfinished: 1}) {
					t.Errorf("%v, %+v", err, w.metrics())
				}
				return
			}
			// The rest of it arrives after all. The row is lost, the next one is not.
			send(marker + "\n" + s.flow(2, 0))
			waitFor(t, func() bool { return holds() == "" && slices.Equal(queuedSequences(w), []string{"1", "2"}) })
			if got := w.metrics(); got != (metrics{Received: 3, RejectedInvalid: 1}) {
				t.Errorf("%+v", got)
			}
		})
		t.Run(name+", cancelled", func(t *testing.T) {
			w, send, holds, _, cancel, _ := start(t, time.Hour)
			send(s.flow(1, 0) + marker)
			waitFor(t, func() bool { return holds() == marker })
			cancel()
			waitFor(t, func() bool { return holds() == "" }) // the read has not returned on stdin
			if w.metrics().Received != 1 {
				t.Errorf("%+v", w.metrics())
			}
		})
	}
}

// With -block, rows read together wait together, and none beyond its own deadline.
func TestBlockedRowsKeepTheirDeadlines(t *testing.T) {
	s := startStandIn(t)
	w := s.writer(t)
	began := time.Now()
	w.queue.limit, w.block, w.mono = 1, true, func() time.Duration { return time.Since(began) }
	read := make(chan error, 1)
	go func() {
		read <- w.read(context.Background(), strings.NewReader(s.flow(1, 0)+s.flow(2, 0)+s.flow(3, 59500*time.Millisecond)+s.flow(4, 0)))
	}()
	waitFor(t, func() bool { return w.metrics().DroppedTooOld == 1 }) // the third, while the second waits
	if took := time.Since(began); took < 400*time.Millisecond || took > 5*time.Second {
		t.Errorf("after %s", took)
	}
	s.insert = store
	if err := w.run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := <-read; err != nil || strings.Join(s.allSequences(), ",") != "1,2,4" {
		t.Errorf("%v, %v", err, s.allSequences())
	}
}
