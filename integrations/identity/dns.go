package identity

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

// DNS asks one private DNS server for PTR records in its own zones. It never uses the
// resolver of the operating system.
type DNS struct{ server netip.AddrPort }

// NewDNS refuses servers outside loopback and private networks.
func NewDNS(server netip.AddrPort) (*DNS, error) {
	if !private(server) {
		return nil, errors.New("the DNS server must be a private or loopback IP address and port")
	}
	return &DNS{server}, nil
}

// Errors from sources are fixed text, because details can hold addresses and names.
var errDNS = errors.New("DNS server unavailable")

const (
	defaultTTL = time.Minute // for "no name" answers that do not say how long they hold
	dnsTry     = time.Second // per attempt over UDP
)

func reverseName(a netip.Addr) string {
	b := a.AsSlice()
	slices.Reverse(b)
	var s strings.Builder
	if a.Is4() {
		for _, x := range b {
			s.WriteString(strconv.Itoa(int(x)) + ".")
		}
		return s.String() + "in-addr.arpa."
	}
	for _, x := range b {
		h := hex.EncodeToString([]byte{x})
		s.WriteString(h[1:] + "." + h[:1] + ".")
	}
	return s.String() + "ip6.arpa."
}

// LookupPTR sends a query without "recursion desired" and trusts only authoritative
// answers, so the server has no reason to pass the address on to anyone.
func (d *DNS) LookupPTR(ctx context.Context, a netip.Addr) ([]string, time.Duration, error) {
	name, err := dnsmessage.NewName(reverseName(a))
	if err != nil {
		return nil, 0, errDNS
	}
	q := dnsmessage.Question{Name: name, Type: dnsmessage.TypePTR, Class: dnsmessage.ClassINET}
	var id [2]byte
	rand.Read(id[:])
	query, err := (&dnsmessage.Message{Header: dnsmessage.Header{ID: binary.BigEndian.Uint16(id[:])}, Questions: []dnsmessage.Question{q}}).Pack()
	if err != nil {
		return nil, 0, errDNS
	}
	for _, network := range []string{"udp", "udp", "tcp"} {
		m, ok := d.ask(ctx, network, query, q)
		if ctx.Err() != nil {
			break
		}
		if ok && !m.Truncated {
			return answer(m, q)
		}
		if ok { // too long for UDP
			if m, ok = d.ask(ctx, "tcp", query, q); ok && !m.Truncated {
				return answer(m, q)
			}
			break
		}
	}
	return nil, 0, errDNS
}

func (d *DNS) ask(ctx context.Context, network string, query []byte, q dnsmessage.Question) (m dnsmessage.Message, ok bool) {
	ctx, cancel := context.WithTimeout(ctx, dnsTry)
	defer cancel()
	c, err := (&net.Dialer{}).DialContext(ctx, network, d.server.String())
	if err != nil {
		return m, false
	}
	defer c.Close()
	defer context.AfterFunc(ctx, func() { c.Close() })()
	buf := make([]byte, 65535)
	if network == "tcp" {
		if _, err := c.Write(append(binary.BigEndian.AppendUint16(nil, uint16(len(query))), query...)); err != nil {
			return m, false
		}
		if _, err := io.ReadFull(c, buf[:2]); err != nil {
			return m, false
		}
		n := binary.BigEndian.Uint16(buf)
		if _, err := io.ReadFull(c, buf[:n]); err != nil {
			return m, false
		}
		return m, matches(&m, buf[:n], query, q)
	}
	if _, err := c.Write(query); err != nil {
		return m, false
	}
	for { // skip anything that does not answer this query
		n, err := c.Read(buf)
		if err != nil {
			return m, false
		}
		if matches(&m, buf[:n], query, q) {
			return m, true
		}
	}
}

func matches(m *dnsmessage.Message, b, query []byte, q dnsmessage.Question) bool {
	return m.Unpack(b) == nil && m.Response && m.OpCode == 0 && m.ID == binary.BigEndian.Uint16(query) && len(m.Questions) == 1 &&
		m.Questions[0].Type == q.Type && m.Questions[0].Class == q.Class && same(m.Questions[0].Name, q.Name)
}

func same(a, b dnsmessage.Name) bool { return strings.EqualFold(a.String(), b.String()) }

func answer(m dnsmessage.Message, q dnsmessage.Question) (names []string, ttl time.Duration, err error) {
	if m.RCode != dnsmessage.RCodeSuccess && m.RCode != dnsmessage.RCodeNameError {
		return nil, 0, errDNS
	}
	if !m.Authoritative {
		return nil, defaultTTL, nil // not one of its own zones
	}
	owner, ttl := q.Name, keep
	shorten := func(seconds uint32) { ttl = min(ttl, time.Duration(seconds)*time.Second) }
	for range m.Answers { // follow aliases, such as those of a small delegated network
		next := owner
		for _, r := range m.Answers {
			if c, ok := r.Body.(*dnsmessage.CNAMEResource); ok && same(r.Header.Name, owner) {
				next = c.CNAME
				shorten(r.Header.TTL)
				break
			}
		}
		if same(next, owner) {
			break
		}
		owner = next
	}
	for _, r := range m.Answers {
		if p, ok := r.Body.(*dnsmessage.PTRResource); ok && same(r.Header.Name, owner) {
			names = append(names, p.PTR.String())
			shorten(r.Header.TTL)
		}
	}
	if len(names) > 0 {
		return names, ttl, nil
	}
	ttl = min(ttl, defaultTTL)
	for _, r := range m.Authorities {
		if soa, ok := r.Body.(*dnsmessage.SOAResource); ok {
			ttl = keep
			shorten(min(r.Header.TTL, soa.MinTTL))
		}
	}
	return nil, ttl, nil
}
