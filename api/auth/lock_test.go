package auth

import (
	"bytes"
	"context"
	"crypto/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gofrs/flock"
)

type waitingAccounts struct {
	*Accounts
	waiting chan struct{}
}

func (a *waitingAccounts) lockWriter(ctx context.Context) (func(), error) {
	a.waiting <- struct{}{}
	return a.Accounts.lockWriter(ctx)
}

func TestContendedAccountUpdate(t *testing.T) {
	l := newLab(t)
	source := &waitingAccounts{l.accounts, make(chan struct{})}
	password := rand.Text()
	login := func(name string) *browser {
		b := l.browser()
		b.want(200, "POST", "/api/session", `{"name":"`+name+`","password":"`+password+`"}`)
		return b
	}
	name := strings.ToLower(rand.Text())
	if _, err := l.accounts.Bootstrap(name, password); err != nil {
		t.Fatal(err)
	}
	admin := login(name)
	otherName := strings.ToLower(rand.Text())
	targetName := strings.ToLower(rand.Text())
	admin.want(201, "POST", "/api/accounts", `{"name":"`+otherName+`","role":"viewer","password":"`+password+`"}`)
	admin.want(201, "POST", "/api/accounts", `{"name":"`+targetName+`","role":"viewer","password":"`+password+`"}`)
	l.service.accounts = source
	other := login(otherName)
	path := "/api/accounts/" + l.id(targetName)
	const body = `{"disabled":true}`
	original, err := os.ReadFile(l.path)
	if err != nil {
		t.Fatal(err)
	}
	held := flock.New(l.path + ".lock")
	if ok, err := held.TryLock(); err != nil || !ok {
		t.Fatal("could not hold test lock")
	}
	defer held.Close()

	send := func(b *browser, r *http.Request) <-chan int {
		done := make(chan int, 1)
		go func() { code, _ := b.send(r); done <- code }()
		return done
	}
	expect := func(done <-chan int, want int, limit time.Duration) {
		t.Helper()
		select {
		case code := <-done:
			if code != want {
				t.Fatalf("status %d, want %d", code, want)
			}
		case <-time.After(limit):
			t.Fatal("request stalled behind held file lock")
		}
	}
	mutate := func(ctx context.Context) <-chan int {
		b := &browser{lab: l, cookie: admin.cookie}
		done := send(b, b.request("PATCH", path, body).WithContext(ctx))
		select {
		case <-source.waiting:
		case <-time.After(3 * time.Second):
			t.Fatal("update did not reach lock")
		}
		return done
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pending := mutate(ctx)
	expect(send(other, other.request("GET", "/private/read_summary", "")), 200, time.Second)
	previous := &browser{lab: l, cookie: other.cookie}
	expect(send(other, other.request("DELETE", "/api/session", "")), 204, time.Second)
	expect(send(previous, previous.request("GET", "/api/session", "")), 401, time.Second)
	select {
	case <-pending:
		t.Fatal("update did not wait for ownership")
	default:
	}
	cancel()
	expect(pending, 503, time.Second)
	start := time.Now()
	expect(mutate(context.Background()), 503, 4*time.Second)
	if time.Since(start) < updateTimeout {
		t.Fatal("mutation returned before the lock deadline")
	}
	l.service.accounts = l.accounts
	if err := held.Close(); err != nil {
		t.Fatal(err)
	}
	actual, err := os.ReadFile(l.path)
	if err != nil || !bytes.Equal(original, actual) {
		t.Fatal("refused change reached the store")
	}
	// A cancellation after ownership and authorization, but before the
	// atomic replacement, must also leave the original bytes intact.
	late, cancelLate := context.WithCancel(context.Background())
	defer cancelLate()
	check := l.service.Protect(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		err := l.service.adminUpdate(r, func(list []account) ([]account, error) {
			list[2].Disabled = true
			cancelLate()
			return list, nil
		})
		if err == nil || late.Err() == nil {
			t.Fatal("late cancellation did not abort the change")
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	check.ServeHTTP(httptest.NewRecorder(), admin.request("PATCH", path, body).WithContext(late))
	if late.Err() == nil {
		t.Fatal("did not reach authorized change")
	}
	actual, err = os.ReadFile(l.path)
	if err != nil || !bytes.Equal(original, actual) {
		t.Fatal("cancelled update replaced the file")
	}
	admin.want(200, "PATCH", path, body)
	list, err := l.accounts.load()
	if err != nil || len(list) != 3 || !list[2].Disabled || list[1].Disabled {
		t.Fatal("permitted update was not committed")
	}
}
