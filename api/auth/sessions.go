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
	expiry time.Time
	ended  bool
}

// sessionStore keeps sessions in memory only, so a restart signs everyone out
// and no session reaches a disk or a backup.
//
// SCS saves a session again at the end of every request to extend its idle
// timeout. With SCS's own memory store, a request that was still running when
// its session ended would save it back and undo the sign-out. This store
// remembers ended tokens for as long as they could have been valid.
type sessionStore struct {
	mu      sync.Mutex
	entries map[string]sessionEntry
	pruned  time.Time
}

func (s *sessionStore) Find(token string) ([]byte, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.entries[token]
	if !ok || e.ended || !time.Now().Before(e.expiry) {
		return nil, false, nil
	}
	return e.data, true, nil
}

func (s *sessionStore) Commit(token string, data []byte, expiry time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if now := time.Now(); now.Sub(s.pruned) >= time.Minute {
		s.pruned = now
		for k, e := range s.entries {
			if !now.Before(e.expiry) {
				delete(s.entries, k)
			}
		}
	}
	if !s.entries[token].ended {
		s.entries[token] = sessionEntry{data: data, expiry: expiry}
	}
	return nil
}

func (s *sessionStore) Delete(token string) error {
	if token == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.entries[token] = sessionEntry{expiry: time.Now().Add(lifetime), ended: true}
	return nil
}

func (s *sessionStore) ended(token string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.entries[token].ended
}
