package notifications

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"path"
	"regexp"
	"strings"
)

// Credential reads the current bearer token from a protected source. The
// provider must respect cancellation. Its errors never enter delivery status.
type Credential func(context.Context) (string, error)

type dialFunc func(context.Context, string, string) (net.Conn, error)

type webhook struct {
	endpoint   string
	transport  *http.Transport
	credential Credential
}

// Keep secret destinations out of routine formatting as well as JSON.
func (Policy) String() string     { return "notification policy (redacted)" }
func (p Policy) GoString() string { return p.String() }

var (
	shared    = netip.MustParsePrefix("100.64.0.0/10")
	globalV6  = netip.MustParsePrefix("2000::/3")
	sixToFour = netip.MustParsePrefix("2002::/16")
	teredo    = netip.MustParsePrefix("2001::/32")
	hostLabel = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	route     = regexp.MustCompile(`^/[A-Za-z0-9_./-]+$`)
	bearer    = regexp.MustCompile(`^[A-Za-z0-9._~+/-]+=*$`)
)

// Require canonical HTTPS on port 443 with a plain path. Match exactly, never
// by suffix or prefix. Query, fragment, userinfo and escapes are not accepted.
func approved(p Policy) (string, netip.Addr, bool) {
	ip := p.Allowlist[p.Destination]
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.Is4In6() || ip.Zone() != "" ||
		shared.Contains(ip) || (ip.Is6() && (!globalV6.Contains(ip) || sixToFour.Contains(ip) || teredo.Contains(ip))) {
		return "", netip.Addr{}, false
	}
	u, err := url.Parse(p.Destination)
	if err != nil || !route.MatchString(u.Path) || path.Clean(u.Path) != u.Path ||
		p.Destination != "https://"+u.Hostname()+u.Path {
		return "", netip.Addr{}, false
	}
	host := u.Hostname()
	if len(host) > 253 || !strings.Contains(host, ".") || net.ParseIP(host) != nil {
		return "", netip.Addr{}, false
	}
	for _, label := range strings.Split(host, ".") {
		if !hostLabel.MatchString(label) {
			return "", netip.Addr{}, false
		}
	}
	return host, ip, true
}

// Capture the administrator's numerical address once. No resolver, proxy or
// redirect gets to select the destination. TLS still authenticates the hostname.
func newWebhook(host string, ip netip.Addr, endpoint string, read Credential, dial dialFunc) *webhook {
	address := netip.AddrPortFrom(ip, 443).String()
	transport := &http.Transport{
		TLSClientConfig:        &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12},
		DisableKeepAlives:      true,
		MaxResponseHeaderBytes: 8192,
		DialContext: func(ctx context.Context, network, target string) (net.Conn, error) {
			if target != net.JoinHostPort(host, "443") {
				return nil, errors.New("destination denied")
			}
			return dial(ctx, "tcp", address)
		},
	}
	return &webhook{endpoint, transport, read}
}

func (w *webhook) post(ctx context.Context, body []byte, token string) int {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, w.endpoint, bytes.NewReader(body))
	if err != nil {
		return 0
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	// RoundTrip never follows Location. Discard response bodies and diagnostics.
	resp, err := w.transport.RoundTrip(req)
	if err != nil {
		return 0
	}
	resp.Body.Close()
	return resp.StatusCode
}
