// Package unifi reads names, uplink devices and networks from a UniFi Network controller. It
// only ever sends GET requests, is off by default, and keeps everything in memory for minutes.
package unifi

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Reason is the only thing said about a failure. It never holds server text.
type Reason string

const (
	OK          Reason = ""
	Auth        Reason = "auth"         // 401: the key is wrong or revoked
	Denied      Reason = "denied"       // 403: the key may not read this
	RateLimited Reason = "rate_limited" // 429
	Schema      Reason = "schema"       // an answer without the expected shape
	TooLarge    Reason = "too_large"
	Unreachable Reason = "unreachable" // network, TLS, redirect, 5xx or time limit
	Canceled    Reason = "canceled"    // the caller left during a read
)

type failure struct {
	reason Reason
	wait   time.Duration // from Retry-After, 0 if absent
}

func (f *failure) Error() string { return "unifi inventory: " + string(f.reason) }

type Config struct {
	Server netip.AddrPort // private or loopback; the only place this connects to
	Name   string         // the host name in its certificate
	CA     *x509.CertPool
	Key    string `json:"-"` // of an admin with view-only rights
	Site   string // the site's UUID

	dial func(ctx context.Context, address string) (net.Conn, error)
}

// Format keeps the key out of every print and log.
func (Config) Format(s fmt.State, _ rune) { io.WriteString(s, "unifi.Config") }

const (
	// The default in Ubiquiti's reference. No larger page is confirmed. The controller may give
	// smaller ones.
	pageSize = 25
	// The rest are our own bounds. Ubiquiti's limits for a local controller are not confirmed.
	maxBody     = 4 << 20
	maxClients  = maxRequests * pageSize // more can never be read
	maxNetworks = 50
	maxDevices  = 1000
	maxRequests = 90 // for one whole refresh, whatever it reads
)

var uuid = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)
var host = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]{0,251}[a-z0-9])?$`)

type controller struct {
	base, key string
	http      *http.Client
}

func newController(c Config) (*controller, error) {
	ip := c.Server.Addr()
	switch {
	case c.Server.Port() == 0 || ip.Zone() != "" || ip.Is4In6() || !ip.IsPrivate() && !ip.IsLoopback():
		return nil, errors.New("the controller must be a private or loopback IP address and port")
	case !host.MatchString(c.Name):
		return nil, errors.New("the controller needs the host name in its certificate")
	case !uuid.MatchString(c.Site):
		return nil, errors.New("the site must be a UUID")
	case c.Key == "" || strings.ContainsFunc(c.Key, func(r rune) bool { return r <= ' ' || r > '~' }):
		return nil, errors.New("the controller needs a key")
	}
	if c.dial == nil {
		c.dial = func(ctx context.Context, address string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "tcp", address)
		}
	}
	return &controller{base: "https://" + c.Name + "/proxy/network/integration/v1/sites/" + c.Site, key: c.Key, http: &http.Client{
		Transport: &http.Transport{ // no proxy and no name lookup
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return c.dial(ctx, c.Server.String())
			},
			TLSClientConfig:        &tls.Config{RootCAs: c.CA, MinVersion: tls.VersionTLS12},
			MaxResponseHeaderBytes: 64 << 10,
			// On a kept connection, Go sends a GET again by itself if the connection closes. Then
			// more requests than counted would go out.
			DisableKeepAlives: true,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

// get sends the only kind of request there is.
func (c *controller) get(ctx context.Context, budget *int, clock func() time.Time, path string, want map[string]any) error {
	if *budget--; *budget < 0 {
		return &failure{reason: TooLarge}
	}
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+path, nil)
	if err != nil {
		return &failure{reason: Unreachable}
	}
	r.Header.Set("X-API-KEY", c.key)
	r.Header.Set("Accept", "application/json")
	res, err := c.http.Do(r)
	if err != nil {
		return &failure{reason: Unreachable}
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized:
		return &failure{reason: Auth}
	case http.StatusForbidden:
		return &failure{reason: Denied}
	case http.StatusTooManyRequests:
		return &failure{RateLimited, retryAfter(res.Header.Get("Retry-After"), clock())}
	case http.StatusNotFound, http.StatusBadRequest:
		return &failure{reason: Schema} // the path or a parameter is not as expected
	default:
		return &failure{reason: Unreachable}
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, maxBody+1))
	if err != nil {
		return &failure{reason: Unreachable}
	}
	if len(b) > maxBody {
		return &failure{reason: TooLarge}
	}
	if !fields(b, want) {
		return &failure{reason: Schema}
	}
	return nil
}

// fields reads the wanted members of one JSON object. Unlike encoding/json on a struct, it takes
// only the exact spelling, and an object that gives a member twice is refused.
func fields(raw []byte, want map[string]any) bool {
	d := json.NewDecoder(bytes.NewReader(raw))
	if t, err := d.Token(); err != nil || t != json.Delim('{') {
		return false
	}
	seen := map[string]bool{}
	for d.More() {
		t, err := d.Token()
		name, ok := t.(string)
		var value json.RawMessage
		if err != nil || !ok || seen[name] || d.Decode(&value) != nil {
			return false
		}
		seen[name] = true
		if into := want[name]; into != nil && json.Unmarshal(value, into) != nil {
			return false
		}
	}
	if _, err := d.Token(); err != nil {
		return false
	}
	_, err := d.Token()
	return err == io.EOF // nothing may follow
}

func retryAfter(s string, now time.Time) time.Duration {
	if n, err := strconv.ParseUint(s, 10, 31); err == nil {
		return time.Duration(n) * time.Second
	}
	if t, err := http.ParseTime(s); err == nil {
		return max(0, t.Sub(now))
	}
	return 0
}

// list reads every page. The controller may lower the page size, but must then keep to it: each
// page is full or the last one. Otherwise entries could be missed unseen, so the read fails.
// whole is false if there was more than one page, or an entry was repeated or not as expected. What was read
// still counts, but a missing entry then proves nothing: if one leaves and one joins between two
// pages, an entry moves up unseen while the total stays.
func list[T any](ctx context.Context, c *controller, budget *int, clock func() time.Time, path string, limit int, parse func(json.RawMessage) (T, string, bool)) (out []T, whole bool, err error) {
	at, total, size, pages, seen, bad := 0, -1, 0, 0, map[string]int{}, 0
	for total < 0 || at < total {
		var p struct {
			Offset, Limit, Count, TotalCount *int
			Data                             *[]json.RawMessage
		}
		if err := c.get(ctx, budget, clock, fmt.Sprintf("%s?offset=%d&limit=%d", path, at, pageSize), map[string]any{"offset": &p.Offset, "limit": &p.Limit, "count": &p.Count, "totalCount": &p.TotalCount, "data": &p.Data}); err != nil {
			return nil, false, err
		}
		if p.Offset == nil || p.Limit == nil || p.Count == nil || p.TotalCount == nil || p.Data == nil || *p.Offset != at || *p.Count != len(*p.Data) || *p.TotalCount < 0 ||
			*p.Limit < 1 || *p.Limit > pageSize || size != 0 && *p.Limit != size {
			return nil, false, &failure{reason: Schema}
		}
		if *p.TotalCount > limit {
			return nil, false, &failure{reason: TooLarge}
		}
		size = *p.Limit
		pages++
		if len(*p.Data) != min(size, max(0, *p.TotalCount-at)) {
			return nil, false, &failure{reason: Schema}
		}
		total = *p.TotalCount
		for _, raw := range *p.Data {
			v, id, ok := parse(raw)
			if !ok {
				bad++
				continue
			}
			if i, dup := seen[id]; dup { // then another one may be missing
				out[i] = v
				bad++
				continue
			}
			seen[id] = len(out)
			out = append(out, v)
		}
		at += len(*p.Data)
	}
	if bad > 0 && len(out) == 0 {
		return nil, false, &failure{reason: Schema}
	}
	return out, pages == 1 && bad == 0, nil
}

type client struct {
	id, name, kind, uplink string
	address                netip.Addr // invalid if none was given
	connected              time.Time  // zero if none was given
}

func parseClient(raw json.RawMessage) (client, string, bool) {
	var x struct {
		ID, Type, Name                         *string
		IPAddress, UplinkDeviceID, ConnectedAt *string
	}
	if !fields(raw, map[string]any{"id": &x.ID, "type": &x.Type, "name": &x.Name, "ipAddress": &x.IPAddress, "uplinkDeviceId": &x.UplinkDeviceID, "connectedAt": &x.ConnectedAt}) ||
		x.ID == nil || !uuid.MatchString(*x.ID) || x.Type == nil || x.Name == nil {
		return client{}, "", false
	}
	c := client{id: *x.ID, name: clean(*x.Name)}
	switch *x.Type {
	case "WIRED", "WIRELESS", "VPN", "TELEPORT":
		c.kind = strings.ToLower(*x.Type)
	default:
		return client{}, "", false
	}
	if x.IPAddress != nil && *x.IPAddress != "" {
		a, err := netip.ParseAddr(*x.IPAddress)
		if err != nil || a.Zone() != "" {
			return client{}, "", false
		}
		c.address = a.Unmap()
	}
	if x.ConnectedAt != nil {
		t, err := time.Parse(time.RFC3339Nano, *x.ConnectedAt)
		if err != nil {
			return client{}, "", false
		}
		c.connected = t.UTC()
	}
	if x.UplinkDeviceID != nil && (c.kind == "wired" || c.kind == "wireless") {
		if !uuid.MatchString(*x.UplinkDeviceID) {
			return client{}, "", false
		}
		c.uplink = *x.UplinkDeviceID
	}
	return c, c.id, true
}

type network struct {
	id, name string
	vlan     int
	prefixes []netip.Prefix
}

func parseNetwork(raw json.RawMessage) (network, string, bool) {
	var x struct {
		ID, Name *string
		VlanID   *int
		Enabled  *bool
	}
	if !fields(raw, map[string]any{"id": &x.ID, "name": &x.Name, "vlanId": &x.VlanID, "enabled": &x.Enabled}) ||
		x.ID == nil || !uuid.MatchString(*x.ID) || x.Name == nil || x.Enabled == nil || x.VlanID == nil || *x.VlanID < 1 || *x.VlanID > 4094 {
		return network{}, "", false
	}
	n := network{id: *x.ID, name: clean(*x.Name), vlan: *x.VlanID}
	if !*x.Enabled {
		n.vlan = 0 // known, but not in use
	}
	return n, n.id, true
}

// subnets reads the address ranges of one network. A network may have none, such as one that
// another router serves. whole is false if a range was given in an unexpected form, and
// hidden is true if the network has IPv6 without saying which range, such as a delegated prefix.
func (c *controller) subnets(ctx context.Context, budget *int, clock func() time.Time, id string) (out []netip.Prefix, whole, hidden bool, err error) {
	type family struct {
		HostIPAddress           *string
		PrefixLength            *int
		AdditionalHostIPSubnets []string
	}
	var got *string
	var v4, v6 *json.RawMessage
	if err := c.get(ctx, budget, clock, "/networks/"+id, map[string]any{"id": &got, "ipv4Configuration": &v4, "ipv6Configuration": &v6}); err != nil {
		return nil, false, false, err
	}
	if got == nil || *got != id {
		return nil, false, false, &failure{reason: Schema}
	}
	whole = true
	// Each range must belong to the address family that it is given for.
	fits := func(a netip.Addr, raw *json.RawMessage) bool {
		return a.Is4() == (raw == v4) && !a.Is4In6() && a.Zone() == ""
	}
	add := func(p netip.Prefix, err error, raw *json.RawMessage) {
		if err != nil || p.Bits() == 0 || !fits(p.Addr(), raw) {
			whole = false
			return
		}
		out = append(out, p.Masked())
	}
	for _, raw := range []*json.RawMessage{v4, v6} {
		if raw == nil {
			continue
		}
		var f family
		if !fields(*raw, map[string]any{"hostIpAddress": &f.HostIPAddress, "prefixLength": &f.PrefixLength, "additionalHostIpSubnets": &f.AdditionalHostIPSubnets}) {
			whole = false
			continue
		}
		var a netip.Addr
		if f.HostIPAddress != nil {
			if a, err = netip.ParseAddr(*f.HostIPAddress); err != nil || !fits(a, raw) {
				whole = false
				continue
			}
		}
		if a.IsValid() && f.PrefixLength != nil {
			p, err := a.Prefix(*f.PrefixLength)
			add(p, err, raw)
		} else if raw == v4 {
			whole = false // both are required for IPv4
		} else {
			hidden = true
		}
		for _, s := range f.AdditionalHostIPSubnets {
			p, err := netip.ParsePrefix(s)
			add(p, err, raw)
		}
	}
	return out, whole, hidden, nil
}

func parseDevice(raw json.RawMessage) ([2]string, string, bool) {
	var x struct{ ID, Name *string }
	if !fields(raw, map[string]any{"id": &x.ID, "name": &x.Name}) || x.ID == nil || !uuid.MatchString(*x.ID) || x.Name == nil {
		return [2]string{}, "", false
	}
	return [2]string{*x.ID, clean(*x.Name)}, *x.ID, true
}

// clean makes free text safe to show on one line. It stays untrusted.
func clean(s string) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case r < ' ' || r >= 0x7f && r < 0xa0 || r == 0xfffd || r >= 0x200b && r <= 0x200f || r >= 0x2028 && r <= 0x202e || r >= 0x2060 && r <= 0x206f || r == 0xfeff:
			return -1
		}
		return r
	}, s)
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > 128 {
		s = string(r[:128])
	}
	return s
}
