package auth

import (
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/gofrs/flock"
)

// raceLab has generated accounts that share one generated password.
type raceLab struct {
	*lab
	password string
	names    map[string]string // by part: owner, actor, target, other
}

func newRaceLab(t *testing.T) *raceLab {
	t.Helper()
	l := &raceLab{newLab(t), rand.Text(), map[string]string{}}
	for _, part := range []string{"owner", "actor", "target", "other"} {
		l.names[part] = strings.ToLower(rand.Text())
	}
	if _, err := l.accounts.Bootstrap(l.names["owner"], l.password); err != nil {
		t.Fatal(err)
	}
	owner := l.login("owner")
	for part, role := range map[string]Role{"actor": Admin, "target": Admin, "other": Viewer} {
		owner.want(201, "POST", "/api/accounts", fmt.Sprintf(`{"name":%q,"role":%q,"password":%q}`, l.names[part], role, l.password))
	}
	return l
}

func (l *raceLab) login(part string) *browser {
	l.t.Helper()
	b := l.browser()
	b.want(200, "POST", "/api/session", fmt.Sprintf(`{"name":%q,"password":%q}`, l.names[part], l.password))
	return b
}

func (l *raceLab) account(part string) string { return "/api/accounts/" + l.id(l.names[part]) }

func (l *raceLab) file() []byte {
	l.t.Helper()
	b, err := os.ReadFile(l.path)
	if err != nil {
		l.t.Fatal(err)
	}
	return b
}

// put replaces the whole file in one step, as restoring a copy would.
func (l *raceLab) put(b []byte) {
	l.t.Helper()
	if err := replace(context.Background(), l.path, b); err != nil {
		l.t.Fatal(err)
	}
}

// start sends a request on a browser of its own.
func (l *raceLab) start(ctx context.Context, from *browser, method, path, body string) <-chan int {
	b := &browser{lab: l.lab, cookie: from.cookie}
	r := b.request(method, path, body).WithContext(ctx)
	done := make(chan int, 1)
	go func() { code, _ := b.send(r); done <- code }()
	return done
}

// writerHook calls before and after around the real writer lock.
type writerHook struct {
	*Accounts
	before, after func()
}

func (a *writerHook) lockWriter(ctx context.Context) (func(), error) {
	if a.before != nil {
		a.before()
	}
	unlock, err := a.Accounts.lockWriter(ctx)
	if err == nil && a.after != nil {
		a.after()
	}
	return unlock, err
}

// A change that owns the file lock must also give up while it waits for the
// session gate, and must not hold on to the file lock.
func TestUpdateCancelledAtSessionGate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newRaceLab(t)
		owner, target := l.login("owner"), l.login("target")
		path, before := l.account("target"), l.file()
		owned := false
		// The gate closes after the writer got the file lock, so the writer
		// can only be waiting for the gate.
		l.service.accounts = &writerHook{Accounts: l.accounts, after: func() {
			l.service.accountMu.Lock()
			owned = true
		}}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		pending := l.start(ctx, owner, "PATCH", path, `{"disabled":true}`)
		synctest.Wait()
		if !owned || len(pending) != 0 {
			t.Fatal("the change is not waiting at the gate")
		}

		cancel()
		synctest.Wait() // the clock stands still, so the time limit cannot help
		if len(pending) != 1 {
			t.Error("the cancelled change still waits at the gate")
		}
		other := flock.New(l.path + ".lock")
		if ok, err := other.TryLock(); err != nil || !ok {
			t.Error("the cancelled change still holds the file lock")
		}
		if err := other.Close(); err != nil {
			t.Fatal(err)
		}
		l.service.accountMu.Unlock()
		if code := <-pending; code != 503 {
			t.Errorf("cancelled change: %d, want 503", code)
		}
		synctest.Wait()
		if !bytes.Equal(l.file(), before) {
			t.Error("the cancelled change landed")
		}
		target.want(200, "GET", "/api/session", "")

		l.service.accounts = l.accounts
		owner.want(200, "PATCH", path, `{"disabled":true}`)
		target.want(401, "GET", "/api/session", "")
	})
}

// The permission of a waiting change is that of the moment it is applied.
func TestWaitingActorSignsOut(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newRaceLab(t)
		owner, actor, target := l.login("owner"), l.login("actor"), l.login("target")
		path, before := l.account("target"), l.file()
		held := flock.New(l.path + ".lock")
		if ok, err := held.TryLock(); err != nil || !ok {
			t.Fatal("cannot hold the file lock")
		}
		defer held.Close()
		waiting := false
		l.service.accounts = &writerHook{Accounts: l.accounts, before: func() { waiting = true }}
		pending := l.start(t.Context(), actor, "PATCH", path, `{"disabled":true}`)
		synctest.Wait()
		if !waiting || len(pending) != 0 {
			t.Fatal("the change is not waiting for the file lock")
		}

		signedOut := &browser{lab: l.lab, cookie: actor.cookie}
		actor.want(204, "DELETE", "/api/session", "")
		if len(pending) != 0 {
			t.Fatal("the change ended before the release")
		}
		if err := held.Close(); err != nil {
			t.Fatal(err)
		}
		if code := <-pending; code != 401 {
			t.Errorf("change after sign-out: %d, want 401", code)
		}
		if !bytes.Equal(l.file(), before) {
			t.Error("the change landed after the sign-out")
		}
		signedOut.want(401, "GET", "/api/session", "")
		target.want(200, "GET", "/api/session", "")

		l.service.accounts = l.accounts
		owner.want(200, "PATCH", path, `{"disabled":true}`)
	})
}

// Two versions of the accounts file take turns. A session belongs to one
// turn and never works in a later one, even if the same version returns.
func TestAlternatingAccountFiles(t *testing.T) {
	l := newRaceLab(t)
	owner, other := l.login("owner"), l.login("other")
	ended := []*browser{l.login("target")}
	older := l.file()
	owner.want(200, "PATCH", l.account("target"), `{"role":"viewer"}`)
	newer := l.file()
	for turn, version := range [][]byte{newer, older, newer, older, newer} {
		l.put(version)
		for i, b := range ended {
			if code, _ := b.send(b.request("GET", "/api/session", "")); code != 401 {
				t.Errorf("turn %d: session %d got %d, want 401", turn, i, code)
			}
		}
		fresh := l.login("target")
		fresh.want(200, "GET", "/api/session", "")
		ended = append(ended, fresh)
		owner.want(200, "GET", "/api/accounts", "")
		other.want(200, "GET", "/api/session", "")
	}
}

// Others keep working while one account is changed and rolled back.
func TestUnaffectedUsersDuringRevocation(t *testing.T) {
	l := newRaceLab(t)
	owner, actor, other, target := l.login("owner"), l.login("actor"), l.login("other"), l.login("target")
	path, older := l.account("target"), l.file()
	owner.want(200, "PATCH", path, `{"role":"viewer"}`)
	requests := []struct {
		who          string
		from         *browser
		method, path string
		want         int
	}{
		{"viewer", other, "GET", "/api/session", 200},
		{"viewer", other, "POST", "/api/session/activity", 200},
		{"administrator", actor, "GET", "/api/accounts", 200},
		{"ended session", target, "GET", "/api/session", 401},
		{"ended session", target, "GET", "/api/accounts", 401},
	}
	for range 25 {
		begin := make(chan struct{})
		var others sync.WaitGroup
		for _, x := range requests {
			others.Go(func() {
				b := &browser{lab: l.lab, cookie: x.from.cookie}
				<-begin
				for range 3 {
					if code, _ := b.send(b.request(x.method, x.path, "")); code != x.want {
						t.Errorf("%s: %s %s: %d, want %d", x.who, x.method, x.path, code, x.want)
					}
				}
			})
		}
		close(begin)
		l.put(older)
		owner.want(200, "PATCH", path, `{"role":"viewer"}`)
		others.Wait()
		if t.Failed() {
			return
		}
	}
}
