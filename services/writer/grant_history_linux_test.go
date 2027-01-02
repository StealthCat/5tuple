package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// What a new opt-in needs to know about everything before it.

// dbStandIn answers every statement with what answer says.
func dbStandIn(t *testing.T, answer func(w http.ResponseWriter, r *http.Request, sql string)) *client {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		answer(w, r, string(b))
	}))
	t.Cleanup(s.Close)
	db, err := newClient(s.URL, "TEST-ONLY", "")
	if err != nil {
		t.Fatal(err)
	}
	return db
}

func refuse(w http.ResponseWriter, code string) {
	w.Header().Set("X-ClickHouse-Exception-Code", code)
	w.WriteHeader(http.StatusInternalServerError)
}

// Only 372 proves that a session is gone.
func TestSessionAnswers(t *testing.T) {
	var f struct {
		Session_answers []struct {
			Answers []string
			Fresh   bool `json:"fresh_opt_in"`
			Next    *struct {
				Answers []string
				Fresh   bool `json:"fresh_opt_in"`
			} `json:"next_attempt"`
		}
	}
	fixture(t, "writes-v2.json", &f)
	if len(f.Session_answers) != 11 {
		t.Fatal("cases are missing")
	}
	for _, c := range f.Session_answers {
		n := 0
		db := dbStandIn(t, func(w http.ResponseWriter, r *http.Request, sql string) {
			if q := r.URL.Query(); q.Get("session_id") != "x" || q.Get("session_check") != "1" || q.Get("close_session") != "1" {
				t.Errorf("asked with %v", q)
			}
			if n == 2 {
				t.Errorf("%q: a third question", c.Answers)
			}
			a := c.Answers[min(n, len(c.Answers)-1)]
			n++
			switch {
			case a == "372":
				refuse(w, "372")
			case strings.HasPrefix(a, "373"):
				refuse(w, "373")
			case strings.HasPrefix(a, "200 with the body 1"):
				fmt.Fprintln(w, 1)
			case strings.HasPrefix(a, "200 with another"):
				fmt.Fprintln(w, "Code: 999")
			case strings.HasPrefix(a, "200, cut"):
				w.Header().Set("Content-Length", "2")
				fmt.Fprint(w, "1")
			case a == "none":
				panic(http.ErrAbortHandler)
			default:
				refuse(w, "497")
			}
		})
		if err := db.gone(context.Background(), "x"); (err == nil) != c.Fresh {
			t.Errorf("%q: %v", c.Answers, err)
		}
		if c.Answers[0][:3] == "373" && n != 1 {
			t.Errorf("%q: asked %d times", c.Answers, n)
		}
		if c.Next != nil {
			n, c.Answers = 0, c.Next.Answers
			if err := db.gone(context.Background(), "x"); (err == nil) != c.Next.Fresh {
				t.Errorf("the next attempt: %v", err)
			}
		}
	}
}

// An attempt that failed is not continued: the next one reads the names again. Here another
// opt-in began and ended in between, and one of its statements is still open.
func TestNamesAreReadAgain(t *testing.T) {
	s := startServer(t)
	s.setUp()
	ctx, db := context.Background(), s.client("test_policy")
	now := time.Now().UTC().Add(-time.Minute)
	later := func() time.Time { now = now.Add(time.Second); return now }
	hold := func(m *maintainer) (session, chan error, *slowly) {
		x, err := m.db.as(maintainID).open(ctx, promoting, "checking")
		if err != nil {
			t.Fatal(err)
		}
		slow, held := x.db.slowed("TRUNCATE")
		x.db = slow
		finished := make(chan error, 1)
		go func() { finished <- x.exec(ctx, "checking", emptyTable, nil) }()
		<-held.reached
		return x, finished, held
	}
	must(0, enable(ctx, db, keep, later()))
	old := s.maintainer(time.Now().UTC())
	_, first, heldFirst := hold(old)
	must(0, withdraw(ctx, db, 0, later(), always))
	must(0, enable(ctx, db, keep, later()))
	m := s.maintainer(time.Now().UTC())
	stale := must(loadPolicy(ctx, m.db))
	if _, err := m.run(ctx); !busy(err) {
		t.Errorf("the first attempt: %v", err)
	}
	_, second, heldSecond := hold(old) // of the opt-in that is active now
	heldFirst.goOn <- true
	<-first
	must(0, withdraw(ctx, db, 0, later(), always))
	must(0, enable(ctx, db, keep, later()))
	_, third, heldThird := hold(old) // of one that the first attempt did not know
	heldSecond.goOn <- true
	<-second
	must(0, withdraw(ctx, db, 0, later(), always))
	must(0, enable(ctx, db, keep, later()))
	if err := m.db.settle(ctx, stale); err != nil {
		t.Errorf("the control with the old list: %v", err)
	}
	if _, err := m.run(ctx); !busy(err) {
		t.Errorf("the next attempt: %v", err)
	}
	heldThird.goOn <- true
	<-third
	s.maintain(m)
}

// The list of names must be complete and short enough to ask for all of them.
func TestPolicyHistory(t *testing.T) {
	var f struct {
		Policy_history []struct {
			Name, Of string
			Fresh    bool `json:"fresh_opt_in"`
		}
	}
	fixture(t, "writes-v2.json", &f)
	if len(f.Policy_history) != 8 {
		t.Fatal("cases are missing")
	}
	for _, c := range f.Policy_history {
		if strings.HasPrefix(c.Of, "enable") {
			continue // TestLastOptIn
		}
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			// The last opt-in is the one that is beginning, or active for maintenance.
			optIns, asked := 3, map[string]bool{}
			if _, err := fmt.Sscanf(c.Name, "%d opt-ins", &optIns); err != nil {
				optIns = 3
			}
			db := dbStandIn(t, func(w http.ResponseWriter, r *http.Request, sql string) {
				if name := r.URL.Query().Get("session_id"); name != "" {
					asked[name] = true
					if strings.Contains(c.Name, "longer than 5 s") {
						time.Sleep(900 * time.Millisecond)
					}
					refuse(w, "372")
					return
				}
				switch c.Name {
				case "unreadable":
					refuse(w, "497")
				case "empty":
				default:
					n := 2 * optIns
					for i := range n {
						if i == 0 && strings.HasPrefix(c.Name, "one row less") {
							continue // an opt-in, so that nothing else looks wrong
						}
						fmt.Fprintf(w, `{"revision":%d,"enabled":%t,"since":1,"changed":1,"raw_hours":24,"hourly_days":30,"daily_days":30,"counted":%d}`+"\n", i+1, i%2 == 0, n)
					}
				}
			})
			began := time.Now()
			p, err := loadPolicy(context.Background(), db)
			if err == nil {
				if _, err = optInRevision(p, time.Now()); err == nil {
					err = db.settle(context.Background(), p)
				}
			}
			if (err == nil) != c.Fresh || time.Since(began) > settleLimit+time.Second/2 {
				t.Errorf("%v after %s", err, time.Since(began))
			}
			if c.Fresh && len(asked) != 2*(optIns+1) {
				t.Errorf("asked for %d names", len(asked))
			}
		})
	}
}

// The hundredth opt-in is the last one, and maintenance can still check it.
func TestLastOptIn(t *testing.T) {
	db := startServer(t)
	db.setUp()
	s := newSite(t, db.as("policy"))
	s.fresh()
	s.on(keep)
	s.now = s.now.Add(time.Second)
	s.off()
	p, err := loadPolicy(context.Background(), db.client("test_policy"))
	if err != nil {
		t.Fatal(err)
	}
	db.exec(fmt.Sprintf("INSERT INTO flowwatch.policy SELECT %d - number, true, enabled_since, changed_at, 24, 30, 30 FROM (SELECT * FROM flowwatch.policy WHERE enabled ORDER BY revision LIMIT 1) AS p CROSS JOIN numbers(1, %d) AS n",
		p.enabled[0], 99-len(p.enabled)))
	for _, had := range []int{99, 100} {
		if p, err = loadPolicy(context.Background(), db.client("test_policy")); err != nil || len(p.enabled) != had {
			t.Fatalf("%d opt-ins: %v", len(p.enabled), err)
		}
		s.now = s.now.Add(time.Second)
		err := s.enable(context.Background(), keep)
		if had == 99 {
			if err != nil {
				t.Fatalf("the last one: %v", err)
			}
			db.maintain(db.maintainer(time.Now().UTC()))
			s.now = s.now.Add(time.Second)
			s.off()
		} else if err == nil || !strings.Contains(err.Error(), "as many opt-ins") || s.permitted() {
			t.Errorf("one too many: %v", err)
		}
	}
}

// holdFolder starts another process that holds the lock of the folder, until stop kills it.
func holdFolder(t *testing.T, d records, child string) (stop func()) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestOneMaintain$")
	cmd.Env = append(os.Environ(), "FLOWWATCH_TEST_SINGLE="+string(d), "FLOWWATCH_TEST_CHILD="+child)
	out, err := cmd.StdoutPipe()
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		t.Fatal(err)
	}
	pid, b := 0, make([]byte, 1)
	line := ""
	for !strings.HasPrefix(line, "single") || !strings.HasSuffix(line, "\n") {
		if strings.HasSuffix(line, "\n") {
			_, _ = fmt.Sscanf(line, "child %d", &pid)
			line = ""
		}
		if _, err := out.Read(b); err != nil {
			t.Fatal(err)
		}
		line += string(b)
	}
	if line != "single <nil>\n" {
		t.Fatal(line)
	}
	return func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		if pid > 0 {
			t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
		}
	}
}

// Two processes never promote at the same time, and nobody else is disturbed.
func TestOneMaintain(t *testing.T) {
	if d := os.Getenv("FLOWWATCH_TEST_SINGLE"); d != "" {
		err := records(d).single()()
		if err == nil && os.Getenv("FLOWWATCH_TEST_CHILD") != "" {
			child := exec.Command("sleep", "30")
			err = child.Start()
			fmt.Println("child", child.Process.Pid)
		}
		fmt.Println("single", err)
		if err == nil {
			time.Sleep(time.Minute)
		}
		return
	}
	d := recordDir(t)
	for _, child := range []string{"", "yes"} {
		stop := holdFolder(t, d, child)
		if d.single()() == nil {
			t.Error("two processes")
		}
		// The commands use another lock.
		if _, err := d.change(func(record, string) (record, error) {
			return record{Version: 1, State: stateOff, WithdrawnAt: 1, Token: "T"}, nil
		}); err != nil {
			t.Error(err)
		}
		stop()
		mine := d.single()
		if err := errors.Join(mine(), mine()); err != nil {
			t.Errorf("after a kill: %v", err)
		}
		if child == "" {
			d = recordDir(t) // this process keeps the lock until it ends
		}
	}
	if records(string(d)+"-missing").single()() == nil {
		t.Error("no folder")
	}
}

// Without the lock it deletes and does nothing else, and no run is complete.
func TestSecondMaintain(t *testing.T) {
	s := startServer(t)
	s.setUp()
	now := time.Now().UTC()
	s.enable(policy{RawHours: 2, HourlyDays: 3, DailyDays: 3}, now.Add(-time.Minute))
	s.maintain(s.maintainer(now))
	runs := s.value("test_admin", "SELECT count() FROM flowwatch.maintenance")
	s.store(now, flows(now, 1, 10, 5))
	s.exec("INSERT INTO flowwatch.incoming (sequence, observed_at, hour, expires_at) SELECT 9999, now() - toIntervalHour(4), toStartOfHour(now() - toIntervalHour(4)), now() + 3600")
	m := s.maintainer(now)
	m.alone = func() error { return errors.New("another") }
	if r, err := m.run(context.Background()); err == nil || r.Dropped != 1 || r.Admitted > 0 {
		t.Errorf("%+v, %v", r, err)
	}
	s.expect("test_admin", "SELECT count() FROM flowwatch.incoming", "10")
	s.expect("test_admin", "SELECT count() FROM flowwatch.maintenance", runs)
}

// After the clock was set back, a run from before the opt-in looks as if it came after it.
func TestFirstRun(t *testing.T) {
	var f struct {
		First_run struct {
			Discard struct {
				Cases []struct {
					Name   string
					Found  *time.Duration
					Starts time.Duration
					Sees   *time.Duration
					Takes  *time.Duration `json:"takes_from"`
				}
			}
			Freshness struct {
				Cases []struct {
					Name string
					Age  time.Duration `json:"run_age_when_first_seen_s"`
					Back time.Duration `json:"clock_set_back_s"`
					Ends time.Duration `json:"ends_after_s"`
				}
			}
			Cases []struct {
				Name    string
				Opt_in  int64   `json:"opt_in_ms"`
				Found   []int64 `json:"runs_found_ms"`
				New     *int64  `json:"new_run_ms"`
				Accepts bool
				Control *struct{ Without string }
			}
		}
	}
	fixture(t, "writes-v2.json", &f)
	if len(f.First_run.Cases) != 8 || len(f.First_run.Discard.Cases) != 8 || len(f.First_run.Freshness.Cases) != 3 {
		t.Fatal("cases are missing")
	}
	s := startServer(t)
	s.setUp()
	ctx := context.Background()
	run := func(ms int64) {
		s.exec(fmt.Sprintf("INSERT INTO flowwatch.maintenance SELECT fromUnixTimestamp64Milli(%d, 'UTC')", ms))
	}
	shift := time.Now().Truncate(time.Second).UnixMilli() - 1798805100000 // the table deletes old runs
	for _, c := range f.First_run.Cases {
		for _, rule := range []bool{true, false} {
			if !rule && c.Control == nil {
				continue
			}
			s.exec("TRUNCATE TABLE flowwatch.policy")
			s.exec("TRUNCATE TABLE flowwatch.maintenance")
			for _, ms := range c.Found {
				run(ms + shift)
			}
			p := keep
			at := time.UnixMilli(c.Opt_in + shift)
			p.Enabled, p.SinceMilli = true, at.UnixMilli()
			if err := savePolicy(ctx, s.client("test_policy"), p, at); err != nil {
				t.Fatal(err)
			}
			clock, mono := at.Add(time.Second), time.Hour
			if len(c.Found) > 0 && c.Found[0]-c.Opt_in < 300000 { // until the old run looks recent
				clock = time.UnixMilli(max(clock.UnixMilli(), c.Found[0]+shift))
			}
			w := s.writer(clock)
			w.now, w.mono, w.quiet = func() time.Time { return clock }, func() time.Duration { return mono }, quietStart
			if !rule {
				w.found.Store(new(int64))
			}
			accepts := func() bool {
				err := w.begin(ctx)
				mono += quietStart
				e, perr := parse(t, flowSpec{sequence: 1, at: clock, exported: clock, bytes: `"1"`}.line())
				if perr != nil {
					t.Fatal(perr)
				}
				_, ok := w.arrive(e)
				if ok && err != nil {
					t.Errorf("%s: open, although %v", c.Name, err)
				}
				return ok
			}
			if got := accepts(); got != !rule {
				t.Errorf("%s, rule %t: takes rows before any new run: %t", c.Name, rule, got)
			}
			if !rule {
				continue
			}
			if c.New != nil {
				run(*c.New + shift)
				clock = time.UnixMilli(max(*c.New+shift, clock.UnixMilli())).Add(2 * time.Second)
			}
			if got := accepts(); got != c.Accepts {
				t.Errorf("%s: takes rows: %t", c.Name, got)
			}
		}
	}

	// Everything is read and dropped until a full minute after that run was seen.
	begins := func(found *time.Duration) (w *writer, clock *time.Time, mono *time.Duration) {
		t.Helper()
		s.exec("TRUNCATE TABLE flowwatch.policy")
		s.exec("TRUNCATE TABLE flowwatch.maintenance")
		now := time.Now().Truncate(time.Second)
		p := keep
		p.Enabled, p.SinceMilli = true, now.Add(-time.Hour).UnixMilli()
		if err := savePolicy(ctx, s.client("test_policy"), p, now.Add(-time.Hour)); err != nil {
			t.Fatal(err)
		}
		if found != nil {
			run(now.Add(*found * time.Second).UnixMilli())
		}
		w, mono = s.writer(now), new(time.Duration)
		w.now, w.mono, w.quiet = func() time.Time { return now }, func() time.Duration { return *mono }, quietStart
		return w, &now, mono
	}
	takes := func(w *writer) bool {
		e, err := parse(t, flowSpec{sequence: 1, at: w.now(), exported: w.now(), bytes: `"1"`}.line())
		if err != nil {
			t.Fatal(err)
		}
		_, ok := w.arrive(e)
		return ok
	}
	for _, c := range f.First_run.Discard.Cases {
		for _, rule := range []bool{true, false} {
			if !rule && !strings.Contains(c.Name, "more than a minute") {
				continue
			}
			w, clock, mono := begins(c.Found)
			if !rule {
				w.found.Store(new(int64))
			}
			*mono = c.Starts * time.Second
			first := time.Duration(-1)
			for at := c.Starts; at < c.Starts+470; at++ {
				if c.Sees != nil && at >= *c.Sees && (at-*c.Sees)%60 == 0 {
					run(clock.UnixMilli())
				}
				if takes(w) && first < 0 {
					first = at
				}
				if err := w.begin(ctx); err != nil && !errors.Is(err, errNoRun) {
					t.Fatalf("%s at %d: %v", c.Name, at, err)
				}
				*mono += time.Second - 1
				if takes(w) && first < 0 {
					t.Errorf("%s: takes a row just before %d", c.Name, at+1)
				}
				*mono++
				*clock = clock.Add(time.Second)
			}
			want := time.Duration(-1)
			if c.Takes != nil {
				want = *c.Takes
			}
			if !rule {
				want = 60 // before the run that it needs
			}
			if first != want {
				t.Errorf("%s, rule %t: takes rows from %d, want %d", c.Name, rule, first, want)
			}
		}
	}
	for _, c := range f.First_run.Freshness.Cases {
		// It is the first run that counts, read every second until the writer ends.
		w, clock, mono := begins(nil)
		if _, err := w.permitted(ctx); !errors.Is(err, errNoRun) {
			t.Fatalf("%s: %v", c.Name, err)
		}
		run(clock.Add(-c.Age * time.Second).UnixMilli())
		for at := time.Duration(0); at <= c.Ends+1; at++ {
			if at == 100 {
				*clock = clock.Add(-c.Back * time.Second)
			}
			_, err := w.permitted(ctx)
			if at <= c.Ends && err != nil || at > c.Ends && (!errors.Is(err, errDisabled) || errors.Is(err, errNoRun)) {
				t.Fatalf("%s after %d s: %v", c.Name, at, err)
			}
			*mono, *clock = *mono+time.Second, clock.Add(time.Second)
		}
		// It does not wait again, also if the run is gone.
		s.exec("TRUNCATE TABLE flowwatch.maintenance")
		if _, err := w.permitted(ctx); !errors.Is(err, errDisabled) {
			t.Errorf("%s: waits again: %v", c.Name, err)
		}
	}

	// While it waits, a withdrawal or another policy ends it at once, and so do 5 minutes
	// without an answer.
	for name, change := range map[string]func(w *writer, mono *time.Duration){
		"withdrawn": func(*writer, *time.Duration) {
			s.exec("INSERT INTO flowwatch.policy SELECT * REPLACE (revision + 1 AS revision, false AS enabled) FROM flowwatch.policy")
		},
		"another policy": func(*writer, *time.Duration) {
			s.exec("INSERT INTO flowwatch.policy SELECT * REPLACE (revision + 1 AS revision) FROM flowwatch.policy")
		},
		"no record": func(w *writer, _ *time.Duration) { w.record = records(t.TempDir()) },
		"no answer": func(w *writer, mono *time.Duration) {
			*mono += maintenanceLimit + time.Second
			w.db = &client{url: "http://127.0.0.1:1", http: &http.Client{}}
		},
	} {
		w, clock, mono := begins(nil)
		d, p := recordDir(t), must(loadPolicy(ctx, s.client("test_policy")))
		d.put(t, record{1, stateEnabled, p.Revision, p.SinceMilli, 0, "T", ""})
		w.record, w.checkEvery = d, time.Millisecond
		for range 400 {
			if err := w.begin(ctx); !errors.Is(err, errNoRun) {
				t.Fatalf("%s: %v", name, err)
			}
			*mono, *clock = *mono+time.Second, clock.Add(time.Second)
		}
		short, stop := context.WithTimeout(ctx, 100*time.Millisecond)
		if err := w.watch(short); err != nil {
			t.Errorf("%s: it does not wait for long enough: %v", name, err)
		}
		stop()
		change(w, mono)
		short, stop = context.WithTimeout(ctx, 5*time.Second)
		w.checkEvery = time.Second / 2
		if err := w.watch(short); !errors.Is(err, errDisabled) {
			t.Errorf("%s: %v", name, err)
		}
		stop()
	}
}

// A promotion holds its session. Deletion has another one and goes on, at every moment.
func TestHeldPromotion(t *testing.T) {
	s := startServer(t)
	s.setUp()
	ctx, db := context.Background(), s.client("test_policy")
	now := time.Now().UTC()
	due := func() {
		s.exec("INSERT INTO flowwatch.incoming (sequence, observed_at, hour, expires_at) SELECT 9999, now() - toIntervalHour(4), toStartOfHour(now() - toIntervalHour(4)), now() + 3600")
	}
	hold := func(sql string) (*slowly, chan error) {
		t.Helper()
		if err := enable(ctx, db, policy{RawHours: 2, HourlyDays: 3, DailyDays: 3}, now); err != nil {
			t.Fatal(err)
		}
		now = now.Add(2 * time.Second)
		m := s.maintainer(now)
		s.maintain(m)
		s.store(now, flows(now, 1, 10, 5))
		slow, held := m.db.slowed(sql)
		m.db = slow
		finished := make(chan error, 1)
		go func() { _, err := m.run(ctx); finished <- err }()
		select {
		case <-held.reached:
		case err := <-finished:
			t.Fatalf("not reached: %v", err)
		}
		return held, finished
	}

	// The process was killed, and another one starts in the same opt-in.
	held, finished := hold("TRUNCATE TABLE flowwatch.checking")
	due()
	restarted := s.maintainer(now)
	if r, err := restarted.run(ctx); !busy(err) || r.Dropped != 1 {
		t.Errorf("a restart: %+v, %v", r, err)
	}
	// Withdrawn, and no new opt-in yet.
	now = now.Add(time.Second)
	if err := withdraw(ctx, db, 0, now, always); err != nil {
		t.Errorf("disable: %v", err)
	}
	due()
	if r, err := restarted.run(ctx); err != nil || !r.Purged {
		t.Errorf("the purge of maintenance: %+v, %v", r, err)
	}
	if left := s.left(); left != "" {
		t.Error(left)
	}
	held.goOn <- true
	<-finished

	// Expiry itself is held. The next run does not claim to be complete.
	now = now.Add(time.Second)
	if err := enable(ctx, db, policy{RawHours: 2, HourlyDays: 3, DailyDays: 3}, now); err != nil {
		t.Fatal(err)
	}
	m := s.maintainer(now)
	s.maintain(m)
	due()
	slow, again := m.db.slowed("ALTER TABLE flowwatch.incoming DROP")
	old := s.maintainer(now)
	old.db = slow
	go func() { _, err := old.run(ctx); finished <- err }()
	<-again.reached
	runs := s.value("test_admin", "SELECT count() FROM flowwatch.maintenance")
	if r, err := m.run(ctx); err == nil || r.Dropped > 0 {
		t.Errorf("expiry was held: %+v, %v", r, err)
	}
	s.expect("test_admin", "SELECT count() FROM flowwatch.maintenance", runs)
	again.goOn <- true
	<-finished
	s.maintain(m)
	s.expect("test_admin", "SELECT count() FROM flowwatch.incoming WHERE sequence = 9999", "0")
}

// The first process was killed, but its promotion is still open in the database. The second
// one gets the lock, and that alone must not permit a promotion.
func TestLockIsNotEnough(t *testing.T) {
	s := startServer(t)
	s.setUp()
	ctx, db := context.Background(), s.client("test_policy")
	limits := policy{RawHours: 2, HourlyDays: 3, DailyDays: 3}
	for _, c := range []struct {
		earlier, asks bool
		want          string // rows at the end
	}{{false, true, "11"}, {false, false, "11"}, {true, true, "1"}, {true, false, "0"}} {
		sameHour()
		for _, table := range append([]string{"policy", "maintenance"}, activityTables...) {
			s.exec("TRUNCATE TABLE flowwatch." + table)
		}
		now := time.Now().UTC()
		if err := enable(ctx, db, limits, now.Add(-time.Minute)); err != nil {
			t.Fatal(err)
		}
		d := recordDir(t)
		kill := holdFolder(t, d, "")
		old, second := s.maintainer(now), s.maintainer(now)
		s.maintain(old)
		s.store(now, flows(now, 1, 10, 5))
		slow, held := old.db.slowed("TRUNCATE TABLE flowwatch.checking")
		old.db = slow
		finished := make(chan error, 1)
		go func() { _, err := old.run(ctx); finished <- err }()
		<-held.reached

		asked := 0
		second.alone = d.single()
		second.ask = func(ctx context.Context, q string, g string) error { asked++; return granted(ctx, q, g) }
		if _, err := second.run(ctx); err == nil || busy(err) || asked > 0 {
			t.Errorf("%+v: while the first one lives: %v", c, err)
		}
		kill()
		if c.earlier {
			now = now.Add(time.Second)
			if err := withdraw(ctx, db, 0, now, always); err != nil {
				t.Fatal(err)
			}
			now = now.Add(time.Second)
			if err := enable(ctx, db, limits, now); err != nil {
				t.Fatal(err)
			}
			now = now.Add(2 * time.Second)
			second.now = func() time.Time { return now }
		}
		if !c.asks { // the control
			p, err := loadPolicy(ctx, db)
			if err != nil {
				t.Fatal(err)
			}
			second.settled = p.Revision
		}
		r, err := second.run(ctx)
		if (c.asks || !c.earlier) != busy(err) || (asked > 0) == c.asks {
			t.Errorf("%+v: with the lock: %+v, %v, asked %d times", c, r, err, asked)
		}
		if err := second.alone(); err != nil {
			t.Errorf("it has no lock: %v", err)
		}
		if !c.earlier || !c.asks {
			s.store(now, flows(now, 101, 1, 5))
		}
		if c.earlier && !c.asks {
			s.exec("ALTER TABLE flowwatch.incoming MOVE PARTITION ID '" + fmt.Sprint(now.Truncate(time.Hour).Unix()) + "' TO TABLE flowwatch.checking")
		}
		held.goOn <- true
		<-finished
		if c.earlier && c.asks { // the writer waits for a complete run
			s.maintain(second)
			s.store(now, flows(now, 101, 1, 5))
		}
		s.maintain(second)
		if got := s.value("test_admin", "SELECT count() FROM flowwatch.live_flows"); got != c.want {
			t.Errorf("%+v: %s rows", c, got)
		}
	}
}

// The report uses the earliest known request, from either folder or the operator.
func TestWithdrawalTime(t *testing.T) {
	var f struct {
		Withdrawal_time struct {
			Cases []struct {
				Name         string
				Live, Record any
				Given        *int
				Now          int
				By           int `json:"delete_by"`
				Deadline     string
				Then         string
			}
		}
	}
	fixture(t, "commands-v2.json", &f)
	if len(f.Withdrawal_time.Cases) != 9 {
		t.Fatal("cases are missing")
	}
	db := startServer(t)
	db.setUp()
	ctx := context.Background()
	for _, c := range f.Withdrawal_time.Cases {
		s := newSite(t, db.as("policy"))
		db.exec("TRUNCATE TABLE flowwatch.policy")
		for _, table := range append([]string{"maintenance"}, activityTables...) {
			db.exec("TRUNCATE TABLE flowwatch." + table)
		}
		s.now = time.Now().Truncate(time.Second).Add(-30 * time.Hour)
		s.fresh()
		s.on(keep)
		start := s.now.Add(time.Hour)
		hour := func(h int) time.Time { return start.Add(time.Duration(h) * time.Hour) }
		if h, ok := c.Live.(float64); ok {
			must(0, s.live.mark(hour(int(h)).UnixMilli()))
		} else if c.Live == "lost" {
			must(0, os.Remove(filepath.Join(string(s.live), recordName)))
		}
		if h, ok := c.Record.(float64); ok {
			must(0, s.record.mark(hour(int(h)).UnixMilli()))
		}
		if c.Record == "not writable" {
			must(0, os.Chmod(string(s.record), 0o555))
		}
		db.exec("INSERT INTO flowwatch.events (sequence, observed_at, hour, expires_at) SELECT 1, now() - toIntervalHour(4), toStartOfHour(now() - toIntervalHour(4)), now() + 3600")
		s.now = hour(c.Now)
		o := disableOptions{}
		if c.Given != nil {
			o.asked = hour(*c.Given)
		}
		out, err := s.disable(ctx, o)
		if c.Record == "not writable" {
			if os.Geteuid() == 0 {
				continue // root can write anyway
			}
			if err == nil || out.Recorded || out.DeleteBy != hour(c.By).UTC().Format(time.RFC3339Nano) {
				t.Errorf("%s: %+v, %v", c.Name, out, err)
			}
			must(0, os.Chmod(string(s.record), 0o755))
			db.exec("INSERT INTO flowwatch.events (sequence, observed_at, hour, expires_at) SELECT 1, now() - toIntervalHour(4), toStartOfHour(now() - toIntervalHour(4)), now() + 3600")
			s.now, c.Deadline = hour(25), "missed"
			out, _ = s.disable(ctx, disableOptions{})
		}
		if out.Deadline != c.Deadline || out.DeleteBy != hour(c.By).UTC().Format(time.RFC3339Nano) {
			t.Errorf("%s: %+v, %v", c.Name, out, err)
		}
		s.service.kill()
	}
}

// The real program starts without any run, with an old one or with a future one. It reads
// and discards, and stores once maintenance has run. Started again, it does the same.
func TestColdStart(t *testing.T) {
	s := startServer(t)
	s.setUp()
	program := filepath.Join(t.TempDir(), "flowwatch-store")
	buildQuick(t, program)
	secret := filepath.Join(filepath.Dir(program), "password")
	must(0, os.WriteFile(secret, []byte("TEST-ONLY"), 0o600))
	ctx, db := context.Background(), s.client("test_policy")
	for name, found := range map[string]time.Duration{"none": 0, "old": -10 * time.Minute, "future": 3 * time.Second, "far future": time.Hour} {
		for _, table := range append([]string{"policy", "maintenance"}, activityTables...) {
			s.exec("TRUNCATE TABLE flowwatch." + table)
		}
		began := time.Now().Add(-5 * time.Minute)
		p := keep
		p.Enabled, p.SinceMilli = true, began.UnixMilli()
		must(0, savePolicy(ctx, db, p, began))
		if found != 0 {
			s.exec(fmt.Sprintf("INSERT INTO flowwatch.maintenance SELECT fromUnixTimestamp64Milli(%d, 'UTC')", time.Now().Add(found).UnixMilli()))
		}
		p = must(loadPolicy(ctx, db))
		permission := newSite(t, nil)
		keys := saveKeys(t, permission.lab.clients["writer"])
		permission.active(record{1, stateEnabled, p.Revision, p.SinceMilli, 0, "T", ""})
		for again := range 2 {
			var report strings.Builder
			cmd := exec.Command(program, "write")
			cmd.Stderr = &report
			cmd.Env = []string{"FLOWWATCH_FLOW_OUTPUT=on", "FLOWWATCH_DETAIL_STORAGE=on", "FLOWWATCH_CLICKHOUSE_URL=" + s.url,
				"FLOWWATCH_CLICKHOUSE_USER=test_writer", "FLOWWATCH_CLICKHOUSE_PASSWORD_FILE=" + secret, recordEnv + "=" + string(permission.record),
				grantEnv + "=" + permission.addr, grantKeysEnv + "=" + keys}
			input := must(cmd.StdinPipe())
			must(0, cmd.Start())
			ended := make(chan error, 1)
			go func() { ended <- cmd.Wait() }()
			send := func(n int) {
				now := time.Now().UTC()
				_, _ = io.WriteString(input, flowSpec{sequence: n, at: now, exported: now, bytes: `"1"`}.line())
			}
			time.Sleep(1200 * time.Millisecond) // flow times have whole seconds
			send(1)
			time.Sleep(700 * time.Millisecond)
			select {
			case err := <-ended:
				t.Fatalf("%s: the program ended: %v %s", name, err, report.String())
			default:
			}
			if again == 0 { // killed while it waits
				_ = cmd.Process.Kill()
				<-ended
				continue
			}
			if name == "future" {
				time.Sleep(2 * time.Second) // until the clock has passed it
			}
			s.maintain(s.maintainer(time.Now().UTC()))
			time.Sleep(1500 * time.Millisecond)
			send(2)
			input.Close()
			err := <-ended
			want := `"written":1`
			if name == "far future" {
				want = `"written":0`
			}
			if err != nil || !strings.Contains(report.String(), want) || !strings.Contains(report.String(), `"dropped_at_start":`) || strings.Contains(report.String(), `"dropped_at_start":0`) {
				t.Errorf("%s: %v %s", name, err, report.String())
			}
		}
	}

	// A withdrawal ends it also while it waits.
	s.exec("TRUNCATE TABLE flowwatch.maintenance")
	d := recordDir(t)
	d.write(t, string(record{1, stateWithdrawn, 0, 0, 1, "T", ""}.line()))
	if err := write(ctx, s.client("test_writer"), d, granted, false, ""); !errors.Is(err, errDisabled) || errors.Is(err, errNoRun) {
		t.Errorf("withdrawn: %v", err)
	}
}

// Promotion stopped halfway, so staging holds 50 rows that are due and 50 that are not. It
// can only be emptied as a whole. The report says what was expired and what was lost.
func TestMixedStaging(t *testing.T) {
	s := startServer(t)
	s.setUp()
	ctx := context.Background()
	start := time.Now().UTC().Truncate(time.Hour)
	for _, c := range []struct {
		name            string
		left            time.Duration // until the older hour is due
		refused, stalls bool
		expired, lost   uint64
		kept            string
	}{
		{"four minutes, permitted", 4 * time.Minute, false, false, 50, 0, "51"},
		{"four minutes, refused", 4 * time.Minute, true, false, 50, 50, "0"},
		{"four minutes, refused after a delay", 4 * time.Minute, true, true, 50, 50, "0"},
		{"last minute, permitted, and a new row", 30 * time.Second, false, false, 50, 50, "1"},
		{"last minute, refused", 30 * time.Second, true, false, 50, 50, "0"},
	} {
		for _, table := range append([]string{"policy", "maintenance"}, activityTables...) {
			s.exec("TRUNCATE TABLE flowwatch." + table)
		}
		p := policy{RawHours: 24, HourlyDays: 30, DailyDays: 30}
		if err := enable(ctx, s.client("test_policy"), p, start.Add(-30*time.Hour)); err != nil {
			t.Fatal(err)
		}
		// The hour that began 23 hours ago is due after one more hour, by a clock set for the test.
		for i, hour := range []time.Time{start.Add(-23 * time.Hour), start.Add(-22 * time.Hour)} {
			s.exec(fmt.Sprintf(`INSERT INTO flowwatch.checking (sequence, export_at, observed_at, hour, expires_at)
				SELECT number + %d, toDateTime(%[2]d, 'UTC'), toDateTime(%[2]d, 'UTC'), toDateTime(%[2]d, 'UTC'), toDateTime(%[2]d, 'UTC') + 86400 FROM numbers(50)`, 100*i+1, hour.Unix()))
		}
		now := start.Add(time.Hour - c.left)
		m := s.maintainer(now)
		m.clockSkew = 2 * time.Hour
		m.now = func() time.Time { return now }
		if c.refused {
			m.ask = func(context.Context, string, string) error {
				if c.stalls {
					now = start.Add(time.Hour - 20*time.Second)
				}
				return errNotGranted
			}
		} else {
			s.exec(fmt.Sprintf(`INSERT INTO flowwatch.incoming (sequence, export_at, observed_at, hour, expires_at)
				SELECT 999, toDateTime(%[1]d, 'UTC'), toDateTime(%[1]d, 'UTC'), toDateTime(%[1]d, 'UTC'), toDateTime(%[1]d, 'UTC') + 86400`, start.Add(-21*time.Hour).Unix()))
		}
		r, err := m.run(ctx)
		if (err != nil) != c.refused || r.Expired != c.expired || r.Discarded != c.lost || r.Uncertain != 0 {
			t.Errorf("%s: %+v, %v", c.name, r, err)
		}
		s.expect("test_admin", "SELECT count() FROM flowwatch.events", c.kept)
		s.expect("test_admin", "SELECT count() FROM flowwatch.checking", "0")
	}
	// Without an answer, nobody knows.
	if !unclear(errors.New("the connection broke off")) || unclear(errors.Join(errChangedMeanwhile)) || unclear(&dbError{}) || unclear(errNotSent) {
		t.Error("unclear")
	}
}
