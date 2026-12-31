package identity

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

// dnsServer is a loopback DNS server that records every query.
type dnsServer struct {
	sync.Mutex
	addr    netip.AddrPort
	queries []dnsmessage.Message
	reply   func(q dnsmessage.Message, tcp bool) [][]byte
}

func (s *dnsServer) on(reply func(dnsmessage.Message, bool) [][]byte) {
	s.Lock()
	defer s.Unlock()
	s.reply = reply
}

func startDNS(t *testing.T) *dnsServer {
	t.Helper()
	s := &dnsServer{}
	var u net.PacketConn
	var l net.Listener
	for try := 0; l == nil; try++ { // the same port for both
		var err error
		if u, err = net.ListenPacket("udp", "127.0.0.1:0"); err != nil {
			t.Fatal(err)
		}
		if l, err = net.Listen("tcp", u.LocalAddr().String()); err != nil {
			if u.Close(); try == 10 {
				t.Fatal(err)
			}
		}
	}
	t.Cleanup(func() { u.Close(); l.Close() })
	s.addr = netip.MustParseAddrPort(u.LocalAddr().String())
	handle := func(b []byte, tcp bool) [][]byte {
		var m dnsmessage.Message
		if err := m.Unpack(b); err != nil {
			t.Error("not a DNS message")
			return nil
		}
		s.Lock()
		defer s.Unlock()
		s.queries = append(s.queries, m)
		return s.reply(m, tcp)
	}
	go func() {
		b := make([]byte, 1500)
		for {
			n, from, err := u.ReadFrom(b)
			if err != nil {
				return
			}
			for _, r := range handle(b[:n], false) {
				u.WriteTo(r, from)
			}
		}
	}()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			b := make([]byte, 1500)
			if n, _ := io.ReadAtLeast(c, b, 2); n > 2 {
				for _, r := range handle(b[2:n], true) {
					c.Write(append(binary.BigEndian.AppendUint16(nil, uint16(len(r))), r...))
				}
			}
			c.Close()
		}
	}()
	return s
}

func record(name string, ttl uint32, body dnsmessage.ResourceBody) dnsmessage.Resource {
	return dnsmessage.Resource{Header: dnsmessage.ResourceHeader{Name: dnsmessage.MustNewName(name), Class: dnsmessage.ClassINET, TTL: ttl}, Body: body}
}

func ptr(owner, name string, ttl uint32) dnsmessage.Resource {
	return record(owner, ttl, &dnsmessage.PTRResource{PTR: dnsmessage.MustNewName(name)})
}

// respond answers with authority and lets the test change the message.
func respond(change func(*dnsmessage.Message)) func(dnsmessage.Message, bool) [][]byte {
	return func(q dnsmessage.Message, _ bool) [][]byte { return [][]byte{pack(q, change)} }
}

func pack(q dnsmessage.Message, change func(*dnsmessage.Message)) []byte {
	m := dnsmessage.Message{Header: dnsmessage.Header{ID: q.ID, Response: true, Authoritative: true}, Questions: q.Questions}
	change(&m)
	b, err := m.Pack()
	if err != nil {
		panic(err)
	}
	return b
}

const (
	rev14 = "14.2.0.192.in-addr.arpa."
	rev6  = "4.1.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.8.b.d.0.1.0.0.2.ip6.arpa."
)

func TestDNSAnswers(t *testing.T) {
	good := ptr(rev14, "Nas.invalid.", 120)
	soa := record("2.0.192.in-addr.arpa.", 600, &dnsmessage.SOAResource{NS: dnsmessage.MustNewName("ns.invalid."), MBox: dnsmessage.MustNewName("x.invalid."), MinTTL: 30})
	for _, c := range []struct {
		what   string
		change func(*dnsmessage.Message)
		want   string
	}{
		{"one name", func(m *dnsmessage.Message) { m.Answers = append(m.Answers, good) }, "[Nas.invalid.] 2m0s <nil>"},
		{"shortest TTL counts", func(m *dnsmessage.Message) { m.Answers = append(m.Answers, good, ptr(rev14, "b.invalid.", 60)) }, "[Nas.invalid. b.invalid.] 1m0s <nil>"},
		{"long TTL", func(m *dnsmessage.Message) { m.Answers = append(m.Answers, ptr(rev14, "a.invalid.", 1<<31)) }, "[a.invalid.] 14m0s <nil>"},
		{"alias", func(m *dnsmessage.Message) {
			m.Answers = append(m.Answers, ptr("14.0-25.2.0.192.in-addr.arpa.", "a.invalid.", 60), record(rev14, 50, &dnsmessage.CNAMEResource{CNAME: dnsmessage.MustNewName("14.0-25.2.0.192.in-addr.arpa.")}))
		}, "[a.invalid.] 50s <nil>"},
		{"alias loop", func(m *dnsmessage.Message) {
			m.Answers = append(m.Answers, record(rev14, 50, &dnsmessage.CNAMEResource{CNAME: dnsmessage.MustNewName("x.invalid.")}), record("x.invalid.", 50, &dnsmessage.CNAMEResource{CNAME: dnsmessage.MustNewName(rev14)}))
		}, "[] 50s <nil>"},
		{"another owner", func(m *dnsmessage.Message) {
			m.Answers = append(m.Answers, ptr("15.2.0.192.in-addr.arpa.", "a.invalid.", 60))
		}, "[] 1m0s <nil>"},
		{"no such name", func(m *dnsmessage.Message) { m.RCode = dnsmessage.RCodeNameError }, "[] 1m0s <nil>"},
		{"no such name, with SOA", func(m *dnsmessage.Message) {
			m.RCode = dnsmessage.RCodeNameError
			m.Authorities = append(m.Authorities, soa)
		}, "[] 30s <nil>"},
		{"not its own zone", func(m *dnsmessage.Message) { m.Authoritative = false; m.Answers = append(m.Answers, good) }, "[] 1m0s <nil>"},
		{"server failure", func(m *dnsmessage.Message) { m.RCode = dnsmessage.RCodeServerFailure }, "[] 0s DNS server unavailable"},
		{"refused", func(m *dnsmessage.Message) { m.RCode = dnsmessage.RCodeRefused }, "[] 0s DNS server unavailable"},
	} {
		s := startDNS(t)
		s.on(respond(c.change))
		d, err := NewDNS(s.addr)
		if err != nil {
			t.Fatal(err)
		}
		names, ttl, err := d.LookupPTR(ctx, one)
		if got := fmt.Sprintf("%v %v %v", names, ttl, err); got != c.want {
			t.Errorf("%s: got %s, want %s", c.what, got, c.want)
		}
	}
}

// Only PTR questions without recursion leave this package, and only for approved addresses.
func TestDNSQueriesStayLocal(t *testing.T) {
	s := startDNS(t)
	s.on(respond(func(m *dnsmessage.Message) {}))
	d, _ := NewDNS(s.addr)
	r, f := setup(t, func(c *Config) { c.PTR = d })
	for _, a := range []netip.Addr{one, six, netip.MustParseAddr("198.51.100.42"), netip.MustParseAddr("10.0.0.1")} {
		r.Resolve(ctx, a, f.now(), f.now())
	}
	var asked []string
	s.Lock()
	defer s.Unlock()
	for _, q := range s.queries {
		asked = append(asked, q.Questions[0].Name.String())
		if q.RecursionDesired || q.OpCode != 0 || q.Response || len(q.Questions) != 1 || q.Questions[0].Type != dnsmessage.TypePTR ||
			len(q.Answers)+len(q.Authorities)+len(q.Additionals) != 0 {
			t.Errorf("unexpected query %s", q.GoString())
		}
	}
	if !slices.Equal(asked, []string{rev14, rev6}) {
		t.Errorf("asked for %v", asked)
	}
}

func TestDNSTransport(t *testing.T) {
	name := func(m *dnsmessage.Message) { m.Answers = append(m.Answers, ptr(rev14, "real.invalid.", 60)) }
	s := startDNS(t)
	d, _ := NewDNS(s.addr)
	look := func(what, want string) {
		t.Helper()
		start := time.Now()
		names, _, err := d.LookupPTR(ctx, one)
		if got := fmt.Sprint(names, err); got != want || time.Since(start) > 4*time.Second {
			t.Errorf("%s: got %s after %v, want %s", what, got, time.Since(start), want)
		}
	}
	s.on(func(q dnsmessage.Message, tcp bool) [][]byte {
		return [][]byte{pack(q, func(m *dnsmessage.Message) {
			if m.Truncated = !tcp; tcp {
				name(m)
			}
		})}
	})
	look("truncated", "[real.invalid.] <nil>")

	forged := func(change func(*dnsmessage.Message)) func(*dnsmessage.Message) {
		return func(m *dnsmessage.Message) {
			m.Answers = append(m.Answers, ptr(rev14, "forged.invalid.", 60))
			change(m)
		}
	}
	s.on(func(q dnsmessage.Message, _ bool) [][]byte {
		return [][]byte{[]byte("junk"), pack(q, forged(func(m *dnsmessage.Message) { m.ID++ })), pack(q, forged(func(m *dnsmessage.Message) { m.Response = false })),
			pack(q, forged(func(m *dnsmessage.Message) {
				m.Questions = []dnsmessage.Question{{Name: dnsmessage.MustNewName(rev6), Type: dnsmessage.TypePTR, Class: dnsmessage.ClassINET}}
			})), pack(q, name)}
	})
	look("forged answers first", "[real.invalid.] <nil>")

	first := true
	s.on(func(q dnsmessage.Message, _ bool) [][]byte {
		if first {
			first = false
			return nil
		}
		return [][]byte{pack(q, name)}
	})
	look("one lost packet", "[real.invalid.] <nil>")
	s.on(func(dnsmessage.Message, bool) [][]byte { return nil })
	look("silence", "[] DNS server unavailable")
}

func TestSourcesMustBePrivate(t *testing.T) {
	for a, want := range map[string]bool{"127.0.0.1:53": true, "[::1]:53": true, "10.1.2.3:53": true, "192.168.1.2:53": true, "172.16.0.1:53": true, "[fd00::1]:53": true,
		"8.8.8.8:53": false, "1.1.1.1:53": false, "192.0.2.1:53": false, "172.32.0.1:53": false, "0.0.0.0:53": false, "169.254.1.1:53": false, "224.0.0.251:53": false,
		"[2606:4700:4700::1111]:53": false, "[::ffff:10.0.0.1]:53": false, "[::]:53": false, "10.0.0.1:0": false} {
		addr := netip.MustParseAddrPort(a)
		_, err := NewDNS(addr)
		_, err2 := NewTechnitium(TechnitiumConfig{Server: addr, Name: "dns.invalid", Token: "TEST-ONLY-16"})
		if (err == nil) != want || (err2 == nil) != want {
			t.Errorf("%s: %v, %v, want accepted=%v", a, err, err2, want)
		}
	}
	lan := netip.MustParseAddrPort("10.0.0.1:5380")
	for what, c := range map[string]TechnitiumConfig{"HTTP on the network": {Server: lan, Token: "x"}, "no token": {Server: lan, Name: "dns.invalid"},
		"a token with a line break": {Server: lan, Name: "dns.invalid", Token: "x\r\ny"}, "a URL as name": {Server: lan, Name: "dns.invalid/x?", Token: "x"}} {
		if _, err := NewTechnitium(c); err == nil {
			t.Errorf("accepted %s", what)
		}
	}
}

const leaseList = `{"status":"ok","response":{"leases":[
{"scope":"Default","type":"Dynamic","hardwareAddress":"02-00-00-00-00-0A","clientIdentifier":"1-02000000000A","address":"192.0.2.14","hostName":"Studio.invalid","leaseObtained":"2026-12-01T11:00:00Z","leaseExpires":"2026-12-02T11:00:00Z"},
{"scope":"Default","type":"Reserved","hardwareAddress":"02-00-00-00-00-0B","clientIdentifier":null,"address":"192.0.2.32","hostName":null,"leaseObtained":"12/01/2026 12:00:00","leaseExpires":"12/02/2026 12:00:00"},
{"address":"not an address","hostName":"x","leaseObtained":"2026-12-01T11:00:00Z","leaseExpires":"2026-12-02T11:00:00Z"}]}}`

func TestTechnitium(t *testing.T) {
	const token = "TEST-ONLY-16"
	trap := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("a request went elsewhere") }))
	defer trap.Close()
	t.Setenv("HTTP_PROXY", trap.URL)
	t.Setenv("HTTPS_PROXY", trap.URL)
	status, body, headers := 200, leaseList, http.Header{}
	var requests []string
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		requests = append(requests, r.Method+" "+r.Host+r.RequestURI+" "+string(b)+r.Header.Get("Authorization"))
		for k, v := range headers {
			w.Header()[k] = v
		}
		if r.URL.Path == "/api/other" { // where a followed redirect ends
			io.WriteString(w, leaseList)
			return
		}
		w.WriteHeader(status)
		io.WriteString(w, body)
	}))
	s.Config.ErrorLog = log.New(io.Discard, "", 0)
	s.StartTLS()
	defer s.Close()
	addr := netip.MustParseAddrPort(s.Listener.Addr().String())
	c := TechnitiumConfig{Server: addr, Name: "example.com", CA: s.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs, Token: token}
	src, err := NewTechnitium(c)
	if err != nil {
		t.Fatal(err)
	}
	got, err := src.Leases(ctx)
	if err != nil || len(got) != 1 || got[0].Address != one || got[0].Device != "mac "+strings.ToLower("02-00-00-00-00-0A") || !got[0].From.Equal(noon.Add(-time.Hour)) || !got[0].To.Equal(noon.Add(23*time.Hour)) {
		t.Errorf("leases without a zone: %+v %v", got, err)
	}
	c.Zone = time.FixedZone("", 3600)
	zoned, _ := NewTechnitium(c)
	if got, err := zoned.Leases(ctx); err != nil || len(got) != 2 || !got[1].From.Equal(noon.Add(-time.Hour)) || got[1].Name != "" {
		t.Errorf("leases with a zone: %+v %v", got, err)
	}

	// Through the resolver, end to end.
	r, _ := setup(t, func(c *Config) { c.Leases, c.PTR = src, nil })
	expect(t, "end to end", r.Resolve(ctx, one, noon, noon), "resolved studio.invalid/dhcp/high")

	for what, x := range map[string]struct {
		status  int
		body    string
		headers http.Header
	}{
		"redirect":           {302, "", http.Header{"Location": {trap.URL}}},
		"redirect to itself": {302, "", http.Header{"Location": {"/api/other"}}},
		"redirect, method":   {307, "", http.Header{"Location": {trap.URL}}},
		"invalid token":      {200, `{"status":"invalid-token","errorMessage":"lookup-16.invalid"}`, nil},
		"server error":       {500, leaseList, nil},
		"not JSON":           {200, "<html>lookup-16.invalid", nil},
		"no list":            {200, `{"status":"ok","response":{}}`, nil},
		"too large":          {200, strings.Repeat(" ", maxBody) + leaseList, nil},
		"too many":           {200, `{"status":"ok","response":{"leases":[` + strings.Repeat("{},", maxLeases) + `{}]}}`, nil},
	} {
		status, body, headers = x.status, x.body, x.headers
		if got, err := src.Leases(ctx); err != errLeases || got != nil {
			t.Errorf("%s: %v %v", what, got, err)
		}
	}
	for _, q := range requests {
		if q != "GET example.com/api/dhcp/leases/list Bearer "+token {
			t.Errorf("unexpected request %q", q)
		}
	}
	if len(requests) != 12 {
		t.Errorf("%d requests", len(requests))
	}

	// A certificate for another name, and a server that is gone. Neither error repeats details.
	c.Name = "other.invalid"
	other, _ := NewTechnitium(c)
	if _, err := other.Leases(ctx); err != errLeases || len(requests) != 12 {
		t.Errorf("wrong certificate: %v", err)
	}
	s.Close()
	if _, err := src.Leases(ctx); err != errLeases {
		t.Errorf("no server: %v", err)
	}
}

func TestReadToken(t *testing.T) {
	path := filepath.Join(t.TempDir(), "token")
	os.WriteFile(path, []byte("TEST-ONLY-16\n"), 0o600)
	if got, err := ReadToken(path); err != nil || got != "TEST-ONLY-16" {
		t.Error(got, err)
	}
	if runtime.GOOS != "windows" {
		os.Chmod(path, 0o640)
		if _, err := ReadToken(path); err == nil {
			t.Error("read a token that others can read")
		}
	}
	os.Chmod(path, 0o600)
	os.WriteFile(path, bytes.Repeat([]byte("x"), 5000), 0o600)
	if _, err := ReadToken(path); err == nil {
		t.Error("read a large file")
	}
	if _, err := ReadToken(path + "x"); err == nil || strings.Contains(err.Error(), path) {
		t.Error(err)
	}
}
