package main

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/StealthCat/FlowWatch/api/alerts"
)

// The alert routes on the assembled API: real sign-in, history and state file, behind the same proxy check.
func TestAlertRoutes(t *testing.T) {
	t.Setenv("FLOWWATCH_FLOW_OUTPUT", "off")
	t.Setenv("FLOWWATCH_DETAIL_STORAGE", "off")
	args, pass, _ := trial(t)
	dir := t.TempDir()
	check(t, os.Chmod(dir, 0o700))
	rules, state := filepath.Join(dir, "rules.json"), filepath.Join(dir, "alerts.json")
	check(t, os.WriteFile(rules, []byte(`{"version":1,"rules":[{"id":"000000000000000000000000000000a1","source_id":"`+source+`","kind":"decode","threshold":0.2,"hold_seconds":0,"severity":"","enabled":true}]}`), 0o600))

	type answer struct {
		Evaluation struct{ State, Reason string }
		Can        struct{ Triage bool }
		Rules      []struct{ Revision int64 }
	}
	var h http.Handler
	call := func(cookie *http.Cookie, origin, method, path string, body any) *httptest.ResponseRecorder {
		t.Helper()
		b, err := json.Marshal(body)
		check(t, err)
		r := httptest.NewRequest(method, browser+path, bytes.NewReader(b))
		r.RemoteAddr = proxyIP + ":4000"
		r.Header.Set("X-Forwarded-For", "10.9.0.1")
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", origin)
		if cookie != nil {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("the answer may be cached")
		}
		return w
	}
	want := func(w *httptest.ResponseRecorder, code int) []byte {
		t.Helper()
		if w.Code != code {
			t.Fatalf("%d %s, want %d", w.Code, w.Body, code)
		}
		return w.Body.Bytes()
	}
	login := func(name, pass string) *http.Cookie {
		t.Helper()
		w := call(nil, browser, "POST", "/api/session", map[string]string{"name": name, "password": pass})
		want(w, 200)
		return w.Result().Cookies()[0]
	}
	list := func(c *http.Cookie) (a answer) {
		t.Helper()
		check(t, json.Unmarshal(want(call(c, browser, "GET", "/api/alerts", nil), 200), &a))
		return
	}
	serve := func(then func()) func(*http.Server, string, string) error {
		return func(s *http.Server, _, _ string) error { h = s.Handler; then(); return nil }
	}
	never := serve(func() { t.Fatal("started") })

	// Without the flags there are no such routes, and everything else is as before.
	check(t, run(args, serve(func() {
		admin := login("operator", pass)
		want(call(admin, browser, "GET", "/api/alerts", nil), 404)
		want(call(admin, browser, "GET", "/api/v1/status", nil), 200)
	})))
	for _, partial := range [][]string{{"-alert-rules", rules}, {"-alert-state", state}} {
		if err := run(append(args[:len(args):len(args)], partial...), never); err == nil || !strings.Contains(err.Error(), "both") {
			t.Fatal(err)
		}
	}
	on := append(args[:len(args):len(args)], "-alert-rules", rules, "-alert-state", state)
	if run(append(args[:len(args):len(args)], "-alert-rules", state, "-alert-state", state), never) == nil {
		t.Fatal("no rules")
	}

	limits := map[string]any{"rule_id": "000000000000000000000000000000a1", "threshold": .1, "hold_seconds": 0}
	// Without a state the API runs, says so, and does not make one.
	check(t, run(on, serve(func() {
		admin := login("operator", pass)
		if a := list(admin); a.Evaluation.State != "suspended" || a.Evaluation.Reason != "state_missing" {
			t.Fatal(a)
		}
		change := map[string]any{"revision": 1}
		for k, v := range limits {
			change[k] = v
		}
		want(call(admin, browser, "POST", "/api/alerts/rules", change), 503)
		want(call(admin, browser, "GET", "/api/v1/status", nil), 200)
	})))
	if _, err := os.Stat(state); err == nil {
		t.Fatal("made a state by itself")
	}

	check(t, alerts.Create(state))
	viewerPass := rand.Text()
	check(t, run(on, serve(func() {
		admin := login("operator", pass)
		var made struct{ ID string }
		check(t, json.Unmarshal(want(call(admin, browser, "POST", "/api/accounts", map[string]string{"name": "reader", "role": "viewer", "password": viewerPass}), 201), &made))
		viewer := login("reader", viewerPass)
		if a := list(admin); a.Evaluation.State != "running" || !a.Can.Triage || len(a.Rules) != 1 {
			t.Fatal(a)
		}
		if a := list(viewer); a.Can.Triage {
			t.Fatal(a)
		}
		want(call(nil, browser, "GET", "/api/alerts", nil), 401)
		for _, path := range []string{"actions", "maintenance", "preview", "rules"} {
			path = "/api/alerts/" + path
			want(call(nil, browser, "POST", path, limits), 401)
			want(call(viewer, browser, "POST", path, limits), 403)
			want(call(admin, "https://other.invalid", "POST", path, limits), 403)
			want(call(admin, browser, "GET", path, nil), 405)
		}
		want(call(admin, browser, "POST", "/api/alerts/preview", limits), 200)
		change := map[string]any{"revision": list(admin).Rules[0].Revision}
		for k, v := range limits {
			change[k] = v
		}
		want(call(admin, browser, "POST", "/api/alerts/rules", change), 200)
		want(call(admin, browser, "POST", "/api/alerts/rules", change), 409)

		// A disabled account and an ended session lose the routes at once.
		want(call(admin, browser, "PATCH", "/api/accounts/"+made.ID, map[string]any{"disabled": true}), 200)
		want(call(viewer, browser, "GET", "/api/alerts", nil), 401)
		want(call(admin, browser, "DELETE", "/api/session", nil), 204)
		want(call(admin, browser, "GET", "/api/alerts", nil), 401)
		want(call(admin, browser, "POST", "/api/alerts/preview", limits), 401)
	})))

	// The limit set in the inbox is still there after a restart, and the file was released.
	check(t, run(on, serve(func() {
		b := want(call(login("operator", pass), browser, "GET", "/api/alerts", nil), 200)
		if !bytes.Contains(b, []byte(`"threshold":0.1`)) {
			t.Fatal(string(b))
		}
	})))
}

// Alerts have their own history handle. Neither side can take the other's place.
func TestAlertsAndOverviewDoNotBlockEachOther(t *testing.T) {
	t.Setenv("FLOWWATCH_FLOW_OUTPUT", "off")
	t.Setenv("FLOWWATCH_DETAIL_STORAGE", "off")
	args, pass, end := trial(t)
	dir := t.TempDir()
	check(t, os.Chmod(dir, 0o700))
	rules, state := filepath.Join(dir, "rules.json"), filepath.Join(dir, "alerts.json")
	check(t, os.WriteFile(rules, []byte(`{"version":1,"rules":[{"id":"000000000000000000000000000000a1","source_id":"`+source+`","kind":"decode","threshold":0.2,"hold_seconds":0,"severity":"","enabled":true}]}`), 0o600))
	check(t, alerts.Create(state))
	check(t, run(append(args, "-alert-rules", rules, "-alert-state", state), func(s *http.Server, _, _ string) error {
		send := func(c *http.Cookie, method, path string, body io.Reader) *httptest.ResponseRecorder {
			r := httptest.NewRequest(method, browser+path, body)
			r.RemoteAddr = proxyIP + ":4000"
			r.Header.Set("X-Forwarded-For", "10.9.0.1")
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("Origin", browser)
			if c != nil {
				r.AddCookie(c)
			}
			w := httptest.NewRecorder()
			s.Handler.ServeHTTP(w, r)
			return w
		}
		text := func(v any) io.Reader { b, _ := json.Marshal(v); return bytes.NewReader(b) }
		w := send(nil, "POST", "/api/session", text(map[string]string{"name": "operator", "password": pass}))
		admin := w.Result().Cookies()[0]

		// Four summary requests hold every summary place with bodies that never end.
		var writers []*io.PipeWriter
		finished := make(chan int, 4)
		for range 4 {
			r, w := io.Pipe()
			writers = append(writers, w)
			go func() { finished <- send(admin, "POST", "/api/v1/windows/query", r).Code }()
			_, err := w.Write([]byte("{")) // returns once the handler reads
			check(t, err)
		}
		if code := send(admin, "GET", "/api/v1/status", nil).Code; code != 429 {
			t.Fatal("the summary places are not full:", code)
		}
		if code := send(admin, "GET", "/api/alerts", nil).Code; code != 200 {
			t.Fatal(code)
		}
		if w := send(admin, "POST", "/api/alerts/preview", text(map[string]any{"rule_id": "000000000000000000000000000000a1", "threshold": .1, "hold_seconds": 0})); w.Code != 200 {
			t.Fatal(w.Code, w.Body)
		}
		for _, w := range writers {
			w.Close()
			if code := <-finished; code != 400 {
				t.Fatal(code)
			}
		}

		// Many previews at once. Some may be refused, and the overview still gets its answers.
		codes := make(chan int, 30)
		for range cap(codes) {
			go func() {
				codes <- send(admin, "POST", "/api/alerts/preview", text(map[string]any{"rule_id": "000000000000000000000000000000a1", "threshold": .1, "hold_seconds": 0})).Code
			}()
		}
		q := map[string]any{"range": map[string]time.Time{"from_utc": end.Add(-time.Minute), "to_utc": end}}
		for range 5 {
			if w := send(admin, "POST", "/api/v1/windows/query", text(q)); w.Code != 200 {
				t.Fatal(w.Code, w.Body)
			}
		}
		for range cap(codes) {
			if code := <-codes; code != 200 && code != 429 {
				t.Fatal(code)
			}
		}
		return nil
	}))
}
