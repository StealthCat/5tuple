package summary

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"time"
)

const (
	maxLine  = 64 << 10
	maxBatch = 500
)

// Ingester reads summary v1 lines and stores them. Reading continues when storing fails, so
// a full disk never holds up the collector on the other end of a pipe.
type Ingester struct {
	Store  *Store
	Source string
	Log    *log.Logger

	// Zero values use the defaults.
	Pending int           // windows kept in memory while storing fails (1000)
	Retry   time.Duration // time between attempts (10s)
	Clean   time.Duration // time between deletions (1m); data goes two of these before its deadline
	Grace   time.Duration // wait for the last window after a stop (2s)
}

// Report says what happened to the input.
type Report struct {
	Lines, Added int
	Problems     Tally
	// Unsaved windows were still in memory when input ended and could not be stored.
	Unsaved int
}

type item struct {
	line   int
	window Window
	reason Reason
}

// scan sends one item per non-blank line. The input itself is never kept or logged.
func scan(r io.Reader, out chan<- item, stop <-chan struct{}) error {
	in := bufio.NewReaderSize(r, maxLine)
	send := func(i item) bool {
		select {
		case out <- i:
			return true
		case <-stop:
			return false
		}
	}
	for n := 1; ; n++ {
		line, err := in.ReadSlice('\n')
		long := false
		for errors.Is(err, bufio.ErrBufferFull) {
			long = true
			line, err = in.ReadSlice('\n')
		}
		complete := err == nil
		if err != nil && err != io.EOF {
			return err
		}
		if long {
			if !send(item{line: n, reason: TooLong}) {
				return nil
			}
		} else if line = bytes.TrimSpace(line); len(line) > 0 {
			i := item{line: n}
			w, perr := Parse(line)
			if perr == nil {
				i.window = w
			} else if errors.As(perr, &i.reason); i.reason == NotJSON && !complete {
				i.reason = Truncated
			}
			if !send(i) {
				return nil
			}
		}
		if err == io.EOF {
			return nil
		}
	}
}

// Run stores lines from r until it ends or ctx is done. After ctx is done it still waits
// briefly for r to end, because a collector stopped by the same signal emits a final window.
func (in Ingester) Run(ctx context.Context, r io.Reader) (Report, error) {
	def := func(d *time.Duration, v time.Duration) {
		if *d <= 0 {
			*d = v
		}
	}
	def(&in.Retry, 10*time.Second)
	def(&in.Clean, time.Minute)
	def(&in.Grace, 2*time.Second)
	if in.Pending <= 0 {
		in.Pending = 1000
	}
	rep := Report{Problems: Tally{}}
	if err := CheckSource(in.Source); err != nil {
		return rep, err
	}

	items, stop, scanned := make(chan item, maxBatch), make(chan struct{}), make(chan error, 1)
	defer close(stop)
	go func() {
		scanned <- scan(r, items, stop)
		close(items)
	}()

	var pending []Window
	extra := Tally{}    // problems not yet recorded in the store
	var failed error    // the last storing error, until an attempt works
	var retry time.Time // when to try again after a failure
	logged := map[Reason]int{}
	background := context.WithoutCancel(ctx) // a stop must not abandon the last write

	take := func(i item) {
		rep.Lines++
		if i.reason == "" {
			pending = append(pending, i.window)
			return
		}
		extra[i.reason]++
		rep.Problems[i.reason]++
		if logged[i.reason]++; logged[i.reason] <= 5 {
			in.Log.Printf("line %d not stored: %s", i.line, i.reason)
		} else if logged[i.reason] == 6 {
			in.Log.Printf("further %s lines are only counted", i.reason)
		}
	}
	flush := func() {
		if len(pending) == 0 && len(extra) == 0 {
			return
		}
		added, tally, err := in.Store.Add(background, in.Source, pending, extra)
		if err != nil {
			if failed == nil {
				in.Log.Printf("cannot store, will retry: %v", err)
			}
			failed, retry = err, time.Now().Add(in.Retry)
			if over := len(pending) - in.Pending; over > 0 {
				pending = append(pending[:0], pending[over:]...)
				extra[Dropped] += over
				rep.Problems[Dropped] += over
			}
			return
		}
		if failed != nil {
			in.Log.Printf("storing again")
			failed = nil
		}
		rep.Added += added
		for k, n := range tally {
			rep.Problems[k] += n
		}
		pending, extra = pending[:0], Tally{}
	}
	clean := func() {
		if _, err := in.Store.Clean(background, 2*in.Clean); err != nil {
			in.Log.Printf("cannot delete expiring data, will retry: %v", err)
		}
	}

	clean()
	cleaning, retrying := time.NewTicker(in.Clean), time.NewTicker(max(in.Retry/4, time.Millisecond))
	defer cleaning.Stop()
	defer retrying.Stop()
	done := ctx.Done()
	var grace <-chan time.Time
	open := true
	for open {
		select {
		case i, ok := <-items:
			if !ok {
				open = false
				break
			}
			take(i)
			for more := true; more && len(pending) < maxBatch; { // whatever else is ready
				select {
				case i, ok := <-items:
					if ok {
						take(i)
					} else {
						open, more = false, false
					}
				default:
					more = false
				}
			}
			if failed == nil || !time.Now().Before(retry) || len(pending) > 2*in.Pending {
				flush()
			}
		case <-retrying.C:
			if failed != nil && !time.Now().Before(retry) {
				flush()
			}
		case <-cleaning.C:
			clean()
		case <-done:
			done, grace = nil, time.After(in.Grace)
		case <-grace:
			open = false
		}
	}
	flush()
	if failed != nil {
		rep.Unsaved = len(pending)
		return rep, fmt.Errorf("cannot store: %w", failed)
	}
	select {
	case err := <-scanned:
		if err != nil {
			return rep, errors.New("cannot read input")
		}
	default: // stopped before the input ended
	}
	return rep, nil
}
