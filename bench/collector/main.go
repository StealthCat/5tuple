// Command collector (in bench) loads a real FlowWatch collector with synthetic
// IPFIX over loopback and accounts for every datagram. Linux only.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
)

const recoveryRate = 1000

type options struct {
	root    string
	compose bool
	seconds int
	rates   []int
	bursts  []int
	mixes   []string
}

func main() {
	var o options
	var rates, bursts, names string
	flag.StringVar(&o.root, "root", ".", "repository root")
	flag.BoolVar(&o.compose, "compose", false, "run the Compose service instead of a local build")
	flag.IntVar(&o.seconds, "seconds", 2, "length of each steady step")
	flag.StringVar(&rates, "rates", "5000,20000,40000,80000", "steady rates in datagrams per second")
	flag.StringVar(&bursts, "bursts", "50,100,500,5000", "burst sizes in datagrams")
	flag.StringVar(&names, "mixes", "full,single,templates", "traffic mixes")
	flag.Parse()
	var err1, err2 error
	o.rates, err1 = numbers(rates)
	o.bursts, err2 = numbers(bursts)
	o.mixes = strings.Split(names, ",")
	err := errors.Join(err1, err2)
	if err == nil {
		err = run(o, os.Stdout)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func numbers(list string) (out []int, err error) {
	for _, s := range strings.Split(list, ",") {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > 1_000_000 {
			return nil, fmt.Errorf("%q is not a number from 1 to 1000000", s)
		}
		out = append(out, n)
	}
	return out, nil
}

func run(o options, w io.Writer) error {
	if runtime.GOOS != "linux" {
		return errors.New("this benchmark needs Linux")
	}
	if _, err := readSocket(); err == nil {
		return errors.New("127.0.0.1:2055 is already in use")
	}
	start := func() (*target, error) { return startCompose(o.root) }
	if !o.compose {
		dir, err := os.MkdirTemp("", "flowwatch-bench-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(dir)
		binary := filepath.Join(dir, "collector")
		build := exec.Command("go", "build", "-trimpath", "-o", binary, "./collector")
		build.Dir, build.Stderr = o.root, os.Stderr
		build.Env = append(os.Environ(), "CGO_ENABLED=0")
		if err := build.Run(); err != nil {
			return errors.New("cannot build the collector")
		}
		start = func() (*target, error) { return startLocal(binary) }
	}
	describe(o, w)
	var problems []error
	for _, m := range mixes {
		if slices.Contains(o.mixes, m.name) {
			fmt.Fprintf(w, "\n## Mix: %s\n\n%s\n", m.name, m.about)
			if err := bench(o, m.name, start, w); err != nil {
				problems = append(problems, fmt.Errorf("%s: %w", m.name, err))
			}
		}
	}
	return errors.Join(problems...)
}

// result is the account of one phase.
type result struct {
	offered   int // datagrams per second asked for, 0 for a burst
	took      time.Duration
	sent, got counts
	drops     uint64
	cpu       time.Duration
	meanQueue float64 // datagrams
	peakQueue float64
	drain     time.Duration // from the last send until the queue was empty
}

func (r result) rate() float64 { return float64(r.sent.Datagrams) / r.took.Seconds() }

// check fails on anything that loss before the socket does not explain.
func (r result) check() error {
	if r.got.Datagrams+r.drops != r.sent.Datagrams {
		return fmt.Errorf("%d datagrams unaccounted for", int64(r.sent.Datagrams-r.got.Datagrams-r.drops))
	}
	if r.got.Invalid+r.got.Rejected+r.got.Missing > 0 {
		return fmt.Errorf("collector reported %+v", r.got)
	}
	if r.drops == 0 && r.got != r.sent {
		return fmt.Errorf("counts differ: sent %+v, reported %+v", r.sent, r.got)
	}
	return nil
}

func bench(o options, mix string, start func() (*target, error), w io.Writer) (err error) {
	messages, err := generate(mix)
	if err != nil {
		return err
	}
	size := 0
	for _, m := range messages {
		size += len(m.bytes)
	}
	size /= len(messages)
	charge, err := queueCharge(messages[1].bytes)
	if err != nil {
		return err
	}
	t, err := start()
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, t.stop()) }()
	conn, err := net.DialUDP("udp4", &net.UDPAddr{IP: net.ParseIP(exporter)}, &net.UDPAddr{IP: net.ParseIP(bind), Port: 2055})
	if err != nil {
		return err
	}
	defer conn.Close()
	g := &generator{conn: conn, messages: messages}

	// Settle and teach the templates before measuring.
	if r, err := phase(t, g, charge, func() (time.Duration, error) { return g.steady(200, time.Second) }); err != nil {
		return err
	} else if err := r.check(); err != nil {
		return fmt.Errorf("warm-up: %w", err)
	} else if r.drops > 0 {
		return errors.New("warm-up: datagrams were dropped")
	}

	fmt.Fprintf(w, "\nAverage datagram: %d bytes, %.1f records. The kernel charges about %.0f bytes of buffer for each.\n", size, average(messages), charge)
	fmt.Fprintf(w, "\n| Offered /s | Sent /s | Records /s | Sent | Decoded | Kernel drops | CPU %% | CPU µs per datagram | Mean queue wait | Peak queue |\n|---|---|---|---|---|---|---|---|---|---|\n")
	for _, rate := range o.rates {
		r, err := phase(t, g, charge, func() (time.Duration, error) { return g.steady(rate, time.Duration(o.seconds)*time.Second) })
		if err != nil {
			return err
		}
		if err := r.check(); err != nil {
			return fmt.Errorf("%d/s: %w", rate, err)
		}
		note := ""
		if r.rate() < 0.98*float64(rate) {
			note = " (generator limit)"
		}
		decoded := float64(r.got.Datagrams) / r.took.Seconds()
		fmt.Fprintf(w, "| %d | %.0f%s | %.0f | %d | %d | %s | %.0f | %.1f | %s | %.0f |\n", rate, r.rate(), note,
			float64(r.got.Records)/r.took.Seconds(), r.sent.Datagrams, r.got.Datagrams, share(r.drops, r.sent.Datagrams),
			100*r.cpu.Seconds()/r.took.Seconds(), float64(r.cpu.Microseconds())/float64(r.got.Datagrams),
			wait(r.meanQueue, decoded), r.peakQueue)
		if note != "" {
			break // faster steps would measure the generator
		}
	}

	fmt.Fprintf(w, "\n| Burst | Sent /s | Decoded | Kernel drops | Drained after | Lost in the next second at %d/s |\n|---|---|---|---|---|---|\n", recoveryRate)
	for _, n := range o.bursts {
		r, err := phase(t, g, charge, func() (time.Duration, error) { return g.burst(n) })
		if err != nil {
			return err
		}
		if err := r.check(); err != nil {
			return fmt.Errorf("burst of %d: %w", n, err)
		}
		after, err := phase(t, g, charge, func() (time.Duration, error) { return g.steady(recoveryRate, time.Second) })
		if err != nil {
			return err
		}
		if err := after.check(); err != nil {
			return fmt.Errorf("after a burst of %d: %w", n, err)
		}
		fmt.Fprintf(w, "| %d | %.0f | %d | %s | %s | %d |\n", n, r.rate(), r.got.Datagrams, share(r.drops, r.sent.Datagrams), short(r.drain), after.drops)
	}
	memory, err := t.peakMemory()
	if err != nil {
		return err
	}
	_, lag, err := t.totals()
	fmt.Fprintf(w, "\nPeak resident memory: %.1f MiB. Slowest row: read %s after its window ended.\n", float64(memory)/1024, short(lag))
	return err
}

// phase sends, waits until the collector has reported everything that was not
// dropped, and returns the difference in every counter.
func phase(t *target, g *generator, charge float64, send func() (time.Duration, error)) (r result, err error) {
	gotBefore, _, _ := t.totals()
	sentBefore := g.sent
	socketBefore, err := readSocket()
	if err != nil {
		return r, err
	}
	cpuBefore, err := t.cpu()
	if err != nil {
		return r, err
	}

	stop := make(chan struct{})
	sampled := make(chan struct{})
	var sum, peak float64
	var samples int
	go func() {
		defer close(sampled)
		for {
			select {
			case <-stop:
				return
			case <-time.After(time.Millisecond):
			}
			if s, err := readSocket(); err == nil {
				sum, samples = sum+float64(s.queued), samples+1
				peak = max(peak, float64(s.queued))
			}
		}
	}()
	r.took, err = send()
	end := time.Now()
	close(stop)
	<-sampled
	if err != nil {
		return r, err
	}
	for {
		s, err := readSocket()
		if err != nil {
			return r, err
		}
		peak = max(peak, float64(s.queued))
		if s.queued == 0 {
			r.drain = time.Since(end)
			break
		}
	}
	cpuAfter, err := t.cpu()
	if err != nil {
		return r, err
	}
	r.cpu = cpuAfter - cpuBefore
	r.sent = g.sent.minus(sentBefore)
	r.peakQueue = peak / charge
	if samples > 0 {
		r.meanQueue = sum / float64(samples) / charge
	}
	// Rows arrive once a second. Allow a few in case the host is busy.
	for limit := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		s, err := readSocket()
		if err != nil {
			return r, err
		}
		total, _, err := t.totals()
		if err != nil {
			return r, err
		}
		r.got, r.drops = total.minus(gotBefore), s.drops-socketBefore.drops
		if r.got.Datagrams+r.drops >= r.sent.Datagrams || time.Now().After(limit) {
			return r, nil
		}
	}
}

// queueCharge measures how much receive buffer one datagram takes. The kernel
// counts its own overhead, so this is more than the datagram's size.
func queueCharge(datagram []byte) (float64, error) {
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.ParseIP("127.0.0.3")})
	if err != nil {
		return 0, err
	}
	defer conn.Close()
	port := conn.LocalAddr().(*net.UDPAddr).Port
	const n = 10
	for range n {
		if _, err := conn.WriteToUDP(datagram, conn.LocalAddr().(*net.UDPAddr)); err != nil {
			return 0, err
		}
	}
	table, err := os.ReadFile("/proc/net/udp")
	if err != nil {
		return 0, err
	}
	s, err := parseSocket(table, fmt.Sprintf("0300007F:%04X", port))
	if err != nil || s.queued == 0 {
		return 0, errors.New("cannot measure the receive buffer")
	}
	return float64(s.queued) / n, nil
}

func average(messages []message) float64 {
	var total counts
	for _, m := range messages {
		total.add(m.want)
	}
	return float64(total.Records) / float64(len(messages))
}

// wait estimates how long a datagram sat in the queue: the number waiting
// divided by the rate they are taken out.
func wait(queued, rate float64) string {
	return short(time.Duration(queued / rate * float64(time.Second)))
}

func share(n, of uint64) string {
	if n == 0 {
		return "0"
	}
	return fmt.Sprintf("%d (%.1f%%)", n, 100*float64(n)/float64(of))
}

func short(d time.Duration) string {
	if d < time.Millisecond {
		return fmt.Sprintf("%d µs", d.Microseconds())
	}
	return fmt.Sprintf("%.1f ms", float64(d.Microseconds())/1000)
}

func describe(o options, w io.Writer) {
	first := func(path, prefix string) string {
		b, _ := os.ReadFile(path)
		for _, line := range strings.Split(string(b), "\n") {
			if v, ok := strings.CutPrefix(line, prefix); ok {
				return strings.TrimSpace(strings.TrimLeft(v, "\t :"))
			}
		}
		return "unknown"
	}
	output := func(name string, args ...string) string {
		cmd := exec.Command(name, args...)
		cmd.Dir = o.root
		b, err := cmd.Output()
		if err != nil {
			return "unknown"
		}
		return strings.TrimSpace(string(b))
	}
	fmt.Fprintf(w, "| | |\n|---|---|\n")
	row := func(k, v string) { fmt.Fprintf(w, "| %s | %s |\n", k, v) }
	row("Processor", fmt.Sprintf("%s, %d CPUs", first("/proc/cpuinfo", "model name"), runtime.NumCPU()))
	row("Memory", first("/proc/meminfo", "MemTotal:"))
	row("Kernel", first("/proc/sys/kernel/osrelease", ""))
	row("Go", output("go", "env", "GOVERSION"))
	row("Commit", output("git", "rev-parse", "--short", "HEAD"))
	if o.compose {
		row("Collector", "Compose service, Docker "+output("docker", "version", "-f", "{{.Server.Version}}")+", Compose "+output("docker", "compose", "version", "--short"))
	} else {
		row("Collector", "local build, no memory limit")
	}
	row("Receive buffer", first("/proc/sys/net/core/rmem_default", "")+" bytes (net.core.rmem_default)")
	row("Steady step", fmt.Sprintf("%d s", o.seconds))
}
