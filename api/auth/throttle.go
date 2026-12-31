package auth

import (
	"sync"
	"time"

	"golang.org/x/time/rate"
)

const (
	freeAttempts = 5
	firstWait    = time.Minute
	longestWait  = 15 * time.Minute
	forgetAfter  = time.Hour
	// Attempts per minute across all names. This also bounds the memory held
	// per name and the time spent hashing.
	attemptsPerMinute = 30
)

type attempts struct {
	count int
	until time.Time
	last  time.Time
}

// throttle slows password guessing. It treats unknown names like real ones,
// so it does not reveal which names exist.
type throttle struct {
	mu    sync.Mutex
	all   *rate.Limiter
	names map[string]*attempts
}

func newThrottle() *throttle {
	return &throttle{
		all:   rate.NewLimiter(rate.Every(time.Minute/attemptsPerMinute), attemptsPerMinute),
		names: make(map[string]*attempts),
	}
}

// begin counts an attempt before the password is checked, so parallel guesses
// cannot slip past the limit. A positive result means wait and do not check.
func (t *throttle) begin(name string) time.Duration {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := time.Now()
	for k, a := range t.names {
		if now.Sub(a.last) >= forgetAfter {
			delete(t.names, k)
		}
	}
	a := t.names[name]
	if a != nil && now.Before(a.until) {
		return a.until.Sub(now)
	}
	if !t.all.AllowN(now, 1) {
		return time.Minute / attemptsPerMinute
	}
	if a == nil {
		a = &attempts{}
		t.names[name] = a
	}
	a.count++
	a.last = now
	if over := a.count - freeAttempts; over >= 0 {
		a.until = now.Add(min(firstWait<<min(over, 10), longestWait))
	}
	return 0
}

func (t *throttle) succeeded(name string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.names, name)
}
