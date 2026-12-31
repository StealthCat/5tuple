package auth

import (
	"sync"
	"time"
)

// Session limits from docs/architecture/privacy.md.
const (
	idleTimeout = 30 * time.Minute
	lifetime    = 12 * time.Hour
)

type sessionEntry struct {
	data   []byte
	expiry time.Time // fixed at sign-in
	idle   time.Time // moved only by touch
}

func (e sessionEntry) alive(now time.Time) bool {
	return now.Before(e.expiry) && now.Before(e.idle)
}

// sessionStore keeps sessions in memory only, so a restart signs everyone out
// and no session reaches a disk or a backup.
//
// It owns the idle deadline instead of SCS. SCS renews on every request, which
// would let automatic polling keep an unattended page signed in, and saves the
// session again afterwards, which would let a slow request undo a sign-out.
type sessionStore struct {
	mu      sync.Mutex
	entries map[string]sessionEntry
}

func (s *sessionStore) Find(token string) ([]byte, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.entries[token]
	if !e.alive(time.Now()) {
		return nil, false, nil
	}
	return e.data, true, nil
}

// Commit is only reached for the new token made by a sign-in or a password
// change. No other request modifies a session.
func (s *sessionStore) Commit(token string, data []byte, expiry time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	for k, e := range s.entries {
		if !e.alive(now) {
			delete(s.entries, k)
		}
	}
	s.entries[token] = sessionEntry{data: data, expiry: expiry, idle: now.Add(idleTimeout)}
	return nil
}

func (s *sessionStore) Delete(token string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.entries, token)
	return nil
}

// alive reports whether a session is valid now, not when its request began.
func (s *sessionStore) alive(token string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.entries[token].alive(time.Now())
}

// touch records an interaction. It cannot bring back a session that ended.
func (s *sessionStore) touch(token string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	e := s.entries[token]
	if !e.alive(now) {
		return false
	}
	e.idle = now.Add(idleTimeout)
	s.entries[token] = e
	return true
}

// idleEnd is when the session ends without another interaction.
func (s *sessionStore) idleEnd(token string) time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e, ok := s.entries[token]; ok {
		return e.idle
	}
	return time.Now().Add(idleTimeout) // created by this request, not saved yet
}
