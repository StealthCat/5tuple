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
