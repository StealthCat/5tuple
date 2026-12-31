package auth

import (
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"

	"golang.org/x/time/rate"
)

const (
	freeAttempts = 5
	firstWait    = time.Minute
	longestWait  = 15 * time.Minute
	forgetAfter  = time.Hour

	// Attempts per minute for one client. Well below the shared limit, so one
	// client cannot use it up.
	clientPerMinute = 5
	clientBurst     = 10
	// Attempts per minute for everyone. This also bounds the memory held for
	// names and clients, and the time spent hashing.
	attemptsPerMinute = 30
)

type attempts struct {
	count int
	until time.Time
	last  time.Time
	stamp string
}

// throttle slows password guessing. It treats unknown names like real ones,
// so it does not reveal which names exist.
type throttle struct {
	mu      sync.Mutex
	all     *rate.Limiter
	names   map[string]*attempts
	clients map[netip.Prefix]*rate.Limiter
}

func newThrottle() *throttle {
	return &throttle{
		all:     rate.NewLimiter(rate.Every(time.Minute/attemptsPerMinute), attemptsPerMinute),
		names:   make(map[string]*attempts),
		clients: make(map[netip.Prefix]*rate.Limiter),
	}
}

// begin counts an attempt before the password is checked, so parallel guesses
// cannot slip past the limit. A positive result means wait and do not check.
// A changed stamp means the account was recovered or changed, which clears the
// wait on its name.
func (t *throttle) begin(name, stamp string, client netip.Prefix) time.Duration {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := time.Now()
	for k, a := range t.names {
		if now.Sub(a.last) >= forgetAfter {
			delete(t.names, k)
		}
	}
	for k, c := range t.clients {
		if c.TokensAt(now) >= clientBurst {
			delete(t.clients, k)
		}
	}
	a := t.names[name]
	if a != nil && a.stamp != stamp {
		a = nil
	}
	if a != nil && now.Before(a.until) {
		return a.until.Sub(now)
	}
	c := t.clients[client]
	if c != nil && c.TokensAt(now) < 1 {
		return time.Minute / clientPerMinute
	}
	// Entries are only added past the shared limit, which keeps both maps small.
	if !t.all.AllowN(now, 1) {
		return time.Minute / attemptsPerMinute
	}
	if c == nil {
		c = rate.NewLimiter(rate.Every(time.Minute/clientPerMinute), clientBurst)
		t.clients[client] = c
	}
	c.AllowN(now, 1)
	if a == nil {
		a = &attempts{stamp: stamp}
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

// client identifies who is connecting, for throttling only. A forwarding
// header counts only on a connection from the configured proxy, and only its
// last entry, which is the one that proxy added.
func (s *Service) client(r *http.Request) netip.Prefix {
	peer, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		return netip.Prefix{}
	}
	addr := peer.Addr().Unmap()
	if s.proxy.IsValid() && addr == s.proxy {
		list := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",")
		if a, err := netip.ParseAddr(strings.TrimSpace(list[len(list)-1])); err == nil {
			addr = a.Unmap()
		}
	}
	bits := addr.BitLen()
	if addr.Is6() {
		bits = 64 // one host can use every address in its network
	}
	p, _ := addr.WithZone("").Prefix(bits)
	return p
}
