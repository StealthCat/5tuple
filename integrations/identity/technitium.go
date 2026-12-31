package identity

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"runtime"
	"strings"
	"time"
)

// Technitium reads the lease list of a Technitium DNS Server.
type Technitium struct {
	url    string
	token  string
	zone   *time.Location
	client *http.Client
}

type TechnitiumConfig struct {
	Server netip.AddrPort // private or loopback; the only place this ever connects to
	Name   string         // the host name in its certificate; empty means HTTP, on loopback only
	CA     *x509.CertPool // for a private certificate authority
	Token  string         // of a user that has only the "DhcpServer: View" permission
	// Zone applies to lease times without a UTC offset. Without it those leases are ignored,
	// because a wrong guess would name the wrong device.
	Zone *time.Location
}

const (
	maxBody   = 4 << 20
	maxLeases = 10000
)

var errLeases = errors.New("lease source unavailable")

func NewTechnitium(c TechnitiumConfig) (*Technitium, error) {
	if !private(c.Server) {
		return nil, errors.New("the lease server must be a private or loopback IP address and port")
	}
	base := "http://" + c.Server.String()
	if c.Name != "" {
		if cleanName(c.Name) == "" {
			return nil, errors.New("the server name must be a host name")
		}
		base = "https://" + cleanName(c.Name)
	} else if !c.Server.Addr().IsLoopback() {
		return nil, errors.New("a lease server on the network needs HTTPS and its server name")
	}
	if c.Token == "" || strings.ContainsFunc(c.Token, func(r rune) bool { return r <= ' ' || r > '~' }) {
		return nil, errors.New("the lease server needs a token")
	}
	return &Technitium{url: base + "/api/dhcp/leases/list", token: c.Token, zone: c.Zone, client: &http.Client{
		// No proxy, no redirect and no name lookup, so the token and the leases stay on this path.
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "tcp", c.Server.String())
			},
			TLSClientConfig:        &tls.Config{RootCAs: c.CA, MinVersion: tls.VersionTLS12},
			MaxResponseHeaderBytes: 64 << 10,
			IdleConnTimeout:        time.Minute,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

// ReadToken reads a token file that only its owner can access.
func ReadToken(path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", errors.New("cannot read the token file")
	}
	if !info.Mode().IsRegular() || info.Size() > 4096 || runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		return "", errors.New("the token file must be a small file that only its owner can access")
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "", errors.New("cannot read the token file")
	}
	return strings.TrimSpace(string(b)), nil
}

// Leases sends the one request this type can make.
func (t *Technitium) Leases(ctx context.Context) ([]Lease, error) {
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, t.url, nil)
	if err != nil {
		return nil, errLeases
	}
	r.Header.Set("Authorization", "Bearer "+t.token)
	res, err := t.client.Do(r)
	if err != nil {
		return nil, errLeases
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, maxBody+1))
	if err != nil || res.StatusCode != http.StatusOK || len(b) > maxBody {
		return nil, errLeases
	}
	var body struct {
		Status   string
		Response *struct {
			Leases *[]struct {
				HardwareAddress, ClientIdentifier, Address, HostName string
				LeaseObtained, LeaseExpires                          string
			}
		}
	}
	if json.Unmarshal(b, &body) != nil || body.Status != "ok" || body.Response == nil || body.Response.Leases == nil || len(*body.Response.Leases) > maxLeases {
		return nil, errLeases
	}
	var out []Lease
	for _, x := range *body.Response.Leases {
		a, err := netip.ParseAddr(x.Address)
		from, ok1 := t.time(x.LeaseObtained)
		to, ok2 := t.time(x.LeaseExpires)
		if err != nil || !ok1 || !ok2 {
			continue
		}
		device := "mac " + strings.ToLower(x.HardwareAddress)
		if x.HardwareAddress == "" {
			if device = ""; x.ClientIdentifier != "" {
				device = "id " + strings.ToLower(x.ClientIdentifier)
			}
		}
		out = append(out, Lease{Address: a, Device: device, Name: x.HostName, From: from, To: to})
	}
	return out, nil
}

func (t *Technitium) time(s string) (time.Time, bool) {
	if v, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return v, true
	}
	if t.zone != nil {
		for _, layout := range []string{"01/02/2006 15:04:05", "2006-01-02T15:04:05"} {
			if v, err := time.ParseInLocation(layout, s, t.zone); err == nil {
				return v, true
			}
		}
	}
	return time.Time{}, false
}
