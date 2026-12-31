package identity

import (
	"context"
	"encoding/json"
	"fmt"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"
)

var (
	ctx  = context.Background()
	noon = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	net4 = netip.MustParsePrefix("192.0.2.0/24")
	net6 = netip.MustParsePrefix("2001:db8::/64")
	one  = netip.MustParseAddr("192.0.2.14")
	two  = netip.MustParseAddr("192.0.2.32")
	six  = netip.MustParseAddr("2001:db8::14")
	temp = netip.MustParseAddr("2001:db8::a1b2:c3d4")
)

const (
	macA = "02-00-00-00-00-0a"
	macB = "02-00-00-00-00-0b"
)

// fake is both sources, with counters and switches.
type fake struct {
	sync.Mutex
	t          time.Time
	leases     []Lease
	ptr        map[netip.Addr][]string
	ttl        time.Duration
	noLeases   bool
	noDNS      bool
	asked      int
	looked     []netip.Addr
	block      chan struct{}
	ignoreStop bool
}

func (f *fake) now() time.Time      { f.Lock(); defer f.Unlock(); return f.t }
func (f *fake) add(d time.Duration) { f.Lock(); defer f.Unlock(); f.t = f.t.Add(d) }
func (f *fake) set(change func())   { f.Lock(); defer f.Unlock(); change() }

func (f *fake) Leases(context.Context) ([]Lease, error) {
	f.Lock()
	defer f.Unlock()
	f.asked++
	if f.noLeases {
		return nil, errLeases
	}
	return append([]Lease(nil), f.leases...), nil
}

func (f *fake) LookupPTR(ctx context.Context, a netip.Addr) ([]string, time.Duration, error) {
	f.Lock()
	f.looked = append(f.looked, a)
	block := f.block
	f.Unlock()
	if block != nil {
		select {
		case <-block:
		case <-ctx.Done():
			if !f.ignoreStop {
				return nil, 0, ctx.Err()
			}
		}
	}
	f.Lock()
	defer f.Unlock()
	if f.noDNS {
		return nil, 0, errDNS
	}
	return f.ptr[a], f.ttl, nil
}

func setup(t *testing.T, change func(*Config)) (*Resolver, *fake) {
	t.Helper()
	f := &fake{t: noon, ttl: 5 * time.Minute, ptr: map[netip.Addr][]string{}}
	c := Config{Enabled: true, Networks: []netip.Prefix{net4, net6}, Leases: f, PTR: f, now: f.now}
	if change != nil {
		change(&c)
	}
	r, err := New(c)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.Close)
	return r, f
}

func lease(a netip.Addr, device, name string, from, to time.Duration) Lease {
	return Lease{Address: a, Device: device, Name: name, From: noon.Add(from), To: noon.Add(to)}
}

// brief writes an identity as "state name/evidence/confidence ...".
func brief(i Identity) string {
	s := string(i.State)
	for _, n := range i.Names {
		s += fmt.Sprintf(" %s/%s/%s", n.Name, n.Evidence, n.Confidence)
	}
	for _, n := range i.Labels {
		s += " (" + n.Name + ")"
	}
	return s
}

func expect(t *testing.T, what string, got Identity, want string) {
	t.Helper()
	if brief(got) != want {
		t.Errorf("%s: got %q, want %q", what, brief(got), want)
	}
}

func TestLeaseReassignment(t *testing.T) {
	r, f := setup(t, nil)
	f.leases = []Lease{lease(one, macA, "laptop", -2*time.Hour, 6*time.Hour)}
	f.ptr[one], f.ttl = []string{"laptop.invalid."}, time.Hour // DNS would allow keeping it
	expect(t, "holder", r.Resolve(ctx, one, noon.Add(-time.Hour), noon.Add(-time.Hour)), "resolved laptop/dhcp/high (laptop.invalid)")
	first := r.Resolve(ctx, one, noon, noon)

	// The address moves to another device. DNS still has the old name.
	f.add(10 * time.Minute)
	f.set(func() { f.leases = []Lease{lease(one, macB, "camera", 8*time.Minute, 8*time.Hour)} })
	f.set(func() { f.looked = nil })
	now := f.now()
	expect(t, "now", r.Resolve(ctx, one, now, now), "conflict camera/dhcp/medium laptop.invalid/ptr/low")
	if len(f.looked) != 1 {
		t.Error("the PTR answer from before the reassignment was reused")
	}
	// Before the new lease nothing is proven, whatever DNS says.
	past := noon.Add(5 * time.Minute)
	expect(t, "before the lease", r.Resolve(ctx, one, past, past), "none (laptop.invalid)")
	expect(t, "just before", r.Resolve(ctx, one, past, noon.Add(8*time.Minute)), "none (laptop.invalid)")
	expect(t, "as it starts", r.Resolve(ctx, one, noon.Add(8*time.Minute), noon.Add(8*time.Minute)), "resolved camera/dhcp/high (laptop.invalid)")
	if SameDevice(first, r.Resolve(ctx, one, now, now)) {
		t.Error("two holders of one address count as one device")
	}
	// A range that began before the lease has a name for part of it, but no proven device.
	part := r.Resolve(ctx, one, past, noon.Add(8*time.Minute+time.Second))
	if part.State != Resolved || !part.Names[0].From.Equal(noon.Add(8*time.Minute)) || part.device != "" {
		t.Errorf("partial range: %+v", part)
	}
}

func TestStaleAndAmbiguousNames(t *testing.T) {
	for _, c := range []struct {
		what   string
		leases []Lease
		ptr    []string
		want   string
	}{
		{"nothing", nil, nil, "none"},
		{"PTR only", nil, []string{"printer.invalid."}, "resolved printer.invalid/ptr/low"},
		{"several PTR names", nil, []string{"b.invalid.", "a.invalid.", "A.invalid."}, "conflict a.invalid/ptr/low b.invalid/ptr/low"},
		{"both agree", []Lease{lease(one, macA, "NAS", -time.Hour, time.Hour)}, []string{"nas.invalid."}, "resolved nas/dhcp/high nas.invalid/ptr/low"},
		{"an alias beside the real name", []Lease{lease(one, macA, "nas", -time.Hour, time.Hour)}, []string{"nas.invalid.", "files.invalid."}, "resolved nas/dhcp/high files.invalid/ptr/low nas.invalid/ptr/low"},
		{"a longer name is not agreement", []Lease{lease(one, macA, "nas", -time.Hour, time.Hour)}, []string{"nas2.invalid."}, "conflict nas/dhcp/medium nas2.invalid/ptr/low"},
		{"a lease without a name", []Lease{lease(one, macA, "", -time.Hour, time.Hour)}, []string{"old.invalid."}, "resolved old.invalid/ptr/low"},
		{"two holders at once", []Lease{lease(one, macA, "nas", -time.Hour, time.Hour), lease(one, macB, "nas", -time.Hour, time.Hour)}, nil, "conflict nas/dhcp/medium"},
		{"expired", []Lease{lease(one, macA, "nas", -time.Hour, 0)}, nil, "none"},
		{"from the future", []Lease{lease(one, macA, "nas", time.Hour, 2*time.Hour)}, nil, "none"},
		{"no dates", []Lease{{Address: one, Device: macA, Name: "nas", To: noon.Add(time.Hour)}}, nil, "none"},
		{"no holder", []Lease{lease(one, "", "nas", -time.Hour, time.Hour)}, nil, "none"},
		{"unsafe text", []Lease{lease(one, macA, "<b>nas</b>", -time.Hour, time.Hour)}, []string{"a\u202eb.invalid.", "x y.invalid."}, "none"},
	} {
		r, f := setup(t, nil)
		f.leases, f.ptr[one] = c.leases, c.ptr
		expect(t, c.what, r.Resolve(ctx, one, noon.Add(-time.Minute), noon), c.want)
	}
}

func TestDualStack(t *testing.T) {
	r, f := setup(t, nil)
	f.leases = []Lease{lease(one, macA, "phone", -time.Hour, time.Hour), lease(six, macA, "phone", -time.Hour, time.Hour),
		lease(two, macB, "phone", -time.Hour, time.Hour)}
	f.ptr[temp] = []string{"phone.invalid."}
	at := func(a netip.Addr) Identity { return r.Resolve(ctx, a, noon, noon) }
	expect(t, "temporary address", at(temp), "resolved phone.invalid/ptr/low")
	if !SameDevice(at(one), at(six)) {
		t.Error("leases of one device are not linked")
	}
	for what, pair := range map[string][2]netip.Addr{"temporary IPv6": {one, temp}, "itself without a lease": {temp, temp}, "another device with the name": {one, two}} {
		if SameDevice(at(pair[0]), at(pair[1])) {
			t.Errorf("%s was linked by name", what)
		}
	}
	other, g := setup(t, nil)
	g.leases = f.leases
	if SameDevice(at(one), other.Resolve(ctx, one, noon, noon)) || strings.Contains(fmt.Sprintf("%+v", at(one)), macA) {
		t.Error("the device value is usable outside this process")
	}
}

func TestUnavailableSources(t *testing.T) {
	r, f := setup(t, nil)
	f.noLeases, f.noDNS = true, true
	expect(t, "both down", r.Resolve(ctx, one, noon, noon), "unavailable")
	for range 50 {
		r.Resolve(ctx, one, noon, noon)
	}
	if f.asked != 1 || len(f.looked) != 1 {
		t.Errorf("failing sources were asked %d and %d times", f.asked, len(f.looked))
	}
	f.add(cooldown)
	f.set(func() { f.noDNS, f.ptr[one] = false, []string{"nas.invalid."} })
	expect(t, "DNS is back", r.Resolve(ctx, one, f.now(), f.now()), "resolved nas.invalid/ptr/low")
	expect(t, "the past needs leases", r.Resolve(ctx, one, noon.Add(-time.Hour), noon.Add(-time.Hour)), "unavailable (nas.invalid)")
	f.add(cooldown)
	f.set(func() { f.noLeases, f.leases = false, []Lease{lease(one, macA, "nas", -time.Hour, time.Hour)} })
	expect(t, "all back", r.Resolve(ctx, one, f.now(), f.now()), "resolved nas/dhcp/high nas.invalid/ptr/low")

	// With the lease source down again, the last answer weakens and then goes.
	f.set(func() { f.noLeases = true })
	f.add(2 * time.Minute)
	expect(t, "unconfirmed", r.Resolve(ctx, one, f.now(), f.now()), "resolved nas/dhcp/medium nas.invalid/ptr/low")
	f.set(func() { f.noDNS = true })
	f.add(keep)
	expect(t, "too old", r.Resolve(ctx, one, f.now(), f.now()), "unavailable")
}

func TestCacheAndLimits(t *testing.T) {
	r, f := setup(t, func(c *Config) { c.PerSecond, c.MaxNames = 5, 3 })
	f.ptr[one] = []string{"nas.invalid."}
	lookups := func(a netip.Addr) int {
		f.set(func() { f.looked = nil })
		r.Resolve(ctx, a, f.now(), f.now())
		return len(f.looked)
	}
	check := func(what string, got, want int) {
		t.Helper()
		if got != want {
			t.Errorf("%s: got %d, want %d", what, got, want)
		}
	}
	check("first", lookups(one), 1)
	check("cached", lookups(one), 0)
	check("no name", lookups(two), 1)
	check("no name, cached", lookups(two), 0)
	check("lease requests", f.asked, 1)
	f.add(5*time.Minute - time.Second)
	check("just before the TTL", lookups(one), 0)
	f.add(time.Second)
	check("at the TTL", lookups(one), 1)

	// A long TTL is cut to the limit, and a zero TTL is not kept.
	f.set(func() { f.ttl = 24 * time.Hour })
	f.add(time.Hour)
	check("long TTL", lookups(one), 1)
	f.add(keep)
	check("after the limit", lookups(one), 1)
	f.set(func() { f.ttl = 0 })
	f.add(time.Hour)
	check("zero TTL", lookups(one)+lookups(one), 2)

	// The rate and the cache size are bounded.
	f.set(func() { f.ttl = time.Hour; f.looked = nil })
	f.add(time.Hour)
	limited := 0
	for i := range 20 {
		if r.Resolve(ctx, netip.AddrFrom4([4]byte{192, 0, 2, byte(100 + i)}), f.now(), f.now()).State == Unavailable {
			limited++
		}
	}
	check("lookups in one second", len(f.looked), 5)
	check("told that nothing was looked up", limited, 15)
	check("cache size", len(r.labels), 3)
	f.add(time.Second)
	check("a second later", lookups(one), 1)
}

func TestNothingIsKeptTooLong(t *testing.T) {
	if keep+sweep > 15*time.Minute {
		t.Error("the cache can exceed the privacy limit")
	}
	r, f := setup(t, nil)
	f.ttl = 24 * time.Hour
	f.leases = []Lease{lease(one, macA, "nas", -time.Hour, 5*time.Minute), lease(two, macB, "tv", -time.Hour, 24*time.Hour)}
	r.Resolve(ctx, one, noon, noon)
	f.add(5 * time.Minute)
	r.purge() // what the timer does, with no request coming in
	if len(r.leases.leases) != 1 {
		t.Error("an expired lease is still in memory")
	}
	f.add(9 * time.Minute)
	r.purge()
	if r.leases != nil || len(r.labels) != 0 {
		t.Error("data is still in memory after the limit")
	}
}

func TestOffByDefault(t *testing.T) {
	f := &fake{t: noon}
	r, err := New(Config{Networks: []netip.Prefix{net4}, Leases: f, PTR: f})
	if err != nil {
		t.Fatal(err)
	}
	expect(t, "not enabled", r.Resolve(ctx, one, noon, noon), "disabled")
	r, f2 := setup(t, nil)
	for _, a := range []netip.Addr{{}, netip.MustParseAddr("198.51.100.42"), netip.MustParseAddr("8.8.8.8"), netip.MustParseAddr("::ffff:192.0.2.14"), netip.MustParseAddr("2001:db8::14%eth0"), netip.MustParseAddr("2001:db8:1::3")} {
		expect(t, "outside the approved networks", r.Resolve(ctx, a, noon, noon), "disabled")
	}
	if f.asked+f2.asked+len(f.looked)+len(f2.looked) != 0 {
		t.Error("a source was asked")
	}
	for what, c := range map[string]Config{
		"no networks": {PTR: f}, "no source": {Networks: []netip.Prefix{net4}}, "everything": {PTR: f, Networks: []netip.Prefix{netip.MustParsePrefix("0.0.0.0/0")}},
		"host bits": {PTR: f, Networks: []netip.Prefix{netip.MustParsePrefix("192.0.2.1/24")}}, "long refresh": {PTR: f, Networks: []netip.Prefix{net4}, Refresh: time.Hour},
		"negative limit": {PTR: f, Networks: []netip.Prefix{net4}, PerSecond: -1},
	} {
		c.Enabled = true
		if _, err := New(c); err == nil {
			t.Errorf("accepted: %s", what)
		}
	}
}

func TestCloseWithdraws(t *testing.T) {
	r, f := setup(t, nil)
	f.leases = []Lease{lease(one, macA, "nas", -time.Hour, time.Hour)}
	f.ptr[two] = []string{"tv.invalid."}
	r.Resolve(ctx, one, noon, noon)
	f.set(func() { f.block, f.ignoreStop = make(chan struct{}), true }) // a source that answers after the stop
	done := make(chan Identity)
	go func() { done <- r.Resolve(ctx, two, noon, noon) }()
	for looking := false; !looking; time.Sleep(time.Millisecond) {
		f.set(func() { looking = len(f.looked) == 2 })
	}
	r.Close()
	select {
	case got := <-done:
		expect(t, "running lookup", got, "disabled")
	case <-time.After(2 * time.Second):
		t.Fatal("Close does not stop a lookup")
	}
	expect(t, "afterwards", r.Resolve(ctx, one, noon, noon), "disabled")
	if r.leases != nil || len(r.labels) != 0 || r.ctx.Err() == nil {
		t.Error("something is left after Close")
	}
}

// slow is a PTR source whose answers wait until the test releases them, in any order.
type slow struct {
	started chan chan slowAnswer
}

type slowAnswer struct {
	name string
	ttl  time.Duration
}

func (s slow) LookupPTR(context.Context, netip.Addr) ([]string, time.Duration, error) {
	c := make(chan slowAnswer)
	s.started <- c
	a := <-c
	return []string{a.name}, a.ttl, nil
}

// ask starts a request for the current time and waits until its PTR lookup is running.
func (s slow) ask(r *Resolver, f *fake) (release chan slowAnswer, result chan Identity) {
	result = make(chan Identity, 1)
	at := f.now()
	go func() { result <- r.Resolve(ctx, one, at, at) }()
	return <-s.started, result
}

func setupSlow(t *testing.T, leases ...Lease) (slow, *Resolver, *fake) {
	s := slow{make(chan chan slowAnswer)}
	r, f := setup(t, func(c *Config) { c.PTR, c.Timeout = s, time.Minute })
	f.leases = leases
	return s, r, f
}

func TestReassignedDuringLookup(t *testing.T) {
	a := lease(one, macA, "laptop", -time.Hour, time.Hour)
	b := lease(one, macB, "camera", time.Minute, time.Hour)
	old, current := slowAnswer{"laptop.invalid.", 10 * time.Minute}, slowAnswer{"camera.invalid.", 10 * time.Minute}
	const good = "resolved camera/dhcp/high camera.invalid/ptr/low"

	t.Run("old answer last", func(t *testing.T) {
		s, r, f := setupSlow(t, a)
		releaseA, first := s.ask(r, f)
		f.add(2 * time.Minute)
		f.set(func() { f.leases = []Lease{b} })
		releaseB, second := s.ask(r, f)
		releaseB <- current
		expect(t, "new holder", <-second, good)
		releaseA <- old
		expect(t, "old request", <-first, "none")
		expect(t, "afterwards", r.Resolve(ctx, one, f.now(), f.now()), good) // from the cache, or this would hang
	})
	t.Run("old answer first, nothing newer cached", func(t *testing.T) {
		s, r, f := setupSlow(t, a)
		releaseA, first := s.ask(r, f)
		f.add(2 * time.Minute)
		f.set(func() { f.leases = []Lease{b} })
		releaseB, second := s.ask(r, f)
		releaseA <- old
		expect(t, "old request", <-first, "none")
		if len(r.labels) != 0 {
			t.Error("the old answer was kept")
		}
		releaseB <- current
		expect(t, "new holder", <-second, good)
	})
	t.Run("back to the first holder", func(t *testing.T) {
		s, r, f := setupSlow(t, a)
		releaseA, first := s.ask(r, f)
		for _, l := range []Lease{b, a} {
			f.add(time.Minute)
			f.set(func() { f.leases = []Lease{l} })
			release, result := s.ask(r, f)
			release <- current
			<-result
		}
		f.add(time.Minute)
		r.Resolve(ctx, one, f.now(), f.now()) // reads the leases again, with no change this time
		releaseA <- old
		<-first
		if l := r.labels[one]; len(l.names) != 1 || l.names[0] != "camera.invalid" {
			t.Errorf("kept %v", l.names)
		}
	})
	t.Run("same holder", func(t *testing.T) {
		s, r, f := setupSlow(t, a)
		release, result := s.ask(r, f)
		f.add(30 * time.Second)
		release <- old
		expect(t, "an ordinary slow answer", <-result, "resolved laptop/dhcp/high laptop.invalid/ptr/low")
	})
}

func TestExpiredDuringLookup(t *testing.T) {
	t.Run("PTR", func(t *testing.T) {
		s, r, f := setupSlow(t)
		release, result := s.ask(r, f)
		f.add(2 * time.Second)
		release <- slowAnswer{"nas.invalid.", time.Second}
		expect(t, "outlived", <-result, "unavailable")
		if len(r.labels) != 0 {
			t.Error("an expired name was kept")
		}
		// At the exact end it is over, just before it is not.
		for wait, want := range map[time.Duration]string{time.Second: "unavailable", time.Second - 1: "resolved nas.invalid/ptr/low"} {
			s, r, f := setupSlow(t)
			release, result := s.ask(r, f)
			f.add(wait)
			release <- slowAnswer{"nas.invalid.", time.Second}
			got := <-result
			expect(t, wait.String(), got, want)
			for _, n := range got.Names {
				if !n.To.After(f.now()) || n.From.After(f.now()) {
					t.Errorf("%s: not valid now: %+v", wait, n)
				}
			}
		}
	})
	t.Run("lease", func(t *testing.T) {
		s, r, f := setupSlow(t, lease(one, macA, "nas", -time.Hour, time.Second))
		release, result := s.ask(r, f)
		f.add(2 * time.Second)
		release <- slowAnswer{"nas.invalid.", time.Minute}
		got := <-result
		expect(t, "only the PTR name is left", got, "resolved nas.invalid/ptr/low")
		if got.device != "" {
			t.Error("an ended lease still proves a device")
		}
	})
	t.Run("lease for the past", func(t *testing.T) {
		s, r, f := setupSlow(t, lease(one, macA, "nas", -time.Hour, time.Hour))
		result := make(chan Identity, 1)
		go func() { result <- r.Resolve(ctx, one, noon.Add(-30*time.Minute), noon.Add(-30*time.Minute)) }()
		release := <-s.started
		f.add(2 * time.Second)
		release <- slowAnswer{"other.invalid.", time.Second}
		expect(t, "a valid lease stays without the label", <-result, "resolved nas/dhcp/high")
	})
}

func TestCallerLeavingIsNotAFailure(t *testing.T) {
	r, f := setup(t, nil)
	f.ptr[one] = []string{"nas.invalid."}
	f.block = make(chan struct{})
	gone, cancel := context.WithCancel(ctx)
	cancel()
	r.Resolve(gone, one, noon, noon)
	f.set(func() { f.block = nil })
	expect(t, "next caller", r.Resolve(ctx, one, noon, noon), "resolved nas.invalid/ptr/low")
}

func TestConcurrentUse(t *testing.T) {
	r, f := setup(t, func(c *Config) { c.PerSecond = 1000 })
	f.leases = []Lease{lease(one, macA, "nas", -time.Hour, 20*time.Hour)}
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			for range 50 {
				if i := r.Resolve(ctx, one, noon, noon); i.State != Resolved {
					t.Error(brief(i))
				}
				f.add(time.Second)
				r.purge()
			}
		})
	}
	wg.Wait()
}

// The JSON must stay the Identity object of the read API.
func TestJSON(t *testing.T) {
	r, f := setup(t, nil)
	f.leases = []Lease{lease(one, macA, "nas", -time.Hour, time.Hour)}
	f.ptr[one] = []string{"old.invalid."}
	for _, c := range []struct {
		i    Identity
		want string
	}{
		{r.Resolve(ctx, one, noon.Add(-30*time.Minute), noon.Add(-30*time.Minute)), `{"state":"resolved","names":[{"name":"nas","evidence":"dhcp","confidence":"high","valid_from_utc":"2026-12-01T11:00:00Z","valid_to_utc":"2026-12-01T13:00:00Z"}]}`},
		{r.Resolve(ctx, two, noon, noon), `{"state":"none","names":[]}`},
		{r.Resolve(ctx, netip.Addr{}, noon, noon), `{"state":"disabled","names":[]}`},
	} {
		b, err := json.Marshal(c.i)
		if err != nil || string(b) != c.want {
			t.Errorf("got %s %v, want %s", b, err, c.want)
		}
	}
}
