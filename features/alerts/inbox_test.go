package inbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/StealthCat/FlowWatch/features/alerts/scene"
	"github.com/StealthCat/FlowWatch/services/alerts"
)

type obj = map[string]any

func must(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

var at, id, window = scene.At, scene.ID, scene.Window

type role struct{}

// lab uses a stand-in for the sign-in service. The tests in session use the real one.
type lab struct {
	t             testing.TB
	mu            sync.Mutex
	now           time.Time
	s             *Service
	h             *http.ServeMux
	log           bytes.Buffer
	windows       scene.History
	history       History
	admin, viewer string
	gone          bool   // every session has ended
	down          bool   // accounts cannot be read
	locked        func() // runs once, at the first permission check made while the inbox is locked
}

func (l *lab) role(ctx context.Context) (string, error) {
	if l.locked != nil {
		if l.s.mu.TryLock() {
			l.s.mu.Unlock()
		} else {
			f := l.locked
			l.locked = nil
			f()
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	who, _ := ctx.Value(role{}).(string)
	if l.down {
		return "", errors.New("marker-16.invalid")
	}
	if who == "" || l.gone {
		return "", ErrSignedOut
	}
	return who, nil
}
func (l *lab) Read(ctx context.Context) error { _, err := l.role(ctx); return err }
func (l *lab) Manage(ctx context.Context) (string, error) {
	who, err := l.role(ctx)
	if err == nil && who != l.admin {
		err = ErrForbidden
	}
	return who, err
}
func (l *lab) end() {
	l.mu.Lock()
	l.gone = true
	l.mu.Unlock()
}
func (l *lab) clock() time.Time {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.now
}
func (l *lab) set(t time.Time) {
	l.mu.Lock()
	l.now = t
	l.mu.Unlock()
}

func setup(t testing.TB, now time.Time, rules ...Rule) *lab {
	t.Helper()
	l := &lab{t: t, now: now, windows: scene.History{}, admin: id(0xad), viewer: id(0x5e)}
	l.history = func(_ context.Context, source string, from, to time.Time) ([]alerts.Window, error) {
		return l.windows.Read(source, from, to), nil
	}
	var err error
	l.s, err = New(Config{Access: l, Log: slog.New(slog.NewTextHandler(&l.log, nil)), Rules: rules, Retention: maxRetention, Timeout: 5 * time.Second, Now: l.clock,
		History: func(ctx context.Context, source string, from, to time.Time) ([]alerts.Window, error) {
			return l.history(ctx, source, from, to)
		}})
	must(t, err)
	n := 0
	l.s.newID = func() string { n++; return id(0xe0 + n) }
	l.mount()
	return l
}

func (l *lab) mount() {
	l.h = http.NewServeMux()
	l.s.Register(l.h)
}

func (l *lab) request(who, method, path string, body any) *http.Request {
	b, err := json.Marshal(body)
	must(l.t, err)
	r := httptest.NewRequest(method, path, bytes.NewReader(b))
	r.Header.Set("Content-Type", "application/json")
	return r.WithContext(context.WithValue(r.Context(), role{}, who))
}
func (l *lab) do(r *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	l.h.ServeHTTP(w, r)
	return w
}
func (l *lab) send(who, method, path string, body any, want int) *httptest.ResponseRecorder {
	l.t.Helper()
	w := l.do(l.request(who, method, path, body))
	if w.Code != want {
		l.t.Fatalf("%s %s: %d %s, want %d", method, path, w.Code, w.Body, want)
	}
	return w
}
func (l *lab) code(w *httptest.ResponseRecorder, want string) {
	l.t.Helper()
	if got := strings.TrimSpace(w.Body.String()); got != `{"error":"`+want+`"}` {
		l.t.Fatalf("got %s, want %s", got, want)
	}
}
func (l *lab) list() (b listBody) {
	l.t.Helper()
	must(l.t, json.Unmarshal(l.send(l.admin, "GET", "/api/alerts", nil, 200).Body.Bytes(), &b))
	return
}
func (l *lab) audits() string { return l.log.String() }

var decode = Rule{ID: id(0xa1), Source: id(1), Kind: alerts.Decode, Threshold: .2, Enabled: true, Start: at(12, 0)}

// opened gives a decode incident that opened at 12:01.
func opened(t testing.TB) (*lab, incidentBody) {
	l := setup(t, at(12, 1), decode)
	l.s.Observe(id(1), window(at(12, 1), 50))
	l.s.Tick(at(12, 1))
	l.set(at(12, 1).Add(20 * time.Second))
	b := l.list()
	if len(b.Incidents) != 1 || b.Incidents[0].Phase != alerts.Active {
		t.Fatal(b)
	}
	return l, b.Incidents[0]
}
func ack(i incidentBody) obj { return obj{"id": i.ID, "revision": i.Revision, "action": "acknowledge"} }

func TestDenialOnTheServer(t *testing.T) {
	l, i := opened(t)
	before := l.list()
	if !before.Can.Triage || !before.Can.Rules {
		t.Fatal("admin cannot triage")
	}
	var seen listBody
	must(t, json.Unmarshal(l.send(l.viewer, "GET", "/api/alerts", nil, 200).Body.Bytes(), &seen))
	if seen.Can != (can{}) || len(seen.Incidents) != 1 {
		t.Fatal(seen)
	}
	reads := 0
	l.history = func(context.Context, string, time.Time, time.Time) ([]alerts.Window, error) { reads++; return nil, nil }
	bodies := map[string][]any{
		"actions":     {ack(i), obj{"id": id(0xfff), "revision": 1, "action": "acknowledge"}, "marker-16.invalid"},
		"maintenance": {obj{"source_id": id(1), "until_utc": "2026-12-01T13:00:00Z"}, obj{"source_id": id(9), "until_utc": nil}},
		"preview":     {obj{"rule_id": decode.ID, "threshold": .1, "hold_seconds": 0}, obj{}},
		"rules":       {obj{"rule_id": decode.ID, "threshold": .1, "hold_seconds": 0, "revision": before.Rules[0].Revision}},
	}
	for path, list := range bodies {
		for _, body := range list {
			l.code(l.send(l.viewer, "POST", "/api/alerts/"+path, body, 403), "forbidden") // the same answer whether or not it exists
			l.code(l.send("", "POST", "/api/alerts/"+path, body, 401), "sign_in_required")
		}
	}
	l.send("", "GET", "/api/alerts", nil, 401)
	if reads != 0 || !reflect.DeepEqual(before, l.list()) {
		t.Fatal("a denied request read or changed something")
	}
}

// slowBody loses the session while the body is still arriving.
type slowBody struct {
	io.Reader
	revoke func()
}

func (b *slowBody) Read(p []byte) (int, error) {
	if b.revoke != nil {
		b.revoke()
		b.revoke = nil
	}
	return b.Reader.Read(p)
}
func (b *slowBody) Close() error { return nil }

func TestRevokedDuringARequest(t *testing.T) {
	l, i := opened(t)
	r := l.request(l.admin, "POST", "/api/alerts/actions", ack(i))
	b, _ := io.ReadAll(r.Body)
	r.Body = &slowBody{bytes.NewReader(b), l.end}
	l.code(l.do(r), "sign_in_required")
	if l.s.rules[0].incidents[0].phase != alerts.Active || !strings.Contains(l.audits(), "action=acknowledge result=denied reason=revoked") {
		t.Fatal(l.audits())
	}

	l, _ = opened(t)
	l.history = func(context.Context, string, time.Time, time.Time) ([]alerts.Window, error) {
		l.end()
		return []alerts.Window{window(at(12, 1), 50)}, nil
	}
	l.code(l.send(l.admin, "POST", "/api/alerts/preview", obj{"rule_id": decode.ID, "threshold": .1, "hold_seconds": 0}, 401), "sign_in_required")
}

func (l *lab) fail() {
	l.mu.Lock()
	l.down = true
	l.mu.Unlock()
}

// The session or the accounts are lost while the request waits for the lock.
func TestListAsksAgainAfterTheWait(t *testing.T) {
	for _, who := range []string{id(0xad), id(0x5e)} {
		for want, lose := range map[int]func(*lab){401: (*lab).end, 503: (*lab).fail} {
			l, _ := opened(t)
			l.locked = func() { lose(l) }
			w := l.send(who, "GET", "/api/alerts", nil, want)
			l.code(w, map[int]string{401: "sign_in_required", 503: "unavailable"}[want])
		}
	}
}

// split gives different answers to the two questions, which the stand-in sign-in service never does.
type split struct{ read, manage error }

func (s split) Read(context.Context) error             { return s.read }
func (s split) Manage(context.Context) (string, error) { return "", s.manage }

func TestOnlyForbiddenMakesAViewer(t *testing.T) {
	l, _ := opened(t)
	for _, c := range []struct {
		split
		code int
		can  bool
	}{
		{split{nil, nil}, 200, true}, {split{nil, ErrForbidden}, 200, false},
		{split{nil, ErrSignedOut}, 401, false}, {split{nil, errors.New("down")}, 503, false},
		{split{ErrForbidden, nil}, 403, false}, {split{ErrForbidden, ErrForbidden}, 403, false},
	} {
		l.s.cfg.Access = c.split
		w := l.send("", "GET", "/api/alerts", nil, c.code)
		var b listBody
		must(t, json.Unmarshal(w.Body.Bytes(), &b))
		if b.Can != (can{c.can, c.can}) || (len(b.Incidents) == 1) != (c.code == 200) {
			t.Fatal(c, w.Body)
		}
	}
}

// between loses the session right after the question about managing was answered.
type between struct {
	manage error
	lost   bool
}

func (b *between) Read(context.Context) error {
	if b.lost {
		return ErrSignedOut
	}
	return nil
}
func (b *between) Manage(context.Context) (string, error) { b.lost = true; return "", b.manage }

func TestReadIsTheLastQuestion(t *testing.T) {
	for _, manage := range []error{nil, ErrForbidden} {
		l, _ := opened(t)
		l.s.cfg.Access = &between{manage: manage}
		l.code(l.send("", "GET", "/api/alerts", nil, 401), "sign_in_required")
	}
}

func TestPreviewReadsNothingOnceRevoked(t *testing.T) {
	demote := func(l *lab) { l.mu.Lock(); l.admin = ""; l.mu.Unlock() }
	for want, lose := range map[int]func(*lab){401: (*lab).end, 403: demote, 503: (*lab).fail} {
		for _, when := range []string{"body", "lock"} {
			for _, rule := range []string{decode.ID, id(0xfff)} { // an unknown rule gets the same answer
				l, _ := opened(t)
				reads := 0
				l.history = func(context.Context, string, time.Time, time.Time) ([]alerts.Window, error) { reads++; return nil, nil }
				r := l.request(l.admin, "POST", "/api/alerts/preview", obj{"rule_id": rule, "threshold": .1, "hold_seconds": 0})
				if when == "body" {
					r.Body = &slowBody{r.Body, func() { lose(l) }}
				} else {
					l.locked = func() { lose(l) }
				}
				if w := l.do(r); w.Code != want || reads != 0 {
					t.Fatalf("%s: %d %s, want %d, %d history reads", when, w.Code, w.Body, want, reads)
				}
			}
		}
	}
}

func TestConcurrentChanges(t *testing.T) {
	l, i := opened(t)
	const n = 20
	codes := make(chan int, n)
	var wg sync.WaitGroup
	for range n {
		wg.Add(1)
		go func() { defer wg.Done(); codes <- l.do(l.request(l.admin, "POST", "/api/alerts/actions", ack(i))).Code }()
	}
	wg.Add(1)
	go func() { defer wg.Done(); l.s.Observe(id(1), window(at(12, 2), 50)); l.s.Tick(at(12, 2)) }()
	wg.Wait()
	close(codes)
	got := map[int]int{}
	for c := range codes {
		got[c]++
	}
	if got[200] != 1 || got[409] != n-1 {
		t.Fatal(got)
	}
	x := l.list().Incidents[0]
	if x.Phase != alerts.Acknowledged || x.Revision != 2 || len(x.Timeline) != 2 || strings.Count(l.audits(), "action=acknowledge result=ok") != 1 {
		t.Fatal(x, l.audits())
	}
	// A recovery that arrives first wins over a page that has not seen it.
	l.s.Observe(id(1), window(at(12, 3), 0))
	l.code(l.send(l.admin, "POST", "/api/alerts/actions", obj{"id": x.ID, "revision": x.Revision, "action": "snooze", "until_utc": "2026-12-01T12:30:00Z"}, 409), "changed")
	// Two limit changes from the same page.
	change := obj{"rule_id": decode.ID, "threshold": .1, "hold_seconds": 0, "revision": l.list().Rules[0].Revision}
	l.send(l.admin, "POST", "/api/alerts/rules", change, 200)
	l.code(l.send(l.admin, "POST", "/api/alerts/rules", change, 409), "changed")
}

// The evaluator ignores windows older than its clock. An acknowledgment at wall time would lose
// the next window, which usually ended just before the click, and delay the recovery.
func TestAcknowledgingDoesNotLoseTheNextWindow(t *testing.T) {
	l, i := opened(t)
	l.set(at(12, 2).Add(5 * time.Second))
	l.send(l.admin, "POST", "/api/alerts/actions", ack(i), 200)
	l.s.Observe(id(1), window(at(12, 2), 0))
	x := l.list().Incidents[0]
	if x.Phase != alerts.Resolved || *x.Resolved != "2026-12-01T12:02:00Z" || *x.Timeline[1].At != "2026-12-01T12:02:05Z" {
		t.Fatal(x)
	}
}

func TestSnooze(t *testing.T) {
	l, i := opened(t)
	snooze := func(rev int64, until string) obj {
		return obj{"id": i.ID, "revision": rev, "action": "snooze", "until_utc": until}
	}
	for _, bad := range []string{"2026-12-01T12:01:20Z", "2026-12-02T12:01:21Z", "tomorrow", ""} {
		l.code(l.send(l.admin, "POST", "/api/alerts/actions", snooze(1, bad), 400), "invalid_request")
	}
	l.send(l.admin, "POST", "/api/alerts/actions", snooze(1, "2026-12-01T12:30:00Z"), 200)
	x := l.list().Incidents[0]
	if x.Phase != alerts.Active || x.Revision != 2 || *x.Snoozed != "2026-12-01T12:30:00Z" || len(x.Timeline) != 1 {
		t.Fatal(x)
	}
	// Another page still shows the alert as it was before the snooze.
	l.code(l.send(l.admin, "POST", "/api/alerts/actions", ack(i), 409), "changed")
	l.s.Observe(id(1), window(at(12, 2), 0)) // recovery ends the snooze
	if x = l.list().Incidents[0]; x.Snoozed != nil || x.Phase != alerts.Resolved {
		t.Fatal(x)
	}
}

func TestMaintenance(t *testing.T) {
	l, i := opened(t)
	pause := func(rev int64, until any) obj {
		return obj{"source_id": id(1), "revision": rev, "until_utc": until}
	}
	rev := func() int64 { return l.list().Rules[0].QuietRev }
	post := func(body obj, want int) *httptest.ResponseRecorder {
		t.Helper()
		return l.send(l.admin, "POST", "/api/alerts/maintenance", body, want)
	}
	l.code(post(obj{"source_id": id(9), "revision": rev(), "until_utc": "2026-12-01T12:10:00Z"}, 400), "invalid_request")
	l.code(post(pause(rev(), "2026-12-02T12:10:00Z"), 400), "invalid_request")
	l.code(post(pause(rev(), nil), 409), "changed") // nothing to end
	first := rev()
	post(pause(first, "2026-12-01T12:10:00Z"), 200)
	l.code(post(pause(first, "2026-12-01T13:00:00Z"), 409), "changed") // another administrator was first
	l.code(l.send(l.admin, "POST", "/api/alerts/actions", ack(i), 409), "maintenance")
	l.s.Observe(id(1), window(at(12, 2), 0))
	b := l.list()
	if b.Incidents[0].Phase != alerts.Active || *b.Rules[0].Quiet != "2026-12-01T12:10:00Z" {
		t.Fatal("maintenance closed an alert or is not shown", b)
	}
	shown := rev()
	l.set(at(12, 10)) // it ends by the clock, without any read or input
	l.send(l.admin, "POST", "/api/alerts/actions", ack(i), 200)
	if l.list().Rules[0].Quiet != nil {
		t.Fatal("still in maintenance")
	}
	l.code(post(pause(shown, nil), 409), "changed") // the page still shows the old one
	l.s.Observe(id(1), window(at(12, 11), 0))
	if x := l.list().Incidents[0]; x.Phase != alerts.Resolved {
		t.Fatal(x)
	}
	post(pause(rev(), "2026-12-01T13:00:00Z"), 200)
	post(pause(rev(), nil), 200)
	if l.list().Rules[0].Quiet != nil {
		t.Fatal("still in maintenance")
	}
}

func TestSeverityIsExplicit(t *testing.T) {
	grave := decode
	grave.ID, grave.Severity = id(0xa2), "critical"
	l := setup(t, at(12, 1), decode, grave)
	l.s.Observe(id(1), window(at(12, 1), 50))
	b := l.list()
	if b.Rules[0].Severity != "warning" || b.Incidents[0].Severity != "warning" || b.Rules[1].Severity != "critical" || b.Incidents[1].Severity != "critical" {
		t.Fatal(b)
	}
}

func TestAccountsUnavailable(t *testing.T) {
	l, i := opened(t)
	l.down = true
	l.code(l.send(l.admin, "GET", "/api/alerts", nil, 503), "unavailable")
	l.code(l.send(l.admin, "POST", "/api/alerts/actions", ack(i), 503), "unavailable")
	if l.s.rules[0].incidents[0].phase != alerts.Active {
		t.Fatal("changed without a permission check")
	}
}

func TestChangingLimits(t *testing.T) {
	l, i := opened(t)
	rev := l.list().Rules[0].Revision
	for _, bad := range []obj{{"threshold": 0}, {"threshold": 1.5}, {"threshold": .1, "hold_seconds": -1}, {"threshold": .1, "hold_seconds": 86401}, {"threshold": "NaN"}, {"threshold": .1, "extra": 1}, {"threshold": .1, "rule_id": id(7)}} {
		if bad["rule_id"] == nil {
			bad["rule_id"] = decode.ID
		}
		bad["revision"] = rev
		l.code(l.send(l.admin, "POST", "/api/alerts/rules", bad, 400), "invalid_request")
	}
	l.send(l.admin, "POST", "/api/alerts/rules", obj{"rule_id": decode.ID, "threshold": .5, "hold_seconds": 60, "revision": rev}, 200)
	b := l.list()
	x := b.Incidents[0]
	if x.ID != i.ID || x.Phase != alerts.Resolved || x.Timeline[1].Reason != "limits changed" || x.Limits.Threshold != .2 || b.Rules[0].Limits.Threshold != .5 || b.Rules[0].Limits.Hold != 60 {
		t.Fatal(b)
	}
}

func TestPreview(t *testing.T) {
	l, _ := opened(t)
	ask := func(threshold float64, want int) (p previewBody) {
		t.Helper()
		w := l.send(l.admin, "POST", "/api/alerts/preview", obj{"rule_id": decode.ID, "threshold": threshold, "hold_seconds": 0}, want)
		if want == 200 {
			must(t, json.Unmarshal(w.Body.Bytes(), &p))
		}
		return
	}
	before := l.list()
	if p := ask(.1, 200); p.Status != "insufficient" || *p.Reason != "waiting for input" {
		t.Fatal(p)
	}
	l.windows[id(1)] = []alerts.Window{window(at(11, 1), 30), window(at(11, 2), 0), window(at(12, 1), 50)}
	p := ask(.1, 200)
	if p.Status != "ok" || p.Opened != 1 || p.Stored != 3 || p.Evaluated != 2 || p.Missing != 86400-180 || *p.Spans[0].To != "2026-12-01T11:02:00Z" {
		t.Fatalf("%+v", p)
	}
	idle := window(at(12, 1), 0)
	idle.Datagrams = 0
	l.windows[id(1)] = []alerts.Window{idle}
	if p = ask(.1, 200); p.Status != "unavailable" || *p.Reason != "no accepted datagrams" {
		t.Fatal(p)
	}
	l.history = func(ctx context.Context, _ string, _, _ time.Time) ([]alerts.Window, error) {
		return nil, errors.New("marker-16.invalid")
	}
	ask(.1, 503)
	l.s.cfg.Timeout = time.Millisecond
	l.history = func(ctx context.Context, _ string, _, _ time.Time) ([]alerts.Window, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	ask(.1, 504)
	ask(7, 400)
	if !reflect.DeepEqual(before, l.list()) {
		t.Fatal("a preview changed something")
	}
}

func TestEvidenceExpires(t *testing.T) {
	l, i := opened(t)
	end := at(12, 1).Add(l.s.cfg.Retention)
	// The evidence covers the minute from 12:00, and goes when the start of that is due.
	l.set(at(12, 0).Add(l.s.cfg.Retention - time.Nanosecond))
	if x := l.list().Incidents; x[0].Timeline[0].Evidence == nil {
		t.Fatal("expired early")
	}
	l.set(at(12, 0).Add(l.s.cfg.Retention))
	if x := l.list().Incidents; x[0].Timeline[0].Evidence != nil {
		t.Fatal("expired late")
	}
	l.set(end)
	x := l.list().Incidents
	if len(x) != 1 || len(x[0].Timeline) != 0 || x[0].ID != i.ID { // still open, so still listed
		t.Fatal(x)
	}
	l.s.Observe(id(1), window(at(12, 2), 0))
	l.set(at(12, 2).Add(l.s.cfg.Retention)) // the whole incident goes with the data that ended it
	if x = l.list().Incidents; len(x) != 0 {
		t.Fatal(x)
	}
	// A volume baseline carries older windows, so it goes first.
	s := step{at: at(12, 0), oldest: at(11, 0), evidence: alerts.Evidence{Value: 3, Samples: 60}}
	l.s.rules[0].incidents = []*incident{{phase: alerts.Active, steps: []step{s}}}
	l.set(at(11, 0).Add(l.s.cfg.Retention))
	if x = l.list().Incidents; len(x[0].Timeline) != 1 || x[0].Timeline[0].Evidence != nil {
		t.Fatal(x)
	}
}

func TestAuditHoldsNoInput(t *testing.T) {
	l, i := opened(t)
	for path, body := range map[string]any{
		"actions":     obj{"id": "marker-16.invalid", "revision": 1, "action": "marker-16.invalid"},
		"maintenance": obj{"source_id": "192.0.2.1", "until_utc": "marker-16.invalid"},
		"rules":       obj{"rule_id": "marker-16.invalid", "threshold": .123, "hold_seconds": 77},
	} {
		w := l.send(l.admin, "POST", "/api/alerts/"+path, body, 400)
		l.code(w, "invalid_request")
	}
	l.send(l.admin, "POST", "/api/alerts/actions", obj{"id": "marker-16.invalid", "revision": 1, "action": "acknowledge"}, 409)
	l.send(l.admin, "POST", "/api/alerts/actions", strings.Repeat("marker", 2000), 400)
	l.send(l.admin, "POST", "/api/alerts/actions", ack(i), 200)
	log := l.audits()
	if strings.Contains(log, "marker") || strings.Contains(log, "192.0.2") || strings.Contains(log, "0.123") || strings.Contains(log, "operator") {
		t.Fatal(log)
	}
	if strings.Count(log, "msg=audit") != 6 || !strings.Contains(log, `result=ok reason="" target=`+i.ID) {
		t.Fatal(log)
	}
}

func TestConfiguration(t *testing.T) {
	l, _ := opened(t)
	good := l.s.cfg
	for name, spoil := range map[string]func(*Config){
		"no access": func(c *Config) { c.Access = nil }, "no log": func(c *Config) { c.Log = nil }, "no history": func(c *Config) { c.History = nil },
		"no retention": func(c *Config) { c.Retention = 0 }, "long retention": func(c *Config) { c.Retention = 31 * 24 * time.Hour }, "no timeout": func(c *Config) { c.Timeout = 0 },
		"twice": func(c *Config) { c.Rules = []Rule{decode, decode} }, "address": func(c *Config) {
			c.Rules = []Rule{{ID: id(1), Source: "192.0.2.1", Kind: alerts.Decode, Threshold: .1, Start: at(12, 0)}}
		},
		"limits": func(c *Config) {
			c.Rules = []Rule{{ID: id(1), Source: id(1), Kind: alerts.Decode, Threshold: 2, Start: at(12, 0)}}
		},
		"severity": func(c *Config) { r := decode; r.Severity = "marker"; c.Rules = []Rule{r} }, "no start": func(c *Config) { r := decode; r.Start = time.Time{}; c.Rules = []Rule{r} },
	} {
		c := good
		spoil(&c)
		if _, err := New(c); err == nil {
			t.Error(name)
		}
	}
	good.Rules = []Rule{{ID: id(1), Source: id(1), Kind: alerts.Decode, Threshold: .1, Start: at(12, 0)}}
	s, err := New(good)
	must(t, err)
	s.Observe(id(1), window(at(12, 2), 200))
	if s.rules[0].eval.Phase != alerts.Disabled || len(s.rules[0].incidents) != 0 || s.change(id(1), s.rules[0].revision, .2, 0, at(12, 3)) != errInvalid {
		t.Fatal("a rule that nobody enabled did something")
	}
}
