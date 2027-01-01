package unifi

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

// If a network may be missing, a smaller one could fit better. So no network is named at all, while
// the names of the clients do not depend on it.
func TestIncompleteNetworksGiveNoLabel(t *testing.T) {
	small := func(k *mock) { k.network(900, 40, "Small", "192.0.2.8/29") } // fits 192.0.2.10 best
	for name, x := range map[string]struct {
		change func(k *mock)
		label  string // "" if none may be given
	}{
		"complete": {small, "Small"},
		"complete, one page exactly": {func(k *mock) {
			small(k)
			for i := len(k.networks); i < pageSize; i++ {
				k.network(1000+i, 100+i, fmt.Sprint("n", i), "")
			}
		}, "Small"},
		"missing between two pages": {func(k *mock) {
			for i := len(k.networks); i < pageSize; i++ {
				k.network(1000+i, 100+i, fmt.Sprint("n", i), "")
			}
			small(k) // the first of the second page, and it moves up as one network is replaced
			k.hook = func(_ http.ResponseWriter, r *http.Request) bool {
				if strings.Contains(r.URL.RequestURI(), "/networks?offset=25&") {
					k.networks = append([]any{}, k.networks[1:]...)
					k.network(2000, 200, "new", "")
				}
				return false
			}
		}, ""},
		"two pages, nothing missing": {func(k *mock) {
			small(k)
			for i := len(k.networks); i <= pageSize; i++ {
				k.network(1000+i, 100+i, fmt.Sprint("n", i), "")
			}
		}, ""},
		"an unreadable entry": {func(k *mock) {
			small(k)
			k.networks[2] = with(k.networks[2].(m), "vlanId", "40")
		}, ""},
		"an unreadable range": {func(k *mock) {
			small(k)
			k.detail[id(900)]["ipv4Configuration"] = m{"hostIpAddress": "192.0.2.9"}
		}, ""},
	} {
		k := start36(t)
		x.change(k)
		v := k.inventory()
		for _, vlan := range []int{0, 1, 30, 40} {
			a := v.Lookup(context.Background(), nas, vlan, start, start)
			want(t, a, Resolved, "nas")
			if len(a.Attachments) != 1 || a.Attachments[0].Device != "switch-a.invalid" {
				t.Errorf("%s: %+v", name, a.Attachments)
			}
			l := a.Network
			if x.label == "" {
				if l.State != Unavailable || len(l.Names) != 0 || l.Basis != Inferred || !l.AsOf.Equal(start) {
					t.Errorf("%s, VLAN %d: %+v", name, vlan, l)
				}
				continue
			}
			state := Resolved
			if vlan == 1 || vlan == 30 { // the flow contradicts the best range
				state = Conflict
			}
			if l.State != state || l.Names[0] != x.label || (state == Conflict) != (len(l.Names) == 2) {
				t.Errorf("%s, VLAN %d: %+v", name, vlan, l)
			}
		}
	}
}

// An incomplete read takes nothing from the one before it, and the next complete one counts again.
func TestIncompleteNetworksKeepTheirTime(t *testing.T) {
	k := start36(t)
	v := k.inventory()
	label := func(at time.Time, s State) {
		t.Helper()
		if l := v.Lookup(context.Background(), nas, 0, at, at).Network; l.State != s || (s == Resolved) != (len(l.Names) == 1) {
			t.Errorf("%s: %+v", at.Sub(start), l)
		}
	}
	label(start, Resolved)
	k.pass(slow)
	old := k.networks[1]
	k.set(func() { k.networks[1] = with(old.(m), "name", nil) })
	label(start.Add(slow), Unavailable)
	label(start.Add(slow-time.Millisecond), Resolved)
	k.pass(slow)
	k.set(func() { k.networks[1] = old })
	label(start.Add(2*slow), Resolved)
	label(start.Add(slow), Unavailable)
}

// The waits allow several refreshes in a minute if they fail, each within its own bound.
func TestRequestsInTheFirstMinute(t *testing.T) {
	k := start36(t)
	for len(k.clients) < (maxRequests-4)*pageSize {
		k.clients = append(k.clients, wired(10000+len(k.clients), "c", "", 901))
	}
	last := fmt.Sprint("/clients?offset=", (maxRequests-5)*pageSize, "&")
	k.hook = func(w http.ResponseWriter, r *http.Request) bool {
		return strings.Contains(r.URL.RequestURI(), last) && answer(503, "")(w, r)
	}
	v := k.inventory()
	var at, sent []int
	for s := range 60 {
		n := k.count()
		v.Lookup(context.Background(), nas, 0, start, start)
		if k.count() > n {
			at, sent = append(at, s), append(sent, k.count()-n)
		}
		k.pass(time.Second)
	}
	if fmt.Sprint(at, sent) != "[0 10 30] [90 86 86]" {
		t.Error(at, sent)
	}
}

// A range in the configuration of the other address family is not as expected. It names no network,
// and the network it was for counts as having a range that is not known.
func TestRangesKeepToTheirFamily(t *testing.T) {
	const four, six = "ipv4Configuration", "ipv6Configuration"
	range4 := m{"hostIpAddress": "192.0.2.9", "prefixLength": 29}
	range6 := m{"hostIpAddress": "2001:db8::1", "prefixLength": 64}
	ip4, ip6 := "192.0.2.10", "2001:db8::10"
	both := func(ip string) map[string]string { return map[string]string{ip4: ip, ip6: ip} }
	for name, x := range map[string]struct {
		detail m
		label  map[string]string // by address, "" if unavailable
	}{
		"both as expected":           {m{four: range4, six: range6}, both("Small")},
		"more ranges as expected":    {m{four: with(range4, "additionalHostIpSubnets", []string{"198.51.100.0/24"}), six: with(range6, "additionalHostIpSubnets", []string{"2001:db8:1::/64"})}, both("Small")},
		"IPv4 only":                  {m{four: range4}, map[string]string{ip4: "Small", ip6: "Large"}},
		"delegated prefix":           {m{four: range4, six: m{"interfaceType": "PREFIX_DELEGATION"}}, map[string]string{ip4: "Small", ip6: ""}},
		"length without an address":  {m{four: range4, six: m{"prefixLength": 64}}, map[string]string{ip4: "Small", ip6: ""}},
		"IPv4 under IPv6":            {m{six: range4}, both("")},
		"IPv4 under both":            {m{four: range4, six: range4}, both("")},
		"IPv6 under IPv4":            {m{four: range6}, both("")},
		"swapped":                    {m{four: range6, six: range4}, both("")},
		"IPv4 under IPv6, no length": {m{four: range4, six: m{"hostIpAddress": "192.0.2.9"}}, both("")},
		"IPv4 in IPv6 form":          {m{six: m{"hostIpAddress": "::ffff:192.0.2.9", "prefixLength": 125}}, both("")},
		"with a zone":                {m{six: m{"hostIpAddress": "2001:db8::1%eth0", "prefixLength": 64}}, both("")},
		"more IPv4 under IPv6":       {m{four: range4, six: with(range6, "additionalHostIpSubnets", []string{"192.0.2.8/30"})}, both("")},
		"more IPv6 under IPv4":       {m{four: with(range4, "additionalHostIpSubnets", []string{"2001:db8::/80"}), six: range6}, both("")},
		"length of zero":             {m{four: with(range4, "prefixLength", 0)}, both("")},
		"more with a length of zero": {m{four: with(range4, "additionalHostIpSubnets", []string{"0.0.0.0/0"})}, both("")},
		"more IPv4 in IPv6 form":     {m{four: range4, six: with(range6, "additionalHostIpSubnets", []string{"::ffff:192.0.2.8/126"})}, both("")},
	} {
		k := start36(t)
		k.network(899, 39, "Large", "2001:db8::/48")
		k.network(900, 40, "Small", "")
		for family, c := range x.detail {
			k.detail[id(900)][family] = c
		}
		k.clients = append(k.clients, wired(3, "six", ip6, 901))
		v := k.inventory()
		for ip, label := range x.label {
			a := k.at(v, ip, 0)
			want(t, a, Resolved, map[string]string{ip4: "nas", ip6: "six"}[ip])
			state := Resolved
			if label == "" {
				state = Unavailable
			}
			if l := a.Network; l.State != state || strings.Join(l.Names, " ") != label {
				t.Errorf("%s, %s: %+v", name, ip, l)
			}
		}
		if v.Health().Reason != OK || k.count() != 7 { // clients, networks, four details and devices
			t.Errorf("%s: %+v, %d requests", name, v.Health(), k.count())
		}
	}
}

// If an entry is listed twice, another one may be missing, also within one page.
func TestRepeatedEntriesAreIncomplete(t *testing.T) {
	// A client is replaced by a copy of another one, so the count still fits.
	for name, second := range map[string]any{
		"the same":           wired(1, "nas", "192.0.2.10", 901),
		"at another address": wired(1, "nas", "192.0.2.11", 901),
	} {
		k := start36(t)
		v := k.inventory()
		want(t, k.at(v, "192.0.2.20", 0), Resolved, "Phone, hall")
		first := k.clock()
		k.pass(time.Minute)
		k.set(func() { k.clients[1] = second })
		want(t, k.at(v, "192.0.2.20", 0), Unavailable) // it may still be there
		want(t, k.at(v, "192.0.2.77", 0), Unavailable)
		want(t, k.at(v, "192.0.2.20", k.clock().Sub(first)), Resolved, "Phone, hall")
		a := k.at(v, second.(m)["ipAddress"].(string), 0)
		if want(t, a, Resolved, "nas"); a.Network.State != Resolved || a.Network.Names[0] != "Default" {
			t.Errorf("%s: %+v", name, a.Network)
		}
		if h := v.Health(); h.Whole || h.Reason != OK {
			t.Errorf("%s: %+v", name, h)
		}
	}
	// The narrow network is replaced by a copy of the broad one.
	for _, repeat := range []bool{false, true} {
		k := start36(t)
		k.network(900, 40, "Small", "192.0.2.8/29")
		if repeat {
			k.networks[2] = k.networks[0]
		}
		a := k.at(k.inventory(), "192.0.2.10", 0)
		want(t, a, Resolved, "nas")
		if l := a.Network; repeat && (l.State != Unavailable || len(l.Names) != 0) || !repeat && (l.State != Resolved || l.Names[0] != "Small") {
			t.Errorf("repeated %t: %+v", repeat, l)
		}
	}
}

// More networks than the limit end the refresh before the clients are read.
func TestTooManyNetworks(t *testing.T) {
	for _, n := range []int{maxNetworks, maxNetworks + 1} {
		k := start36(t)
		for i := len(k.networks); i < n; i++ {
			k.network(1000+i, 100+i, fmt.Sprint("n", i), "")
		}
		v := k.inventory()
		a := k.at(v, "192.0.2.10", 0)
		if n == maxNetworks {
			want(t, a, Resolved, "nas")
			continue
		}
		want(t, a, Unavailable)
		if v.Health().Reason != TooLarge || k.count() != 1 {
			t.Errorf("%+v, %d requests", v.Health(), k.count())
		}
	}
}
