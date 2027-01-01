package oidc

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/StealthCat/FlowWatch/api/auth"
	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"golang.org/x/oauth2"
)

const origin = "https://dashboard.invalid"

// A single-browser session adapter for tests only. No second session store
// or alternative permission model ships with this package.
type mockSession struct{ grant Grant }

func (s *mockSession) issue(_ http.ResponseWriter, _ *http.Request, g Grant) error {
	s.grant = g
	return nil
}
func (s *mockSession) logout() { s.grant = Grant{} }

type lab struct {
	t        *testing.T
	cfg      Config
	client   *Client
	mux      *http.ServeMux
	session  mockSession
	requests chan url.Values
}

func setup(t *testing.T) *lab {
	t.Helper()
	l := &lab{t: t, mux: http.NewServeMux(), requests: make(chan url.Values, 1)}
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: key}, nil)
	if err != nil {
		t.Fatal(err)
	}
	secret := rand.Text()
	mock := http.NewServeMux()
	server := httptest.NewTLSServer(mock)
	t.Cleanup(server.Close)
	issuer := server.URL
	mock.HandleFunc("GET /keys", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey, Use: "sig", Algorithm: "RS256"}}})
	})
	mock.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		var q url.Values
		select {
		case q = <-l.requests:
		default:
			t.Error("unexpected token exchange")
			w.WriteHeader(400)
			return
		}
		id, pw, ok := r.BasicAuth()
		if !ok || id != "dashboard" || pw != secret || r.FormValue("redirect_uri") != origin+CallbackPath ||
			r.FormValue("grant_type") != "authorization_code" || oauth2.S256ChallengeFromVerifier(r.FormValue("code_verifier")) != q.Get("code_challenge") {
			t.Error("wrong client, redirect or PKCE verifier")
			w.WriteHeader(400)
			return
		}
		now := time.Now().Unix()
		claims := map[string]any{
			"iss": issuer, "aud": id, "sub": "sam", "iat": now, "exp": now + 300,
			"nonce": q.Get("nonce"), "email": "root", "groups": []string{"admins"},
		}
		code := r.FormValue("code")
		switch code {
		case "outage":
			w.WriteHeader(503)
			return
		case "redirect":
			http.Redirect(w, r, "/unexpected", 307)
			return
		case "wrong-issuer":
			claims["iss"] = issuer + "/other"
		case "wrong-audience":
			claims["aud"] = "other"
		case "wrong-party":
			claims["azp"] = "other"
		case "wrong-nonce":
			claims["nonce"] = "other"
		case "expired":
			claims["exp"] = now - 1000
		case "unmapped":
			claims["sub"] = "root"
		}
		signed, err := jwt.Signed(signer).Claims(claims).Serialize()
		if err != nil {
			t.Error(err)
			w.WriteHeader(500)
			return
		}
		if code == "bad-signature" {
			signed = signed[:strings.LastIndexByte(signed, '.')] + ".AAAA"
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{"access_token": "mock-access-only", "token_type": "Bearer", "id_token": signed})
	})
	mock.HandleFunc("/unexpected", func(w http.ResponseWriter, r *http.Request) { t.Error("followed token redirect") })
	l.cfg = Config{
		Enabled: true, Origin: origin, Issuer: issuer,
		AuthorizationURL: issuer + "/authorize", TokenURL: issuer + "/token", JWKSURL: issuer + "/keys",
		ClientID: "dashboard", ClientSecret: secret,
		Mappings: []Mapping{{Identity{issuer, "sam"}, auth.Viewer}},
	}
	l.client, err = newClient(l.cfg, l.session.issue, server.Client().Transport)
	if err != nil {
		t.Fatal(err)
	}
	l.client.Register(l.mux)
	return l
}

func (l *lab) start() (url.Values, *http.Cookie) {
	l.t.Helper()
	req := httptest.NewRequest("POST", origin+StartPath, nil)
	req.Header.Set("Origin", origin)
	w := httptest.NewRecorder()
	l.mux.ServeHTTP(w, req)
	target, err := w.Result().Location()
	if w.Code != 303 || err != nil || !strings.HasPrefix(target.String(), l.cfg.AuthorizationURL+"?") {
		l.t.Fatal("unexpected authorization destination")
	}
	q := target.Query()
	if q.Get("scope") != "openid" || q.Get("response_type") != "code" || q.Get("redirect_uri") != origin+CallbackPath ||
		q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "" || q.Get("nonce") == "" || q.Get("state") == "" ||
		q.Has("client_secret") || q.Has("code_verifier") {
		l.t.Fatal("authorization parameters")
	}
	cookie := w.Result().Cookies()[0]
	if !cookie.HttpOnly || !cookie.Secure || cookie.SameSite != http.SameSiteLaxMode || cookie.Value == q.Get("state") {
		l.t.Fatal("browser binding")
	}
	return q, cookie
}

func (l *lab) callback(params url.Values, cookie *http.Cookie, want bool) {
	l.t.Helper()
	r := httptest.NewRequest("GET", origin+CallbackPath+"?"+params.Encode(), nil)
	if cookie != nil {
		r.AddCookie(cookie)
	}
	w := httptest.NewRecorder()
	l.mux.ServeHTTP(w, r)
	target := "/account/?signin=failed"
	if want {
		target = "/"
	}
	if w.Code != 303 || w.Header().Get("Location") != target || w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Referrer-Policy") != "no-referrer" {
		l.t.Fatalf("callback did not reach expected destination (success=%v)", want)
	}
}

func (l *lab) login(code string, want bool) {
	l.t.Helper()
	q, cookie := l.start()
	l.requests <- q
	params := url.Values{"code": {code}, "state": {q.Get("state")}, "iss": {l.cfg.Issuer}}
	l.callback(params, cookie, want)
	if len(l.requests) != 0 {
		l.t.Fatal("token exchange did not run")
	}
	l.callback(params, cookie, false)
}

func TestMappingCollisionLogoutAndRoleChanges(t *testing.T) {
	l := setup(t)
	m := l.cfg.Mappings[0]
	admin := Mapping{m.Identity, auth.Admin}
	for _, bad := range [][]Mapping{{m, admin}, {{Identity{"https://elsewhere.invalid", "sam"}, auth.Admin}}, {{m.Identity, "owner"}}} {
		if l.client.ReplaceMappings(bad) == nil {
			t.Fatal("accepted invalid policy")
		}
	}
	l.login("ok", true)
	if got, ok := l.session.grant.Current(); !ok || got != m {
		t.Fatal("email or group changed viewer role")
	}
	change := func(rows ...Mapping) {
		t.Helper()
		if err := l.client.ReplaceMappings(rows); err != nil {
			t.Fatal(err)
		}
		if _, ok := l.session.grant.Current(); ok {
			t.Fatal("old grant survived change")
		}
	}
	change(admin)
	l.login("ok", true)
	if got, ok := l.session.grant.Current(); !ok || got != admin {
		t.Fatal("missing explicit admin role")
	}
	change(m)
	change(admin)
	change(m)
	l.login("ok", true)
	l.session.logout()
	if _, ok := l.session.grant.Current(); ok {
		t.Fatal("grant survived mock logout")
	}
	l.login("ok", true)
	change()
	l.login("unmapped", false)
}

func TestConcurrentCallbackAndExpiry(t *testing.T) {
	l := setup(t)
	q, cookie := l.start()
	l.requests <- q
	params := url.Values{"code": {"ok"}, "state": {q.Get("state")}}
	var wg sync.WaitGroup
	results := make(chan string, 2)
	for range 2 {
		wg.Go(func() {
			r := httptest.NewRequest("GET", origin+CallbackPath+"?"+params.Encode(), nil)
			r.AddCookie(cookie)
			w := httptest.NewRecorder()
			l.mux.ServeHTTP(w, r)
			results <- w.Header().Get("Location")
		})
	}
	wg.Wait()
	first, second := <-results, <-results
	if (first == "/") == (second == "/") {
		t.Fatal("expected exactly one successful callback")
	}
	g := l.session.grant
	g.expires = time.Now().Add(-time.Second)
	if _, ok := g.Current(); ok {
		t.Fatal("grant outlived ID token")
	}
}

func TestFailedSignIn(t *testing.T) {
	l := setup(t)
	for _, code := range []string{"wrong-issuer", "wrong-audience", "wrong-party", "wrong-nonce", "expired", "bad-signature", "unmapped", "redirect"} {
		t.Run(code, func(t *testing.T) {
			l.t = t
			l.login(code, false)
			if _, ok := l.session.grant.Current(); ok {
				t.Fatal("unexpected grant")
			}
		})
	}
}

func TestStateAndRedirect(t *testing.T) {
	l := setup(t)
	q, cookie := l.start()
	state := q.Get("state")
	params := url.Values{"state": {state}, "code": {"ok"}}
	l.callback(params, nil, false)
	l.callback(params, &http.Cookie{Name: bindingCookie, Value: "other"}, false)
	l.callback(url.Values{"state": {"other"}, "code": {"ok"}}, cookie, false)
	l.callback(url.Values{"state": {state, state}, "code": {"ok"}}, cookie, false)
	l.callback(url.Values{"state": {state}, "error": {"access_denied"}}, cookie, false)
	l.callback(params, cookie, false)
	q, cookie = l.start()
	l.callback(url.Values{"state": {q.Get("state")}, "code": {"ok"}, "iss": {"other"}}, cookie, false)
	q, cookie = l.start()
	l.client.pending[q.Get("state")] = attempt{binding: cookie.Value, expires: time.Now().Add(-time.Second)}
	l.callback(url.Values{"state": {q.Get("state")}, "code": {"ok"}}, cookie, false)
	for _, target := range []string{origin + StartPath + "?next=https://elsewhere.invalid", "https://other.invalid" + StartPath, origin + StartPath} {
		r := httptest.NewRequest("POST", target, nil)
		if target != origin+StartPath {
			r.Header.Set("Origin", origin)
		}
		w := httptest.NewRecorder()
		l.mux.ServeHTTP(w, r)
		if w.Code < 400 || w.Header().Get("Location") != "" {
			t.Fatal("unsafe redirect")
		}
	}
}

func TestDisabledAndConfiguration(t *testing.T) {
	c, err := New(Config{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	c.Register(mux)
	for method, path := range map[string]string{"POST": StartPath, "GET": CallbackPath} {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(method, origin+path, nil))
		if w.Code != 404 {
			t.Fatal("disabled route")
		}
	}
	l := setup(t)
	for _, bad := range []string{"http://issuer.invalid", "https://issuer.invalid#fragment", "https://user@issuer.invalid", "https://issuer.invalid/token?next=other", "https://elsewhere.invalid"} {
		cfg := l.cfg
		cfg.TokenURL = bad
		if _, err := New(cfg, l.session.issue); err == nil {
			t.Fatal("accepted invalid endpoint")
		}
	}
}

func TestOutageAndLocalRecovery(t *testing.T) {
	l := setup(t)
	accounts := auth.OpenAccounts(filepath.Join(t.TempDir(), "accounts.json"))
	pass := rand.Text()
	if _, err := accounts.Bootstrap("root", pass); err != nil {
		t.Fatal(err)
	}
	local, err := auth.New(auth.Config{Accounts: accounts, Origin: origin, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	local.Register(l.mux)
	l.login("outage", false)
	pass = rand.Text()
	if _, err := accounts.Recover("root", pass); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", origin+"/api/session", strings.NewReader(`{"name":"root","password":"`+pass+`"}`))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Origin", origin)
	local.Protect(l.mux).ServeHTTP(w, r)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"role":"admin"`) {
		t.Fatalf("local recovery status %d", w.Code)
	}
}
