//go:build linux

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestPipeline runs the collector image, the real writer and a disposable
// ClickHouse. No container has a network: the writer shares ClickHouse's
// loopback, and the exporter the collector's. Collector and writer are different
// users that share only the socket directory, through a group of its own.
//
// Every record is numbered in its byte count, so the database shows exactly
// which ones arrived. Rows are counted before maintenance, which would hide a
// second delivery.
//
//	docker build -t flowwatch-check .
//	(cd services/writer && CGO_ENABLED=0 go build -o /tmp/flowwatch-store .)
//	sudo env CGO_ENABLED=0 FLOWWATCH_IMAGE=flowwatch-check FLOWWATCH_STORE=/tmp/flowwatch-store \
//	  go test -count=1 -v -parallel 10 -run TestPipeline ./collector
func TestPipeline(t *testing.T) {
	image, store := os.Getenv("FLOWWATCH_IMAGE"), os.Getenv("FLOWWATCH_STORE")
	if store == "" {
		t.Skip("set FLOWWATCH_IMAGE to a collector image and FLOWWATCH_STORE to a static flowwatch-store")
	}
	if image == "" || !filepath.IsAbs(store) || os.Getuid() != 0 {
		t.Fatal("needs FLOWWATCH_IMAGE, an absolute FLOWWATCH_STORE, and root to own the socket directory")
	}
	exporter := 0xfe0000
	// Cases in one group share a database, each with its own exporter.
	for group, cases := range map[string][]pipelineCase{
		"shared": {
			{"N1 every row once", (*pipeline).delivery}, {"N2 summaries", (*pipeline).summaries}, {"access", (*pipeline).access},
			{"X1 no writer for 60 s", (*pipeline).expireInCollector}, {"X2 writer paused for 60 s", (*pipeline).expireInSocket},
			{"S1 writer paused 20 s", func(p *pipeline) { p.stall(20) }}, {"S1 writer paused 40 s", func(p *pipeline) { p.stall(40) }},
			{"S2 extra clients", (*pipeline).extraClients}, {"S2 client first, fast", func(p *pipeline) { p.clientFirst(16000, 25*time.Millisecond, false) }},
			{"S2 client first, slow", func(p *pipeline) { p.clientFirst(1600, 250*time.Millisecond, true) }}, {"S3 many connections", (*pipeline).churn},
			{"F partial lines", (*pipeline).partial},
			{"K1 writer killed while reading", func(p *pipeline) { p.writerKilled(false) }}, {"K2 writer killed after a burst", func(p *pipeline) { p.writerKilled(true) }},
			{"K3 collector killed", (*pipeline).collectorKilled}, {"K4 writer stopped first", (*pipeline).writerStopped},
		},
		"database hangs 15 s": {{"B1", func(p *pipeline) { p.hang(15*time.Second, true) }}},
		"database hangs 62 s": {{"X3", func(p *pipeline) { p.hang(62*time.Second, false) }}},
		"opt-out":             {{"O", (*pipeline).optOut}},
		"unreachable":         {{"O5", (*pipeline).unreachable}},
	} {
		first := exporter
		exporter += len(cases)
		t.Run(group, func(t *testing.T) {
			t.Parallel()
			db := newDatabase(t, store)
			t.Run("case", func(t *testing.T) {
				for i, c := range cases {
					t.Run(c.name, func(t *testing.T) {
						t.Parallel()
						c.run(newPipeline(t, image, db, first+i))
					})
				}
			})
			db.finish()
		})
	}
}

type pipelineCase struct {
	name string
	run  func(*pipeline)
}

const (
	pipelineGroup = 65540
	pipelineDB    = "clickhouse/clickhouse-server:25.8@sha256:0152dd511befe6a2c2ef53e930726179669b08116da78500b37c51c96ff5ee77"
	writerQueue   = 50000
	writerBacklog = 32
	// Numbers from here on belong to a test client, not the collector.
	clientRows = 1000000
)

// --- Database ---

type database struct {
	*lab
	container, store, password string
}

func newDatabase(t *testing.T, store string) *database {
	d := &database{lab: &lab{T: t}, store: store, password: filepath.Join(t.TempDir(), "password")}
	if err := os.WriteFile(d.password, []byte("TEST-ONLY"), 0o644); err != nil {
		t.Fatal(err)
	}
	config, err := filepath.Abs("../storage/clickhouse/server/flowwatch.xml")
	if err != nil {
		t.Fatal(err)
	}
	d.container = d.start("--network", "none", "--memory", "2g", "-e", "CLICKHOUSE_USER=test_admin", "-e", "CLICKHOUSE_PASSWORD=TEST-ONLY",
		"-e", "CLICKHOUSE_DEFAULT_ACCESS_MANAGEMENT=1", "-v", config+":/etc/clickhouse-server/config.d/flowwatch.xml:ro", pipelineDB)
	// The image starts a temporary server first, so ask for the final one's port.
	within(t, time.Minute, "ClickHouse", func() bool {
		return exec.Command("docker", "exec", d.container, "clickhouse-client", "--host", "127.0.0.1", "--user", "test_admin", "--password", "TEST-ONLY", "-q", "SELECT 1").Run() == nil &&
			strings.Contains(d.docker("exec", d.container, "cat", "/proc/1/cmdline"), "clickhouse")
	})
	d.storeRun("test_admin", "migrate")
	for _, role := range []string{"writer", "maintenance", "policy"} {
		d.query("CREATE USER test_" + role + " IDENTIFIED BY 'TEST-ONLY' DEFAULT ROLE flowwatch_" + role)
		d.query("GRANT flowwatch_" + role + " TO test_" + role)
	}
	d.enable()
	return d
}

func (d *database) query(sql string) string {
	d.Helper()
	return d.docker("exec", d.container, "clickhouse-client", "--host", "127.0.0.1", "--user", "test_admin", "--password", "TEST-ONLY", "-q", sql)
}

func (d *database) storeArgs(user string) []string {
	return []string{"--network", "container:" + d.container, "--read-only", "--cap-drop", "ALL", "--security-opt", "no-new-privileges:true",
		"--user", fmt.Sprintf("%d:%d", receiverUser, receiverUser), "-v", d.store + ":/store:ro", "-v", d.password + ":/password:ro", "--entrypoint", "/store",
		"-e", "FLOWWATCH_CLICKHOUSE_URL=http://127.0.0.1:8123", "-e", "FLOWWATCH_CLICKHOUSE_USER=" + user, "-e", "FLOWWATCH_CLICKHOUSE_PASSWORD_FILE=/password"}
}

func (d *database) storeRun(user string, command ...string) string {
	d.Helper()
	return d.docker(append(append(append([]string{"run", "--rm"}, d.storeArgs(user)...), os.Getenv("FLOWWATCH_IMAGE")), command...)...)
}

func (d *database) maintain() map[string]any {
	d.Helper()
	var r struct{ Maintenance map[string]any }
	if err := json.Unmarshal([]byte(d.storeRun("test_maintenance", "maintain", "-once")), &r); err != nil {
		d.Fatal(err)
	}
	return r.Maintenance
}

// enable also waits out the second: export times are whole seconds, so a row
// from this one could count as older than the switch.
func (d *database) enable() {
	d.Helper()
	d.storeRun("test_policy", "enable", "-raw-hours", "24", "-hourly-days", "30", "-daily-days", "30")
	d.maintain()
	time.Sleep(time.Second)
}

// maintained makes the last maintenance run look this old.
func (d *database) maintained(age time.Duration) {
	d.Helper()
	d.query("TRUNCATE TABLE flowwatch.maintenance")
	d.query(fmt.Sprintf("INSERT INTO flowwatch.maintenance VALUES (now64(3) - INTERVAL %d SECOND)", int(age.Seconds())))
}

// finish checks that nothing was delivered twice, then looks for private values.
func (d *database) finish() {
	if d.Failed() {
		return
	}
	waiting := d.query("SELECT count() FROM flowwatch.incoming")
	r := d.maintain()
	if got := fmt.Sprintf("%.0f", r["events_admitted"]); got != waiting || r["events_repeated"] != 0.0 || r["events_conflicting"] != 0.0 {
		d.Errorf("%s rows were written: %v", waiting, r)
	}
	if got := d.query("SELECT count() FROM flowwatch.events"); got != waiting {
		d.Errorf("%s of %s rows became events", got, waiting)
	}
	d.private(d.logs(d.container) + d.docker("exec", d.container, "sh", "-c", "cat /var/log/clickhouse-server/* 2>/dev/null; true"))
	d.Logf("%s rows written, all became events, no repeat", waiting)
}

var exporterText = regexp.MustCompile(`0{20}fe00|00000000-0000-0000-0000-000000fe`)

// private fails if text holds an address, exporter, path or row.
func (l *lab) private(text string) {
	l.Helper()
	for _, s := range []string{"192.0.2.", "198.51.100.", "flow-v1", labSocket} {
		if strings.Contains(text, s) {
			l.Errorf("%q in a log", s)
		}
	}
	if exporterText.MatchString(text) {
		l.Error("the exporter ID is in a log")
	}
}

// --- Collector and writer ---

type pipeline struct {
	*lab
	db       *database
	exporter string
}

func newPipeline(t *testing.T, image string, db *database, exporter int) *pipeline {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	p := &pipeline{lab: &lab{T: t, image: image, self: self, dir: t.TempDir()}, db: db, exporter: fmt.Sprintf("%032x", exporter)}
	if err := os.Chown(p.dir, receiverUser, pipelineGroup); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p.dir, 0o750); err != nil {
		t.Fatal(err)
	}
	return p
}

func within(t *testing.T, limit time.Duration, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(limit); !ok(); time.Sleep(100 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("timed out: " + what)
		}
	}
}

func (p *pipeline) socket() string { return filepath.Join(p.dir, filepath.Base(labSocket)) }

// changed tells a new file from an old one, even if it reuses the inode number.
func changed(f os.FileInfo) syscall.Timespec { return f.Sys().(*syscall.Stat_t).Ctim }

// writer starts one and waits for its socket. It is not probed with a
// connection, which would count. A socket left by a killed writer is replaced.
func (p *pipeline) writer() string {
	p.Helper()
	old, _ := os.Stat(p.socket())
	args := append(p.db.storeArgs("test_writer"), "--group-add", strconv.Itoa(pipelineGroup), "-v", p.dir+":"+filepath.Dir(labSocket),
		"-e", "FLOWWATCH_FLOW_OUTPUT=on", "-e", "FLOWWATCH_DETAIL_STORAGE=on", p.image, "write", "-socket", labSocket)
	id := p.start(args...)
	within(p.T, 15*time.Second, "the writer's socket", func() bool {
		if p.inspect(id, "{{.State.Running}}") != "true" {
			p.Fatalf("the writer stopped: %s", p.logs(id))
		}
		info, err := os.Stat(p.socket())
		return err == nil && info.Mode().Perm() == 0o660 && (old == nil || changed(info) != changed(old))
	})
	return id
}

func (p *pipeline) inspect(id, format string) string {
	p.Helper()
	return p.docker("inspect", "-f", format, id)
}

// collect starts a collector and waits until it listens.
func (p *pipeline) collect(env ...string) string {
	p.Helper()
	args := []string{"--network", "none", "--read-only", "--cap-drop", "ALL", "--security-opt", "no-new-privileges:true", "--memory", "256m", "--pids-limit", "64",
		"--group-add", strconv.Itoa(pipelineGroup), "-v", p.dir + ":" + filepath.Dir(labSocket) + ":ro"}
	for _, e := range append([]string{"FLOWWATCH_BIND=127.0.0.1", "FLOWWATCH_EXPORTER=127.0.0.2", "FLOWWATCH_INTERVAL=1s"}, env...) {
		args = append(args, "-e", e)
	}
	id := p.start(append(args, p.image)...)
	pid := p.inspect(id, "{{.State.Pid}}")
	within(p.T, 10*time.Second, "the collector", func() bool {
		b, _ := os.ReadFile("/proc/" + pid + "/net/udp")
		return bytes.Contains(b, []byte(":0807 ")) // port 2055
	})
	return id
}

func (p *pipeline) detail() []string {
	return append(append([]string{}, labOn...), "FLOWWATCH_FLOW_EXPORTER_ID="+p.exporter)
}

// pace exports datagrams at a steady rate in the background.
func (p *pipeline) pace(collector string, first, datagrams int, every time.Duration) (wait func()) {
	p.Helper()
	args := p.helper("container:"+collector, "pace", fmt.Sprintf("FIRST=%d", first), fmt.Sprintf("COUNT=%d", datagrams), "EVERY="+every.String())
	id := p.start(append(args, p.image, "-test.run", "TestPipelineHelper")...)
	return func() {
		p.Helper()
		if code := p.docker("wait", id); code != "0" {
			p.Fatalf("exporter: %s", p.logs(id))
		}
	}
}

// rows returns how often each number was written, before maintenance.
func (p *pipeline) rows() map[int]int {
	p.Helper()
	got := map[int]int{}
	for _, f := range strings.Fields(p.db.query("SELECT bytes_delta FROM flowwatch.incoming WHERE exporter_id = '" + p.uuid() + "'")) {
		n, err := strconv.Atoi(f)
		if err != nil {
			p.Fatal(err)
		}
		got[n]++
		if got[n] > 1 {
			p.Fatalf("row %d was written twice", n)
		}
	}
	return got
}

func (p *pipeline) uuid() string {
	e := p.exporter
	return e[:8] + "-" + e[8:12] + "-" + e[12:16] + "-" + e[16:20] + "-" + e[20:]
}

// numbers checks that exactly these rows are there: from+1 to to.
func (p *pipeline) numbers(got map[int]int, from, to int) {
	p.Helper()
	missing := 0
	for n := from + 1; n <= to; n++ {
		missing += 1 - got[n]
	}
	if missing != 0 || len(got) != to-from {
		p.Errorf("want rows %d to %d: %d rows, %d missing", from+1, to, len(got), missing)
	}
}

// quiet waits until no more rows are written.
func (p *pipeline) quiet() {
	p.Helper()
	last, since := "", time.Now()
	within(p.T, 30*time.Second, "the writer to catch up", func() bool {
		if n := p.db.query("SELECT count() FROM flowwatch.incoming WHERE exporter_id = '" + p.uuid() + "'"); n != last {
			last, since = n, time.Now()
		}
		return time.Since(since) > 2500*time.Millisecond
	})
}

// counts are the totals a program printed when it ended, or nil if it did not.
type counts map[string]int

// balanced checks that each row the writer received has exactly one outcome.
func (p *pipeline) balancedWriter(w counts) {
	p.Helper()
	sum := 0
	for name, n := range w {
		switch name {
		case "received", "batches", "retries", "connections", "unfinished_rows", "refused_connections":
		default:
			sum += n
		}
	}
	if w == nil || sum != w["received"] {
		p.Errorf("the writer's counts do not add up: %v", w)
	}
}

// writerCounts reads the last line of a writer that has ended.
func (p *pipeline) writerCounts(id string) counts {
	p.Helper()
	within(p.T, 15*time.Second, "the writer to end", func() bool { return p.inspect(id, "{{.State.Running}}") == "false" })
	text := p.logs(id)
	p.private(text)
	if p.inspect(id, "{{.State.ExitCode}}") == "137" {
		return nil // killed: whatever it printed last is out of date
	}
	var last struct{ Writer counts }
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "{") && strings.Contains(line, `"writer"`) {
			last.Writer = nil
			if err := json.Unmarshal([]byte(line), &last); err != nil {
				p.Fatal(err)
			}
		}
	}
	if last.Writer == nil {
		p.Fatalf("no final counts: %s", text)
	}
	p.balancedWriter(last.Writer)
	return last.Writer
}

func (p *pipeline) stopWriter(id string) counts {
	p.Helper()
	p.docker("stop", id)
	w := p.writerCounts(id)
	if code := p.inspect(id, "{{.State.ExitCode}}"); code != "0" {
		p.Errorf("the writer's exit code is %s", code)
	}
	if _, err := os.Lstat(p.socket()); err == nil {
		p.Error("the socket outlives the writer")
	}
	p.files()
	return w
}

// files allows only the writer's lock, which is empty of anything private.
func (p *pipeline) files() {
	p.Helper()
	entries, err := os.ReadDir(p.dir)
	if err != nil {
		p.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() != filepath.Base(labSocket)+".lock" && e.Name() != filepath.Base(labSocket) {
			p.Errorf("unexpected file %s", e.Name())
		}
		if e.Type().IsRegular() {
			b, _ := os.ReadFile(filepath.Join(p.dir, e.Name()))
			p.private(string(b))
		}
	}
}

// stopCollector waits until the collector has handed over or lost all of n
// records, stops it and returns its final totals and template rows.
func (p *pipeline) stopCollector(id string, n int) (c counts, templates int, s summary) {
	p.Helper()
	p.settled(id, n)
	p.stop(id)
	m, s := p.totals(id)
	c = counts(m)
	p.balanced(m)
	if int(s.Records) != n || c["skipped_unmapped"]+c["skipped_uncertain"]+c["skipped_time"] != 0 {
		p.Errorf("want %d records: %+v %v", n, s, c)
	}
	return c, c["produced"] - n, s
}

// finish ends both programs in the order that makes their counts comparable.
func (p *pipeline) finish(collector, writer string, n int) (c, w counts, templates int) {
	p.Helper()
	c, templates, _ = p.stopCollector(collector, n)
	p.quiet()
	return c, p.stopWriter(writer), templates
}

// expect compares every count that is not listed in skip. Missing ones are 0.
func (p *pipeline) expect(w, want counts, skip ...string) {
	p.Helper()
	all := map[string]bool{}
	for name := range w {
		all[name] = true
	}
	for name := range want {
		if _, known := w[name]; !known {
			p.Errorf("the writer has no count %s", name)
		}
		all[name] = true
	}
	for _, name := range append(skip, "batches", "retries") {
		delete(all, name)
	}
	for name := range all {
		if w[name] != want[name] {
			p.Errorf("%s: %d, want %d", name, w[name], want[name])
		}
	}
}

func (c counts) lost() int { return c["lost_full"] + c["lost_aged"] + c["lost_shutdown"] }

// unaccounted is the number of rows handed to the socket that no writer read, or
// "unknown". It is a number only if the collector ended normally, and then every
// writer it used read all that was left and ended normally too.
func unaccounted(collector counts, drained bool, writers ...counts) string {
	received := 0
	for _, w := range writers {
		if w == nil {
			return "unknown"
		}
		received += w["received"]
	}
	if collector == nil || !drained || len(writers) == 0 || received > collector["sent"] {
		return "unknown"
	}
	return strconv.Itoa(collector["sent"] - received)
}

func TestUnaccounted(t *testing.T) {
	sent, all, some := counts{"sent": 10}, counts{"received": 10}, counts{"received": 7}
	for _, c := range []struct {
		want      string
		collector counts
		drained   bool
		writers   []counts
	}{
		{"0", sent, true, []counts{all}}, {"3", sent, true, []counts{some}}, {"0", sent, true, []counts{some, {"received": 3}}},
		{"unknown", nil, true, []counts{all}}, {"unknown", sent, false, []counts{all}}, {"unknown", sent, true, nil},
		{"unknown", sent, true, []counts{some, nil}}, {"unknown", sent, true, []counts{all, some}},
	} {
		if got := unaccounted(c.collector, c.drained, c.writers...); got != c.want {
			t.Errorf("%v: %s", c, got)
		}
	}
}

// --- Cases ---

func (p *pipeline) delivery() {
	w, c := p.writer(), p.collect(p.detail()...)
	if got := p.inspect(w, "{{.Config.User}} {{.HostConfig.ReadonlyRootfs}} {{.HostConfig.CapDrop}}") + " " + p.inspect(p.db.container, "{{.HostConfig.NetworkMode}}") + " " + p.inspect(c, "{{.Config.User}} {{.HostConfig.NetworkMode}}"); got != "65533:65533 true [ALL] none 65532:65532 none" {
		p.Fatal(got)
	}
	info, err := os.Lstat(p.socket())
	if err != nil {
		p.Fatal(err)
	}
	if st := info.Sys().(*syscall.Stat_t); info.Mode().Perm() != 0o660 || st.Uid != receiverUser || st.Gid != pipelineGroup {
		p.Error(info.Mode(), st.Uid, st.Gid)
	}
	p.send(c, 0, 200)
	totals, got, templates := p.finish(c, w, 5000)
	p.expect(got, counts{"received": 5000 + templates, "written": 5000, "capabilities_skipped": templates, "connections": 1})
	p.numbers(p.rows(), 0, 5000)
	if u := unaccounted(totals, true, got); u != "0" || totals["sent"] != 5000+templates {
		p.Error(u, totals)
	}
	for name, id := range map[string]string{"collector": c, "writer": w} {
		for _, line := range strings.Split(p.docker("diff", id), "\n") {
			if f := strings.Fields(line); len(f) == 2 && f[1] != "/run" && f[1] != "/run/flowwatch" && f[1] != "/store" && f[1] != "/password" {
				p.Errorf("the %s wrote %s", name, f[1])
			}
		}
	}
	p.Logf("5000 rows and %d template rows sent, received and stored once; unaccounted 0", templates)
}

func (p *pipeline) summaries() {
	w := p.writer()
	c := p.collect() // detail off, with a writer listening
	p.send(c, 0, 200)
	_, off := p.settled(c, 5000)
	p.stop(c)
	if text := p.logs(c); strings.Contains(text, "flow output") {
		p.Error("the collector mentions the flow output while it is off")
	}
	c = p.collect(p.detail()...)
	p.send(c, 0, 200)
	_, got, templates := p.finish(c, w, 5000)
	_, on := p.totals(c)
	p.expect(got, counts{"received": 5000 + templates, "written": 5000, "capabilities_skipped": templates, "connections": 1})
	c = p.collect(p.detail()...) // and no writer
	p.send(c, 0, 200)
	within(p.T, 20*time.Second, "summaries without a writer", func() bool { _, s := p.totals(c); return s.Records == 5000 })
	p.stop(c)
	totals, alone := p.totals(c)
	if off != on || off != alone || off.Records != 5000 || off.Octets != 5000*5001/2 {
		p.Errorf("summaries differ: off %+v, on %+v, no writer %+v", off, on, alone)
	}
	if totals["sent"] != 0 {
		p.Error(totals)
	}
	p.numbers(p.rows(), 0, 5000)
	p.Logf("summaries identical with detail off, on, and on without a writer")
}

// access: a user outside the group cannot connect.
func (p *pipeline) access() {
	w := p.writer()
	for user, want := range map[string]string{"65534:65534": "denied", "65534:" + strconv.Itoa(pipelineGroup): "connected"} {
		args := append(p.helper("none", "dial"), "--user", user, "-v", p.dir+":"+filepath.Dir(labSocket)+":ro", p.image, "-test.run", "TestPipelineHelper")
		if got := strings.Fields(p.docker(append([]string{"run", "--rm"}, args...)...)); len(got) == 0 || got[0] != want {
			p.Errorf("user %s: %v, want %s", user, got, want)
		}
	}
	p.expect(p.stopWriter(w), counts{"connections": 1})
}

func (p *pipeline) expireInCollector() {
	c := p.collect(p.detail()...)
	p.send(c, 0, 200)
	within(p.T, 75*time.Second, "rows to age out", func() bool { n, _ := p.totals(c); return n["lost_aged"] >= 5000 && n["queued"] == 0 })
	before, _ := p.totals(c)
	if before["sent"] != 0 || before["lost_aged"] != before["produced"] {
		p.Error(before)
	}
	w := p.writer()
	p.send(c, 5000, 40)
	totals, got, templates := p.finish(c, w, 6000)
	skipped := totals["sent"] - 1000
	p.expect(got, counts{"received": 1000 + skipped, "written": 1000, "capabilities_skipped": skipped, "connections": 1})
	p.numbers(p.rows(), 5000, 6000)
	if u := unaccounted(totals, true, got); u != "0" || totals["lost_aged"] != 5000+templates-skipped {
		p.Error(u, totals, templates)
	}
	p.Logf("%d rows aged out in the collector, only the 1000 later ones arrived", totals["lost_aged"])
}

// The rows wait in the socket, where neither program can remove them.
func (p *pipeline) expireInSocket() {
	w, c := p.writer(), p.collect(p.detail()...)
	p.docker("pause", w)
	p.send(c, 0, 8)
	within(p.T, 10*time.Second, "the socket to take the rows", func() bool { n, _ := p.totals(c); return n["sent"] >= 200 && n["queued"] == 0 })
	time.Sleep(61 * time.Second)
	p.docker("unpause", w)
	totals, got, templates := p.finish(c, w, 200)
	p.expect(got, counts{"received": 200 + templates, "rejected_receipt_too_old": 200, "capabilities_skipped": templates, "connections": 1})
	p.numbers(p.rows(), 0, 0)
	if u := unaccounted(totals, true, got); u != "0" {
		p.Error(u, totals)
	}
	p.Log("200 rows older than 60 s refused when read, none stored")
}

// stall pauses the writer under 1,000 rows/s. The collector gives up on the
// connection and makes new ones, and all of them must be read.
func (p *pipeline) stall(seconds int) {
	w, c := p.writer(), p.collect(p.detail()...)
	n := (seconds + 5) * 1000
	wait := p.pace(c, 0, n/perDatagram, 25*time.Millisecond)
	time.Sleep(2 * time.Second)
	p.docker("pause", w)
	time.Sleep(time.Duration(seconds) * time.Second)
	p.docker("unpause", w)
	wait()
	totals, got, templates := p.finish(c, w, n)
	p.expect(got, counts{"received": n + templates, "written": n, "capabilities_skipped": templates}, "connections", "unfinished_rows")
	p.numbers(p.rows(), 0, n)
	if u := unaccounted(totals, true, got); u != "0" || totals["lost_full"]+totals["lost_aged"]+totals["lost_shutdown"] != 0 {
		p.Error(u, totals)
	}
	if got["connections"] < 3 || got["unfinished_rows"] >= got["connections"] {
		p.Errorf("no stall, or more cuts than connections: %v", got)
	}
	p.Logf("%d rows over %d connections, %d cut, all stored once; unaccounted 0", n, got["connections"], got["unfinished_rows"])
}

// clientLines returns valid rows with the given numbers.
func (p *pipeline) clientLines(numbers ...int) []byte {
	var b []byte
	for _, n := range numbers {
		e := event{session: strings.Repeat("c", 32), sequence: uint32(n), received: time.Now(), exported: uint32(time.Now().Unix()), template: 256, revision: 1}
		e.flow.n[fFamily], e.flow.n[fBytesDelta] = number{state: observed, v: 4}, number{state: observed, v: uint64(n)}
		e.flow.n[fSrcAddr], e.flow.n[fDstAddr] = number{state: observed}, number{state: observed}
		e.flow.src, e.flow.dst = netip.MustParseAddr("192.0.2.77"), netip.MustParseAddr("198.51.100.77")
		b = e.appendJSON(b, p.exporter)
	}
	return b
}

func (p *pipeline) dial() net.Conn {
	p.Helper()
	conn, err := net.Dial("unix", p.socket())
	if err != nil {
		p.Fatal(err)
	}
	p.Cleanup(func() { conn.Close() })
	return conn
}

func (p *pipeline) write(conn net.Conn, b []byte) {
	p.Helper()
	if _, err := conn.Write(b); err != nil {
		p.Fatal(err)
	}
}

// Two clients that stay open while the collector is being read.
func (p *pipeline) extraClients() {
	w, c := p.writer(), p.collect(p.detail()...)
	const n = 14000
	wait := p.pace(c, 0, n/perDatagram, 25*time.Millisecond)
	within(p.T, 10*time.Second, "the collector's rows", func() bool { m, _ := p.totals(c); return m["sent"] > 100 })
	var closed [2]chan time.Duration
	for i := range closed {
		closed[i] = make(chan time.Duration, 1)
		conn, start := p.dial(), time.Now()
		// The second one may be refused before it can write.
		if _, err := conn.Write(p.clientLines(clientRows + i)); err != nil && (i == 0 || !errors.Is(err, syscall.EPIPE)) {
			p.Fatal(err)
		}
		go func() {
			conn.SetReadDeadline(time.Now().Add(15 * time.Second))
			_, err := conn.Read(make([]byte, 1))
			if os.IsTimeout(err) {
				closed[i] <- time.Hour
			} else {
				closed[i] <- time.Since(start)
			}
		}()
		time.Sleep(200 * time.Millisecond)
	}
	one, two := <-closed[0], <-closed[1]
	if min(one, two) > 2*time.Second || max(one, two) < 4*time.Second || max(one, two) > 7*time.Second {
		p.Errorf("extra connections were closed after %v and %v; want one at once and one after 5 s", one, two)
	}
	wait()
	totals, got, templates := p.finish(c, w, n)
	p.expect(got, counts{"received": n + templates, "written": n, "capabilities_skipped": templates, "connections": 1, "refused_connections": 2})
	p.numbers(p.rows(), 0, n)
	if u := unaccounted(totals, true, got); u != "0" {
		p.Error(u, totals)
	}
	p.Logf("two extra clients refused after %.1f and %.1f s, all %d collector rows stored", one.Seconds(), two.Seconds(), n)
}

// The client comes first, so the collector is the one that has to wait. The
// writer cannot know which is which and must not drop the one it is reading. At a
// high rate the collector's waiting connection fills up, and the collector closes
// it before its five seconds are over: nothing is refused or lost. At a low rate
// it is refused with what it holds, and that loss must show in the counts.
func (p *pipeline) clientFirst(n int, every time.Duration, refused bool) {
	w := p.writer()
	conn := p.dial()
	p.write(conn, p.clientLines(clientRows))
	c := p.collect(p.detail()...)
	wait := p.pace(c, 0, n/perDatagram, every)
	for i := 1; i <= 9; i++ {
		time.Sleep(time.Second)
		p.write(conn, p.clientLines(clientRows+i))
	}
	conn.Close()
	wait()
	totals, got, templates := p.finish(c, w, n)
	rows, missing, client := p.rows(), 0, 0
	for i := range 10 {
		client += rows[clientRows+i]
	}
	for i := 1; i <= n; i++ {
		missing += 1 - rows[i]
	}
	lost := totals["sent"] + 10 - got["received"] // with the template rows among them
	if client != 10 || (got["refused_connections"] > 0) != refused || (missing > 0) != refused || got["written"] != len(rows) || missing > lost || lost > missing+templates || totals.lost() != 0 {
		p.Errorf("client rows %d, missing %d, unread %d, %v %v", client, missing, lost, got, totals)
	}
	for i := n - n/16 + 1; i <= n; i++ { // the last second
		if rows[i] != 1 {
			p.Fatalf("row %d, sent after the client had left, is missing", i)
		}
	}
	p.Logf("%d collector connections refused, costing %d rows, all counted; the client's 10 rows stored", got["refused_connections"], missing)
}

// Many short connections behind one that stays open.
func (p *pipeline) churn() {
	w := p.writer()
	holder := p.dial()
	p.write(holder, p.clientLines(clientRows))
	pid := p.inspect(w, "{{.State.Pid}}")
	accepted, most := 0, 0
	for i := 1; i <= 200; i++ {
		conn, err := net.DialTimeout("unix", p.socket(), 50*time.Millisecond)
		if err != nil {
			continue
		}
		if _, err := conn.Write(p.clientLines(clientRows + i)); err == nil {
			accepted++
		}
		conn.Close()
		if fds, err := os.ReadDir("/proc/" + pid + "/fd"); err == nil {
			most = max(most, len(fds))
		}
	}
	if accepted < writerBacklog || accepted > 3*writerBacklog || most == 0 || most > writerBacklog+24 {
		p.Errorf("%d of 200 connections accepted, up to %d open files", accepted, most)
	}
	p.write(holder, p.clientLines(clientRows+201))
	holder.Close()
	p.quiet()
	got := p.stopWriter(w)
	p.expect(got, counts{"received": accepted + 2, "written": accepted + 2, "connections": accepted + 1})
	p.Logf("%d of 200 connections taken and read, up to %d open files", accepted, most)
}

func (p *pipeline) partial() {
	w := p.writer()
	row := func(i int) []byte { return p.clientLines(clientRows + i) }
	long := bytes.Repeat([]byte("x"), 65536)
	cut := func(b []byte) []byte { return b[:len(b)-1] }
	whole := row(3)
	for _, connection := range [][]byte{
		append(row(1), row(2)[:200]...), // a row and part of another
		cut(whole), whole,               // complete but for its newline, then sent again
		row(4), // cut right after the newline
		append(append(append([]byte{}, long...), '\n'), row(5)...), // one byte too long, then a good row
		append(long, 'x'), // too long and unfinished
		append(append(row(6), "{}\n\n"...), row(7)...), // invalid and empty lines between good ones
		{}, // nothing at all
	} {
		conn := p.dial()
		p.write(conn, connection)
		conn.Close()
	}
	p.quiet()
	p.expect(p.stopWriter(w), counts{"received": 9, "written": 6, "rejected_invalid": 3, "unfinished_rows": 3, "connections": 8})
	if got := p.rows(); len(got) != 6 || got[clientRows+2] != 0 {
		p.Error(got)
	}
	p.Log("8 connections: 9 whole rows, 6 good and 3 invalid, and 3 unfinished ones")
}

func (p *pipeline) writerKilled(burst bool) {
	w, c := p.writer(), p.collect(p.detail()...)
	n := 16000
	wait := func() {}
	if burst {
		p.send(c, 0, n/perDatagram)
		within(p.T, 20*time.Second, "the first rows", func() bool { return len(p.rows()) > 0 })
	} else {
		wait = p.pace(c, 0, n/perDatagram, 12500*time.Microsecond)
		time.Sleep(3 * time.Second)
	}
	p.docker("kill", "-s", "KILL", w)
	second := p.writer() // takes over the socket file and the lock
	wait()
	p.send(c, n, 40)
	n += 1000
	totals, got, _ := p.finish(c, second, n)
	if u := unaccounted(totals, true, p.writerCounts(w), got); u != "unknown" {
		p.Errorf("unaccounted is %s after a crash", u)
	}
	rows := p.rows()
	missing := n - len(rows) - totals.lost()
	for i := n - 999; i <= n; i++ {
		if rows[i] != 1 {
			p.Fatalf("row %d, sent after the restart, is missing", i)
		}
	}
	if missing < 0 || totals.lost() != 0 || got["written"] > len(rows) {
		p.Error(missing, totals, got)
	}
	p.Logf("%d records: %d stored once, %d lost in the crash, reported as unknown", n, len(rows), missing)
}

func (p *pipeline) collectorKilled() {
	w, c := p.writer(), p.collect(p.detail()...)
	p.pace(c, 0, 400, 12500*time.Microsecond)
	time.Sleep(3 * time.Second)
	p.docker("kill", "-s", "KILL", c)
	p.quiet()
	before := len(p.rows())
	c = p.collect(p.detail()...)
	p.send(c, 100000, 40)
	totals, got, _ := p.finish(c, w, 1000)
	rows := p.rows()
	for i := 100001; i <= 101000; i++ {
		if rows[i] != 1 {
			p.Fatalf("row %d is missing", i)
		}
	}
	if before == 0 || len(rows) != before+1000 || got["written"] != len(rows) || got["received"] != len(rows)+got["capabilities_skipped"] || got["connections"] != 2 || got["unfinished_rows"] > 1 {
		p.Error(before, len(rows), got)
	}
	if n := p.db.query("SELECT uniqExact(session_id) FROM flowwatch.incoming WHERE exporter_id = '" + p.uuid() + "'"); n != "2" {
		p.Errorf("%s sessions", n)
	}
	// The second collector's own counts are complete, but not the first one's.
	if u := unaccounted(nil, true, got); u != "unknown" {
		p.Error(u, totals)
	}
	p.Logf("%d rows stored before the crash, 1000 after it in a new session, none again", before)
}

func (p *pipeline) writerStopped() {
	w, c := p.writer(), p.collect(p.detail()...)
	const n = 10000
	wait := p.pace(c, 0, n/perDatagram, 12500*time.Microsecond)
	time.Sleep(3 * time.Second)
	got := p.stopWriter(w)
	wait()
	p.stop(c) // discards its queue
	m, s := p.totals(c)
	p.balanced(m)
	totals, rows := counts(m), p.rows()
	unread := totals["sent"] - got["received"]
	missing := n - len(rows) - totals.lost()
	if int(s.Records) != n || unread < 0 || got["written"] != len(rows) || missing > unread || unread > missing+totals["produced"]-n {
		p.Errorf("missing %d, unread %d: %v %v", missing, unread, totals, got)
	}
	if u := unaccounted(totals, false, got); u != "unknown" {
		p.Error(u)
	}
	p.Logf("%d rows stored, %d kept by the collector and discarded, %d left unread", len(rows), totals.lost(), unread)
}

// hang stops the database. First a few rows become the batch in flight, so the
// queue then takes exactly its size.
func (p *pipeline) hang(pause time.Duration, recovers bool) {
	w, c := p.writer(), p.collect(p.detail()...)
	p.docker("pause", p.db.container)
	p.send(c, 0, 1)
	time.Sleep(2500 * time.Millisecond)
	p.send(c, perDatagram, 2400)
	const n, full = 60025, 60000 - writerQueue
	p.settled(c, n)
	time.Sleep(pause)
	if _, err := os.Lstat(p.socket()); err != nil {
		p.Error("the writer closed its socket because the database was slow")
	}
	p.docker("unpause", p.db.container)
	totals, got, templates := p.finish(c, w, n)
	want := counts{"received": n + templates, "capabilities_skipped": templates, "dropped_queue_full": full, "connections": 1}
	if recovers {
		want["written"] = n - full
		p.numbers(p.rows(), 0, n-full)
	} else {
		want["dropped_too_long_in_queue"] = n - full
		p.numbers(p.rows(), 0, 0)
	}
	p.expect(got, want)
	if u := unaccounted(totals, true, got); u != "0" {
		p.Error(u, totals)
	}
	p.Logf("%d rows, %d dropped as the queue was full, %d written, %d too old", n, got["dropped_queue_full"], got["written"], got["dropped_too_long_in_queue"])
}

// gone waits for the writer to remove its socket and end by itself.
func (p *pipeline) gone(w string, since time.Time) (time.Duration, counts) {
	p.Helper()
	var took time.Duration
	for {
		_, err := os.Lstat(p.socket())
		if took = time.Since(since); err != nil || took > 20*time.Second {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if took > 10*time.Second {
		p.Errorf("the socket was still there after %.1f s", took.Seconds())
	}
	return took, p.writerCounts(w)
}

// unreachable: a database that does not answer cannot renew the last maintenance
// run the writer has seen, so the writer stops when that is five minutes old.
func (p *pipeline) unreachable() {
	p.db.maintained(4*time.Minute + 30*time.Second)
	stale := time.Now().Add(30 * time.Second)
	w := p.writer()
	time.Sleep(6 * time.Second) // at least one more check
	p.docker("pause", p.db.container)
	defer p.docker("unpause", p.db.container)
	time.Sleep(time.Until(stale.Add(-5 * time.Second)))
	if _, err := os.Lstat(p.socket()); err != nil {
		p.Error("the socket was closed before maintenance became stale")
	}
	took, got := p.gone(w, stale)
	p.expect(got, counts{})
	p.Logf("O5: idle writer closed its socket %.1f s after the last known maintenance became stale", took.Seconds())
}

func (p *pipeline) optOut() {
	w := p.writer()
	p.db.storeRun("test_policy", "disable")
	took, got := p.gone(w, time.Now())
	p.expect(got, counts{})
	p.Logf("O2: idle writer closed its socket %.1f s after opt-out", took.Seconds())

	p.db.enable()
	w = p.writer()
	p.db.maintained(time.Hour)
	took, got = p.gone(w, time.Now())
	p.expect(got, counts{})
	p.Logf("O4: idle writer closed its socket %.1f s after maintenance became stale", took.Seconds())

	p.db.maintain()
	w = p.writer()
	c := p.collect(p.detail()...)
	const n = 40000
	wait := p.pace(c, 0, n/perDatagram, 12500*time.Microsecond)
	within(p.T, 10*time.Second, "rows before opt-out", func() bool { return len(p.rows()) > 0 })
	p.db.storeRun("test_policy", "disable")
	took, got = p.gone(w, time.Now())
	if got["written"] == 0 || got["dropped_disabled_or_stopped"] == 0 {
		p.Error(got)
	}
	p.Logf("O3: under load, after %.1f s: %v", took.Seconds(), got)
	p.db.maintain() // a batch that was on its way goes too
	if rows := p.db.query("SELECT (SELECT count() FROM flowwatch.incoming) + (SELECT count() FROM flowwatch.events)"); rows != "0" {
		p.Errorf("%s rows stored after opt-out", rows)
	}
	p.db.enable()
	w = p.writer()
	wait()
	_, got, _ = p.finish(c, w, n)
	if old := p.db.query("SELECT count() FROM flowwatch.incoming WHERE received_at < (SELECT max(enabled_since) FROM flowwatch.policy)"); old != "0" || got["rejected_before_enable"] == 0 || got["written"] == 0 {
		p.Errorf("%s old rows stored: %v", old, got)
	}
	if rows := p.rows(); len(rows) != got["written"] || rows[n] != 1 {
		p.Error(len(rows), got)
	}
	p.Logf("O3: after enabling again, %d older rows refused and %d newer ones stored", got["rejected_before_enable"], got["written"])
}

// TestPipelineHelper is the steady exporter, or a client of another user.
func TestPipelineHelper(t *testing.T) {
	switch os.Getenv("FLOWWATCH_HELPER") {
	case "pace":
		helperPace(t)
	case "dial":
		if conn, err := net.Dial("unix", labSocket); err == nil {
			conn.Close()
			fmt.Println("connected")
		} else if errors.Is(err, syscall.EACCES) {
			fmt.Println("denied")
		} else {
			fmt.Println("failed")
		}
	default:
		t.Skip("runs only inside TestPipeline")
	}
	os.Exit(0)
}

func helperPace(t *testing.T) {
	first, _ := strconv.Atoi(os.Getenv("FIRST"))
	count, _ := strconv.Atoi(os.Getenv("COUNT"))
	every, _ := time.ParseDuration(os.Getenv("EVERY"))
	conn, err := net.DialUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 2), Port: 40000}, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 2055})
	if err != nil {
		t.Fatal(err)
	}
	now := func() uint32 { return uint32(time.Now().Unix()) }
	conn.Write(message(1, uint32(first), now(), set(2, words(256, 6, 8, 4, 12, 4, 7, 2, 11, 2, 4, 1, 1, 8))))
	start := time.Now()
	for i := range count {
		time.Sleep(time.Until(start.Add(time.Duration(i) * every)))
		var body []byte
		for j := range perDatagram {
			body = append(body, bytes.Join([][]byte{ip("192.0.2.66"), ip("198.51.100.66"), be(2, 50000), be(2, 443), be(1, 6), be(8, uint64(first+i*perDatagram+j+1))}, nil)...)
		}
		if _, err := conn.Write(message(1, uint32(first+i*perDatagram), now(), set(256, body))); err != nil {
			t.Fatal(err)
		}
	}
}
