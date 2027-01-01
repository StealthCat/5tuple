package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"time"
)

// A single permit lets a pending writer abandon its wait without leaving
// a goroutine behind to acquire the gate after cancellation.
type accountGate chan struct{}

const updateTimeout = 2 * time.Second

func (g accountGate) Lock()   { g <- struct{}{} }
func (g accountGate) Unlock() { <-g }

func (g accountGate) lockContext(ctx context.Context) bool {
	select {
	case g <- struct{}{}:
		return true
	case <-ctx.Done():
		return false
	}
}

// A stamp can recur if a previous account file replaces the current one.
// Bind tokens to a random process-local generation instead. Keep only the
// latest enabled accounts, without caching names or password verifiers.
type accountKey struct {
	id, stamp string
	role      Role
	verifier  [32]byte
}

func (x account) key() accountKey {
	return accountKey{x.ID, x.Stamp, x.Role, sha256.Sum256([]byte(x.Verifier))}
}

type generations map[accountKey]string

// observe runs under accountMu. Published maps are immutable so sign-in
// can keep the generation it saw before checking the password.
func (s *Service) observe(list []account) {
	next := make(generations, len(list))
	for _, x := range list {
		if x.Disabled {
			continue
		}
		k := x.key()
		g := s.generations[k]
		if g == "" {
			g = rand.Text()
		}
		next[k] = g
	}
	s.generations = next
}

func (s *Service) loadLocked() ([]account, error) {
	list, err := s.accounts.load()
	if err != nil {
		s.log.Error("accounts unavailable")
		return nil, ErrUnavailable
	}
	s.observe(list)
	return list, nil
}

func (s *Service) snapshot() ([]account, generations, error) {
	s.accountMu.Lock()
	defer s.accountMu.Unlock()
	list, err := s.loadLocked()
	return list, s.generations, err
}

// Authorize against the provider's locked state. Observe the result only
// after a successful commit, before any other request can see a rollback.
// Password hashing and request body reads happen outside both locks.
func (s *Service) update(ctx context.Context, change func(account, []account) ([]account, error)) (generations, error) {
	// Always acquire writer ownership first. Readers and sign-out need
	// only the account gate. No snapshot is read until both are held.
	ctx, cancel := context.WithTimeout(ctx, updateTimeout)
	defer cancel()
	unlock, err := s.accounts.lockWriter(ctx)
	if err != nil {
		return nil, ErrUnavailable
	}
	defer unlock()
	if !s.accountMu.lockContext(ctx) {
		return nil, ErrUnavailable
	}
	defer s.accountMu.Unlock()
	if ctx.Err() != nil {
		return nil, ErrUnavailable
	}
	var committed []account
	err = s.accounts.updateLocked(ctx, func(list []account) ([]account, error) {
		s.observe(list)
		if ctx.Err() != nil {
			return nil, ErrUnavailable
		}
		actor, err := s.currentIn(ctx, list)
		if err != nil {
			return nil, err
		}
		committed, err = change(actor, list)
		return committed, err
	})
	if err != nil {
		return nil, err
	}
	s.observe(committed)
	return s.generations, nil
}
