// Command collector benchmarks the FlowWatch collector with synthetic IPFIX over
// loopback. It needs Linux and a free UDP port 2055. See README.md.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// result describes one run against a fresh collector process.
type result struct {
	Mix           string  `json:"mix"`
	Kind          string  `json:"kind"`
	TargetRate    float64 `json:"target_datagrams_per_second,omitempty"`
	SentRate      float64 `json:"sent_datagrams_per_second"`
	RecordRate    float64 `json:"sent_records_per_second"`
	Seconds       float64 `json:"send_seconds"`
	Sent          uint64  `json:"sent_datagrams"`
	SendErrors    uint64  `json:"send_errors"`
	Received      uint64  `json:"received_datagrams"`
	KernelDrops   uint64  `json:"kernel_drops"`
	RecoveryDrops uint64  `json:"recovery_drops"`
	RecoveryFails uint64  `json:"recovery_send_errors"`
	SentRecords   uint64  `json:"sent_records"`
	Decoded       uint64  `json:"decoded_records"`
	// Accounted: the collector's counters match what was sent, less kernel drops.
	Accounted     bool    `json:"accounted"`
	Mismatch      string  `json:"mismatch,omitempty"`
	CPUCores      float64 `json:"cpu_cores"`
	PeakRSSMiB    float64 `json:"peak_rss_mib"`
	QueueMeanMS   float64 `json:"queue_delay_mean_ms"`
	QueuePeakMS   float64 `json:"queue_delay_peak_ms"`
	DrainMS       float64 `json:"drain_ms"`
	RowLagMS      float64 `json:"row_lag_max_ms"`
	PacingLagMS   float64 `json:"generator_max_stall_ms"`
	GeneratorSlow bool    `json:"generator_limited"`
}

// recovered reports whether a load sent after the queue emptied got through whole.
func (r result) recovered() bool { return r.RecoveryDrops == 0 && r.RecoveryFails == 0 }

func (r result) clean() bool {
	return r.Accounted && r.KernelDrops == 0 && r.SendErrors == 0 && !r.GeneratorSlow
}

type mixReport struct {
	Mix             string   `json:"mix"`
	About           string   `json:"about"`
	DatagramBytes   int      `json:"datagram_bytes"`
	RecordsEach     uint64   `json:"records_per_datagram"`
	GeneratorRate   float64  `json:"generator_max_datagrams_per_second"`
	BufferDatagrams uint64   `json:"receive_buffer_datagrams"`
	LosslessTarget  float64  `json:"lossless_target_datagrams_per_second"`
	LosslessRate    float64  `json:"lossless_sent_datagrams_per_second"`
	LosslessRecords float64  `json:"lossless_sent_records_per_second"`
	LosslessBurst   uint64   `json:"largest_lossless_burst"`
	Results         []result `json:"results"`
}

type bench struct {
	binary, image string
	trial, soak   time.Duration
	steps         int
	bursts        int // repeats of each burst size, all of which must be lossless
}

// phase sends traffic and returns the time taken and the generator's worst lag.
type phase func(*generator) (took, behind time.Duration)

func steady(rate float64, d time.Duration) phase {
	return func(g *generator) (time.Duration, time.Duration) { return g.steady(rate, d) }
}

func flood(d time.Duration) phase {
	return func(g *generator) (time.Duration, time.Duration) { return g.flood(d), 0 }
}

func burst(n uint64) phase {
	return func(g *generator) (time.Duration, time.Duration) { return g.burst(n), 0 }
}

// run measures load on a fresh collector. If recovery is set it follows once the
// queue is empty; anything dropped then means the collector had not recovered.
func (b *bench) run(m mix, memory float64, kind string, rate float64, load, recovery phase) (result, error) {
	r := result{Mix: m.Name, Kind: kind, TargetRate: rate}
	t, err := start(b.binary, b.image)
	if err != nil {
		return r, err
	}
	fail := func(err error) (result, error) {
		t.kill()
		return r, err
	}
	g, err := newGenerator(m, port)
	if err != nil {
		return fail(err)
	}
	defer g.conn.Close()
	if err := g.announce(); err != nil { // not part of the load
		return fail(err)
	}
	if _, err := drain(); err != nil {
		return fail(err)
	}
	cpu0, err := t.cpu()
	if err != nil {
		return fail(err)
	}

	before, dataBefore := g.sent(), g.data
	w := watch()
	took, behind := load(g)
	mean, peak := w.stop()
	inLoad, dataInLoad := g.sent()-before, g.data-dataBefore
	waited, err := drain()
	if err != nil {
		return fail(err)
	}
	cpu1, err := t.cpu()
	if err != nil {
		return fail(err)
	}
	s, _ := readSocket(port)
	r.KernelDrops = s.drops
	if recovery != nil {
		failed := g.failed
		recovery(g)
		r.RecoveryFails = g.failed - failed
		if _, err := drain(); err != nil {
			return fail(err)
		}
		s, _ = readSocket(port)
		r.RecoveryDrops = s.drops - r.KernelDrops
	}
	r.PeakRSSMiB = float64(t.peakRSS()) / (1 << 20)
	if err := t.stop(); err != nil {
		return r, fmt.Errorf("collector did not stop cleanly: %w", err)
	}

	var got counts
	var bad uint64
	for _, x := range t.rows {
		r.Received += x.Datagrams
		bad += x.Rejected + x.Invalid + x.Missing
		got = got.plus(x.counts)
	}
	r.Sent, r.SendErrors = g.sent(), g.failed
	r.SentRecords, r.Decoded = m.expected(g.template, g.data).Records, got.Records
	sent := tally{g.template, g.data, r.KernelDrops + r.RecoveryDrops}
	if err := m.verify(sent, r.Received, got); err != nil {
		r.Mismatch = err.Error()
	} else if bad > 0 {
		r.Mismatch = fmt.Sprintf("%d datagrams rejected, invalid or missing a template", bad)
	}
	r.Accounted = r.Mismatch == ""
	r.Seconds = took.Seconds()
	r.SentRate = float64(inLoad) / r.Seconds
	r.RecordRate = float64(dataInLoad*m.perData.Records) / r.Seconds
	r.GeneratorSlow = rate > 0 && r.SentRate < 0.98*rate
	r.CPUCores = (cpu1 - cpu0).Seconds() / (took + waited).Seconds()
	// Little's law: delay = datagrams queued / rate at which they are taken off.
	if served := float64(inLoad-r.KernelDrops) / (took + waited).Seconds(); served > 0 {
		r.QueueMeanMS = mean / memory / served * 1000
		r.QueuePeakMS = float64(peak) / memory / served * 1000
	}
	r.DrainMS = waited.Seconds() * 1000
	r.RowLagMS = t.rowLag.Seconds() * 1000
	r.PacingLagMS = behind.Seconds() * 1000
	return r, nil
}

func (b *bench) measure(m mix) (mixReport, error) {
	rep := mixReport{Mix: m.Name, About: m.About, DatagramBytes: len(m.data[0]), RecordsEach: m.perData.Records}
	rate, memory, fit, err := calibrate(m)
	if err != nil {
		return rep, err
	}
	rep.GeneratorRate, rep.BufferDatagrams = rate, fit
	fmt.Printf("\n%s: %s\n  %d-byte datagrams; generator alone sends %.0f/s; receive buffer holds %d\n",
		m.Name, m.About, rep.DatagramBytes, rate, fit)
	run := func(kind string, rate float64, load, recovery phase) (result, error) {
		r, err := b.run(m, memory, kind, rate, load, recovery)
		if err == nil {
			rep.Results = append(rep.Results, r)
			fmt.Printf("  %-11s target %7.0f/s sent %7.0f/s datagrams %8d drops %7d+%d accounted %-5v cpu %.2f rss %5.1f MiB queue %6.2f/%6.2f ms drain %6.2f ms gen-stall %5.2f ms\n",
				kind, r.TargetRate, r.SentRate, r.Sent, r.KernelDrops, r.RecoveryDrops, r.Accounted, r.CPUCores, r.PeakRSSMiB, r.QueueMeanMS, r.QueuePeakMS, r.DrainMS, r.PacingLagMS)
		}
		return r, err
	}

	// Overload first: it bounds the search, and the collector must then recover.
	over, err := run("overload", 0, flood(b.trial), steady(1000, time.Second))
	if err != nil {
		return rep, err
	}
	low, high := 0.0, 1.2*float64(over.Received)/over.Seconds
	for range b.steps {
		mid := (low + high) / 2
		r, err := run("search", mid, steady(mid, b.trial), nil)
		if err != nil {
			return rep, err
		}
		if r.clean() {
			low = mid
		} else {
			high = mid
		}
	}
	// A short trial can be lucky, so back off until a longer one is lossless.
	for try := low; try > high/20; try *= 0.85 {
		r, err := run("soak", try, steady(try, b.soak), nil)
		if err != nil {
			return rep, err
		}
		if r.clean() {
			rep.LosslessTarget, rep.LosslessRate, rep.LosslessRecords = try, r.SentRate, r.RecordRate
			break
		}
	}
	if rep.LosslessTarget > 0 {
		half := rep.LosslessTarget / 2
		if _, err := run("half", half, steady(half, b.trial), nil); err != nil {
			return rep, err
		}
	}
	for _, n := range []uint64{50, 100, 250, 500, 1000, 2500, 10000} {
		for range b.bursts {
			r, err := run(fmt.Sprintf("burst-%d", n), 0, burst(n), steady(1000, 300*time.Millisecond))
			if err != nil {
				return rep, err
			}
			if !r.clean() {
				return rep, nil
			}
		}
		rep.LosslessBurst = n
	}
	return rep, nil
}

func firstLine(path, prefix string) string {
	b, _ := os.ReadFile(path)
	for _, line := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(line, prefix); ok {
			return strings.TrimSpace(strings.TrimLeft(v, "\t :"))
		}
	}
	return "unknown"
}

func output(name string, args ...string) string {
	b, err := exec.Command(name, args...).Output()
	if err != nil {
		return "unknown"
	}
	return strings.TrimSpace(string(b))
}

func main() {
	quick := flag.Bool("quick", false, "shorter trials; good for checking the tool, not for capacity figures")
	only := flag.String("mix", "", "run one traffic mix")
	image := flag.String("image", "", "benchmark this local Docker image under the compose.yaml limits, not a fresh local build")
	report := flag.String("report", "", "write results as JSON")
	flag.Parse()
	if err := benchmark(*quick, *only, *image, *report); err != nil {
		fmt.Fprintln(os.Stderr, "benchmark:", err)
		os.Exit(1)
	}
}

func benchmark(quick bool, only, image, report string) error {
	if runtime.GOOS != "linux" {
		return fmt.Errorf("needs Linux")
	}
	if _, used := readSocket(port); used {
		return fmt.Errorf("UDP %s:%d is in use; run on a disposable host", listenIP, port)
	}
	b := &bench{image: image, trial: 2 * time.Second, soak: 10 * time.Second, steps: 6, bursts: 5}
	if quick {
		b.trial, b.soak, b.steps, b.bursts = time.Second, 2*time.Second, 4, 2
	}
	if image == "" {
		dir, err := os.MkdirTemp("", "flowwatch-bench-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(dir)
		b.binary = filepath.Join(dir, "collector")
		// The flags match the Dockerfile.
		build := exec.Command("go", "build", "-mod=readonly", "-trimpath", "-o", b.binary, "github.com/StealthCat/FlowWatch/collector")
		build.Env = append(os.Environ(), "CGO_ENABLED=0")
		if out, err := build.CombinedOutput(); err != nil {
			return fmt.Errorf("build collector: %w\n%s", err, out)
		}
	}
	env := map[string]string{
		"commit": output("git", "rev-parse", "HEAD"), "uncommitted_changes": fmt.Sprint(output("git", "status", "--porcelain") != ""),
		"kernel": output("uname", "-r"), "cpu": firstLine("/proc/cpuinfo", "model name"), "cpus": fmt.Sprint(runtime.NumCPU()),
		"memory": firstLine("/proc/meminfo", "MemTotal"), "go": runtime.Version(),
		"rmem_default": firstLine("/proc/sys/net/core/rmem_default", ""), "subject": "local build",
	}
	if image != "" {
		env["subject"] = "image " + image
	}
	for _, k := range []string{"commit", "uncommitted_changes", "kernel", "cpu", "cpus", "memory", "go", "rmem_default", "subject"} {
		fmt.Printf("%-20s %s\n", k, env[k])
	}

	var reports []mixReport
	var problems []string
	for _, m := range mixes() {
		if only != "" && m.Name != only {
			continue
		}
		rep, err := b.measure(m)
		if err != nil {
			return fmt.Errorf("%s: %w", m.Name, err)
		}
		reports = append(reports, rep)
		if rep.LosslessRate == 0 {
			problems = append(problems, m.Name+": no lossless rate found")
		}
		for _, r := range rep.Results {
			if !r.Accounted {
				problems = append(problems, fmt.Sprintf("%s %s: %s", m.Name, r.Kind, r.Mismatch))
			}
			if !r.recovered() {
				problems = append(problems, fmt.Sprintf("%s %s: recovery not shown, %d drops and %d send errors after the queue drained",
					m.Name, r.Kind, r.RecoveryDrops, r.RecoveryFails))
			}
		}
	}
	if len(reports) == 0 {
		return fmt.Errorf("unknown mix %q", only)
	}

	fmt.Printf("\n| Mix | Lossless datagrams/s | Lossless records/s | CPU cores | Peak RSS | Lossless burst |\n| --- | --- | --- | --- | --- | --- |\n")
	for _, rep := range reports {
		var soak result
		for _, r := range rep.Results {
			if r.Kind == "soak" {
				soak = r
			}
		}
		fmt.Printf("| %s | %.0f | %.0f | %.2f | %.0f MiB | %d |\n", rep.Mix, rep.LosslessRate,
			rep.LosslessRecords, soak.CPUCores, soak.PeakRSSMiB, rep.LosslessBurst)
	}
	if report != "" {
		out, err := json.MarshalIndent(map[string]any{"environment": env, "quick": quick, "mixes": reports, "problems": problems}, "", "  ")
		if err != nil {
			return err
		}
		if err := os.WriteFile(report, append(out, '\n'), 0o644); err != nil {
			return err
		}
	}
	if len(problems) > 0 {
		return fmt.Errorf("%s", strings.Join(problems, "; "))
	}
	return nil
}
