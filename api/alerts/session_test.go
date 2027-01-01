package alerts

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/StealthCat/FlowWatch/api/auth"
	inbox "github.com/StealthCat/FlowWatch/features/alerts"
	"github.com/StealthCat/FlowWatch/features/alerts/scene"
	"github.com/StealthCat/FlowWatch/services/alerts"
	"github.com/StealthCat/FlowWatch/services/summary"
)

type obj = map[string]any

func must(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

var at, id = scene.At, scene.ID

// syncLog lets requests and the test use the audit log at the same time.
type syncLog struct {
	sync.Mutex
	bytes.Buffer
}

func (l *syncLog) Write(b []byte) (int, error) {
	l.Lock()
	defer l.Unlock()
	return l.Buffer.Write(b)
}
func (l *syncLog) text() string {
	l.Lock()
	defer l.Unlock()
	return l.Buffer.String()
}

// lab joins the real inbox to the real sign-in service. Accounts, passwords and windows are made up.
type lab struct {
	t                   testing.TB
	s                   *inbox.Service
	h                   http.Handler
	origin, path        string
	log                 syncLog
	mu                  sync.Mutex
	now                 time.Time
	during              func()       // runs while a preview reads the history
	reads               atomic.Int32 // of the history
	checked             func()       // runs once, after the first read permission
	admin, viewer       *http.Cookie
	adminPass, viewPass string
	viewerID            string
}

func (l *lab) set(t time.Time) { l.mu.Lock(); l.now = t; l.mu.Unlock() }
func (l *lab) clock() time.Time {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.now
}

// access lets a test change the accounts between two checks of one request.
type access struct {
	Access
	l *lab
}

func (a access) Read(ctx context.Context) error {
	err := a.Access.Read(ctx)
	if f := a.l.checked; f != nil {
		a.l.checked = nil
		f()
	}
	return err
}

func setup(t testing.TB, origin string, windows scene.History, rules ...inbox.Rule) *lab {
	t.Helper()
	l := &lab{t: t, origin: origin, path: filepath.Join(t.TempDir(), "accounts.json"), adminPass: rand.Text(), viewPass: rand.Text(), now: at(12, 1)}
	accounts := auth.OpenAccounts(l.path)
	_, err := accounts.Bootstrap("operator", l.adminPass)
	must(t, err)
	a, err := auth.New(auth.Config{Accounts: accounts, Origin: origin, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	must(t, err)
	l.s, err = inbox.New(inbox.Config{Access: access{Access{a}, l}, Log: slog.New(slog.NewTextHandler(&l.log, nil)), Rules: rules, Retention: 30 * 24 * time.Hour, Timeout: 5 * time.Second, Now: l.clock,
		History: func(_ context.Context, source string, from, to time.Time) ([]alerts.Window, error) {
			l.reads.Add(1)
			if l.during != nil {
				l.during()
			}
			return windows.Read(source, from, to), nil
		}})
	must(t, err)
	mux := http.NewServeMux()
	a.Register(mux)
	l.s.Register(mux)
	l.h = a.Protect(mux)
	l.admin = l.login("operator", l.adminPass)
	var made struct{ ID string }
	must(t, json.Unmarshal(l.send(l.admin, "POST", "/api/accounts", obj{"name": "reader", "role": "viewer", "password": l.viewPass}, 201), &made))
	l.viewerID = made.ID
	l.viewer = l.login("reader", l.viewPass)
	return l
}

func (l *lab) request(c *http.Cookie, method, path string, body any) *http.Request {
	b, err := json.Marshal(body)
	must(l.t, err)
	r := httptest.NewRequest(method, l.origin+path, bytes.NewReader(b))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Origin", l.origin)
	if c != nil {
		r.AddCookie(c)
	}
	return r
}
func (l *lab) do(r *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	l.h.ServeHTTP(w, r)
	return w
}
func (l *lab) send(c *http.Cookie, method, path string, body any, want int) []byte {
	l.t.Helper()
	w := l.do(l.request(c, method, path, body))
	if w.Code != want {
		l.t.Fatalf("%s %s: %d %s, want %d", method, path, w.Code, w.Body, want)
	}
	if w.Header().Get("Cache-Control") != "no-store" {
		l.t.Fatal("the response may be cached")
	}
	return w.Body.Bytes()
}
func (l *lab) login(name, pass string) *http.Cookie {
	l.t.Helper()
	w := l.do(l.request(nil, "POST", "/api/session", obj{"name": name, "password": pass}))
	if w.Code != 200 {
		l.t.Fatal(w.Code, w.Body)
	}
	return w.Result().Cookies()[0]
}

type list struct {
	Can       struct{ Triage, Rules bool }
	Incidents []struct {
		ID, Phase string
		Revision  int64
		Timeline  []struct{ To string }
	}
	Rules []struct {
		Revision int64
		Quiet    int64 `json:"maintenance_revision"`
	}
}

func (l *lab) list(c *http.Cookie) (b list) {
	l.t.Helper()
	must(l.t, json.Unmarshal(l.send(c, "GET", "/api/alerts", nil, 200), &b))
	return
}

func decode() inbox.Rule {
	return inbox.Rule{ID: id(0xa1), Source: id(1), Kind: alerts.Decode, Threshold: .2, Enabled: true, Start: at(12, 0)}
}

func opened(t testing.TB) (*lab, obj) {
	h := scene.History{id(1): {scene.Window(at(12, 1), 50)}}
	l := setup(t, "https://alerts.invalid", h, decode())
	l.s.Observe(id(1), h[id(1)][0])
	l.s.Tick(at(12, 1))
	x := l.list(l.admin).Incidents[0]
	return l, obj{"id": x.ID, "revision": x.Revision, "action": "acknowledge"}
}

// Window, incident, action, recovery and audit, through the real sign-in service.
func TestFromWindowToAudit(t *testing.T) {
	l, ack := opened(t)
	l.send(l.admin, "POST", "/api/alerts/actions", ack, 200)
	l.set(at(12, 2))
	l.s.Observe(id(1), scene.Window(at(12, 2), 0))
	x := l.list(l.viewer).Incidents[0]
	if x.Phase != "resolved" || len(x.Timeline) != 3 || x.Timeline[1].To != "acknowledged" {
		t.Fatal(x)
	}
	log := strings.TrimSpace(l.log.text())
	if strings.Count(log, "\n") != 0 || !strings.Contains(log, "action=acknowledge result=ok reason=\"\" target="+x.ID) || strings.Contains(log, "operator") || !strings.Contains(log, "actor=") || strings.Contains(log, "actor=\"\"") {
		t.Fatal(log)
	}
}

func TestRolesAndOrigin(t *testing.T) {
	l, ack := opened(t)
	rule := l.list(l.admin).Rules[0]
	for path, body := range map[string]obj{
		"actions": ack, "maintenance": {"source_id": id(1), "revision": rule.Quiet, "until_utc": "2026-12-01T13:00:00Z"},
		"preview": {"rule_id": id(0xa1), "threshold": .1, "hold_seconds": 0}, "rules": {"rule_id": id(0xa1), "threshold": .1, "hold_seconds": 0, "revision": rule.Revision},
	} {
		if got := string(l.send(l.viewer, "POST", "/api/alerts/"+path, body, 403)); got != `{"error":"forbidden"}` {
			t.Fatal(got)
		}
		l.send(l.viewer, "POST", "/api/alerts/"+path, obj{"id": id(0xfff)}, 403)
		l.send(nil, "POST", "/api/alerts/"+path, body, 401)
		r := l.request(l.admin, "POST", "/api/alerts/"+path, body)
		r.Header.Set("Origin", "https://other.invalid")
		if w := l.do(r); w.Code != 403 {
			t.Fatal(w.Code)
		}
	}
	l.send(nil, "GET", "/api/alerts", nil, 401)
	b := l.list(l.viewer)
	if b.Can.Triage || b.Can.Rules || b.Incidents[0].Phase != "active" || b.Incidents[0].Revision != 1 || b.Rules[0] != rule {
		t.Fatal(b)
	}
	if log := l.log.text(); strings.Count(log, "result=denied reason=not_permitted") != 8 || !strings.Contains(log, "actor="+l.viewerID) {
		t.Fatal(log)
	}
}

func TestSessionEndsDuringAPreview(t *testing.T) {
	l, _ := opened(t)
	l.during = func() { l.during = nil; l.send(l.admin, "DELETE", "/api/session", nil, 204) }
	l.send(l.admin, "POST", "/api/alerts/preview", obj{"rule_id": id(0xa1), "threshold": .1, "hold_seconds": 0}, 401)
}

type slowBody struct {
	io.Reader
	first func()
}

func (b *slowBody) Close() error { return nil }
func (b *slowBody) Read(p []byte) (int, error) {
	if b.first != nil {
		b.first()
		b.first = nil
	}
	return b.Reader.Read(p)
}

func TestSessionOrAccountsLostDuringAList(t *testing.T) {
	for _, name := range []string{"admin", "viewer"} {
		l, _ := opened(t)
		c := map[string]*http.Cookie{"admin": l.admin, "viewer": l.viewer}[name]
		l.checked = func() { l.send(c, "DELETE", "/api/session", nil, 204) }
		if got := string(l.send(c, "GET", "/api/alerts", nil, 401)); got != `{"error":"sign_in_required"}` {
			t.Fatal(got)
		}
		l, _ = opened(t)
		c = map[string]*http.Cookie{"admin": l.admin, "viewer": l.viewer}[name]
		l.checked = func() { must(t, os.WriteFile(l.path, []byte("{"), 0o600)) }
		if got := string(l.send(c, "GET", "/api/alerts", nil, 503)); got != `{"error":"unavailable"}` {
			t.Fatal(got)
		}
	}
}

func TestPreviewReadsNothingAfterASlowBody(t *testing.T) {
	for want, lose := range map[int]func(*lab){
		401: func(l *lab) { l.send(l.admin, "DELETE", "/api/session", nil, 204) },
		503: func(l *lab) { must(t, os.WriteFile(l.path, []byte("{"), 0o600)) },
	} {
		l, _ := opened(t)
		r := l.request(l.admin, "POST", "/api/alerts/preview", obj{"rule_id": id(0xa1), "threshold": .1, "hold_seconds": 0})
		r.Body = &slowBody{r.Body, func() { lose(l) }}
		if w := l.do(r); w.Code != want || l.reads.Load() != 0 {
			t.Fatal(w.Code, w.Body, l.reads.Load())
		}
	}
}

func TestRoleAndSessionLostDuringAnAction(t *testing.T) {
	l, ack := opened(t)
	// A second administrator is demoted while the body arrives. That also ends the session.
	l.send(l.admin, "PATCH", "/api/accounts/"+l.viewerID, obj{"role": "admin"}, 200)
	second := l.login("reader", l.viewPass)
	r := l.request(second, "POST", "/api/alerts/actions", ack)
	r.Body = &slowBody{r.Body, func() { l.send(l.admin, "PATCH", "/api/accounts/"+l.viewerID, obj{"role": "viewer"}, 200) }}
	if w := l.do(r); w.Code != 401 {
		t.Fatal(w.Code, w.Body)
	}
	r = l.request(l.admin, "POST", "/api/alerts/actions", ack)
	r.Body = &slowBody{r.Body, func() { must(t, os.WriteFile(l.path, []byte("{"), 0o600)) }}
	if w := l.do(r); w.Code != 503 {
		t.Fatal(w.Code, w.Body)
	}
	l.send(l.admin, "GET", "/api/alerts", nil, 503)
	if log := l.log.text(); strings.Contains(log, "result=ok") || strings.Count(log, "result=denied reason=revoked") != 2 {
		t.Fatal(log)
	}
}

func TestTwoAdministratorsAtOnce(t *testing.T) {
	l, ack := opened(t)
	other := l.login("operator", l.adminPass)
	codes := make(chan int, 20)
	var wg sync.WaitGroup
	for n := range 20 {
		c := l.admin
		if n%2 == 1 {
			c = other
		}
		wg.Go(func() { codes <- l.do(l.request(c, "POST", "/api/alerts/actions", ack)).Code })
	}
	wg.Wait()
	close(codes)
	got := map[int]int{}
	for c := range codes {
		got[c]++
	}
	if fmt.Sprint(got) != "map[200:1 409:19]" || strings.Count(l.log.text(), "result=ok") != 1 {
		t.Fatal(got)
	}
}

// TestLivePage signs in with a real browser over loopback TLS. It needs Node and Playwright.
func TestLivePage(t *testing.T) {
	if os.Getenv("ALERTS_BROWSER") == "" {
		t.Skip("set ALERTS_BROWSER=1 to run the page against the service")
	}
	srv := httptest.NewUnstartedServer(nil)
	shift := time.Now().UTC().Truncate(time.Minute).Sub(at(14, 0))
	start := at(14, 0).Add(shift - 24*time.Hour)
	rule := func(n, source int, k alerts.Kind, limit float64, hold time.Duration, severity string) inbox.Rule {
		return inbox.Rule{ID: id(n), Source: id(source), Kind: k, Threshold: limit, Hold: hold, Enabled: true, Severity: severity, Start: start}
	}
	windows := scene.All(shift)
	l := setup(t, "https://"+srv.Listener.Addr().String(), windows, rule(0xa1, 1, alerts.Decode, .2, 10*time.Minute, ""), rule(0xb1, 2, alerts.Stall, 180, 5*time.Minute, "critical"), rule(0xc1, 3, alerts.Volume, 3, 5*time.Minute, ""))
	windows.Play(shift, l.set, l.s.Observe, l.s.Tick, func(time.Time) {})
	mux := http.NewServeMux()
	mux.Handle("/api/", l.h)
	mux.Handle("/", http.FileServer(http.Dir("../../dashboard")))
	srv.Config.Handler = mux
	srv.Config.ErrorLog = log.New(io.Discard, "", 0) // the browser first probes the self-signed certificate
	srv.StartTLS()
	defer srv.Close()
	cmd := exec.Command("node", "../../dashboard/features/alerts/tests/live.js")
	cmd.Env = append(os.Environ(), "ALERTS_URL="+l.origin, "ALERTS_ADMIN="+l.adminPass, "ALERTS_VIEWER="+l.viewPass)
	out, err := cmd.CombinedOutput()
	t.Logf("%s", out)
	must(t, err)
}

// The real summary history, in a temporary file.
func TestPreviewFromSummaryHistory(t *testing.T) {
	store, err := summary.Create(filepath.Join(t.TempDir(), "history.db"), summary.Policy{Retention: 24 * time.Hour, MaxWindows: 1000})
	must(t, err)
	defer store.Close()
	from := time.Now().UTC().Truncate(time.Minute).Add(-time.Hour)
	var batch []summary.Window
	for i := range 10 {
		w := summary.Window{End: from.Add(time.Duration(i+1) * time.Minute), Seconds: 60}
		for n, name := range summary.Fields {
			w.Counts[n] = map[string]uint64{"datagrams": 100, "rejected": 10, "invalid": 20, "missing_template": 7, "records": 500}[name]
		}
		batch = append(batch, w)
	}
	_, _, err = store.Add(context.Background(), id(1), batch, nil)
	must(t, err)
	ws, err := FromSummary(store)(context.Background(), id(1), from, from.Add(time.Hour))
	must(t, err)
	want := alerts.Window{End: batch[0].End, Seconds: 60, Datagrams: 100, Rejected: 10, Invalid: 20, MissingTemplate: 7, Records: 500}
	if len(ws) != 10 || ws[0] != want { // and no window for the 50 minutes without data
		t.Fatalf("%+v", ws)
	}
}
