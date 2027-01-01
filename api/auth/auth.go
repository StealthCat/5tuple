// Package auth provides local sign-in, sessions and role checks for the
// FlowWatch API. Everything is denied unless a check here allows it.
package auth

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"
	"slices"

	"github.com/alexedwards/argon2id"
	"github.com/alexedwards/scs/v2"
)

// Permission names something a request wants to do.
type Permission string

const (
	ReadSummary    Permission = "read_summary"    // aggregate windows, coverage and health
	ManageAccounts Permission = "manage_accounts" // accounts and policy

	// These also need to be listed in Config.Enabled.
	ReadDetail  Permission = "read_detail"  // flows, rankings and private filters
	ReadSources Permission = "read_sources" // identity, inventory and DNS adapters
	Export      Permission = "export"
	Notify      Permission = "notify"
)

type rule struct {
	roles []Role
	gated bool
}

var rules = map[Permission]rule{
	ReadSummary:    {roles: []Role{Viewer, Admin}},
	ManageAccounts: {roles: []Role{Admin}},
	ReadDetail:     {roles: []Role{Admin}, gated: true},
	ReadSources:    {roles: []Role{Admin}, gated: true},
	Export:         {roles: []Role{Admin}, gated: true},
	Notify:         {roles: []Role{Admin}, gated: true},
}

var (
	ErrSignedOut   = errors.New("not signed in")
	ErrForbidden   = errors.New("not permitted")
	ErrUnavailable = errors.New("accounts are unavailable")
)

type Config struct {
	// RevokePrivate runs outside the file lock after a committed role change,
	// disable, deletion or password reset by a different administrator.
	RevokePrivate func(id string)
	// Accounts is required. With no accounts in it, nobody can sign in.
	Accounts *Accounts
	// Origin is the address people open, such as https://flowwatch.example.
	Origin string
	// Enabled lists the gated permissions whose features are switched on.
	Enabled []Permission
	// Proxy is the address of the one reverse proxy whose X-Forwarded-For
	// header may be believed. Leave it unset without a proxy.
	Proxy netip.Addr
	// Log receives audit events. It is required.
	Log *slog.Logger
}

type accountSource interface {
	load() ([]account, error)
	lockWriter(context.Context) (func(), error)
	updateLocked(context.Context, func([]account) ([]account, error)) error
}

type Service struct {
	revokePrivate func(string)

	accountMu   accountGate // serializes observation, mutation and session revocation
	generations generations
	accounts    accountSource
	enabled     []Permission
	log         *slog.Logger
	sessions    *scs.SessionManager
	store       *sessionStore
	origin      *http.CrossOriginProtection
	throttle    *throttle
	proxy       netip.Addr
	hashing     chan struct{} // bounds memory used by password hashing
	decoy       string        // checked when a name is unknown, so timing matches
}

func New(c Config) (*Service, error) {
	if c.Accounts == nil || c.Log == nil {
		return nil, errors.New("auth needs an accounts file and an audit log")
	}
	u, err := url.Parse(c.Origin)
	if err != nil || u.Scheme != "https" || u.Host == "" || c.Origin != "https://"+u.Host {
		return nil, errors.New("auth needs an https origin without a path")
	}
	for _, p := range c.Enabled {
		if !rules[p].gated {
			return nil, errors.New("auth can only enable gated permissions")
		}
	}
	s := &Service{
		revokePrivate: c.RevokePrivate,

		accountMu: make(accountGate, 1),
		accounts:  c.Accounts,
		enabled:   slices.Clone(c.Enabled),
		log:       c.Log,
		sessions:  newSessions(),
		store:     &sessionStore{entries: make(map[string]sessionEntry)},
		origin:    http.NewCrossOriginProtection(),
		throttle:  newThrottle(),
		proxy:     c.Proxy.Unmap(),
		hashing:   make(chan struct{}, 2),
	}
	if err := s.origin.AddTrustedOrigin(c.Origin); err != nil {
		return nil, err
	}
	if s.decoy, err = argon2id.CreateHash("unused", hashParams); err != nil {
		return nil, err
	}
	s.origin.SetDenyHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.audit("", "request", "denied", "cross_origin", "")
		fail(w, http.StatusForbidden, "forbidden")
	}))
	s.sessions.Store = s.store
	return s, nil
}

// newSessions does not use scs.New, which starts a background cleanup for a
// default store that would never be used. IdleTimeout stays unset because
// sessionStore enforces it.
func newSessions() *scs.SessionManager {
	return &scs.SessionManager{
		Lifetime: lifetime,
		Codec:    scs.GobCodec{},
		Cookie: scs.SessionCookie{
			Name:     "__Host-flowwatch",
			Path:     "/",
			Secure:   true,
			HttpOnly: true,
			SameSite: http.SameSiteStrictMode,
		},
		ErrorFunc: func(w http.ResponseWriter, _ *http.Request, _ error) {
			fail(w, http.StatusServiceUnavailable, "unavailable")
		},
	}
}

// Protect must wrap every API route. It loads the session, rejects unsafe
// cross-origin requests and stops caches from keeping responses.
func (s *Service) Protect(next http.Handler) http.Handler {
	next = s.origin.Handler(s.sessions.LoadAndSave(next))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		next.ServeHTTP(noStore{w}, r)
	})
}

// noStore sets the header last, because SCS adds a weaker Cache-Control value.
type noStore struct{ http.ResponseWriter }

func (w noStore) WriteHeader(code int) {
	w.Header().Set("Cache-Control", "no-store")
	w.ResponseWriter.WriteHeader(code)
}

func (w noStore) Write(b []byte) (int, error) {
	w.Header().Set("Cache-Control", "no-store")
	return w.ResponseWriter.Write(b)
}

func (w noStore) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// Require runs next only for a signed-in account that holds the permission.
// Protect must wrap it.
func (s *Service) Require(p Permission, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := s.Allowed(r.Context(), p); err != nil {
			if errors.Is(err, ErrForbidden) {
				s.audit(s.sessions.GetString(r.Context(), "id"), "request", "denied", string(p), "")
			}
			deny(w, err)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// Allowed checks a permission now. Call it again before returning slow or
// queued work, because the session may have ended since the request began.
func (s *Service) Allowed(ctx context.Context, p Permission) error {
	x, err := s.current(ctx)
	if err != nil {
		return err
	}
	return s.permitted(x.Role, p)
}

func (s *Service) permitted(role Role, p Permission) error {
	r, ok := rules[p]
	if !ok || !slices.Contains(r.roles, role) || r.gated && !slices.Contains(s.enabled, p) {
		return ErrForbidden
	}
	return nil
}

// Principal returns only the opaque account ID and current role. Like Allowed,
// it requires Protect and rechecks the session, account stamp and revocation.
func (s *Service) Principal(ctx context.Context) (string, Role, error) {
	x, err := s.current(ctx)
	if err != nil {
		return "", "", err
	}
	return x.ID, x.Role, nil
}

// current returns the account behind the session as the file has it now.
func (s *Service) current(ctx context.Context) (account, error) {
	x, _, err := s.currentSnapshot(ctx)
	return x, err
}

func (s *Service) currentSnapshot(ctx context.Context) (account, []account, error) {
	s.accountMu.Lock()
	defer s.accountMu.Unlock()
	if !s.store.alive(s.sessions.Token(ctx)) {
		return account{}, nil, ErrSignedOut
	}
	list, err := s.loadLocked()
	if err != nil {
		return account{}, nil, err
	}
	x, err := s.currentIn(ctx, list)
	return x, list, err
}

// currentIn checks the exact snapshot under accountMu, including when
// the account provider already holds its write lock.
func (s *Service) currentIn(ctx context.Context, list []account) (account, error) {
	id := s.sessions.GetString(ctx, "id")
	generation := s.sessions.GetString(ctx, "generation")
	if generation == "" || !s.store.alive(s.sessions.Token(ctx)) {
		return account{}, ErrSignedOut
	}
	for _, x := range list {
		if x.ID == id && !x.Disabled && generation == s.generations[x.key()] {
			return x, nil
		}
	}
	return account{}, ErrSignedOut
}

// audit records opaque IDs only. Names, addresses and input stay out.
func (s *Service) audit(actor, action, result, reason, target string) {
	s.log.Info("audit", "actor", actor, "action", action, "result", result, "reason", reason, "target", target)
}
