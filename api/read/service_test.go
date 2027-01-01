package read

import (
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
	"strings"
	"testing"
	"time"

	"github.com/StealthCat/FlowWatch/api/auth"
	contract "github.com/StealthCat/FlowWatch/contracts/api"
	"github.com/StealthCat/FlowWatch/services/summary"
)

const (
	origin    = "https://read.invalid"
	source    = "00000000000000000000000000000001"
	contracts = "../../contracts/api"
)

type lab struct {
	t             *testing.T
	api           contract.API
	config        Config
	handler       http.Handler
	store         *summary.Store
	accounts      *auth.Accounts
	path, adminID string
	admin, viewer *http.Cookie
	start         time.Time
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func setup(t *testing.T, detail *ClickHouse) *lab {
	t.Helper()
	dir := t.TempDir()
	l := &lab{t: t, path: filepath.Join(dir, "accounts.json"), start: time.Now().UTC().Truncate(time.Hour).Add(-time.Hour)}
	var err error
	l.api, err = contract.Load(contracts)
	must(t, err)
	l.store, err = summary.Create(filepath.Join(dir, "history.db"), summary.Policy{Retention: 24 * time.Hour, MaxWindows: 1000})
	must(t, err)
	t.Cleanup(func() { l.store.Close() })
	l.accounts = auth.OpenAccounts(l.path)
	pass := rand.Text()
	l.adminID, err = l.accounts.Bootstrap("operator", pass)
	must(t, err)
	cfg := auth.Config{Accounts: l.accounts, Origin: origin, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	if detail != nil {
		cfg.Enabled = []auth.Permission{auth.ReadDetail}
	}
	a, err := auth.New(cfg)
	must(t, err)
	l.config = Config{Auth: a, Contracts: contracts, History: l.store, Source: source, SummaryRetention: 24 * time.Hour, Detail: detail, Timeout: 5 * time.Second}
	l.install()
	l.admin = l.login("operator", pass)
	v := rand.Text()
	l.send(l.admin, "POST", "/api/accounts", object{"name": "reader", "role": "viewer", "password": v}, 201)
	l.viewer = l.login("reader", v)
	return l
}
func (l *lab) install() {
	h, err := New(l.config)
	must(l.t, err)
	l.handler = h
}
func (l *lab) login(name, pass string) *http.Cookie {
	return l.send(nil, "POST", "/api/session", object{"name": name, "password": pass}, 200).Result().Cookies()[0]
}
func req(c *http.Cookie, method, path string, body any) *http.Request {
	b, _ := json.Marshal(body)
	r := httptest.NewRequest(method, origin+path, strings.NewReader(string(b)))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Origin", origin)
	if c != nil {
		r.AddCookie(c)
	}
	return r
}
func (l *lab) send(c *http.Cookie, method, path string, body any, status int) *httptest.ResponseRecorder {
	l.t.Helper()
	w := httptest.NewRecorder()
	l.handler.ServeHTTP(w, req(c, method, path, body))
	if w.Code != status {
		l.t.Fatalf("%s got %d want %d", path, w.Code, status)
	}
	return w
}
func (l *lab) query(c *http.Cookie, id string, body any, status int) object {
	l.t.Helper()
	op := l.api[id]
	w := l.send(c, op.Method, op.Path, body, status)
	must(l.t, op.CheckResponse(status, w.Header(), w.Body.Bytes()))
	var out object
	must(l.t, json.Unmarshal(w.Body.Bytes(), &out))
	return out
}
func (l *lab) body() object { return object{"range": span{l.start, l.start.Add(time.Hour)}} }
func (l *lab) add(i int, octets uint64) {
	w := summary.Window{End: l.start.Add(time.Duration(i+1) * time.Minute), Seconds: 60}
	w.Counts[12] = octets
	n, _, err := l.store.Add(context.Background(), source, []summary.Window{w}, nil)
	must(l.t, err)
	if n != 1 {
		l.t.Fatal("fixture not inserted")
	}
}

func TestPrincipal(t *testing.T) {
	l := setup(t, nil)
	check := func(cookie *http.Cookie, want error) {
		l.config.Auth.Protect(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			id, role, err := l.config.Auth.Principal(r.Context())
			if !errors.Is(err, want) {
				t.Fatalf("principal error %v", err)
			}
			if want == nil {
				if id != l.adminID || role != auth.Admin {
					t.Fatal("wrong principal")
				}
			} else if id != "" || role != "" {
				t.Fatal("leaked principal")
			}
		})).ServeHTTP(httptest.NewRecorder(), req(cookie, "GET", "/", nil))
	}
	check(nil, auth.ErrSignedOut)
	check(l.admin, nil)
	pass := rand.Text()
	_, err := l.accounts.Recover("operator", pass)
	must(t, err)
	check(l.admin, auth.ErrSignedOut)
	c := l.login("operator", pass)
	l.send(c, "DELETE", "/api/session", nil, 204)
	check(c, auth.ErrSignedOut)
	c = l.login("operator", pass)
	must(t, os.WriteFile(l.path, []byte("{"), 0600))
	check(c, auth.ErrUnavailable)
}

type neverRead struct{}

func (neverRead) Read([]byte) (int, error) { panic("body read before authorization") }
func (neverRead) Close() error             { return nil }

type historyProbe struct {
	History
	check func(context.Context) error
}

func (p historyProbe) Status(ctx context.Context, s string) (summary.Status, error) {
	if err := p.check(ctx); err != nil {
		return summary.Status{}, err
	}
	return p.History.Status(ctx, s)
}

func TestAccessBeforeBodyAndStorage(t *testing.T) {
	l := setup(t, nil)
	for c, state := range map[*http.Cookie]string{l.viewer: "not_permitted", l.admin: "disabled"} {
		status := l.query(c, "getStatus", nil, 200)
		for _, k := range []string{"rankings", "flows", "entities", "identity", "export"} {
			if status["capabilities"].(object)[k] != state {
				t.Fatal(k, state)
			}
		}
		if status["retention"].(object)["detail_seconds"] != nil {
			t.Fatal("revealed retention")
		}
	}
	l.config.History = historyProbe{l.store, func(context.Context) error { t.Fatal("backend accessed"); return nil }}
	l.install()
	for _, id := range []string{"queryFlows", "queryRankings", "queryEntity"} {
		op := l.api[id]
		for _, c := range []*http.Cookie{nil, l.admin, l.viewer} {
			r := req(c, "POST", op.Path, nil)
			r.Body = neverRead{}
			w := httptest.NewRecorder()
			l.handler.ServeHTTP(w, r)
			want := 403
			if c == nil {
				want = 401
			}
			if w.Code != want || want == 403 && w.Body.String() != "{\"error\":\"forbidden\"}\n" {
				t.Fatal("denial mismatch")
			}
			must(t, op.CheckResponse(w.Code, w.Header(), w.Body.Bytes()))
		}
	}
}

func TestSummarySnapshot(t *testing.T) {
	l := setup(t, nil)
	body := l.body()
	if l.query(l.viewer, "queryWindows", body, 200)["coverage"].(object)["state"] != "none" {
		t.Fatal("empty range")
	}
	l.add(0, 0)
	idle := l.query(l.admin, "queryWindows", object{"range": span{l.start, l.start.Add(time.Minute)}}, 200)
	if idle["freshness"].(object)["state"] != "stale" {
		t.Fatal("expected stale data")
	}
	if idle["coverage"].(object)["state"] != "complete" || idle["totals"].(object)["counts"].(object)["octets"] != "0" {
		t.Fatal("idle range")
	}
	l.add(2, ^uint64(0))
	l.add(3, 5)
	body["limit"] = 1
	first := l.query(l.viewer, "queryWindows", body, 200)
	if first["coverage"].(object)["state"] != "partial" || first["totals"].(object)["counts"].(object)["octets"] != "18446744073709551620" {
		t.Fatal("gap or sum")
	}
	body["cursor"] = first["next_cursor"]
	l.add(1, 10)
	next := l.query(l.viewer, "queryWindows", body, 200)
	if next["rows"].([]any)[0].(object)["start_utc"] != utc(l.start.Add(2*time.Minute)) {
		t.Fatal("late arrival shifted page")
	}
	if l.query(l.admin, "queryWindows", body, 400)["error"] != "invalid_cursor" {
		t.Fatal("account binding")
	}
	body["limit"] = 2
	l.query(l.viewer, "queryWindows", body, 400)
	delete(body, "cursor")
	body["bucket_seconds"] = 300
	b := l.query(l.viewer, "queryWindows", body, 200)
	if b["rows"].([]any)[0].(object)["windows"] != float64(4) {
		t.Fatal("bucket")
	}
	body["source_id"] = strings.Repeat("f", 32)
	if l.query(l.viewer, "queryWindows", body, 200)["coverage"].(object)["state"] != "none" {
		t.Fatal("unknown source")
	}
}

func TestFailureDeadlineAndRevocation(t *testing.T) {
	l := setup(t, nil)
	l.config.History = historyProbe{l.store, func(ctx context.Context) error { return errors.New("sensitive backend error") }}
	l.install()
	if l.query(l.viewer, "queryWindows", l.body(), 503)["error"] != "unavailable" {
		t.Fatal("backend error")
	}
	l.config.Timeout = 50 * time.Millisecond
	l.config.History = historyProbe{l.store, func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }}
	l.install()
	l.query(l.admin, "queryWindows", l.body(), 504)
	l.config.Timeout = 5 * time.Second
	l.config.History = historyProbe{l.store, func(ctx context.Context) error {
		_, err := l.accounts.Recover("operator", rand.Text())
		return err
	}}
	l.install()
	l.query(l.admin, "queryWindows", l.body(), 401)
}
