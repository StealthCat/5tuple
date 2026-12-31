// Package identity finds which device held an address at the time of a flow. It only reads
// from approved private sources, and keeps what it learns in memory for a short time.
package identity

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"
)

// The states, evidence and confidence values of the read API contract.
type (
	State      string
	Evidence   string
	Confidence string
)

const (
	Disabled    State = "disabled"    // switched off, or the address is outside the approved networks
	Unavailable State = "unavailable" // a source failed and the others had no name
	None        State = "none"        // the sources answered but had no name for that time
	Resolved    State = "resolved"
	Conflict    State = "conflict" // show the address

	DHCP Evidence = "dhcp"
	PTR  Evidence = "ptr"

	High   Confidence = "high"
	Medium Confidence = "medium"
	Low    Confidence = "low"
)

// Name is untrusted text that applies from From until To only.
type Name struct {
	Name       string     `json:"name"`
	Evidence   Evidence   `json:"evidence"`
	Confidence Confidence `json:"confidence"`
	From       time.Time  `json:"valid_from_utc"`
	To         time.Time  `json:"valid_to_utc"`
}

// Identity is what is known about one address during the requested time. Its JSON is the
// Identity object of the read API.
type Identity struct {
	State State  `json:"state"`
	Names []Name `json:"names"`

	// Labels are PTR names found now for a request about the past. They do not say who held
	// the address then.
	Labels []Name `json:"-"`
	// device is set only when a lease proves one holder for the whole requested time.
	device string
}

// SameDevice reports whether leases prove that both belong to one device. Names never do:
// a temporary IPv6 address with a familiar PTR name stays separate.
func SameDevice(a, b Identity) bool { return a.device != "" && a.device == b.device }

// Lease is one address held by one device.
type Lease struct {
	Address  netip.Addr
	Device   string // hardware address or client identifier
	Name     string // chosen by the device, may be empty
	From, To time.Time
}

// LeaseSource lists the current leases. It must not change anything.
type LeaseSource interface {
	Leases(context.Context) ([]Lease, error)
}

// PTRSource returns the current PTR names of an address and how long they may be kept.
// No names and no error means that there are none.
type PTRSource interface {
	LookupPTR(context.Context, netip.Addr) (names []string, ttl time.Duration, err error)
}

const (
	// keep is below the 15 minutes in docs/architecture/privacy.md by more than sweep, so
	// that everything is gone from memory in time.
	keep  = 14 * time.Minute
	sweep = 30 * time.Second
	// recent is how far a request may lie behind the clock and still be about now.
	recent   = time.Minute
	cooldown = 10 * time.Second // after a source fails
	maxNames = 20
)

// Config needs Enabled, Networks and at least one source. Other zero values use the defaults.
type Config struct {
	Enabled  bool
	Networks []netip.Prefix // the approved networks; nothing else is ever looked up
	Leases   LeaseSource
	PTR      PTRSource

	Refresh   time.Duration // time between lease requests (1m, at most 14m)
	Timeout   time.Duration // for one Resolve call (3s)
	PerSecond int           // PTR lookups (10)
	MaxNames  int           // addresses in the PTR cache (4096)

	now func() time.Time
}

type label struct {
	names []string
	at    time.Time
	until time.Time
}

// request is one Resolve call that is waiting. A change of holder marks it, so that a PTR
// answer from before the change is neither kept nor returned.
type request struct {
	address    netip.Addr
	reassigned bool
}

type snapshot struct {
	at     time.Time
	leases map[netip.Addr][]Lease
}

// Resolver is safe for concurrent use.
type Resolver struct {
	c      Config
	key    [32]byte
	ctx    context.Context
	cancel context.CancelFunc
	busy   chan struct{} // held while asking for leases

	mu         sync.Mutex
	closed     bool
	leases     *snapshot
	leaseRetry time.Time
	labels     map[netip.Addr]label
	requests   map[*request]bool
	ptrRetry   time.Time
	tokens     float64
	filled     time.Time
}

// New checks the configuration. Without Enabled it returns a resolver that asks nobody.
func New(c Config) (*Resolver, error) {
	if c.now == nil {
		c.now = time.Now
	}
	r := &Resolver{c: c, busy: make(chan struct{}, 1), labels: map[netip.Addr]label{}, requests: map[*request]bool{}}
	r.ctx, r.cancel = context.WithCancel(context.Background())
	if !c.Enabled {
		r.closed = true
		return r, nil
	}
	if len(c.Networks) == 0 || c.Leases == nil && c.PTR == nil {
		return nil, errors.New("identity needs approved networks and at least one source")
	}
	for _, p := range c.Networks {
		if !p.IsValid() || p != p.Masked() || p.Addr().Is4In6() || p.Bits() < 8 || p.Addr().Is6() && p.Bits() < 32 {
			return nil, errors.New("approved networks must be exact prefixes, at least /8 for IPv4 and /32 for IPv6")
		}
	}
	r.c.Refresh = byDefault(c.Refresh, time.Minute)
	r.c.Timeout = byDefault(c.Timeout, 3*time.Second)
	r.c.PerSecond = byDefault(c.PerSecond, 10)
	r.c.MaxNames = byDefault(c.MaxNames, 4096)
	if r.c.Refresh < cooldown || r.c.Refresh > keep || r.c.Timeout < 0 || r.c.PerSecond < 0 || r.c.MaxNames < 0 {
		return nil, errors.New("identity limits are out of range")
	}
	rand.Read(r.key[:])
	r.tokens, r.filled = float64(r.c.PerSecond), c.now()
	go func() {
		t := time.NewTicker(sweep)
		defer t.Stop()
		for {
			select {
			case <-t.C:
				r.purge()
			case <-r.ctx.Done():
				return
			}
		}
	}()
	return r, nil
}

func byDefault[T int | time.Duration](v, def T) T {
	if v == 0 {
		return def
	}
	return v
}

// Close stops running lookups and forgets everything. The resolver then acts as disabled.
func (r *Resolver) Close() {
	r.cancel()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closed, r.leases = true, nil
	clear(r.labels)
}

// purge forgets whatever may no longer be kept, whether or not anyone asks for it.
func (r *Resolver) purge() {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.c.now()
	if s := r.leases; s != nil {
		for a, list := range s.leases {
			list = slices.DeleteFunc(list, func(l Lease) bool { return !l.To.After(now) })
			if s.leases[a] = list; len(list) == 0 {
				delete(s.leases, a)
			}
		}
		if now.Sub(s.at) >= keep {
			r.leases = nil
		}
	}
	for a, l := range r.labels {
		if !l.until.After(now) {
			delete(r.labels, a)
		}
	}
}

func (r *Resolver) approved(a netip.Addr) bool {
	return a.Zone() == "" && slices.ContainsFunc(r.c.Networks, func(p netip.Prefix) bool { return p.Contains(a) })
}

// Resolve describes the address during from..to. Use the same time twice for a single flow.
// The caller must have checked that the user may read identities.
func (r *Resolver) Resolve(ctx context.Context, a netip.Addr, from, to time.Time) Identity {
	off := Identity{State: Disabled, Names: []Name{}}
	if r.isClosed() || !r.approved(a) || to.Before(from) {
		return off
	}
	ctx, cancel := context.WithTimeout(ctx, r.c.Timeout)
	defer cancel()
	defer context.AfterFunc(r.ctx, cancel)()

	leasesOK := r.refresh(ctx)
	q := &request{address: a}
	r.mu.Lock()
	r.requests[q] = true
	r.mu.Unlock()
	l, ptrOK := r.label(ctx, q)

	// Waiting takes time, so judge all evidence by the clock and the holder as they are now.
	r.mu.Lock()
	delete(r.requests, q)
	now, closed := r.c.now(), r.closed
	held, asOf, known := r.held(a, from, to, now)
	if q.reassigned || len(l.names) > 0 && !l.until.After(now) {
		l, ptrOK = label{}, false
	}
	r.mu.Unlock()
	if closed {
		return off
	}
	leasesOK = leasesOK && known

	out := Identity{State: None, Names: []Name{}}
	var devices, names []string
	for _, h := range held {
		if !slices.Contains(devices, h.Device) {
			devices = append(devices, h.Device)
		}
		if h.Name == "" || slices.Contains(names, h.Name) {
			continue
		}
		names = append(names, h.Name)
		n := Name{h.Name, DHCP, High, h.From.UTC(), h.To.UTC()}
		if to.After(asOf.Add(recent)) {
			n.Confidence = Medium // the lease could have changed since the source was asked
		}
		out.Names = append(out.Names, n)
	}
	if len(devices) == 1 && !held[0].From.After(from) {
		out.device = r.opaque(devices[0])
	}

	// A PTR name says what the address is called now, not who had it earlier.
	current := !to.Before(now.Add(-recent))
	agrees := false
	for _, n := range l.names {
		agrees = agrees || slices.ContainsFunc(names, func(d string) bool { return n == d || strings.HasPrefix(n, d+".") })
		x := Name{n, PTR, Low, l.at.UTC(), l.until.UTC()}
		if current {
			out.Names = append(out.Names, x)
		} else {
			out.Labels = append(out.Labels, x)
		}
	}
	labels := 0
	if current {
		labels = len(l.names)
	}
	switch {
	case len(devices) > 1, len(names) > 1, len(names) == 1 && labels > 0 && !agrees, len(names) == 0 && labels > 1:
		out.State = Conflict
		for i := range out.Names {
			if out.Names[i].Confidence == High {
				out.Names[i].Confidence = Medium
			}
		}
	case len(out.Names) > 0:
		out.State = Resolved
	case !leasesOK, current && !ptrOK:
		out.State = Unavailable
	}
	out.Names = out.Names[:min(len(out.Names), maxNames)]
	return out
}

func (r *Resolver) isClosed() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.closed
}

// opaque hides the hardware address. The key is random, so the value means nothing elsewhere.
func (r *Resolver) opaque(device string) string {
	h := hmac.New(sha256.New, r.key[:])
	h.Write([]byte(device))
	return hex.EncodeToString(h.Sum(nil))
}

// held returns the leases of an address that touch the requested time, and when the source
// was asked. It is false if there is no recent lease list. The caller holds the lock.
func (r *Resolver) held(a netip.Addr, from, to, now time.Time) (out []Lease, asOf time.Time, ok bool) {
	if r.c.Leases == nil {
		return nil, asOf, true
	}
	if r.leases == nil || now.Sub(r.leases.at) >= keep {
		return nil, asOf, false
	}
	for _, l := range r.leases.leases[a] {
		if l.To.After(now) && l.To.After(from) && (l.From.Before(to) || l.From.Equal(from)) {
			out = append(out, l)
		}
	}
	return out, r.leases.at, true
}

// refresh asks for the leases when that is due. It is false if that failed.
func (r *Resolver) refresh(ctx context.Context) bool {
	if r.c.Leases == nil {
		return true
	}
	select {
	case r.busy <- struct{}{}:
		defer func() { <-r.busy }()
	case <-ctx.Done():
		return false
	}
	r.mu.Lock()
	now := r.c.now()
	fresh, wait := r.leases != nil && now.Sub(r.leases.at) < r.c.Refresh, now.Before(r.leaseRetry)
	r.mu.Unlock()
	if fresh || wait {
		return fresh
	}
	list, err := r.c.Leases.Leases(ctx)
	next := &snapshot{at: now, leases: map[netip.Addr][]Lease{}}
	for _, l := range list {
		l.Name = cleanName(l.Name)
		// Without a holder and a sound period, a lease proves nothing.
		if l.Device == "" || !r.approved(l.Address) || !l.From.Before(l.To) || l.From.After(now.Add(recent)) || !l.To.After(now) || l.From.Year() < 2000 {
			continue
		}
		next.leases[l.Address] = append(next.leases[l.Address], l)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return false
	}
	if err != nil {
		if !errors.Is(ctx.Err(), context.Canceled) { // the caller leaving is not a failure
			r.leaseRetry = r.c.now().Add(cooldown)
		}
		return false
	}
	// A PTR answer from before a reassignment may name the previous holder.
	changed := func(a netip.Addr) bool {
		return r.leases == nil || holders(r.leases.leases[a]) != holders(next.leases[a])
	}
	for a := range r.labels {
		if changed(a) {
			delete(r.labels, a)
		}
	}
	for q := range r.requests {
		q.reassigned = q.reassigned || changed(q.address)
	}
	r.leases = next
	return true
}

func holders(list []Lease) string {
	var ids []string
	for _, l := range list {
		ids = append(ids, l.Device)
	}
	slices.Sort(ids)
	return strings.Join(slices.Compact(ids), "\n")
}

// label returns the current PTR names. It is false if they are not known.
func (r *Resolver) label(ctx context.Context, q *request) (label, bool) {
	a := q.address
	if r.c.PTR == nil {
		return label{}, true
	}
	r.mu.Lock()
	now := r.c.now()
	l, ok := r.labels[a]
	if ok && l.until.After(now) {
		r.mu.Unlock()
		return l, true
	}
	delete(r.labels, a)
	perSecond := float64(r.c.PerSecond)
	r.tokens = min(perSecond, r.tokens+max(0, now.Sub(r.filled).Seconds())*perSecond)
	r.filled = now
	if r.tokens < 1 || now.Before(r.ptrRetry) {
		r.mu.Unlock()
		return label{}, false
	}
	r.tokens--
	r.mu.Unlock()

	found, ttl, err := r.c.PTR.LookupPTR(ctx, a)
	r.mu.Lock()
	defer r.mu.Unlock()
	if err != nil {
		if !errors.Is(ctx.Err(), context.Canceled) {
			r.ptrRetry = r.c.now().Add(cooldown)
		}
		return label{}, false
	}
	// The time to live counts from the question, so a slow answer never holds too long.
	l = label{at: r.c.now(), until: now.Add(min(max(ttl, 0), keep))}
	for _, n := range found {
		if n = cleanName(n); n != "" && !slices.Contains(l.names, n) && len(l.names) < maxNames {
			l.names = append(l.names, n)
		}
	}
	slices.Sort(l.names)
	if !r.closed && !q.reassigned && l.until.After(l.at) {
		if len(r.labels) >= r.c.MaxNames {
			for old := range r.labels { // any one; this is a limit, not a ranking
				delete(r.labels, old)
				break
			}
		}
		r.labels[a] = l
	}
	return l, true
}

// cleanName returns a host name in lower case, or "" for anything else.
func cleanName(s string) string {
	s = strings.ToLower(strings.TrimSuffix(s, "."))
	if len(s) > 253 {
		return ""
	}
	for _, part := range strings.Split(s, ".") {
		if len(part) == 0 || len(part) > 63 || strings.Trim(part, "abcdefghijklmnopqrstuvwxyz0123456789-_") != "" {
			return ""
		}
	}
	return s
}

// private accepts the only places a source may be. Public resolvers never see an address.
func private(a netip.AddrPort) bool {
	ip := a.Addr()
	return a.Port() != 0 && ip.Zone() == "" && !ip.Is4In6() && (ip.IsPrivate() || ip.IsLoopback())
}
