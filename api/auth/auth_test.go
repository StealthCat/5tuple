package auth

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

const (
	origin     = "https://flowwatch.invalid"
	adminPass  = "TEST-ONLY-admin-password"
	viewerPass = "TEST-ONLY-viewer-password"
	newPass    = "TEST-ONLY-replacement-password"
)

type lab struct {
	t        *testing.T
	service  *Service
	accounts *Accounts
	path     string
	handler  http.Handler
	log      *lockedBuffer
	reached  int // private handlers that ran
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func newLab(t *testing.T, enabled ...Permission) *lab {
	t.Helper()
	l := &lab{t: t, path: filepath.Join(t.TempDir(), "accounts.json"), log: &lockedBuffer{}}
	l.accounts = OpenAccounts(l.path)
	var err error
	l.service, err = New(Config{Accounts: l.accounts, Origin: origin, Enabled: enabled, Log: slog.New(slog.NewJSONHandler(l.log, nil))})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	l.service.Register(mux)
	for p := range rules {
		mux.Handle("GET /private/"+string(p), l.service.Require(p, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			l.reached++
			w.Write([]byte("private"))
		})))
	}
	mux.Handle("GET /private/unknown", l.service.Require("unknown", http.HandlerFunc(func(http.ResponseWriter, *http.Request) { l.reached++ })))
	l.handler = l.service.Protect(mux)
	return l
}

// withAccounts adds an admin "root" and a viewer "vera".
func (l *lab) withAccounts() (admin, viewer *browser) {
	l.t.Helper()
	if _, err := l.accounts.Bootstrap("root", adminPass); err != nil {
		l.t.Fatal(err)
	}
	admin, viewer = l.browser(), l.browser()
	admin.want(200, "POST", "/api/session", `{"name":"root","password":"`+adminPass+`"}`)
	admin.want(201, "POST", "/api/accounts", `{"name":"vera","role":"viewer","password":"`+viewerPass+`"}`)
	viewer.want(200, "POST", "/api/session", `{"name":"Vera","password":"`+viewerPass+`"}`)
	return admin, viewer
}

func (l *lab) id(name string) string {
	list, err := l.accounts.load()
	if err != nil {
		l.t.Fatal(err)
	}
	for _, x := range list {
		if x.Name == name {
			return x.ID
		}
	}
	l.t.Fatal("no account " + name)
	return ""
}

type browser struct {
	lab    *lab
	cookie string
	addr   string
	last   *http.Response
}

func (l *lab) browser() *browser { return &browser{lab: l} }

func (b *browser) request(method, path, body string) *http.Request {
	r := httptest.NewRequest(method, origin+path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Origin", origin)
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	if b.addr != "" {
		r.RemoteAddr = b.addr
	}
	if b.cookie != "" {
		r.Header.Set("Cookie", "__Host-flowwatch="+b.cookie)
	}
	return r
}

func (b *browser) send(r *http.Request) (int, string) {
	w := httptest.NewRecorder()
	b.lab.handler.ServeHTTP(w, r)
	b.last = w.Result()
	for _, c := range b.last.Cookies() {
		b.cookie = c.Value
	}
	if got := b.last.Header.Values("Cache-Control"); !slices.Equal(got, []string{"no-store"}) {
		b.lab.t.Errorf("Cache-Control %q", got)
	}
	return w.Code, w.Body.String()
}

func (b *browser) want(status int, method, path, body string) string {
	b.lab.t.Helper()
	got, text := b.send(b.request(method, path, body))
	if got != status {
		b.lab.t.Fatalf("%s %s: %d %s, want %d", method, path, got, text, status)
	}
	return text
}

func TestUnconfiguredDeniesEverything(t *testing.T) {
	t.Parallel()
	l := newLab(t, Export)
	b := l.browser()
	b.want(401, "POST", "/api/session", `{"name":"admin","password":"admin"}`)
	b.want(401, "POST", "/api/session", `{"name":"","password":""}`)
	b.want(401, "GET", "/api/session", "")
	b.want(401, "GET", "/api/accounts", "")
	for p := range rules {
		b.want(401, "GET", "/private/"+string(p), "")
	}
	if l.reached != 0 {
		t.Fatal("private handler ran")
	}
	for _, c := range []Config{{}, {Accounts: l.accounts, Origin: origin}, {Accounts: l.accounts, Log: l.service.log}} {
		if _, err := New(c); err == nil {
			t.Fatal("incomplete configuration accepted")
		}
	}
	for _, o := range []string{"http://flowwatch.invalid", "https://", origin + "/", origin + "/x", "flowwatch.invalid"} {
		if _, err := New(Config{Accounts: l.accounts, Origin: o, Log: l.service.log}); err == nil {
			t.Fatal("accepted " + o)
		}
	}
	if _, err := New(Config{Accounts: l.accounts, Origin: origin, Log: l.service.log, Enabled: []Permission{"typo"}}); err == nil {
		t.Fatal("accepted an unknown permission")
	}
}

func TestRoles(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		enabled       []Permission
		admin, viewer []Permission
	}{
		"features off": {nil, []Permission{ReadSummary, ManageAccounts}, []Permission{ReadSummary}},
		"export on":    {[]Permission{Export}, []Permission{ReadSummary, ManageAccounts, Export}, []Permission{ReadSummary}},
		"all on": {[]Permission{ReadDetail, ReadSources, Export, Notify},
			[]Permission{ReadSummary, ManageAccounts, ReadDetail, ReadSources, Export, Notify}, []Permission{ReadSummary}},
	} {
		t.Run(name, func(t *testing.T) {
			l := newLab(t, tc.enabled...)
			admin, viewer := l.withAccounts()
			for who, allowed := range map[*browser][]Permission{admin: tc.admin, viewer: tc.viewer} {
				l.reached = 0
				for p := range rules {
					status := 403
					if slices.Contains(allowed, p) {
						status = 200
					}
					who.want(status, "GET", "/private/"+string(p), "")
				}
				who.want(403, "GET", "/private/unknown", "")
				if l.reached != len(allowed) {
					t.Fatalf("%d handlers ran, want %d", l.reached, len(allowed))
				}
				var v sessionView
				json.Unmarshal([]byte(who.want(200, "GET", "/api/session", "")), &v)
				slices.Sort(allowed)
				if !slices.Equal(v.Permissions, allowed) {
					t.Fatalf("%v, want %v", v.Permissions, allowed)
				}
			}
			for _, r := range [][2]string{{"GET", ""}, {"POST", ""}, {"PATCH", "/" + l.id("vera")}, {"DELETE", "/" + l.id("root")}} {
				viewer.want(403, r[0], "/api/accounts"+r[1], `{"role":"admin"}`)
			}
		})
	}
}

func TestCookie(t *testing.T) {
	t.Parallel()
	l := newLab(t)
	admin, _ := l.withAccounts()
	first := admin.cookie
	admin.want(200, "POST", "/api/session", `{"name":"root","password":"`+adminPass+`"}`)
	c := admin.last.Cookies()[0]
	if c.Name != "__Host-flowwatch" || !c.Secure || !c.HttpOnly || c.SameSite != http.SameSiteStrictMode || c.Path != "/" || c.Domain != "" || c.MaxAge != 0 || !c.Expires.IsZero() {
		t.Fatalf("%+v", c)
	}
	// Signing in again replaces the token and ends the earlier one.
	if c.Value == first {
		t.Fatal("token was reused")
	}
	(&browser{lab: l, cookie: first}).want(401, "GET", "/api/session", "")
	// A token chosen by someone else is never adopted.
	planted := &browser{lab: l, cookie: "planted"}
	planted.want(200, "POST", "/api/session", `{"name":"root","password":"`+adminPass+`"}`)
	if planted.cookie == "planted" {
		t.Fatal("session fixation")
	}
	// Anonymous requests create no session.
	anonymous := l.browser()
	anonymous.want(401, "GET", "/api/session", "")
	if anonymous.cookie != "" {
		t.Fatal("anonymous session")
	}
}

func TestIdleExpiry(t *testing.T) {
	t.Parallel()
	const poll = "/private/read_summary"
	synctest.Test(t, func(t *testing.T) {
		l := newLab(t)
		_, viewer := l.withAccounts()
		start := time.Now()
		// An unattended page polls data and its own session every minute.
		for range 29 {
			time.Sleep(time.Minute)
			viewer.want(200, "GET", poll, "")
			viewer.want(200, "GET", "/api/session", "")
		}
		var v sessionView
		json.Unmarshal([]byte(viewer.want(200, "GET", "/api/session", "")), &v)
		if !v.IdleEndsUTC.Equal(start.Add(idleTimeout)) || !v.EndsUTC.Equal(start.Add(lifetime)) {
			t.Fatalf("%+v", v)
		}
		time.Sleep(time.Minute)
		viewer.want(401, "GET", poll, "")
		viewer.want(401, "GET", "/api/session", "")
		viewer.want(401, "POST", "/api/session/activity", "") // too late
		viewer.want(401, "GET", poll, "")
	})
	synctest.Test(t, func(t *testing.T) {
		l := newLab(t)
		_, viewer := l.withAccounts()
		start := time.Now()
		time.Sleep(idleTimeout - time.Second)
		viewer.want(200, "POST", "/api/session/activity", "")
		time.Sleep(idleTimeout - time.Second)
		viewer.want(200, "GET", poll, "")
		// Interactions never move the 12-hour limit.
		for time.Since(start) < lifetime-10*time.Minute {
			viewer.want(200, "POST", "/api/session/activity", "")
			time.Sleep(10 * time.Minute)
		}
		viewer.want(200, "GET", poll, "")
		time.Sleep(10 * time.Minute)
		viewer.want(401, "GET", poll, "")
	})
	l := newLab(t)
	l.browser().want(401, "POST", "/api/session/activity", "")
}

func TestRevocation(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		act  func(l *lab, admin, viewer *browser)
		role string // sign-in works afterwards with this role
		pass string
	}{
		"sign out": {func(_ *lab, _, v *browser) { v.want(204, "DELETE", "/api/session", "") }, "viewer", viewerPass},
		"disable": {func(l *lab, a, _ *browser) {
			a.want(200, "PATCH", "/api/accounts/"+l.id("vera"), `{"disabled":true}`)
		}, "", viewerPass},
		"role change": {func(l *lab, a, _ *browser) {
			a.want(200, "PATCH", "/api/accounts/"+l.id("vera"), `{"role":"admin"}`)
		}, "admin", viewerPass},
		"password reset": {func(l *lab, a, _ *browser) {
			a.want(200, "PATCH", "/api/accounts/"+l.id("vera"), `{"password":"`+newPass+`"}`)
		}, "viewer", newPass},
		"delete": {func(l *lab, a, _ *browser) {
			a.want(204, "DELETE", "/api/accounts/"+l.id("vera"), "")
		}, "", viewerPass},
		"recovered on the host": {func(l *lab, _, _ *browser) {
			if _, err := l.accounts.Recover("vera", newPass); err != nil {
				l.t.Fatal(err)
			}
		}, "admin", newPass},
	} {
		t.Run(name, func(t *testing.T) {
			l := newLab(t)
			admin, viewer := l.withAccounts()
			old := &browser{lab: l, cookie: viewer.cookie}
			old.want(200, "GET", "/private/read_summary", "")
			tc.act(l, admin, viewer)
			old.want(401, "GET", "/private/read_summary", "")
			again := l.browser()
			body := `{"name":"vera","password":"` + tc.pass + `"}`
			if tc.role == "" {
				again.want(401, "POST", "/api/session", body)
			} else if got := again.want(200, "POST", "/api/session", body); !strings.Contains(got, `"role":"`+tc.role+`"`) {
				t.Fatal(got)
			}
			admin.want(200, "GET", "/api/session", "")
		})
	}
}

// A request that is still running when its session ends must not bring the
// session back, and must notice when it checks again. One that is running
// while the person is active elsewhere keeps its access.
func TestSlowRequest(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		during func(b *browser)
		want   error
	}{
		"sign out": {func(b *browser) { b.want(204, "DELETE", "/api/session", "") }, ErrSignedOut},
		"idle":     {func(*browser) { time.Sleep(idleTimeout) }, ErrSignedOut},
		"interaction": {func(b *browser) {
			time.Sleep(20 * time.Minute)
			b.want(200, "POST", "/api/session/activity", "")
			time.Sleep(20 * time.Minute)
		}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				l := newLab(t)
				_, viewer := l.withAccounts()
				finish := make(chan struct{})
				var recheck error
				slow := l.service.Protect(l.service.Require(ReadSummary, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					<-finish
					recheck = l.service.Allowed(r.Context(), ReadSummary)
					w.Write([]byte("late"))
				})))
				poll := &browser{lab: l, cookie: viewer.cookie}
				go slow.ServeHTTP(httptest.NewRecorder(), poll.request("GET", "/slow", ""))
				synctest.Wait()
				tc.during(viewer)
				close(finish)
				synctest.Wait()
				if recheck != tc.want {
					t.Fatal(recheck)
				}
				status := 200
				if tc.want != nil {
					status = 401
				}
				poll.want(status, "GET", "/api/session", "")
			})
		})
	}
}

// Polls and interactions running at the same moment as a sign-out.
func TestSignOutRace(t *testing.T) {
	t.Parallel()
	l := newLab(t)
	l.withAccounts()
	for range 8 {
		token := "token-under-test"
		l.service.store.Commit(token, nil, time.Now().Add(lifetime))
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() { l.service.store.touch(token); l.service.store.alive(token) })
		}
		wg.Go(func() { l.service.store.Delete(token) })
		wg.Wait()
		if l.service.store.alive(token) || l.service.store.touch(token) {
			t.Fatal("session came back")
		}
	}
	b := l.browser()
	b.want(200, "POST", "/api/session", `{"name":"vera","password":"`+viewerPass+`"}`)
	cookie := b.cookie
	var wg sync.WaitGroup
	for i := range 40 {
		wg.Go(func() {
			r := (&browser{lab: l, cookie: cookie}).request("GET", "/api/session", "")
			if i%2 == 0 {
				r = (&browser{lab: l, cookie: cookie}).request("POST", "/api/session/activity", "")
			} else if i == 21 {
				r = (&browser{lab: l, cookie: cookie}).request("DELETE", "/api/session", "")
			}
			l.handler.ServeHTTP(httptest.NewRecorder(), r)
		})
	}
	wg.Wait()
	(&browser{lab: l, cookie: cookie}).want(401, "GET", "/api/session", "")
}

func TestOwnPassword(t *testing.T) {
	t.Parallel()
	l := newLab(t)
	_, viewer := l.withAccounts()
	other := l.browser()
	other.want(200, "POST", "/api/session", `{"name":"vera","password":"`+viewerPass+`"}`)
	viewer.want(403, "POST", "/api/session/password", `{"current":"wrong","new":"`+newPass+`"}`)
	viewer.want(400, "POST", "/api/session/password", `{"current":"`+viewerPass+`","new":"short"}`)
	before := viewer.cookie
	viewer.want(200, "POST", "/api/session/password", `{"current":"`+viewerPass+`","new":"`+newPass+`"}`)
	if viewer.cookie == before {
		t.Fatal("token not rotated")
	}
	viewer.want(200, "GET", "/api/session", "")
	other.want(401, "GET", "/api/session", "")
	l.browser().want(401, "POST", "/api/session", `{"name":"vera","password":"`+viewerPass+`"}`)
	l.browser().want(200, "POST", "/api/session", `{"name":"vera","password":"`+newPass+`"}`)
}

func TestLastAdmin(t *testing.T) {
	t.Parallel()
	l := newLab(t)
	admin, _ := l.withAccounts()
	root := "/api/accounts/" + l.id("root")
	admin.want(409, "PATCH", root, `{"disabled":true}`)
	admin.want(409, "PATCH", root, `{"role":"viewer"}`)
	admin.want(409, "DELETE", root, "")
	admin.want(200, "PATCH", "/api/accounts/"+l.id("vera"), `{"role":"admin"}`)
	admin.want(204, "DELETE", root, "")
	admin.want(401, "GET", "/api/accounts", "") // their own session ended too
	b, _ := os.ReadFile(l.path)
	if strings.Contains(string(b), "root") {
		t.Fatal("deleted account still on disk")
	}
}

func TestBadInput(t *testing.T) {
	t.Parallel()
	l := newLab(t)
	admin, _ := l.withAccounts()
	for body, status := range map[string]int{
		`{"name":"vera","role":"viewer","password":"` + newPass + `"}`:              409,
		`{"name":"new","role":"owner","password":"` + newPass + `"}`:                400,
		`{"name":"new","password":"` + newPass + `"}`:                               400,
		`{"name":"../x","role":"viewer","password":"` + newPass + `"}`:              400,
		`{"name":"new","role":"viewer","password":"short"}`:                         400,
		`{"name":"new","role":"viewer","password":"` + newPass + `","id":"chosen"}`: 400,
		`{} {}`: 400,
		``:      400,
		`{"name":"` + strings.Repeat("a", maxBody) + `"}`: 400,
	} {
		admin.want(status, "POST", "/api/accounts", body)
	}
	admin.want(404, "PATCH", "/api/accounts/none", `{"disabled":true}`)
	r := admin.request("POST", "/api/accounts", `{}`)
	r.Header.Set("Content-Type", "text/plain")
	if status, _ := admin.send(r); status != 415 {
		t.Fatal(status)
	}
}

func TestCrossOrigin(t *testing.T) {
	t.Parallel()
	l := newLab(t)
	admin, _ := l.withAccounts()
	target := "/api/accounts/" + l.id("vera")
	for name, set := range map[string]func(http.Header){
		"other site": func(h http.Header) { h.Set("Sec-Fetch-Site", "cross-site"); h.Set("Origin", "https://evil.invalid") },
		"sibling host": func(h http.Header) {
			h.Set("Sec-Fetch-Site", "same-site")
			h.Set("Origin", "https://a.flowwatch.invalid")
		},
		"old browser": func(h http.Header) { h.Del("Sec-Fetch-Site"); h.Set("Origin", "https://evil.invalid") },
		"null origin": func(h http.Header) { h.Del("Sec-Fetch-Site"); h.Set("Origin", "null") },
	} {
		for _, method := range []string{"DELETE", "PATCH"} {
			r := admin.request(method, target, `{"role":"admin"}`)
			set(r.Header)
			if status, _ := admin.send(r); status != 403 {
				t.Fatalf("%s: %d", name, status)
			}
		}
	}
	// A proxy that rewrites Host does not break the configured origin.
	r := admin.request("DELETE", target, "")
	r.Host = "127.0.0.1:8080"
	r.Header.Del("Sec-Fetch-Site")
	if status, body := admin.send(r); status != 204 {
		t.Fatal(status, body)
	}
}

func TestThrottle(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		l := newLab(t)
		l.withAccounts()
		b := l.browser()
		for _, name := range []string{"root", "nobody"} { // same for unknown names
			b.addr = map[string]string{"root": "198.51.100.1:1", "nobody": "198.51.100.2:1"}[name]
			wrong := `{"name":"` + name + `","password":"wrong"}`
			for range freeAttempts {
				b.want(401, "POST", "/api/session", wrong)
			}
			b.want(429, "POST", "/api/session", wrong)
			if got := b.last.Header.Get("Retry-After"); got != "60" {
				t.Fatal(got)
			}
		}
		b.addr = "198.51.100.3:1"
		right := `{"name":"root","password":"` + adminPass + `"}`
		b.want(429, "POST", "/api/session", right)
		// Another name is not affected.
		b.want(200, "POST", "/api/session", `{"name":"vera","password":"`+viewerPass+`"}`)
		time.Sleep(firstWait)
		b.want(401, "POST", "/api/session", `{"name":"root","password":"wrong"}`)
		time.Sleep(firstWait)
		b.want(429, "POST", "/api/session", right) // the wait doubled
		time.Sleep(firstWait)
		b.want(200, "POST", "/api/session", right)
		b.want(401, "POST", "/api/session", `{"name":"root","password":"wrong"}`) // reset
	})
}

func TestThrottlePerClient(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		l := newLab(t)
		l.service.proxy = netip.MustParseAddr("192.0.2.10")
		l.withAccounts()
		from := func(client, name, pass string) int {
			b := l.browser()
			r := b.request("POST", "/api/session", `{"name":"`+name+`","password":"`+pass+`"}`)
			r.RemoteAddr = "192.0.2.10:4000"
			// The client's own claim comes first, the proxy appends the truth.
			r.Header.Set("X-Forwarded-For", "203.0.113."+name+", "+client)
			status, _ := b.send(r)
			return status
		}
		refused := 0
		for i := range 120 { // two minutes of guessing, a new name each time
			if from("198.51.100.1", strconv.Itoa(i), "wrong") == 429 {
				refused++
			}
			if i%30 == 29 {
				if got := from("198.51.100.2", "vera", viewerPass); got != 200 {
					t.Fatalf("second client: %d after %d guesses", got, i+1)
				}
			}
			time.Sleep(time.Second)
		}
		if tried := 120 - refused; tried > clientBurst+2*clientPerMinute {
			t.Fatalf("first client had %d attempts", tried)
		}
	})
}

func TestRecoverClearsWait(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		l := newLab(t)
		l.withAccounts()
		b := l.browser()
		for range freeAttempts {
			b.want(401, "POST", "/api/session", `{"name":"root","password":"wrong"}`)
		}
		b.want(429, "POST", "/api/session", `{"name":"root","password":"`+adminPass+`"}`)
		if _, err := l.accounts.Recover("root", newPass); err != nil {
			t.Fatal(err)
		}
		b.want(200, "POST", "/api/session", `{"name":"root","password":"`+newPass+`"}`)
	})
}

func TestClientIdentity(t *testing.T) {
	t.Parallel()
	proxy := netip.MustParseAddr("192.0.2.10")
	for _, tc := range []struct {
		proxy           netip.Addr
		remote, forward string
		want            string
	}{
		{netip.Addr{}, "192.0.2.10:1", "198.51.100.1", "192.0.2.10/32"}, // no proxy set
		{proxy, "192.0.2.99:1", "198.51.100.1", "192.0.2.99/32"},        // not the proxy
		{proxy, "192.0.2.10:1", "198.51.100.1", "198.51.100.1/32"},
		{proxy, "[::ffff:192.0.2.10]:1", "203.0.113.5, 198.51.100.1", "198.51.100.1/32"},
		{proxy, "192.0.2.10:1", "198.51.100.1, junk", "192.0.2.10/32"},
		{proxy, "192.0.2.10:1", "", "192.0.2.10/32"},
		{netip.Addr{}, "[2001:db8::1]:1", "", "2001:db8::/64"},
		{netip.Addr{}, "@", "", "invalid Prefix"},
	} {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = tc.remote
		if tc.forward != "" {
			r.Header.Set("X-Forwarded-For", tc.forward)
		}
		if got := (&Service{proxy: tc.proxy}).client(r).String(); got != tc.want {
			t.Errorf("%+v: %s", tc, got)
		}
	}
}

func TestThrottleBounds(t *testing.T) {
	t.Parallel()
	client := func(i int) netip.Prefix {
		return netip.PrefixFrom(netip.AddrFrom4([4]byte{10, 0, byte(i >> 8), byte(i)}), 32)
	}
	synctest.Test(t, func(t *testing.T) {
		th := newThrottle()
		allowed := 0
		for i := range 3 * 60 * 60 {
			if th.begin(strconv.Itoa(i), "", client(i)) == 0 {
				allowed++
			}
			time.Sleep(time.Second)
			if len(th.names) > 61*attemptsPerMinute || len(th.clients) > 2*attemptsPerMinute {
				t.Fatalf("%d names and %d clients held", len(th.names), len(th.clients))
			}
		}
		if most := 3*60*attemptsPerMinute + attemptsPerMinute; allowed > most {
			t.Fatalf("%d attempts, want at most %d", allowed, most)
		}
	})
	// Parallel guesses count before they are checked.
	th := newThrottle()
	var wg sync.WaitGroup
	var allowed atomic.Int32
	for i := range 100 {
		wg.Go(func() {
			if th.begin("root", "", client(i)) == 0 {
				allowed.Add(1)
			}
		})
	}
	wg.Wait()
	if allowed.Load() != freeAttempts {
		t.Fatal(allowed.Load())
	}
}

func TestLogsAndErrorsHoldNoSecrets(t *testing.T) {
	t.Parallel()
	l := newLab(t)
	admin, viewer := l.withAccounts()
	var seen strings.Builder
	tokens := []string{admin.cookie, viewer.cookie}
	for _, r := range [][3]string{
		{"POST", "/api/session", `{"name":"MARKER-name","password":"MARKER-secret"}`},
		{"POST", "/api/session", `{"name":"vera","password":"MARKER-secret","MARKER-key":1}`},
		{"POST", "/api/session", `MARKER-malformed`},
		{"GET", "/api/accounts", ""},
		{"GET", "/private/export?MARKER-query=1", ""},
		{"POST", "/api/session/password", `{"current":"MARKER-secret","new":"MARKER-secret"}`},
	} {
		_, body := viewer.send(viewer.request(r[0], r[1], r[2]))
		seen.WriteString(body)
	}
	seen.WriteString(admin.want(200, "GET", "/api/accounts", ""))
	list, _ := l.accounts.load()
	for _, x := range list {
		if x.Verifier == "" || strings.Contains(seen.String(), x.Verifier) || strings.Contains(seen.String(), x.Stamp) {
			t.Fatal("verifier or stamp in a response")
		}
		tokens = append(tokens, x.Verifier, x.Stamp)
	}
	log := l.log.b.String()
	seen.WriteString(log)
	if strings.Contains(seen.String(), "MARKER") {
		t.Fatal(seen.String())
	}
	for _, secret := range append(tokens, adminPass, viewerPass, "root", "vera", "192.0.2.1") {
		if strings.Contains(log, secret) {
			t.Fatalf("log contains %q:\n%s", secret, log)
		}
	}
	if !strings.Contains(log, `"actor":"`+l.id("vera")+`","action":"request","result":"denied","reason":"export"`) {
		t.Fatal(log)
	}
}

func TestAccountsFileFailsClosed(t *testing.T) {
	t.Parallel()
	l := newLab(t)
	admin, _ := l.withAccounts()
	good, _ := os.ReadFile(l.path)
	for name, content := range map[string]string{
		"damaged":         string(good[:len(good)/2]),
		"newer version":   strings.Replace(string(good), `"version": 1`, `"version": 2`, 1),
		"unknown role":    strings.Replace(string(good), `"viewer"`, `"owner"`, 1),
		"duplicate names": strings.Replace(string(good), `"vera"`, `"root"`, 1),
	} {
		os.WriteFile(l.path, []byte(content), 0o600)
		admin.want(503, "GET", "/private/read_summary", "")
		l.browser().want(503, "POST", "/api/session", `{"name":"root","password":"`+adminPass+`"}`)
		if _, err := l.accounts.Recover("root", newPass); err == nil {
			t.Fatal(name + ": overwrote a file it could not read")
		}
	}
	os.WriteFile(l.path, good, 0o600)
	admin.want(200, "GET", "/private/read_summary", "")
	if runtime.GOOS != "windows" {
		if info, _ := os.Stat(l.path); info.Mode().Perm() != 0o600 {
			t.Fatal(info.Mode())
		}
		os.Chmod(l.path, 0o644)
		admin.want(503, "GET", "/private/read_summary", "")
	}
	os.Remove(l.path)
	admin.want(401, "GET", "/private/read_summary", "")
}

func TestBootstrapAndParallelWrites(t *testing.T) {
	t.Parallel()
	a := OpenAccounts(filepath.Join(t.TempDir(), "accounts.json"))
	if _, err := a.Bootstrap("root", "short"); err != ErrPasswordLength {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	results := make([]error, 8)
	for i := range results {
		wg.Go(func() { _, results[i] = a.Bootstrap("root"+string(rune('a'+i)), adminPass) })
	}
	wg.Wait()
	created := 0
	for _, err := range results {
		if err == nil {
			created++
		} else if err != ErrNotEmpty {
			t.Fatal(err)
		}
	}
	if created != 1 {
		t.Fatalf("%d first admins", created)
	}
	for i := range results {
		wg.Go(func() { _, results[i] = a.Recover("more"+string(rune('a'+i)), adminPass) })
	}
	wg.Wait()
	if list, err := a.load(); err != nil || len(list) != 9 {
		t.Fatal(len(list), err)
	}
}

// The real server, TLS and cookie jar, as a browser would use them.
func TestOverTLS(t *testing.T) {
	t.Parallel()
	l := newLab(t)
	l.accounts.Bootstrap("root", adminPass)
	server := httptest.NewTLSServer(l.handler)
	defer server.Close()
	client := server.Client()
	client.Jar = newJar(t)
	post := func() int {
		r, err := client.Post(server.URL+"/api/session", "application/json", strings.NewReader(`{"name":"root","password":"`+adminPass+`"}`))
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		return r.StatusCode
	}
	if got := post(); got != 200 {
		t.Fatal(got)
	}
	r, err := client.Get(server.URL + "/api/accounts")
	if err != nil || r.StatusCode != 200 {
		t.Fatal(r, err)
	}
	r.Body.Close()
}

func newJar(t *testing.T) http.CookieJar {
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	return jar
}
