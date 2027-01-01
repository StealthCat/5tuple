package auth

import (
	"crypto/rand"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
)

// State replacement is deliberately independent of the service's update path.
type memoryAccounts struct {
	mu   sync.Mutex
	rows []account
	err  error
}

func (m *memoryAccounts) load() ([]account, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.rows), m.err
}

func (m *memoryAccounts) update(change func([]account) ([]account, error)) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return m.err
	}
	next, err := change(slices.Clone(m.rows))
	if err != nil {
		return err
	}
	if hasAdmin(m.rows) && !hasAdmin(next) {
		return ErrLastAdmin
	}
	m.rows = slices.Clone(next)
	return nil
}

func (m *memoryAccounts) replace(rows []account, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rows, m.err = slices.Clone(rows), err
}

type delayedBody struct {
	io.ReadCloser
	once   sync.Once
	before func()
}

func (b *delayedBody) Read(p []byte) (int, error) {
	b.once.Do(b.before)
	return b.ReadCloser.Read(p)
}

func TestRevocationAfterRefresh(t *testing.T) {
	password := rand.Text()
	verifier, err := newVerifier(password)
	if err != nil {
		t.Fatal(err)
	}
	makeAdmin := func() account {
		return account{ID: rand.Text(), Name: strings.ToLower(rand.Text()), Role: Admin, Verifier: verifier, Stamp: rand.Text()}
	}
	owner, target, other := makeAdmin(), makeAdmin(), makeAdmin()
	original := []account{owner, target, other}
	path := "/api/accounts/" + target.ID
	for _, action := range []string{"delete", "disable", "demote", "reset", "second device", "logout", "observed refresh"} {
		t.Run(action, func(t *testing.T) {
			l := newLab(t)
			state := &memoryAccounts{}
			state.replace(original, nil)
			l.service.accounts = state
			login := func(x account) *browser {
				b := l.browser()
				b.want(200, "POST", "/api/session", `{"name":"`+x.Name+`","password":"`+password+`"}`)
				return b
			}
			admin, old, control := login(owner), login(target), login(other)
			token := old.cookie
			end := func() {
				switch action {
				case "delete":
					admin.want(204, "DELETE", path, "")
				case "disable":
					admin.want(200, "PATCH", path, `{"disabled":true}`)
				case "demote":
					admin.want(200, "PATCH", path, `{"role":"viewer"}`)
				case "reset":
					admin.want(200, "PATCH", path, `{"password":"`+rand.Text()+`"}`)
				case "second device":
					device := login(target)
					device.want(200, "POST", "/api/session/password", `{"current":"`+password+`","new":"`+rand.Text()+`"}`)
					device.want(200, "GET", "/api/session", "")
				case "logout":
					(&browser{lab: l, cookie: token}).want(204, "DELETE", "/api/session", "")
				case "observed refresh":
					changed := slices.Clone(original)
					changed[1].Stamp = rand.Text()
					state.replace(changed, nil)
					// Even a different user can observe a new account snapshot.
					control.want(200, "GET", "/api/session", "")
				}
				state.replace(original, nil)
			}
			// Both requests pass their initial checks. Revoke and roll back
			// before the body arrives and before the protected read returns.
			slow := l.service.Protect(l.service.Require(ReadSummary, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				req := old.request("PATCH", "/api/accounts/"+other.ID, `{"disabled":true}`)
				req.Body = &delayedBody{ReadCloser: req.Body, before: end}
				if code, _ := old.send(req); code != 401 {
					t.Errorf("late mutation returned %d", code)
				}
				if err := l.service.Allowed(r.Context(), ReadSummary); err != ErrSignedOut {
					t.Error("late read remained authorized")
				}
				if _, _, err := l.service.Principal(r.Context()); err != ErrSignedOut {
					t.Error("late principal remained authorized")
				}
				w.WriteHeader(204)
			})))
			w := httptest.NewRecorder()
			slow.ServeHTTP(w, old.request("GET", "/slow", ""))
			if w.Code != 204 {
				t.Fatal("read did not start")
			}
			rows, _ := state.load()
			if !slices.Equal(rows, original) {
				t.Fatal("late change reached account state")
			}
			denied := old.want(401, "GET", "/api/session", "")
			admin.want(200, "GET", "/api/session", "")
			control.want(200, "GET", "/api/session", "")
			var wg sync.WaitGroup
			for range 8 {
				wg.Go(func() {
					b := &browser{lab: l, cookie: token}
					if code, _ := b.send(b.request("GET", "/api/session", "")); code != 401 {
						t.Errorf("parallel refresh returned %d", code)
					}
				})
			}
			wg.Wait()
			login(target).want(200, "GET", "/api/session", "")
			old.want(401, "GET", "/api/session", "")
			state.replace(nil, errors.New("private provider error "+target.Name))
			denied += control.want(503, "GET", "/api/session", "")
			for _, id := range []string{owner.ID, target.ID, other.ID} {
				if strings.Contains(denied, id) {
					t.Fatal("account ID in error")
				}
			}
			for _, marker := range []string{owner.Name, target.Name, other.Name, password, token, verifier, target.Stamp} {
				if strings.Contains(denied+l.log.b.String(), marker) {
					t.Fatal("private marker in audit or error")
				}
			}
		})
	}
	t.Run("restart and fresh bootstrap", func(t *testing.T) {
		state := &memoryAccounts{rows: original}
		start := func() *lab {
			l := newLab(t)
			l.service.accounts = state
			return l
		}
		old := start().browser()
		old.want(200, "POST", "/api/session", `{"name":"`+owner.Name+`","password":"`+password+`"}`)
		restarted := start()
		previous := &browser{lab: restarted, cookie: old.cookie}
		previous.want(401, "GET", "/api/session", "")
		fresh := makeAdmin()
		state.replace([]account{fresh}, nil)
		restarted.browser().want(200, "POST", "/api/session", `{"name":"`+fresh.Name+`","password":"`+password+`"}`)
		previous.want(401, "GET", "/api/session", "")
	})
}
