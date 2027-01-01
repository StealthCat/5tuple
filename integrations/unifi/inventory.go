package unifi

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"sync"
	"time"
)

type State string

const (
	Disabled    State = "disabled"
	Unavailable State = "unavailable"
	None        State = "none"
	Resolved    State = "resolved"
	Conflict    State = "conflict"
)

// Basis says how a statement is known. There is no basis for a switch port: the API names none.
type Basis string

const (
	Reported Basis = "reported" // the controller said so, at the times given
	Inferred Basis = "inferred" // 5Tuple concluded it from an address range or a VLAN number
)

// Kind says what a name is. The client list has one field, "name", and the schema we have does
// not say whether that is the hostname or a nickname given by an operator. So it is Unclear.
type Kind string

const (
	Unclear  Kind = "unclear"
	Nickname Kind = "nickname"
	Hostname Kind = "hostname"
)

// Name has the fields of Identity.names in the read API.
type Name struct {
	Name       string    `json:"name"`
	Evidence   string    `json:"evidence"`   // always "inventory"
	Confidence string    `json:"confidence"` // "medium" if seen around the whole time, else "low"; never "high"
	From       time.Time `json:"valid_from_utc"`
	To         time.Time `json:"valid_to_utc"`
	Kind       Kind      `json:"-"`
}

// Attachment is the device that the controller reported as the client's uplink. An unmanaged
// switch may sit between them, so it is a hint. It never names a port.
type Attachment struct {
	Kind     string // wired, wireless, vpn or teleport
	Device   string // empty if not given or not known
	Basis    Basis
	Port     string    // always "unknown": the API does not say
	From, To time.Time // first and last seen
}

// Label is the configured network that fits the address or VLAN number as of AsOf.
type Label struct {
	State State
	Names []string
	Basis Basis
	AsOf  time.Time
}

type Answer struct {
	State       State
	Holders     int // clients that had the address in that time
	Names       []Name
	Attachments []Attachment // several: the client moved
	Network     Label
}

// Health holds counts and fixed words only.
type Health struct {
	State              State
	Reason             Reason
	Whole              bool // the last list proves who was not connected
	Observed, NextTry  time.Time
	Clients, Addressed int
}

// Switches are the three gates in docs/architecture/privacy.md. All are needed.
type Switches struct{ Detail, Identity, Inventory bool }

type Options struct {
	Switches Switches
	Networks []netip.Prefix // the approved networks; nothing else is kept or answered
	now      func() time.Time
}

const (
	maxNames  = 20               // as in the read API
	keep      = 14 * time.Minute // below the 15 minutes in the privacy policy
	sweep     = 30 * time.Second
	refresh   = time.Minute
	slow      = 10 * time.Minute // networks and devices change rarely
	bridge    = 3 * time.Minute  // two sightings further apart are not joined
	deadline  = 10 * time.Second
	firstWait = 10 * time.Second
	maxWait   = 10 * time.Minute
	authWait  = 5 * time.Minute
	maxPause  = time.Hour // also if the controller asks for more
)

// sighting is one client with one address on one uplink, seen without a gap.
type sighting struct {
	client
	from, to time.Time
	stays    []stay
}

// stay is the name of the uplink device as it was known at each of those looks.
type stay struct {
	device   string
	from, to time.Time
}

// snapshot is one complete read of the clients. It remembers which addresses were in use, without by
// whom, so that a later list cannot make it say that nobody had one.
type snapshot struct {
	at    time.Time
	whole bool // a missing client was not connected
	held  map[netip.Addr]bool
}

// config is one read of the networks and devices. It counts until the next read is due.
type config struct {
	networks []network
	devices  map[string]string
	whole    bool // no network or address range is missing
	hidden   bool // the IPv6 range of a network is not given
	at       time.Time
}

func (c config) covers(from, to time.Time) bool {
	return !from.Before(c.at) && to.Before(c.at.Add(slow))
}

type Inventory struct {
	c      *controller
	o      Options
	ctx    context.Context
	cancel context.CancelFunc
	busy   chan struct{}

	mu                 sync.Mutex
	closed             bool
	seen               []sighting
	configs            []config   // the oldest first
	looks              []snapshot // the oldest first
	reason             Reason
	next               time.Time
	failures           int
	clients, addressed int
}

// New returns an inventory that asks nobody unless every switch is on.
func New(c Config, o Options) (*Inventory, error) {
	if o.now == nil {
		o.now = time.Now
	}
	clock := o.now
	o.now = func() time.Time { return clock().UTC().Truncate(time.Millisecond) }
	v := &Inventory{o: o, busy: make(chan struct{}, 1)}
	v.ctx, v.cancel = context.WithCancel(context.Background())
	if !o.Switches.Detail || !o.Switches.Identity || !o.Switches.Inventory {
		v.closed = true
		return v, nil
	}
	if len(o.Networks) == 0 {
		return nil, errors.New("the inventory needs approved networks")
	}
	for _, p := range o.Networks {
		if !p.IsValid() || p != p.Masked() || p.Addr().Is4In6() || p.Bits() < 8 || p.Addr().Is6() && p.Bits() < 32 {
			return nil, errors.New("approved networks must be exact prefixes, at least /8 for IPv4 and /32 for IPv6")
		}
	}
	var err error
	if v.c, err = newController(c); err != nil {
		return nil, err
	}
	go func() {
		t := time.NewTicker(sweep)
		defer t.Stop()
		for {
			select {
			case <-t.C:
				v.purge()
			case <-v.ctx.Done():
				return
			}
		}
	}()
	return v, nil
}

// Close stops a running request and forgets everything. It then acts as disabled.
func (v *Inventory) Close() {
	v.cancel()
	v.mu.Lock()
	defer v.mu.Unlock()
	v.closed = true
	v.forget()
}

func (v *Inventory) forget() {
	v.seen, v.configs, v.looks, v.clients, v.addressed = nil, nil, nil, 0, 0
}

func (v *Inventory) purge() {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.expire(v.o.now())
}

// expire drops what is too old, including the early part of a long sighting. If the clock was set
// back, the age of the evidence is unknown, so all of it goes.
func (v *Inventory) expire(now time.Time) {
	if now.Before(v.last().at) || now.Before(v.latest().at) {
		v.forget()
	}
	if latest := now.Add(maxPause); v.next.After(latest) {
		v.next = latest
	}
	cut := now.Add(-keep)
	v.seen = slices.DeleteFunc(v.seen, func(s sighting) bool { return !s.to.After(cut) })
	for i := range v.seen {
		s := &v.seen[i]
		s.stays = slices.DeleteFunc(s.stays, func(x stay) bool { return !x.to.After(cut) })
		if s.from.Before(cut) {
			s.from = cut
		}
		if s.stays[0].from.Before(cut) { // the last one ends with the sighting, so there is one
			s.stays[0].from = cut
		}
	}
	v.configs = slices.DeleteFunc(v.configs, func(c config) bool { return !c.at.After(cut) })
	v.looks = slices.DeleteFunc(v.looks, func(l snapshot) bool { return !l.at.After(cut) })
	if len(v.looks) == 0 {
		v.clients, v.addressed = 0, 0
	}
}

// last is the last read of the clients, or an empty one.
func (v *Inventory) last() snapshot {
	if len(v.looks) == 0 {
		return snapshot{}
	}
	return v.looks[len(v.looks)-1]
}

// latest is the last read of the configuration, or an empty one.
func (v *Inventory) latest() config {
	if len(v.configs) == 0 {
		return config{}
	}
	return v.configs[len(v.configs)-1]
}

func (v *Inventory) Health() Health {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.closed {
		return Health{State: Disabled}
	}
	v.expire(v.o.now())
	h := Health{State: Resolved, Reason: v.reason, Whole: v.last().whole, Observed: v.last().at, NextTry: v.next, Clients: v.clients, Addressed: v.addressed}
	if len(v.looks) == 0 {
		h.State = Unavailable
	}
	return h
}

func (v *Inventory) approved(a netip.Addr) bool {
	return a.Zone() == "" && slices.ContainsFunc(v.o.Networks, func(p netip.Prefix) bool { return p.Contains(a) })
}

// Lookup describes an address during from..to. vlan is the number seen in the flow, or 0.
// The caller must have checked that the user may read identities.
func (v *Inventory) Lookup(ctx context.Context, a netip.Addr, vlan int, from, to time.Time) Answer {
	off := Answer{State: Disabled, Names: []Name{}, Network: Label{State: Disabled}}
	v.mu.Lock()
	closed := v.closed
	v.mu.Unlock()
	if closed || !v.approved(a) || to.Before(from) {
		return off
	}
	ctx, cancel := context.WithTimeout(ctx, deadline)
	defer cancel()
	defer context.AfterFunc(v.ctx, cancel)()
	v.update(ctx)

	v.mu.Lock()
	defer v.mu.Unlock()
	if v.closed {
		return off
	}
	now := v.o.now()
	v.expire(now)
	out := Answer{State: None, Names: []Name{}, Network: v.label(a, vlan, from, to)}
	var holders, names []string
	for _, s := range v.seen {
		if s.address != a {
			continue
		}
		// After the last look a client may have left, so the next minute is only a guess.
		if s.from.After(to) || s.to.Add(refresh).Before(from) || s.to.Before(from) && !s.to.Equal(v.last().at) {
			continue
		}
		if !slices.Contains(holders, s.id) {
			holders = append(holders, s.id)
		}
		for _, x := range s.stays {
			if !x.from.After(to) && (!x.to.Before(from) || x.to.Equal(s.to)) {
				out.Attachments = append(out.Attachments, Attachment{s.kind, x.device, Reported, "unknown", x.from, x.to})
			}
		}
		if s.name == "" {
			continue
		}
		if !slices.Contains(names, s.name) {
			names = append(names, s.name)
		}
		if len(out.Names) == maxNames {
			continue
		}
		n := Name{s.name, "inventory", "low", s.from, s.to, Unclear}
		if !s.from.After(from) && !s.to.Before(to) {
			n.Confidence = "medium"
		}
		out.Names = append(out.Names, n)
	}
	out.Holders = len(holders)
	switch {
	case len(holders) > 1 || len(names) > 1:
		out.State = Conflict
		for i := range out.Names {
			out.Names[i].Confidence = "low"
		}
	case len(names) == 1:
		out.State = Resolved
	case len(holders) == 0 && !v.absent(a, from, to):
		out.State = Unavailable
	}
	return out
}

// absent reports whether a list proves that no connected client had the address. It speaks for the
// minute after it, until the next list, and never for an earlier time.
func (v *Inventory) absent(a netip.Addr, from, to time.Time) bool {
	for i, l := range v.looks {
		if l.whole && !l.held[a] && !from.Before(l.at) && !to.After(l.at.Add(refresh)) &&
			(i == len(v.looks)-1 || to.Before(v.looks[i+1].at)) {
			return true
		}
	}
	return false
}

// label concludes the network from the address, and checks it against the VLAN number. The
// configuration counts from the moment it was read until the next read, or until that is due.
// It is never used for an earlier time, and an older one is never replaced by a newer name.
func (v *Inventory) label(a netip.Addr, vlan int, from, to time.Time) Label {
	var c config
	for _, x := range v.configs { // they never overlap: the next is read when the last one ends
		if x.covers(from, to) {
			c = x
		}
	}
	// If a network or range may be missing, it could fit better than any other. So none is named,
	// also if nothing was read for that time.
	if !c.whole || c.hidden && a.Is6() {
		return Label{State: Unavailable, Basis: Inferred, AsOf: c.at}
	}
	l := Label{State: None, Basis: Inferred, AsOf: c.at}
	var fit, numbered []network
	bits := -1
	for _, n := range c.networks {
		if n.vlan == 0 {
			continue
		}
		if vlan != 0 && n.vlan == vlan {
			numbered = append(numbered, n)
		}
		for _, p := range n.prefixes {
			if p.Contains(a) && p.Bits() >= bits {
				if p.Bits() > bits {
					fit, bits = nil, p.Bits()
				}
				if !slices.ContainsFunc(fit, func(x network) bool { return x.id == n.id }) {
					fit = append(fit, n)
				}
			}
		}
	}
	all := fit
	for _, n := range numbered {
		if !slices.ContainsFunc(all, func(x network) bool { return x.id == n.id }) {
			all = append(all, n)
		}
	}
	for _, n := range all {
		l.Names = append(l.Names, n.name)
	}
	switch {
	case len(all) > 1, len(fit) == 1 && vlan != 0 && fit[0].vlan != vlan:
		l.State = Conflict
	case len(all) == 1:
		l.State = Resolved
	}
	return l
}

// update asks the controller when that is due. There is one attempt and no retry loop.
func (v *Inventory) update(ctx context.Context) {
	select {
	case v.busy <- struct{}{}:
		defer func() { <-v.busy }()
	case <-ctx.Done():
		return
	}
	if ctx.Err() != nil { // left while waiting, so nothing is sent
		return
	}
	v.mu.Lock()
	now := v.o.now()
	v.expire(now)
	due := !v.closed && !now.Before(v.next) && (len(v.looks) == 0 || now.Sub(v.last().at) >= refresh)
	slowDue := !v.latest().covers(now, now)
	v.mu.Unlock()
	if !due {
		return
	}
	budget := maxRequests
	// The configuration comes first, so that it covers the time of the clients. If it is merely
	// out of reach, the clients are still asked for.
	var err error
	if slowDue {
		err = v.slowPart(ctx, &budget)
	}
	if reason(err) == OK || reason(err) == Unreachable && ctx.Err() == nil {
		found, whole, e := list(ctx, v.c, &budget, v.o.now, "/clients", maxClients, parseClient)
		if e == nil {
			v.mu.Lock()
			v.merge(found, whole, v.o.now())
			v.mu.Unlock()
		} else {
			err = e
		}
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.closed {
		return
	}
	if err == nil {
		v.reason, v.failures, v.next = OK, 0, time.Time{}
		return
	}
	v.failed(err, ctx.Err())
}

func reason(err error) Reason {
	if err == nil {
		return OK
	}
	f := &failure{reason: Unreachable}
	errors.As(err, &f)
	return f.reason
}

// failed notes a failed read. left is set if the caller did not wait for it.
func (v *Inventory) failed(err, left error) {
	f := &failure{reason: Unreachable}
	errors.As(err, &f)
	if f.reason == Unreachable && errors.Is(left, context.Canceled) {
		// That says nothing about the controller, unlike an answer that did arrive. But it was
		// asked, so the next caller waits as long as after a whole read.
		v.reason, v.next = Canceled, v.o.now().Add(refresh)
		return
	}
	v.reason = f.reason
	v.failures++
	wait := min(firstWait<<min(v.failures-1, 6), maxWait)
	switch f.reason {
	case Auth, Denied: // access was withdrawn
		v.forget()
		wait = authWait
	case Schema, TooLarge: // what was read before may have been misread too
		v.forget()
	case RateLimited:
		wait = min(max(f.wait, wait, refresh), maxPause)
	}
	v.next = v.o.now().Add(wait)
}

// merge adds a list that was complete at now.
func (v *Inventory) merge(found []client, whole bool, now time.Time) {
	if v.closed { // the answer came too late
		return
	}
	v.expire(now)
	l := snapshot{at: now, whole: whole, held: map[netip.Addr]bool{}}
	var devices map[string]string // none if the last read is too old
	if c := v.latest(); c.covers(now, now) {
		devices = c.devices
	}
	v.clients, v.addressed = len(found), 0
	for _, c := range found {
		if !c.address.IsValid() || !v.approved(c.address) {
			continue
		}
		v.addressed++
		l.held[c.address] = true
		// connectedAt tells whether the connection lasted. It does not say how long the address
		// was held, so nothing starts before the first sighting.
		i := slices.IndexFunc(v.seen, func(s sighting) bool {
			return s.client == c && !c.connected.IsZero() && now.Sub(s.to) <= bridge
		})
		here := stay{devices[c.uplink], now, now}
		if i < 0 {
			v.seen = append(v.seen, sighting{client: c, from: now, to: now, stays: []stay{here}})
			continue
		}
		s := &v.seen[i]
		s.to = now
		if k := len(s.stays) - 1; s.stays[k].device == here.device {
			s.stays[k].to = now
		} else {
			s.stays = append(s.stays, here)
		}
	}
	slices.SortStableFunc(v.seen, func(a, b sighting) int { return a.from.Compare(b.from) })
	// Forget a client that left, and whoever held an address before its present holder.
	holders := map[netip.Addr][]string{}
	present := map[string]netip.Addr{}
	for _, s := range v.seen {
		if s.to.Equal(now) {
			holders[s.address] = append(holders[s.address], s.id)
			present[s.id] = s.address
		}
	}
	v.seen = slices.DeleteFunc(v.seen, func(s sighting) bool {
		if h := holders[s.address]; h != nil {
			return !slices.Contains(h, s.id)
		}
		_, moved := present[s.id]
		return whole || moved
	})
	v.looks = append(v.looks, l)
}

func (v *Inventory) slowPart(ctx context.Context, budget *int) error {
	clock := v.o.now
	hidden := false
	nets, whole, err := list(ctx, v.c, budget, clock, "/networks", maxNetworks, parseNetwork)
	if err != nil {
		return err
	}
	for i := range nets {
		if nets[i].vlan == 0 {
			continue
		}
		p, ok, hides, err := v.c.subnets(ctx, budget, clock, nets[i].id)
		if err != nil {
			return err
		}
		nets[i].prefixes, whole = p, whole && ok
		hidden = hidden || hides
	}
	devs, _, err := list(ctx, v.c, budget, clock, "/devices", maxDevices, parseDevice)
	if err != nil {
		return err
	}
	m := map[string]string{}
	for _, d := range devs {
		m[d[0]] = d[1]
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if !v.closed {
		now := clock() // everything was read by now
		v.expire(now)
		v.configs = append(v.configs, config{nets, m, whole, hidden, now})
	}
	return nil
}
