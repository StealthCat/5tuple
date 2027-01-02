package main

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// site is everything that an opt-in needs: two folders, a running grant service with its
// disposable identities, and the commands. The clock only moves if a test moves it.
type site struct {
	command
	t       testing.TB
	lab     *lab
	service *running
	now     time.Time
	addr    string
	m       *maintainer // proves for every opt-in, unless it is taken away
	edit    []func(*grantService)
}

func newSite(t testing.TB, connect connector) *site {
	t.Helper()
	s := &site{t: t, lab: newLab(t), now: time.Now().Add(-time.Hour)}
	s.command = command{record: recordDir(t), live: liveDir(t), connect: connect, clock: func() time.Time { return s.now }}
	s.ask = func(ctx context.Context, question, id string) error {
		r := roleDisable
		for _, x := range grantRoles {
			if _, ok := x.questions[question]; ok {
				r = x
			}
		}
		name := ""
		for n, x := range roleNames {
			if x == r {
				name = n
			}
		}
		return asking(r, s.addr, s.lab.clients[name].get)(ctx, question, id)
	}
	// Each time before the command asks whether a proof is there, maintain looks for work.
	s.boot, s.pause = bootTime, time.Millisecond
	s.command.prove = func(ctx context.Context, question string, values ...string) ([]string, error) {
		if question == askConsume {
			if s.m == nil {
				s.m = s.maintainer()
			}
			if _, err := s.m.answer(ctx, &maintenanceResult{}); err != nil {
				t.Log(err)
			}
		}
		return proving(roleEnable, s.addr, s.lab.clients["enable"].get)(ctx, question, values...)
	}
	return s
}

// maintainer is the real one, for this record and database. It takes no lock.
func (s *site) maintainer() *maintainer {
	s.t.Helper()
	c, err := s.connect()
	if err != nil {
		s.t.Fatal(err)
	}
	if c, err = newClient(c.url, "test_maintenance", "TEST-ONLY"); err != nil {
		s.t.Fatal(err)
	}
	m := newMaintainer(c, s.record, s.ask)
	m.alone, m.boot = always, func() time.Duration { return s.boot() }
	m.prove = func(ctx context.Context, question string, values ...string) ([]string, error) {
		return proving(roleMaintain, s.addr, s.lab.clients["maintain"].get)(ctx, question, values...)
	}
	return m
}

// serve starts a grant service, or another one after the last was killed.
func (s *site) serve() {
	s.t.Helper()
	g, err := startGrants(s.t, s.record, s.live, s.lab.server, s.edit...)
	if err != nil {
		s.t.Fatal(err)
	}
	s.service, s.addr = g, g.addr
}

// fresh is a new lab that has been turned off once, as a harness does it.
func (s *site) fresh() {
	s.t.Helper()
	s.serve()
	if out, err := s.disable(context.Background(), disableOptions{fresh: true}); err != nil {
		s.t.Fatalf("%+v, %v", out, err)
	}
	s.service.see()
}

func (s *site) on(p policy) {
	s.t.Helper()
	s.now = s.now.Add(time.Millisecond)
	s.service.see()
	if err := s.enable(context.Background(), p); err != nil {
		s.t.Fatal(err)
	}
}

func (s *site) off() {
	s.t.Helper()
	s.now = s.now.Add(time.Millisecond)
	s.service.see() // as it does every 100 ms
	if out, err := s.disable(context.Background(), disableOptions{}); err != nil {
		s.t.Fatalf("%+v, %v", out, err)
	}
	s.service.see()
}

// active shows a whole opt-in to a new service, without the commands and the database.
func (s *site) active(g record) {
	s.t.Helper()
	s.record.write(s.t, string(record{1, stateOff, 0, 0, 1, "T", ""}.line()))
	s.serve()
	for _, r := range []record{g.preparation(), g} {
		s.live.write(s.t, string(r.line()))
		s.record.write(s.t, string(r.line()))
		if r != g {
			proveAll(&s.service.witness, g)
		}
		s.service.see()
	}
}

// saveKeys writes an identity for a program that a test starts. Another program deletes it
// when the test ends, however it ends. No cleanup of its own would survive a hard kill.
func saveKeys(t testing.TB, f files) string {
	t.Helper()
	dir, err := os.MkdirTemp("/dev/shm", "5tuple-test-")
	if err != nil {
		t.Fatal(err)
	}
	// It waits for the end of its input, which comes with the end of this process.
	guard := exec.Command("/bin/sh", "-c", `cat >/dev/null; rm -f -- "$1"/*; rmdir -- "$1"`, "sh", dir)
	guard.SysProcAttr = &syscall.SysProcAttr{Setsid: true} // an interrupt does not reach it
	alive, err := guard.StdinPipe()
	if err == nil {
		err = guard.Start()
	}
	if err != nil {
		os.RemoveAll(dir)
		t.Fatal(err)
	}
	t.Cleanup(func() {
		alive.Close()
		_ = guard.Wait()
		if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("keys are left: %v", err)
		}
	})
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, b := range f {
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o444); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// permitted asks the service what the API would ask.
func (s *site) permitted() bool {
	if s.service == nil || s.service.dead {
		return false
	}
	a, err := askAllow(s.addr, s.lab.clients["api"])
	if err != nil {
		return false
	}
	a.complete()
	waitFor(s.t, func() bool { return s.service.count() == 0 })
	return true
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func nanos(t *testing.T, text string) time.Time {
	t.Helper()
	n, ok := new(big.Int).SetString(text, 10)
	if !ok {
		t.Fatal(text)
	}
	s, ns := new(big.Int).DivMod(n, big.NewInt(1e9), new(big.Int))
	return time.Unix(s.Int64(), ns.Int64())
}

func TestRevisionCases(t *testing.T) {
	type rows [][2]any
	var f struct {
		Policy_rows []struct {
			Name string
			Rows rows
			On   bool
		}
		Revisions []struct {
			Name                        string
			Rows                        rows
			Clock_ns, Prepared_revision string
			Opt_in_revision             *string
			Withdrawal_revision         string
			Withdrawal_may_finish       bool
		}
	}
	fixture(t, "commands-v2.json", &f)
	number := func(text string) (n uint64) {
		if text != "" {
			if _, err := fmt.Sscan(text, &n); err != nil {
				t.Fatal(err)
			}
		}
		return n
	}
	load := func(in rows) policy {
		var out []policy
		for _, r := range in {
			out = append(out, policy{Revision: number(r[0].(string)), Enabled: r[1].(bool), RawHours: 24, HourlyDays: 30, DailyDays: 30})
		}
		// As loadPolicy sorts them.
		slices.SortStableFunc(out, func(a, b policy) int {
			switch {
			case a.Revision != b.Revision && a.Revision < b.Revision, a.Revision == b.Revision && a.Enabled && !b.Enabled:
				return -1
			case a.Revision == b.Revision && a.Enabled == b.Enabled:
				return 0
			}
			return 1
		})
		return newest(out)
	}
	for _, c := range f.Policy_rows {
		if got := load(c.Rows).on(); got != c.On {
			t.Errorf("%s: on is %t", c.Name, got)
		}
	}
	for _, c := range f.Revisions {
		p, clock := load(c.Rows), nanos(t, c.Clock_ns)
		r, err := optInRevision(p, clock)
		if c.Opt_in_revision == nil && err == nil || c.Opt_in_revision != nil && (err != nil || r != number(*c.Opt_in_revision)) {
			t.Errorf("%s: opt-in %d, %v", c.Name, r, err)
		}
		if r, higher := withdrawalRevision(p, number(c.Prepared_revision), clock); r != number(c.Withdrawal_revision) || higher != c.Withdrawal_may_finish {
			t.Errorf("%s: withdrawal %d, %t", c.Name, r, higher)
		}
	}
	if len(f.Policy_rows) < 8 || len(f.Revisions) < 13 {
		t.Error("cases are missing")
	}
}

// What disable reports in every case, and what it leaves behind.
func TestDisableCases(t *testing.T) {
	db := startServer(t)
	db.setUp()
	var f struct {
		Disable []struct {
			Name, Command, Before, Flag, Live, Newest_policy string
			Fails                                            []string
			Request_recorded, Access_fenced, Purge_verified  bool
			Exit_zero                                        bool
			Record_afterwards, Live_afterwards               string
			Exposed_to_readers                               bool
			Policy_rows, Rows_in_seven_tables                int
			Off, Answer                                      string
		}
	}
	fixture(t, "commands-v2.json", &f)
	if len(f.Disable) != 30 {
		t.Fatal("cases are missing")
	}
	ctx := context.Background()
	for _, c := range f.Disable {
		if os.Geteuid() == 0 && (slices.Contains(c.Fails, "record") || slices.Contains(c.Fails, "live folder") && len(c.Fails) > 1) {
			t.Logf("%s: not tested, because root can write everywhere", c.Name)
			continue
		}
		db.exec("TRUNCATE TABLE flowwatch.policy")
		for _, table := range activityTables {
			db.exec("TRUNCATE TABLE flowwatch." + table)
		}
		s := newSite(t, db.as("policy"))
		grant := record{1, stateEnabled, 7, 1, 0, "FOREIGN", ""}
		switch c.Before {
		case "missing":
			s.serve()
		case "withdrawn":
			s.fresh()
			if !c.Exit_zero {
				s.record.put(t, record{State: stateWithdrawn, WithdrawnAt: 1798735500000})
				break
			}
			s.on(keep)
			cut, stop := context.WithCancel(ctx)
			ask := s.ask
			s.ask = func(context.Context, string, string) error { stop(); return errNotGranted }
			if _, err := s.disable(cut, disableOptions{}); err == nil {
				t.Errorf("%s: not interrupted", c.Name)
			}
			s.ask = ask
		case "prepared":
			s.fresh()
			s.at = func(step int) {
				if step == 5 {
					panic("killed")
				}
			}
			func() {
				defer func() { _ = recover() }()
				_ = s.enable(ctx, keep)
			}()
			s.at = nil
			s.record.state(t, statePrepared)
		default:
			s.fresh()
			if c.Before != "off" {
				s.on(keep)
			}
			switch c.Before {
			case "changing":
				s.record.put(t, record{State: stateChanging})
			case "damaged":
				s.record.write(t, "{")
			}
		}
		if c.Newest_policy == "on" {
			if err := enable(ctx, db.client("test_policy"), keep, s.now.Add(time.Millisecond)); err != nil {
				t.Fatal(err)
			}
		}
		if c.Live != "" {
			s.live.write(t, string(grant.line()))
		}
		if c.Policy_rows > 0 {
			if err := savePolicy(ctx, db.client("test_policy"), policy{}, s.now.Add(-time.Hour)); err != nil {
				t.Fatal(err)
			}
		}
		var lost *apiAnswer
		if c.Off == "older than the last opt-in" {
			// The last withdrawal did everything but the drain. Then the off from before returns.
			before, err := os.ReadFile(filepath.Join(string(s.record), recordName))
			if err != nil {
				t.Fatal(err)
			}
			s.on(keep)
			if lost, err = askAllow(s.addr, s.lab.clients["api"]); err != nil {
				t.Fatal(err)
			}
			defer lost.lose()
			s.now, s.wait = s.now.Add(time.Millisecond), 100*time.Millisecond
			if out, err := s.disable(ctx, disableOptions{}); err == nil || out.Fenced || !out.Purged {
				t.Errorf("%s: %+v, %v", c.Name, out, err)
			}
			if c.Answer == "lost" {
				lost.lose()
				waitFor(t, func() bool { return s.service.count() == 0 })
			}
			for _, d := range []records{s.record, s.live} {
				for _, m := range must(d.markers()) {
					os.Remove(filepath.Join(string(d), m.Token))
				}
			}
			os.Remove(filepath.Join(string(s.live), recordName))
			s.record.write(t, string(before))
			s.service.see()
			if s.enable(ctx, keep) == nil {
				t.Errorf("%s: enabled", c.Name)
			}
			if got, _ := os.ReadFile(filepath.Join(string(s.record), recordName)); string(got) != string(before) || !s.live.empty() {
				t.Errorf("%s: a refused opt-in changed something", c.Name)
			}
		} else if c.Answer != "" {
			h, err := os.OpenFile(filepath.Join(string(s.live), admission), os.O_RDWR, 0)
			if err != nil || flock(h, syscall.LOCK_SH) != nil {
				t.Fatal(err)
			}
			defer h.Close()
			s.wait = 100 * time.Millisecond
		}
		if c.Before == "enabled" || c.Rows_in_seven_tables > 0 {
			db.exec("INSERT INTO flowwatch.hours SELECT now(), now()")
		}
		var undo []func()
		chmod := func(d records) {
			if err := os.Chmod(string(d), 0o555); err != nil {
				t.Fatal(err)
			}
			undo = append(undo, func() { _ = os.Chmod(string(d), 0o755) })
		}
		for _, what := range c.Fails {
			switch what {
			case "witness":
				s.service.kill()
			case "keys":
				for name := range s.lab.clients {
					s.lab.clients[name] = files{}
				}
			case "database":
				s.connect = away
			case "record":
				chmod(s.record)
			case "live folder":
				if len(c.Fails) > 1 {
					chmod(s.live)
				} else {
					s.live = "/does/not/exist"
				}
			case "record lock":
				h, err := os.OpenFile(filepath.Join(string(s.record), recordName+".lock"), os.O_RDWR, 0)
				if err != nil || flock(h, syscall.LOCK_EX) != nil {
					t.Fatal(err)
				}
				undo = append(undo, func() { h.Close() })
			case "revision":
				// The highest revision is taken. The grant goes on to name its own.
				db.exec("INSERT INTO flowwatch.policy SELECT 18446744073709551615, true, enabled_since, changed_at, 24, 30, 30 FROM flowwatch.policy ORDER BY revision DESC LIMIT 1")
			default:
				t.Fatalf("unknown failure %q", what)
			}
		}
		s.now = s.now.Add(time.Millisecond)
		o := disableOptions{fresh: c.Flag == "-fresh-lab"}
		command := s.command
		if c.Command == "disable-durable" {
			command.live = ""
		}
		began := time.Now()
		out, err := command.disable(ctx, o)
		if out.Recorded != c.Request_recorded || out.Fenced != c.Access_fenced || out.Purged != c.Purge_verified || (err == nil) != c.Exit_zero || out.Deleted != out.Purged {
			t.Errorf("%s: %+v, %v", c.Name, out, err)
		}
		if took := time.Since(began); took > 5*time.Second {
			t.Errorf("%s: took %s", c.Name, took)
		}
		exposed := out.BlockedBy == "database" || out.BlockedBy == blockedByNothing
		if exposed != c.Exposed_to_readers || exposed != (err != nil && strings.Contains(err.Error(), "DETAIL IS NOT BLOCKED")) {
			t.Errorf("%s: blocked by %s: %v", c.Name, out.BlockedBy, err)
		}
		if s.service != nil && !s.service.dead && c.Live == "" && s.permitted() != exposed {
			t.Errorf("%s: the service permits %t", c.Name, !exposed)
		}
		r, readErr := s.record.read()
		marked, _ := s.record.markers()
		switch want := c.Record_afterwards; want {
		case "marker":
			if len(marked) == 0 {
				t.Errorf("%s: no marker", c.Name)
			}
		default:
			if readErr != nil || r.State != want || len(marked) > 0 {
				t.Errorf("%s: the record is %+v, %v", c.Name, r, readErr)
			}
		}
		if c.Live_afterwards == "marker" {
			if m, _ := s.live.markers(); len(m) == 0 {
				t.Errorf("%s: no marker in the live folder", c.Name)
			}
		}
		if c.Exit_zero {
			// A complete withdrawal is the only thing that an opt-in needs.
			s.service.see()
			s.on(keep)
			if !s.permitted() {
				t.Errorf("%s: a new opt-in does not permit", c.Name)
			}
		} else if s.enable(ctx, keep) == nil {
			t.Errorf("%s: enable passed", c.Name)
		}
		if c.Purge_verified && !c.Exit_zero && db.left() != "" {
			t.Errorf("%s: still stored: %s", c.Name, db.left())
		}
		for _, f := range undo {
			f()
		}
		s.service.kill()
	}
}

func (s *server) left() string {
	var n []string
	for _, t := range activityTables {
		if v := s.value("test_admin", "SELECT count() FROM flowwatch."+t); v != "0" {
			n = append(n, t+"="+v)
		}
	}
	return strings.Join(n, " ")
}

// enable stops, fails or is overtaken at every step.
func TestEnableCases(t *testing.T) {
	db := startServer(t)
	db.setUp()
	var f struct {
		Enable []struct {
			Step                         int
			Fails_or_stops_here          string
			Record, Live, Policy         string
			Allow_store_promote_possible bool
		}
	}
	fixture(t, "commands-v2.json", &f)
	if len(f.Enable) != 8 {
		t.Fatal("cases are missing")
	}
	ctx := context.Background()
	s := newSite(t, db.as("policy"))
	s.fresh()
	current := func() policy {
		p, err := loadPolicy(ctx, db.client("test_policy"))
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	holds := func(d records, want string) bool {
		r, err := d.read()
		for _, w := range strings.Split(want, " or ") {
			if w == "grant" {
				w = stateEnabled
			}
			if w == "empty" && d.empty() || err == nil && r.State == w {
				return true
			}
		}
		return false
	}
	recover1 := func(name string) {
		t.Helper()
		s.off()
		if s.permitted() || current().Enabled {
			t.Errorf("%s: still on after disable", name)
		}
	}

	// Killed just before each step: everything earlier has happened, nothing later.
	for _, c := range f.Enable {
		name := fmt.Sprintf("killed before step %d", c.Step)
		s.now = s.now.Add(time.Millisecond)
		s.service.see()
		s.at = func(step int) {
			if step == c.Step {
				panic("killed")
			}
		}
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s: not reached", name)
				}
			}()
			_ = s.enable(ctx, keep)
		}()
		s.at = nil
		if !holds(s.record, c.Record) || !holds(s.live, c.Live) {
			r, _ := s.record.read()
			l, _ := s.live.read()
			t.Errorf("%s: record %q, live %q", name, r.State, l.State)
		}
		if got := current().on(); strings.Contains(c.Policy, "on") && !strings.Contains(c.Policy, "off") != got || c.Policy == "off" && got {
			t.Errorf("%s: policy on is %t", name, got)
		}
		if got := s.permitted(); got && !c.Allow_store_promote_possible || c.Step == 8 && !got {
			t.Errorf("%s: permits is %t", name, got)
		}
		if c.Step > 1 && c.Step != 2 && s.enable(ctx, keep) == nil {
			t.Errorf("%s: a repeated opt-in passed", name)
		}
		recover1(name)
	}

	// The service says no, or its answer is lost.
	ask := s.ask
	for question, want := range map[string]error{askPrepared: errNotConfirmed, askActive: errMaybeActive} {
		s.now = s.now.Add(time.Millisecond)
		s.ask = func(ctx context.Context, q, id string) error {
			if err := ask(ctx, q, id); err != nil || q == question {
				return errNotGranted
			}
			return nil
		}
		if err := s.enable(ctx, keep); !errors.Is(err, want) {
			t.Errorf("%s lost: %v", question, err)
		}
		if got := s.permitted(); got != (question == askActive) {
			t.Errorf("%s lost: permits is %t", question, got)
		}
		s.ask = ask
		recover1(question)
	}

	// A withdrawal overtakes the opt-in before every step. No later step may pass.
	for step := 2; step <= 8; step++ {
		name := fmt.Sprintf("withdrawn before step %d", step)
		s.now = s.now.Add(time.Millisecond)
		s.service.see()
		if step == 7 {
			// Step 7 runs under the lock, so a complete withdrawal has to wait. Only the
			// marker gets through.
			s.at = func(n int) {
				if n == step {
					if err := s.live.mark(s.now.UnixMilli()); err != nil {
						t.Error(err)
					}
				}
			}
		} else {
			s.at = func(n int) {
				if n == step {
					s.at = nil
					s.off()
				}
			}
		}
		err := s.enable(ctx, keep)
		s.at = nil
		if err == nil {
			t.Errorf("%s: the opt-in succeeded", name)
		}
		if step >= 7 != errors.Is(err, errMaybeActive) {
			t.Errorf("%s: %v", name, err)
		}
		if s.permitted() || current().Enabled != (step == 7) {
			t.Errorf("%s: still on", name)
		}
		if step != 7 {
			s.record.state(t, stateOff)
		}
		recover1(name)
	}

	// Another command withdraws after the policy was read and before it is turned on. Without
	// the condition, the late row would be the newest.
	for _, condition := range []bool{true, false} {
		s.off()
		c := db.client("test_policy")
		seen := current()
		s.now = s.now.Add(time.Second)
		p := keep
		p.Enabled, p.SinceMilli, p.Changed = true, s.now.UnixMilli(), s.now.UnixMilli()
		var err error
		if p.Revision, err = optInRevision(seen, s.now); err != nil {
			t.Fatal(err)
		}
		s.now = s.now.Add(-time.Second) // the clock is set back, and the prepared revision is not known
		if err := withdraw(ctx, c, 0, s.now, always); err != nil {
			t.Fatal(err)
		}
		if condition {
			err = turnOn(ctx, c, seen, p, must(askServer(ctx, c)).At, always)
		} else {
			err = c.exec(ctx, policyRow, p.params())
		}
		if (err == nil) == condition || current().on() == condition {
			t.Errorf("condition %t: %v, policy on is %t", condition, err, current().on())
		}
		s.now = s.now.Add(2 * time.Second)
	}
	db.exec("TRUNCATE TABLE flowwatch.policy")
	s.off()

	// Somebody adds a row with the same revision and other limits.
	s.now = s.now.Add(time.Millisecond)
	s.at = func(step int) {
		if step == 6 {
			db.exec("INSERT INTO flowwatch.policy SELECT revision, enabled, enabled_since, changed_at, 2, 3, 3 FROM flowwatch.policy ORDER BY revision DESC LIMIT 1")
		}
	}
	db.exec("INSERT INTO flowwatch.hours SELECT now(), now()")
	if err := s.enable(ctx, keep); err == nil {
		t.Error("enabled although activity was stored")
	}
	db.exec("TRUNCATE TABLE flowwatch.hours")
	w := db.writer(s.now)
	w.record = s.record
	if err := s.enable(ctx, keep); err != nil { // after the last look of enable
		t.Logf("enable: %v", err)
	}
	s.at = nil
	if p := current(); !p.tied || p.on() {
		t.Errorf("%+v", p)
	}
	if _, err := w.permitted(ctx); !errors.Is(err, errDisabled) {
		t.Errorf("the writer accepts an ambiguous policy: %v", err)
	}
	recover1("ambiguous limits")
	for name, change := range map[string]string{"limits": "2, 3, 3", "start": ""} {
		saved := keep
		saved.Enabled, saved.Revision, saved.SinceMilli = true, 5, 1000
		db.exec("TRUNCATE TABLE flowwatch.policy")
		if change == "" {
			change, saved.SinceMilli = "24, 30, 30", 2000
		}
		db.exec("INSERT INTO flowwatch.policy SELECT 5, true, toDateTime64(1, 3, 'UTC'), now64(3), " + change)
		if confirmPolicy(ctx, db.client("test_policy"), saved) == nil {
			t.Errorf("other %s with the same revision were accepted", name)
		}
	}

	// Two opt-ins that have read the same policy.
	db.exec("TRUNCATE TABLE flowwatch.policy")
	s.off()
	s.now = s.now.Add(time.Millisecond)
	second := errors.New("not run")
	s.at = func(step int) {
		if step == 2 { // the first has read everything. Now the second runs completely
			s.at = nil
			second = s.enable(ctx, keep)
		}
	}
	first := s.enable(ctx, keep)
	if second != nil || first == nil {
		t.Errorf("two opt-ins: %v and %v", first, second)
	}
	recover1("two opt-ins")

	// What an opt-in refuses from the beginning, without changing anything.
	before := s.record.state(t, stateOff)
	for name, spoil := range map[string]func() func(){
		"clock behind the withdrawal": func() func() { old := s.now; s.now = old.Add(-time.Hour); return func() { s.now = old } },
		"something in the live folder": func() func() {
			path := filepath.Join(string(s.live), "x")
			_ = os.WriteFile(path, nil, 0o644)
			return func() { os.Remove(path) }
		},
		"no live folder":      func() func() { old := s.live; s.live = ""; return func() { s.live = old } },
		"one folder for both": func() func() { old := s.live; s.live = s.record; return func() { s.live = old } },
		"database away":       func() func() { old := s.connect; s.connect = away; return func() { s.connect = old } },
	} {
		undo := spoil()
		if s.enable(ctx, keep) == nil {
			t.Errorf("%s: enabled", name)
		}
		undo()
		if s.record.state(t, stateOff) != before {
			t.Errorf("%s: the record changed", name)
		}
	}
	s.now = s.now.Add(time.Millisecond)
	s.on(keep) // control
	if !s.permitted() {
		t.Error("control: not permitted")
	}
	// A directory sync that fails after the rename would look the same as this.
	s.off()
}

// An API answer that is still out keeps the withdrawal open, and ends it when it completes.
func TestDrain(t *testing.T) {
	s := newSite(t, nil)
	g := grants(t)["A"]
	s.active(g)
	a, err := askAllow(s.addr, s.lab.clients["api"])
	if err != nil {
		t.Fatal(err)
	}
	if err := s.live.mark(1798735500000); err != nil {
		t.Fatal(err)
	}
	short, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	began := time.Now()
	if _, err := s.drain(short, g.generation()); err == nil || time.Since(began) > time.Second {
		t.Errorf("drained while an answer is out: %v after %s", err, time.Since(began))
	}
	time.AfterFunc(200*time.Millisecond, a.complete)
	f, err := s.drain(context.Background(), g.generation())
	if err != nil || time.Since(began) < 400*time.Millisecond {
		t.Fatalf("%v after %s", err, time.Since(began))
	}
	f.Close()

	// What changes between the lock and the end of the drain.
	ask, path := s.ask, filepath.Join(string(s.live), admission)
	for name, c := range map[string]struct{ do, undo func() error }{
		"the lock file is replaced": {func() error { return errors.Join(os.Remove(path), os.WriteFile(path, nil, 0o644)) }, func() error { return nil }},
		"the lock file is removed":  {func() error { return os.Remove(path) }, func() error { return os.WriteFile(path, nil, 0o644) }},
		"the marker is gone": {func() error {
			old, _ := filepath.Glob(filepath.Join(string(s.live), "withdrawn-*"))
			return os.Rename(old[0], filepath.Join(string(s.live), recordName))
		}, func() error { return s.live.mark(1798735500000) }},
	} {
		s.ask = func(ctx context.Context, q, id string) error { return errors.Join(ask(ctx, q, id), c.do()) }
		if _, err := s.drain(context.Background(), g.generation()); err == nil {
			t.Errorf("%s: drained", name)
		}
		if err := c.undo(); err != nil {
			t.Fatal(err)
		}
	}
}

// Many answers are lost. The service keeps exactly one lock for all of them, and nothing
// that comes later makes it forget.
func TestManyLostAnswers(t *testing.T) {
	s := newSite(t, nil)
	g := grants(t)["A"]
	s.active(g)
	held := func() int {
		files, err := os.ReadDir("/proc/self/fd")
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, f := range files {
			if to, _ := os.Readlink("/proc/self/fd/" + f.Name()); to == filepath.Join(string(s.live), admission) {
				n++
			}
		}
		return n
	}
	lose := func(n int) {
		for range n {
			a, err := askAllow(s.addr, s.lab.clients["api"])
			if err != nil {
				t.Fatal(err)
			}
			a.lose()
			waitFor(t, func() bool { return s.service.count() == 0 })
		}
	}
	lose(5)
	first := stacks()
	lose(300)
	waitFor(t, func() bool { return held() == 1 && stacks() <= first+2 })
	a, err := askAllow(s.addr, s.lab.clients["api"])
	if err != nil {
		t.Fatal(err)
	}
	a.complete() // proves nothing about the others
	waitFor(t, func() bool { return s.service.count() == 0 })
	if err := s.live.mark(2000000000000); err != nil {
		t.Fatal(err)
	}
	short, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if _, err := s.drain(short, g.generation()); err == nil {
		t.Error("drained after lost answers")
	}
	// Not even off and an empty folder make this service begin anew.
	marked, _ := s.live.markers()
	for _, m := range marked {
		os.Remove(filepath.Join(string(s.live), m.Token))
	}
	s.record.write(t, string(record{1, stateOff, 0, 0, 1, "U", ""}.line()))
	s.service.see()
	b := grants(t)["B"]
	for _, r := range []record{b.preparation(), b} {
		s.live.write(t, string(r.line()))
		s.record.write(t, string(r.line()))
		s.service.see()
	}
	if s.permitted() {
		t.Error("a new grant was permitted by a service with an uncertain answer")
	}
}

func stacks() int {
	n := 0
	for _, p := range strings.Split(allStacks(), "\n\n") {
		if strings.Contains(p, "grantService") {
			n++
		}
	}
	return n
}

// The programs themselves, with identities that exist only while this test runs: storage
// goes away, detail is withdrawn, storage and the programs return.
func TestWithdrawalDuringOutage(t *testing.T) {
	s := startServer(t)
	s.setUp()
	d, live, l := recordDir(t), liveDir(t), newLab(t)
	base := filepath.Dir(string(d))
	program, secret := filepath.Join(base, "flowwatch-store"), filepath.Join(base, "password")
	if out, err := exec.Command("go", "build", "-o", program, ".").CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	if err := os.WriteFile(secret, []byte("TEST-ONLY"), 0o600); err != nil {
		t.Fatal(err)
	}
	keys := map[string]string{}
	keys["service"] = saveKeys(t, l.server)
	for name, f := range l.clients {
		keys[name] = saveKeys(t, f)
	}
	addr := fmt.Sprintf("127.0.0.1:%d", freePort(t))
	command := func(role, key, input string, args ...string) *exec.Cmd {
		cmd := exec.Command(program, args...)
		cmd.Stdin = strings.NewReader(input)
		cmd.Env = []string{"FLOWWATCH_FLOW_OUTPUT=on", "FLOWWATCH_DETAIL_STORAGE=on", "FLOWWATCH_CLICKHOUSE_URL=" + s.url,
			"FLOWWATCH_CLICKHOUSE_USER=test_" + role, "FLOWWATCH_CLICKHOUSE_PASSWORD_FILE=" + secret, recordEnv + "=" + string(d),
			grantEnv + "=" + addr, grantKeysEnv + "=" + keys[key]}
		if key != "writer" && key != "maintain" {
			cmd.Env = append(cmd.Env, liveEnv+"="+string(live))
		}
		return cmd
	}
	run := func(role, key, input string, args ...string) (string, error) {
		out, err := command(role, key, input, args...).CombinedOutput()
		return string(out), err
	}
	must := func(role, key, input string, args ...string) string {
		t.Helper()
		out, err := run(role, key, input, args...)
		if err != nil {
			t.Fatalf("%v: %v %s", args, err, out)
		}
		return out
	}
	service := func() *exec.Cmd {
		cmd := command("none", "service", "", "grant-service")
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
		return cmd
	}
	ready := func() {
		t.Helper()
		// A new service needs a moment to see that everything is off.
		time.Sleep(400 * time.Millisecond)
	}
	maintain := func() string { return must("maintenance", "maintain", "", "maintain", "-once") }
	enableArgs := []string{"enable", "-raw-hours", "24", "-hourly-days", "30", "-daily-days", "30"}
	// Only while maintain runs can it prove what an opt-in needs.
	optIn := func() {
		t.Helper()
		cmd := command("maintenance", "maintain", "", "maintain")
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		began := time.Now()
		must("policy", "enable", "", enableArgs...)
		t.Logf("the opt-in took %s", time.Since(began).Round(time.Millisecond))
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}

	first := service()
	ready()
	if out, err := run("policy", "enable", "", enableArgs...); err == nil {
		t.Errorf("enabled without a record: %s", out)
	}
	must("policy", "disable", "", "disable", "-fresh-lab")
	ready()
	// A second service for the same folder ends at once, and the first goes on.
	busy := command("none", "service", "", "grant-service")
	busy.Env = append(busy.Env, grantEnv+"="+fmt.Sprintf("127.0.0.1:%d", freePort(t)))
	if out, err := busy.CombinedOutput(); err == nil || !strings.Contains(string(out), "another program holds") {
		t.Errorf("a second service: %v %s", err, out)
	}
	optIn()
	maintain()

	// The writer discards what arrives in its first minute, and stores what comes later.
	event := func(sequence int) string {
		now := time.Now().UTC()
		return flowSpec{sequence: sequence, at: now, exported: now, bytes: `"10"`}.line()
	}
	writer := command("writer", "writer", "", "write")
	writer.Stdin = nil
	input, err := writer.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	var report strings.Builder
	writer.Stderr = &report
	if err := writer.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = writer.Process.Kill() })
	time.Sleep(1100 * time.Millisecond) // flow times have whole seconds
	_, _ = input.Write([]byte(event(1)))
	maintain() // its minute begins after a run that is newer than its start
	for range 8 {
		time.Sleep(9 * time.Second)
		maintain()
	}
	_, _ = input.Write([]byte(event(2)))
	input.Close()
	if err := writer.Wait(); err != nil || !strings.Contains(report.String(), `"dropped_at_start":1`) || !strings.Contains(report.String(), `"written":1`) {
		t.Fatalf("writer: %v %s", err, report.String())
	}
	maintain()
	s.expect("test_read_flows", "SELECT groupArray(sequence) FROM flowwatch.live_flows", "[2]")

	docker(t, "stop", "-t", "10", s.container)
	if out, err := run("policy", "disable", "", "disable"); err == nil || !strings.Contains(out, `"request_recorded":true,"access_fenced":true,"purge_verified":false`) {
		t.Errorf("disable without a database: %v %s", err, out)
	}
	docker(t, "start", s.container)
	s.connect()

	// The database still has the old policy and the event. Nothing may use them.
	s.expect("test_admin", storedCount, "1")
	for range 2 { // each run is a restarted program
		out, err := run("writer", "writer", event(3), "write")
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
	if out := maintain(); !strings.Contains(out, `"purged":true`) || !strings.Contains(out, `"detail_record":"withdrawn"`) {
		t.Errorf("maintenance: %s", out)
	}
	if left := s.left(); left != "" {
		t.Error(left)
	}
	pending := d.state(t, stateWithdrawn)

	// The operator repeats it. That ends the withdrawal and permits nothing.
	must("policy", "disable", "", "disable")
	if off := d.state(t, stateOff); off.WithdrawnAt != pending.WithdrawnAt {
		t.Error("the time of the withdrawal changed")
	}
	if out, err := run("writer", "writer", event(4), "write"); err == nil {
		t.Errorf("the writer after the withdrawal: %s", out)
	}

	// Only enable permits again, from empty. Then the service is killed, and nobody can
	// replace it for this grant.
	ready()
	optIn()
	s.expect("test_read_flows", liveCount, "0")
	maintain()
	_ = first.Process.Kill()
	_ = first.Wait()
	service()
	ready()
	if out, err := run("maintenance", "maintain", "", "maintain", "-once"); err == nil || !strings.Contains(out, `"promotion_refused":true`) {
		t.Errorf("maintenance after the loss of the service: %v %s", err, out)
	}
	if out, err := run("policy", "disable", "", "disable"); err == nil || !strings.Contains(out, `"request_recorded":true,"access_fenced":false,"purge_verified":true`) {
		t.Errorf("disable after the loss of the service: %v %s", err, out)
	}
	d.state(t, stateWithdrawn)
	if out, err := run("policy", "disable", "", "disable-durable"); err == nil || !strings.Contains(out, `"access_fenced":false`) {
		t.Errorf("disable-durable: %v %s", err, out)
	}
	d.state(t, stateWithdrawn)
	if out, err := run("policy", "enable", "", enableArgs...); err == nil {
		t.Errorf("enabled over an unfinished withdrawal: %s", out)
	}
}
