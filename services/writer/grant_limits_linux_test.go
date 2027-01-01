package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// An API answer ends within 45 seconds of its admission, or counts as lost. One second of
// the contract takes 50 ms here.
func TestCompletionTimes(t *testing.T) {
	const second = 50 * time.Millisecond
	if holdTime != 45*time.Second {
		t.Errorf("the limit is %s", holdTime)
	}
	var f struct {
		Completion_times []struct {
			Name              string
			Completed_after_s float64
			Place_free_after  *float64 `json:"place_free_after_s"`
			Drained           bool
		}
	}
	fixture(t, "wire-v2.json", &f)
	if len(f.Completion_times) != 6 {
		t.Fatal("cases are missing")
	}
	l, g := newLab(t), grants(t)["A"]
	for _, c := range f.Completion_times {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			s, e := activeLab(t, l, func(s *grantService) { s.hold = 45 * second })
			defer s.kill()
			admitted := make(chan time.Time, 1)
			early := strings.Contains(c.Name, "before the answer")
			hook := func() {
				admitted <- time.Now()
				if early {
					time.Sleep(2 * second)
				} else if strings.Contains(c.Name, "needs 10 s") {
					time.Sleep(10 * second)
				}
			}
			s.hook.Store(&hook)
			conf, err := clientTLS(l.clients["api"].get)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := net.Dial("tcp", s.addr)
			if err != nil {
				t.Fatal(err)
			}
			defer raw.Close()
			b := make([]byte, 16)
			_, _ = rand.Read(b)
			done := "5tuple-done 1 " + hex.EncodeToString(b) + "\n"
			api := tls.Client(strict{raw}, conf)
			if _, err := api.Write([]byte(askGrant + " 1 " + hex.EncodeToString(b) + "\n")); err != nil {
				t.Fatal(err)
			}
			began := <-admitted
			at := func(s float64) { time.Sleep(time.Until(began.Add(time.Duration(s * float64(second))))) }
			if early {
				_, _ = api.Write([]byte(done))
				_ = api.CloseWrite()
			}
			if out, err := io.ReadAll(api); err != nil || !allowLine.Match(out) {
				t.Fatalf("%q, %v", out, err)
			}
			free := make(chan time.Duration, 1)
			go func() {
				for s.count() > 0 {
					time.Sleep(time.Millisecond)
				}
				free <- time.Since(began)
			}()
			switch {
			case early:
			case strings.Contains(c.Name, "byte by byte"):
				for i := range done {
					at(20 + float64(i))
					_, _ = api.Write([]byte(done[i : i+1]))
				}
				_ = api.CloseWrite()
			default:
				at(c.Completed_after_s)
				_, _ = api.Write([]byte(done))
				_ = api.CloseWrite()
			}
			if got := <-free; c.Place_free_after != nil && (got-time.Duration(*c.Place_free_after*float64(second))).Abs() > 3*second {
				t.Errorf("the place was free after %s, want %gs", got/second*time.Second, *c.Place_free_after)
			}
			if err := e.live.mark(1798735500000); err != nil {
				t.Fatal(err)
			}
			err = asking(roleDisable, s.addr, l.clients["disable"].get)(context.Background(), askDrained, g.generation())
			h := must(os.Open(filepath.Join(string(e.live), admission)))
			defer h.Close()
			if locked := flock(h, syscall.LOCK_EX) == nil; (err == nil) != c.Drained || locked != c.Drained {
				t.Errorf("drained: %v, exclusive lock: %t", err, locked)
			}
		})
	}
}

// One question has one second in all, however it is spent, and never more than its caller.
func TestQuestionTimes(t *testing.T) {
	var f struct {
		Question_times []struct {
			Name     string
			Seconds  map[string]float64
			Limit    *float64 `json:"caller_limit_s"`
			Accepted bool
		}
	}
	fixture(t, "wire-v2.json", &f)
	if len(f.Question_times) != 4 {
		t.Fatal("cases are missing")
	}
	l, g := newLab(t), grants(t)["A"]
	conf, _, err := serverTLS(l.server.get)
	if err != nil {
		t.Fatal(err)
	}
	wait := func(s float64) { time.Sleep(time.Duration(s * float64(time.Second))) }
	for _, c := range f.Question_times {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			in := must(net.Listen("tcp", "127.0.0.1:0"))
			defer in.Close()
			go func() {
				raw, err := in.Accept()
				if err != nil {
					return
				}
				defer raw.Close()
				wait(c.Seconds["name lookup"] + c.Seconds["handshake"]) // a slow lookup looks the same from here
				s := tls.Server(raw, conf)
				q, err := bufio.NewReader(s).ReadString('\n')
				if err != nil {
					return
				}
				wait(c.Seconds["answer"])
				_, _ = s.Write([]byte(strings.Replace(q, askStore, "5tuple-storing", 1)))
				wait(c.Seconds["end of stream"])
				_ = s.CloseWrite()
				_, _ = io.ReadAll(s)
			}()
			ctx, limit := context.Background(), 1.0
			if c.Limit != nil {
				limit = *c.Limit
				var stop context.CancelFunc
				ctx, stop = context.WithTimeout(ctx, time.Duration(limit*float64(time.Second)))
				defer stop()
			}
			began := time.Now()
			err := asking(roleWriter, in.Addr().String(), l.clients["writer"].get)(ctx, askStore, g.generation())
			if took := time.Since(began).Seconds(); (err == nil) != c.Accepted || took > limit+0.15 {
				t.Errorf("%v after %.2f s", err, took)
			}
		})
	}
	// A name lookup that never ends is part of it too.
	slow := func(ctx context.Context) error {
		old := net.DefaultResolver
		net.DefaultResolver = &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, _, _ string) (net.Conn, error) { <-ctx.Done(); return nil, ctx.Err() }}
		defer func() { net.DefaultResolver = old }()
		return asking(roleWriter, "grant.invalid:9443", l.clients["writer"].get)(ctx, askStore, g.generation())
	}
	began := time.Now()
	if err := slow(context.Background()); err == nil || time.Since(began) > 1200*time.Millisecond {
		t.Errorf("%v after %s", err, time.Since(began))
	}
}

// The lock, the question and the last look share one limit. One second takes 100 ms here.
func TestDrainTimes(t *testing.T) {
	const second = 100 * time.Millisecond
	var f struct {
		Drain_seconds_in_all int
		Drain                []struct {
			Name      string
			Lock      *float64 `json:"lock_free_after_s"`
			Answer    *float64 `json:"answer_after_s"`
			Confirmed bool
			Ends      float64 `json:"ends_after_s"`
		}
	}
	fixture(t, "commands-v2.json", &f)
	if len(f.Drain) != 4 || drainLimit != time.Duration(f.Drain_seconds_in_all)*time.Second {
		t.Fatal("cases are missing, or there is another limit")
	}
	scaled := func(s float64) time.Duration { return time.Duration(s * float64(second)) }
	for _, c := range f.Drain {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			g := grants(t)["A"]
			s := newSite(t, away)
			s.record.write(t, string(g.line()))
			s.live.write(t, string(g.line()))
			s.wait = 60 * second
			held := must(os.Open(filepath.Join(string(s.live), admission)))
			defer held.Close()
			if c.Lock == nil || *c.Lock > 0 {
				if err := flock(held, syscall.LOCK_SH); err != nil {
					t.Fatal(err)
				}
			}
			if c.Lock != nil {
				time.AfterFunc(scaled(*c.Lock), func() { held.Close() })
			}
			s.ask = func(ctx context.Context, _, _ string) error {
				select {
				case <-time.After(scaled(*c.Answer)):
					return nil
				case <-ctx.Done():
					return errNotGranted
				}
			}
			began := time.Now()
			out, err := s.disable(context.Background(), disableOptions{})
			took := time.Since(began)
			if err == nil || out.Fenced != c.Confirmed || (took-scaled(c.Ends)).Abs() > 5*second {
				t.Errorf("%+v after %.1f s, %v", out, took.Seconds()/second.Seconds(), err)
			}
		})
	}
}

// Version 2 permits no revision above 2^63-1, although version 1 can write one.
func TestRevisionsThatMayBeAllowed(t *testing.T) {
	var f struct {
		Api_revisions []struct {
			Name, Revision string
			V1             bool `json:"format_v1_valid"`
			May_allow      bool
		}
	}
	fixture(t, "wire-v2.json", &f)
	if len(f.Api_revisions) != 5 {
		t.Fatal("cases are missing")
	}
	for _, c := range f.Api_revisions {
		n, err := strconv.ParseUint(c.Revision, 10, 64)
		if (err == nil) != c.V1 {
			t.Errorf("%s: %v", c.Name, err)
		}
		s := newSite(t, nil)
		s.active(record{1, stateEnabled, n, 1, 0, "T", ""})
		a, err := askAllow(s.addr, s.lab.clients["api"])
		if (err == nil) != c.May_allow || err == nil && a.Revision != n {
			t.Errorf("%s: %+v, %v", c.Name, a, err)
		}
		if err == nil {
			a.complete()
		}
	}
}

// The first lost answer keeps its lock, and every later one only its place in the count.
func TestTenThousandLostAnswers(t *testing.T) {
	var f struct {
		Process []struct {
			Losses, Descriptors_kept int
		}
	}
	fixture(t, "service-v2.json", &f)
	s := newSite(t, nil)
	s.active(grants(t)["A"])
	h := must(os.Open(filepath.Join(string(s.live), admission)))
	defer h.Close()
	before, tasks := len(must(os.ReadDir("/proc/self/fd"))), stacks()
	for i := range f.Process[0].Losses {
		c := s.service.check()
		if c.allowed.State == "" {
			t.Fatalf("answer %d was refused", i)
		}
		c.end(false)
		if flock(h, syscall.LOCK_EX) == nil {
			t.Fatalf("the exclusive lock was free after %d losses", i+1)
		}
	}
	if kept := len(must(os.ReadDir("/proc/self/fd"))) - before; kept != f.Process[0].Descriptors_kept || stacks() != tasks || s.service.count() != 0 {
		t.Errorf("%d descriptors, %d tasks and %d answers are left", kept, stacks()-tasks, s.service.count())
	}
}

// A child process that lives longer than the service holds none of its locks.
func TestServiceWithChild(t *testing.T) {
	for _, inherits := range []bool{false, true} {
		s := newSite(t, nil)
		s.active(grants(t)["A"])
		a, err := askAllow(s.addr, s.lab.clients["api"])
		if err != nil {
			t.Fatal(err)
		}
		a.lose()
		waitFor(t, func() bool { return s.service.count() == 0 })
		for name, f := range map[string]*os.File{"service lock": s.service.own, "latch": s.service.latched} {
			if flags, _, _ := syscall.Syscall(syscall.SYS_FCNTL, f.Fd(), syscall.F_GETFD, 0); flags&syscall.FD_CLOEXEC == 0 {
				t.Errorf("%s: a child would inherit it", name)
			}
		}
		child := exec.Command("sleep", "60")
		if inherits { // the control: what would happen without that
			child.ExtraFiles = []*os.File{s.service.own}
		}
		if err := child.Start(); err != nil {
			t.Fatal(err)
		}
		s.service.kill()
		next, err := startGrants(t, s.record, s.live, s.lab.server)
		if (err != nil) != inherits {
			t.Errorf("inherited %t: %v", inherits, err)
		}
		next.kill()
		_ = child.Process.Kill()
		_ = child.Wait()
	}
}

// Keys on a disk in memory are deleted even if the test that made them is killed.
func TestKeysAfterKill(t *testing.T) {
	if os.Getenv("FLOWWATCH_TEST_KEYS") != "" {
		fmt.Println(saveKeys(t, newLab(t).server))
		if os.Getenv("FLOWWATCH_TEST_KEYS") == "fail" {
			t.FailNow()
		}
		time.Sleep(time.Minute)
	}
	for _, how := range []string{"SIGKILL", "SIGINT", "fail"} {
		cmd := exec.Command(os.Args[0], "-test.run=^TestKeysAfterKill$")
		cmd.Env = append(os.Environ(), "FLOWWATCH_TEST_KEYS="+how)
		out, err := cmd.StdoutPipe()
		if err == nil {
			err = cmd.Start()
		}
		if err != nil {
			t.Fatal(err)
		}
		dir, _ := bufio.NewReader(out).ReadString('\n')
		dir = strings.TrimSpace(dir)
		if !strings.HasPrefix(dir, "/dev/shm/5tuple-test-") {
			t.Fatalf("no folder: %q", dir)
		}
		switch how {
		case "SIGKILL":
			if _, err := os.Stat(filepath.Join(dir, "key")); err != nil {
				t.Errorf("control: %v", err)
			}
			_ = cmd.Process.Kill()
		case "SIGINT":
			_ = cmd.Process.Signal(syscall.SIGINT)
		}
		_ = cmd.Wait()
		waitFor(t, func() bool { _, err := os.Lstat(dir); return errors.Is(err, os.ErrNotExist) })
	}
}

// What an opt-in compares before it may succeed.
func TestEnableRefusals(t *testing.T) {
	db := startServer(t)
	db.setUp()
	var f struct {
		Enable_refusals []struct{ Name, When, Expect string }
	}
	fixture(t, "commands-v2.json", &f)
	if len(f.Enable_refusals) != 11 {
		t.Fatal("cases are missing")
	}
	ctx := context.Background()
	update := func(set string) func() {
		return func() {
			db.exec("ALTER TABLE flowwatch.policy UPDATE " + set + " WHERE enabled SETTINGS mutations_sync = 1")
		}
	}
	for _, c := range f.Enable_refusals {
		s := newSite(t, db.as("policy"))
		db.exec("TRUNCATE TABLE flowwatch.policy")
		s.fresh()
		s.on(keep)
		s.off()
		s.now = s.now.Add(time.Millisecond)
		undo := func() {}
		var change func()
		switch {
		case strings.HasPrefix(c.Name, "off is older"):
			r := s.record.state(t, stateOff)
			r.WithdrawnAt -= 2 // when the last opt-in began
			s.record.write(t, string(r.line()))
			s.service.see()
		case strings.HasPrefix(c.Name, "the admission lock"):
			h := must(os.Open(filepath.Join(string(s.live), admission)))
			if err := flock(h, syscall.LOCK_SH); err != nil {
				t.Fatal(err)
			}
			undo = func() { h.Close() }
		case strings.HasPrefix(c.Name, "raw"):
			change = update("raw_hours = 2")
		case strings.HasPrefix(c.Name, "hourly"):
			change = update("hourly_days = 3")
		case strings.HasPrefix(c.Name, "daily"):
			change = update("daily_days = 3")
		case strings.HasPrefix(c.Name, "start"):
			change = update("enabled_since = enabled_since + INTERVAL 1 SECOND")
		case strings.HasPrefix(c.Name, "second row"):
			change = func() {
				db.exec("INSERT INTO flowwatch.policy SELECT * FROM flowwatch.policy ORDER BY revision DESC LIMIT 1")
			}
		case strings.HasPrefix(c.Name, "newer"):
			change = func() {
				db.exec("INSERT INTO flowwatch.policy SELECT * REPLACE (revision + 1 AS revision) FROM flowwatch.policy ORDER BY revision DESC LIMIT 1")
			}
		case strings.HasPrefix(c.Name, "100 opt-ins"):
			p := must(loadPolicy(ctx, db.client("test_policy")))
			db.exec(fmt.Sprintf("INSERT INTO flowwatch.policy SELECT %d - number, true, enabled_since, changed_at, 24, 30, 30 FROM (SELECT * FROM flowwatch.policy ORDER BY revision DESC LIMIT 1) AS p CROSS JOIN numbers(1, %d) AS n",
				p.Revision, maxOptIns-len(p.enabled)))
			r := s.record.state(t, stateOff)
			r.WithdrawnAt = max(r.WithdrawnAt, p.SinceMilli+1)
			s.record.write(t, string(r.line()))
			s.service.see()
			s.now = s.now.Add(time.Second)
		case strings.HasPrefix(c.Name, "an old statement"):
			old, err := db.client("test_policy").open(ctx, expiring, "checking")
			if err != nil {
				t.Fatal(err)
			}
			slow, held := old.db.slowed("TRUNCATE")
			old.db = slow
			finished := make(chan error, 1)
			go func() { finished <- old.exec(ctx, "checking", emptyTable, nil) }()
			<-held.reached
			undo = func() { held.goOn <- true; <-finished }
		default:
			t.Fatalf("unknown case %q", c.Name)
		}
		switch c.When {
		case "after step 5":
			// Between the insert and the look that follows it.
			sent := false
			connect := s.connect
			s.connect = func() (*client, error) {
				p, err := connect()
				if err != nil {
					return nil, err
				}
				return p.tapped(func(sql string, _ url.Values) string {
					if sent {
						sent = false
						change()
					}
					sent = strings.HasPrefix(sql, "INSERT INTO flowwatch.policy")
					return sql
				}), nil
			}
		case "right before step 7":
			s.at = func(step int) {
				if step == 7 {
					change()
				}
			}
		}
		before := s.record.state(t, stateOff)
		err := s.enable(ctx, keep)
		want := "refused, nothing changed"
		if errors.Is(err, errMaybeActive) {
			want = "detail may be active, run disable now"
		} else if errors.Is(err, errNotConfirmed) {
			want = "not confirmed, run disable"
		}
		if strings.HasPrefix(c.Name, "100 opt-ins") && !strings.Contains(fmt.Sprint(err), "as many opt-ins") {
			t.Errorf("%s: %v", c.Name, err)
		}
		if err == nil || want != c.Expect {
			t.Errorf("%s: %v", c.Name, err)
		}
		if s.permitted() {
			t.Errorf("%s: permitted", c.Name)
		}
		if r, err := s.record.read(); strings.HasSuffix(c.Expect, "nothing changed") && (err != nil || r != before || !s.live.empty()) {
			t.Errorf("%s: changed something: %+v, %v", c.Name, r, err)
		}
		undo()
		s.service.kill()
	}
}

// disable marks the live folder without any lock, also right after the grant was written
// there. Then the record never says "enabled".
func TestMarkerBeforeTheRecord(t *testing.T) {
	db := startServer(t)
	db.setUp()
	s := newSite(t, db.as("policy"))
	s.fresh()
	s.now = s.now.Add(time.Millisecond)
	s.at = func(step int) {
		if step == 7 {
			must(0, s.live.mark(s.now.UnixMilli()))
		}
	}
	if err := s.enable(context.Background(), keep); !errors.Is(err, errMaybeActive) {
		t.Error(err)
	}
	s.record.state(t, statePrepared)
	s.at = nil
	s.off()
	s.on(keep)
}
