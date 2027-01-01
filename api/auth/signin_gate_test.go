package auth

import (
	"fmt"
	"testing"
	"testing/synctest"
)

// readHook calls before and after around the real account read.
type readHook struct {
	*Accounts
	before, after func()
}

func (a *readHook) load() ([]account, error) {
	if a.before != nil {
		a.before()
	}
	list, err := a.Accounts.load()
	if a.after != nil {
		a.after()
	}
	return list, err
}

func (l *raceLab) signIn(name string) (*browser, int) {
	b := l.browser()
	code, _ := b.send(b.request("POST", "/api/session", fmt.Sprintf(`{"name":%q,"password":%q}`, name, l.password)))
	return b, code
}

// A sign-in reads the accounts before the password check and again before it
// issues the token. While the session gate is held, neither read may start.
func TestSignInReadsWaitForSessionGate(t *testing.T) {
	for passed, name := range []string{"first read", "second read"} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				l := newRaceLab(t)
				reads := 0
				l.service.accounts = &readHook{Accounts: l.accounts, before: func() { reads++ }}
				// Full places for password checks stop the sign-in between its two reads.
				for range cap(l.service.hashing) {
					l.service.hashing <- struct{}{}
				}
				done := make(chan int, 1)
				start := func() { _, code := l.signIn(l.names["target"]); done <- code }
				if passed == 1 {
					go start()
					synctest.Wait()
					if reads != 1 || len(done) != 0 {
						t.Errorf("%d reads before the password check, want 1", reads)
					}
				}
				l.service.accountMu.Lock()
				if passed == 0 {
					go start()
				}
				for range cap(l.service.hashing) {
					<-l.service.hashing
				}
				synctest.Wait() // the sign-in is as far as it can get
				if reads != passed {
					t.Errorf("%d reads with the gate held, want %d", reads, passed)
				}
				if len(done) != 0 {
					t.Error("the sign-in ended with the gate held")
				}
				l.service.accountMu.Unlock()
				if code := <-done; code != 200 {
					t.Errorf("sign-in: %d, want 200", code)
				}
				if reads != 2 {
					t.Errorf("%d reads in all, want 2", reads)
				}
			})
		})
	}
}

// A sign-in stops right after its first read. Meanwhile a person gets an
// account and signs in. The list that the sign-in read is now out of date and
// must not end that person's session.
func TestDelayedSignInKeepsNewSession(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newRaceLab(t)
		owner := l.login("owner")
		release, stopped := make(chan struct{}), false
		l.service.accounts = &readHook{Accounts: l.accounts, after: func() {
			if !stopped {
				stopped = true
				<-release
			}
		}}
		delayed := make(chan int, 1)
		go func() { _, code := l.signIn(l.names["target"]); delayed <- code }()
		synctest.Wait()
		if !stopped || len(delayed) != 0 {
			t.Error("the sign-in did not stop after its first read")
		}

		added := make(chan int, 1)
		var person *browser
		go func() {
			code, _ := owner.send(owner.request("POST", "/api/accounts", fmt.Sprintf(`{"name":"added","role":"viewer","password":%q}`, l.password)))
			if code == 201 {
				person, code = l.signIn("added")
			}
			added <- code
		}()
		synctest.Wait() // done by now if nothing holds it back
		close(release)
		if code := <-delayed; code != 200 {
			t.Errorf("delayed sign-in: %d, want 200", code)
		}
		if code := <-added; code != 200 {
			t.Fatalf("the new person's sign-in: %d, want 200", code)
		}
		person.want(200, "GET", "/api/session", "")
	})
}
