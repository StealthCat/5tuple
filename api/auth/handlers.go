package auth

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"math"
	"mime"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/alexedwards/argon2id"
)

const maxBody = 4096

// Register adds the sign-in and account routes. Protect must wrap the mux.
func (s *Service) Register(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/session", s.signIn)
	mux.HandleFunc("GET /api/session", s.showSession)
	mux.HandleFunc("DELETE /api/session", s.signOut)
	mux.HandleFunc("POST /api/session/activity", s.recordActivity)
	mux.HandleFunc("POST /api/session/password", s.changePassword)

	admin := func(pattern string, h http.HandlerFunc) {
		mux.Handle(pattern, s.Require(ManageAccounts, h))
	}
	admin("GET /api/accounts", s.listAccounts)
	admin("POST /api/accounts", s.createAccount)
	admin("PATCH /api/accounts/{id}", s.changeAccount)
	admin("DELETE /api/accounts/{id}", s.deleteAccount)
}

type sessionView struct {
	Name        string       `json:"name"`
	Role        Role         `json:"role"`
	Permissions []Permission `json:"permissions"`
	IdleEndsUTC time.Time    `json:"idle_ends_utc"`
	EndsUTC     time.Time    `json:"ends_utc"`
}

func (s *Service) view(ctx context.Context, x account) sessionView {
	v := sessionView{
		Name:        x.Name,
		Role:        x.Role,
		IdleEndsUTC: s.store.idleEnd(s.sessions.Token(ctx)).UTC(),
		EndsUTC:     s.sessions.Deadline(ctx).UTC(),
	}
	for p := range rules {
		if s.permitted(x.Role, p) == nil {
			v.Permissions = append(v.Permissions, p)
		}
	}
	slices.Sort(v.Permissions)
	return v
}

func (s *Service) signIn(w http.ResponseWriter, r *http.Request) {
	var in struct{ Name, Password string }
	if !read(w, r, &in) {
		return
	}
	// An impossible name still goes through the same steps as an unknown one,
	// but shares one throttle entry.
	name, _ := cleanName(in.Name)
	list, observed, err := s.snapshot()
	if err != nil {
		deny(w, ErrUnavailable)
		return
	}
	var x account
	if i := slices.IndexFunc(list, func(x account) bool { return x.Name == name }); i >= 0 {
		x = list[i]
	}
	if !s.mayTry(w, r, name, x.Stamp) {
		return
	}
	ok := s.verify(r.Context(), in.Password, x.Verifier)
	if !ok || x.Disabled {
		s.audit(x.ID, "sign_in", "denied", "credentials", "")
		fail(w, http.StatusUnauthorized, "sign_in_failed")
		return
	}
	s.throttle.succeeded(name)
	if !s.start(w, r, x, observed[x.key()]) {
		return
	}
	s.audit(x.ID, "sign_in", "ok", "", "")
	reply(w, http.StatusOK, s.view(r.Context(), x))
}

// start binds a new session token to the account, ending any session the
// request came with.
func (s *Service) start(w http.ResponseWriter, r *http.Request, x account, generation string) bool {
	if err := s.rotate(r.Context(), x, generation); err != nil {
		deny(w, err)
		return false
	}
	return true
}

func (s *Service) rotate(ctx context.Context, x account, generation string) error {
	s.accountMu.Lock()
	defer s.accountMu.Unlock()
	if _, err := s.loadLocked(); err != nil {
		return err
	}
	if generation == "" || s.generations[x.key()] != generation {
		return ErrSignedOut
	}
	if err := s.sessions.RenewToken(ctx); err != nil {
		return ErrUnavailable
	}
	s.sessions.Put(ctx, "id", x.ID)
	s.sessions.Put(ctx, "generation", generation)
	return nil
}

func (s *Service) mayTry(w http.ResponseWriter, r *http.Request, name, stamp string) bool {
	wait := s.throttle.begin(name, stamp, s.client(r))
	if wait <= 0 {
		return true
	}
	s.audit("", "sign_in", "denied", "throttled", "")
	w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(wait.Seconds()))))
	fail(w, http.StatusTooManyRequests, "too_many_attempts")
	return false
}

// verify takes the same time whether or not there is a verifier.
func (s *Service) verify(ctx context.Context, password, verifier string) bool {
	select {
	case s.hashing <- struct{}{}:
		defer func() { <-s.hashing }()
	case <-ctx.Done():
		return false
	}
	known := verifier != ""
	if !known {
		verifier = s.decoy
	}
	match, err := argon2id.ComparePasswordAndHash(password, verifier)
	return match && err == nil && known
}

func (s *Service) hash(ctx context.Context, password string) (string, error) {
	select {
	case s.hashing <- struct{}{}:
		defer func() { <-s.hashing }()
	case <-ctx.Done():
		return "", ErrUnavailable
	}
	return newVerifier(password)
}

func (s *Service) showSession(w http.ResponseWriter, r *http.Request) {
	x, err := s.current(r.Context())
	if err != nil {
		deny(w, err)
		return
	}
	reply(w, http.StatusOK, s.view(r.Context(), x))
}

// recordActivity is the only request that moves the idle deadline.
func (s *Service) recordActivity(w http.ResponseWriter, r *http.Request) {
	x, err := s.current(r.Context())
	if err == nil && !s.store.touch(s.sessions.Token(r.Context())) {
		err = ErrSignedOut
	}
	if err != nil {
		deny(w, err)
		return
	}
	reply(w, http.StatusOK, s.view(r.Context(), x))
}

func (s *Service) signOut(w http.ResponseWriter, r *http.Request) {
	id := s.sessions.GetString(r.Context(), "id")
	s.accountMu.Lock()
	err := s.sessions.Destroy(r.Context())
	s.accountMu.Unlock()
	if err != nil {
		deny(w, ErrUnavailable)
		return
	}
	if id != "" {
		s.audit(id, "sign_out", "ok", "", "")
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Service) changePassword(w http.ResponseWriter, r *http.Request) {
	x, err := s.current(r.Context())
	if err != nil {
		deny(w, err)
		return
	}
	var in struct{ Current, New string }
	if !read(w, r, &in) || !s.mayTry(w, r, x.Name, x.Stamp) {
		return
	}
	if !s.verify(r.Context(), in.Current, x.Verifier) {
		s.audit(x.ID, "change_password", "denied", "credentials", x.ID)
		fail(w, http.StatusForbidden, "wrong_password")
		return
	}
	s.throttle.succeeded(x.Name)
	verifier, err := s.hash(r.Context(), in.New)
	var observed generations
	if err == nil {
		observed, err = s.update(r.Context(), func(actor account, list []account) ([]account, error) {
			if actor.ID != x.ID {
				return nil, ErrSignedOut
			}
			i := slices.IndexFunc(list, func(y account) bool { return y.ID == x.ID })
			list[i].Verifier, list[i].Stamp = verifier, rand.Text()
			x = list[i]
			return list, nil
		})
	}
	if !s.finish(w, err, x.ID, "change_password", x.ID) {
		return
	}
	// The new stamp ended every session of this account. Keep this one.
	if s.start(w, r, x, observed[x.key()]) {
		reply(w, http.StatusOK, s.view(r.Context(), x))
	}
}

type accountView struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Role     Role   `json:"role"`
	Disabled bool   `json:"disabled"`
}

func viewOf(x account) accountView { return accountView{x.ID, x.Name, x.Role, x.Disabled} }

func (s *Service) listAccounts(w http.ResponseWriter, r *http.Request) {
	actor, list, err := s.currentSnapshot(r.Context())
	if err != nil {
		deny(w, err)
		return
	}
	if err := s.permitted(actor.Role, ManageAccounts); err != nil {
		deny(w, err)
		return
	}
	views := make([]accountView, len(list))
	for i, x := range list {
		views[i] = viewOf(x)
	}
	reply(w, http.StatusOK, map[string]any{"accounts": views})
}

func (s *Service) createAccount(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name, Password string
		Role           Role
	}
	if !read(w, r, &in) {
		return
	}
	x := account{ID: rand.Text(), Role: in.Role, Stamp: rand.Text()}
	var err error
	if x.Name, err = cleanName(in.Name); err == nil && !x.Role.valid() {
		err = ErrInvalidRole
	}
	if err == nil {
		x.Verifier, err = s.hash(r.Context(), in.Password)
	}
	if err == nil {
		err = s.adminUpdate(r, func(list []account) ([]account, error) {
			if slices.ContainsFunc(list, func(y account) bool { return y.Name == x.Name }) {
				return nil, ErrNameTaken
			}
			return append(list, x), nil
		})
	}
	if s.finish(w, err, s.actor(r), "create_account", x.ID) {
		reply(w, http.StatusCreated, viewOf(x))
	}
}

func (s *Service) changeAccount(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Role     *Role
		Disabled *bool
		Password *string
	}
	if !read(w, r, &in) {
		return
	}
	var err error
	var verifier string
	if in.Role != nil && !in.Role.valid() {
		err = ErrInvalidRole
	} else if in.Password != nil {
		verifier, err = s.hash(r.Context(), *in.Password)
	}
	var x account
	var revoke bool
	if err == nil {
		err = s.adminUpdate(r, func(list []account) ([]account, error) {
			i := slices.IndexFunc(list, func(y account) bool { return y.ID == r.PathValue("id") })
			if i < 0 {
				return nil, ErrNotFound
			}
			x = list[i]
			if in.Role != nil {
				x.Role = *in.Role
			}
			if in.Disabled != nil {
				x.Disabled = *in.Disabled
			}
			if in.Password != nil {
				x.Verifier = verifier
			}
			resetByOther := in.Password != nil && x.ID != s.actor(r)
			revoke = resetByOther || x.Role != list[i].Role || x.Disabled && !list[i].Disabled
			if x != list[i] {
				x.Stamp = rand.Text()
			}
			list[i] = x
			return list, nil
		})
	}
	if err == nil && revoke && s.revokePrivate != nil {
		s.revokePrivate(x.ID)
	}
	if s.finish(w, err, s.actor(r), "change_account", x.ID) {
		reply(w, http.StatusOK, viewOf(x))
	}
}

func (s *Service) deleteAccount(w http.ResponseWriter, r *http.Request) {
	var id string
	err := s.adminUpdate(r, func(list []account) ([]account, error) {
		i := slices.IndexFunc(list, func(y account) bool { return y.ID == r.PathValue("id") })
		if i < 0 {
			return nil, ErrNotFound
		}
		id = list[i].ID
		return slices.Delete(list, i, i+1), nil
	})
	if err == nil && s.revokePrivate != nil {
		s.revokePrivate(id)
	}
	if s.finish(w, err, s.actor(r), "delete_account", id) {
		w.WriteHeader(http.StatusNoContent)
	}
}

// adminUpdate checks the caller again under the file lock. Otherwise an admin
// removed while a request is hashing could still make one last change.
func (s *Service) adminUpdate(r *http.Request, change func([]account) ([]account, error)) error {
	_, err := s.update(r.Context(), func(actor account, list []account) ([]account, error) {
		if err := s.permitted(actor.Role, ManageAccounts); err != nil {
			return nil, err
		}
		return change(list)
	})
	return err
}

func (s *Service) actor(r *http.Request) string { return s.sessions.GetString(r.Context(), "id") }

// finish audits an account change and answers if it failed.
func (s *Service) finish(w http.ResponseWriter, err error, actor, action, target string) bool {
	if err == nil {
		s.audit(actor, action, "ok", "", target)
		return true
	}
	status, code := http.StatusServiceUnavailable, "unavailable"
	for _, known := range []struct {
		err    error
		status int
		code   string
	}{
		{ErrInvalidName, http.StatusBadRequest, "invalid_name"},
		{ErrInvalidRole, http.StatusBadRequest, "invalid_role"},
		{ErrPasswordLength, http.StatusBadRequest, "password_length"},
		{ErrNameTaken, http.StatusConflict, "name_taken"},
		{ErrLastAdmin, http.StatusConflict, "last_admin"},
		{ErrNotFound, http.StatusNotFound, "not_found"},
		{ErrSignedOut, http.StatusUnauthorized, "sign_in_required"},
		{ErrForbidden, http.StatusForbidden, "forbidden"},
	} {
		if errors.Is(err, known.err) {
			status, code = known.status, known.code
		}
	}
	s.audit(actor, action, "failed", code, target)
	fail(w, status, code)
	return false
}

func deny(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrSignedOut):
		fail(w, http.StatusUnauthorized, "sign_in_required")
	case errors.Is(err, ErrForbidden):
		fail(w, http.StatusForbidden, "forbidden")
	default:
		fail(w, http.StatusServiceUnavailable, "unavailable")
	}
}

// read decodes a small JSON body. Errors never repeat the input.
func read(w http.ResponseWriter, r *http.Request, into any) bool {
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/json" {
		fail(w, http.StatusUnsupportedMediaType, "json_required")
		return false
	}
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
	d.DisallowUnknownFields()
	if d.Decode(into) != nil || d.Decode(&struct{}{}) != io.EOF {
		fail(w, http.StatusBadRequest, "invalid_request")
		return false
	}
	return true
}

func reply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, status int, code string) {
	reply(w, status, map[string]string{"error": code})
}
