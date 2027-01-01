package unifi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"strings"
	"testing"
	"time"
)

func answer(code int, body string) func(http.ResponseWriter, *http.Request) bool {
	return func(w http.ResponseWriter, _ *http.Request) bool {
		w.WriteHeader(code)
		io.WriteString(w, body)
		return true
	}
}

// Access can be withdrawn at any request of a refresh, also after the clients were read.
func TestAccessLostDuringARefresh(t *testing.T) {
	for _, part := range []string{"/clients?offset=25", "/networks?", "/networks/", "/devices"} {
		for _, code := range []int{401, 403} {
			k := start36(t)
			for i := range 250 {
				k.clients = append(k.clients, wired(1000+i, "c", "", 901))
			}
			v := k.inventory()
			want(t, k.at(v, "192.0.2.10", 0), Resolved, "nas")
			k.pass(slow)
			k.set(func() {
				k.hook = func(w http.ResponseWriter, r *http.Request) bool {
					return strings.Contains(r.URL.RequestURI(), part) && answer(code, "")(w, r)
				}
			})
			if a := k.at(v, "192.0.2.10", 0); a.State != Unavailable || a.Network.State != Unavailable || len(a.Names)+len(a.Attachments) != 0 {
				t.Errorf("%s %d: %+v", part, code, a)
			}
			if len(v.seen)+len(v.configs) != 0 {
				t.Error(part, code, "kept evidence")
			}
		}
	}
}

// A caller that leaves says nothing about the controller, but a refusal that did arrive counts.
func TestRefusalCountsWhenTheCallerLeaves(t *testing.T) {
	k := start36(t)
	v := k.inventory()
	k.at(v, "192.0.2.10", 0)
	v.mu.Lock()
	v.failed(&failure{reason: Auth}, context.Canceled)
	kept := len(v.seen)
	v.mu.Unlock()
	if kept != 0 || v.Health().Reason != Auth {
		t.Error("kept after a refusal", kept)
	}
	k = start36(t)
	v = k.inventory()
	k.at(v, "192.0.2.10", 0)
	v.mu.Lock()
	v.failed(&failure{reason: Unreachable}, context.Canceled)
	v.mu.Unlock()
	if h := v.Health(); h.Reason != Canceled || v.failures != 0 || h.Clients != 2 || !h.NextTry.Equal(k.clock().Add(refresh)) {
		t.Errorf("a caller that left: %+v", h)
	}
}

// If the clock is set back, the age of the evidence is unknown.
func TestClockSetBack(t *testing.T) {
	k := start36(t)
	v := k.inventory()
	k.at(v, "192.0.2.10", 0)
	k.pass(-time.Hour)
	v.purge()
	if len(v.seen)+len(v.configs) != 0 {
		t.Error("kept evidence from the future")
	}
	want(t, k.at(v, "192.0.2.10", 0), Resolved, "nas") // asked anew
	k.pass(time.Minute)
	k.set(func() { k.hook = answer(401, "") })
	k.at(v, "192.0.2.10", 0)
	k.set(func() { k.hook = nil })
	k.pass(-24 * time.Hour)
	k.at(v, "192.0.2.10", 0)
	if n := v.Health().NextTry.Sub(k.clock()); n > time.Hour {
		t.Error("waits for", n)
	}
}

// The controller may give smaller pages than asked for. Then every page must keep to that size.
func TestPageSize(t *testing.T) {
	// serve answers the client list with pages of size, and changes the second page.
	serve := func(k *mock, size int, change func(m)) {
		k.hook = func(w http.ResponseWriter, r *http.Request) bool {
			if !strings.HasSuffix(r.URL.Path, "/clients") {
				return false
			}
			var at int
			fmt.Sscan(r.URL.Query().Get("offset"), &at)
			part := k.clients[min(at, len(k.clients)):min(at+size, len(k.clients))]
			p := m{"offset": at, "limit": size, "count": len(part), "totalCount": len(k.clients), "data": part}
			if at == size {
				change(p)
			}
			json.NewEncoder(w).Encode(p)
			return true
		}
	}
	// cut drops three entries. With a lower limit as well, the page is right in itself.
	cut := func(p m) { d := p["data"].([]any); p["data"], p["count"] = d[:len(d)-3], len(d)-3 }
	for name, x := range map[string]struct {
		change func(m)
		reason Reason
	}{
		"same size throughout": {func(m) {}, OK},
		"no limit":             {func(p m) { delete(p, "limit") }, Schema},
		"limit is null":        {func(p m) { p["limit"] = nil }, Schema},
		"limit of zero":        {func(p m) { p["limit"] = 0 }, Schema},
		"limit changes":        {func(p m) { cut(p); p["limit"] = p["count"] }, Schema},
		"short page":           {cut, Schema},
		"empty page":           {func(p m) { p["data"], p["count"] = []any{}, 0 }, Schema},
		"longer than it says": {func(p m) {
			p["data"] = append(p["data"].([]any), wired(99, "x", "", 901))
			p["count"] = len(p["data"].([]any))
		}, Schema},
		"count is not the data": {func(p m) { p["count"] = p["count"].(int) - 1 }, Schema},
		"no offset":             {func(p m) { delete(p, "offset") }, Schema},
		"no total":              {func(p m) { delete(p, "totalCount") }, Schema},
	} {
		for _, size := range []int{pageSize, 10} {
			name := fmt.Sprint(name, ", pages of ", size)
			k := start36(t)
			for i := range 68 {
				k.clients = append(k.clients, wired(1000+i, "c", "", 901))
			}
			v := k.inventory()
			want(t, k.at(v, "192.0.2.10", 0), Resolved, "nas")
			first := k.clock()
			k.pass(time.Minute)
			k.set(func() { serve(k, size, x.change) })
			a, old := k.at(v, "192.0.2.10", 0), v.Lookup(context.Background(), netip.MustParseAddr("192.0.2.10"), 0, first, first)
			missing, h := k.at(v, "192.0.2.77", 0), v.Health()
			if x.reason == OK {
				want(t, missing, Unavailable) // several pages prove no absence
				if want(t, a, Resolved, "nas"); h.Whole || h.Clients != 70 {
					t.Errorf("%s: %+v", name, h)
				}
				continue
			}
			// Refused, and nothing from before is shown either.
			for _, a := range []Answer{a, old, missing} {
				if a.State != Unavailable || len(a.Names)+len(a.Attachments) != 0 || a.Network.State != Unavailable || a.Network.Names != nil {
					t.Errorf("%s: %+v", name, a)
				}
			}
			if h.Reason != x.reason || h.Whole {
				t.Errorf("%s: %+v", name, h)
			}
		}
	}
	k := start36(t) // a limit above what was asked for
	serve(k, pageSize+1, func(m) {})
	if v := k.inventory(); k.at(v, "192.0.2.10", 0).State != Unavailable || v.Health().Reason != Schema {
		t.Error("took a page size nobody asked for")
	}
}

// A refused page size or parameter is not tried again in another form, and proves no absence.
func TestBadRequestIsNotRetried(t *testing.T) {
	k := start36(t)
	v := k.inventory()
	want(t, k.at(v, "192.0.2.10", 0), Resolved, "nas")
	for _, r := range k.requests {
		if strings.Contains(r, "offset=") && !strings.HasSuffix(r, "?offset=0&limit=25") {
			t.Error("asks for a page size that is not confirmed:", r)
		}
	}
	k.pass(time.Minute)
	n := k.count()
	k.set(func() { k.hook = answer(400, "") })
	for _, ip := range []string{"192.0.2.10", "192.0.2.77"} {
		if a := k.at(v, ip, 0); a.State != Unavailable || len(a.Names) != 0 || a.Network.State != Unavailable {
			t.Errorf("%+v", a)
		}
	}
	if k.count() != n+1 {
		t.Error(k.count()-n, "requests, want 1")
	}
}

// That nobody had an address is only said from a complete list on, never for the time before it.
func TestAbsenceIsNotClaimedForEarlier(t *testing.T) {
	k := start36(t)
	v := k.inventory()
	want(t, k.at(v, "192.0.2.10", 30*time.Second), Unavailable) // seen now, unknown before
	want(t, k.at(v, "192.0.2.77", 30*time.Second), Unavailable)
	want(t, k.at(v, "192.0.2.77", time.Millisecond), Unavailable)
	want(t, v.Lookup(context.Background(), netip.MustParseAddr("192.0.2.77"), 0, start.Add(-time.Millisecond), start), Unavailable)
	want(t, k.at(v, "192.0.2.77", 0), None)
	k.pass(time.Minute)
	k.set(func() { k.clients = k.clients[1:] })
	want(t, k.at(v, "192.0.2.10", 0), None)
	want(t, k.at(v, "192.0.2.10", 30*time.Second), Unavailable) // it was there a minute ago
}

// Evidence can run out while a slow request is on its way.
func TestExpiryDuringARequest(t *testing.T) {
	k := start36(t)
	v := k.inventory()
	k.at(v, "192.0.2.10", 0)
	k.pass(keep - time.Second)
	k.hook = func(w http.ResponseWriter, r *http.Request) bool {
		k.now = k.now.Add(5 * time.Second)
		return answer(503, "")(w, r)
	}
	a := v.Lookup(context.Background(), netip.MustParseAddr("192.0.2.10"), 0, start, start)
	if a.State != Unavailable || len(a.Names) != 0 || a.Network.State != Unavailable {
		t.Errorf("%+v", a)
	}
}

// What is not clearly as expected proves nothing, whatever a lenient reader could make of it.
func TestUnclearAnswersProveNothing(t *testing.T) {
	entry := `{"type":"WIRED","id":"` + id(1) + `","name":"nas","ipAddress":"192.0.2.10"`
	page := func(count, total int, data string) string {
		return fmt.Sprintf(`{"offset":0,"limit":25,"count":%d,"totalCount":%d,"data":[%s]}`, count, total, data)
	}
	for name, x := range map[string]struct {
		body   string
		reason Reason
	}{
		"empty body":            {"", Schema},
		"null":                  {"null", Schema},
		"an array":              {"[]", Schema},
		"a list, not an object": {`["offset",0,"limit",25,"count",0,"totalCount",0,"data",[]]`, Schema},
		"null data":             {`{"offset":0,"limit":25,"count":0,"totalCount":0,"data":null}`, Schema},
		"cut short":             {page(1, 1, entry), Schema},
		"two documents":         {page(0, 0, "") + page(0, 0, ""), Schema},
		"total below the count": {page(1, 0, entry+"}"), Schema},
		"page size of zero":     {`{"offset":0,"limit":0,"count":0,"totalCount":0,"data":[]}`, Schema},
		"total is negative":     {page(0, -1, ""), Schema},
		"total is a fraction":   {`{"offset":0,"limit":25,"count":0,"totalCount":0.5,"data":[]}`, Schema},
		"address given twice":   {page(1, 1, entry+`,"ipAddress":"192.0.2.11"}`), Schema},
		"other spelling":        {page(1, 1, strings.Replace(entry, "ipAddress", "ipaddress", 1)+`}`), OK},
		"both spellings":        {page(1, 1, entry+`,"IPADDRESS":"192.0.2.11"}`), OK},
	} {
		k := start36(t)
		k.hook = func(w http.ResponseWriter, r *http.Request) bool {
			return strings.Contains(r.URL.Path, "/clients") && answer(200, x.body)(w, r)
		}
		v := k.inventory()
		b := k.at(v, "192.0.2.11", 0)
		if a := k.at(v, "192.0.2.10", 0); name == "both spellings" {
			want(t, a, Resolved, "nas") // only the expected spelling counts
		} else if a.State == Resolved || a.State == Conflict || x.reason != OK && a.State != Unavailable {
			t.Errorf("%s: %+v", name, a)
		}
		if b.State == Resolved || v.Health().Reason != x.reason {
			t.Errorf("%s: %s %+v", name, v.Health().Reason, b)
		}
	}
	for _, code := range []int{201, 204, 206, 304, 418} {
		k := start36(t)
		k.hook = answer(code, "")
		if a := k.at(k.inventory(), "192.0.2.10", 0); a.State != Unavailable {
			t.Error(code, a)
		}
	}
}

// Nothing in the configuration is printed by accident.
func TestConfigHidesTheKey(t *testing.T) {
	c := Config{Server: server, Name: "example.com", Key: key, Site: site}
	j, _ := json.Marshal(c)
	for _, s := range []string{string(j), fmt.Sprint(c), fmt.Sprintf("%+v %#v %v", c, c, &c), fmt.Sprintf("%+v", struct{ C Config }{c})} {
		if strings.Contains(s, key) {
			t.Error(s)
		}
	}
}
