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
		}
	}
	fixture(t, "writes-v2.json", &f)
	if len(f.Session_answers) != 9 {
		t.Fatal("cases are missing")
	}
	for _, c := range f.Session_answers {
		n := 0
		db := dbStandIn(t, func(w http.ResponseWriter, r *http.Request, sql string) {
			if q := r.URL.Query(); q.Get("session_id") != "x" || q.Get("session_check") != "1" || q.Get("close_session") != "1" {
				t.Errorf("asked with %v", q)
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
	}
}

// The list of names must be complete and short enough to ask for all of them.
func TestPolicyHistory(t *testing.T) {
	var f struct {
		Policy_history []struct {
			Name  string
			Fresh bool `json:"fresh_opt_in"`
		}
	}
	fixture(t, "writes-v2.json", &f)
	if len(f.Policy_history) != 6 {
		t.Fatal("cases are missing")
	}
	for _, c := range f.Policy_history {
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
	start := func(child string) (stop func()) {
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
	for _, child := range []string{"", "yes"} {
		stop := start(child)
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
	if len(f.First_run.Cases) != 8 {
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
