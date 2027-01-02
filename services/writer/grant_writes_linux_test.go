package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// tap sees every statement of a client before it is sent, and may hold or change it.
type tap struct {
	next http.RoundTripper
	see  func(sql string, q url.Values) string
}

func (t tap) RoundTrip(r *http.Request) (*http.Response, error) {
	b, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	q := r.URL.Query()
	// A test sees and matches the real name of a table, not the parameter of a session.
	plain := ofSession.ReplaceAllString(string(b), "flowwatch.$1")
	if sql := t.see(plain, q); sql != plain || !q.Has("session_check") {
		b = []byte(sql)
	}
	r = r.Clone(r.Context())
	r.URL.RawQuery = q.Encode()
	r.Body, r.ContentLength, r.GetBody = io.NopCloser(bytes.NewReader(b)), int64(len(b)), nil
	return t.next.RoundTrip(r)
}

func (c *client) tapped(see func(sql string, q url.Values) string) *client {
	same, h := *c, *c.http
	h.Transport = tap{h.Transport, see}
	same.http = &h
	return &same
}

var ofSession = regexp.MustCompile(`flowwatch\.\{k\w+?_(\w+):Identifier\}`)

// flows are n rows with these sequences. The first half of every pair is ingress.
func flows(now time.Time, from, n, size int) string {
	var b strings.Builder
	for i := range n {
		b.WriteString(flowSpec{sequence: from + i, at: now, exported: now, bytes: fmt.Sprintf(`"%d"`, size), direction: []string{"ingress", "egress"}[i%2]}.line())
	}
	return b.String()
}

// counts are the rows of every table.
func (s *server) counts() string {
	var n []string
	for _, t := range activityTables {
		n = append(n, t+"="+s.value("test_admin", "SELECT count() FROM flowwatch."+t))
	}
	return strings.Join(n, " ")
}

// A statement is caught, storage is turned off and on again and has new rows, and only
// then does the statement go on. Nothing old may arrive, and nothing new may be lost.
func TestLateStatements(t *testing.T) {
	type trial struct {
		name, sql string
		mode      string // held, running
		without   string // the rule to leave out. Then it must go wrong
	}
	groups := map[string][]trial{}
	for _, sql := range []string{"INSERT INTO flowwatch.incoming", "INSERT INTO flowwatch.hours ", "INSERT INTO flowwatch.events", "INSERT INTO flowwatch.conflicts", "INSERT INTO flowwatch.hourly", "INSERT INTO flowwatch.daily"} {
		name := strings.TrimSpace(strings.TrimPrefix(sql, "INSERT INTO flowwatch."))
		groups["held"] = append(groups["held"], trial{name, sql, "held", ""}, trial{name, sql, "held", "condition"})
		groups["running"] = append(groups["running"], trial{name, sql, "running", ""}, trial{name, sql, "running", "query ID"})
	}
	groups["held"] = append(groups["held"], trial{"move", "ALTER TABLE flowwatch.incoming MOVE", "held", ""}, trial{"complete run", "INSERT INTO flowwatch.maintenance", "held", ""},
		trial{"complete run", "INSERT INTO flowwatch.maintenance", "held", "condition"})
	for _, sql := range []string{"TRUNCATE TABLE flowwatch.checking", "TRUNCATE TABLE flowwatch.events"} {
		groups["deletion"] = append(groups["deletion"], trial{sql[25:], sql, "held", ""}, trial{sql[25:], sql, "held", "session"})
	}
	groups["withdrawal"] = []trial{{"purge by disable", "TRUNCATE TABLE flowwatch.events", "disable", ""}, {"purge by disable", "TRUNCATE TABLE flowwatch.events", "disable", "session"}}
	for name, trials := range groups {
		t.Run(name, func(t *testing.T) {
			s := startServer(t)
			s.setUp()
			for i, c := range trials {
				c := c
				old, fresh := 1000*i+1, 1000*i+501
				title := fmt.Sprintf("%s, %s", c.name, c.mode)
				if c.without != "" {
					title += ", without " + c.without
				}
				sameHour() // otherwise the old and the new rows can belong to two days
				ctx, stop := context.WithTimeout(context.Background(), 60*time.Second)
				now := time.Now().UTC()
				db := s.client("test_policy")
				if err := enable(ctx, db, keep, now.Add(-time.Hour)); err != nil {
					t.Fatal(err)
				}
				s.maintain(s.maintainer(now))
				if c.sql != "INSERT INTO flowwatch.incoming" {
					// Rows, the same again with other content for conflicts, and more.
					s.store(now, flows(now, old, 20, 5))
					if c.sql != "ALTER TABLE flowwatch.incoming MOVE" {
						s.maintain(s.maintainer(now))
						s.store(now, flows(now, old, 20, 6)+flows(now, old+50, 20, 5))
					}
				}

				var once sync.Once
				reached, goOn, finished := make(chan bool), make(chan bool), make(chan error, 1)
				see := func(sql string, q url.Values) string {
					if !strings.HasPrefix(sql, c.sql) {
						return sql
					}
					once.Do(func() {
						switch c.without {
						case "condition":
							sql = strings.Replace(sql, unchanged, "1", 1)
						case "query ID":
							q.Del("query_id")
						case "session":
							q.Del("session_check")
							q.Del("session_id")
						}
						if c.mode == "running" {
							sql = strings.Replace(sql, unchanged, unchanged+" AND sleep(1.5) = 0", 1)
							go func() { reached <- true }()
							return
						}
						reached <- true
						<-goOn
					})
					return sql
				}
				var token string
				switch {
				case c.sql == "INSERT INTO flowwatch.incoming":
					w := s.writer(now)
					w.db = w.db.tapped(see)
					go func() { finished <- feed(w, flows(now, old, 20, 5)) }()
				case c.mode == "disable":
					go func() { finished <- withdraw(ctx, db.tapped(see), 0, now, always) }()
				case c.name == "events" && c.without == "session" || c.sql == "TRUNCATE TABLE flowwatch.events":
					// The purge of maintenance while the record says off.
					m := s.maintainer(now)
					m.record = func() (record, error) { return record{1, stateOff, 0, 0, 1, "T" + token, ""}, nil }
					m.db = m.db.tapped(see)
					go func() { _, err := m.run(ctx); finished <- err }()
				default:
					m := s.maintainer(now)
					m.db = m.db.tapped(see)
					go func() { _, err := m.run(ctx); finished <- err }()
				}
				select {
				case <-reached:
				case err := <-finished:
					t.Fatalf("%s: not reached: %v", title, err)
				case <-ctx.Done():
					t.Fatalf("%s: not reached", title)
				}
				if c.mode == "running" {
					waitFor(t, func() bool {
						return s.value("test_admin", "SELECT count() FROM system.processes WHERE query LIKE '%sleep(1.5)%' AND query NOT LIKE '%system.processes%'") == "1"
					})
				}
				now = now.Add(time.Second)
				if err := withdraw(ctx, db, 0, now, always); err != nil {
					t.Errorf("%s: %v", title, err)
				}
				if left := s.left(); left != "" {
					t.Errorf("%s: right after the withdrawal: %s", title, left)
				}
				if c.mode == "running" { // nothing comes later either
					<-finished
					if left := s.left(); (left != "") != (c.without != "") {
						t.Errorf("%s: left %q", title, left)
					}
					stop()
					continue
				}

				// Storage is on again, with new rows in every stage.
				now = now.Add(time.Second)
				if err := enable(ctx, db, keep, now); err != nil {
					t.Fatal(err)
				}
				runs := func() string {
					return s.value("test_admin", "SELECT count() FROM flowwatch.maintenance WHERE completed_at >= (SELECT argMax(changed_at, revision) FROM flowwatch.policy)")
				}
				if got := runs(); got != "0" {
					t.Errorf("%s: %s complete runs", title, got)
				}
				at := now.Add(2 * time.Second)
				if _, err := s.writer(at).permitted(ctx); !errors.Is(err, errDisabled) {
					t.Errorf("%s: the writer counts a run from before this opt-in: %v", title, err)
				}
				if c.sql != "INSERT INTO flowwatch.maintenance" {
					s.maintain(s.maintainer(at))
					s.store(at, flows(at, fresh, 20, 7))
					s.maintain(s.maintainer(at))
					s.store(at, flows(at, fresh, 20, 8)+flows(at, fresh+50, 20, 7))
					s.exec("INSERT INTO flowwatch.checking SELECT * FROM flowwatch.incoming")
					s.exec("TRUNCATE TABLE flowwatch.incoming")
					s.store(at, flows(at, fresh+100, 20, 7))
				}
				before, runsBefore := s.counts(), s.value("test_admin", "SELECT count() FROM flowwatch.maintenance")
				goOn <- true
				lateErr := <-finished
				after := s.counts()
				switch {
				case c.sql == "INSERT INTO flowwatch.maintenance":
					if got := s.value("test_admin", "SELECT count() FROM flowwatch.maintenance"); (got == runsBefore) != (c.without == "") {
						t.Errorf("%s: %s runs, and %s before", title, got, runsBefore)
					}
					if got := runs(); got != "0" { // it has its own time, which is before the opt-in
						t.Errorf("%s: %s complete runs of the new opt-in", title, got)
					}
				case strings.HasPrefix(c.sql, "ALTER"): // new rows move one step early, which changes nothing
				case (before == after) != (c.without == ""):
					t.Errorf("%s: before %s, after %s (%v)", title, before, after, lateErr)
				}
				if c.without == "" && c.sql != "INSERT INTO flowwatch.maintenance" {
					s.maintain(s.maintainer(at))
					s.expect("test_read_flows", fmt.Sprintf("SELECT count(), countIf(sequence >= %d) FROM flowwatch.live_flows", fresh), "60\t60")
				}
				stop()
				now = at
				if err := disable(context.Background(), db, at.Add(time.Second)); err != nil {
					t.Fatal(err)
				}
				// The next trial begins in the past again.
				s.exec("TRUNCATE TABLE flowwatch.policy")
				s.exec("TRUNCATE TABLE flowwatch.maintenance")
			}
		})
	}
}

// Writer and maintenance run without a pause, and a withdrawal comes at any moment.
func TestWithdrawalUnderLoad(t *testing.T) {
	s := startServer(t)
	s.setUp()
	now := time.Now().UTC()
	trials := 0
	for until := time.Now().Add(15 * time.Second); time.Now().Before(until); trials++ {
		s.enable(keep, now.Add(-time.Hour))
		s.maintain(s.maintainer(now))
		ctx, cancel := context.WithCancel(context.Background())
		var busy sync.WaitGroup
		busy.Go(func() {
			for k := 0; ctx.Err() == nil; k++ {
				w := s.writer(now)
				one, stop := context.WithTimeout(ctx, 3*time.Second)
				go func() {
					_ = w.read(one, strings.NewReader(receivedAt(flows(now, trials*100000+k*400, 400, 5), w.now())))
				}()
				_ = w.run(one)
				stop()
			}
		})
		busy.Go(func() {
			m := s.maintainer(now)
			m.record = agreeing(m.db)
			for ctx.Err() == nil {
				_, _ = m.run(ctx)
			}
		})
		time.Sleep(time.Duration(100+37*(trials%9)) * time.Millisecond)
		if err := withdraw(context.Background(), s.client("test_policy"), 0, time.Now(), always); err != nil {
			t.Errorf("trial %d: %v", trials, err)
		}
		if left := s.left(); left != "" {
			t.Errorf("trial %d: %s", trials, left)
		}
		cancel()
		busy.Wait()
		if left := s.left(); left != "" {
			t.Errorf("trial %d, later: %s", trials, left)
		}
	}
	if trials < 5 {
		t.Errorf("only %d trials", trials)
	}
}

// The fixed query ID is taken. Code 216 means that the insert has not started.
func TestSameQueryID(t *testing.T) {
	var f struct {
		Same_query_id []struct {
			Name    string
			Replies []string
			Sent    *int
		}
	}
	fixture(t, "writes-v2.json", &f)
	if len(f.Same_query_id) != 6 {
		t.Fatal("cases are missing")
	}
	for _, c := range f.Same_query_id[:4] { // the other two need a database: TestLateStatements
		s := startStandIn(t)
		d := recordDir(t)
		grant := record{State: stateEnabled, Revision: 1, SinceMilli: s.since.UnixMilli()}
		d.put(t, grant)
		w := s.writer(t)
		w.record = d
		asked := 0
		w.ask = func(context.Context, string, string) error { asked++; return nil }
		s.insert = func(s *standIn, n int) outcome {
			switch {
			case c.Name == "free again within the limit" && n == 2, strings.HasPrefix(c.Name, "taken") && n > 30:
				return stored
			case strings.HasPrefix(c.Name, "withdrawal"):
				d.put(t, record{State: stateWithdrawn, WithdrawnAt: 1})
				if strings.Contains(c.Name, "new opt-in") {
					d.put(t, record{State: stateEnabled, Revision: 9, SinceMilli: s.since.UnixMilli()})
				}
			}
			return taken
		}
		began := time.Now()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if strings.HasPrefix(c.Name, "taken") {
			// One attempt: it gives up after a second, and the rows stay certain.
			batch := []queued{}
			w.queue = newQueue(10)
			go func() { _ = w.read(ctx, strings.NewReader(receivedAt(s.flow(1, time.Second), s.clock()))) }()
			batch, _ = w.queue.take(10, 50*time.Millisecond, w.stop)
			p, err := w.permitted(ctx)
			if err != nil {
				t.Fatal(err)
			}
			sure, err := w.insert(ctx, p, w.admit(p, batch))
			if took := time.Since(began); err == nil || !sure || !retryable(err) || took > 1500*time.Millisecond || took < 900*time.Millisecond {
				t.Errorf("%s: sure %t, %v, after %s", c.Name, sure, err, took)
			}
		} else {
			err := feedAsIs(w, s.flow(1, time.Second))
			if got := w.metrics(); (got.Written == 1) != (c.Name == "free again within the limit") || got.Unconfirmed > 0 || got.Written == 0 && !errors.Is(err, errDisabled) {
				t.Errorf("%s: %+v, %v", c.Name, got, err)
			}
		}
		cancel()
		if c.Sent != nil && len(s.inserts) != *c.Sent {
			t.Errorf("%s: sent %d times", c.Name, len(s.inserts))
		}
		if asked < len(s.inserts) {
			t.Errorf("%s: %d questions for %d tries", c.Name, asked, len(s.inserts))
		}
	}
}

func TestWriterAuthority(t *testing.T) {
	ctx := context.Background()
	s := startStandIn(t)
	s.insert = func(*standIn, int) outcome { return stored }
	d := recordDir(t)
	on := record{State: stateEnabled, Revision: 1, SinceMilli: s.since.UnixMilli()}
	d.put(t, on)
	start := func() *writer {
		w := s.writer(t)
		w.record, w.quiet = d, quietStart
		w.found.Store(new(int64)) // it has seen a new run: see TestFirstRun
		return w
	}
	arrives := func(w *writer) bool {
		e, err := parse(t, receivedAt(s.flow(1, time.Second), s.clock()))
		if err != nil {
			t.Fatal(err)
		}
		_, ok := w.arrive(e)
		return ok
	}
	move := func(d time.Duration) { s.mu.Lock(); s.pass(d); s.mu.Unlock() }

	// Rows are discarded until a minute after the first permission, by the monotonic clock.
	w := start()
	w.ask = denied
	move(time.Hour / 60)
	if err := w.begin(ctx); !errors.Is(err, errNotGranted) || arrives(w) {
		t.Errorf("without the service: %v", err)
	}
	move(2 * time.Minute)
	if arrives(w) {
		t.Error("time alone opens the writer")
	}
	w.ask = granted
	if err := w.begin(ctx); err != nil || arrives(w) {
		t.Errorf("first permission: %v", err)
	}
	s.mu.Lock()
	s.now = s.now.Add(3 * time.Minute) // only the host's clock
	s.mu.Unlock()
	if arrives(w) {
		t.Error("the host's clock opens the writer")
	}
	move(quietStart - time.Nanosecond)
	if arrives(w) {
		t.Error("too early")
	}
	move(time.Nanosecond)
	if !arrives(w) {
		t.Error("still closed after a minute")
	}
	if got := w.metrics(); got.DroppedAtStart != 5 {
		t.Errorf("%+v", got)
	}

	// The writer belongs to one grant. The same revision with another token is another one.
	d.put(t, on)
	if _, err := w.permitted(ctx); !errors.Is(err, errDisabled) {
		t.Errorf("another grant: %v", err)
	}
	if _, err := start().permitted(ctx); err != nil {
		t.Errorf("a new process: %v", err)
	}

	// Without the service nothing is sent, and rows go when their time comes.
	w = start()
	w.quiet, w.queueAge = 0, 2*time.Second
	w.now, w.ask = time.Now, denied
	began := time.Now()
	w.mono = func() time.Duration { return time.Since(began) }
	s.now = time.Now()
	s.inserts = nil
	if err := feedAsIs(w, receivedAt(s.flow(1, time.Second), time.Now())); err != nil || len(s.inserts) > 0 || w.metrics().DroppedTooOld != 1 || w.metrics().Unconfirmed > 0 {
		t.Errorf("without the service: %v, %d tries, %+v", err, len(s.inserts), w.metrics())
	}
}

// Every statement of maintenance against the table in the fixtures: does it ask right
// before, does it carry the condition, and has it the query ID.
func TestMaintenanceStatements(t *testing.T) {
	var f struct {
		Maintain []struct {
			Statement, Part, Query_id           string
			Asks_right_before, Policy_condition bool
		}
	}
	fixture(t, "writes-v2.json", &f)
	rules := map[string]int{}
	patterns := []struct {
		rule string
		re   *regexp.Regexp
	}{
		{"ALTER TABLE incoming MOVE", regexp.MustCompile(`^ALTER TABLE flowwatch\.incoming MOVE`)},
		{"INSERT INTO hours", regexp.MustCompile(`^INSERT INTO flowwatch\.hours `)},
		{"INSERT INTO events", regexp.MustCompile(`^INSERT INTO flowwatch\.events`)},
		{"INSERT INTO conflicts", regexp.MustCompile(`^INSERT INTO flowwatch\.conflicts`)},
		{"INSERT INTO hourly", regexp.MustCompile(`^INSERT INTO flowwatch\.hourly`)},
		{"INSERT INTO daily", regexp.MustCompile(`^INSERT INTO flowwatch\.daily`)},
		{"INSERT INTO maintenance", regexp.MustCompile(`^INSERT INTO flowwatch\.maintenance`)},
		{"DROP expired", regexp.MustCompile(`^ALTER TABLE flowwatch\.\w+ DROP PARTITION`)},
		{"delete totals", regexp.MustCompile(`^ALTER TABLE flowwatch\.\w+ DELETE`)},
	}
	s := startServer(t)
	s.setUp()
	now := time.Now().UTC()
	s.enable(policy{RawHours: 2, HourlyDays: 3, DailyDays: 3}, now.Add(-30*time.Hour))
	s.maintain(s.maintainer(now))
	s.store(now, flows(now, 1, 20, 5))
	s.maintain(s.maintainer(now))
	s.store(now, flows(now, 1, 20, 6)+flows(now, 50, 20, 5))
	old := func(table string) {
		s.exec("INSERT INTO flowwatch." + table + " SELECT * REPLACE (now() - toIntervalHour(4) AS observed_at, toStartOfHour(now() - toIntervalHour(4)) AS hour, 1 AS sequence, now() + 3600 AS expires_at) FROM flowwatch.events LIMIT 1")
	}
	old("incoming")
	s.exec("INSERT INTO flowwatch.hourly SELECT * REPLACE ('" + uuid(otherID) + "' AS exporter_id) FROM flowwatch.hourly")

	var mu sync.Mutex
	asked, truncated, phase := false, 0, ""
	var problems []string
	m := s.maintainer(now)
	m.ask = func(_ context.Context, q, _ string) error {
		mu.Lock()
		defer mu.Unlock()
		if q != askPromote || asked {
			problems = append(problems, "asked "+q+" and sent nothing")
		}
		asked = true
		return nil
	}
	m.db = m.db.tapped(func(sql string, q url.Values) string {
		mu.Lock()
		defer mu.Unlock()
		rule := ""
		for _, p := range patterns {
			if p.re.MatchString(sql) {
				rule = p.rule
			}
		}
		if strings.HasPrefix(sql, "TRUNCATE TABLE flowwatch.checking") {
			truncated++
			rule = "TRUNCATE checking " + phase
			if q.Get("session_check") != "1" {
				problems = append(problems, "deletion without a session")
			}
		} else if strings.HasPrefix(sql, "TRUNCATE") {
			rule = "purge"
		}
		if strings.Contains(sql, " DELETE ") && !strings.Contains(sql, "mutations_sync = 1") {
			problems = append(problems, "a deletion that goes on after its session")
		}
		if rule == "" {
			if asked || !strings.HasPrefix(sql, "SET param_") && !strings.HasPrefix(sql, "SELECT") && !strings.HasPrefix(strings.TrimSpace(sql), "SELECT") {
				problems = append(problems, fmt.Sprintf("between question and statement: %.60s", sql))
			}
			return sql
		}
		for _, c := range f.Maintain {
			if !strings.HasPrefix(c.Statement, rule) {
				continue
			}
			rules[c.Statement]++
			if asked != c.Asks_right_before || strings.Contains(sql, unchanged) != c.Policy_condition || q.Get("query_id") != c.Query_id {
				problems = append(problems, fmt.Sprintf("%s: asked %t, condition %t, ID %s", c.Statement, asked, strings.Contains(sql, unchanged), q.Get("query_id")))
			}
		}
		asked = false
		return sql
	})
	phase = "after a complete admission"
	s.maintain(m)
	old("checking")
	phase = "once"
	s.maintain(m)
	m.record = func() (record, error) { return record{1, stateOff, 0, 0, 1, "T", ""}, nil }
	s.maintain(m)
	for _, c := range f.Maintain {
		if rules[c.Statement] == 0 {
			t.Errorf("never seen: %s", c.Statement)
		}
	}
	for _, p := range problems {
		t.Error(p)
	}
}

// The service refuses from the n-th question on. Expiry has already run, nothing more is
// moved, no run counts as complete, and later everything is counted exactly once.
func TestMaintenanceRefused(t *testing.T) {
	s := startServer(t)
	s.setUp()
	now := time.Now().UTC()
	expired := func() {
		for _, table := range []string{"incoming", "events"} {
			s.exec("INSERT INTO flowwatch." + table + " (sequence, observed_at, hour, expires_at) SELECT 9999, now() - toIntervalHour(4), toStartOfHour(now() - toIntervalHour(4)), now() + 3600")
		}
		s.exec("INSERT INTO flowwatch.conflicts (sequence, hour, expires_at) SELECT 9999, toStartOfHour(now() - toIntervalHour(4)), now() + 3600")
		for _, table := range []string{"hourly", "daily"} {
			s.exec("INSERT INTO flowwatch." + table + " (day, exporter_id, expires_at) SELECT toStartOfDay(now() - toIntervalDay(6)), '" + uuid(gatewayID) + "', now() + 86400")
		}
	}
	old := func() string {
		out := ""
		for _, table := range []string{"incoming", "events", "conflicts"} {
			out += s.value("test_admin", "SELECT count() FROM flowwatch."+table+" WHERE sequence = 9999")
		}
		for _, table := range []string{"hourly", "daily"} {
			out += s.value("test_admin", "SELECT count() FROM flowwatch."+table+" WHERE day < now() - toIntervalDay(5)")
		}
		return out
	}
	runs := func() string { return s.value("test_admin", "SELECT count() FROM flowwatch.maintenance") }
	s.enable(policy{RawHours: 2, HourlyDays: 3, DailyDays: 3}, now.Add(-48*time.Hour))
	s.maintain(s.maintainer(now))
	total := 0
	for n := 0; ; n++ {
		s.store(now, flows(now, 100*n+1, 10, 5))
		expired()
		if got := old(); strings.Contains(got, "0") {
			t.Fatalf("nothing to expire: %s", got)
		}
		asked, before := 0, runs()
		m := s.maintainer(now)
		m.ask = func(context.Context, string, string) error {
			if asked++; asked > n {
				return errNotGranted
			}
			return nil
		}
		r, err := m.run(context.Background())
		if got := old(); got != "00000" {
			t.Errorf("refused at %d: expired data is left: %s", n, got)
		}
		if asked <= n { // everything was permitted
			if err != nil || r.Refused || runs() == before {
				t.Errorf("all permitted: %+v, %v", r, err)
			}
			total = n
			break
		}
		if !errors.Is(err, errNotGranted) || !r.Refused || runs() != before {
			t.Errorf("refused at %d: %+v, %v, %s complete runs", n, r, err, runs())
		}
	}
	if total < 7 {
		t.Errorf("only %d questions", total)
	}
	s.maintain(s.maintainer(now))
	s.expect("test_read_flows", liveCount, fmt.Sprint(10*(total+1)))
	s.expect("test_read_totals", "SELECT sum(flows), sum(bytes) FROM flowwatch.live_hourly", fmt.Sprintf("%d\t%d", 10*(total+1), 50*(total+1)))

	// Without any service for longer than the raw limit: everything goes in time.
	s.store(now, flows(now, 50001, 10, 5))
	s.exec("INSERT INTO flowwatch.checking SELECT * REPLACE (60000 AS sequence) FROM flowwatch.events LIMIT 1")
	later := s.maintainer(now.Truncate(time.Hour).Add(2*time.Hour - time.Second))
	later.ask = denied
	if _, err := later.run(context.Background()); !errors.Is(err, errNotGranted) {
		t.Error(err)
	}
	for _, table := range []string{"incoming", "checking"} {
		s.expect("test_admin", "SELECT count() FROM flowwatch."+table, "0")
	}
	later.now = func() time.Time { return now.Truncate(time.Hour).Add(2 * time.Hour) }
	_, _ = later.run(context.Background())
	s.expect("test_admin", storedCount, "0")
}

// The record, the database and maintenance together.
func TestRecordAndDatabase(t *testing.T) {
	db := startServer(t)
	db.setUp()
	ctx, now := context.Background(), time.Now().UTC()
	s := newSite(t, db.as("policy"))
	s.fresh()
	d := s.record
	current := func() policy {
		t.Helper()
		p, err := loadPolicy(ctx, db.client("test_policy"))
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	maintained := func() maintenanceResult {
		t.Helper()
		m := db.maintainer(now)
		m.record, m.ask = d.read, s.ask
		return db.maintain(m)
	}
	sequence := 0
	store := func() {
		t.Helper()
		sequence++
		db.store(now, flowSpec{sequence: sequence, at: now.Add(-time.Minute), exported: now, bytes: `"1"`}.line())
		maintained()
	}

	db.expect("test_read_flows", readPolicy, "0\t0\t4102444800\t"+jsonNumber(current().Revision))
	s.on(keep)
	if err := d.authorize(current()); err != nil {
		t.Error(err)
	}
	maintained()
	store()
	db.expect("test_read_flows", liveCount, "1")

	// Another policy than the recorded one blocks, and is not deleted early. Nothing more is
	// stored or counted either.
	if err := savePolicy(ctx, db.client("test_policy"), policy{Enabled: true, SinceMilli: current().SinceMilli, RawHours: 2, HourlyDays: 3, DailyDays: 3}, s.now); err != nil {
		t.Fatal(err)
	}
	if d.authorize(current()) == nil {
		t.Error("another policy permits")
	}
	if r := maintained(); r.Purged || r.Record != "for another policy" {
		t.Errorf("%+v", r)
	}
	db.expect("test_admin", storedCount, "1")
	// The same for a record that proves nothing, and for a tie.
	path := filepath.Join(string(d), recordName)
	good, _ := os.ReadFile(path)
	for name, text := range map[string]string{"missing": "", "damaged": "{"} {
		os.Remove(path)
		if text != "" {
			d.write(t, text)
		}
		if r := maintained(); r.Purged || r.Record != "missing or damaged" {
			t.Errorf("%s: %+v", name, r)
		}
		if s.enable(ctx, keep) == nil {
			t.Errorf("%s: enabled", name)
		}
		db.expect("test_admin", storedCount, "1")
	}
	d.write(t, string(good))
	db.exec("INSERT INTO flowwatch.policy SELECT * FROM flowwatch.policy ORDER BY revision DESC LIMIT 1")
	if r := maintained(); r.Purged || r.Record != "for a policy that is ambiguous" {
		t.Errorf("%+v", r)
	}
	db.expect("test_admin", storedCount, "1")

	// disable reports whether the deletion was in time.
	deadline := func(name string, ago time.Duration, clock func() time.Time, want string) {
		t.Helper()
		s.now = s.now.Add(time.Millisecond)
		s.service.see()
		c := s.command
		if clock != nil {
			c.clock = clock
		}
		out, err := c.disable(ctx, disableOptions{asked: s.now.Add(-ago)})
		if err != nil || !out.Deleted || out.Deadline != want || out.BlockedBy != "detail record" {
			t.Errorf("%s: %+v, %v, want %s", name, out, err, want)
		}
		db.expect("test_admin", storedCount, "0")
		d.state(t, stateOff)
		s.service.see()
	}
	const long = 25 * time.Hour
	deadline("data is there, but late", long, nil, "missed")
	deadline("nothing is left, but late", long, nil, "unproven")
	deadline("in time", 0, nil, "met")
	// The deadline passes while disable is under way. The clock is asked first at the start,
	// then before counting, and last after the deletion.
	for _, c := range []struct {
		name   string
		passes int // the first look at the clock that is too late
		data   bool
		want   string
	}{
		{"while waiting for the database", 2, true, "missed"},
		{"during the deletion", 3, true, "unproven"},
		{"while waiting, with nothing left", 2, false, "unproven"},
		{"not at all", 4, true, "met"},
	} {
		s.on(keep)
		if c.data {
			maintained()
			store()
		}
		looks := 0
		deadline(c.name, withdrawalLimit-time.Second, func() time.Time {
			if looks++; looks >= c.passes {
				return s.now.Add(2 * time.Second)
			}
			return s.now
		}, c.want)
		s.now = s.now.Add(3 * time.Second)
		if looks != 3 {
			t.Errorf("%s: %d looks", c.name, looks)
		}
	}

	// A marker is enough for maintenance: it deletes, and says if that was late.
	for _, c := range []struct {
		asked time.Time
		late  bool
	}{{now, false}, {now.Add(-long), true}} {
		s.on(keep)
		maintained()
		store()
		if err := d.mark(c.asked.UnixMilli()); err != nil {
			t.Fatal(err)
		}
		if r := maintained(); !r.Purged || r.Record != stateWithdrawn || r.Overdue != c.late {
			t.Errorf("%+v", r)
		}
		db.expect("test_admin", storedCount, "0")
		if r := maintained(); !r.Purged || r.Overdue {
			t.Errorf("nothing was left: %+v", r)
		}
		s.off()
	}

	// A copy of the database from before a withdrawal returns: off in the record, on in the database.
	s.on(keep)
	maintained()
	store()
	db.exec("CREATE TABLE flowwatch.test_policy ENGINE = Memory AS SELECT * FROM flowwatch.policy")
	db.exec("CREATE TABLE flowwatch.test_events ENGINE = Memory AS SELECT * FROM flowwatch.events")
	s.off()
	restore := func() {
		t.Helper()
		db.exec("TRUNCATE TABLE flowwatch.policy")
		db.exec("INSERT INTO flowwatch.policy SELECT * FROM flowwatch.test_policy")
		db.exec("INSERT INTO flowwatch.events SELECT * FROM flowwatch.test_events")
		db.expect("test_read_flows", liveCount, "1")
		if p := current(); !p.Enabled || d.authorize(p) == nil || s.permitted() {
			t.Errorf("an old copy permits: %+v", p)
		}
	}
	restore()
	if r := maintained(); !r.Purged {
		t.Errorf("%+v", r)
	}
	db.expect("test_admin", storedCount, "0")
	restore()
	if s.enable(ctx, keep) == nil {
		t.Error("enabled on an old copy")
	}
	// disable deletes the copy, but nobody can say who used it.
	if out, err := s.disable(ctx, disableOptions{}); err == nil || out.Fenced || !out.Purged {
		t.Errorf("%+v, %v", out, err)
	}
	db.expect("test_admin", storedCount, "0")
	d.state(t, stateWithdrawn)
}

// The newest revision of a gateway cannot be passed. That must not look like success.
func TestGatewayRevisions(t *testing.T) {
	s := startServer(t)
	s.setUp()
	ctx, now := context.Background(), time.Now()
	db, m := s.client("test_policy"), s.maintainer(now)
	listed := func(want string) {
		t.Helper()
		if got, err := m.verifiedGateways(ctx); err != nil || got != want {
			t.Errorf("gateways %s, %v, want %s", got, err, want)
		}
	}
	listed("['" + uuid(gatewayID) + "']")
	s.exec("INSERT INTO flowwatch.gateways SELECT 18446744073709551614, '" + uuid(otherID) + "', true")
	if err := setGateway(ctx, db, gatewayID, false, now); err != nil { // the last one
		t.Error(err)
	}
	listed("['" + uuid(otherID) + "']")
	if setGateway(ctx, db, gatewayID, true, now) == nil {
		t.Error("verified without a revision left")
	}
	s.exec("INSERT INTO flowwatch.gateways SELECT 18446744073709551615, '" + uuid(otherID) + "', true")
	if setGateway(ctx, db, otherID, false, now) == nil {
		t.Error("an unconfirmed removal was reported as done")
	}
	listed("[]") // maintenance deletes its totals all the same
}

// sameHour waits if an hour is about to end. An old move names one hour, so it can only hit
// new rows of the same one.
func sameHour() {
	if left := time.Until(time.Now().Truncate(time.Hour).Add(time.Hour)); left < 20*time.Second {
		time.Sleep(left)
	}
}

// pause holds the first statement of a client that begins with sql, until it may go on.
func pause(sql string, change func(q url.Values)) (see func(string, url.Values) string, reached, goOn chan bool) {
	var once sync.Once
	reached, goOn = make(chan bool), make(chan bool)
	return func(s string, q url.Values) string {
		if strings.HasPrefix(s, sql) {
			once.Do(func() { change(q); reached <- true; <-goOn })
		}
		return s
	}, reached, goOn
}

// A move or a deletion of maintenance cannot carry the policy. Held back until a new opt-in
// has rows, it must not touch them.
func TestLateMovesAndDeletions(t *testing.T) {
	for name, sql := range map[string]string{
		"move between the last insert and the emptying": "ALTER TABLE flowwatch.incoming MOVE",
		"totals of a gateway that is verified again":    "ALTER TABLE flowwatch.hourly DELETE",
		"expired partition":                             "ALTER TABLE flowwatch.events DROP",
	} {
		t.Run(name, func(t *testing.T) {
			s := startServer(t)
			s.setUp()
			ctx, db := context.Background(), s.client("test_policy")
			for trial, session := range []bool{true, false} {
				sameHour()
				s.exec("TRUNCATE TABLE flowwatch.policy")
				s.exec("TRUNCATE TABLE flowwatch.maintenance")
				now := time.Now().UTC()
				row := func(sequence int) string {
					return flowSpec{sequence: sequence, at: now, exported: now, bytes: `"5"`, exporter: otherID}.line()
				}
				s.gateway(otherID, true)
				if err := enable(ctx, db, policy{RawHours: 2, HourlyDays: 3, DailyDays: 3}, now.Add(-5*time.Hour)); err != nil {
					t.Fatal(err)
				}
				s.maintain(s.maintainer(now))
				s.store(now, row(1))
				old := s.maintainer(now)
				switch {
				case strings.Contains(sql, "DELETE"):
					s.maintain(s.maintainer(now))
					s.gateway(otherID, false)
				case strings.Contains(sql, "DROP"):
					s.maintain(s.maintainer(now))
					s.exec("INSERT INTO flowwatch.events (sequence, observed_at, hour, expires_at) SELECT 9999, now() - toIntervalHour(4), toStartOfHour(now() - toIntervalHour(4)), now() + 3600")
				}
				see, reached, goOn := pause(sql, func(q url.Values) {
					if !session {
						q.Del("session_id")
						q.Del("session_check")
					}
				})
				old.db = old.db.tapped(see)
				finished := make(chan error, 1)
				go func() { _, err := old.run(ctx); finished <- err }()
				<-reached
				now = now.Add(time.Second)
				if err := withdraw(ctx, db, 0, now, always); err != nil {
					t.Fatal(err)
				}
				now = now.Add(time.Second)
				if err := enable(ctx, db, keep, now); err != nil {
					t.Fatal(err)
				}
				now = now.Add(2 * time.Second)
				s.gateway(otherID, true)
				new := s.maintainer(now) // the same process until the end: another one would count again
				s.maintain(new)
				s.store(now, row(101+trial*10))
				if strings.Contains(sql, "MOVE") {
					// The new maintenance has counted the first row and is about to empty the
					// table. Another row arrives, and now the old move.
					see, reached, next := pause("TRUNCATE TABLE flowwatch.checking", func(url.Values) {})
					m := s.maintainer(now)
					m.db = m.db.tapped(see)
					done := make(chan error, 1)
					go func() { _, err := m.run(ctx); done <- err }()
					<-reached
					s.store(now, row(102+trial*10))
					goOn <- true
					<-finished
					next <- true
					if err := <-done; err != nil {
						t.Error(err)
					}
				} else {
					s.store(now, row(102+trial*10))
					s.maintain(new)
					goOn <- true
					err := <-finished
					if session != (err != nil && strings.Contains(err.Error(), "372")) {
						t.Errorf("session %t: %v", session, err)
					}
				}
				s.maintain(new)
				want := "2\t2"
				if !session && !strings.Contains(sql, "DROP") {
					if want = "1\t1"; strings.Contains(sql, "DELETE") {
						want = "2\t0"
					}
				}
				if got := s.value("test_admin", "SELECT (SELECT count() FROM flowwatch.live_flows), (SELECT sum(flows) FROM flowwatch.live_hourly)"); got != want {
					t.Errorf("session %t: %s new rows and counted, want %s", session, got, want)
				}
			}
		})
	}
}

// Every table is empty 5 minutes before its deadline, whether or not the rows were ever
// promoted or counted, and without the grant service.
func TestEarlyExpiry(t *testing.T) {
	var f struct {
		Early_expiry []struct {
			Table, Rows, Grant_service string
			Minutes                    int `json:"gone_before_deadline_minutes"`
		}
	}
	fixture(t, "writes-v2.json", &f)
	if len(f.Early_expiry) != 7 {
		t.Fatal("cases are missing")
	}
	tiers := map[string]tier{"incoming": events, "checking": events, "events": events, "conflicts": events, "hourly": hourly, "daily": daily}
	s := startServer(t)
	s.setUp()
	ctx := context.Background()
	for _, service := range []string{"refuses", "away", "no record", "another record", "permits"} {
		for _, c := range f.Early_expiry {
			if c.Minutes*int(time.Minute) != int(sealMargin) {
				t.Errorf("%s: %d minutes", c.Table, c.Minutes)
			}
			if (c.Grant_service == "permits") != (service == "permits") {
				continue
			}
			for _, table := range append([]string{"policy", "maintenance"}, activityTables...) {
				s.exec("TRUNCATE TABLE flowwatch." + table)
			}
			now := time.Now().UTC()
			s.enable(policy{RawHours: 2, HourlyDays: 3, DailyDays: 4}, now.Add(-time.Minute))
			m := s.maintainer(now)
			s.maintain(m)
			s.store(now, flows(now, 1, 10, 5))
			s.maintain(m)
			s.store(now, flows(now, 1, 10, 6)) // conflicts
			s.maintain(m)
			switch c.Table {
			case "incoming":
				s.store(now, flows(now, 101, 10, 5))
			case "checking":
				s.store(now, flows(now, 101, 10, 5))
				s.exec("INSERT INTO flowwatch.checking SELECT * FROM flowwatch.incoming")
				s.exec("TRUNCATE TABLE flowwatch.incoming")
			case "events":
				if c.Rows == "not counted yet" {
					m.built = map[int64]uint64{}
				}
			}
			switch service {
			case "refuses":
				m.ask = denied
			case "away":
				m.ask = asking(roleMaintain, "127.0.0.1:1", newLab(t).clients["maintain"].get)
			case "no record":
				m.record = func() (record, error) { return record{}, os.ErrNotExist }
			case "another record":
				m.record = func() (record, error) { return record{1, stateEnabled, 1, 1, 0, "T", ""}, nil }
			}
			p, err := loadPolicy(ctx, s.client("test_policy"))
			if err != nil {
				t.Fatal(err)
			}
			parts, err := m.partitions(ctx, c.Table)
			if err != nil || len(parts) != 1 {
				t.Fatalf("%s: %d partitions, %v", c.Table, len(parts), err)
			}
			deadline := p.deadline(tiers[c.Table], time.Unix(parts[0].Start, 0).UTC())
			for _, minutes := range []int{6, 4} {
				m.now = func() time.Time { return deadline.Add(-time.Duration(minutes) * time.Minute) }
				r, err := m.run(ctx)
				if service == "permits" && (err != nil || r.RowsNotCounted > 0) {
					t.Errorf("%s: %+v, %v", service, r, err)
				}
				left := s.value("test_admin", "SELECT count() FROM flowwatch."+c.Table)
				if (left == "0") != (minutes == 4) {
					t.Errorf("service %s, %s, %s: %s rows %d minutes before the deadline", service, c.Table, c.Rows, left, minutes)
				}
			}
		}
	}
}

// The limits belong to an opt-in. If somebody changes them under the same revision, nothing
// more is stored or promoted, and the shorter ones count until the next withdrawal.
func TestChangedLimits(t *testing.T) {
	s := startServer(t)
	s.setUp()
	ctx, now := context.Background(), time.Now().UTC()
	s.enable(policy{RawHours: 24, HourlyDays: 30, DailyDays: 30}, now.Add(-time.Hour))
	m, w := s.maintainer(now), s.writer(now)
	s.maintain(m)
	p, err := w.permitted(ctx)
	if err != nil {
		t.Fatal(err)
	}
	s.store(now, flows(now, 1, 10, 5))
	update := func(set string) {
		s.exec("ALTER TABLE flowwatch.policy UPDATE " + set + " WHERE enabled SETTINGS mutations_sync = 1")
	}
	batch := func() []queued {
		q, err := parse(t, receivedAt(flows(now, 51, 1, 5), now))
		if err != nil {
			t.Fatal(err)
		}
		return w.admit(p, []queued{{event: q}})
	}
	complete := s.value("test_admin", "SELECT count() FROM flowwatch.maintenance")
	for _, set := range []string{"raw_hours = 2", "raw_hours = 24, hourly_days = 3", "hourly_days = 30, daily_days = 3", "daily_days = 30"} {
		update(set)
		if set != "daily_days = 30" { // the last one is as in the beginning
			if _, err := w.permitted(ctx); !errors.Is(err, errDisabled) {
				t.Errorf("%s: the writer goes on: %v", set, err)
			}
			// Even if it had not looked, the database stores nothing.
			if n, err := w.db.insert(ctx, conditional(batch()), p.bind(params{})); err != nil || n != 0 {
				t.Errorf("%s: stored %d rows, %v", set, n, err)
			}
		}
		if r, err := m.run(ctx); err != nil || r.Record != "for other limits" || r.Admitted > 0 {
			t.Errorf("%s: %+v, %v", set, r, err)
		}
	}
	if m.least.RawHours != 2 || m.least.HourlyDays != 3 || m.least.DailyDays != 3 {
		t.Errorf("%+v", m.least)
	}
	s.expect("test_admin", "SELECT count() FROM flowwatch.maintenance", complete)
	if n, err := w.db.insert(ctx, conditional(batch()), p.bind(params{})); err != nil || n != 1 { // the control
		t.Errorf("the right limits: stored %d rows, %v", n, err)
	}
	s.expect("test_admin", "SELECT count() FROM flowwatch.incoming", "11")
	m.now = func() time.Time { return now.Truncate(time.Hour).Add(2*time.Hour - 4*time.Minute) }
	if _, err := m.run(ctx); err != nil {
		t.Error(err)
	}
	s.expect("test_admin", "SELECT count() FROM flowwatch.incoming", "0")
}

// An opt-in is caught while the database runs it. The clock is set back, and the withdrawal
// does not know the prepared revision, so the opt-in has the highest one.
func TestOptInThatIsRunning(t *testing.T) {
	s := startServer(t)
	s.setUp()
	ctx, db := context.Background(), s.client("test_policy")
	for _, id := range []bool{true, false} {
		s.exec("TRUNCATE TABLE flowwatch.policy")
		now := time.Now()
		if err := savePolicy(ctx, db, policy{}, now.Add(-time.Hour)); err != nil {
			t.Fatal(err)
		}
		seen, err := loadPolicy(ctx, db)
		if err != nil {
			t.Fatal(err)
		}
		p := keep
		p.Enabled, p.SinceMilli, p.Changed = true, now.UnixMilli(), now.UnixMilli()
		if p.Revision, err = optInRevision(seen, now); err != nil {
			t.Fatal(err)
		}
		slow := db.tapped(func(sql string, q url.Values) string {
			if strings.HasPrefix(sql, "INSERT INTO flowwatch.policy") {
				sql += " AND sleep(2.5) = 0"
				if !id {
					q.Del("query_id")
				}
			}
			return sql
		})
		finished := make(chan error, 1)
		go func() { finished <- turnOn(ctx, slow, seen, p, must(askServer(ctx, db)).At, always) }()
		waitFor(t, func() bool {
			return s.value("test_admin", "SELECT count() FROM system.processes WHERE query LIKE '%sleep(2.5)%' AND query NOT LIKE '%system.processes%'") == "1"
		})
		if err := withdraw(ctx, db, 0, now.Add(-time.Minute), always); err != nil {
			t.Error(err)
		}
		<-finished
		got, err := loadPolicy(ctx, db)
		if err != nil || got.on() == id {
			t.Errorf("query ID %t: policy on is %t, %v", id, got.on(), err)
		}
	}
}

// slowly sends the request of a client's first statement that matches, except for its last
// byte. So the database has its session and waits for the rest.
type slowly struct {
	next    http.RoundTripper
	sql     string
	once    sync.Once
	reached chan bool
	goOn    chan bool
}

func (s *slowly) RoundTrip(r *http.Request) (*http.Response, error) {
	b, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	r = r.Clone(r.Context())
	r.Body = io.NopCloser(bytes.NewReader(b))
	if !strings.HasPrefix(ofSession.ReplaceAllString(string(b), "flowwatch.$1"), s.sql) {
		return s.next.RoundTrip(r)
	}
	mine := false
	s.once.Do(func() { mine = true })
	if !mine {
		return s.next.RoundTrip(r)
	}
	// The values that the client adds to every request come later in the chain.
	q := r.URL.Query()
	for t := s.next; t != nil; {
		e, ok := t.(extra)
		if !ok {
			break
		}
		for name, v := range e.values {
			q[name] = v
		}
		t = e.next
	}
	c, err := net.Dial("tcp", r.URL.Host)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	var head strings.Builder
	fmt.Fprintf(&head, "POST /?%s HTTP/1.1\r\nHost: %s\r\nConnection: close\r\nContent-Length: %d\r\n", q.Encode(), r.URL.Host, len(b))
	_ = r.Header.Write(&head)
	if _, err := c.Write(append([]byte(head.String()+"\r\n"), b[:len(b)-1]...)); err != nil {
		return nil, err
	}
	s.reached <- true
	<-s.goOn
	if _, err := c.Write(b[len(b)-1:]); err != nil {
		return nil, err
	}
	res, err := http.ReadResponse(bufio.NewReader(c), r)
	if err != nil {
		return nil, err
	}
	out, err := io.ReadAll(res.Body)
	res.Body = io.NopCloser(bytes.NewReader(out))
	return res, err
}

func (c *client) slowed(sql string) (*client, *slowly) {
	same, h := *c, *c.http
	s := &slowly{next: h.Transport, sql: sql, reached: make(chan bool), goOn: make(chan bool)}
	h.Transport = s
	same.http = &h
	return &same, s
}

// The database has already accepted the request of an old deletion, which then waits. It has
// no visible query ID, and no limit ends its session. A new opt-in must not take any row
// before it has ended.
func TestHeldDeletions(t *testing.T) {
	var f struct {
		Held_deletions []struct {
			Program, Statement string
			Control            struct{ Expect string }
		}
	}
	fixture(t, "writes-v2.json", &f)
	if len(f.Held_deletions) != 9 {
		t.Fatal("cases are missing")
	}
	s := startServer(t)
	s.setUp()
	ctx := context.Background()
	for i, c := range f.Held_deletions[:6] { // the others: TestHeldPromotion
		for _, asks := range []bool{true, false} {
			sameHour()
			title := fmt.Sprintf("%s, %s, asks %t", c.Program, c.Statement, asks)
			for _, table := range append([]string{"policy", "maintenance"}, activityTables...) {
				s.exec("TRUNCATE TABLE flowwatch." + table)
			}
			s.gateway(otherID, true)
			db, now := s.client("test_policy"), time.Now().UTC()
			if err := enable(ctx, db, policy{RawHours: 2, HourlyDays: 3, DailyDays: 3}, now.Add(-5*time.Hour)); err != nil {
				t.Fatal(err)
			}
			row := func(n int) string {
				return flowSpec{sequence: n, at: now, exported: now, bytes: `"5"`, exporter: otherID}.line()
			}
			m := s.maintainer(now)
			s.maintain(m)
			s.store(now, row(1))
			sql, account := "TRUNCATE TABLE flowwatch.checking", m.db
			off := false
			switch {
			case c.Program == "disable":
				account = db
			case strings.HasPrefix(c.Statement, "purge"):
				off = true
			case strings.Contains(c.Statement, "MOVE"):
				sql = "ALTER TABLE flowwatch.incoming MOVE"
			case strings.Contains(c.Statement, "DELETE"):
				s.maintain(m)
				s.gateway(otherID, false)
				sql = "ALTER TABLE flowwatch.hourly DELETE"
			case strings.Contains(c.Statement, "DROP"):
				s.maintain(m)
				s.exec("INSERT INTO flowwatch.events (sequence, observed_at, hour, expires_at) SELECT 9999, now() - toIntervalHour(4), toStartOfHour(now() - toIntervalHour(4)), now() + 3600")
				sql = "ALTER TABLE flowwatch.events DROP"
			}
			slow, held := account.slowed(sql)
			finished := make(chan error, 1)
			go func() {
				if c.Program == "disable" {
					finished <- withdraw(ctx, slow, 0, now, always)
					return
				}
				old := s.maintainer(now)
				old.db = slow
				if off {
					old.record = func() (record, error) { return record{1, stateOff, 0, 0, 1, "T", ""}, nil }
				}
				_, err := old.run(ctx)
				finished <- err
			}()
			<-held.reached
			if got := s.value("test_admin", "SELECT count() FROM system.processes WHERE query_id = '"+maintainID+"'"); got != "0" {
				t.Errorf("%s: %s visible statements", title, got)
			}

			// The withdrawal of another disable. Its own purge may have to wait for the session.
			now = now.Add(time.Second)
			if err := turnOff(ctx, db, 0, now); err != nil {
				t.Fatal(err)
			}
			for _, table := range activityTables {
				s.exec("TRUNCATE TABLE flowwatch." + table)
			}
			now = now.Add(time.Second)
			seen, err := loadPolicy(ctx, db)
			if err != nil {
				t.Fatal(err)
			}
			if c.Program == "disable" {
				if err := db.settle(ctx, seen); err == nil || !busy(err) {
					t.Errorf("%s: %v", title, err)
				}
				if asks {
					held.goOn <- true
					<-finished
					if err := db.settle(ctx, seen); err != nil {
						t.Errorf("%s, afterwards: %v", title, err)
					}
					continue
				}
			} else if err := db.settle(ctx, seen); err != nil {
				t.Errorf("%s: the other account holds nothing: %v", title, err)
			}
			p := policy{Enabled: true, SinceMilli: now.UnixMilli(), RawHours: 2, HourlyDays: 3, DailyDays: 3}
			if err := savePolicy(ctx, db, p, now); err != nil {
				t.Fatal(err)
			}
			s.gateway(otherID, true)
			now = now.Add(2 * time.Second)
			fresh := s.maintainer(now)
			expired := "INSERT INTO flowwatch.incoming (sequence, observed_at, hour, expires_at) SELECT 9998, now() - toIntervalHour(4), toStartOfHour(now() - toIntervalHour(4)), now() + 3600"
			if asks {
				s.exec(expired)
				if r, err := fresh.run(ctx); !busy(err) || r.Dropped != 1 {
					t.Errorf("%s: %+v, %v", title, r, err)
				}
				s.expect("test_admin", "SELECT count() FROM flowwatch.incoming", "0")
				if _, err := s.writer(now).permitted(ctx); !errors.Is(err, errDisabled) {
					t.Errorf("%s: the writer goes on: %v", title, err)
				}
				held.goOn <- true
				<-finished
				s.maintain(fresh)
				s.store(now, row(100*i+11))
			} else {
				if p, err := loadPolicy(ctx, db); err == nil {
					fresh.settled = p.Revision // the control
				}
				s.maintain(fresh)
				s.store(now, row(100*i+11))
				if sql == "ALTER TABLE flowwatch.incoming MOVE" {
					see, reached, next := pause("TRUNCATE TABLE flowwatch.checking", func(url.Values) {})
					real := fresh.db
					fresh.db = fresh.db.tapped(see)
					done := make(chan error, 1)
					go func() { _, err := fresh.run(ctx); done <- err }()
					<-reached
					s.store(now, row(100*i+12))
					held.goOn <- true
					<-finished
					next <- true
					<-done
					fresh.db = real
				} else {
					if strings.Contains(sql, "checking") {
						s.exec("ALTER TABLE flowwatch.incoming MOVE PARTITION ID '" + fmt.Sprint(now.Truncate(time.Hour).Unix()) + "' TO TABLE flowwatch.checking")
					} else {
						s.maintain(fresh)
					}
					held.goOn <- true
					<-finished
				}
			}
			s.maintain(fresh)
			want := "1\t1"
			if !asks && strings.Contains(sql, "checking") {
				want = "0\t0"
			} else if !asks && strings.Contains(sql, "DELETE") {
				want = "1\t0"
			}
			// For a move, one of two rows is lost.
			if got := s.value("test_admin", "SELECT (SELECT count() FROM flowwatch.live_flows), (SELECT sum(flows) FROM flowwatch.live_hourly)"); got != want {
				t.Errorf("%s: new rows and counted: %s, want %s", title, got, want)
			}
		}
	}
}

// Each rule by itself, with the real database and its real accounts.
func TestSessionRules(t *testing.T) {
	var f struct {
		Session_rules   []struct{ Without string }
		Session_answers []struct {
			Answer string
			Fresh  bool `json:"fresh_opt_in"`
		}
	}
	fixture(t, "writes-v2.json", &f)
	if len(f.Session_rules) != 9 || len(f.Session_answers) != 11 {
		t.Fatal("cases are missing")
	}
	s := startServer(t)
	s.setUp()
	ctx := context.Background()
	m, d := s.client("test_maintenance"), s.client("test_policy")
	fill := func() {
		s.exec("INSERT INTO flowwatch.checking (sequence, observed_at, hour, expires_at) SELECT 1, now(), toStartOfHour(now()), now() + 3600")
	}
	rows := func() string { return s.value("test_admin", "SELECT count() > 0 FROM flowwatch.checking") }
	open := func(c *client) session {
		t.Helper()
		x, err := c.open(ctx, promoting, "checking")
		if err != nil {
			t.Fatal(err)
		}
		return x
	}
	code := func(err error) string {
		var e *dbError
		if errors.As(err, &e) {
			return e.code
		}
		return fmt.Sprint(err)
	}
	for i := range 3 { // three opt-ins, each withdrawn
		p := keep
		p.Enabled, p.SinceMilli = true, time.Now().UnixMilli()
		if err := errors.Join(savePolicy(ctx, d, p, time.Now()), turnOff(ctx, d, 0, time.Now())); err != nil {
			t.Fatal(i, err)
		}
	}
	p, err := loadPolicy(ctx, d)
	if err != nil || len(p.optIns()) != 4 || p.optIns()[0] != 0 {
		t.Fatalf("%+v, %v", p, err)
	}

	// 200: closed. The statement that comes later is refused.
	fill()
	x := open(m)
	if err := m.settle(ctx, p); err != nil {
		t.Error(err)
	}
	if err := x.exec(ctx, "checking", emptyTable, nil); code(err) != "372" || rows() != "1" {
		t.Errorf("after the session was closed: %v", err)
	}
	// 372: there is none.
	if err := m.settle(ctx, p); err != nil {
		t.Error(err)
	}
	// The other account sees nothing of it.
	x = open(m)
	if err := d.settle(ctx, p); err != nil {
		t.Error(err)
	}
	if err := x.exec(ctx, "checking", emptyTable, nil); err != nil || rows() != "0" {
		t.Errorf("the control: %v", err)
	}
	// Another program opens the same name again. The parameter of the first one is gone.
	fill()
	x = open(m)
	if err := m.settle(ctx, p); err != nil {
		t.Error(err)
	}
	y := open(m)
	if err := x.exec(ctx, "checking", emptyTable, nil); code(err) != "456" || rows() != "1" {
		t.Errorf("after the name was opened again: %v", err)
	}
	if err := (session{y.db, y.key}).exec(ctx, "checking", emptyTable, nil); err != nil || rows() != "0" {
		t.Errorf("the control: %v", err)
	}
	// Two programs at the same time do not disturb each other.
	x, y = open(m), open(m)
	if err := errors.Join(x.exec(ctx, "checking", emptyTable, nil), y.exec(ctx, "checking", emptyTable, nil)); err != nil {
		t.Error(err)
	}
	// A session from an earlier opt-in than the last one is found as well.
	fill()
	first := m.with("session_id", sessionName(promoting, p.optIns()[1])).with("session_timeout", "5")
	if err := first.exec(ctx, "SET param_kold_checking = 'checking'", nil); err != nil {
		t.Fatal(err)
	}
	if err := m.settle(ctx, p); err != nil {
		t.Error(err)
	}
	if err := (session{first, "kold"}).exec(ctx, "checking", emptyTable, nil); code(err) != "372" || rows() != "1" {
		t.Errorf("an earlier opt-in: %v", err)
	}
	// A statement that runs holds its session too, until it ends.
	x = open(m)
	done := make(chan error, 1)
	go func() {
		done <- x.db.with("session_check", "1").exec(ctx, "SELECT sleep(2.5) SETTINGS function_sleep_max_microseconds_per_block = 3000000", nil)
	}()
	waitFor(t, func() bool {
		return s.value("test_admin", "SELECT count() FROM system.processes WHERE query LIKE 'SELECT sleep(2.5)%'") == "1"
	})
	began := time.Now()
	if err := m.settle(ctx, p); !busy(err) || time.Since(began) > busyLimit/2 { // at once, without a second try
		t.Errorf("%v after %s", err, time.Since(began))
	}
	<-done
	if err := m.settle(ctx, p); err != nil {
		t.Error(err)
	}
	// No answer is no proof.
	gone := *m
	gone.url = "http://127.0.0.1:1"
	if gone.settle(ctx, p) == nil {
		t.Error("no answer counts as proof")
	}
}

// A command that could not write the record goes on deleting. It is stopped before it opens
// its session, and then somebody repairs the folder and turns storage on again.
func TestDisableAfterRepair(t *testing.T) {
	db := startServer(t)
	db.setUp()
	s := newSite(t, db.as("policy"))
	s.now = time.Now()
	s.fresh()
	s.on(keep)
	see, reached, goOn := pause("SET param_", func(url.Values) {})
	old := s.command
	now := s.now.Add(time.Millisecond)
	old.clock = func() time.Time { return now }
	old.ask = denied // or it would hold the admission lock to its end, and nobody could turn storage on
	old.connect = func() (*client, error) { return db.client("test_policy").tapped(see), nil }
	must(0, os.Chmod(string(s.record), 0o555))
	finished := make(chan error, 1)
	go func() { _, err := old.disable(context.Background(), disableOptions{}); finished <- err }()
	<-reached
	must(0, os.Chmod(string(s.record), 0o755))
	s.now = s.now.Add(time.Second)
	s.off()
	s.on(keep)
	db.exec("INSERT INTO flowwatch.checking (sequence, observed_at, hour, expires_at) SELECT 1, now(), toStartOfHour(now()), now() + 3600")
	goOn <- true
	if err := <-finished; !errors.Is(err, errChangedMeanwhile) {
		t.Errorf("the old command: %v", err)
	}
	db.expect("test_admin", "SELECT count() FROM flowwatch.checking", "1")
	if !s.permitted() {
		t.Error("the new opt-in is gone")
	}
}

// Expiry asks nobody. If it was stopped before it opened its session, a later opt-in cannot
// have asked for that one, so it must see by itself that it is too late.
func TestExpiryOfAnEarlierOptIn(t *testing.T) {
	s := startServer(t)
	s.setUp()
	ctx, db := context.Background(), s.client("test_policy")
	now := time.Now().UTC()
	if err := enable(ctx, db, policy{RawHours: 2, HourlyDays: 3, DailyDays: 3}, now.Add(-5*time.Hour)); err != nil {
		t.Fatal(err)
	}
	m := s.maintainer(now)
	s.maintain(m)
	row := func(hours int) {
		s.exec(fmt.Sprintf("INSERT INTO flowwatch.checking (sequence, observed_at, hour, expires_at) SELECT 1, now() - toIntervalHour(%[1]d), toStartOfHour(now() - toIntervalHour(%[1]d)), now() + 3600", hours))
	}
	row(4)
	see, reached, goOn := pause("SET param_", func(url.Values) {})
	m.db = m.db.tapped(see)
	m.ask = denied
	finished := make(chan error, 1)
	go func() { _, err := m.run(ctx); finished <- err }()
	<-reached
	if err := withdraw(ctx, db, 0, now.Add(time.Second), always); err != nil {
		t.Fatal(err)
	}
	if err := enable(ctx, db, keep, now.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	s.maintain(s.maintainer(now.Add(3 * time.Second)))
	row(0)
	goOn <- true
	if err := <-finished; !errors.Is(err, errChangedMeanwhile) {
		t.Errorf("the old run: %v", err)
	}
	s.expect("test_admin", "SELECT count() FROM flowwatch.checking", "1")
}
