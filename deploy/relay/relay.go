//go:build linux

package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"syscall"
	"time"
)

// limits bound what waits for a reader that has stopped reading.
type limits struct {
	windows, bytes, line int
	age                  time.Duration // from the end of the window
	stop                 time.Duration // to hand over the rest and end the program
}

var defaults = limits{windows: 64, bytes: 256 << 10, line: 64 << 10, age: 10 * time.Minute, stop: 2 * time.Second}

type reason int

const (
	full reason = iota
	aged
	long
	invalid
	stopped
	reasons
)

var names = [reasons]string{"full", "age", "long", "invalid", "stop"}

type window struct {
	line     []byte
	deadline time.Time // has a monotonic reading, so setting the clock back does not extend it
}

// relay holds complete summary lines. One goroutine owns it and nothing in it waits.
type relay struct {
	limits
	pipe      *pipe
	queue     []window
	out       *window // in the pipe, not read yet
	rest      []byte  // of out, still to be written
	written   int     // of out, in the pipe or already read
	received  int
	delivered int
	dropped   [reasons]int
}

func (r *relay) held() (n, bytes int) {
	for _, w := range r.queue {
		bytes += len(w.line)
	}
	n = len(r.queue)
	if r.out != nil {
		n, bytes = n+1, bytes+len(r.out.line)
	}
	return
}

func (r *relay) drop(why reason) { r.dropped[why]++ }

func (r *relay) admit(line []byte, now time.Time) {
	r.received++
	if len(line) > r.line {
		r.drop(long)
		return
	}
	var head struct {
		End time.Time `json:"end_utc"`
	}
	if len(line) == 0 || line[len(line)-1] != '\n' || json.Unmarshal(line, &head) != nil || head.End.IsZero() {
		r.drop(invalid)
		return
	}
	left := r.age - max(0, now.Sub(head.End))
	if left <= 0 {
		r.drop(aged)
		return
	}
	r.queue = append(r.queue, window{line, now.Add(left)})
	for n, size := r.held(); len(r.queue) > 0 && (n > r.windows || size > r.bytes); n, size = r.held() {
		r.queue = r.queue[1:]
		r.drop(full)
	}
}

// step moves what it can without waiting: confirms, expires, and writes the next window once the pipe is empty.
func (r *relay) step(now time.Time) error {
	keep := r.queue[:0]
	for _, w := range r.queue {
		if now.Before(w.deadline) {
			keep = append(keep, w)
		} else {
			r.drop(aged)
		}
	}
	clear(r.queue[len(keep):])
	r.queue = keep
	for {
		if r.out != nil {
			if !now.Before(r.out.deadline) {
				if err := r.takeBack(aged); err != nil {
					return err
				}
				continue
			}
			if err := r.write(); err != nil {
				return err
			}
			if n, err := r.pipe.unread(); err != nil || n > 0 || len(r.rest) > 0 {
				return err
			}
			r.delivered++
			r.out = nil
		}
		if len(r.queue) == 0 {
			return nil
		}
		// At most one window is in the pipe. Otherwise the kernel would keep hours of them past their age.
		if n, err := r.pipe.unread(); err != nil || n > 0 {
			return err
		}
		next := r.queue[0]
		r.queue = r.queue[1:]
		r.out, r.rest, r.written = &next, next.line, 0
	}
}

func (r *relay) write() error {
	for len(r.rest) > 0 {
		n, err := r.pipe.write(r.rest)
		r.rest, r.written = r.rest[n:], r.written+n
		if err != nil || n == 0 {
			return err
		}
	}
	return nil
}

// takeBack removes the window that is in the pipe, unless the reader got it in the meantime.
func (r *relay) takeBack(why reason) error {
	got, err := r.pipe.drain()
	if err != nil {
		return err
	}
	taken := r.written - len(got)
	if taken > 0 && len(got)+len(r.rest) == 0 {
		r.delivered++ // read completely just before this
		r.out = nil
		return nil
	}
	if taken > 0 {
		// The reader has the first part. End that line, so that the next window is not glued to it.
		if _, err := r.pipe.write([]byte{'\n'}); err != nil {
			return err
		}
	}
	r.drop(why)
	r.out = nil
	return nil
}

// abandon gives up on everything that is left.
func (r *relay) abandon() error {
	r.dropped[stopped] += len(r.queue)
	r.queue = nil
	if r.out != nil {
		return r.takeBack(stopped)
	}
	return nil
}

func (r *relay) String() string {
	n, size := r.held()
	s := fmt.Sprintf("relay: received=%d delivered=%d held=%d held_bytes=%d", r.received, r.delivered, n, size)
	for i, name := range names {
		s += fmt.Sprintf(" dropped_%s=%d", name, r.dropped[i])
	}
	return s
}

// lines sends every line of in, and never more than one byte over the limit of a longer one.
func lines(in io.Reader, limit int, to chan<- []byte) {
	defer close(to)
	b := bufio.NewReaderSize(in, 4<<10)
	var line []byte
	for {
		part, err := b.ReadSlice('\n')
		line = append(line, part[:min(len(part), limit+1-len(line))]...)
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if len(line) > 0 {
			to <- line
			line = nil
		}
		if err != nil {
			return
		}
	}
}

// run starts the program, relays its output to the pipe and returns its exit code.
func run(l limits, path string, args []string, signals <-chan os.Signal, logger *log.Logger) (int, error) {
	p, err := openPipe(path)
	if err != nil {
		return 1, err
	}
	defer p.close()
	r := &relay{limits: l, pipe: p}
	// A window left by a relay that was killed is used or expires like any other.
	if old, err := p.drain(); err != nil {
		return 1, err
	} else if len(old) > 0 {
		r.admit(old, time.Now())
	}

	out, in, err := os.Pipe()
	if err != nil {
		return 1, err
	}
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Stdout, cmd.Stderr = in, os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	if err := cmd.Start(); err != nil {
		return 1, errors.New("cannot start the program")
	}
	in.Close()
	defer out.Close()
	arrived, ended := make(chan []byte), make(chan struct{})
	go lines(out, l.line, arrived)
	go func() { cmd.Wait(); close(ended) }()

	const fast, slow = 20 * time.Millisecond, 250 * time.Millisecond
	pause, tick := fast, time.NewTimer(fast)
	var giveUp, kill <-chan time.Time
	bound := func() {
		if giveUp == nil {
			kill, giveUp = time.After(l.stop*9/10), time.After(l.stop)
		}
	}
	logged, last := time.Now(), 0
	exited, over := false, false
	for !over {
		moved := r.received + r.delivered
		select {
		case line, ok := <-arrived:
			if ok {
				r.admit(line, time.Now())
			} else {
				arrived = nil
			}
		case <-tick.C:
		case <-ended:
			ended, exited = nil, true
			bound()
		case <-signals:
			bound()
			cmd.Process.Signal(syscall.SIGTERM)
		case <-kill:
			kill = nil
			if !exited {
				cmd.Process.Kill()
			}
		case <-giveUp:
			over = true
		}
		if err := r.step(time.Now()); err != nil {
			cmd.Process.Kill()
			return 1, err
		}
		if n, _ := r.held(); n == 0 && exited && arrived == nil {
			over = true
		}
		if pause = min(pause*2, slow); r.received+r.delivered != moved {
			pause = fast
		}
		tick.Reset(pause)
		lost := r.received - r.delivered
		if n, _ := r.held(); lost-n != last && time.Since(logged) >= time.Minute || time.Since(logged) >= time.Hour {
			last, logged = lost-n, time.Now()
			logger.Print(r)
		}
	}
	err = r.abandon()
	logger.Print(r)
	if !exited {
		cmd.Process.Kill()
		<-ended
	}
	code := cmd.ProcessState.ExitCode()
	if s, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); ok && s.Signaled() {
		code = 128 + int(s.Signal())
	}
	return code, err
}
