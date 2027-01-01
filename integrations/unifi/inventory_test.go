package unifi

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	site = "00000000-0000-4000-8000-000000000001"
	key  = "TEST-ONLY-36"
)

var start = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

type m = map[string]any

func id(n int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", n) }

// pipes is a listener in memory. No socket is opened.
type pipes struct {
	conns chan net.Conn
	done  chan struct{}
	once  sync.Once
}

func (p *pipes) Accept() (net.Conn, error) {
	select {
	case c := <-p.conns:
		return c, nil
	case <-p.done:
		return nil, net.ErrClosed
	}
}
func (p *pipes) Close() error   { p.once.Do(func() { close(p.done) }); return nil }
func (p *pipes) Addr() net.Addr { return net.TCPAddrFromAddrPort(server) }

var server = netip.MustParseAddrPort("10.0.0.1:443") // never dialed for real

func (p *pipes) dial(ctx context.Context, address string) (net.Conn, error) {
	if address != server.String() {
		return nil, errors.New("dialed " + address)
	}
	x, y := net.Pipe()
	a, b := buffer(x), buffer(y)
	select {
	case p.conns <- b:
		return a, nil
	case <-p.done:
		return nil, net.ErrClosed
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// buffered does not wait for the other end to read, like a real connection. Otherwise both ends
// of a closing TLS connection wait for each other, for 5 seconds.
type buffered struct {
	net.Conn
	out    chan []byte
	closed chan struct{}
	once   sync.Once
}

func buffer(c net.Conn) net.Conn {
	b := &buffered{Conn: c, out: make(chan []byte, 4096), closed: make(chan struct{})}
	go func() {
		defer c.Close()
		for {
			select {
			case p := <-b.out:
				if _, err := c.Write(p); err != nil {
					return
				}
			case <-b.closed: // what was written still arrives, if the other end reads
				c.SetWriteDeadline(time.Now().Add(time.Second))
				for len(b.out) > 0 {
					if _, err := c.Write(<-b.out); err != nil {
						return
					}
				}
				return
			}
		}
	}()
	return b
}

func (b *buffered) Write(p []byte) (int, error) {
	select {
	case <-b.closed:
		return 0, net.ErrClosed
	case b.out <- bytes.Clone(p):
		return len(p), nil
	}
}
func (b *buffered) SetDeadline(t time.Time) error    { return b.SetReadDeadline(t) }
func (b *buffered) SetWriteDeadline(time.Time) error { return nil }
func (b *buffered) Close() error {
	b.once.Do(func() { close(b.closed); b.SetReadDeadline(time.Unix(1, 0)) })
	return nil
}

// mock is a controller in memory that records every request.
type mock struct {
	sync.Mutex
	t        *testing.T
	s        *httptest.Server
	net      *pipes
	now      time.Time
	requests []string
	clients  []any
	networks []any
	detail   map[string]m
	devices  []any
	hook     func(w http.ResponseWriter, r *http.Request) bool // true: answered
}

func wired(n int, name, ip string, up int) m {
	return m{"type": "WIRED", "id": id(n), "name": name, "ipAddress": ip, "macAddress": fmt.Sprintf("02:00:00:00:00:%02x", n%256), "connectedAt": start.Add(-time.Hour).Format(time.RFC3339), "uplinkDeviceId": id(up), "access": m{"type": "DEFAULT"}}
}
func wifi(n int, name, ip string, up int) m {
	c := wired(n, name, ip, up)
	c["type"] = "WIRELESS"
	return c
}
func with(c m, kv ...any) m {
	o := m{}
	for k, v := range c {
		o[k] = v
	}
	for i := 0; i < len(kv); i += 2 {
		if kv[i+1] == nil {
			delete(o, kv[i].(string))
		} else {
			o[kv[i].(string)] = kv[i+1]
		}
	}
	return o
}

func (k *mock) network(n, vlan int, name, cidr string) {
	o := m{"id": id(n), "name": name, "vlanId": vlan, "enabled": true, "default": vlan == 1, "management": "GATEWAY", "metadata": m{"origin": "USER_DEFINED"}}
	k.networks = append(k.networks, o)
	d := with(o)
	if cidr != "" {
		p := netip.MustParsePrefix(cidr)
		f := "ipv4Configuration"
		if p.Addr().Is6() {
			f = "ipv6Configuration"
		}
		d[f] = m{"hostIpAddress": p.Addr().Next().String(), "prefixLength": p.Bits()}
	}
	k.detail[id(n)] = d
}

type connection struct{} // the key of a request's connection

// certificate is made for each run. Its kind of key keeps the many handshakes fast.
var certificate = sync.OnceValue(func() tls.Certificate {
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		panic(err)
	}
	c := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: []string{"example.com"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour), IsCA: true, BasicConstraintsValid: true}
	b, err := x509.CreateCertificate(rand.Reader, c, c, &k.PublicKey, k)
	if err != nil {
		panic(err)
	}
	return tls.Certificate{Certificate: [][]byte{b}, PrivateKey: k}
})

func start36(t *testing.T) *mock {
	k := &mock{t: t, now: start, detail: map[string]m{}, net: &pipes{conns: make(chan net.Conn), done: make(chan struct{})}}
	k.s = &httptest.Server{Listener: k.net, Config: &http.Server{Handler: k}}
	k.s.Config.ConnContext = func(ctx context.Context, c net.Conn) context.Context { return context.WithValue(ctx, connection{}, c) }
	k.s.Config.ErrorLog = log.New(io.Discard, "", 0)
	k.s.TLS = &tls.Config{Certificates: []tls.Certificate{certificate()}}
	k.s.StartTLS()
	t.Cleanup(k.s.Close)
	k.devices = []any{m{"id": id(901), "name": "switch-a.invalid"}, m{"id": id(902), "name": "ap-b.invalid"}, m{"id": id(903), "name": "ap-c.invalid"}}
	k.network(801, 1, "Default", "192.0.2.0/25")
	k.network(802, 30, "Cameras", "192.0.2.128/25")
	k.clients = []any{wired(1, "nas", "192.0.2.10", 901), wifi(2, "Phone, hall", "192.0.2.20", 902)}
	return k
}

func (k *mock) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	k.Lock()
	defer k.Unlock()
	b, _ := io.ReadAll(r.Body)
	k.requests = append(k.requests, r.Method+" "+r.URL.RequestURI())
	if len(b) > 0 || r.Header.Get("X-API-KEY") != key {
		k.t.Error("request with a body or without the key")
	}
	if k.hook != nil && k.hook(w, r) {
		return
	}
	path := strings.TrimPrefix(r.URL.Path, "/proxy/network/integration/v1/sites/"+site)
	var all []any
	switch {
	case path == "/clients":
		all = k.clients
	case path == "/networks":
		all = k.networks
	case path == "/devices":
		all = k.devices
	case strings.HasPrefix(path, "/networks/"):
		json.NewEncoder(w).Encode(k.detail[strings.TrimPrefix(path, "/networks/")])
		return
	default:
		k.t.Error("unexpected path", r.URL.Path)
		w.WriteHeader(404)
		return
	}
	page(w, r, all, len(all))
}

func page(w io.Writer, r *http.Request, all []any, total int) {
	var at, limit int
	fmt.Sscan(r.URL.Query().Get("offset"), &at)
	fmt.Sscan(r.URL.Query().Get("limit"), &limit)
	part := append([]any{}, all[min(at, len(all)):min(at+limit, len(all))]...)
	json.NewEncoder(w).Encode(m{"offset": at, "limit": limit, "count": len(part), "totalCount": total, "data": part})
}

func (k *mock) set(f func()) { k.Lock(); defer k.Unlock(); f() }
func (k *mock) clock() time.Time {
	k.Lock()
	defer k.Unlock()
	return k.now
}
func (k *mock) pass(d time.Duration) { k.set(func() { k.now = k.now.Add(d) }) }
func (k *mock) count() int           { k.Lock(); defer k.Unlock(); return len(k.requests) }

func (k *mock) config() Config {
	cfg := k.s.Client().Transport.(*http.Transport).TLSClientConfig
	return Config{dial: k.net.dial, Server: server, Name: "example.com", CA: cfg.RootCAs, Key: key, Site: site}
}

var on = Options{Switches: Switches{true, true, true}, Networks: []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24"), netip.MustParsePrefix("2001:db8::/32")}}

func (k *mock) inventory() *Inventory {
	o := on
	o.now = k.clock
	v, err := New(k.config(), o)
	if err != nil {
		k.t.Fatal(err)
	}
	k.t.Cleanup(v.Close)
	return v
}

// at asks about one moment, d before the mock's clock.
func (k *mock) at(v *Inventory, ip string, d time.Duration) Answer {
	t := k.clock().Add(-d)
	return v.Lookup(context.Background(), netip.MustParseAddr(ip), 0, t, t)
}

func want(t *testing.T, a Answer, s State, names ...string) {
	t.Helper()
	var got []string
	for _, n := range a.Names {
		if got = append(got, n.Name); n.Evidence != "inventory" || n.Confidence == "high" || n.To.Before(n.From) {
			t.Errorf("bad evidence %+v", n)
		}
	}
	if a.State != s || !slices.Equal(got, names) {
		t.Errorf("got %s %q, want %s %q", a.State, got, s, names)
	}
}

func TestNamesAndHints(t *testing.T) {
	k := start36(t)
	v := k.inventory()
	a := k.at(v, "192.0.2.10", 0)
	want(t, a, Resolved, "nas")
	if a.Names[0].Confidence != "medium" || !a.Names[0].From.Equal(start) {
		t.Errorf("starts before it was seen: %+v", a.Names[0])
	}
	if len(a.Attachments) != 1 || a.Attachments[0] != (Attachment{"wired", "switch-a.invalid", Reported, "unknown", start, start}) {
		t.Errorf("%+v", a.Attachments)
	}
	if a.Network.State != Resolved || a.Network.Names[0] != "Default" || a.Network.Basis != Inferred {
		t.Errorf("%+v", a.Network)
	}
	want(t, k.at(v, "192.0.2.99", 0), None)
	want(t, k.at(v, "2001:db8::10", 0), None) // the API gives one address per client
	n := k.count()
	for _, r := range k.requests {
		if !strings.HasPrefix(r, "GET /proxy/network/integration/v1/sites/"+site+"/") || strings.Contains(r, "192.0.2") {
			t.Error("unexpected request", r)
		}
	}
	want(t, k.at(v, "198.51.100.7", 0), Disabled) // not approved
	k.pass(59 * time.Second)
	want(t, k.at(v, "192.0.2.10", 0), Resolved, "nas")
	if k.count() != n {
		t.Error("asked again within a minute")
	}
}

func TestNoPortIsEverClaimed(t *testing.T) {
	// Port fields are not in our copy of the schema, so they change nothing if they appear.
	plain, extra := start36(t), start36(t)
	extra.clients = []any{with(wired(1, "nas", "192.0.2.10", 901), "portIdx", 7, "port", m{"idx": 7}), extra.clients[1]}
	extra.devices = []any{m{"id": id(901), "name": "switch-a.invalid", "interfaces": m{"ports": []any{m{"idx": 7, "state": "UP"}}}}, extra.devices[1]}
	a, b := plain.at(plain.inventory(), "192.0.2.10", 0), extra.at(extra.inventory(), "192.0.2.10", 0)
	if want(t, b, Resolved, "nas"); !reflect.DeepEqual(a, b) {
		t.Errorf("%+v\n%+v", a, b)
	}
	k2 := start36(t) // no uplink and an unknown uplink
	k2.clients = []any{with(wired(1, "nas", "192.0.2.10", 901), "uplinkDeviceId", nil), wired(2, "tv", "192.0.2.11", 999), with(wired(3, "vpn", "192.0.2.12", 901), "type", "VPN", "macAddress", nil)}
	v := k2.inventory()
	for ip, kind := range map[string]string{"192.0.2.10": "wired", "192.0.2.11": "wired", "192.0.2.12": "vpn"} {
		if a := k2.at(v, ip, 0).Attachments; len(a) != 1 || a[0].Device != "" || a[0].Kind != kind {
			t.Errorf("%s %+v", ip, a)
		}
	}
}

func TestRoaming(t *testing.T) {
	k := start36(t)
	v := k.inventory()
	k.at(v, "192.0.2.20", 0)
	k.pass(time.Minute)
	k.at(v, "192.0.2.20", 0)
	k.pass(time.Minute)
	k.set(func() { k.clients[1] = wifi(2, "Phone, hall", "192.0.2.20", 903) })
	a := v.Lookup(context.Background(), netip.MustParseAddr("192.0.2.20"), 0, start, k.clock())
	if a.State != Resolved || len(a.Attachments) != 2 || a.Attachments[0].Device != "ap-b.invalid" || a.Attachments[1].Device != "ap-c.invalid" {
		t.Fatalf("%+v", a)
	}
	// Nobody knows where it was between the two looks.
	if !a.Attachments[0].To.Equal(start.Add(time.Minute)) || !a.Attachments[1].From.Equal(start.Add(2*time.Minute)) {
		t.Errorf("the gap was filled: %+v", a.Attachments)
	}
}

func TestAddressReuse(t *testing.T) {
	k := start36(t)
	v := k.inventory()
	k.at(v, "192.0.2.10", 0)
	k.pass(time.Minute)
	k.at(v, "192.0.2.10", 0)
	k.pass(time.Minute)
	k.set(func() { k.clients = []any{wired(3, "printer", "192.0.2.10", 901)} })
	want(t, k.at(v, "192.0.2.10", 0), Resolved, "printer")
	want(t, k.at(v, "192.0.2.10", 90*time.Second), Unavailable) // the earlier holder is forgotten, and not replaced by this one
	a := v.Lookup(context.Background(), netip.MustParseAddr("192.0.2.10"), 0, start, k.clock())
	if want(t, a, Resolved, "printer"); a.Names[0].Confidence != "low" || !a.Names[0].From.Equal(k.clock()) {
		t.Errorf("claims the earlier time: %+v", a.Names)
	}
	// A client that changed its address leaves nothing on the old one, even if the list had gaps.
	k.pass(time.Minute)
	k.set(func() { k.clients = []any{wired(3, "printer", "192.0.2.11", 901), m{"id": 5}} })
	want(t, k.at(v, "192.0.2.10", time.Minute), Unavailable)
	want(t, k.at(v, "192.0.2.11", 0), Resolved, "printer")
	// Two clients with one address in the same list.
	k2 := start36(t)
	k2.clients = []any{wired(1, "nas", "192.0.2.10", 901), wired(3, "printer", "192.0.2.10", 901)}
	want(t, k2.at(k2.inventory(), "192.0.2.10", 0), Conflict, "nas", "printer")
	// Two unnamed holders are a conflict as well.
	k3 := start36(t)
	k3.clients = []any{wired(1, "", "192.0.2.10", 901), wired(3, "", "192.0.2.10", 901)}
	want(t, k3.at(k3.inventory(), "192.0.2.10", 0), Conflict)
}

func TestContinuity(t *testing.T) {
	span := func(change func(*mock), gap time.Duration) (int, bool) {
		k := start36(t)
		v := k.inventory()
		k.at(v, "192.0.2.10", 0)
		k.pass(time.Minute)
		k.set(func() { change(k) })
		k.at(v, "192.0.2.10", 0)
		k.pass(gap)
		k.set(func() { k.clients, k.hook = []any{wired(1, "nas", "192.0.2.10", 901)}, nil })
		a := v.Lookup(context.Background(), netip.MustParseAddr("192.0.2.10"), 0, start, k.clock())
		return len(a.Names), a.Names[0].From.Equal(start)
	}
	same := func(*mock) {}
	lost := func(k *mock) { k.clients = nil }
	gaps := func(k *mock) { k.clients = []any{m{"id": 5}, wired(2, "x", "192.0.2.20", 901)} }
	for name, x := range map[string]struct {
		change func(*mock)
		gap    time.Duration
		names  int
		first  bool // the first sighting is still there
	}{
		"steady connection": {same, time.Minute, 1, true},
		"long silence":      {same, bridge + time.Second, 2, true},
		"left and returned": {lost, time.Minute, 1, false},
		"list with gaps":    {gaps, time.Minute, 1, true},
	} {
		if n, first := span(x.change, x.gap); n != x.names || first != x.first {
			t.Error(name, n, first)
		}
	}
	// A new connection, or none reported, is not continued.
	for _, at := range []any{start.Format(time.RFC3339), nil} {
		k := start36(t)
		v := k.inventory()
		k.clients = []any{with(wired(1, "nas", "192.0.2.10", 901), "connectedAt", at)}
		k.at(v, "192.0.2.10", 0)
		k.pass(time.Minute)
		if at != nil {
			k.set(func() { k.clients = []any{wired(1, "nas", "192.0.2.10", 901)} })
		}
		if n := len(v.Lookup(context.Background(), netip.MustParseAddr("192.0.2.10"), 0, start, k.clock()).Names); n != 2 {
			t.Error(at, n)
		}
	}
	// Ended by a complete list, and an incomplete one in between must not hide that.
	k := start36(t)
	v := k.inventory()
	steps := [][]any{k.clients, {wired(2, "x", "192.0.2.20", 901)}, {m{"id": 5}, wired(2, "x", "192.0.2.20", 901)}, k.clients}
	for i, c := range steps {
		k.set(func() { k.clients = c })
		k.at(v, "192.0.2.10", 0)
		if i < 3 {
			k.pass(time.Minute)
		}
	}
	if n := v.Lookup(context.Background(), netip.MustParseAddr("192.0.2.10"), 0, start, k.clock()).Names; len(n) != 1 || !n[0].From.Equal(k.clock()) {
		t.Error("bridged past a complete list", n)
	}
}

func TestPastAndUnknown(t *testing.T) {
	k := start36(t)
	v := k.inventory()
	// connectedAt is an hour ago, but nobody saw the address then.
	want(t, k.at(v, "192.0.2.10", 30*time.Minute), Unavailable)
	a := v.Lookup(context.Background(), netip.MustParseAddr("192.0.2.10"), 0, start.Add(-30*time.Minute), start)
	if want(t, a, Resolved, "nas"); a.Names[0].Confidence != "low" {
		t.Error("covers only the end of the range")
	}
	k.pass(time.Minute)
	k.set(func() { k.clients = k.clients[:1] })
	want(t, k.at(v, "192.0.2.20", 0), None) // gone, and the list was complete
	// The next minute after the last look is a guess.
	t2 := k.clock().Add(30 * time.Second)
	if a := v.Lookup(context.Background(), netip.MustParseAddr("192.0.2.10"), 0, t2, t2); a.Names[0].Confidence != "low" || len(a.Attachments) != 1 {
		t.Errorf("%+v", a)
	}
}

func TestExpiry(t *testing.T) {
	k := start36(t)
	v := k.inventory()
	for range 20 {
		k.at(v, "192.0.2.10", 0)
		k.pass(time.Minute)
	}
	k.pass(-time.Minute)
	a := k.at(v, "192.0.2.10", 0)
	if want(t, a, Resolved, "nas"); k.clock().Sub(a.Names[0].From) != keep {
		t.Error("kept longer than allowed:", k.clock().Sub(a.Names[0].From))
	}
	k.set(func() { k.hook = func(w http.ResponseWriter, _ *http.Request) bool { w.WriteHeader(503); return true } })
	k.pass(keep - time.Second)
	v.purge()
	if len(v.seen) == 0 {
		t.Error("gone too early")
	}
	k.pass(time.Second)
	v.purge() // nobody asks
	if len(v.seen)+len(v.configs) != 0 || len(v.looks) != 0 {
		t.Errorf("still in memory: %+v", v.seen)
	}
	want(t, k.at(v, "192.0.2.10", 0), Unavailable)
}

func TestFailures(t *testing.T) {
	late := start.Add(7 * time.Minute)
	for name, x := range map[string]struct {
		code         int
		retry, body  string
		reason       Reason
		wait         time.Duration
		keepEvidence bool
	}{
		"revoked":       {401, "", "", Auth, authWait, false},
		"not permitted": {403, "", "", Denied, authWait, false},
		"seconds":       {429, "120", "", RateLimited, 2 * time.Minute, true},
		"date":          {429, late.Format(http.TimeFormat), "", RateLimited, 6 * time.Minute, true},
		"no time":       {429, "", "", RateLimited, time.Minute, true},
		"nonsense":      {429, "-5", "", RateLimited, time.Minute, true},
		"too long":      {429, "999999", "", RateLimited, time.Hour, true},
		"server":        {500, "", "", Unreachable, firstWait, true},
		"redirect":      {302, "", "", Unreachable, firstWait, true},
		"old path":      {404, "", "", Schema, firstWait, false},
		"not JSON":      {200, "", "<html>", Schema, firstWait, false},
		"old envelope":  {200, "", `{"meta":{"rc":"ok"},"data":[]}`, Schema, firstWait, false},
		"wrong type":    {200, "", `{"offset":"0","limit":25,"count":0,"totalCount":0,"data":[]}`, Schema, firstWait, false},
		"wrong offset":  {200, "", `{"offset":200,"limit":25,"count":0,"totalCount":0,"data":[]}`, Schema, firstWait, false},
		"wrong count":   {200, "", `{"offset":0,"limit":25,"count":9,"totalCount":9,"data":[]}`, Schema, firstWait, false},
		"huge list":     {200, "", `{"offset":0,"limit":25,"count":0,"totalCount":5001,"data":[]}`, TooLarge, firstWait, false},
		"huge body":     {200, "", strings.Repeat(" ", maxBody+1), TooLarge, firstWait, false},
	} {
		t.Run(name, func(t *testing.T) {
			k := start36(t)
			v := k.inventory()
			k.at(v, "192.0.2.10", 0)
			k.pass(time.Minute)
			k.set(func() {
				k.hook = func(w http.ResponseWriter, _ *http.Request) bool {
					w.Header().Set("Retry-After", x.retry)
					w.Header().Set("Location", "https://example.com/elsewhere")
					w.WriteHeader(x.code)
					io.WriteString(w, x.body)
					return true
				}
			})
			n := k.count()
			if a := k.at(v, "192.0.2.10", time.Minute); x.keepEvidence != (a.State == Resolved) || !x.keepEvidence && (a.State != Unavailable || a.Network.State != Unavailable) {
				t.Errorf("%+v", a)
			}
			h := v.Health()
			if h.Reason != x.reason || h.NextTry.Sub(k.clock()) != x.wait {
				t.Errorf("%s after %s", h.Reason, h.NextTry.Sub(k.clock()))
			}
			k.pass(x.wait - time.Second)
			k.at(v, "192.0.2.10", 0)
			if k.count() != n+1 {
				t.Errorf("%d requests before the wait was over, want 1", k.count()-n)
			}
			k.pass(time.Second)
			k.set(func() { k.hook = nil })
			want(t, k.at(v, "192.0.2.10", 0), Resolved, "nas")
			if v.Health().Reason != OK {
				t.Error("did not recover")
			}
		})
	}
}

func TestBackoffGrows(t *testing.T) {
	k := start36(t)
	v := k.inventory()
	k.hook = func(w http.ResponseWriter, _ *http.Request) bool { w.WriteHeader(502); return true }
	var waits []time.Duration
	for range 8 {
		k.at(v, "192.0.2.10", 0)
		w := v.Health().NextTry.Sub(k.clock())
		waits = append(waits, w)
		k.pass(w)
	}
	// Each attempt asks once for the networks and, as only those may be out of order, once for the clients.
	if k.count() != 2*8 || waits[1] != 20*time.Second || waits[7] != maxWait {
		t.Error(k.count(), waits)
	}
}

func TestDrift(t *testing.T) {
	good := wired(1, "nas", "192.0.2.10", 901)
	for name, x := range map[string]struct {
		extra any
		whole bool
	}{
		"new field":           {with(wired(5, "x", "192.0.2.50", 901), "newThing", m{"a": 1}), true},
		"no address":          {with(wired(5, "x", "192.0.2.50", 901), "ipAddress", nil), true},
		"no connectedAt":      {with(wired(5, "x", "192.0.2.50", 901), "connectedAt", nil), true},
		"new type":            {with(wired(5, "x", "192.0.2.50", 901), "type", "MESH"), false},
		"id gone":             {with(wired(5, "x", "192.0.2.50", 901), "id", nil), false},
		"name gone":           {with(wired(5, "x", "192.0.2.50", 901), "name", nil), false},
		"address list":        {with(wired(5, "x", "192.0.2.50", 901), "ipAddress", []string{"192.0.2.50"}), false},
		"address text":        {with(wired(5, "x", "192.0.2.50", 901), "ipAddress", "n/a"), false},
		"time as a number":    {with(wired(5, "x", "192.0.2.50", 901), "connectedAt", 1764590400), false},
		"time without zone":   {with(wired(5, "x", "192.0.2.50", 901), "connectedAt", "2026-12-01 11:00"), false},
		"uplink not an id":    {with(wired(5, "x", "192.0.2.50", 901), "uplinkDeviceId", "sw1"), false},
		"entry not an object": {"client", false},
	} {
		t.Run(name, func(t *testing.T) {
			k := start36(t)
			k.clients = []any{good, x.extra}
			v := k.inventory()
			want(t, k.at(v, "192.0.2.10", 0), Resolved, "nas")
			if v.Health().Whole != x.whole {
				t.Error("whole:", !x.whole)
			}
			s := None
			if !x.whole {
				s = Unavailable // the missing entry could be this one
			}
			want(t, k.at(v, "192.0.2.77", 0), s)
		})
	}
	k := start36(t) // nothing readable is a failure, not an empty network
	k.clients = []any{with(good, "name", nil)}
	v := k.inventory()
	want(t, k.at(v, "192.0.2.77", 0), Unavailable)
	if v.Health().Reason != Schema {
		t.Error(v.Health())
	}
	k2 := start36(t) // really empty
	k2.clients = nil
	want(t, k2.at(k2.inventory(), "192.0.2.10", 0), None)
}

func TestPages(t *testing.T) {
	k := start36(t)
	k.clients = nil
	for i := range 450 {
		k.clients = append(k.clients, wired(1000+i, fmt.Sprintf("c%d", i), "", 901))
	}
	k.clients[449] = wired(1449, "last", "192.0.2.77", 901)
	v := k.inventory()
	want(t, k.at(v, "192.0.2.77", 0), Resolved, "last")
	if h := v.Health(); h.Whole || h.Clients != 450 || h.Addressed != 1 {
		t.Errorf("%+v", h)
	}
	// An entry left while the pages were read: one moved up unseen.
	for name, second := range map[string]func(w http.ResponseWriter, r *http.Request){
		"shrinks": func(w http.ResponseWriter, r *http.Request) { page(w, r, k.clients[1:], 449) },
		"repeats": func(w http.ResponseWriter, r *http.Request) {
			page(w, r, append([]any{k.clients[0]}, k.clients...)[:450], 450)
		},
		"ends early": func(w http.ResponseWriter, r *http.Request) { page(w, r, k.clients[:200], 450) },
	} {
		k.pass(time.Minute)
		k.set(func() {
			k.hook = func(w http.ResponseWriter, r *http.Request) bool {
				if strings.HasSuffix(r.URL.Path, "/clients") && r.URL.Query().Get("offset") != "0" {
					second(w, r)
					return true
				}
				return false
			}
		})
		if want(t, k.at(v, "192.0.2.99", 0), Unavailable); v.Health().Whole {
			t.Error(name, "counted as complete")
		}
	}
}

func TestNetworkLabels(t *testing.T) {
	ask := func(k *mock, ip string, vlan int) Label {
		return k.inventory().Lookup(context.Background(), netip.MustParseAddr(ip), vlan, k.now, k.now).Network
	}
	for name, x := range map[string]struct {
		setup func(*mock)
		ip    string
		vlan  int
		state State
		names string
	}{
		"by address":          {nil, "192.0.2.10", 0, Resolved, "Default"},
		"number agrees":       {nil, "192.0.2.200", 30, Resolved, "Cameras"},
		"number disagrees":    {nil, "192.0.2.200", 1, Conflict, "Cameras Default"},
		"number unknown":      {nil, "192.0.2.200", 77, Conflict, "Cameras"},
		"number only":         {func(k *mock) { k.network(803, 40, "Lab", "") }, "2001:db8::1", 40, Resolved, "Lab"},
		"nothing fits":        {nil, "2001:db8::1", 0, None, ""},
		"same range twice":    {func(k *mock) { k.network(803, 40, "Copy", "192.0.2.0/25") }, "192.0.2.10", 0, Conflict, "Default Copy"},
		"longest range wins":  {func(k *mock) { k.network(803, 40, "Small", "192.0.2.0/28") }, "192.0.2.10", 0, Resolved, "Small"},
		"IPv6":                {func(k *mock) { k.network(803, 40, "Six", "2001:db8:1::/64") }, "2001:db8:1::5", 0, Resolved, "Six"},
		"number used twice":   {func(k *mock) { k.network(803, 30, "Other", "") }, "192.0.2.200", 30, Conflict, "Cameras Other"},
		"switched off":        {func(k *mock) { k.networks[1].(m)["enabled"] = false }, "192.0.2.200", 30, None, ""},
		"range unreadable":    {func(k *mock) { k.detail[id(802)]["ipv4Configuration"] = m{"cidr": "x"} }, "192.0.2.200", 0, Unavailable, ""},
		"range not an object": {func(k *mock) { k.detail[id(802)]["ipv6Configuration"] = "2001:db8:1::/64" }, "2001:db8:1::5", 0, Unavailable, ""},
		"delegated prefix":    {func(k *mock) { k.detail[id(802)]["ipv6Configuration"] = m{"interfaceType": "PREFIX_DELEGATION"} }, "192.0.2.200", 0, Resolved, "Cameras"},
		"delegated, and a larger range fits": {func(k *mock) {
			k.network(803, 40, "Six", "2001:db8::/48")
			k.detail[id(802)]["ipv6Configuration"] = m{"interfaceType": "PREFIX_DELEGATION"}
		}, "2001:db8::5", 0, Unavailable, ""},
		"delegated, and nothing fits": {func(k *mock) { k.detail[id(802)]["ipv6Configuration"] = m{"interfaceType": "PREFIX_DELEGATION"} }, "2001:db8::5", 30, Unavailable, ""},
	} {
		t.Run(name, func(t *testing.T) {
			k := start36(t)
			if x.setup != nil {
				x.setup(k)
			}
			l := ask(k, x.ip, x.vlan)
			if l.State != x.state || strings.Join(l.Names, " ") != x.names || l.Basis != Inferred || !l.AsOf.Equal(start) {
				t.Errorf("%+v", l)
			}
		})
	}
	// Names still work when only the networks cannot be read.
	k := start36(t)
	k.hook = func(w http.ResponseWriter, r *http.Request) bool {
		if strings.Contains(r.URL.Path, "/networks") {
			w.WriteHeader(500)
			return true
		}
		return false
	}
	a := k.at(k.inventory(), "192.0.2.10", 0)
	if want(t, a, Resolved, "nas"); a.Network.State != Unavailable {
		t.Errorf("%+v", a.Network)
	}
}

func TestDisabled(t *testing.T) {
	for _, s := range []Switches{{}, {true, true, false}, {true, false, true}, {false, true, true}} {
		k := start36(t)
		v, err := New(k.config(), Options{Switches: s, Networks: on.Networks, now: k.clock})
		if err != nil {
			t.Fatal(err)
		}
		a := k.at(v, "192.0.2.10", 0)
		if a.State != Disabled || a.Network.State != Disabled || a.Names == nil || v.Health() != (Health{State: Disabled}) || k.count() != 0 {
			t.Errorf("%+v asked %d times: %+v", s, k.count(), a)
		}
		v.Close()
	}
	// Switched off while an answer is on its way: it is neither returned nor kept.
	k := start36(t)
	v := k.inventory()
	asked, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	k.hook = func(http.ResponseWriter, *http.Request) bool {
		once.Do(func() { close(asked); <-release })
		return false
	}
	got := make(chan Answer)
	go func() {
		got <- v.Lookup(context.Background(), netip.MustParseAddr("192.0.2.10"), 0, start, start)
	}()
	<-asked
	v.Close()
	want(t, <-got, Disabled)
	close(release)
	v.merge([]client{{id: id(1), name: "nas", address: netip.MustParseAddr("192.0.2.10")}}, true, start)
	if len(v.seen) != 0 || len(v.looks) != 0 {
		t.Error("kept after Close")
	}
	n := k.count()
	k.pass(time.Hour)
	if want(t, k.at(v, "192.0.2.10", 0), Disabled); k.count() != n {
		t.Error("asked after Close")
	}
}

func TestConcurrentCallersShareOneRead(t *testing.T) {
	k := start36(t)
	v := k.inventory()
	var g sync.WaitGroup
	for range 50 {
		g.Go(func() {
			want(t, v.Lookup(context.Background(), netip.MustParseAddr("192.0.2.10"), 0, start, start), Resolved, "nas")
		})
	}
	g.Wait()
	if k.count() != 5 { // clients, networks, two details, devices
		t.Error(k.count(), "requests")
	}
}

// Clients, networks and devices share one budget. If it is not enough, nothing is concluded.
func TestBudget(t *testing.T) {
	const others = 4 // networks, two details and devices
	for name, x := range map[string]struct {
		pages, extra int // full pages of clients, and clients beyond them
		slow         bool
		requests     int
		enough       bool
	}{
		"exactly enough":           {maxRequests - others, 0, true, maxRequests, true},
		"one client too many":      {maxRequests - others, 1, true, maxRequests, false},
		"enough for clients alone": {maxRequests, 0, false, maxRequests, true},
		"more than can be read":    {maxRequests, 1, false, 1, false},
	} {
		k := start36(t)
		v := k.inventory()
		want(t, k.at(v, "192.0.2.10", 0), Resolved, "nas")
		k.pass(map[bool]time.Duration{false: time.Minute, true: slow}[x.slow])
		k.set(func() {
			for len(k.clients) < x.pages*pageSize+x.extra {
				k.clients = append(k.clients, wired(10000+len(k.clients), "c", "", 901))
			}
		})
		n := k.count()
		a, missing := k.at(v, "192.0.2.10", 0), k.at(v, "192.0.2.77", 0)
		if k.count()-n != x.requests {
			t.Errorf("%s: %d requests, want %d", name, k.count()-n, x.requests)
		}
		if x.enough {
			want(t, a, Resolved, "nas")
			want(t, missing, Unavailable) // several pages prove no absence
			continue
		}
		want(t, a, Unavailable)
		want(t, missing, Unavailable)
		if h := v.Health(); h.Reason != TooLarge || h.Whole || len(v.seen)+len(v.configs) != 0 {
			t.Errorf("%s: %+v", name, h)
		}
	}
}

func TestConfigAndTLS(t *testing.T) {
	k := start36(t)
	for name, f := range map[string]func(*Config, *Options){
		"public server": func(c *Config, _ *Options) { c.Server = netip.MustParseAddrPort("203.0.113.1:443") },
		"no name":       func(c *Config, _ *Options) { c.Name = "" },
		"path in name":  func(c *Config, _ *Options) { c.Name = "a/b" },
		"site name":     func(c *Config, _ *Options) { c.Site = "default" },
		"key with line": func(c *Config, _ *Options) { c.Key = "a\nb" },
		"no networks":   func(_ *Config, o *Options) { o.Networks = nil },
		"everything":    func(_ *Config, o *Options) { o.Networks = []netip.Prefix{netip.MustParsePrefix("0.0.0.0/0")} },
	} {
		c, o := k.config(), on
		if f(&c, &o); true {
			if _, err := New(c, o); err == nil || strings.Contains(err.Error(), key) {
				t.Error(name, err)
			}
		}
	}
	for name, f := range map[string]func(*Config){
		"unknown authority": func(c *Config) { c.CA = nil },
		"other name":        func(c *Config) { c.Name = "other.invalid" },
	} {
		c, o := k.config(), on
		f(&c)
		o.now = k.clock
		v, err := New(c, o)
		if err != nil {
			t.Fatal(err)
		}
		if a := k.at(v, "192.0.2.10", 0); a.State != Unavailable || v.Health().Reason != Unreachable {
			t.Error(name, a)
		}
		v.Close()
	}
	if k.count() != 0 {
		t.Error("the key was sent over an unverified connection")
	}
}

func TestNothingLeaks(t *testing.T) {
	var out bytes.Buffer
	log.SetOutput(&out)
	defer log.SetOutput(os.Stderr)
	old := os.Stderr
	r, w, _ := os.Pipe()
	os.Stderr = w
	k := start36(t)
	k.clients = append(k.clients, wired(7, "a\u202eb\x00\nc"+strings.Repeat("x", 300), "192.0.2.70", 901))
	v := k.inventory()
	a := k.at(v, "192.0.2.70", 0)
	k.hook = func(w http.ResponseWriter, _ *http.Request) bool {
		w.WriteHeader(401)
		io.WriteString(w, `{"message":"bad key `+key+` for 192.0.2.10"}`)
		return true
	}
	k.pass(time.Minute)
	k.at(v, "192.0.2.10", 0)
	_, err := (&controller{base: "https://example.com", key: key, http: v.c.http}).list0()
	os.Stderr = old
	w.Close()
	b, _ := io.ReadAll(r)
	all := out.String() + string(b) + fmt.Sprintf("%+v", v.Health()) + err.Error()
	for _, s := range []string{key, "192.0.2", "nas", "02:00"} {
		if strings.Contains(all, s) {
			t.Errorf("%q in %s", s, all)
		}
	}
	if n := a.Names[0].Name; !strings.HasPrefix(n, "abcx") || len(n) != 128 {
		t.Errorf("%q", n)
	}
	j, _ := json.Marshal(a.Names)
	if strings.Contains(string(j), "02:00") || strings.Contains(fmt.Sprintf("%+v", a), id(7)) {
		t.Error("hardware address or client id in the answer")
	}
}

func (c *controller) list0() ([]client, error) {
	n := 1
	l, _, err := list(context.Background(), c, &n, func() time.Time { return start }, "/clients", maxClients, parseClient)
	return l, err
}

// A controller that gives tiny pages must not draw hundreds of requests.
func TestTinyPages(t *testing.T) {
	k := start36(t)
	k.clients = nil
	for i := range 1000 {
		k.clients = append(k.clients, wired(10000+i, "c", "", 901))
	}
	k.hook = func(w http.ResponseWriter, r *http.Request) bool {
		q := r.URL.Query()
		q.Set("limit", "5")
		r.URL.RawQuery = q.Encode()
		return false
	}
	v := k.inventory()
	want(t, k.at(v, "192.0.2.10", 0), Unavailable)
	if v.Health().Reason != TooLarge || k.count() != maxRequests {
		t.Error(v.Health().Reason, k.count())
	}
}

func TestOtherNetworksAreNotKept(t *testing.T) {
	k := start36(t)
	k.clients = append(k.clients, wired(8, "elsewhere", "198.51.100.8", 901))
	v := k.inventory()
	k.at(v, "192.0.2.10", 0)
	if h := v.Health(); len(v.seen) != 2 || h.Clients != 3 || h.Addressed != 2 {
		t.Errorf("%+v %+v", h, v.seen)
	}
}

func TestUnreachableSaysNothing(t *testing.T) {
	k := start36(t)
	v := k.inventory()
	k.s.Close()
	_, err := v.c.list0()
	if err == nil || err.Error() != "unifi inventory: unreachable" {
		t.Error(err)
	}
}

func TestNetworksAreReadRarely(t *testing.T) {
	k := start36(t)
	v := k.inventory()
	for i := range 11 {
		k.at(v, "192.0.2.10", 0)
		if n, want := k.count(), map[bool]int{false: 5 + i, true: 5 + 9 + 5}[i == 10]; n != want {
			t.Errorf("minute %d: %d requests, want %d", i, n, want)
		}
		k.pass(time.Minute)
	}
}

func TestContractLimits(t *testing.T) {
	k := start36(t)
	k.now = start.In(time.FixedZone("local", 3600)).Add(123456 * time.Nanosecond)
	k.clients = nil
	for i := range 30 {
		k.clients = append(k.clients, wired(100+i, fmt.Sprint("n", i), "192.0.2.10", 901))
	}
	v := k.inventory()
	k.at(v, "192.0.2.10", 0)
	a := v.Lookup(context.Background(), netip.MustParseAddr("192.0.2.10"), 0, start, k.now)
	b, _ := json.Marshal(a.Names)
	if a.State != Conflict || len(a.Names) != maxNames || !strings.Contains(string(b), `"valid_from_utc":"2026-12-01T12:00:00Z"`) {
		t.Errorf("%s %d %s", a.State, len(a.Names), b)
	}
}

// Today's networks say nothing about a flow from before they were read.
func TestNetworkLabelsKeepToTheirTime(t *testing.T) {
	k := start36(t)
	v := k.inventory()
	ip := netip.MustParseAddr("192.0.2.200")
	check := func(what string, from, to time.Time, s State, names ...string) {
		t.Helper()
		if l := v.Lookup(context.Background(), ip, 30, from, to).Network; l.State != s || !slices.Equal(l.Names, names) {
			t.Errorf("%s: %+v", what, l)
		}
	}
	ms := time.Millisecond
	check("at the read", start, start, Resolved, "Cameras")
	for _, ago := range []time.Duration{ms, 30 * time.Second, 2 * time.Minute, 24 * time.Hour} {
		check(ago.String()+" before", start.Add(-ago), start.Add(-ago), Unavailable)
		check("across the read, from "+ago.String(), start.Add(-ago), start, Unavailable)
	}
	// Up to the refresh, and across a renaming that the refresh finds.
	k.pass(slow)
	read := start.Add(slow)
	k.set(func() { k.networks[1].(m)["name"] = "Doors" })
	check("renamed", read, read, Resolved, "Doors")
	check("just before the new name", read.Add(-ms), read.Add(-ms), Resolved, "Cameras")
	check("across the change", read.Add(-ms), read, Unavailable)
	check("under the old name", start, start, Resolved, "Cameras")
	if l := v.Lookup(context.Background(), ip, 30, start, start).Network; !l.AsOf.Equal(start) {
		t.Error("lost the time of the read:", l.AsOf)
	}
	k.pass(keep - slow - ms) // the old read is now a moment younger than what may be kept
	check("the old read is almost too old", start, start, Resolved, "Cameras")
	k.pass(ms)
	check("the old read is too old", start, start, Unavailable)
	check("the new one is not", read, k.clock(), Resolved, "Doors")
	// Before the refresh is due, nothing is said about the time from then on.
	k = start36(t)
	v = k.inventory()
	check("first read", start, start, Resolved, "Cameras")
	k.pass(slow - ms)
	check("just before the refresh", read.Add(-ms), read.Add(-ms), Resolved, "Cameras")
	check("the refresh is not covered yet", read, read, Unavailable)
}

// If the refresh fails, the old configuration keeps its own time and gets no more.
func TestFailedRefreshExtendsNothing(t *testing.T) {
	for _, path := range []string{"/clients", "/networks"} {
		k := start36(t)
		v := k.inventory()
		k.at(v, "192.0.2.10", 0)
		k.pass(slow)
		k.set(func() {
			k.hook = func(w http.ResponseWriter, r *http.Request) bool {
				if !strings.HasSuffix(r.URL.Path, path) {
					return false
				}
				w.WriteHeader(503)
				return true
			}
		})
		read, ms := start.Add(slow), time.Millisecond
		for name, x := range map[string]struct {
			from, to time.Time
			state    State
		}{
			"just before":      {read.Add(-ms), read.Add(-ms), Resolved},
			"the whole time":   {start, read.Add(-ms), Resolved},
			"at the refresh":   {read, read, Unavailable},
			"across it":        {read.Add(-ms), read, Unavailable},
			"half a minute on": {read.Add(30 * time.Second), read.Add(30 * time.Second), Unavailable},
		} {
			l := v.Lookup(context.Background(), netip.MustParseAddr("192.0.2.10"), 0, x.from, x.to).Network
			asOf := start
			if path == "/clients" && !x.from.Before(read) { // the configuration itself was read
				x.state, asOf = Resolved, read
			}
			if l.State != x.state || (l.State == Resolved) != (len(l.Names) == 1 && l.Names[0] == "Default" && l.AsOf.Equal(asOf)) {
				t.Errorf("%s, %s: %+v", path, name, l)
			}
		}
	}
}

// A device that was renamed keeps the name it had at each look, and has none if the last read is too old.
func TestDeviceNamesKeepToTheirTime(t *testing.T) {
	k := start36(t)
	v := k.inventory()
	rename := func(s string) { k.set(func() { k.devices[0].(m)["name"] = s }) }
	for i := range 13 {
		if i == 10 {
			rename("switch-new.invalid")
		}
		if i == 12 {
			k.set(func() { k.devices[0].(m)["name"] = "not read yet" })
		}
		k.at(v, "192.0.2.10", 0)
		k.pass(time.Minute)
	}
	k.pass(-time.Minute)
	at := func(n int) time.Time { return start.Add(time.Duration(n) * time.Minute) }
	a := v.Lookup(context.Background(), netip.MustParseAddr("192.0.2.10"), 0, start, k.clock())
	old, now := Attachment{"wired", "switch-a.invalid", Reported, "unknown", at(0), at(9)}, Attachment{"wired", "switch-new.invalid", Reported, "unknown", at(10), at(12)}
	if want(t, a, Resolved, "nas"); !slices.Equal(a.Attachments, []Attachment{old, now}) || a.Names[0].Confidence != "medium" {
		t.Errorf("%+v", a)
	}
	if a := v.Lookup(context.Background(), netip.MustParseAddr("192.0.2.10"), 0, at(5), at(5)); !slices.Equal(a.Attachments, []Attachment{old}) {
		t.Errorf("%+v", a.Attachments)
	}
	if a := v.Lookup(context.Background(), netip.MustParseAddr("192.0.2.10"), 0, at(11), at(11)); !slices.Equal(a.Attachments, []Attachment{now}) {
		t.Errorf("%+v", a.Attachments)
	}
	// The next refresh of the devices fails: the client is there, the name of its switch is not known.
	k.set(func() {
		k.hook = func(w http.ResponseWriter, r *http.Request) bool {
			if !strings.HasSuffix(r.URL.Path, "/devices") {
				return false
			}
			w.WriteHeader(503)
			return true
		}
	})
	for range 8 {
		k.pass(time.Minute)
		k.at(v, "192.0.2.10", 0)
	}
	a = k.at(v, "192.0.2.10", 0)
	if want(t, a, Resolved, "nas"); len(a.Attachments) != 1 || a.Attachments[0].Device != "" || !a.Attachments[0].From.Equal(at(20)) {
		t.Errorf("%+v", a.Attachments)
	}
	// Old names go with the time they belong to: first the early part, then all of it.
	for _, x := range []struct{ minute, from, left int }{{21, 7, 3}, {23, 10, 2}} {
		k.set(func() { k.now = at(x.minute) })
		v.purge()
		if s := v.seen[0].stays; len(s) != x.left || !s[0].from.Equal(at(x.from)) {
			t.Errorf("minute %d: %+v", x.minute, s)
		}
	}
}

// What was learned about a missing address goes as soon as what was learned about a present one.
func TestMissesExpire(t *testing.T) {
	k := start36(t)
	v := k.inventory()
	want(t, k.at(v, "192.0.2.77", 0), None)
	k.hook = func(w http.ResponseWriter, _ *http.Request) bool { w.WriteHeader(503); return true }
	k.pass(keep)
	want(t, k.at(v, "192.0.2.77", keep), Unavailable)
}

// A list with gaps does not name the client. The minute after its last sighting is then no longer a guess to make.
func TestNoGuessAfterALaterLook(t *testing.T) {
	k := start36(t)
	v := k.inventory()
	k.at(v, "192.0.2.10", 0)
	k.pass(time.Minute)
	k.set(func() { k.clients = []any{m{"id": 5}, wired(2, "x", "192.0.2.20", 901)} })
	want(t, k.at(v, "192.0.2.10", 30*time.Second), Unavailable)
	want(t, k.at(v, "192.0.2.10", time.Minute), Resolved, "nas")
}
