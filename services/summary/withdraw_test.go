package summary

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func at(minutes int) time.Time { return noon.Add(time.Duration(minutes) * time.Minute) }

// withdrawAt does what Withdraw does, with the simulated clock.
func withdrawAt(c *clock, path string, until time.Time) (time.Time, int64, error) {
	s, err := openExisting(path, c.now)
	if err != nil {
		return time.Time{}, 0, err
	}
	defer s.Close()
	return s.withdraw(ctx, until)
}

func withdrawn(t *testing.T, c *clock, path string, until, mark time.Time, deleted int64) {
	t.Helper()
	m, n, err := withdrawAt(c, path, until)
	if err != nil {
		t.Fatal(err)
	}
	check(t, "mark and deleted windows", []any{m, n}, []any{mark, deleted})
}

// ends lists the end of every stored window in minutes after noon, also of those that reads hide.
func ends(t *testing.T, path string, now func() time.Time) (out []float64) {
	t.Helper()
	s, err := openAt(path, now)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	rows, err := s.db.Query("SELECT end_ns FROM windows ORDER BY end_ns, source")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var n int64
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		out = append(out, time.Unix(0, n).Sub(noon).Minutes())
	}
	return out
}

func content(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func copied(t *testing.T, path string) string {
	t.Helper()
	to := filepath.Join(t.TempDir(), "copy.db")
	if err := os.WriteFile(to, content(t, path), 0o600); err != nil {
		t.Fatal(err)
	}
	return to
}

// unchanged runs a call that must fail, and checks that the file is the same byte for byte.
func unchanged(t *testing.T, what, path, want string, call func() error) {
	t.Helper()
	before := content(t, path)
	if err := call(); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("%s: %v, want %q", what, err, want)
	}
	if !bytes.Equal(before, content(t, path)) {
		t.Errorf("%s: the file changed", what)
	}
}

// The copy was made under 24 hours. Since then the original went to one hour and back to 24.
// It withdrew what was older than an hour then, and kept a window that is 90 minutes old now.
func TestWithdrawRestoredCopy(t *testing.T) {
	day := Policy{Retention: 24 * time.Hour, MaxWindows: 100}
	s, c, path := newStore(t, day)
	gone, edge, kept := window(-61, 100), window(-60, 7), window(-59, 30)
	add(t, s, src, gone, edge, kept)
	add(t, s, other, gone)
	restored := copied(t, path)

	s = reopen(t, s, c, path, Policy{Retention: time.Hour, MaxWindows: 100})
	s = reopen(t, s, c, path, day)
	late := window(31, 5)
	c.add(31 * time.Minute)
	original := read(t, s, src, -120, 31)
	s.Close()

	check(t, "before, the copy still has all", ends(t, restored, c.now), []float64{-61, -61, -60, -59})
	withdrawn(t, c, restored, at(-60), at(-60), 3)
	check(t, "afterwards", ends(t, restored, c.now), []float64{-59})

	// Every later start, with the same or a longer retention, and a replay of everything.
	for _, p := range []Policy{day, week} {
		r, err := create(restored, p, c.now)
		if err != nil {
			t.Fatal(err)
		}
		check(t, "same as the original", read(t, r, src, -120, 31), original)
		_, tally := add(t, r, src, gone, edge, kept)
		check(t, "replay", tally, Tally{Expired: 2, Duplicate: 1})
		_, tally = add(t, r, other, gone)
		check(t, "replay of the other source", tally, Tally{Expired: 1})
		check(t, "stored", ends(t, restored, c.now), []float64{-59})
		r.Close()
	}
	r, err := create(restored, day, c.now)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if n, _ := add(t, r, src, late); n != 1 {
		t.Error("a new window was refused")
	}
}

// Three days applied for weeks and were then extended. The time is that of the extension minus
// three days, although the limit itself is much older than the copy.
func TestWithdrawLongHeldLimit(t *testing.T) {
	const days = 24 * 60
	month := Policy{Retention: MaxRetention, MaxWindows: 100}
	s, c, path := newStore(t, month)
	add(t, s, src, window(-4*days, 1), window(-3*days-1, 2), window(-3*days, 3), window(-3*days+1, 4), window(-1, 5))
	s.Close()
	c.add(2 * 24 * time.Hour) // the extension was at noon, two days ago
	withdrawn(t, c, path, at(-3*days), at(-3*days), 3)
	check(t, "stored", ends(t, path, c.now), []float64{-3*days + 1, -1})
}

func TestWithdrawOnlyMovesForward(t *testing.T) {
	s, c, path := newStore(t, week)
	add(t, s, src, series(-10, 0)...)
	s.Close()
	withdrawn(t, c, path, at(-5), at(-5), 6)
	before := content(t, path)
	for _, until := range []time.Time{at(-5), at(-6), at(-5).Add(-1), at(-60 * 24 * 365), {}, time.Date(1500, 1, 1, 0, 0, 0, 0, time.UTC)} {
		withdrawn(t, c, path, until, at(-5), 0)
		if !bytes.Equal(before, content(t, path)) {
			t.Errorf("%v: the file changed", until)
		}
	}
	// The smallest step, then the same time in another zone.
	withdrawn(t, c, path, at(-4).Add(-1), at(-4).Add(-1), 0)
	withdrawn(t, c, path, at(-4).In(time.FixedZone("", 3600)), at(-4), 1)
	// Up to now is allowed.
	withdrawn(t, c, path, noon, noon, 4)

	// The ordinary expiry may be past the mark. It still applies.
	s, c, path = newStore(t, Policy{Retention: time.Hour, MaxWindows: 100})
	add(t, s, src, window(-50, 1), window(-10, 1))
	c.add(30 * time.Minute)
	s.Close()
	withdrawn(t, c, path, at(-55), at(-55), 0)
	s, err := openAt(path, c.now)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	check(t, "hidden by its age", len(read(t, s, src, -60, 1).Windows), 1)
	check(t, "retention", s.policy, Policy{Retention: time.Hour, MaxWindows: 100})
}

func TestWithdrawProblemCounts(t *testing.T) {
	s, c, path := newStore(t, week)
	s.Add(ctx, src, nil, Tally{NotJSON: 2})
	c.add(time.Minute)
	s.Add(ctx, src, nil, Tally{NotJSON: 3})
	s.Close()
	withdrawn(t, c, path, noon, noon, 0)
	s, err := openAt(path, c.now)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	check(t, "rows", rowsIn(t, s, "problems"), 1)
}

func TestWithdrawOverwrites(t *testing.T) {
	s, c, path := newStore(t, week)
	w := window(-5, 1)
	w.Counts[octets] = 8765432109876543
	add(t, s, src, w, window(0, 1))
	s.Close()
	secret := []byte("8765432109876543")
	if !bytes.Contains(content(t, path), secret) {
		t.Fatal("the control does not find the value")
	}
	withdrawn(t, c, path, at(-5), at(-5), 1)
	files, _ := filepath.Glob(filepath.Join(filepath.Dir(path), "*"))
	for _, f := range files {
		if bytes.Contains(content(t, f), secret) {
			t.Errorf("%s still holds it", filepath.Base(f))
		}
	}
}

func TestWithdrawRefusals(t *testing.T) {
	s, c, path := newStore(t, week)
	add(t, s, src, series(-10, 0)...)
	s.Close()
	try := func(until time.Time) func() error {
		return func() error { _, _, err := withdrawAt(c, path, until); return err }
	}
	unchanged(t, "future", path, "future", try(noon.Add(1)))

	// The stored mark is ahead of a clock that was set back.
	withdrawn(t, c, path, at(-5), at(-5), 6)
	c.add(-time.Hour)
	unchanged(t, "clock set back", path, "correct the clock", try(at(-70)))
	c.add(time.Hour)

	dir := t.TempDir()
	missing := filepath.Join(dir, "missing.db")
	if _, _, err := Withdraw(ctx, missing, noon); err == nil || strings.Contains(err.Error(), dir) {
		t.Errorf("missing file: %v", err)
	}
	// A file that disappears after the first check is not created either.
	gone := filepath.Join(dir, "gone.db")
	if err := os.WriteFile(gone, content(t, path), 0o600); err != nil {
		t.Fatal(err)
	}
	g, err := openExisting(gone, c.now)
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	if err := os.Remove(gone); err != nil {
		t.Fatal(err)
	}
	if _, _, err := g.withdraw(ctx, at(-1)); err == nil {
		t.Error("a file that disappeared was accepted")
	}
	if list, _ := os.ReadDir(dir); len(list) > 0 {
		t.Errorf("created %v", list)
	}

	for name, data := range map[string]string{"empty": "", "text": strings.Repeat("not a history ", 100)} {
		bad := filepath.Join(t.TempDir(), name)
		if err := os.WriteFile(bad, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
		unchanged(t, name, bad, "", func() error { _, _, err := Withdraw(ctx, bad, noon); return err })
	}
}

// A failure at any step leaves the mark and every window as they were.
func TestWithdrawFailsWhole(t *testing.T) {
	setup := func(t *testing.T) (*Store, *clock, string) {
		s, c, path := newStore(t, week)
		add(t, s, src, series(-10, 0)...)
		return s, c, path
	}
	all := []float64{-10, -9, -8, -7, -6, -5, -4, -3, -2, -1, 0}
	same := func(t *testing.T, c *clock, path string, floor time.Time) {
		t.Helper()
		s, err := openAt(path, c.now)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		check(t, "mark", s.floor, floor)
		check(t, "windows", ends(t, path, c.now), all)
	}
	start := noon.Add(-week.Retention)

	t.Run("delete fails", func(t *testing.T) {
		s, c, path := setup(t)
		if _, err := s.db.Exec("CREATE TRIGGER broken BEFORE DELETE ON windows WHEN old.end_ns > 0 BEGIN SELECT RAISE(ABORT, 'broken'); END"); err != nil {
			t.Fatal(err)
		}
		s.Close()
		if _, _, err := withdrawAt(c, path, at(-5)); err == nil || !strings.Contains(err.Error(), "broken") {
			t.Errorf("%v, want the trigger's error", err)
		}
		same(t, c, path, start)
	})
	t.Run("canceled", func(t *testing.T) {
		s, c, path := setup(t)
		s.Close()
		w, err := openExisting(path, c.now)
		if err != nil {
			t.Fatal(err)
		}
		defer w.Close()
		stopped, cancel := context.WithCancel(ctx)
		cancel()
		if _, _, err := w.withdraw(stopped, at(-5)); err == nil {
			t.Error("accepted")
		}
		same(t, c, path, start)
	})
	// A writer blocks the start, a reader the commit. Both end, and a later try works.
	for name, begin := range map[string]string{"writer": "BEGIN IMMEDIATE", "writer committing": "BEGIN EXCLUSIVE", "reader": "BEGIN"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, c, path := setup(t)
			for _, q := range []string{begin, "SELECT count(*) FROM windows"} {
				if _, err := s.db.Exec(q); err != nil {
					t.Fatal(err)
				}
			}
			began := time.Now()
			_, _, err := withdrawAt(c, path, at(-5))
			if took := time.Since(began); err == nil || !strings.Contains(err.Error(), "locked") || took < 4*time.Second || took > 12*time.Second {
				t.Errorf("%v after %v", err, took)
			}
			s.db.Exec("ROLLBACK")
			same(t, c, path, start)
			withdrawn(t, c, path, at(-5), at(-5), 6)
		})
	}
}

// SQLite reports success for a statement that a trigger ignores. Only what is stored counts.
func TestWithdrawChecksTheResult(t *testing.T) {
	ignore := func(when string) string {
		return "CREATE TRIGGER planted BEFORE " + when + " BEGIN SELECT RAISE(IGNORE); END"
	}
	const left, lost = "still holds data", "did not take effect"
	type test struct {
		sql, want string
		until     time.Time
	}
	insert := func(end int) string {
		return fmt.Sprintf("INSERT INTO windows SELECT source, %d, %d, seconds, counts FROM windows LIMIT 1", at(end).UnixNano(), at(end-1).UnixNano())
	}
	count := func(minute int) string {
		return fmt.Sprintf("INSERT INTO problems VALUES ('%s', %d, 'not_json', 1)", src, at(minute).UnixNano())
	}
	// Every copy is at -20 and holds windows at -10 and 0, and problem counts at -10 and 0.
	for name, c := range map[string]test{
		"mark ignored":                      {ignore("UPDATE ON policy"), lost, at(-5)},
		"window deletion ignored":           {ignore("DELETE ON windows"), left, at(-5)},
		"problem deletion ignored":          {ignore("DELETE ON problems"), left, at(-5)},
		"only the edge window ignored":      {ignore("DELETE ON windows WHEN old.end_ns = " + fmt.Sprint(at(-10).UnixNano())), left, at(-10)},
		"only the edge problem ignored":     {ignore("DELETE ON problems WHEN old.minute_ns = " + fmt.Sprint(at(-10).UnixNano())), left, at(-10)},
		"mark changed again":                {"CREATE TRIGGER planted AFTER DELETE ON windows BEGIN UPDATE policy SET floor_ns = floor_ns - 1; END", lost, at(-5)},
		"retention changed":                 {"CREATE TRIGGER planted AFTER DELETE ON windows BEGIN UPDATE policy SET retention_ns = retention_ns + 1; END", lost, at(-5)},
		"old window, equal time":            {insert(-25), left, at(-20)},
		"old window, earlier time":          {insert(-25), left, at(-30)},
		"old window, time before its end":   {insert(-20), left, at(-60)},
		"old problem, equal time":           {count(-25), left, at(-20)},
		"old problem, earlier time":         {count(-20), left, at(-30)},
		"control, later time":               {"SELECT 1", "", at(-5)},
		"control, equal time":               {"SELECT 1", "", at(-20)},
		"control, earlier time":             {"SELECT 1", "", at(-30)},
		"control, data just after":          {insert(-19) + ";" + count(-19), "", at(-20)},
		"old data, deleted by later time":   {insert(-25) + ";" + count(-25), "", at(-5)},
		"old data, and deletion ignored":    {insert(-25) + ";" + ignore("DELETE ON windows"), left, at(-5)},
		"old problem, and deletion ignored": {count(-25) + ";" + ignore("DELETE ON problems"), left, at(-5)},
	} {
		t.Run(name, func(t *testing.T) {
			s, clk, path := newStore(t, week)
			add(t, s, src, window(-10, 1), window(0, 2))
			s.Close()
			withdrawn(t, clk, path, at(-20), at(-20), 0)
			s, err := openAt(path, clk.now)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.db.Exec(count(-10) + ";" + count(0) + ";" + c.sql); err != nil {
				t.Fatal(err)
			}
			s.Close()
			if c.want != "" {
				var mark time.Time
				var n int64
				unchanged(t, name, path, c.want, func() (err error) { mark, n, err = withdrawAt(clk, path, c.until); return err })
				check(t, "reported", []any{mark, n}, []any{time.Time{}, int64(0)})
				return
			}
			for range 2 { // and a retry
				mark, _, err := withdrawAt(clk, path, c.until)
				if err != nil {
					t.Fatal(err)
				}
				check(t, "mark", mark, later(c.until, at(-20)))
			}
			s, err = openAt(path, clk.now)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			check(t, "stored mark", s.floor, later(c.until, at(-20)))
			check(t, "retention", s.policy, week)
			r := ends(t, path, clk.now)
			check(t, "the last window stays", r[len(r)-1], 0.0)
			if n := rowsIn(t, s, "problems"); n < 1 {
				t.Error("the last problem count is gone")
			}
		})
	}
}

// A writer that was already open obeys the new mark, because it reads it in every transaction.
func TestWithdrawBindsOpenWriter(t *testing.T) {
	s, c, path := newStore(t, week)
	old := series(-10, 0)
	add(t, s, src, old...)
	withdrawn(t, c, path, at(-5), at(-5), 6)
	_, tally := add(t, s, src, old...)
	check(t, "replay", tally, Tally{Expired: 6, Duplicate: 5})
	if r := read(t, s, src, -11, 0); !reflect.DeepEqual(gaps(r), []string{"expired -11..-5"}) {
		t.Errorf("gaps: %v", gaps(r))
	}
}
