package read

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/url"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

type authority struct {
	cert  *x509.Certificate
	key   ed25519.PrivateKey
	roots *x509.CertPool
}

func sign(t *testing.T, tmpl, ca *x509.Certificate, pub ed25519.PublicKey, key ed25519.PrivateKey) *x509.Certificate {
	der, e := x509.CreateCertificate(rand.Reader, tmpl, ca, pub, key)
	if e != nil {
		t.Fatal(e)
	}
	cert, e := x509.ParseCertificate(der)
	if e != nil {
		t.Fatal(e)
	}
	return cert
}
func newCA(t *testing.T, name string) authority {
	pub, key, e := ed25519.GenerateKey(rand.Reader)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { clear(key) })
	root := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: name}, NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(10 * time.Minute), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	cert := sign(t, root, root, pub, key)
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	return authority{cert, key, pool}
}
func (a authority) issue(t *testing.T, usage x509.ExtKeyUsage, change func(*x509.Certificate)) tls.Certificate {
	pub, key, e := ed25519.GenerateKey(rand.Reader)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { clear(key) })
	id, e := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	if e != nil {
		t.Fatal(e)
	}
	leaf := &x509.Certificate{SerialNumber: id, NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(5 * time.Minute), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{usage}}
	if usage == x509.ExtKeyUsageClientAuth {
		u, err := url.Parse(grantClientURI)
		must(t, err)
		leaf.URIs = []*url.URL{u}
	} else {
		leaf.DNSNames = []string{"grant"}
	}
	if change != nil {
		change(leaf)
	}
	cert := sign(t, leaf, a.cert, pub, a.key)
	return tls.Certificate{Certificate: [][]byte{cert.Raw}, PrivateKey: key, Leaf: cert}
}

func pemCert(c *x509.Certificate) []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.Raw})
}
func testIdentity(t *testing.T, ca []byte, leaf tls.Certificate) (*tls.Config, error) {
	der, e := x509.MarshalPKCS8PrivateKey(leaf.PrivateKey)
	must(t, e)
	defer clear(der)
	key := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	defer clear(key)
	cfg, e := grantTLS(ca, pemCert(leaf.Leaf), key)
	if e == nil {
		t.Cleanup(func() { clear(cfg.Certificates[0].PrivateKey.(ed25519.PrivateKey)) })
	}
	return cfg, e
}

// A fresh in-memory connection per question, with no listener, disk keys or session tickets.
type grantPeer struct {
	client, server       *tls.Config
	lookup, answer, tail time.Duration
	fault                string
}

func peers(t *testing.T) grantPeer {
	srv, api := newCA(t, "service"), newCA(t, "api")
	cfg, e := testIdentity(t, pemCert(srv.cert), api.issue(t, x509.ExtKeyUsageClientAuth, nil))
	must(t, e)
	return grantPeer{client: cfg, server: &tls.Config{Certificates: []tls.Certificate{srv.issue(t, x509.ExtKeyUsageServerAuth, nil)}, ClientCAs: api.roots, ClientAuth: tls.RequireAndVerifyClientCert, MinVersion: tls.VersionTLS13, SessionTicketsDisabled: true}}
}
func (p grantPeer) connect(t *testing.T) (grantCheck, chan bool) {
	done := make(chan bool, 1)
	g := grantClient{identity: func() (*tls.Config, error) { return p.client, nil }, dial: func(ctx context.Context, netw, addr string) (net.Conn, error) {
		if netw != "tcp" || addr != "grant:9443" {
			t.Fatal("unexpected destination")
		}
		time.Sleep(p.lookup)
		left, right := net.Pipe()
		go func() {
			complete := false
			defer func() { right.Close(); done <- complete }()
			right.SetDeadline(time.Now().Add(50 * time.Second))
			server := tls.Server(right, p.server)
			if server.Handshake() != nil {
				return
			}
			r := bufio.NewReader(server)
			q, err := r.ReadString('\n')
			if err != nil {
				return
			}
			nonce := strings.TrimSuffix(strings.TrimPrefix(q, "5tuple-grant 1 "), "\n")
			if len(nonce) != 32 || q != "5tuple-grant 1 "+nonce+"\n" {
				t.Error("bad question")
				return
			}
			time.Sleep(p.answer)
			if p.fault == "wrong nonce" {
				nonce = strings.Repeat("0", 32)
			}
			if p.fault == "deny" {
				if _, err = fmt.Fprintf(server, "{\"version\":1,\"nonce\":%q,\"revision\":0,\"generation\":\"\"}\n", nonce); err != nil {
					return
				}
			} else if p.fault != "refusal" {
				if _, err = fmt.Fprintf(server, "{\"version\":1,\"nonce\":%q,\"revision\":1,\"generation\":%q}\n", nonce, testID(1).generation); err != nil {
					return
				}
			}
			time.Sleep(p.tail)
			if p.fault == "bare EOF" || server.CloseWrite() != nil {
				return
			}
			if p.fault == "lost done" {
				return
			}
			data, err := io.ReadAll(r)
			complete = err == nil && string(data) == "5tuple-done 1 "+nonce+"\n"
		}()
		return left, nil
	}}
	return g.check, done
}

func TestGrantExchange(t *testing.T) {
	for _, tc := range []struct {
		name                               string
		lookup, answer, tail, caller, hold time.Duration
		allow, complete                    bool
	}{
		{"ok", 0, 0, 0, 0, 44 * time.Second, true, true},
		{"lost done", 0, 0, 0, 0, time.Second, true, false},
		{"over hold", 0, 0, 0, 0, 46 * time.Second, true, false},
		{"late total", 400 * time.Millisecond, 400 * time.Millisecond, 400 * time.Millisecond, 0, 0, false, false},
		{"short parent", 0, 300 * time.Millisecond, 0, 200 * time.Millisecond, 0, false, false},
		{"bare EOF", 0, 0, 0, 0, 0, false, false},
		{"wrong nonce", 0, 0, 0, 0, 0, false, false},
		{"refusal", 0, 0, 0, 0, 0, false, false},
		{"no client auth", 0, 0, 0, 0, 0, false, false},
		{"old TLS", 0, 0, 0, 0, 0, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := peers(t)
				p.lookup, p.answer, p.tail, p.fault = tc.lookup, tc.answer, tc.tail, tc.name
				if tc.name == "no client auth" {
					p.server.ClientAuth = tls.NoClientCert
				}
				if tc.name == "old TLS" {
					p.server.MinVersion = tls.VersionTLS12
					p.server.MaxVersion = tls.VersionTLS12
				}
				check, done := p.connect(t)
				ctx := t.Context()
				if tc.caller != 0 {
					var cancel context.CancelFunc
					ctx, cancel = context.WithTimeout(ctx, tc.caller)
					defer cancel()
				}
				start := time.Now()
				h, e := check(ctx)
				if (e == nil) != tc.allow || time.Since(start) > time.Second || tc.caller != 0 && time.Since(start) > tc.caller {
					t.Fatal("exchange")
				}
				if h != nil {
					if h.id.revision != 1 || h.id.generation != testID(1).generation || h.id.policyBound {
						t.Fatal("wrong binding")
					}
					time.Sleep(tc.hold)
					if (h.finish(true) == nil) != tc.complete || h.finish(true) == nil {
						t.Fatal("completion")
					}
				}
				if <-done != tc.complete {
					t.Fatal("wrong completion on original connection")
				}
			})
		})
	}
}

func TestGrantIdentities(t *testing.T) {
	api, server, unknown := newCA(t, "api"), newCA(t, "service"), newCA(t, "other")
	const client = x509.ExtKeyUsageClientAuth
	const service = x509.ExtKeyUsageServerAuth
	ca := pemCert(server.cert)
	good := api.issue(t, client, nil)
	for _, bad := range [][]byte{nil, append(pemCert(server.cert), ca...), pemCert(api.cert)} {
		if _, e := testIdentity(t, bad, good); e == nil {
			t.Fatal("issuer confusion")
		}
	}
	for _, change := range []func(*x509.Certificate){
		func(c *x509.Certificate) { c.URIs[0].Opaque = "5tuple:lab:grant-disable" },
		func(c *x509.Certificate) { c.ExtKeyUsage = []x509.ExtKeyUsage{service} },
		func(c *x509.Certificate) { c.DNSNames = []string{"grant"} },
		func(c *x509.Certificate) { c.NotAfter = time.Now().Add(-time.Second) },
	} {
		if _, e := testIdentity(t, ca, api.issue(t, client, change)); e == nil {
			t.Fatal("wrong client identity")
		}
	}
	cfg, e := testIdentity(t, ca, good)
	must(t, e)
	for name, change := range map[string]func(*x509.Certificate){
		"other issuer": nil,
		"wrong name":   func(c *x509.Certificate) { c.DNSNames = []string{"other"} },
		"case":         func(c *x509.Certificate) { c.DNSNames = []string{"Grant"} },
		"alias":        func(c *x509.Certificate) { c.DNSNames = []string{"grant", "grant"} },
		"IP":           func(c *x509.Certificate) { c.IPAddresses = []net.IP{net.ParseIP("192.0.2.1")} },
		"URI":          func(c *x509.Certificate) { c.URIs = good.Leaf.URIs },
		"both":         func(c *x509.Certificate) { c.ExtKeyUsage = []x509.ExtKeyUsage{client, service} },
		"none":         func(c *x509.Certificate) { c.ExtKeyUsage = nil },
		"expired":      func(c *x509.Certificate) { c.NotAfter = time.Now().Add(-time.Second) },
		"future":       func(c *x509.Certificate) { c.NotBefore = time.Now().Add(time.Minute) },
		"CA":           func(c *x509.Certificate) { c.IsCA = true; c.BasicConstraintsValid = true },
	} {
		t.Run(name, func(t *testing.T) {
			signer := server
			if change == nil {
				signer = unknown
			}
			p := grantPeer{client: cfg, server: &tls.Config{Certificates: []tls.Certificate{signer.issue(t, service, change)}, ClientCAs: api.roots, ClientAuth: tls.RequireAndVerifyClientCert, SessionTicketsDisabled: true}}
			check, done := p.connect(t)
			if _, e := check(t.Context()); e == nil || <-done {
				t.Fatal("wrong server")
			}
		})
	}
	if _, e := grantIdentity(t.TempDir()); e == nil {
		t.Fatal("empty identity")
	}
}
