package main

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// Run an account mutation after the first permission check, while decoding.
type delayedBody struct {
	io.Reader
	before func()
}

func (b *delayedBody) Read(p []byte) (int, error) {
	if b.before != nil {
		f := b.before
		b.before = nil
		f()
	}
	return b.Reader.Read(p)
}

func TestSavedViewRoutes(t *testing.T) {
	const path = "/api/saved-views"
	const client = "10.9.0.8"
	type fields = map[string]any
	args, password, now := trial(t)
	args = append(args, "-detail-url", "http://127.0.0.1:8123", "-detail-retention", "2h")
	t.Setenv("FLOWWATCH_FLOW_OUTPUT", "on")
	t.Setenv("FLOWWATCH_DETAIL_STORAGE", "off")
	t.Setenv("FLOWWATCH_READ_USER", "reader")
	t.Setenv("FLOWWATCH_READ_PASSWORD", rand.Text())
	unset(t, "FLOWWATCH_READ_PASSWORD_FILE")
	enabled := append(args[:len(args):len(args)], "-saved-views")
	if run(enabled, func(*http.Server, string, string) error { t.Fatal("started without detail"); return nil }) == nil {
		t.Fatal("missing gate")
	}
	t.Setenv("FLOWWATCH_DETAIL_STORAGE", "on")
	t.Setenv("FLOWWATCH_FLOW_OUTPUT", "off")
	if run(enabled, func(*http.Server, string, string) error { t.Fatal("started without output"); return nil }) == nil {
		t.Fatal("missing output gate")
	}
	t.Setenv("FLOWWATCH_FLOW_OUTPUT", "on")
	var h http.Handler
	serve := func(test func()) func(*http.Server, string, string) error {
		return func(s *http.Server, _, _ string) error { h = s.Handler; test(); return nil }
	}
	login := func(name, pass string) *http.Cookie {
		return request(t, h, client, "/api/session", fields{"name": name, "password": pass}, nil, 200).Result().Cookies()[0]
	}
	list := fields{"action": "list"}
	check(t, run(args, serve(func() { request(t, h, client, path, list, login("operator", password), 404) })))
	call := func(c *http.Cookie, action fields, status int) string {
		return request(t, h, client, path, action, c, status).Body.String()
	}
	send := func(c *http.Cookie, origin, method, url string, body io.Reader, want int) string {
		t.Helper()
		r := httptest.NewRequest(method, browser+url, body)
		r.RemoteAddr = proxyIP + ":4321"
		r.Header.Set("X-Forwarded-For", client)
		r.Header.Set("Origin", origin)
		r.Header.Set("Content-Type", "application/json")
		r.AddCookie(c)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s got %d, want %d with no-store", method, w.Code, want)
		}
		return w.Body.String()
	}
	var get fields
	check(t, run(enabled, serve(func() {
		admin := login("operator", password)
		request(t, h, client, "/api/alerts", nil, admin, 404)
		call(nil, list, 401)
		request(t, h, client, path, nil, admin, 405)
		request(t, h, client, path+"?id=anything", list, admin, 403)
		send(admin, "https://other.invalid", "POST", path, strings.NewReader(`{"action":"list"}`), 403)
		pass := rand.Text()
		var peer struct{ ID string }
		check(t, json.Unmarshal(request(t, h, client, "/api/accounts", fields{"name": "second", "password": pass, "role": "admin"}, admin, 201).Body.Bytes(), &peer))
		other := login("second", pass)
		view := fields{"version": 1, "name": "Morning", "minutes": 15, "columns": []string{"protocol", "src_addr"}, "filter": fields{"sql": "bad"}}
		save := fields{"action": "save", "view": view}
		call(admin, save, 400)
		view["filter"] = fields{"address": []string{"192.0.2.1"}}
		view["end_utc"] = now.Add(-3 * time.Hour)
		call(admin, save, 400)
		view["end_utc"] = now
		var item struct {
			ID      string
			Expires time.Time
		}
		check(t, json.Unmarshal([]byte(call(admin, save, 201)), &item))
		if b, err := hex.DecodeString(item.ID); err != nil || len(b) != 16 || !item.Expires.Equal(now.Add(105*time.Minute)) {
			t.Fatal("key or fixed retention")
		}
		get = fields{"action": "get", "id": item.ID}
		if !strings.Contains(call(admin, get, 200), "192.0.2.1") || strings.Contains(call(admin, list, 200), "192.0.2.1") {
			t.Fatal("private definition")
		}
		if call(other, list, 200) != "[]\n" {
			t.Fatal("shared list")
		}
		view["end_utc"] = nil
		var rolling struct {
			ID      string
			Expires time.Time
		}
		check(t, json.Unmarshal([]byte(call(other, save, 201)), &rolling))
		if rolling.ID == item.ID || time.Until(rolling.Expires) > 2*time.Hour || time.Until(rolling.Expires) < 119*time.Minute {
			t.Fatal("rolling expiry")
		}
		for _, action := range []string{"get", "rename", "delete"} {
			if call(other, fields{"action": action, "id": item.ID, "name": "other"}, 404) != "" {
				t.Fatal("owner disclosed")
			}
		}
		own := fields{"action": "get", "id": rolling.ID}
		call(other, own, 200)
		change := func(body string) {
			send(admin, browser, "PATCH", "/api/accounts/"+peer.ID, strings.NewReader(body), 200)
		}
		change(`{"role":"admin","disabled":false}`)
		send(admin, browser, "PATCH", "/api/accounts/"+peer.ID, strings.NewReader(`{"role":"invalid"}`), 400)
		call(other, own, 200)
		delayed := func(command fields, status int, during func()) {
			t.Helper()
			payload, err := json.Marshal(command)
			check(t, err)
			body := &delayedBody{bytes.NewReader(payload), during}
			if send(other, browser, "POST", path, body, status) != "" || body.before != nil {
				t.Fatal("expected empty denial after reading body")
			}
		}
		before := call(other, list, 200)
		definition := call(other, own, 200)
		unchanged := func() {
			t.Helper()
			if call(other, list, 200) != before || call(other, own, 200) != definition {
				t.Fatal("owner's saved view changed")
			}
		}
		// Verified password change renews this session and preserves the view.
		next := rand.Text()
		request(t, h, client, "/api/session/password", fields{"current": rand.Text(), "new": next}, other, 403)
		unchanged()
		changed := request(t, h, client, "/api/session/password", fields{"current": pass, "new": next}, other, 200)
		other = changed.Result().Cookies()[0]
		unchanged()

		// An admin can also PATCH their own password without supplying the
		// current one. This ends the session but is not another admin's reset.
		next = rand.Text()
		patch, err := json.Marshal(fields{"password": next})
		check(t, err)
		send(other, browser, "PATCH", "/api/accounts/"+peer.ID, bytes.NewReader(patch), 200)
		call(other, own, 401)
		signInAgain := func() {
			other = request(t, h, "10.9.0.9", "/api/session", fields{"name": "second", "password": next}, nil, 200).Result().Cookies()[0]
			unchanged()
		}
		signInAgain()
		send(admin, browser, "PATCH", "/api/accounts/"+peer.ID, strings.NewReader(`{"password":"short"}`), 400)
		call(other, own, 200)

		// A failed account read and a lost session must both deny without mutation.
		accounts := args[slices.Index(args, "-accounts")+1]
		original, err := os.ReadFile(accounts)
		check(t, err)
		remove := fields{"action": "delete", "id": rolling.ID}
		for _, command := range []fields{own, save, remove} {
			delayed(command, 503, func() { check(t, os.WriteFile(accounts, []byte("{"), 0600)) })
			check(t, os.WriteFile(accounts, original, 0600))
			unchanged()
			delayed(command, 401, func() { send(other, browser, "DELETE", "/api/session", nil, 204) })
			signInAgain()
		}

		// Another administrator resets this credential during a save.
		pass = rand.Text()
		reset, err := json.Marshal(fields{"password": pass})
		check(t, err)
		delayed(save, 401, func() { change(string(reset)) })
		call(other, list, 401)
		other = login("second", pass)
		if call(other, list, 200) != "[]\n" {
			t.Fatal("new credential inherited private views")
		}
		call(other, own, 404)
		call(admin, get, 200)

		check(t, json.Unmarshal([]byte(call(other, save, 201)), &rolling))
		own["id"] = rolling.ID
		delayed(own, 401, func() { change(`{"role":"viewer"}`) })
		call(other, list, 401)
		call(login("second", pass), own, 403)
		change(`{"role":"admin"}`)
		other = login("second", pass)
		call(other, own, 404)
		call(other, save, 201)
		delayed(save, 401, func() { change(`{"disabled":true}`) })
		call(other, list, 401)
		change(`{"disabled":false}`)
		other = login("second", pass)
		if call(other, list, 200) != "[]\n" {
			t.Fatal("restored private data")
		}
		call(other, save, 201)
		send(admin, browser, "DELETE", "/api/accounts/"+peer.ID, nil, 204)
		call(other, list, 401)
		call(admin, fields{"action": "rename", "id": item.ID, "name": "Evening"}, 200)
		send(admin, browser, "DELETE", "/api/session", nil, 204)
		call(admin, get, 401)
		admin = login("operator", password)
		call(admin, get, 200)
		call(admin, fields{"action": "delete", "id": item.ID}, 204)
		call(admin, get, 404)
		check(t, json.Unmarshal([]byte(call(admin, save, 201)), &rolling))
		get["id"] = rolling.ID
	})))
	// Both registrars share one protected mux. An absent alert checkpoint
	// suspends evaluation without creating state or affecting saved views.
	dir := t.TempDir()
	check(t, os.Chmod(dir, 0700))
	rules := filepath.Join(dir, "rules.json")
	check(t, os.WriteFile(rules, []byte(`{"version":1,"rules":[{"id":"000000000000000000000000000000a1","source_id":"`+source+`","kind":"decode","threshold":0.2,"enabled":true}]}`), 0600))
	check(t, run(append(enabled, "-alert-rules", rules, "-alert-state", filepath.Join(dir, "missing")), serve(func() {
		admin := login("operator", password)
		call(admin, get, 404)
		call(admin, list, 200)
		request(t, h, client, "/api/alerts", nil, nil, 401)
		if !strings.Contains(request(t, h, client, "/api/alerts", nil, admin, 200).Body.String(), "state_missing") {
			t.Fatal("lost alert routes")
		}
	})))
}
