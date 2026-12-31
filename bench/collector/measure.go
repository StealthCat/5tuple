package main

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	listenIP, senderIP = "127.0.0.1", "127.0.0.2"
	port               = 2055
	clockTicks         = 100 // USER_HZ, fixed at 100 on Linux for /proc
)

// socketState is one line of /proc/net/udp.
type socketState struct {
	queued uint64 // bytes of kernel memory, not payload
	drops  uint64
}

func parseSocket(table, ip string, port int) (socketState, bool) {
	a := net.ParseIP(ip).To4()
	want := fmt.Sprintf("%02X%02X%02X%02X:%04X", a[3], a[2], a[1], a[0], port)
	for _, line := range strings.Split(table, "\n") {
		f := strings.Fields(line)
		if len(f) < 13 || f[1] != want {
			continue
		}
		_, rx, _ := strings.Cut(f[4], ":")
		queued, err1 := strconv.ParseUint(rx, 16, 64)
		drops, err2 := strconv.ParseUint(f[12], 10, 64)
		return socketState{queued, drops}, err1 == nil && err2 == nil
	}
	return socketState{}, false
}

func readSocket(port int) (socketState, bool) {
	b, err := os.ReadFile("/proc/net/udp")
	if err != nil {
		return socketState{}, false
	}
	return parseSocket(string(b), listenIP, port)
}

type row struct {
	End       time.Time `json:"end_utc"`
	Datagrams uint64    `json:"datagrams"`
	Rejected  uint64    `json:"rejected"`
	Invalid   uint64    `json:"invalid"`
	Missing   uint64    `json:"missing_template"`
	counts
}

// target is a running collector.
type target struct {
	cmd       *exec.Cmd
	container string
	pid       int
	rows      []row
	rowLag    time.Duration // worst delay from window end to the row arriving here
	done      chan error
}

func start(binary, image string) (*target, error) {
	settings := []string{"FLOWWATCH_BIND=" + listenIP, "FLOWWATCH_EXPORTER=" + senderIP, "FLOWWATCH_INTERVAL=1s"}
	t := &target{done: make(chan error, 1)}
	if image != "" {
		// The same limits as compose.yaml.
		t.container = fmt.Sprintf("flowwatch-bench-%d", os.Getpid())
		args := []string{"run", "--rm", "--name", t.container, "--network", "host", "--read-only", "--cap-drop", "ALL",
			"--security-opt", "no-new-privileges:true", "--memory", "256m", "--pids-limit", "64"}
		for _, s := range settings {
			args = append(args, "-e", s)
		}
		t.cmd = exec.Command("docker", append(args, image)...)
	} else {
		t.cmd = exec.Command(binary)
		t.cmd.Env = append(os.Environ(), settings...)
	}
	t.cmd.Stderr = os.Stderr
	out, err := t.cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := t.cmd.Start(); err != nil {
		return nil, err
	}
	go func() {
		readErr := t.read(out)
		t.done <- errors.Join(readErr, t.cmd.Wait())
	}()
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if _, ok := readSocket(port); ok {
			break
		}
		if time.Now().After(deadline) {
			t.kill()
			return nil, errors.New("collector did not open its socket")
		}
	}
	t.pid = t.cmd.Process.Pid
	if t.container != "" {
		out, err := exec.Command("docker", "inspect", "-f", "{{.State.Pid}}", t.container).Output()
		if err == nil {
			t.pid, err = strconv.Atoi(strings.TrimSpace(string(out)))
		}
		if err != nil {
			t.kill()
			return nil, err
		}
	}
	return t, nil
}

func (t *target) read(r io.Reader) error {
	s := bufio.NewScanner(r)
	for s.Scan() {
		now := time.Now()
		var x row
		if err := json.Unmarshal(s.Bytes(), &x); err != nil {
			return fmt.Errorf("bad summary row: %w", err)
		}
		t.rows = append(t.rows, x)
		t.rowLag = max(t.rowLag, now.Sub(x.End))
	}
	return s.Err()
}

// stop ends the collector and waits for its final row. t.rows is safe to read after.
func (t *target) stop() error {
	if t.container != "" {
		if err := exec.Command("docker", "stop", "-t", "10", t.container).Run(); err != nil {
			return err
		}
	} else if err := t.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		return err
	}
	return <-t.done
}

func (t *target) kill() {
	if t.container != "" {
		_ = exec.Command("docker", "rm", "-f", t.container).Run()
	} else {
		_ = t.cmd.Process.Kill()
	}
	<-t.done
}

func (t *target) cpu() (time.Duration, error) {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", t.pid))
	if err != nil {
		return 0, err
	}
	return parseCPU(string(b))
}

func parseCPU(stat string) (time.Duration, error) {
	f := strings.Fields(stat[strings.LastIndex(stat, ")")+1:])
	if len(f) < 13 {
		return 0, errors.New("unexpected /proc stat format")
	}
	user, err1 := strconv.ParseInt(f[11], 10, 64)
	system, err2 := strconv.ParseInt(f[12], 10, 64)
	return time.Duration(user+system) * time.Second / clockTicks, errors.Join(err1, err2)
}

func (t *target) peakRSS() uint64 {
	b, _ := os.ReadFile(fmt.Sprintf("/proc/%d/status", t.pid))
	for _, line := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(line, "VmHWM:"); ok {
			kb, _ := strconv.ParseUint(strings.TrimSpace(strings.TrimSuffix(v, "kB")), 10, 64)
			return kb * 1024
		}
	}
	return 0
}

// generator sends one mix from one socket, keeping the sequence number honest:
// the collector treats a jump as an exporter restart.
type generator struct {
	conn     *net.UDPConn
	mix      mix
	sequence uint32
	template uint64 // template messages sent
	data     uint64 // data messages sent
	pending  int    // template messages left in the current refresh
	failed   uint64
	buf      []byte
}

func newGenerator(m mix, to int) (*generator, error) {
	conn, err := net.DialUDP("udp4", &net.UDPAddr{IP: net.ParseIP(senderIP)}, &net.UDPAddr{IP: net.ParseIP(listenIP), Port: to})
	if err != nil {
		return nil, err
	}
	return &generator{conn: conn, mix: m, pending: len(m.templates), buf: make([]byte, 0, 65535)}, nil
}

// announce sends the pending templates. It stops at the first failure, because
// data without its template would measure nothing useful.
func (g *generator) announce() error {
	for g.pending > 0 {
		g.send()
		if g.failed > 0 {
			return errors.New("cannot send templates to the collector")
		}
	}
	return nil
}

func (g *generator) sent() uint64 { return g.template + g.data }

func (g *generator) send() {
	var b []byte
	isTemplate := g.pending > 0
	if isTemplate {
		b = g.mix.templates[len(g.mix.templates)-g.pending]
	} else {
		b = g.mix.data[g.data%uint64(len(g.mix.data))]
	}
	b = append(g.buf[:0], b...)
	binary.BigEndian.PutUint32(b[8:], g.sequence)
	if _, err := g.conn.Write(b); err != nil {
		g.failed++
		return
	}
	if isTemplate {
		g.template++
		g.pending--
		return
	}
	g.data++
	g.sequence += g.mix.sequenceStep
	if g.data%refreshEvery == 0 {
		g.pending = len(g.mix.templates)
	}
}

// burst sends n datagrams as fast as possible.
func (g *generator) burst(n uint64) time.Duration {
	began := time.Now()
	for range n {
		g.send()
	}
	return time.Since(began)
}

// maxCatchUp is how late the generator may run before it gives up lost time.
// Sending a long backlog at once would overflow the collector's buffer and look
// like a collector loss.
const maxCatchUp = 500 * time.Microsecond

// steady paces datagrams evenly. It returns the time taken and the longest stall.
// After a stall the schedule slips, which lowers the rate actually sent.
func (g *generator) steady(rate float64, d time.Duration) (took, behind time.Duration) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	total := uint64(rate * d.Seconds())
	began := time.Now()
	schedule := began
	for i := uint64(0); i < total; {
		due := time.Duration(float64(i) / rate * float64(time.Second))
		late := time.Since(schedule) - due
		if late < 0 {
			if late < -200*time.Microsecond {
				time.Sleep(-late - 100*time.Microsecond)
			}
			continue
		}
		behind = max(behind, late)
		if late > maxCatchUp {
			schedule = schedule.Add(late)
		}
		g.send()
		i++
	}
	return time.Since(began), behind
}

// flood sends as fast as possible for d.
func (g *generator) flood(d time.Duration) time.Duration {
	began := time.Now()
	for time.Since(began) < d {
		for range 32 {
			g.send()
		}
	}
	return time.Since(began)
}

// watcher samples the collector's receive queue.
type watcher struct {
	quit chan struct{}
	wg   sync.WaitGroup
	sum  uint64
	n    uint64
	peak uint64
}

func watch() *watcher {
	w := &watcher{quit: make(chan struct{})}
	w.wg.Add(1)
	go func() {
		defer w.wg.Done()
		tick := time.NewTicker(2 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-w.quit:
				return
			case <-tick.C:
				if s, ok := readSocket(port); ok {
					w.sum += s.queued
					w.n++
					w.peak = max(w.peak, s.queued)
				}
			}
		}
	}()
	return w
}

func (w *watcher) stop() (mean float64, peak uint64) {
	close(w.quit)
	w.wg.Wait()
	return float64(w.sum) / float64(max(w.n, 1)), w.peak
}

// drain waits for the collector to empty its queue.
func drain() (time.Duration, error) {
	began := time.Now()
	for time.Since(began) < 20*time.Second {
		if s, ok := readSocket(port); !ok {
			return 0, errors.New("collector socket disappeared")
		} else if s.queued == 0 {
			took := time.Since(began)
			time.Sleep(20 * time.Millisecond) // let the last datagram finish decoding
			return took, nil
		}
		time.Sleep(100 * time.Microsecond)
	}
	return 0, errors.New("collector did not drain its queue in 20 s")
}

// calibrate measures the generator against a socket nobody reads: its top send
// rate, how much kernel memory one datagram uses, and how many fit in the buffer.
func calibrate(m mix) (rate, memory float64, fit uint64, err error) {
	sink, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.ParseIP(listenIP)})
	if err != nil {
		return 0, 0, 0, err
	}
	defer sink.Close()
	at := sink.LocalAddr().(*net.UDPAddr).Port
	g, err := newGenerator(m, at)
	if err != nil {
		return 0, 0, 0, err
	}
	defer g.conn.Close()
	g.pending = 0
	g.burst(50)
	s, ok := readSocket(at)
	if !ok || s.queued == 0 {
		return 0, 0, 0, errors.New("cannot read /proc/net/udp; this benchmark needs Linux")
	}
	memory = float64(s.queued) / 50
	g.burst(20000)
	s, _ = readSocket(at)
	fit = g.sent() - s.drops
	before := g.sent()
	took := g.flood(500 * time.Millisecond)
	return float64(g.sent()-before) / took.Seconds(), memory, fit, nil
}
