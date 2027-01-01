package alerts

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/StealthCat/FlowWatch/api/auth"
	inbox "github.com/StealthCat/FlowWatch/features/alerts"
	"github.com/StealthCat/FlowWatch/services/alerts"
	"github.com/StealthCat/FlowWatch/services/summary"
)

const rulesText = `{"version":1,"rules":[
 {"id":"000000000000000000000000000000a1","source_id":"00000000000000000000000000000001","kind":"decode","threshold":0.2,"hold_seconds":0,"severity":"warning","enabled":true},
 {"id":"000000000000000000000000000000b1","source_id":"00000000000000000000000000000001","kind":"stall","threshold":180,"hold_seconds":0,"severity":"critical","enabled":true}]}`

// feedLab runs the unit on a real history file and a real state file. Only the clock is simulated.
type feedLab struct {
	t     *testing.T
	opts  Options
	store *summary.Store
	base  time.Time
	now   time.Time
	unit  *Unit

	pass   string
	cookie *http.Cookie
}

func newFeed(t *testing.T) *feedLab {
	t.Helper()
	dir := t.TempDir()
	must(t, os.Chmod(dir, 0o700))
	l := &feedLab{t: t, base: time.Now().UTC().Truncate(time.Minute).Add(-4 * time.Hour)}
	l.now = l.base
	l.opts = Options{History: filepath.Join(dir, "history.db"), Source: id(1), Retention: 24 * time.Hour, Timeout: 5 * time.Second,
		Rules: filepath.Join(dir, "rules.json"), State: filepath.Join(dir, "alerts.json"), Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	var err error
	accounts := auth.OpenAccounts(filepath.Join(dir, "accounts.json"))
	l.pass = rand.Text()
	_, err = accounts.Bootstrap("operator", l.pass)
	must(t, err)
	l.opts.Auth, err = auth.New(auth.Config{Accounts: accounts, Origin: "https://alerts.invalid", Log: l.opts.Log})
	must(t, err)
	l.store, err = summary.Create(l.opts.History, summary.Policy{Retention: 24 * time.Hour, MaxWindows: 1000})
	must(t, err)
	t.Cleanup(func() { l.store.Close() })
	must(t, os.WriteFile(l.opts.Rules, []byte(rulesText), 0o600))
	must(t, Create(l.opts.State))
	l.start()
	t.Cleanup(func() { l.unit.Close() })
	return l
}

func (l *feedLab) start() {
	l.t.Helper()
	u, err := open(l.opts, func() time.Time { return l.now })
	must(l.t, err)
	l.unit = u
}

// seen is what a signed-in account gets from the assembled routes.
func (l *feedLab) seen() string {
	l.t.Helper()
	mux := http.NewServeMux()
	l.opts.Auth.Register(mux)
	l.unit.Register(mux)
	h := l.opts.Auth.Protect(mux)
	send := func(method, path, body string, c *http.Cookie) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "https://alerts.invalid"+path, strings.NewReader(body))
		r.Header.Set("Origin", "https://alerts.invalid")
		r.Header.Set("Content-Type", "application/json")
		if c != nil {
			r.AddCookie(c)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	if l.cookie == nil {
		w := send("POST", "/api/session", `{"name":"operator","password":"`+l.pass+`"}`, nil)
		if w.Code != 200 {
			l.t.Fatal(w.Code, w.Body)
		}
		l.cookie = w.Result().Cookies()[0]
	}
	w := send("GET", "/api/alerts", "", l.cookie)
	if w.Code != 200 {
		l.t.Fatal(w.Code, w.Body)
	}
	return w.Body.String()
}

func (l *feedLab) restart() { l.t.Helper(); l.unit.Close(); l.start() }

// add stores one window for each of these minutes after the start.
func (l *feedLab) add(from, to int, invalid uint64) {
	l.t.Helper()
	var ws []summary.Window
	for m := from; m <= to; m++ {
		w := summary.Window{End: l.base.Add(time.Duration(m) * time.Minute), Seconds: 60}
		for n, name := range summary.Fields {
			w.Counts[n] = map[string]uint64{"datagrams": 100, "invalid": invalid, "records": 500}[name]
		}
		ws = append(ws, w)
	}
	n, _, err := l.store.Add(context.Background(), id(1), ws, nil)
	must(l.t, err)
	if n != len(ws) {
		l.t.Fatal("windows were not stored")
	}
}

// at moves the clock to a minute and evaluates everything that is due.
func (l *feedLab) at(minute int) {
	l.now = l.base.Add(time.Duration(minute)*time.Minute + time.Second)
	for l.unit.step(context.Background()) {
	}
}

type savedView struct {
	Through time.Time
	Rules   []struct {
		Kind      alerts.Kind
		Incidents []struct {
			ID    string
			Phase alerts.Phase
			Steps []struct{ At time.Time }
		}
	}
}

// saved reads the file itself, so it sees what a new process would.
func (l *feedLab) saved() (v savedView) {
	l.t.Helper()
	b, err := os.ReadFile(l.opts.State)
	must(l.t, err)
	must(l.t, json.Unmarshal(b, &v))
	return
}

func TestFeedAcrossRestarts(t *testing.T) {
	l := newFeed(t)
	l.at(1)
	for m := 1; m <= 6; m++ {
		invalid := uint64(0)
		if m >= 5 {
			invalid = 50
		}
		l.add(m, m, invalid)
		l.at(m + 1)
	}
	v := l.saved()
	if !v.Through.Equal(l.base.Add(6*time.Minute)) || len(v.Rules[0].Incidents) != 1 || v.Rules[0].Incidents[0].Phase != alerts.Active {
		t.Fatalf("%+v", v)
	}
	first := v.Rules[0].Incidents[0].ID

	// Down from minute 7 to 30. The alert recovered at 20, and no window was missing.
	l.add(7, 19, 50)
	l.add(20, 29, 0)
	l.now = l.base.Add(30 * time.Minute)
	l.restart()
	l.at(30)
	v = l.saved()
	if i := v.Rules[0].Incidents; len(i) != 1 || i[0].ID != first || i[0].Phase != alerts.Resolved || !i[0].Steps[len(i[0].Steps)-1].At.Equal(l.base.Add(20*time.Minute)) || len(v.Rules[1].Incidents) != 0 {
		t.Fatalf("%+v", v)
	}
	state, err := os.ReadFile(l.opts.State)
	must(t, err)
	l.restart()
	l.at(30)
	if again, _ := os.ReadFile(l.opts.State); !bytes.Equal(again, state) {
		t.Fatal("the same position was evaluated twice")
	}

	// Silence opens the stall rule once it is longer than the delay and the limit, and one window ends it.
	l.at(32)
	if v = l.saved(); len(v.Rules[1].Incidents) != 0 {
		t.Fatalf("too early: %+v", v)
	}
	l.at(40)
	if v = l.saved(); len(v.Rules[1].Incidents) != 1 || v.Rules[1].Incidents[0].Phase != alerts.Active || len(v.Rules[0].Incidents) != 1 {
		t.Fatalf("%+v", v)
	}
	l.add(41, 41, 0)
	l.at(42)
	if v = l.saved(); v.Rules[1].Incidents[0].Phase != alerts.Resolved {
		t.Fatalf("%+v", v)
	}
}

// Downtime longer than the retention leaves a stretch that nobody can judge.
func TestFeedSkipsExpiredHistory(t *testing.T) {
	l := newFeed(t)
	l.opts.Retention = time.Hour
	l.restart()
	l.at(1)
	l.add(1, 3, 0)
	l.at(4)
	l.add(36, 95, 0) // nothing was stored for 33 minutes, but that is out of reach now
	l.now = l.base.Add(96 * time.Minute)
	l.restart()
	l.at(96)
	if v := l.saved(); !v.Through.Equal(l.base.Add(95*time.Minute)) || len(v.Rules[1].Incidents) != 0 {
		t.Fatalf("%+v", v)
	}
}

func TestFeedWithoutHistory(t *testing.T) {
	l := newFeed(t)
	l.at(1)
	l.add(1, 1, 0)
	l.at(2)
	before := l.saved().Through
	l.unit.store.Close()
	l.at(20)
	if v := l.saved(); !v.Through.Equal(before) || len(v.Rules[1].Incidents) != 0 {
		t.Fatal("an unreadable history was taken for silence")
	}
	l.restart()
	l.at(20)
	if v := l.saved(); len(v.Rules[1].Incidents) != 1 {
		t.Fatal("no stall after the history came back")
	}
}

func TestRunStops(t *testing.T) {
	l := newFeed(t)
	l.now = l.base.Add(5 * time.Minute)
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { l.unit.Run(ctx); close(done) }()
	for range 200 {
		if !l.saved().Through.IsZero() {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	stop()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("still running")
	}
	if l.saved().Through.IsZero() {
		t.Fatal("nothing was evaluated")
	}
}

// One read at a time. Waiting previews are few, and the feed is never refused.
func TestHistoryReadsAreBounded(t *testing.T) {
	l := newFeed(t)
	l.unit.slot <- struct{}{} // a read that hangs
	ctx, cancel := context.WithCancel(context.Background())
	got := make(chan error, waiting)
	for range waiting {
		go func() { _, err := l.unit.preview(ctx, id(1), l.base, l.now.Add(time.Minute)); got <- err }()
	}
	for n := 0; len(l.unit.queue) < waiting; n++ {
		if n == 2000 {
			t.Fatal("previews do not queue")
		}
		time.Sleep(time.Millisecond)
	}
	if _, err := l.unit.preview(ctx, id(1), l.base, l.now.Add(time.Minute)); err != inbox.ErrBusy {
		t.Fatal(err)
	}
	cancel()
	for range waiting {
		if err := <-got; !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	}
	<-l.unit.slot
	if _, err := l.unit.preview(context.Background(), id(1), l.base, l.now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
}

func TestStateFile(t *testing.T) {
	want := func(err error, reason string) {
		t.Helper()
		if err != inbox.StateError(reason) {
			t.Fatalf("%v, want %s", err, reason)
		}
	}
	dir := t.TempDir()
	must(t, os.Chmod(dir, 0o700))
	path := filepath.Join(dir, "alerts.json")
	f, err := claim(path)
	must(t, err)
	_, err = f.read()
	want(err, inbox.StateMissing)
	if _, err := os.Lstat(path); err == nil {
		t.Fatal("reading created a state")
	}
	want(Create(path), inbox.StateInUse) // another process owns it
	f.close()
	must(t, Create(path))
	if Create(path) == nil {
		t.Fatal("replaced a state")
	}
	must(t, os.WriteFile(path+".staging", []byte("left behind"), 0o600))
	f, err = claim(path)
	must(t, err)
	defer f.close()
	if err := f.save([]byte("blind")); err != inbox.StateError(inbox.StateReplaced) {
		t.Fatal("wrote over a file that was never read:", err)
	}
	_, err = f.read()
	must(t, err)
	must(t, f.save([]byte("second")))
	if b, err := f.read(); err != nil || string(b) != "second" {
		t.Fatal(string(b), err)
	}
	list, _ := os.ReadDir(dir)
	var names []string
	for _, x := range list {
		names = append(names, x.Name())
	}
	if strings.Join(names, " ") != "alerts.json alerts.json.lock" {
		t.Fatal(names)
	}
	_, err = claim(filepath.Join(dir, "none", "alerts.json"))
	want(err, inbox.StateMissing)
	if runtime.GOOS == "windows" {
		return
	}
	if info, _ := os.Stat(path); info.Mode().Perm() != 0o600 {
		t.Fatal(info.Mode())
	}
	must(t, os.Chmod(path, 0o640))
	_, err = f.read()
	want(err, inbox.StateUnsafe)
	must(t, os.Rename(path, path+".real"))
	must(t, os.Chmod(path+".real", 0o600))
	must(t, os.Symlink(path+".real", path))
	_, err = f.read()
	want(err, inbox.StateUnsafe)
	open := filepath.Join(dir, "open")
	must(t, os.Mkdir(open, 0o700))
	must(t, os.Chmod(open, 0o770))
	want(Create(filepath.Join(open, "alerts.json")), inbox.StateUnsafe)
	must(t, os.Symlink(dir, filepath.Join(dir, "link")))
	_, err = claim(filepath.Join(dir, "link", "x.json"))
	want(err, inbox.StateUnsafe)
}

// The API starts with a state it cannot use, evaluates nothing and leaves the file alone.
func TestUnusableStateSuspends(t *testing.T) {
	l := newFeed(t)
	l.add(1, 3, 50)
	for reason, spoil := range map[string]func(){
		inbox.StateMissing: func() { must(t, os.Remove(l.opts.State)) },
		inbox.StateDamaged: func() { must(t, os.WriteFile(l.opts.State, []byte(`{"Version":1,"Thr`), 0o600)) },
	} {
		l.unit.Close()
		spoil()
		before, _ := os.ReadFile(l.opts.State)
		var log bytes.Buffer
		l.opts.Log = slog.New(slog.NewTextHandler(&log, nil))
		l.start()
		l.unit.Run(context.Background()) // returns at once
		l.at(5)
		after, _ := os.ReadFile(l.opts.State)
		if !bytes.Equal(before, after) || l.unit.file != nil || !strings.Contains(log.String(), "reason="+reason) || strings.Contains(log.String(), l.opts.State) {
			t.Fatal(reason, log.String())
		}
		if through, _ := l.unit.inbox.Position(); !through.IsZero() {
			t.Fatal("evaluated")
		}
	}
}

func TestRulesFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rules.json")
	for name, text := range map[string]string{
		"empty": "", "no rules": `{"version":1,"rules":[]}`, "version": strings.Replace(rulesText, `"version":1`, `"version":2`, 1),
		"unknown field": strings.Replace(rulesText, `"kind"`, `"notify":true,"kind"`, 1), "other source": strings.Replace(rulesText, "0001\"", "0002\"", 1),
		"trailing": rulesText + "{}", "hold": strings.Replace(rulesText, `"hold_seconds":0`, `"hold_seconds":-1`, 1), "large": rulesText + strings.Repeat(" ", 64<<10),
	} {
		must(t, os.WriteFile(path, []byte(text), 0o600))
		if _, err := readRules(path, id(1), time.Now()); err != errRules {
			t.Error(name, err)
		}
	}
	must(t, os.WriteFile(path, []byte(rulesText), 0o600))
	got, err := readRules(path, id(1), time.Now())
	if err != nil || len(got) != 2 || got[1].Threshold != 180 || got[1].Severity != "critical" {
		t.Fatal(got, err)
	}
	if _, err := readRules(filepath.Dir(path), id(1), time.Now()); err != errRules {
		t.Fatal(err)
	}
}

// Files with similar names belong to someone else, through creation, saves and restarts.
func TestLookalikeFilesSurvive(t *testing.T) {
	l := newFeed(t)
	dir := filepath.Dir(l.opts.State)
	l.unit.Close()
	must(t, os.Remove(l.opts.State))
	names := []string{".alerts.json-tmp-backup", ".alerts.json-tmp-1", "alerts.json.staging.bak", "alerts.json.staging-1", "alerts.json.bak", "alerts.json.lock.old"}
	for _, n := range names {
		must(t, os.WriteFile(filepath.Join(dir, n), []byte(n), 0o600))
	}
	must(t, Create(l.opts.State))
	l.start()
	l.at(2)
	must(t, os.WriteFile(l.opts.State+".staging", []byte("half"), 0o600)) // a crash during a save
	l.restart()
	l.at(4)
	if !l.saved().Through.Equal(l.base.Add(3 * time.Minute)) {
		t.Fatal("not evaluated")
	}
	for _, n := range names {
		if b, err := os.ReadFile(filepath.Join(dir, n)); err != nil || string(b) != n {
			t.Error(n, err)
		}
	}
	if _, err := os.Lstat(l.opts.State + ".staging"); err == nil {
		t.Error("the partial copy is still there")
	}
}

// Something else in the reserved place is not ours to remove.
func TestForeignStaging(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("links and access rights are checked on Unix only")
	}
	l := newFeed(t)
	l.unit.Close()
	must(t, os.Symlink(l.opts.Rules, l.opts.State+".staging"))
	if _, err := claim(l.opts.State); err != inbox.StateError(inbox.StateUnsafe) {
		t.Fatal(err)
	}
	if _, err := os.Lstat(l.opts.State + ".staging"); err != nil {
		t.Fatal(err)
	}
	must(t, os.Remove(l.opts.State+".staging"))
	l.start() // the failed claim gave the lock back
	if l.unit.inbox.Halted() != "" || l.unit.file == nil {
		t.Fatal("still suspended")
	}
}

// Whatever happens to the file while it is in use, it is neither made again nor written over.
func TestStateLostWhileRunning(t *testing.T) {
	write := func(t *testing.T, path, text string) { t.Helper(); must(t, os.WriteFile(path, []byte(text), 0o600)) }
	for name, c := range map[string]struct {
		reason string
		harm   func(t *testing.T, path string)
	}{
		"removed": {inbox.StateMissing, func(t *testing.T, p string) { must(t, os.Remove(p)) }},
		"replaced by a copy": {inbox.StateReplaced, func(t *testing.T, p string) {
			b, err := os.ReadFile(p)
			must(t, err)
			must(t, os.Remove(p))
			write(t, p, string(b))
		}},
		"edited in place":   {inbox.StateReplaced, func(t *testing.T, p string) { write(t, p, "edited") }},
		"readable by all":   {inbox.StateUnsafe, func(t *testing.T, p string) { must(t, os.Chmod(p, 0o644)) }},
		"became a link":     {inbox.StateUnsafe, func(t *testing.T, p string) { must(t, os.Rename(p, p+".moved")); must(t, os.Symlink(p+".moved", p)) }},
		"directory is open": {inbox.StateUnsafe, func(t *testing.T, p string) { must(t, os.Chmod(filepath.Dir(p), 0o777)) }},
	} {
		t.Run(name, func(t *testing.T) {
			l := newFeed(t)
			l.add(1, 3, 0)
			l.at(4)
			through := l.saved().Through
			if through.IsZero() {
				t.Fatal("not evaluated before")
			}
			c.harm(t, l.opts.State)
			look := func() string {
				info, err := os.Lstat(l.opts.State)
				if err != nil {
					return "missing"
				}
				b, _ := os.ReadFile(l.opts.State)
				return info.Mode().String() + info.ModTime().String() + string(b)
			}
			before := look()
			l.at(6)
			l.at(30)
			if got, _ := l.unit.inbox.Position(); look() != before || !got.Equal(through) || l.unit.inbox.Halted() != c.reason {
				t.Fatal(l.unit.inbox.Halted(), got, look())
			}
			if _, err := os.Lstat(l.opts.State + ".staging"); err == nil {
				t.Fatal("left a copy behind")
			}
		})
	}
}

// The rename worked, but the disk did not confirm it. Memory and file must agree, and nothing more is written.
func TestFailureAfterTheRename(t *testing.T) {
	l := newFeed(t)
	l.add(1, 3, 50)
	l.at(2)
	l.unit.file.syncDir = func(string) error { return errors.New("no answer from the disk") }
	l.at(4)
	disk, err := os.ReadFile(l.opts.State)
	must(t, err)
	got, _ := l.unit.inbox.Position()
	if v := l.saved(); !v.Through.Equal(l.base.Add(3*time.Minute)) || !got.Equal(v.Through) || l.unit.inbox.Halted() != inbox.StateUnconfirmed {
		t.Fatal(got, l.saved().Through, l.unit.inbox.Halted())
	}
	l.unit.file.syncDir = syncDir // works again, and still nothing may be written
	l.at(20)
	if b, _ := os.ReadFile(l.opts.State); !bytes.Equal(b, disk) {
		t.Fatal("written again")
	}
	l.restart()
	l.at(20)
	if l.unit.inbox.Halted() != "" || !l.saved().Through.Equal(l.base.Add(19*time.Minute)) {
		t.Fatal("did not recover")
	}
}

// The file can also be lost while the new copy is being written.
func TestStateLostDuringASave(t *testing.T) {
	l := newFeed(t)
	l.at(2)
	f := l.unit.file
	staged, err := f.stage([]byte("new"))
	must(t, err)
	must(t, os.WriteFile(f.path, []byte("someone else"), 0o600))
	if err := f.replace(staged); err != inbox.StateError(inbox.StateReplaced) {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(f.path); err != nil || string(b) != "someone else" {
		t.Fatal(string(b), err)
	}
	if _, err := os.Lstat(f.staging()); err == nil {
		t.Fatal("left a copy behind")
	}
}

// Deleting history early takes the measurements along: from the file, from the answers and for good.
// The alert itself stays open, because nothing showed a recovery.
func TestWithdrawnHistory(t *testing.T) {
	ctx := context.Background()
	for name, c := range map[string]struct {
		lead time.Duration
		left int
	}{"all of it": {12 * time.Hour, 0}, "a part": {11*time.Hour + 3*time.Minute + 30*time.Second, 2}} {
		t.Run(name, func(t *testing.T) {
			l := newFeed(t)
			l.base = l.base.Add(-9 * time.Hour) // 13 hours ago, where an early cleanup can reach
			l.now = l.base
			l.restart()
			l.at(1)
			l.add(1, 1, 0)
			l.at(2)
			l.add(2, 2, 50)
			l.add(3, 3, 60)
			if c.left > 0 {
				l.add(4, 5, 60)
			}
			l.at(6)
			marks := []string{`"Invalid":50`, `"invalid":"50"`, `"invalid":50`}
			holds := func(s string) bool {
				return slices.ContainsFunc(marks, func(m string) bool { return strings.Contains(s, m) })
			}
			file := func() string { b, err := os.ReadFile(l.opts.State); must(t, err); return string(b) }
			if !holds(file()) || !holds(l.seen()) {
				t.Fatal("no evidence to withdraw:", l.seen())
			}
			if c.left > 0 { // the lead counts from the real clock
				c.lead = l.base.Add(3*time.Minute + 30*time.Second).Sub(time.Now().Add(-24 * time.Hour))
			}
			_, err := l.store.Clean(ctx, c.lead)
			must(t, err)
			st, err := l.store.Status(ctx, id(1))
			must(t, err)
			if int(st.Windows) != c.left {
				t.Fatal(st.Windows)
			}

			// A history that cannot be read says nothing about what is gone.
			broken := l.unit.store
			closed, err := summary.Open(l.opts.History)
			must(t, err)
			closed.Close()
			l.unit.store = closed
			l.at(7)
			if !holds(file()) || !strings.Contains(l.seen(), inbox.HistoryFailed) {
				t.Fatal("unavailable was taken for empty")
			}
			l.unit.store = broken

			for _, restart := range []bool{false, true, true} {
				if restart {
					l.restart()
				}
				l.at(7)
				v := l.saved()
				if holds(file()) || holds(l.seen()) {
					t.Fatal("withdrawn evidence is still there")
				}
				if i := v.Rules[0].Incidents; len(i) != 1 || i[0].Phase != alerts.Active || !strings.Contains(l.seen(), `"phase":"active"`) {
					t.Fatalf("%+v", i)
				}
			}
			if kept := strings.Contains(file(), `"Invalid":60`); kept != (c.left > 0) {
				t.Fatal("kept stored evidence:", kept)
			}
		})
	}
}

// While nothing can be saved, the answers still lose what the history lost.
func TestWithdrawnWhileSuspended(t *testing.T) {
	l := newFeed(t)
	l.base = l.base.Add(-9 * time.Hour)
	l.now = l.base
	l.restart()
	l.at(1)
	l.add(1, 2, 50)
	l.at(3)
	if !strings.Contains(l.seen(), `"timeline":[{"at_utc"`) || strings.Contains(l.seen(), `"evidence":null`) {
		t.Fatal(l.seen())
	}
	must(t, os.Remove(l.opts.State))
	_, err := l.store.Clean(context.Background(), 12*time.Hour)
	must(t, err)
	l.at(4)
	l.at(5)
	if got := l.seen(); !strings.Contains(got, `"reason":"state_missing"`) || !strings.Contains(got, `"evidence":null`) || !strings.Contains(got, `"phase":"active"`) {
		t.Fatal(got)
	}
}

// Input can arrive and be deleted while the service is down. That is not silence.
func TestEmptiedDuringDowntime(t *testing.T) {
	l := newFeed(t)
	l.base = l.base.Add(-9 * time.Hour)
	l.now = l.base
	l.restart()
	l.at(1)
	l.add(1, 1, 0)
	l.at(2)
	_, err := l.store.Clean(context.Background(), 12*time.Hour)
	must(t, err)
	l.now = l.base.Add(60 * time.Minute)
	l.restart()
	l.at(60)
	if v := l.saved(); len(v.Rules[1].Incidents) != 0 {
		t.Fatal("opened an alert about deleted input")
	}
	for m := 61; m <= 64; m++ {
		l.at(m)
	}
	if v := l.saved(); len(v.Rules[1].Incidents) != 1 {
		t.Fatal("real silence went unnoticed")
	}
}

// Saves that fail must not bring withdrawn evidence back, neither in the answers nor after a restart.
func TestWithdrawnWhileSavesFail(t *testing.T) {
	l := newFeed(t)
	l.base = l.base.Add(-9 * time.Hour)
	l.now = l.base
	l.restart()
	l.at(1)
	l.add(1, 1, 0)
	l.at(2)
	l.add(2, 2, 50)
	l.at(3)
	const marker = `"invalid":"50"`
	if !strings.Contains(l.seen(), marker) {
		t.Fatal("no evidence to withdraw:", l.seen())
	}
	_, err := l.store.Clean(context.Background(), 12*time.Hour)
	must(t, err)
	real := l.opts.State
	fail := func() { l.unit.file.create = func(string) (*os.File, error) { return nil, io.ErrShortWrite } }
	fail()
	through := l.saved().Through
	check := func(minute int) {
		t.Helper()
		got := l.seen()
		if strings.Contains(got, marker) || !strings.Contains(got, `"phase":"active"`) || !strings.Contains(got, inbox.StateUnwritable) || l.unit.inbox.Halted() != "" {
			t.Fatal(minute, got)
		}
		if at, _ := l.unit.inbox.Position(); !at.Equal(through) || !l.saved().Through.Equal(through) {
			t.Fatal(minute, "the position moved without a save")
		}
	}
	for m := 4; m <= 9; m++ {
		l.at(m)
		check(m)
	}
	// The file still has it, so a restart reads it again. The first answer must not.
	if b, _ := os.ReadFile(real); !bytes.Contains(b, []byte(`"Invalid":50`)) {
		t.Fatal("the file was written")
	}
	l.restart()
	fail()
	if strings.Contains(l.seen(), marker) {
		t.Fatal("shown before the first evaluation")
	}
	l.at(10)
	check(10)

	l.restart() // saves work again
	l.at(11)
	for range 2 {
		b, err := os.ReadFile(real)
		must(t, err)
		if bytes.Contains(b, []byte(`"Invalid":50`)) || strings.Contains(l.seen(), marker) || !strings.Contains(l.seen(), `"state":"running"`) || !l.saved().Through.After(through) {
			t.Fatal(string(b), l.seen())
		}
		l.restart()
		l.at(12)
	}
}

// What is in place after the rename must be what was staged.
func TestStateReplacedAfterTheRename(t *testing.T) {
	l := newFeed(t)
	l.at(2)
	f := l.unit.file
	_, err := f.stage([]byte("ours"))
	must(t, err)
	other, err := os.Stat(l.opts.Rules)
	must(t, err)
	if err := f.replace(other); err != inbox.StateError(inbox.StateReplaced) {
		t.Fatal(err)
	}
}

// The same through the real history: a deletion and the window that would complete the hold, in one step.
func TestDeletionAndNewWindowInOneStep(t *testing.T) {
	l := newFeed(t)
	must(t, os.WriteFile(l.opts.Rules, []byte(strings.Replace(rulesText, `"hold_seconds":0`, `"hold_seconds":600`, 1)), 0o600))
	l.unit.Close()
	must(t, os.Remove(l.opts.State))
	must(t, Create(l.opts.State))
	l.base = l.base.Add(-9 * time.Hour)
	l.now = l.base
	l.start()
	l.at(1)
	for m := 1; m <= 9; m++ {
		l.add(m, m, 50)
		l.at(m + 1)
	}
	lead := l.base.Add(2*time.Minute + 30*time.Second).Sub(time.Now().Add(-24 * time.Hour)) // the first two
	_, err := l.store.Clean(context.Background(), lead)
	must(t, err)
	if st, err := l.store.Status(context.Background(), id(1)); err != nil || st.Windows != 7 {
		t.Fatal(st.Windows, err)
	}
	for m := 10; m <= 18; m++ {
		l.add(m, m, 50)
		l.at(m + 1)
		l.restart()
		if v := l.saved(); len(v.Rules[0].Incidents) != 0 {
			t.Fatal("deleted time counted at", m)
		}
	}
	l.add(19, 19, 50)
	l.at(20)
	if v := l.saved(); len(v.Rules[0].Incidents) != 1 || v.Rules[0].Incidents[0].Phase != alerts.Active {
		t.Fatalf("%+v", v)
	}
}
