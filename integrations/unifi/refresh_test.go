package unifi

import (
	"context"
	"net/http"
	"net/netip"
	"strings"
	"testing"
	"time"
)

var nas, other = netip.MustParseAddr("192.0.2.10"), netip.MustParseAddr("192.0.2.77")

// slowly lets each request whose address holds part take d.
func slowly(k *mock, part string, d time.Duration, then func()) {
	k.hook = func(_ http.ResponseWriter, r *http.Request) bool {
		if strings.Contains(r.URL.RequestURI(), part) {
			k.now = k.now.Add(d)
			if then != nil {
				then()
			}
		}
		return false
	}
}

// What a list says counts from the moment it was complete, not from the start of the refresh.
func TestReadsAreDatedWhenComplete(t *testing.T) {
	ask := func(v *Inventory, a netip.Addr, at time.Time) Answer {
		return v.Lookup(context.Background(), a, 0, at, at)
	}
	done := start.Add(8 * time.Second)

	// A network renamed during the refresh.
	k := start36(t)
	slowly(k, "/networks?", 8*time.Second, func() { k.networks[0].(m)["name"] = "Renamed" })
	v := k.inventory()
	for at, want := range map[time.Time]State{start: Unavailable, done.Add(-time.Millisecond): Unavailable, done: Resolved} {
		if l := ask(v, nas, at).Network; l.State != want || want == Resolved && (l.Names[0] != "Renamed" || !l.AsOf.Equal(done)) {
			t.Errorf("label for %s: %+v", at, l)
		}
	}

	// One client joins and another leaves while the clients are read.
	k = start36(t)
	slowly(k, "/clients", 8*time.Second, func() { k.clients = []any{wired(3, "joined", "192.0.2.77", 901)} })
	v = k.inventory()
	for _, a := range []netip.Addr{nas, other} {
		want(t, ask(v, a, start), Unavailable)
		want(t, ask(v, a, done.Add(-time.Millisecond)), Unavailable)
	}
	want(t, ask(v, nas, done), None)
	a := ask(v, other, done)
	if want(t, a, Resolved, "joined"); !a.Names[0].From.Equal(done) || a.Attachments[0].Device != "switch-a.invalid" {
		t.Errorf("%+v", a)
	}
}

// A later read takes nothing from an earlier one: each keeps the time that it covers.
func TestEarlierReadsKeepTheirTime(t *testing.T) {
	k := start36(t)
	v := k.inventory()
	ask := func(a netip.Addr, s int) Answer {
		at := start.Add(time.Duration(s) * time.Second)
		return v.Lookup(context.Background(), a, 0, at, at)
	}
	want(t, ask(other, 0), None)
	k.pass(50 * time.Second)
	want(t, ask(other, 50), None)
	k.pass(10 * time.Second)
	k.set(func() {
		slowly(k, "/clients", 8*time.Second, func() { k.clients = []any{wired(3, "joined", "192.0.2.77", 901)} })
	})
	want(t, ask(other, 68), Resolved, "joined")
	want(t, ask(other, 50), None)        // still covered by the first list
	want(t, ask(other, 61), Unavailable) // over a minute after the first, and before the second
	want(t, ask(nas, 50), Unavailable)   // it was there at the first list, and is forgotten now
	want(t, ask(nas, 68), None)
	at := start.Add(50 * time.Second)
	want(t, v.Lookup(context.Background(), other, 0, at, at.Add(20*time.Second)), Resolved, "joined")
}

// If one client leaves and one joins between two pages, the total stays the same and one entry is
// never seen. So a list of several pages proves no absence, and nobody is forgotten for it.
func TestSeveralPagesProveNoAbsence(t *testing.T) {
	k := start36(t)
	k.clients = nil
	for i := range 2 * pageSize {
		k.clients = append(k.clients, wired(1000+i, "c", "", 901))
	}
	k.clients[pageSize] = wired(1, "nas", "192.0.2.10", 901) // the first of the second page
	v := k.inventory()
	want(t, k.at(v, "192.0.2.10", 0), Resolved, "nas")
	want(t, k.at(v, "192.0.2.77", 0), Unavailable) // the total alone proves nothing
	first := k.clock()
	k.pass(time.Minute)
	k.set(func() {
		k.hook = func(_ http.ResponseWriter, r *http.Request) bool {
			if strings.Contains(r.URL.RequestURI(), "/clients?offset=25&") {
				k.clients = append(append([]any{}, k.clients[1:]...), wired(5000, "new", "", 901))
			}
			return false
		}
	})
	want(t, k.at(v, "192.0.2.10", 0), Unavailable)
	want(t, v.Lookup(context.Background(), nas, 0, first, first), Resolved, "nas")
	if h := v.Health(); h.Whole || h.Reason != OK {
		t.Errorf("%+v", h)
	}
}

// Go sends a GET again by itself if a kept connection closes. Every request that arrives counts.
func TestClosingConnectionsStayWithinTheBudget(t *testing.T) {
	k := start36(t)
	for len(k.clients) < (maxRequests-4)*pageSize {
		k.clients = append(k.clients, wired(10000+len(k.clients), "c", "", 901))
	}
	served := map[any]bool{}
	k.hook = func(w http.ResponseWriter, r *http.Request) bool {
		if c := r.Context().Value(connection{}); !served[c] { // the first request on a connection is answered
			served[c] = true
			return false
		}
		panic(http.ErrAbortHandler)
	}
	v := k.inventory()
	a := k.at(v, "192.0.2.10", 0)
	if want(t, a, Resolved, "nas"); k.count() != maxRequests {
		t.Errorf("%d requests arrived, want %d", k.count(), maxRequests)
	}
}

// Callers that leave cause no more requests than one that stays.
func TestCallersThatLeaveUseTheWait(t *testing.T) {
	k := start36(t)
	for len(k.clients) < (maxRequests-4)*pageSize {
		k.clients = append(k.clients, wired(10000+len(k.clients), "c", "", 901))
	}
	v := k.inventory()
	leave := func(after int) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		n := 0
		k.set(func() {
			k.hook = func(http.ResponseWriter, *http.Request) bool {
				if n++; n == after {
					cancel()
				}
				return false
			}
		})
		began := time.Now()
		if a := v.Lookup(ctx, nas, 0, start, start); a.State == None || time.Since(began) > 5*time.Second {
			t.Error(a.State, time.Since(began))
		}
	}
	for range 10 {
		leave(80)
	}
	if k.count() > 80 {
		t.Errorf("%d requests, want 80", k.count())
	}
	if len(v.busy) != 0 {
		t.Error("still busy")
	}
	k.set(func() { k.hook = nil })
	k.pass(refresh - time.Millisecond)
	if k.at(v, "192.0.2.10", 0); k.count() != 80 {
		t.Error("asked again before the wait was over")
	}
	k.pass(time.Millisecond)
	gone, cancel := context.WithCancel(context.Background())
	cancel()
	for range 20 { // one that left before anything was sent uses no wait
		v.Lookup(gone, nas, 0, start, start)
	}
	if k.count() != 80 {
		t.Error("asked for a caller that had left")
	}
	want(t, k.at(v, "192.0.2.10", 0), Resolved, "nas")
}

// A refusal ends the refresh. Only if the networks are out of reach are the clients still asked for.
func TestRefusalEndsTheRefresh(t *testing.T) {
	for _, path := range []string{"/networks", "/networks/" + id(801), "/devices", "/clients"} {
		for _, code := range []int{400, 401, 403, 404, 429, 302, 500} {
			k := start36(t)
			after := -1
			k.hook = func(w http.ResponseWriter, r *http.Request) bool {
				if after >= 0 {
					after++
				}
				if !strings.HasSuffix(r.URL.Path, path) {
					return false
				}
				after = 0
				w.WriteHeader(code)
				return true
			}
			a := k.at(k.inventory(), "192.0.2.10", 0)
			state, more := Unavailable, 0
			if code >= 500 || code == 302 {
				if path != "/clients" {
					state, more = Resolved, 1
				}
			}
			if a.State != state || after != more {
				t.Errorf("%s %d: %s, %d more requests", path, code, a.State, after)
			}
		}
	}
}

// The clock may be set back to a time between the two reads, whichever is the later one.
func TestClockSetBackBetweenReads(t *testing.T) {
	k := start36(t) // the clients are later
	v := k.inventory()
	k.at(v, "192.0.2.10", 0)
	k.pass(time.Minute)
	k.at(v, "192.0.2.10", 0)
	k.pass(-30 * time.Second)
	v.purge()
	if len(v.seen)+len(v.looks)+len(v.configs) != 0 {
		t.Error("kept clients from the future")
	}
	k = start36(t) // the configuration is later
	v = k.inventory()
	k.at(v, "192.0.2.10", 0)
	k.pass(slow)
	k.hook = func(w http.ResponseWriter, r *http.Request) bool {
		return strings.HasSuffix(r.URL.Path, "/clients") && answer(503, "")(w, r)
	}
	k.at(v, "192.0.2.10", 0)
	k.pass(-time.Minute)
	v.purge()
	if len(v.seen)+len(v.looks)+len(v.configs) != 0 {
		t.Error("kept a configuration from the future")
	}
}
