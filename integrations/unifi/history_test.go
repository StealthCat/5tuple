package unifi

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math/rand/v2"
	"net/http"
	"net/netip"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestRandomHistories compares every answer with what the controller really said, over invented
// histories of clients that come, go, move, swap addresses and are refused or half listed.
func TestRandomHistories(t *testing.T) {
	runs := 100
	if n, err := strconv.Atoi(os.Getenv("HISTORIES")); err == nil {
		runs = n
	}
	states := map[State]int{}
	var lock sync.Mutex
	var g sync.WaitGroup
	var seeds atomic.Int64
	for range runtime.GOMAXPROCS(0) { // each history has its own controller and clock
		g.Go(func() {
			for !t.Failed() {
				seed := seeds.Add(1) - 1
				if seed >= int64(runs) {
					return
				}
				mine := map[State]int{}
				if history(t, uint64(seed), mine); t.Failed() {
					t.Error("seed", seed, "or one beside it")
				}
				lock.Lock()
				for s, n := range mine {
					states[s] += n
				}
				lock.Unlock()
			}
		})
	}
	if g.Wait(); t.Failed() {
		return
	}
	for _, s := range []State{None, Resolved, Conflict, Unavailable} {
		if states[s] == 0 {
			t.Error("never reached", s)
		}
	}
	t.Log(states)
}

type look struct {
	at    time.Time
	whole bool
	held  map[string][]string // address: names
	up    map[string]int      // name: uplink device
	names map[int]string      // what the devices were called
}

func history(t *testing.T, seed uint64, states map[State]int) {
	r := rand.New(rand.NewPCG(seed, 36))
	k := start36(t)
	defer k.s.Close()
	v := k.inventory()
	defer v.Close()
	address := func() string { return fmt.Sprintf("192.0.2.%d", 10+r.IntN(5)) }
	type host struct {
		ip   string
		up   int
		here bool
	}
	hosts := make([]host, 5)
	for i := range hosts {
		hosts[i] = host{address(), 901 + r.IntN(3), r.IntN(3) > 0}
	}
	devices := map[int]string{901: "switch-a.invalid", 902: "ap-b.invalid", 903: "ap-c.invalid"}
	var looks, steps []look
	network := map[time.Time]string{} // its name, by when it was read
	for range 40 {
		i := r.IntN(len(hosts))
		switch r.IntN(6) {
		case 0:
			hosts[i].here = !hosts[i].here
		case 1:
			hosts[i].ip = address()
		case 2:
			hosts[i].up = 901 + r.IntN(3)
		case 3:
			j := r.IntN(len(hosts))
			hosts[i].ip, hosts[j].ip = hosts[j].ip, hosts[i].ip
		}
		fault := r.IntN(12) // 0: refused, 1: down, 2: an unreadable entry, else fine
		if r.IntN(4) == 0 {
			k.set(func() { k.networks[0].(m)["name"] = fmt.Sprint("net", r.IntN(1000)) })
		}
		if r.IntN(4) == 0 {
			n := r.IntN(3)
			devices[901+n] = fmt.Sprint("device", r.IntN(1000))
			k.set(func() { k.devices[n].(m)["name"] = devices[901+n] })
		}
		network[k.clock()] = k.networks[0].(m)["name"].(string)
		now := look{at: k.clock(), whole: true, held: map[string][]string{}, up: map[string]int{}, names: maps.Clone(devices)}
		var list []any
		for n, h := range hosts {
			if name := fmt.Sprint("h", n); h.here {
				list = append(list, wired(n+1, name, h.ip, h.up))
				now.held[h.ip] = append(now.held[h.ip], name)
				now.up[name] = h.up
			}
		}
		if fault == 2 && len(list) > 0 { // one entry is hidden behind a changed field
			h := list[0].(m)
			now.whole = false
			now.held[h["ipAddress"].(string)] = now.held[h["ipAddress"].(string)][1:]
			list[0] = with(h, "name", nil)
			if len(list) == 1 {
				fault = 1 // nothing readable is a failure
			}
		}
		steps = append(steps, now)
		code := map[int]int{0: 401 + 2*r.IntN(2), 1: 503}[fault]
		before := k.count()
		k.set(func() {
			k.clients, k.hook = list, nil
			if code != 0 {
				k.hook = func(w http.ResponseWriter, _ *http.Request) bool { w.WriteHeader(code); return true }
			}
		})
		k.at(v, "192.0.2.10", 0)
		if k.count() > before { // it did look
			switch {
			case fault == 0:
				looks = nil
			case code == 0:
				looks = append(looks, now)
			}
		}
		for range 12 {
			ip := address()
			at := k.clock().Add(-time.Duration(r.IntN(18*60)) * time.Second)
			to := at.Add(time.Duration(r.IntN(3)*r.IntN(120)) * time.Second)
			a := v.Lookup(context.Background(), netip.MustParseAddr(ip), 0, at, to)
			states[a.State]++
			if l := a.Network; l.State != Resolved && l.Names != nil || l.State == Resolved && (at.Before(l.AsOf) || !to.Before(l.AsOf.Add(slow)) || l.Names[0] != network[l.AsOf]) {
				t.Errorf("label %+v for %s", l, at)
			}
			truth(t, a, looks, steps, ip, at, to, k.clock())
		}
		k.pass(time.Duration(20+r.IntN(100)) * time.Second)
	}
}

// truth holds one answer against the looks that the controller answered since the last refusal.
func truth(t *testing.T, a Answer, looks, steps []look, ip string, from, to, now time.Time) {
	t.Helper()
	bad := func(what string, x any) { t.Helper(); t.Errorf("%s: %+v for %s %s..%s", what, x, ip, from, to) }
	for _, n := range a.Names {
		if n.From.Before(now.Add(-keep)) || n.To.After(now) {
			bad("outside what may be kept", n)
		}
		if n.From.After(to) || n.To.Add(refresh).Before(from) {
			bad("not at that time", n)
		}
		if n.Confidence == "medium" && (n.From.After(from) || n.To.Before(to)) || n.Confidence == "high" {
			bad("too sure", n)
		}
		seen := 0
		for _, l := range looks {
			if l.at.Before(n.From) || l.at.After(n.To) {
				continue
			}
			if slices.Contains(l.held[ip], n.Name) {
				seen++
			} else if l.whole {
				bad("a complete list in between did not have it", n)
			}
		}
		if seen == 0 && n.To.Sub(n.From) < bridge && !n.From.Equal(now.Add(-keep)) {
			bad("the controller never said so", n)
		}
	}
	for _, x := range a.Attachments {
		if x.From.Before(now.Add(-keep)) || x.To.After(now) {
			bad("outside what may be kept", x)
		}
		if x.Port != "unknown" || x.Basis != Reported {
			bad("claims a port", x)
		}
		// The client must have been on a device that had this name at a look no later than the
		// stay began, and no earlier than one read of the configuration lasts.
		ok := x.Device == ""
		for _, l := range looks {
			for _, name := range l.held[ip] {
				if l.at.Before(x.From) || l.at.After(x.To) {
					continue
				}
				for _, c := range steps {
					ok = ok || !c.at.After(x.From) && c.at.After(x.From.Add(-slow)) && c.names[l.up[name]] == x.Device
				}
			}
		}
		ok = ok || x.From.Equal(now.Add(-keep)) // its beginning is no longer kept
		if !ok {
			bad("never on that device", x)
		}
	}
	if len(looks) == 0 && a.State != Unavailable {
		bad("nobody looked", a)
		return
	}
	if len(looks) == 0 {
		return
	}
	last := looks[len(looks)-1]
	// Only a complete list without the address proves that, for its minute or until the next list.
	proof := false
	for i, l := range looks {
		next := i == len(looks)-1 || to.Before(looks[i+1].at)
		proof = proof || l.whole && len(l.held[ip]) == 0 && !from.Before(l.at) && !to.After(l.at.Add(refresh)) && next && l.at.After(now.Add(-keep))
	}
	if proof != (a.State == None) {
		bad(fmt.Sprint("nobody had it: ", proof), a)
	}
	if !last.at.Before(from) && !last.at.After(to) && last.at.After(now.Add(-keep)) {
		if h := last.held[ip]; len(h) > 1 && a.State != Conflict || len(h) == 1 && a.State != Resolved {
			bad("misses the last look", a)
		}
	}
	if a.State == Resolved && len(a.Names) == 0 || (a.State == None || a.State == Unavailable) && len(a.Names) != 0 {
		bad("state and names disagree", a)
	}
}

// FuzzAnswers feeds any text to the readers. They must not fail badly, and what they accept must
// say in the expected spelling what the result says.
func FuzzAnswers(f *testing.F) {
	for _, s := range []string{`{"id":"` + id(1) + `","type":"WIRED","name":"nas","ipAddress":"192.0.2.10","connectedAt":"2026-12-01T11:00:00Z","uplinkDeviceId":"` + id(901) + `"}`,
		`{"id":"` + id(1) + `","name":"a","vlanId":30,"enabled":true}`, `{"ID":1,"id":2}`, `[]`, `null`, `{"id":"x"`, `{} {}`} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		var all map[string]json.RawMessage
		object := json.Unmarshal(b, &all) == nil && all != nil
		text := func(name string) (s string) { json.Unmarshal(all[name], &s); return }
		if c, got, ok := parseClient(b); ok {
			if !object || got != text("id") || c.kind != strings.ToLower(text("type")) || c.name != clean(text("name")) || !uuid.MatchString(got) {
				t.Errorf("%q gave %+v", b, c)
			}
			if a, err := netip.ParseAddr(text("ipAddress")); c.address.IsValid() != (err == nil) || err == nil && c.address != a.Unmap() {
				t.Errorf("%q gave %+v", b, c)
			}
			if strings.ContainsAny(c.name, "\n\r\x00\u202e\u200b") || len([]rune(c.name)) > 128 {
				t.Errorf("unsafe name %q", c.name)
			}
		}
		if n, got, ok := parseNetwork(b); ok && (!object || got != text("id") || n.vlan < 0 || n.vlan > 4094) {
			t.Errorf("%q gave %+v", b, n)
		}
		if _, got, ok := parseDevice(b); ok && (!object || got != text("id")) {
			t.Errorf("%q gave %s", b, got)
		}
	})
}
