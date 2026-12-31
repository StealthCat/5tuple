package summary

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	src   = "00000000000000000000000000000001"
	other = "00000000000000000000000000000002"
)

var (
	ctx   = context.Background()
	noon  = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	week  = Policy{Retention: 7 * 24 * time.Hour, MaxWindows: 50000}
	quiet = log.New(io.Discard, "", 0)
)

type clock struct {
	sync.Mutex
	t time.Time
}

func (c *clock) now() time.Time      { c.Lock(); defer c.Unlock(); return c.t }
func (c *clock) add(d time.Duration) { c.Lock(); defer c.Unlock(); c.t = c.t.Add(d) }

func newStore(t *testing.T, p Policy) (*Store, *clock, string) {
	t.Helper()
	c, path := &clock{t: noon}, filepath.Join(t.TempDir(), "a b%20#.db") // characters that need escaping, and that Windows allows
	s, err := create(path, p, c.now)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s, c, path
}

// window ends n minutes after noon. Negative is before.
func window(n int, recs uint64) Window {
	w := Window{End: noon.Add(time.Duration(n) * time.Minute), Seconds: 60}
	if recs > 0 {
		w.Counts = Counts{datagrams: 1 + recs/10, records: recs, ipv4: recs, octets: recs * 700}
	}
	return w
}

func series(from, to int) (out []Window) {
	for n := from; n <= to; n++ {
		out = append(out, window(n, uint64(1+(n*n)%97)))
	}
	return out
}

func line(w Window) string {
	m := map[string]any{"schema": 1, "end_utc": w.End.Format(time.RFC3339Nano), "seconds": w.Seconds}
	for i, k := range Fields {
		m[k] = w.Counts[i]
	}
	b, _ := json.Marshal(m)
	return string(b) + "\n"
}

func lines(ws []Window) string {
	var b strings.Builder
	for _, w := range ws {
		b.WriteString(line(w))
	}
	return b.String()
}

func add(t *testing.T, s *Store, source string, ws ...Window) (int, Tally) {
	t.Helper()
	n, tally, err := s.Add(ctx, source, ws, nil)
	if err != nil {
		t.Fatal(err)
	}
	return n, tally
}

func read(t *testing.T, s *Store, source string, from, to int) Result {
	t.Helper()
	r, err := s.Read(ctx, source, noon.Add(time.Duration(from)*time.Minute), noon.Add(time.Duration(to)*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func run(t *testing.T, in Ingester, r io.Reader) Report {
	t.Helper()
	in.Source, in.Log = src, quiet
	rep, err := in.Run(ctx, r)
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

func gaps(r Result) (out []string) {
	for _, g := range r.Gaps {
		out = append(out, fmt.Sprintf("%s %v..%v", g.Reason, g.Start.Sub(noon).Minutes(), g.End.Sub(noon).Minutes()))
	}
	return out
}

func check(t *testing.T, what string, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s: got %v, want %v", what, got, want)
	}
}

// The shared cases decide what a valid row is.
func TestContractCases(t *testing.T) {
	b, err := os.ReadFile("../../contracts/summary-v1/cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name  string
		Valid bool
		Line  string
	}
	if err := json.Unmarshal(b, &cases); err != nil || len(cases) < 30 {
		t.Fatalf("%d cases, %v", len(cases), err)
	}
	s, _, _ := newStore(t, week)
	for _, c := range cases {
		w, err := Parse([]byte(c.Line))
		if (err == nil) != c.Valid {
			t.Errorf("%s: %v", c.Name, err)
			continue
		}
		if err != nil {
			continue
		}
		// Every value survives storage exactly.
		var want map[string]json.Number
		d := json.NewDecoder(strings.NewReader(c.Line))
		d.UseNumber()
		var raw map[string]any
		if err := d.Decode(&raw); err != nil {
			t.Fatal(err)
		}
		want = map[string]json.Number{}
		for _, k := range append([]string{"seconds"}, Fields[:]...) {
			want[k] = raw[k].(json.Number)
		}
		s.db.Exec("DELETE FROM windows")
		s.now = func() time.Time { return w.End }
		add(t, s, src, w)
		r, err := s.Read(ctx, src, w.Start(), w.End)
		if err != nil || len(r.Windows) != 1 || len(r.Gaps) != 0 {
			t.Errorf("%s: %+v %v", c.Name, r, err)
			continue
		}
		got := r.Windows[0]
		if !got.End.Equal(w.End) || fmt.Sprint(got.Seconds) != want["seconds"].String() {
			t.Errorf("%s: time or duration changed: %v %v", c.Name, got.End, got.Seconds)
		}
		for i, k := range Fields {
			if fmt.Sprint(got.Counts[i]) != want[k].String() || r.Totals()[k].String() != want[k].String() {
				t.Errorf("%s: %s is %d, want %s", c.Name, k, got.Counts[i], want[k])
			}
		}
	}
}

func TestParseReasons(t *testing.T) {
	good := strings.TrimSpace(line(window(0, 5)))
	for _, c := range []struct {
		old, new string
		want     Reason
	}{
		{`"records":5`, `"Records":5`, MissingField},
		{`"records":5`, `"records":5.0`, BadCount},
		{`"records":5`, `"records":1e999999999`, BadCount},
		{`"seconds":60`, `"seconds":86401`, BadDuration},
		{`"seconds":60`, `"seconds":1e999`, BadDuration},
		{`"seconds":60`, `"seconds":null`, BadDuration},
		{`12:00:00Z`, `12:00:00,5Z`, BadTime},
		{`2026-12`, `9999-12`, BadTime},
		{`"schema":1`, `"schema":2`, WrongSchema},
	} {
		if !strings.Contains(good, c.old) {
			t.Fatal(c.old)
		}
		_, err := Parse([]byte(strings.Replace(good, c.old, c.new, 1)))
		check(t, c.new, err, error(c.want))
	}
}

func TestIdleDay(t *testing.T) {
	s, c, _ := newStore(t, week)
	var day []Window
	for n := -1439; n <= 0; n++ {
		day = append(day, window(n, 0))
	}
	rep := run(t, Ingester{Store: s}, strings.NewReader(lines(day)))
	check(t, "stored", rep.Added, 1440)
	r := read(t, s, src, -1440, 0)
	check(t, "gaps", len(r.Gaps), 0)
	check(t, "records", r.Totals()["records"].String(), "0")
	check(t, "covered", r.CoveredSeconds(), 86400.0)
	c.add(30 * time.Second)
	st, err := s.Status(ctx, src)
	if err != nil {
		t.Fatal(err)
	}
	check(t, "idle is fresh", st.State, "fresh")
	check(t, "no receipt", st.LastReceipt.IsZero(), true)
}

func TestGapsAndLag(t *testing.T) {
	s, c, _ := newStore(t, week)
	add(t, s, src, append(series(-60, -40), series(-34, -10)...)...)
	r := read(t, s, src, -61, 5)
	check(t, "gaps", gaps(r), []string{"missing -40..-35", "not_yet -10..5"})
	check(t, "windows", len(r.Windows), 46)
	st, _ := s.Status(ctx, src)
	check(t, "state", st.State, "stale")
	check(t, "lag", st.Lag, 10*time.Minute)
	check(t, "limit", st.StaleAfter, 3*time.Minute)
	check(t, "last receipt", st.LastReceipt, noon.Add(-10*time.Minute))

	// A range that cuts a window: the window belongs to the range holding its start.
	half := func(from, to time.Duration) Result {
		r, err := s.Read(ctx, src, noon.Add(from), noon.Add(to))
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	a, b := half(-30*time.Minute, -20*time.Minute-30*time.Second), half(-20*time.Minute-30*time.Second, -10*time.Minute)
	check(t, "adjacent ranges", len(a.Windows)+len(b.Windows), 20)
	check(t, "no false gap at the cut", len(a.Gaps)+len(b.Gaps), 0)

	check(t, "empty source", gaps(read(t, s, other, -10, 0)), []string{"missing -10..0"})
	st, _ = s.Status(ctx, other)
	check(t, "empty state", st.State, "empty")

	// Past the retention the reason changes.
	c.add(week.Retention)
	check(t, "expired", gaps(read(t, s, src, -30, 10)), []string{"expired -30..0", "missing 0..10"})
	c.add(time.Millisecond)
	check(t, "no sliver", gaps(read(t, s, src, 0, 10)), []string{"missing 0..10"})
}

func TestDuplicatesConflictsAndSources(t *testing.T) {
	s, _, _ := newStore(t, week)
	ws := series(-30, 0)
	run(t, Ingester{Store: s}, strings.NewReader(lines(ws)))
	want := read(t, s, src, -31, 0)
	// A reconnect replays the log, out of order and with a changed row.
	replay := append([]Window(nil), ws...)
	rand.New(rand.NewPCG(1, 2)).Shuffle(len(replay), func(i, j int) { replay[i], replay[j] = replay[j], replay[i] })
	changed := window(-5, 4000)
	rep := run(t, Ingester{Store: s}, strings.NewReader(lines(replay)+line(changed)))
	check(t, "problems", rep.Problems, Tally{Duplicate: 31, Conflict: 1})
	check(t, "history", read(t, s, src, -31, 0), want)

	// Another source may have the same times.
	n, _ := add(t, s, other, changed)
	check(t, "other source", n, 1)
	check(t, "sources stay apart", read(t, s, src, -31, 0), want)
	check(t, "other totals", read(t, s, other, -31, 0).Totals()["records"].String(), "4000")
}

func TestOverlapIsReported(t *testing.T) {
	s, _, _ := newStore(t, week)
	second := window(-5, 9)
	second.End = second.End.Add(20 * time.Second) // a second collector under the same source
	add(t, s, src, append(series(-10, 0), second)...)
	r := read(t, s, src, -11, 0)
	check(t, "overlap", r.Overlap, 60*time.Second)
	check(t, "gaps", len(r.Gaps), 0)

	// Small clock corrections are neither a gap nor an overlap.
	s, _, _ = newStore(t, week)
	a, b, c := window(-3, 1), window(-2, 1), window(-1, 1)
	b.End = b.End.Add(300 * time.Millisecond)
	add(t, s, src, a, b, c)
	r = read(t, s, src, -4, -1)
	check(t, "drift", []any{len(r.Gaps), r.Overlap}, []any{0, time.Duration(0)})
}

func TestBadInput(t *testing.T) {
	s, _, path := newStore(t, week)
	const marker = "device-16.invalid"
	good := line(window(-1, 5))
	extra := strings.Replace(line(window(-2, 6)), "{", `{"name":"`+marker+`",`, 1)
	odd := window(-3, 5)
	odd.Counts[ipv6] = 6
	in := "\n" + marker + "\n[]\n" + strings.Repeat("x", 3*maxLine) + marker + "\n" + good + extra + line(odd) +
		line(window(-8*1440, 5)) + line(window(6, 5)) + strings.Replace(good, `"records":5,`, "", 1) +
		strings.TrimSpace(line(window(0, 5)))[:90]
	var logged bytes.Buffer
	rep, err := Ingester{Store: s, Source: src, Log: log.New(&logged, "", 0)}.Run(ctx, strings.NewReader(in))
	if err != nil {
		t.Fatal(err)
	}
	want := Tally{NotJSON: 1, NotObject: 1, TooLong: 1, Contradictory: 1, Expired: 1, Future: 1, MissingField: 1, Truncated: 1}
	check(t, "problems", rep.Problems, want)
	check(t, "stored", rep.Added, 3)
	st, _ := s.Status(ctx, src)
	check(t, "problems are kept for reports", st.Problems, want)
	b, _ := os.ReadFile(path)
	if bytes.Contains(b, []byte(marker)) || strings.Contains(logged.String(), marker) {
		t.Error("input was stored or logged")
	}
	if !strings.Contains(logged.String(), "line 2 not stored: not_json") {
		t.Errorf("no line number: %s", &logged)
	}

	// A complete last row without a newline is fine.
	rep = run(t, Ingester{Store: s}, strings.NewReader(strings.TrimSpace(line(window(-4, 5)))))
	check(t, "unterminated row", rep.Added, 1)
}

func TestExpiry(t *testing.T) {
	s, c, path := newStore(t, Policy{Retention: time.Hour, MaxWindows: 100})
	marked := window(-59, 1234567890123)
	add(t, s, src, append(series(-58, 0), marked)...)
	has := func() bool { b, _ := os.ReadFile(path); return bytes.Contains(b, []byte("1234567890123")) }
	c.add(59 * time.Second)
	check(t, "just before expiry", len(read(t, s, src, -60, 0).Windows), 60)
	c.add(time.Second)
	check(t, "at expiry, before deletion", len(read(t, s, src, -60, 0).Windows), 59)
	check(t, "still in the file", has(), true)
	n, err := s.Expire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	check(t, "deleted", n, int64(1))
	check(t, "bytes gone", has(), false)
	if j, err := os.ReadFile(path + "-journal"); err == nil && len(j) > 0 {
		t.Error("the journal keeps deleted data")
	}
	_, tally := add(t, s, src, marked)
	check(t, "replay after expiry", tally, Tally{Expired: 1})

	// Expiry also happens without new input.
	c.add(24 * time.Hour)
	r, w := io.Pipe()
	done := make(chan struct{})
	go func() { run(t, Ingester{Store: s, Clean: 5 * time.Millisecond}, r); close(done) }()
	left := 1
	for end := time.Now().Add(5 * time.Second); left > 0 && time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		s.db.QueryRow("SELECT (SELECT count(*) FROM windows) + (SELECT count(*) FROM problems)").Scan(&left)
	}
	w.Close()
	<-done
	check(t, "rows left", left, 0)
}

func TestShorterRetentionAppliesAtOnce(t *testing.T) {
	s, c, path := newStore(t, week)
	add(t, s, src, series(-300, 0)...)
	s2, err := create(path, Policy{Retention: time.Hour, MaxWindows: 100}, c.now)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	check(t, "through the first handle", len(read(t, s, src, -300, 0).Windows), 60)
	check(t, "in the file", rowsIn(t, s, "windows"), 60)
}

func rowsIn(t *testing.T, s *Store, table string) (n int) {
	t.Helper()
	if err := s.db.QueryRow("SELECT count(*) FROM " + table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// reopen closes the store and opens it with another policy.
func reopen(t *testing.T, s *Store, c *clock, path string, p Policy) *Store {
	t.Helper()
	s.Close()
	s, err := create(path, p, c.now)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestLongerRetentionRevivesNothing(t *testing.T) {
	short := Policy{Retention: time.Hour, MaxWindows: 100}
	old, kept := window(-59, 100), window(-58, 7)
	s, c, path := newStore(t, short)
	add(t, s, src, old, kept)
	c.add(time.Minute)
	check(t, "hidden", len(read(t, s, src, -60, 1).Windows), 1)
	check(t, "not deleted yet", rowsIn(t, s, "windows"), 2)

	s = reopen(t, s, c, path, week)
	after := func(when string) {
		t.Helper()
		r := read(t, s, src, -60, 1)
		check(t, when, []any{len(r.Windows), r.Totals()["records"].String(), gaps(r)[0]}, []any{1, "7", "expired -60..-59"})
		_, tally := add(t, s, src, old)
		check(t, when+", replay", tally, Tally{Expired: 1})
	}
	after("lengthened")
	if _, err := s.Expire(ctx); err != nil {
		t.Fatal(err)
	}
	after("after Expire")
	s = reopen(t, s, c, path, week)
	after("after a restart")

	// Shorter, then longer again before anything is deleted by a cleanup.
	s = reopen(t, reopen(t, s, c, path, short), c, path, week)
	after("shorter and longer")
	c.add(30 * time.Minute)
	check(t, "the longer retention holds for the rest", len(read(t, s, src, -60, 1).Windows), 1)
}

func TestTighterLimitAppliesToEverySource(t *testing.T) {
	s, c, path := newStore(t, week)
	add(t, s, src, series(-4, 0)...)
	add(t, s, other, series(-1, 0)...)
	s = reopen(t, s, c, path, Policy{Retention: week.Retention, MaxWindows: 2})
	r := read(t, s, src, -5, 0)
	check(t, "inactive source", []any{len(r.Windows), gaps(r)}, []any{2, []string{"missing -5..-2"}})
	st, _ := s.Status(ctx, src)
	check(t, "loss is on record", st.Problems, Tally{Evicted: 3})
	st, _ = s.Status(ctx, other)
	check(t, "source within the limit", []any{st.Windows, len(st.Problems)}, []any{2, 0})
}

func TestFailedPolicyChangeKeepsTheOldPolicy(t *testing.T) {
	s, c, path := newStore(t, week)
	add(t, s, src, series(-300, 0)...)
	s.db.Exec("CREATE TRIGGER broken BEFORE DELETE ON windows BEGIN SELECT RAISE(ABORT, 'broken'); END")
	if _, err := create(path, Policy{Retention: time.Hour, MaxWindows: 10}, c.now); err == nil {
		t.Fatal("the change was accepted")
	}
	check(t, "nothing changed", len(read(t, s, src, -301, 0).Windows), 301)
}

func TestProblemCountsExpireOnTime(t *testing.T) {
	s, c, _ := newStore(t, Policy{Retention: time.Hour, MaxWindows: 100})
	dropped := func() int { st, _ := s.Status(ctx, src); return st.Problems[Dropped] }
	add := func(n int) {
		if _, _, err := s.Add(ctx, src, nil, Tally{Dropped: n}); err != nil {
			t.Fatal(err)
		}
	}
	add(3)
	check(t, "at once", dropped(), 3)
	c.add(30 * time.Minute)
	add(2)
	c.add(30*time.Minute - time.Nanosecond)
	check(t, "just before the first expires", dropped(), 5)
	c.add(time.Nanosecond)
	check(t, "when the first expires", dropped(), 2)
	s.Expire(ctx)
	check(t, "rows left", rowsIn(t, s, "problems"), 1)
	c.add(30 * time.Minute)
	check(t, "when the second expires", dropped(), 0)

	// The next day changes nothing.
	c.add(11*time.Hour - time.Second) // 23:59:59
	add(1)
	c.add(2 * time.Second)
	check(t, "past midnight", dropped(), 1)
}

func TestClockSetBack(t *testing.T) {
	s, c, _ := newStore(t, Policy{Retention: time.Hour, MaxWindows: 100})
	add(t, s, src, window(0, 1))
	c.add(48 * time.Hour)
	s.Expire(ctx)
	c.add(-48 * time.Hour)
	if _, _, err := s.Add(ctx, src, []Window{window(0, 1)}, nil); err == nil || !strings.Contains(err.Error(), "clock") {
		t.Errorf("a replay after setting the clock back: %v", err)
	}
	c.add(48 * time.Hour)
	add(t, s, src, window(2880, 1))
}

// The scheduled cleanup with ingest stopped, on a simulated clock.
func TestUnattendedCleanup(t *testing.T) {
	const lead, interval = 6 * time.Hour, 15 * time.Minute
	s, c, path := newStore(t, Policy{Retention: 24 * time.Hour, MaxWindows: 5000})
	s.db.Exec("PRAGMA busy_timeout = 0")
	marked := window(-600, 1234567890123)
	add(t, s, src, append(series(-1080, 0), marked)...)
	if _, _, err := s.Add(ctx, other, nil, Tally{Dropped: 1}); err != nil {
		t.Fatal(err)
	}

	// Every tick is a new process, as with a timer. It returns whether anything missed its deadline.
	tick := func() (late bool, err error) {
		t.Helper()
		job, oerr := openAt(path, c.now)
		if oerr != nil {
			t.Fatal(oerr)
		}
		defer job.Close()
		job.db.Exec("PRAGMA busy_timeout = 0")
		_, err = job.Clean(ctx, lead)
		d, derr := job.Deadline(ctx)
		if derr != nil {
			t.Fatal(derr)
		}
		if err == nil && !d.IsZero() && d.Sub(c.now()) <= lead {
			t.Errorf("%v left after a cleanup", d.Sub(c.now()))
		}
		return !d.IsZero() && !c.now().Before(d), err
	}
	hours := func(n int, broken bool) (late bool) {
		t.Helper()
		for i := 0; i < n*4; i++ {
			l, err := tick()
			if (err != nil) != broken {
				t.Fatalf("broken=%v: %v", broken, err)
			}
			late = late || l
			c.add(interval)
		}
		return late
	}
	block := func() (release func()) {
		lock, err := openAt(path, c.now)
		if err != nil {
			t.Fatal(err)
		}
		tx, err := lock.db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		return func() { tx.Rollback(); lock.Close() }
	}

	check(t, "late while healthy", hours(4, false), false)
	r := read(t, s, src, -1081, 0)
	check(t, "deleted data reads as expired", gaps(r), []string{"expired -1081..-855"})

	release := block()
	check(t, "late within the lead", hours(5, true), false)
	release()
	check(t, "late after recovery", hours(1, false), false)

	release = block()
	check(t, "late when it fails for longer than the lead", hours(7, true), true)
	horizon := c.now().Add(-24 * time.Hour)
	for _, w := range read(t, s, src, -1081, 0).Windows {
		if !w.End.After(horizon) {
			t.Fatal("expired data is readable")
		}
	}
	release()
	check(t, "late after the second recovery", hours(8, false), false)
	check(t, "rows left", rowsIn(t, s, "windows")+rowsIn(t, s, "problems"), 0)
	if b, _ := os.ReadFile(path); bytes.Contains(b, []byte("1234567890123")) {
		t.Error("deleted bytes are still in the file")
	}
	_, tally := add(t, s, src, marked)
	check(t, "replay", tally, Tally{Expired: 1})

	for _, bad := range []time.Duration{-1, 12*time.Hour + 1} {
		if _, err := s.Clean(ctx, bad); err == nil {
			t.Errorf("accepted a lead of %v", bad)
		}
	}
}

func TestWindowLimit(t *testing.T) {
	s, _, _ := newStore(t, Policy{Retention: week.Retention, MaxWindows: 100})
	add(t, s, other, window(-250, 1))
	for i := 0; i < 3; i++ {
		_, tally := add(t, s, src, series(-300, 0)...)
		check(t, "evicted", tally[Evicted], []int{201, 201, 201}[i])
	}
	r := read(t, s, src, -301, 0)
	check(t, "newest are kept", []any{len(r.Windows), gaps(r)[0]}, []any{100, "missing -301..-100"})
	check(t, "other source untouched", len(read(t, s, other, -251, 0).Windows), 1)
}

// SQLite reports its page limit the same way as a full disk.
func TestFullDisk(t *testing.T) {
	s, _, _ := newStore(t, week)
	add(t, s, src, series(-2000, -1901)...)
	limit := func(n int) {
		if _, err := s.db.Exec(fmt.Sprintf("PRAGMA max_page_count = %d", n)); err != nil {
			t.Fatal(err)
		}
	}
	limit(1)
	if _, _, err := s.Add(ctx, src, series(-1900, -1000), nil); err == nil {
		t.Fatal("the disk is not full")
	}
	check(t, "a failed batch leaves nothing", len(read(t, s, src, -2001, 0).Windows), 100)

	r, w := io.Pipe()
	done := make(chan Report)
	go func() { done <- run(t, Ingester{Store: s, Pending: 200, Retry: 20 * time.Millisecond}, r) }()
	wrote := make(chan struct{})
	go func() { io.WriteString(w, lines(series(-1000, 0))); close(wrote) }()
	select {
	case <-wrote: // the reader keeps up although nothing can be stored
	case <-time.After(20 * time.Second):
		t.Fatal("a full disk blocks the input")
	}
	time.Sleep(100 * time.Millisecond)
	limit(1 << 20)
	time.Sleep(100 * time.Millisecond)
	w.Close()
	rep := <-done
	if rep.Problems[Dropped] == 0 || rep.Added+rep.Problems[Dropped] != 1001 {
		t.Errorf("stored %d, dropped %d of 1001", rep.Added, rep.Problems[Dropped])
	}
	res := read(t, s, src, -10, 0)
	check(t, "newest survive", []any{len(res.Windows), len(res.Gaps)}, []any{10, 0})
	st, _ := s.Status(ctx, src)
	check(t, "loss is on record", st.Problems[Dropped], rep.Problems[Dropped])

	limit(1)
	var log1 bytes.Buffer
	rep, err := Ingester{Store: s, Source: src, Log: log.New(&log1, "", 0)}.Run(ctx, strings.NewReader(lines(series(-5000, -4001))))
	if err == nil || rep.Unsaved == 0 {
		t.Errorf("unsaved windows are not reported: %+v %v", rep, err)
	}
}

func TestStopKeepsTheFinalWindow(t *testing.T) {
	s, _, _ := newStore(t, week)
	r, w := io.Pipe()
	c, cancel := context.WithCancel(ctx)
	done := make(chan Report)
	go func() {
		rep, err := Ingester{Store: s, Source: src, Log: quiet}.Run(c, r)
		if err != nil {
			t.Error(err)
		}
		done <- rep
	}()
	io.WriteString(w, line(window(-1, 3)))
	cancel()
	time.Sleep(50 * time.Millisecond)
	last := window(0, 2)
	last.Seconds = 23.400123456
	io.WriteString(w, line(last))
	w.Close()
	check(t, "stored", (<-done).Added, 2)

	// Input that never ends does not prevent a stop.
	r, _ = io.Pipe()
	c, cancel = context.WithCancel(ctx)
	cancel()
	start := time.Now()
	if _, err := (Ingester{Store: s, Source: src, Log: quiet, Grace: 10 * time.Millisecond}).Run(c, r); err != nil || time.Since(start) > 5*time.Second {
		t.Error("did not stop", err)
	}
}

func TestReadWhileWriting(t *testing.T) {
	s, c, path := newStore(t, week)
	reader, err := openAt(path, c.now)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := -400; i < 0; i += 10 {
			if _, _, err := s.Add(ctx, src, series(i, i+9), nil); err != nil {
				t.Error(err)
			}
		}
	}()
	for i := 0; i < 40; i++ {
		if n := len(read(t, reader, src, -401, 0).Windows); n%10 != 0 {
			t.Errorf("saw part of a batch: %d", n)
		}
	}
	wg.Wait()
	check(t, "all", len(read(t, reader, src, -401, 0).Windows), 400)
}

func TestRefusals(t *testing.T) {
	dir := t.TempDir()
	for _, p := range []Policy{{}, {Retention: time.Hour}, {MaxWindows: 5}, {Retention: MaxRetention + 1, MaxWindows: 5}, {Retention: time.Minute, MaxWindows: 5}} {
		if _, err := Create(filepath.Join(dir, "x"), p); err == nil {
			t.Errorf("accepted %+v", p)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "x")); !errors.Is(err, os.ErrNotExist) {
		t.Error("a refused policy left a file")
	}
	if _, err := Open(filepath.Join(dir, "x")); err == nil || strings.Contains(err.Error(), dir) {
		t.Errorf("missing file: %v", err)
	}
	text := filepath.Join(dir, "text")
	os.WriteFile(text, []byte(strings.Repeat("not a database ", 100)), 0o600)
	if _, err := Create(text, week); err == nil {
		t.Error("overwrote another file")
	}
	s, _, path := newStore(t, week)
	s.db.Exec("PRAGMA user_version = 99")
	if _, err := Create(path, week); err == nil {
		t.Error("opened a newer history")
	}
	if runtime.GOOS != "windows" {
		odd := filepath.Join(dir, "what?#%3f.db")
		if s, err := Create(odd, week); err != nil {
			t.Error(err)
		} else {
			s.Close()
			if _, err := os.Stat(odd); err != nil {
				t.Error("the history went to another file")
			}
		}
		s, _, path := newStore(t, week)
		info, _ := os.Stat(path)
		check(t, "mode", info.Mode().Perm(), os.FileMode(0o600))
		s.Close()
		os.Chmod(path, 0o644)
		if _, err := Open(path); err == nil {
			t.Error("opened a file others can read")
		}
	}
	for _, id := range []string{"", "gateway.example", "192.0.2.1", strings.ToUpper("abcdefabcdefabcdefabcdefabcdefab"), src + "\n"} {
		if CheckSource(id) == nil {
			t.Errorf("accepted source %q", id)
		}
	}
	if _, err := s.Read(ctx, src, noon, noon.Add(-1)); err == nil {
		t.Error("accepted a reversed range")
	}
}

func TestTotalsPastUint64(t *testing.T) {
	s, _, _ := newStore(t, week)
	a, b := window(-1, 1), window(0, 1)
	a.Counts[octets], b.Counts[octets] = math.MaxUint64, math.MaxUint64
	add(t, s, src, a, b)
	check(t, "octets", read(t, s, src, -2, 0).Totals()["octets"].String(), "36893488147419103230")
}
