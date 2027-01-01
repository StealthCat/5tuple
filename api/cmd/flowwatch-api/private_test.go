package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/StealthCat/FlowWatch/api/auth"
	"github.com/StealthCat/FlowWatch/services/summary"
)

const (
	browser = "https://trial.invalid:8443"
	proxyIP = "10.12.0.2"
	listen  = "10.12.0.3:8443"
	source  = "00000000000000000000000000000001"
)

func TestPrivateOptions(t *testing.T) {
	for _, tc := range [][3]string{
		{"0.0.0.0:8443", browser, proxyIP}, {"[::]:443", browser, proxyIP}, {"192.0.2.1:443", browser, proxyIP},
		{"[2001:db8::1]:443", browser, proxyIP}, {listen, "", proxyIP}, {listen, browser, ""},
		{listen, browser, "127.0.0.1"}, {listen, browser, "192.0.2.1"}, {listen, browser, "10.0.0.1,10.0.0.2"},
		{listen, "http://trial.invalid", proxyIP}, {listen, browser + "/", proxyIP}, {listen, browser + "?a", proxyIP},
		{listen, "https://user@trial.invalid", proxyIP}, {listen, "https://*.invalid", proxyIP}, {listen, "https://0.0.0.0", proxyIP},
	} {
		if _, _, _, err := network(tc[0], tc[1], tc[2]); err == nil {
			t.Fatal("unsafe network configuration")
		}
	}
	for _, tc := range [][3]string{{listen, browser, proxyIP}, {"[fd00::3]:443", "https://[fd00::4]", "fd00::2"}} {
		if _, _, _, err := network(tc[0], tc[1], tc[2]); err != nil {
			t.Fatal(err)
		}
	}
}

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func trial(t *testing.T) ([]string, string, time.Time) {
	t.Helper()
	dir := t.TempDir()
	file := filepath.Join(dir, "history.db")
	db, err := summary.Create(file, summary.Policy{Retention: 24 * time.Hour, MaxWindows: 100})
	check(t, err)
	now := time.Now().UTC().Truncate(time.Minute)
	w := summary.Window{End: now, Seconds: 60}
	w.Counts[0], w.Counts[6] = 1000, 1000
	n, _, err := db.Add(context.Background(), source, []summary.Window{w}, nil)
	check(t, err)
	if n != 1 {
		t.Fatal("missing aggregate fixture")
	}
	check(t, db.Close())
	accountFile := filepath.Join(dir, "accounts.json")
	password := rand.Text()
	_, err = auth.OpenAccounts(accountFile).Bootstrap("operator", password)
	check(t, err)
	return []string{"-contracts", "../../../contracts/api", "-history", file, "-summary-retention", "24h",
		"-source", source, "-accounts", accountFile, "-cert", "trial.crt", "-key", "trial.key",
		"-listen", listen, "-origin", browser, "-proxy", proxyIP}, password, now
}

func request(t *testing.T, h http.Handler, client, path string, body any, cookie *http.Cookie, want int) *httptest.ResponseRecorder {
	t.Helper()
	b, err := json.Marshal(body)
	check(t, err)
	method := "POST"
	if body == nil {
		method = "GET"
	}
	r := httptest.NewRequest(method, browser+path, bytes.NewReader(b))
	r.RemoteAddr = proxyIP + ":4321"
	r.Header.Set("X-Forwarded-For", client)
	r.Header.Set("Origin", browser)
	r.Header.Set("Content-Type", "application/json")
	if cookie != nil {
		r.AddCookie(cookie)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != want || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("%s returned %d, expected %d with no-store", path, w.Code, want)
	}
	return w
}

func TestProxyIsolationAndClientLimits(t *testing.T) {
	t.Setenv("FLOWWATCH_FLOW_OUTPUT", "off")
	args, password, _ := trial(t)
	check(t, run(args, func(s *http.Server, cert, key string) error {
		if s.Addr != listen || s.TLSConfig == nil {
			t.Fatal("listener")
		}
		for _, edit := range []func(*http.Request){
			func(r *http.Request) { r.RemoteAddr = "10.12.0.9:1234" },
			func(r *http.Request) { r.Host = "elsewhere.invalid" },
			func(r *http.Request) { r.TLS = nil },
			func(r *http.Request) { r.Header.Set("Origin", "https://elsewhere.invalid") },
			func(r *http.Request) { r.Header.Del("X-Forwarded-For") },
			func(r *http.Request) { r.Header.Set("X-Forwarded-For", "192.0.2.1, 192.0.2.2") },
			func(r *http.Request) { r.Header.Add("X-Forwarded-For", "192.0.2.3") },
		} {
			r := httptest.NewRequest("GET", browser+"/api/v1/status", nil)
			r.RemoteAddr = proxyIP + ":4321"
			r.Header.Set("X-Forwarded-For", "192.0.2.1")
			edit(r)
			w := httptest.NewRecorder()
			s.Handler.ServeHTTP(w, r)
			if w.Code != 403 || w.Header().Get("Cache-Control") != "no-store" {
				t.Fatal("proxy boundary")
			}
		}
		for i := range 10 {
			request(t, s.Handler, "192.0.2.1", "/api/session", map[string]string{"name": fmt.Sprintf("unknown%d", i), "password": "invalid"}, nil, 401)
		}
		login := map[string]string{"name": "operator", "password": password}
		request(t, s.Handler, "192.0.2.1", "/api/session", login, nil, 429)
		request(t, s.Handler, "192.0.2.2", "/api/session", login, nil, 200)
		return nil
	}))
}

func unset(t *testing.T, k string) {
	t.Helper()
	t.Setenv(k, "")
	check(t, os.Unsetenv(k))
}

func TestMountedPassword(t *testing.T) {
	t.Setenv("FLOWWATCH_FLOW_OUTPUT", "on")
	t.Setenv("FLOWWATCH_DETAIL_STORAGE", "on")
	t.Setenv("FLOWWATCH_READ_USER", "reader")
	t.Setenv("FLOWWATCH_READ_PASSWORD", "private-marker")
	t.Setenv("FLOWWATCH_READ_PASSWORD_FILE", filepath.Join(t.TempDir(), "private-marker"))
	endpoint := "http://127.0.0.1:8123"
	denied := func() {
		t.Helper()
		_, err := detail(endpoint, "", 24*time.Hour)
		if err != errDetail {
			t.Fatal("missing fixed secret error")
		}
	}
	denied()
	unset(t, "FLOWWATCH_READ_PASSWORD")
	denied()
	path := os.Getenv("FLOWWATCH_READ_PASSWORD_FILE")
	for _, content := range []string{"", "  ", "two\nlines", strings.Repeat("x", 4097)} {
		check(t, os.WriteFile(path, []byte(content), 0600))
		denied()
	}
	unset(t, "FLOWWATCH_READ_PASSWORD_FILE")
	denied()
	t.Setenv("FLOWWATCH_READ_PASSWORD", rand.Text())
	_, err := detail(endpoint, "", 24*time.Hour)
	check(t, err)
}

func TestTrialGatesAndRedaction(t *testing.T) {
	const recordToken = "synthetic-local-token"
	args, pass, now := trial(t)
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(old)
	unset(t, "FLOWWATCH_DETAIL_RECORD")
	var calls, transport atomic.Int32
	dbSecret := rand.Text()
	const marker = "synthetic-private-marker"
	db := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		transport.Add(1)
		user, pw, ok := r.BasicAuth()
		if !ok || user != "reader" || pw != dbSecret || r.TLS == nil || r.RequestURI != "/" {
			t.Error("bad upstream transport")
		}
		if strings.Contains(r.FormValue("query"), "FROM flowwatch.read_policy") {
			fmt.Fprintf(w, "1\t24\t%d\t1798735491000000001\n", time.Now().Add(-24*time.Hour).Unix())
			return
		}
		if calls.Add(1) > 1 {
			http.Error(w, marker, 503)
		}
	}))
	db.Config.ErrorLog = log.New(io.Discard, "", 0)
	db.StartTLS()
	defer db.Close()
	dir := t.TempDir()
	ca, path := filepath.Join(dir, "ca.pem"), filepath.Join(dir, "password")
	writeGrant := func(state string, revision uint64) {
		since, withdrawn := int64(1700000000000), int64(0)
		if state == "withdrawn" || state == "off" {
			revision, since, withdrawn = 0, 0, 1700000000001
		}
		b := []byte(fmt.Sprintf(`{"version":1,"state":%q,"revision":%d,"enabled_since_ms":%d,"withdrawn_at_ms":%d,"token":%q}`+"\n", state, revision, since, withdrawn, recordToken))
		next := filepath.Join(dir, "next")
		check(t, os.WriteFile(next, b, 0644))
		check(t, os.Rename(next, filepath.Join(dir, "detail.json")))
	}
	t.Setenv("FLOWWATCH_READ_USER", "reader")
	unset(t, "FLOWWATCH_READ_PASSWORD")
	t.Setenv("FLOWWATCH_READ_PASSWORD_FILE", path)
	args = append(args, "-detail-url", db.URL, "-detail-ca", ca, "-detail-retention", "24h")
	for _, gates := range [][2]string{{"off", "off"}, {"on", "off"}, {"off", "on"}, {"true", "on"}, {"on", "on"}} {
		t.Setenv("FLOWWATCH_FLOW_OUTPUT", gates[0])
		t.Setenv("FLOWWATCH_DETAIL_STORAGE", gates[1])
		enabled := gates == [2]string{"on", "on"}
		if enabled {
			check(t, os.WriteFile(path, []byte(dbSecret+"\r\n"), 0600))
			check(t, os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: db.Certificate().Raw}), 0600))
			// An absent mount must not prevent independently authorized summaries.
			check(t, run(args, func(s *http.Server, _, _ string) error {
				login := request(t, s.Handler, "192.0.2.5", "/api/session", map[string]string{"name": "operator", "password": pass}, nil, 200)
				admin := login.Result().Cookies()[0]
				status := request(t, s.Handler, "192.0.2.5", "/api/v1/status", nil, admin, 200)
				if !strings.Contains(status.Body.String(), `"flows":"unavailable"`) {
					t.Fatal("unverified detail advertised")
				}
				q := map[string]any{"range": map[string]time.Time{"from_utc": now.Add(-time.Minute), "to_utc": now}}
				request(t, s.Handler, "192.0.2.5", "/api/v1/flows/query", q, admin, 503)
				request(t, s.Handler, "192.0.2.5", "/api/v1/windows/query", q, admin, 200)
				if transport.Load() != 0 {
					t.Fatal("unverified detail reached transport")
				}
				return nil
			}))
			t.Setenv("FLOWWATCH_DETAIL_RECORD", dir)
			writeGrant("enabled", 1798735491000000001)
		}
		check(t, run(args, func(s *http.Server, _, _ string) error {
			call := func(path string, body any, cookie *http.Cookie, want int) *httptest.ResponseRecorder {
				return request(t, s.Handler, "192.0.2.5", path, body, cookie, want)
			}
			login := func(name, password string) *http.Cookie {
				return call("/api/session", map[string]string{"name": name, "password": password}, nil, 200).Result().Cookies()[0]
			}
			admin := login("operator", pass)
			checkState := func(c *http.Cookie, want string) {
				var status struct{ Capabilities map[string]string }
				check(t, json.Unmarshal(call("/api/v1/status", nil, c, 200).Body.Bytes(), &status))
				for _, k := range []string{"rankings", "flows", "entities"} {
					if status.Capabilities[k] != want {
						t.Fatal(k, want)
					}
				}
			}
			q := map[string]any{"range": map[string]time.Time{"from_utc": now.Add(-time.Minute), "to_utc": now}}
			const flows = "/api/v1/flows/query"
			call(flows, q, nil, 401)
			if enabled {
				checkState(admin, "unavailable")
				viewerPass := rand.Text()
				call("/api/accounts", map[string]string{"name": "reader", "role": "viewer", "password": viewerPass}, admin, 201)
				viewer := login("reader", viewerPass)
				checkState(viewer, "not_permitted")
				call(flows, q, viewer, 403)
				// A matching legacy file cannot substitute for the grant service.
				got := call(flows, q, admin, 503)
				if strings.Contains(got.Body.String(), marker) || transport.Load() != 0 {
					t.Fatal("upstream failure or leakage")
				}
				// Adjacent values above 2^53 must never compare equal.
				writeGrant("enabled", 1798735491000000000)
				checkState(admin, "unavailable")
				call(flows, q, admin, 503)
				if transport.Load() != 0 {
					t.Fatal("stale revision sent data request")
				}
				before := transport.Load()
				for _, state := range []string{"changing", "withdrawn", "off"} {
					writeGrant(state, 1798735491000000001)
					checkState(admin, "unavailable")
					call(flows, q, admin, 503)
				}
				if transport.Load() != before {
					t.Fatal("withdrawal reached backend")
				}
			} else {
				checkState(admin, "disabled")
				call(flows, q, admin, 403)
				if calls.Load() != 0 {
					t.Fatal("storage contacted while disabled")
				}
			}
			var summary struct {
				Totals struct{ Counts map[string]string }
			}
			check(t, json.Unmarshal(call("/api/v1/windows/query", q, admin, 200).Body.Bytes(), &summary))
			if summary.Totals.Counts["records"] != "1000" {
				t.Fatal("aggregate total")
			}
			return nil
		}))
	}
	for _, v := range []string{marker, pass, dbSecret, path, recordToken, dir, "192.0.2.5", "operator", "reader", source} {
		if strings.Contains(logs.String(), v) {
			t.Fatal("private marker in audit log")
		}
	}
}
