package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"sync"
	"time"
)

// input splits a stream into rows. It holds a row's bytes only until the row is parsed,
// and an unfinished row for at most rowWait, also while nothing else arrives.
type input struct {
	mu         sync.Mutex // not held while reading into buf[end:]
	buf        []byte
	start, end int    // the unfinished row
	skip       bool   // drop bytes up to the next line ending
	row        uint64 // changes with every line ending
	timed      bool   // the unfinished row has its timer
}

func (in *input) unfinished() bool { return in.skip || in.end > in.start }

// drop forgets the unfinished row. A read under way may still add bytes after it.
func (in *input) drop() {
	clear(in.buf[:in.end])
	in.start, in.skip = in.end, true
}

// readRows passes on rows until the input ends or ctx is cancelled. On a connection only
// a line ending completes a row, because the collector sends an unfinished one again.
// For other input, conn is nil, and the last row may lack its line ending.
func (w *writer) readRows(ctx context.Context, r io.Reader, conn io.Closer) error {
	return w.readInput(ctx, &input{buf: make([]byte, maxLine)}, r, conn)
}

func (w *writer) readInput(ctx context.Context, in *input, r io.Reader, conn io.Closer) error {
	// Clear the buffer on cancellation even if the read never returns.
	stop := context.AfterFunc(ctx, func() {
		in.mu.Lock()
		if in.unfinished() {
			in.drop()
		}
		in.mu.Unlock()
		if conn != nil {
			conn.Close()
		}
	})
	defer stop()
	for {
		in.mu.Lock()
		free := in.buf[in.end:]
		in.mu.Unlock()
		n, err := r.Read(free)
		arrived := w.split(ctx, in, n, err != nil, conn)
		w.enqueue(ctx, arrived)
		if err != nil || ctx.Err() != nil {
			if err == nil || err == io.EOF || conn != nil || ctx.Err() != nil {
				return nil
			}
			return errors.New("cannot read input")
		}
	}
}

// split parses the rows that n more bytes complete, and clears their bytes.
func (w *writer) split(ctx context.Context, in *input, n int, last bool, conn io.Closer) (arrived []queued) {
	in.mu.Lock()
	defer in.mu.Unlock()
	in.end += n
	accept := func(line []byte) {
		if q, ok := w.parse(line, in.skip); ok {
			arrived = append(arrived, q)
		}
		in.start += len(line)
		in.skip, in.timed = false, false
		in.row++
	}
	for ctx.Err() == nil {
		i := bytes.IndexByte(in.buf[in.start:in.end], '\n')
		if i < 0 {
			break
		}
		accept(in.buf[in.start : in.start+i+1])
	}
	if last || ctx.Err() != nil {
		if in.unfinished() {
			if conn != nil {
				w.count(func(m *metrics) { m.Unfinished++ })
			} else if ctx.Err() == nil {
				accept(in.buf[in.start:in.end])
			}
		}
		clear(in.buf)
		in.start, in.end, in.skip = 0, 0, false
		in.row++ // ends the timer's interest
		return arrived
	}
	if in.skip || in.end-in.start == len(in.buf) { // too long, or given up
		in.skip = true
		clear(in.buf[in.start:in.end])
		in.start, in.end = 0, 0
	} else if in.start > 0 {
		rest := copy(in.buf, in.buf[in.start:in.end])
		clear(in.buf[rest:in.end])
		in.start, in.end = 0, rest
	}
	if in.unfinished() && !in.timed {
		in.timed = true
		row := in.row
		// In two steps: if the whole process was paused, the rest of the row may be
		// waiting, and gets the second step to be read.
		grace := w.rowWait / 5
		time.AfterFunc(w.rowWait-grace, func() {
			time.AfterFunc(grace, func() {
				in.mu.Lock()
				defer in.mu.Unlock()
				if in.row == row && in.unfinished() {
					in.drop()
					if conn != nil {
						conn.Close()
					}
				}
			})
		})
	}
	return arrived
}

// parse counts a row and returns its event with a deadline, if it has one to store.
func (w *writer) parse(line []byte, damaged bool) (queued, bool) {
	w.count(func(m *metrics) { m.Received++ })
	var e event
	err := errInvalid
	if !damaged {
		e, err = parseEvent(w.schema, line)
	}
	switch {
	case errors.Is(err, errCapabilities):
		w.count(func(m *metrics) { m.Capabilities++ })
	case err != nil:
		w.count(func(m *metrics) { m.RejectedInvalid++ })
	default:
		return w.arrive(e)
	}
	return queued{}, false
}
