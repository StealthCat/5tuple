package unifi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/netip"
	"os"
	"reflect"
	"testing"
	"time"

	contract "github.com/StealthCat/FlowWatch/contracts/api"
	"github.com/StealthCat/FlowWatch/integrations/identity"
)

const contracts = "../../contracts/api"

func lease(name string, c identity.Confidence) identity.Name {
	return identity.Name{Name: name, Evidence: identity.DHCP, Confidence: c, From: start.Add(-time.Hour), To: start.Add(time.Hour)}
}
func seen(name, c string, k Kind) Name { return Name{name, "inventory", c, start, start, k} }
func past(n Name) Name                 { n.From, n.To = start.Add(-3*time.Hour), start.Add(-2*time.Hour); return n }

// checked puts the identity into the example entity answer and holds it against the real read contract.
func checked(t *testing.T, x identity.Identity) {
	t.Helper()
	api, err := contract.Load(contracts)
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(contracts + "/examples.json")
	if err != nil {
		t.Fatal(err)
	}
	var list []struct {
		Operation string
		Status    int
		Response  map[string]any
	}
	if err := json.Unmarshal(b, &list); err != nil {
		t.Fatal(err)
	}
	for _, e := range list {
		if _, ok := e.Response["identity"]; !ok || e.Status != 200 {
			continue
		}
		e.Response["identity"] = x
		body, _ := json.Marshal(e.Response)
		if err := api[e.Operation].CheckResponse(200, http.Header{"Content-Type": {"application/json"}, "Cache-Control": {"no-store"}}, body); err != nil {
			t.Errorf("contract: %v in %s", err, body)
		}
		return
	}
	t.Fatal("no entity example")
}

func TestEnrich(t *testing.T) {
	type names = []identity.Name
	none := identity.Identity{State: identity.None, Names: names{}}
	down := identity.Identity{State: identity.Unavailable, Names: names{}}
	nas := identity.Identity{State: identity.Resolved, Names: names{lease("lgwebostv", "high")}}
	torn := identity.Identity{State: identity.Conflict, Names: names{lease("nas", "medium"), lease("tv", "medium")}}
	one := func(n ...Name) Answer { return Answer{State: Resolved, Holders: 1, Names: n} }
	for name, x := range map[string]struct {
		id     identity.Identity
		a      Answer
		state  identity.State
		conf   []identity.Confidence
		labels int
	}{
		"nickname beside a hostname":      {nas, one(seen("Living room TV", "medium", Nickname)), "resolved", []identity.Confidence{"high"}, 1},
		"unclear name beside a hostname":  {nas, one(seen("Living room TV", "medium", Unclear)), "resolved", []identity.Confidence{"high"}, 1},
		"nickname equal to the hostname":  {nas, one(seen("lgwebostv", "medium", Nickname)), "resolved", []identity.Confidence{"high"}, 1},
		"nickname gives no name":          {none, one(seen("nas", "medium", Nickname)), "none", nil, 1},
		"unclear name gives no name":      {none, one(seen("nas", "medium", Unclear)), "none", nil, 1},
		"nickname hides no failure":       {down, one(seen("nas", "medium", Nickname)), "unavailable", nil, 1},
		"nickname settles no conflict":    {torn, one(seen("nas", "medium", Nickname)), "conflict", []identity.Confidence{"medium", "medium"}, 1},
		"renamed by the operator":         {nas, Answer{State: Conflict, Holders: 1, Names: []Name{seen("TV", "low", Nickname), seen("Old TV", "low", Nickname)}}, "resolved", []identity.Confidence{"high"}, 2},
		"competing holders":               {nas, Answer{State: Conflict, Holders: 2, Names: []Name{seen("a", "low", Unclear), seen("b", "low", Unclear)}}, "conflict", []identity.Confidence{"medium"}, 2},
		"competing holders without names": {none, Answer{State: Conflict, Holders: 2}, "conflict", nil, 0},
		"hostnames agree":                 {nas, one(seen("LGwebOSTV.example", "medium", Hostname)), "resolved", []identity.Confidence{"high", "medium"}, 0},
		"hostnames differ":                {nas, one(seen("lgwebostv2", "medium", Hostname)), "conflict", []identity.Confidence{"medium", "medium"}, 0},
		"lease has the longer name":       {identity.Identity{State: identity.Resolved, Names: names{lease("nas.example", "high")}}, one(seen("nas", "medium", Hostname)), "resolved", []identity.Confidence{"high", "medium"}, 0},
		"lease only starts alike":         {identity.Identity{State: identity.Resolved, Names: names{lease("nasa", "high")}}, one(seen("nas", "medium", Hostname)), "conflict", []identity.Confidence{"medium", "medium"}, 0},
		"hostname of another time":        {nas, one(past(seen("other", "medium", Hostname))), "resolved", []identity.Confidence{"high"}, 1},
		"hostname alone, never high":      {none, one(seen("nas", "high", Hostname)), "resolved", []identity.Confidence{"low"}, 0},
		"hostname settles no conflict":    {torn, one(seen("nas", "medium", Hostname)), "conflict", []identity.Confidence{"medium", "medium", "medium"}, 0},
		"inventory off":                   {nas, Answer{State: Disabled, Holders: 2, Names: []Name{seen("x", "low", Hostname)}}, "resolved", []identity.Confidence{"high"}, 0},
		"identity off":                    {identity.Identity{State: identity.Disabled, Names: names{}}, one(seen("x", "low", Hostname)), "disabled", nil, 0},
		"inventory down":                  {none, Answer{State: Unavailable}, "none", nil, 0},
		"no list at all":                  {identity.Identity{State: identity.None}, Answer{State: None}, "none", nil, 0},
	} {
		before := append(names(nil), x.id.Names...)
		got := Enrich(x.id, x.a)
		var conf []identity.Confidence
		for _, n := range got.Names {
			conf = append(conf, n.Confidence)
		}
		if got.State != x.state || !reflect.DeepEqual(conf, x.conf) || len(got.Labels) != x.labels {
			t.Errorf("%s: %s %v %v", name, got.State, conf, got.Labels)
		}
		for _, l := range got.Labels {
			if l.From.IsZero() || l.To.IsZero() {
				t.Errorf("%s: label without its time", name)
			}
		}
		if len(before) > 0 && !reflect.DeepEqual(before, x.id.Names) {
			t.Errorf("%s: changed its input", name)
		}
		checked(t, got.Identity)
	}
}

func TestEnrichKeepsTheContractLimit(t *testing.T) {
	id := identity.Identity{State: identity.Resolved, Names: []identity.Name{lease("a", "high")}}
	a := Answer{State: Conflict, Holders: 2}
	for i := range maxNames {
		a.Names = append(a.Names, seen(fmt.Sprint("n", i), "low", Hostname))
	}
	got := Enrich(id, a)
	if len(got.Names) != maxNames || got.Names[0].Name != "a" {
		t.Error(len(got.Names), got.Names[0])
	}
	checked(t, got.Identity)
}

type leases []identity.Lease

func (l leases) Leases(context.Context) ([]identity.Lease, error) { return l, nil }

// The real #35 resolver and this inventory together: same controller client on two addresses is no proof of one device.
func TestEnrichWithTheRealResolver(t *testing.T) {
	k := start36(t)
	now := time.Now().UTC().Truncate(time.Millisecond)
	k.pass(now.Sub(start))
	k.set(func() {
		k.clients = []any{wired(1, "nas", "192.0.2.10", 901), wired(2, "tv", "192.0.2.11", 901), wired(3, "nas", "192.0.2.12", 901), wired(4, "nas", "192.0.2.13", 901)}
	})
	v := k.inventory()
	l := func(ip, device, name string) identity.Lease {
		return identity.Lease{Address: netip.MustParseAddr(ip), Device: device, Name: name, From: now.Add(-time.Hour), To: now.Add(time.Hour)}
	}
	r, err := identity.New(identity.Config{Enabled: true, Networks: []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24")}, Leases: leases{l("192.0.2.10", "d1", "nas"), l("192.0.2.11", "d1", "nas")}})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	got := map[string]Enriched{}
	for _, ip := range []string{"192.0.2.10", "192.0.2.11", "192.0.2.12", "192.0.2.13", "192.0.2.99", "198.51.100.1"} {
		a := netip.MustParseAddr(ip)
		got[ip] = Enrich(r.Resolve(context.Background(), a, now, now), v.Lookup(context.Background(), a, 0, now, now))
		checked(t, got[ip].Identity)
	}
	for ip, want := range map[string]identity.State{"192.0.2.10": "resolved", "192.0.2.11": "resolved", "192.0.2.12": "none", "192.0.2.99": "none", "198.51.100.1": "disabled"} {
		if got[ip].State != want {
			t.Error(ip, got[ip])
		}
	}
	if l := got["192.0.2.11"].Labels; len(l) != 1 || l[0].Name != "tv" || l[0].Kind != Unclear {
		t.Error("the controller's name is lost or claims too much", l)
	}
	if !identity.SameDevice(got["192.0.2.10"].Identity, got["192.0.2.11"].Identity) {
		t.Error("the lease proof was lost")
	}
	if identity.SameDevice(got["192.0.2.12"].Identity, got["192.0.2.13"].Identity) || identity.SameDevice(got["192.0.2.10"].Identity, got["192.0.2.12"].Identity) {
		t.Error("joined by an inventory name")
	}
}

// Two clients that report one address at the same look compete for it. One renamed client does not.
func TestHoldersReachTheAnswer(t *testing.T) {
	id := identity.Identity{State: identity.Resolved, Names: []identity.Name{lease("lgwebostv", "high")}}
	a := netip.MustParseAddr("192.0.2.10")
	k := start36(t)
	k.set(func() { k.clients = []any{wired(1, "nas", "192.0.2.10", 901), wired(2, "tv", "192.0.2.10", 901)} })
	if got := Enrich(id, k.inventory().Lookup(context.Background(), a, 0, start, start)); got.State != identity.Conflict || len(got.Labels) != 2 {
		t.Error(got)
	}
	k = start36(t)
	v := k.inventory()
	k.at(v, "192.0.2.10", 0)
	k.pass(time.Minute)
	k.set(func() { k.clients = []any{wired(1, "Living room TV", "192.0.2.10", 901)} })
	if got := Enrich(id, v.Lookup(context.Background(), a, 0, start, k.clock())); got.State != identity.Resolved || len(got.Labels) != 2 || got.Names[0].Confidence != identity.High {
		t.Error(got)
	}
}
