package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"testing"
	"time"
)

// Real loopback TLS on both hops, without site certificates or network setup.
// The frontend overwrites user-supplied forwarding headers and preserves Host.
func TestAggregateProxyTrial(t *testing.T) {
	args, pass, end := trial(t)
	t.Setenv("FLOWWATCH_FLOW_OUTPUT", "off")
	t.Setenv("FLOWWATCH_DETAIL_STORAGE", "off")
	args = append(args, "-listen", "127.0.0.1:8443", "-proxy", "127.0.0.1")
	check(t, run(args, func(s *http.Server, _, _ string) error {
		api := httptest.NewTLSServer(s.Handler)
		defer api.Close()
		target, err := url.Parse(api.URL)
		check(t, err)
		front := httptest.NewTLSServer(&httputil.ReverseProxy{
			Transport: api.Client().Transport,
			Rewrite: func(r *httputil.ProxyRequest) {
				r.SetURL(target)
				r.Out.Host = r.In.Host
				ip, _, _ := net.SplitHostPort(r.In.RemoteAddr)
				r.Out.Header.Set("X-Forwarded-For", ip)
			},
		})
		defer front.Close()
		cookie := (*http.Cookie)(nil)
		call := func(path string, body any, want int) []byte {
			t.Helper()
			b, err := json.Marshal(body)
			check(t, err)
			method := "POST"
			if body == nil {
				method = "GET"
			}
			r, err := http.NewRequestWithContext(t.Context(), method, front.URL+path, bytes.NewReader(b))
			check(t, err)
			r.Host = "trial.invalid:8443"
			r.Header.Set("Origin", browser)
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("X-Forwarded-For", "spoof, multiple")
			if cookie != nil {
				r.AddCookie(cookie)
			}
			res, err := front.Client().Do(r)
			check(t, err)
			defer res.Body.Close()
			if res.StatusCode != want || res.Header.Get("Cache-Control") != "no-store" {
				t.Fatalf("proxy %s returned %d", path, res.StatusCode)
			}
			if path == "/api/session" {
				cookie = res.Cookies()[0]
				if !cookie.Secure || !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode {
					t.Fatal("session cookie")
				}
			}
			data, err := io.ReadAll(res.Body)
			check(t, err)
			return data
		}
		call("/api/v1/status", nil, 401)
		call("/api/session", map[string]string{"name": "operator", "password": pass}, 200)
		call("/api/v1/status", nil, 200)
		q := map[string]any{"range": map[string]time.Time{"from_utc": end.Add(-time.Minute), "to_utc": end}}
		call("/api/v1/flows/query", q, 403)
		b := call("/api/v1/windows/query", q, 200)
		var reply struct {
			Totals struct{ Counts map[string]string }
		}
		check(t, json.Unmarshal(b, &reply))
		if reply.Totals.Counts["records"] != "1000" {
			t.Fatal("incomplete summary")
		}
		return nil
	}))
}
