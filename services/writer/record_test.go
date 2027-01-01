//go:build linux

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func recordDir(t *testing.T) records {
	t.Helper()
	dir := t.TempDir()
	for _, d := range []string{dir, filepath.Dir(dir)} { // so that another user can read it
		if err := os.Chmod(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return records(dir)
}

// recorded returns a record that permits the database's current policy.
func (s *server) recorded(t *testing.T) records {
	t.Helper()
	p, err := loadPolicy(context.Background(), s.client("test_policy"))
	if err != nil {
		t.Fatal(err)
	}
	d := recordDir(t)
	d.put(t, record{State: stateEnabled, Revision: p.Revision, SinceMilli: p.SinceMilli})
	return d
}

func (d records) put(t *testing.T, r record) {
	t.Helper()
	if _, err := d.change(func(record) (record, error) { return r, nil }); err != nil {
		t.Fatal(err)
	}
}

func (d records) state(t *testing.T, want string) record {
	t.Helper()
	r, err := d.read()
	if err != nil || r.State != want {
		t.Errorf("record %+v, %v, want %q", r, err, want)
	}
	return r
}

func (s *server) as(role string) connector {
	return func() (*client, error) { return newClient(s.url, "test_"+role, "TEST-ONLY") }
}

func away() (*client, error) { return nil, errors.New("the database is away") }

// Only a whole, valid record for exactly this policy permits anything.
func TestDetailRecord(t *testing.T) {
	now := time.Now()
	p := policy{Enabled: true, Revision: 7, SinceMilli: now.UnixMilli()}
	good := record{Version: 1, State: stateEnabled, Revision: 7, SinceMilli: p.SinceMilli, Token: "t"}
	text := func(edit func(*record)) string {
		r := good
		edit(&r)
		b, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		return string(b) + "\n"
	}
	valid := text(func(*record) {})
	d := recordDir(t)
	path := filepath.Join(string(d), recordName)
	for name, c := range map[string]struct {
		text string
		want bool
	}{
		"valid":                {valid, true},
		"repeated field":       {strings.Replace(valid, `{"version":1,`, `{"version":1,"version":1,`, 1), false},
		"repeated state":       {strings.Replace(valid, `"state":`, `"state":"off","state":`, 1), false},
		"other letters":        {strings.Replace(valid, `"state"`, `"State"`, 1), false},
		"missing field":        {strings.Replace(valid, `"withdrawn_at_ms":0,`, "", 1), false},
		"empty":                {"", false},
		"cut short":            {valid[:len(valid)-1], false},
		"followed by more":     {valid + valid, false},
		"stray bracket":        {valid + "]", false},
		"too long":             {valid + strings.Repeat(" ", 1024), false},
		"unknown field":        {`{"x":1,` + valid[1:], false},
		"unknown version":      {text(func(r *record) { r.Version = 2 }), false},
		"unknown state":        {text(func(r *record) { r.State = "on" }), false},
		"no token":             {text(func(r *record) { r.Token = "" }), false},
		"no revision":          {text(func(r *record) { r.Revision = 0 }), false},
		"also withdrawn":       {text(func(r *record) { r.WithdrawnAt = 1 }), false},
		"changing":             {text(func(r *record) { r.State = stateChanging }), false},
		"withdrawn":            {text(func(r *record) { *r = record{1, stateWithdrawn, 0, 0, 1, "t"} }), false},
		"off":                  {text(func(r *record) { *r = record{1, stateOff, 0, 0, 1, "t"} }), false},
		"another revision":     {text(func(r *record) { r.Revision++ }), false},
		"turned on at another": {text(func(r *record) { r.SinceMilli++ }), false},
	} {
		if err := os.WriteFile(path, []byte(c.text), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := d.authorize(p); (err == nil) != c.want || err != nil && !errors.Is(err, errDisabled) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := os.WriteFile(path, []byte(valid), 0o600); err != nil {
		t.Fatal(err)
	}
	off := p
	off.Enabled = false
	if d.authorize(off) == nil {
		t.Error("the database's policy is off")
	}
	for name, prepare := range map[string]func() error{
		"missing":   func() error { return os.Remove(path) },
		"directory": func() error { return os.Mkdir(path, 0o755) },
		"link": func() error {
			other := filepath.Join(string(d), "other")
			return errors.Join(os.Remove(path), os.WriteFile(other, []byte(valid), 0o600), os.Symlink(other, path))
		},
	} {
		if err := errors.Join(os.RemoveAll(path), os.WriteFile(path, []byte(valid), 0o600)); err != nil {
			t.Fatal(err)
		}
		if name == "directory" {
			os.Remove(path)
		}
		if err := prepare(); err != nil {
			t.Fatal(err)
		}
		if d.authorize(p) == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	for _, d := range []records{"", "relative", "/does/not/exist"} {
		if d.authorize(p) == nil {
			t.Errorf("%q: accepted", d)
		}
	}
}

// The database is away throughout.
func TestWithdrawalNeedsNoDatabase(t *testing.T) {
	ctx, began := context.Background(), time.Now()
	d := recordDir(t)
	enabled := record{State: stateEnabled, Revision: 7, SinceMilli: began.UnixMilli()}
	d.put(t, enabled)
	if d.disable(ctx, away, began) == nil {
		t.Error("an unconfirmed deletion was reported as done")
	}
	// Asking again keeps the time of the first request, and enable cannot undo it.
	if d.disable(ctx, away, began.Add(time.Hour)) == nil || d.enable(ctx, away, keep, began) == nil {
		t.Error("no error without a database")
	}
	if r := d.state(t, stateWithdrawn); r.WithdrawnAt != began.UnixMilli() {
		t.Errorf("withdrawn at %d", r.WithdrawnAt)
	}
	info, err := os.Stat(filepath.Join(string(d), recordName))
	if err != nil || info.Mode().Perm() != 0o644 {
		t.Errorf("%v %v", info, err)
	}

	// A change of the limits blocks as well, until it is confirmed. A refused one does nothing.
	d.put(t, enabled)
	if d.enable(ctx, away, policy{RawHours: 25, HourlyDays: 3, DailyDays: 3}, began) == nil {
		t.Error("accepted 25 hours")
	}
	d.state(t, stateEnabled)
	if d.enable(ctx, away, keep, began) == nil {
		t.Error("no error without a database")
	}
	d.state(t, stateChanging)

	// If nothing can be written, the old permission goes as well.
	d.put(t, enabled)
	lock := filepath.Join(string(d), recordName+".lock")
	if err := errors.Join(os.Remove(lock), os.Mkdir(lock, 0o755)); err != nil { // so that locking fails
		t.Fatal(err)
	}
	if err := d.disable(ctx, away, began); err == nil || !strings.Contains(err.Error(), "was removed, which blocks detail") {
		t.Errorf("%v", err)
	}
	if _, err := d.permits(); !errors.Is(err, errDisabled) || !errors.Is(err, os.ErrNotExist) {
		t.Errorf("%v", err)
	}
	if err := os.Remove(lock); err != nil {
		t.Fatal(err)
	}
	// And if not even that works, the operator hears that nothing blocks.
	if err := errors.Join(d.remove(), os.MkdirAll(filepath.Join(string(d), recordName, "x"), 0o755)); err != nil {
		t.Fatal(err)
	}
	for _, d := range []records{d, "/does/not/exist"} {
		if err := d.disable(ctx, away, began); err == nil || !strings.Contains(err.Error(), "DETAIL IS NOT BLOCKED") {
			t.Errorf("%v", err)
		}
	}
	if err := os.RemoveAll(filepath.Join(string(d), recordName)); err != nil {
		t.Fatal(err)
	}

	// Maintenance cannot delete, and says since when.
	m := newMaintainer(nil, d)
	m.db, err = newClient("http://127.0.0.1:1", "u", "p")
	if err != nil {
		t.Fatal(err)
	}
	d.put(t, record{State: stateWithdrawn, WithdrawnAt: began.UnixMilli()})
	for after, overdue := range map[time.Duration]bool{withdrawalLimit: false, withdrawalLimit + time.Millisecond: true} {
		m.now = func() time.Time { return time.UnixMilli(began.UnixMilli()).Add(after) }
		if r, err := m.run(ctx); err == nil || r.Purged || r.Record != stateWithdrawn || r.Overdue != overdue {
			t.Errorf("after %s: %+v, %v", after, r, err)
		}
	}
}

// Readers see a whole record at any time, and no withdrawal is lost among other changes.
func TestRecordChangesTogether(t *testing.T) {
	d := recordDir(t)
	d.put(t, record{State: stateEnabled, Revision: 1, SinceMilli: 1})
	stop := make(chan struct{})
	var changing, reading sync.WaitGroup
	for range 2 {
		reading.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				if _, err := d.read(); err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	for range 4 {
		changing.Go(func() {
			for range 25 {
				r, err := d.change(func(old record) (record, error) { return old, nil })
				if err != nil {
					t.Error(err)
					return
				}
				_, err = d.change(record{State: stateEnabled, Revision: r.Revision + 1, SinceMilli: 1}.from(r.Token))
				if err != nil && !errors.Is(err, errChangedMeanwhile) {
					t.Error(err)
				}
			}
		})
	}
	changing.Go(func() { _ = d.disable(context.Background(), away, time.Now()) })
	changing.Wait()
	close(stop)
	reading.Wait()
	r, err := d.change(func(old record) (record, error) { return old, nil })
	if err != nil {
		t.Fatal(err)
	}
	_ = d.disable(context.Background(), away, time.Now())
	if _, err := d.change(record{State: stateEnabled, Revision: 1, SinceMilli: 1}.from(r.Token)); !errors.Is(err, errChangedMeanwhile) {
		t.Errorf("an older command ended with %v", err)
	}
	d.state(t, stateWithdrawn)
	if left, _ := filepath.Glob(filepath.Join(string(d), "*.new-*")); len(left) > 0 {
		t.Errorf("left behind: %v", left)
	}
}

// during withdraws detail right after the writer's first look at the record.
type during struct {
	records
	withdraw func()
}

func (d during) permits() (record, error) {
	r, err := d.records.permits()
	d.withdraw()
	return r, err
}

func TestWriterObeysRecord(t *testing.T) {
	ctx := context.Background()
	start := func() (*standIn, *writer, records) {
		s := startStandIn(t)
		s.insert = func(*standIn, int) outcome { return stored }
		d, w := recordDir(t), s.writer(t)
		d.put(t, record{State: stateEnabled, Revision: 1, SinceMilli: s.since.UnixMilli()})
		w.record = d
		return s, w, d
	}
	send := func(name string, s *standIn, w *writer, want int) {
		t.Helper()
		err := feedAsIs(w, s.flow(1, time.Second))
		if len(s.inserts) != want || (err == nil) != (want == 1) || err != nil && !errors.Is(err, errDisabled) || w.metrics().DroppedDisabled != uint64(1-want) {
			t.Errorf("%s: %d tries, %v, %+v", name, len(s.inserts), err, w.metrics())
		}
	}
	s, w, _ := start()
	send("permitted", s, w, 1)
	s, w, d := start()
	d.put(t, record{State: stateEnabled, Revision: 2, SinceMilli: s.since.UnixMilli()})
	send("another policy", s, w, 0)
	s, w, d = start()
	w.record = during{d, func() { _ = d.disable(ctx, away, time.Now()) }}
	send("withdrawn while asking the database", s, w, 0)

	// A running writer ends soon, although it cannot ask the database.
	_, w, d = start()
	var err error
	if w.db, err = newClient("http://127.0.0.1:1", "u", "p"); err != nil {
		t.Fatal(err)
	}
	w.checkEvery = 10 * time.Millisecond
	w.lastRun.Store(int64(w.mono()))
	ended := make(chan error, 1)
	go func() { ended <- w.pump(ctx, func(ctx context.Context) error { <-ctx.Done(); return nil }) }()
	select {
	case err := <-ended:
		t.Fatalf("ended before the withdrawal: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	_ = d.disable(ctx, away, time.Now())
	select {
	case err := <-ended:
		if !errors.Is(err, errDisabled) {
			t.Errorf("ended with %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("still running after the withdrawal")
	}
}

// A purge counts only if nothing is left.
func TestPurgeIsChecked(t *testing.T) {
	left := 1
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if body, _ := io.ReadAll(r.Body); strings.Contains(r.URL.Query().Get("query")+string(body), "system.parts") {
			fmt.Fprintf(w, `{"N":%d}`, left)
		}
	}))
	t.Cleanup(server.Close)
	db, err := newClient(server.URL, "TEST-ONLY", "")
	if err != nil {
		t.Fatal(err)
	}
	d := recordDir(t)
	d.put(t, record{State: stateWithdrawn, WithdrawnAt: 1})
	for left = range 2 {
		if r, err := newMaintainer(db, d).run(context.Background()); r.Purged != (left == 0) || (err == nil) != (left == 0) {
			t.Errorf("%d rows left: %+v, %v", left, r, err)
		}
	}
}

const (
	readPolicy  = "SELECT toUInt8(enabled), raw_hours, cutoff_utc, revision FROM flowwatch.read_policy"
	liveCount   = "SELECT count() FROM flowwatch.live_flows"
	storedCount = "SELECT count() FROM flowwatch.events"
)

// The program itself: storage goes away, detail is withdrawn, storage and the programs return.
func TestWithdrawalDuringOutage(t *testing.T) {
	s := startServer(t)
	s.setUp()
	d := recordDir(t)
	base := filepath.Dir(string(d))
	program, secret := filepath.Join(base, "flowwatch-store"), filepath.Join(base, "password")
	if out, err := exec.Command("go", "build", "-o", program, ".").CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	if err := os.WriteFile(secret, []byte("TEST-ONLY"), 0o600); err != nil {
		t.Fatal(err)
	}
	run := func(role, input string, args ...string) (string, error) {
		cmd := exec.Command(program, args...)
		cmd.Stdin = strings.NewReader(input)
		cmd.Env = []string{"FLOWWATCH_FLOW_OUTPUT=on", "FLOWWATCH_DETAIL_STORAGE=on", "FLOWWATCH_CLICKHOUSE_URL=" + s.url,
			"FLOWWATCH_CLICKHOUSE_USER=test_" + role, "FLOWWATCH_CLICKHOUSE_PASSWORD_FILE=" + secret, recordEnv + "=" + string(d)}
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	must := func(role, input string, args ...string) string {
		t.Helper()
		out, err := run(role, input, args...)
		if err != nil {
			t.Fatalf("%v: %v %s", args, err, out)
		}
		return out
	}
	event := func(sequence int) string {
		now := time.Now().UTC()
		return flowSpec{sequence: sequence, at: now, exported: now, bytes: `"10"`}.line()
	}
	enableArgs := []string{"enable", "-raw-hours", "24", "-hourly-days", "30", "-daily-days", "30"}
	turnOn := func() {
		t.Helper()
		must("policy", "", enableArgs...)
		must("maintenance", "", "maintain", "-once")
		time.Sleep(1100 * time.Millisecond) // flow times have whole seconds
	}

	// Allowed: an event is stored and can be read.
	turnOn()
	must("writer", event(1), "write")
	must("maintenance", "", "maintain", "-once")
	s.expect("test_read_flows", liveCount, "1")

	docker(t, "stop", "-t", "10", s.container)
	if out, err := run("policy", "", "disable"); err == nil {
		t.Errorf("disable without a database reported success: %s", out)
	}
	docker(t, "start", s.container)
	s.connect()

	// The database still has the old policy and the event. Nothing may use them.
	s.expect("test_admin", storedCount, "1")
	for range 2 { // each run is a restarted program
		out, err := run("writer", event(2), "write")
		if err == nil || !strings.Contains(out, errDisabled.Error()) {
			t.Errorf("the writer after the outage: %v %s", err, out)
		}
	}
	p, err := loadPolicy(context.Background(), s.client("test_policy"))
	if err != nil || !p.Enabled {
		t.Errorf("this test expects the old policy: %+v, %v", p, err)
	}
	if d.authorize(p) == nil {
		t.Error("the record permits reading")
	}
	// Maintenance deletes without the operator, and the withdrawal stays pending.
	if out := must("maintenance", "", "maintain", "-once"); !strings.Contains(out, `"purged":true`) || !strings.Contains(out, `"detail_record":"withdrawn"`) {
		t.Errorf("maintenance: %s", out)
	}
	for _, table := range activityTables {
		s.expect("test_admin", "SELECT count() FROM flowwatch."+table, "0")
	}
	pending := d.state(t, stateWithdrawn)

	// The operator repeats it. That ends the withdrawal and permits nothing.
	must("policy", "", "disable")
	if off := d.state(t, stateOff); off.WithdrawnAt != pending.WithdrawnAt {
		t.Error("the time of the withdrawal changed")
	}
	docker(t, "restart", s.container)
	s.connect()
	if out, err := run("writer", event(3), "write"); err == nil {
		t.Errorf("the writer after a restart: %s", out)
	}

	// Only enable permits again, from empty.
	turnOn()
	s.expect("test_read_flows", liveCount, "0")
	must("writer", event(4), "write")
	must("maintenance", "", "maintain", "-once")
	s.expect("test_read_flows", "SELECT groupArray(sequence) FROM flowwatch.live_flows", "[4]")
}

func TestRecordAndDatabase(t *testing.T) {
	s := startServer(t)
	s.setUp()
	ctx, now := context.Background(), time.Now().UTC()
	d := recordDir(t)
	db := s.client("test_policy")
	current := func() policy {
		t.Helper()
		p, err := loadPolicy(ctx, db)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	on := func(p policy, at time.Time) {
		t.Helper()
		if err := d.enable(ctx, s.as("policy"), p, at); err != nil {
			t.Fatal(err)
		}
		if err := d.authorize(current()); err != nil {
			t.Error(err)
		}
	}
	maintained := func() maintenanceResult {
		t.Helper()
		m := s.maintainer(now)
		m.record = d.read
		return s.maintain(m)
	}
	sequence := 0
	store := func() {
		t.Helper()
		sequence++
		s.store(now, flowSpec{sequence: sequence, at: now.Add(-time.Minute), exported: now, bytes: `"1"`}.line())
		maintained()
	}
	short := policy{RawHours: 2, HourlyDays: 3, DailyDays: 3}

	s.expect("test_read_flows", readPolicy, "")
	on(keep, now.Add(-time.Hour))
	maintained()
	store()
	s.expect("test_read_flows", liveCount, "1")

	// A change keeps the data, also when it is interrupted before or after the database has it.
	on(short, now)
	s.expect("test_read_flows", liveCount, "1")
	for _, step := range []string{"before", "after"} {
		p := current()
		d.put(t, record{State: stateChanging, Revision: p.Revision, SinceMilli: p.SinceMilli})
		if step == "after" {
			if err := enable(ctx, db, keep, now); err != nil {
				t.Fatal(err)
			}
		}
		if d.authorize(current()) == nil {
			t.Errorf("%s: an unfinished change permits", step)
		}
		if r := maintained(); r.Purged || r.Record != stateChanging {
			t.Errorf("%s: %+v", step, r)
		}
		on(keep, now)
		s.expect("test_read_flows", liveCount, "1")
	}

	// Another policy than the recorded one blocks, and is not deleted early.
	if err := enable(ctx, db, short, now); err != nil {
		t.Fatal(err)
	}
	if d.authorize(current()) == nil {
		t.Error("another policy permits")
	}
	if r := maintained(); r.Purged || r.Record != "for another policy" {
		t.Errorf("%+v", r)
	}
	s.expect("test_admin", storedCount, "1")
	on(keep, now)

	// Without a record nobody knows whether this was withdrawn. So it does not come back.
	for name, text := range map[string]string{"missing": "", "damaged": "{"} {
		store()
		path := filepath.Join(string(d), recordName)
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if text != "" {
			if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if r := maintained(); r.Purged || r.Record != "missing or damaged" {
			t.Errorf("%s: %+v", name, r)
		}
		s.expect("test_admin", "SELECT count() > 0 FROM flowwatch.events", "1")
		on(keep, now.Add(-time.Hour))
		s.expect("test_admin", storedCount, "0")
	}

	// A copy of the database from before a withdrawal returns: off in the record, on in the database.
	store()
	s.exec("CREATE TABLE flowwatch.test_policy ENGINE = Memory AS SELECT * FROM flowwatch.policy")
	s.exec("CREATE TABLE flowwatch.test_events ENGINE = Memory AS SELECT * FROM flowwatch.events")
	if err := d.disable(ctx, s.as("policy"), now); err != nil {
		t.Fatal(err)
	}
	d.state(t, stateOff)
	restore := func() {
		t.Helper()
		s.exec("TRUNCATE TABLE flowwatch.policy")
		s.exec("INSERT INTO flowwatch.policy SELECT * FROM flowwatch.test_policy")
		s.exec("INSERT INTO flowwatch.events SELECT * FROM flowwatch.test_events")
		s.expect("test_read_flows", liveCount, "1")
		if p := current(); !p.Enabled || d.authorize(p) == nil {
			t.Errorf("an old copy permits: %+v", p)
		}
	}
	restore()
	if r := maintained(); !r.Purged {
		t.Errorf("%+v", r)
	}
	s.expect("test_admin", storedCount, "0")
	restore()
	on(keep, now.Add(-time.Hour))
	s.expect("test_admin", storedCount, "0")

	// Two commands at once: the withdrawal comes while enable waits for the database.
	err := d.enable(ctx, func() (*client, error) {
		if err := d.disable(ctx, s.as("policy"), now); err != nil {
			t.Error(err)
		}
		return s.as("policy")()
	}, keep, now)
	if !errors.Is(err, errChangedMeanwhile) {
		t.Errorf("enable ended with %v", err)
	}
	d.state(t, stateOff)
	if d.authorize(current()) == nil {
		t.Error("enable undid a withdrawal")
	}

	// The record cannot be written: the database still deletes, and the command fails.
	if records("/does/not/exist").disable(ctx, s.as("policy"), now) == nil {
		t.Error("success without a record")
	}
	if current().Enabled {
		t.Error("the database was not told")
	}
}

// The API tells "off" from "nothing found" with this view.
func TestReadPolicy(t *testing.T) {
	s := startServer(t)
	s.setUp()
	ctx, now := context.Background(), time.Now().UTC()
	db := s.client("test_policy")
	s.expect("test_read_flows", readPolicy, "")
	got := func(enabled, hours string) policy {
		t.Helper()
		p, err := loadPolicy(ctx, db)
		if err != nil {
			t.Fatal(err)
		}
		f := strings.Split(s.value("test_read_flows", readPolicy), "\t")
		cutoff := "4102444800" // 2100: everything has expired
		if p.Enabled {
			cutoff = s.value("test_admin", "SELECT toUnixTimestamp(events) FROM flowwatch.cutoffs")
		}
		if len(f) != 4 || f[0] != enabled || f[1] != hours || f[3] != jsonNumber(p.Revision) {
			t.Errorf("%q, want %s and %s for revision %d", f, enabled, hours, p.Revision)
		} else if a, b := seconds(t, f[2]), seconds(t, cutoff); b-a < 0 || b-a > 5 {
			t.Errorf("cutoff %d, in the views %d", a, b)
		}
		return p
	}
	s.enable(keep, now.Add(-20*time.Hour))
	got("1", "24")
	s.enable(policy{RawHours: 2, HourlyDays: 3, DailyDays: 3}, now.Add(-time.Hour))
	got("1", "2")
	s.enable(keep, now)
	p := got("1", "24")
	// The shorter limit still counts for what began before it was replaced.
	floor := seconds(t, s.value("test_read_flows", "SELECT cutoff_utc FROM flowwatch.read_policy"))
	if want := now.Add(-2 * time.Hour).Unix(); floor < want || floor > want+60 {
		t.Errorf("cutoff %d, want about %d", floor, want)
	}

	// Two newest rows: no answer.
	s.exec("INSERT INTO flowwatch.policy SELECT * FROM flowwatch.policy WHERE revision = " + jsonNumber(p.Revision))
	s.expect("test_read_flows", readPolicy, "")
	if err := disable(ctx, db, now); err != nil {
		t.Fatal(err)
	}
	got("0", "0")

	for role, allowed := range map[string]bool{"read_flows": true, "read_totals": false, "writer": false, "maintenance": false, "policy": false} {
		if err := s.client("test_"+role).exec(ctx, readPolicy, nil); (err == nil) != allowed {
			t.Errorf("%s: %v", role, err)
		}
	}
	for _, table := range []string{"policy", "cutoffs"} {
		if s.client("test_read_flows").exec(ctx, "SELECT * FROM flowwatch."+table, nil) == nil {
			t.Errorf("the reader can read %s", table)
		}
	}
}

func jsonNumber(n uint64) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func seconds(t *testing.T, text string) (n int64) {
	t.Helper()
	if err := json.Unmarshal([]byte(text), &n); err != nil {
		t.Fatal(err)
	}
	return n
}
