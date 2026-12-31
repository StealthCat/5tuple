package oidc

import (
	"context"
	"crypto/rand"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	provider "github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

const (
	StartPath     = "/api/oidc/start"
	CallbackPath  = "/api/oidc/callback"
	bindingCookie = "__Host-flowwatch-oidc"
	lifetime      = 5 * time.Minute
	maxPending    = 512
)

// Issue must rotate the application session and keep the grant server-side.
// The host supplies its own authenticated logout and session policy.
type Issue func(http.ResponseWriter, *http.Request, Grant) error

type Config struct {
	Enabled                             bool
	Origin, Issuer                      string
	AuthorizationURL, TokenURL, JWKSURL string
	ClientID, ClientSecret              string
	Mappings                            []Mapping
}

type attempt struct {
	binding, nonce, verifier string
	expires                  time.Time
}

type Client struct {
	origin, issuer string
	oauth          oauth2.Config
	httpClient     *http.Client
	verifier       *provider.IDTokenVerifier
	issue          Issue
	policy         policy
	mu             sync.Mutex
	pending        map[string]attempt
}

// New performs no discovery or network I/O. Disabled clients register no routes.
func New(cfg Config, issue Issue) (*Client, error) {
	return newClient(cfg, issue, nil)
}

func httpsHost(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil ||
		!strings.HasPrefix(raw, "https://") || strings.ContainsAny(raw, "?#\\") ||
		u.RawPath != "" || u.String() != raw {
		return ""
	}
	return u.Host
}

func newClient(cfg Config, issue Issue, transport http.RoundTripper) (*Client, error) {
	if !cfg.Enabled {
		return &Client{}, nil
	}
	host := httpsHost(cfg.Issuer)
	if host == "" || httpsHost(cfg.AuthorizationURL) != host || httpsHost(cfg.TokenURL) != host ||
		httpsHost(cfg.JWKSURL) != host || httpsHost(cfg.Origin) == "" || cfg.Origin != "https://"+httpsHost(cfg.Origin) ||
		cfg.ClientID == "" || cfg.ClientSecret == "" || issue == nil {
		return nil, errors.New("invalid OIDC configuration")
	}
	client := &http.Client{Transport: transport, Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return errors.New("OIDC endpoint redirected")
	}}
	ctx := provider.ClientContext(context.Background(), client)
	keys := provider.NewRemoteKeySet(ctx, cfg.JWKSURL)
	c := &Client{
		origin:     cfg.Origin,
		issuer:     cfg.Issuer,
		issue:      issue,
		httpClient: client,
		pending:    make(map[string]attempt),
		oauth: oauth2.Config{
			ClientID:     cfg.ClientID,
			ClientSecret: cfg.ClientSecret,
			RedirectURL:  cfg.Origin + CallbackPath,
			Scopes:       []string{provider.ScopeOpenID},
			Endpoint: oauth2.Endpoint{
				AuthURL:   cfg.AuthorizationURL,
				TokenURL:  cfg.TokenURL,
				AuthStyle: oauth2.AuthStyleInHeader,
			},
		},
		verifier: provider.NewVerifier(cfg.Issuer, keys, &provider.Config{
			ClientID:             cfg.ClientID,
			SupportedSigningAlgs: []string{provider.RS256},
		}),
	}
	if err := c.ReplaceMappings(cfg.Mappings); err != nil {
		return nil, err
	}
	return c, nil
}

func (c *Client) Register(mux *http.ServeMux) {
	if c.issue == nil {
		return
	}
	mux.HandleFunc("POST "+StartPath, c.start)
	mux.HandleFunc("GET "+CallbackPath, c.callback)
}

func (c *Client) check(w http.ResponseWriter, r *http.Request) bool {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	if "https://"+r.Host != c.origin || r.TLS == nil || r.URL.RawPath != "" {
		http.Error(w, "Invalid sign-in request", http.StatusBadRequest)
		return false
	}
	return true
}

func bind(w http.ResponseWriter, value string, age int) {
	http.SetCookie(w, &http.Cookie{Name: bindingCookie, Value: value, Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode, MaxAge: age})
}

func (c *Client) start(w http.ResponseWriter, r *http.Request) {
	if !c.check(w, r) {
		return
	}
	if len(r.Header.Values("Origin")) != 1 || r.Header.Get("Origin") != c.origin || r.URL.RawQuery != "" {
		http.Error(w, "Invalid sign-in request", http.StatusForbidden)
		return
	}
	state := rand.Text()
	a := attempt{rand.Text(), rand.Text(), oauth2.GenerateVerifier(), time.Now().Add(lifetime)}
	c.mu.Lock()
	for k, v := range c.pending {
		if !time.Now().Before(v.expires) {
			delete(c.pending, k)
		}
	}
	if len(c.pending) >= maxPending {
		c.mu.Unlock()
		http.Error(w, "Use local sign-in", http.StatusServiceUnavailable)
		return
	}
	c.pending[state] = a
	c.mu.Unlock()
	bind(w, a.binding, int(lifetime.Seconds()))
	target := c.oauth.AuthCodeURL(state, provider.Nonce(a.nonce), oauth2.S256ChallengeOption(a.verifier))
	http.Redirect(w, r, target, http.StatusSeeOther)
}

func (c *Client) consume(state, binding string) (attempt, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	a, ok := c.pending[state]
	if !ok || a.binding != binding {
		return attempt{}, false
	}
	delete(c.pending, state)
	return a, time.Now().Before(a.expires)
}

func (c *Client) callback(w http.ResponseWriter, r *http.Request) {
	if !c.check(w, r) {
		return
	}
	if r.Method != http.MethodGet || !c.complete(w, r) {
		http.Redirect(w, r, "/account/?signin=failed", http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (c *Client) complete(w http.ResponseWriter, r *http.Request) bool {
	q, err := url.ParseQuery(r.URL.RawQuery)
	cookies := r.CookiesNamed(bindingCookie)
	if err != nil || len(cookies) != 1 || len(q["state"]) != 1 {
		return false
	}
	a, ok := c.consume(q.Get("state"), cookies[0].Value)
	if !ok {
		return false
	}
	bind(w, "", -1)
	if len(q["code"]) != 1 || q.Get("code") == "" || q.Has("error") || q.Has("id_token") || q.Has("access_token") ||
		(q.Has("iss") && (len(q["iss"]) != 1 || q.Get("iss") != c.issuer)) {
		return false
	}
	ctx := provider.ClientContext(r.Context(), c.httpClient)
	token, err := c.oauth.Exchange(ctx, q.Get("code"), oauth2.VerifierOption(a.verifier))
	if err != nil {
		return false
	}
	raw, _ := token.Extra("id_token").(string)
	id, err := c.verifier.Verify(ctx, raw)
	if err != nil || id.Issuer != c.issuer || id.Subject == "" || id.Nonce != a.nonce ||
		len(id.Audience) != 1 || id.IssuedAt.IsZero() || id.IssuedAt.After(time.Now().Add(time.Minute)) {
		return false
	}
	var claims struct {
		AuthorizedParty string `json:"azp"`
	}
	if id.Claims(&claims) != nil || (claims.AuthorizedParty != "" && claims.AuthorizedParty != c.oauth.ClientID) {
		return false
	}
	if id.AccessTokenHash != "" && id.VerifyAccessToken(token.AccessToken) != nil {
		return false
	}
	grant, ok := c.grant(id.Subject, id.Expiry)
	return ok && c.issue(w, r, grant) == nil
}
