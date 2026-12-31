package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	bind     = "127.0.0.1"
	exporter = "127.0.0.2"
	socket   = "0100007F:0807" // 127.0.0.1:2055 as /proc/net/udp shows it
	project  = "flowwatch-bench"
)

// target is a running collector.
type target struct {
	pid  int
	stop func() error

	mu    sync.Mutex
	total counts
	lag   time.Duration // longest time from the end of a window to reading its row
	bad   error
}

func environment() []string {
	return append(os.Environ(), "FLOWWATCH_BIND="+bind, "FLOWWATCH_EXPORTER="+exporter, "FLOWWATCH_INTERVAL=1s")
}

// startLocal runs a collector binary without Docker.
func startLocal(binary string) (*target, error) {
	cmd := exec.Command(binary)
	cmd.Env = environment()
	cmd.Stderr = os.Stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	t := &target{pid: cmd.Process.Pid}
	done := t.follow(out)
	t.stop = func() error {
		cmd.Process.Signal(os.Interrupt)
		<-done
		return cmd.Wait()
	}
	return t, t.ready()
}

// startCompose runs the service from the repository's Compose file, with its
// memory limit and its own project name.
func startCompose(root string) (*target, error) {
	compose := func(args ...string) *exec.Cmd {
		cmd := exec.Command("docker", append([]string{"compose", "--progress", "quiet", "--env-file", os.DevNull, "-p", project, "-f", filepath.Join(root, "compose.yaml")}, args...)...)
		cmd.Env = environment()
		cmd.Stderr = os.Stderr
		return cmd
	}
	down := func() error { return compose("down", "--rmi", "local", "--timeout", "5").Run() }
	if err := compose("up", "-d", "--build", "--quiet-build", "collector").Run(); err != nil {
		return nil, errors.Join(err, down())
	}
	id, err := compose("ps", "-q", "collector").Output()
	if err != nil {
		return nil, errors.Join(err, down())
	}
	text, err := exec.Command("docker", "inspect", "-f", "{{.State.Pid}}", strings.TrimSpace(string(id))).Output()
	if err != nil {
		return nil, errors.Join(err, down())
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(text)))
	if err != nil || pid == 0 {
		return nil, errors.Join(errors.New("the collector container is not running"), down())
	}
	logs := compose("logs", "-f", "--no-log-prefix", "collector")
	out, err := logs.StdoutPipe()
	if err != nil {
		return nil, errors.Join(err, down())
	}
	if err := logs.Start(); err != nil {
		return nil, errors.Join(err, down())
	}
	t := &target{pid: pid}
	done := t.follow(out)
	t.stop = func() error {
		err := down()
		<-done
		logs.Wait()
		return err
	}
	return t, t.ready()
}

func (t *target) follow(out io.Reader) chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		lines := bufio.NewScanner(out)
		for lines.Scan() {
			var row struct {
				Schema int       `json:"schema"`
				End    time.Time `json:"end_utc"`
				counts
			}
			err := json.Unmarshal(lines.Bytes(), &row)
			t.mu.Lock()
			if err != nil || row.Schema != 1 {
				t.bad = errors.New("the collector printed something other than summary v1")
			}
			t.total.add(row.counts)
			t.lag = max(t.lag, time.Since(row.End))
			t.mu.Unlock()
		}
	}()
	return done
}

func (t *target) ready() error {
	for range 100 {
		if _, err := readSocket(); err == nil {
			return nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	return errors.Join(errors.New("the collector did not open its port"), t.stop())
}

func (t *target) totals() (counts, time.Duration, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.total, t.lag, t.bad
}

type socketState struct {
	queued uint64 // bytes waiting, counted the way the kernel charges them
	drops  uint64 // datagrams dropped since the socket opened
}

func readSocket() (socketState, error) {
	b, err := os.ReadFile("/proc/net/udp")
	if err != nil {
		return socketState{}, err
	}
	return parseSocket(b, socket)
}

func parseSocket(table []byte, local string) (s socketState, err error) {
	for _, line := range strings.Split(string(table), "\n") {
		f := strings.Fields(line)
		if len(f) < 13 || f[1] != local {
			continue
		}
		_, rx, _ := strings.Cut(f[4], ":")
		if s.queued, err = strconv.ParseUint(rx, 16, 64); err != nil {
			return s, err
		}
		s.drops, err = strconv.ParseUint(f[len(f)-1], 10, 64)
		return s, err
	}
	return s, errors.New("no such socket")
}

// cpu returns the processor time a process has used, in 10 ms steps.
func (t *target) cpu() (time.Duration, error) {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", t.pid))
	if err != nil {
		return 0, errors.New("the collector is no longer running")
	}
	f := strings.Fields(string(b[bytes.LastIndexByte(b, ')')+1:]))
	user, err1 := strconv.Atoi(f[11])
	system, err2 := strconv.Atoi(f[12])
	return time.Duration(user+system) * 10 * time.Millisecond, errors.Join(err1, err2)
}

// peakMemory returns the most resident memory a process has used, in KiB.
func (t *target) peakMemory() (int, error) {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", t.pid))
	if err != nil {
		return 0, errors.New("the collector is no longer running")
	}
	for _, line := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(line, "VmHWM:"); ok {
			return strconv.Atoi(strings.Fields(v)[0])
		}
	}
	return 0, errors.New("no memory figure")
}
