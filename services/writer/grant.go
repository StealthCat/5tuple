package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"time"
)

// The grant service says whether detail may be used right now. Each program that depends
// on it has an identity that serves only its own questions. The contract and its cases
// are in testdata/grant. For disposable labs with synthetic data only.

const (
	liveEnv      = "FLOWWATCH_DETAIL_LIVE"   // the live folder, on a temporary file system
	grantEnv     = "FLOWWATCH_GRANT_ADDRESS" // where the service listens
	grantKeysEnv = "FLOWWATCH_GRANT_KEYS"    // instead of the folder in /run
	grantAddress = "grant:9443"              // unless grantEnv says otherwise
	grantName    = "grant"                   // in the service's certificate
	grantTime    = time.Second               // for a question, from the name lookup to the end of the answer
	holdTime     = 45 * time.Second          // for an API answer, from admission to its completion
	maxPlaces    = 16                        // in all, including unidentified connections
	maxUnknown   = 6                         // of them, until the handshake is complete
	admission    = "admission.lock"          // shared by every API answer, exclusive for a drain
	maxRevision  = uint64(1)<<63 - 1         // of an opt-in, so that a withdrawal always has a higher one
)

// A role is one program with its own issuer, name, folder and questions.
type role struct {
	name, dir, trust string
	places           int
	questions        map[string]string // and how the answer begins
}

const askGrant, askDrained, askPrepared, askActive, askStore, askPromote = "5tuple-grant", "5tuple-drained", "5tuple-prepared", "5tuple-active", "5tuple-store", "5tuple-promote"

var (
	roleAPI      = &role{"urn:5tuple:lab:grant-client", "/run/grant-client", "client_ca", 6, map[string]string{askGrant: ""}}
	roleDisable  = &role{"urn:5tuple:lab:grant-disable", "/run/grant-disable", "disable_ca", 1, map[string]string{askDrained: "5tuple-witness"}}
	roleEnable   = &role{"urn:5tuple:lab:grant-enable", "/run/grant-enable", "enable_ca", 1, map[string]string{askPrepared: "5tuple-ready", askActive: "5tuple-serving"}}
	roleWriter   = &role{"urn:5tuple:lab:grant-ingest", "/run/grant-ingest", "ingest_ca", 1, map[string]string{askStore: "5tuple-storing"}}
	roleMaintain = &role{"urn:5tuple:lab:grant-maintain", "/run/grant-maintain", "maintain_ca", 1, map[string]string{askPromote: "5tuple-promoting"}}
	grantRoles   = []*role{roleAPI, roleDisable, roleEnable, roleWriter, roleMaintain}
)

// errNotGranted covers a refusal and an unreachable service alike. Neither permits anything.
var errNotGranted = errors.New("the grant service did not confirm this")

// authority asks the grant service one question about one generation or preparation.
type authority func(ctx context.Context, question, id string) error

// material returns a file with a key or certificate. It is read anew for every question.
type material func(name string) ([]byte, error)

func folder(dir string) material {
	return func(name string) ([]byte, error) {
		f, err := os.Open(filepath.Join(dir, name))
		if err != nil {
			return nil, err
		}
		defer f.Close()
		return io.ReadAll(io.LimitReader(f, 1<<16))
	}
}

func grantFolder(standard string) material {
	if dir := os.Getenv(grantKeysEnv); dir != "" {
		standard = dir
	}
	return folder(standard)
}

func grantFromEnv(r *role) authority { return asking(r, grantAddr(), grantFolder(r.dir)) }

func proofsFromEnv(r *role) prover { return proving(r, grantAddr(), grantFolder(r.dir)) }

func grantAddr() string {
	if addr := os.Getenv(grantEnv); addr != "" {
		return addr
	}
	return grantAddress
}

// asking returns an authority with the identity of one role.
func asking(r *role, addr string, files material) authority {
	return func(ctx context.Context, question, id string) error {
		answers, ok := r.questions[question]
		if !ok || answers == "" || !isHash(id) {
			return errNotGranted
		}
		tail := " 1 " + newAttempt() + " " + id + "\n"
		// Only the exact answer counts.
		b, err := askOnce(ctx, addr, files, question+tail)
		if err == nil && b != answers+tail {
			err = errNotGranted
		}
		return err
	}
}

func newAttempt() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b) // never fails
	return hex.EncodeToString(b)
}

// askOnce sends one question and returns everything until the orderly end of the stream.
// Nothing at all is a refusal. Without that end, it fails.
func askOnce(ctx context.Context, addr string, files material, question string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, grantTime)
	defer cancel()
	conf, err := clientTLS(files)
	if err != nil {
		return "", errors.Join(errNotGranted, errors.New("the lab identity for the grant service is missing or invalid"))
	}
	raw, err := (&net.Dialer{}).DialContext(ctx, "tcp", addr)
	if err != nil {
		return "", errNotGranted
	}
	defer raw.Close()
	stop := context.AfterFunc(ctx, func() { raw.Close() })
	defer stop()
	c := tls.Client(strict{raw}, conf)
	if _, err := c.Write([]byte(question)); err != nil {
		return "", errNotGranted
	}
	b, err := io.ReadAll(io.LimitReader(c, 129))
	if err != nil || ctx.Err() != nil {
		err = errNotGranted
	}
	// The service frees its place before it closes the connection. Without waiting for
	// that, the next question of this role could find the place still taken. A service that
	// closes late changes nothing about the answer, but the end of the caller's time does.
	_ = raw.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
	_, _ = io.Copy(io.Discard, io.LimitReader(raw, 1<<10))
	if ctx.Err() != nil {
		return "", errNotGranted
	}
	return string(b), err
}

// strict makes a stream that just breaks off an error. By itself, crypto/tls accepts that
// as the end.
type strict struct{ net.Conn }

var errBroke = errors.New("the stream broke off")

func (c strict) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	if err == io.EOF {
		err = errBroke
	}
	return n, err
}

var hash = regexp.MustCompile(`^[0-9a-f]{64}$`)

func isHash(s string) bool { return hash.MatchString(s) }

func hashOf(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// issuer reads a file that must hold exactly one issuer.
func issuer(b []byte) (*x509.Certificate, error) {
	block, rest := pem.Decode(b)
	if block == nil || block.Type != "CERTIFICATE" {
		return nil, errors.New("no certificate")
	}
	if more, _ := pem.Decode(rest); more != nil {
		return nil, errTwoIssuers
	}
	c, err := x509.ParseCertificate(block.Bytes)
	if err != nil || !c.IsCA {
		return nil, errors.New("not an issuer")
	}
	return c, nil
}

var errTwoIssuers = errors.New("more than one issuer in a file")

func identity(files material) (tls.Certificate, error) {
	cert, err := files("cert")
	if err != nil {
		return tls.Certificate{}, err
	}
	key, err := files("key")
	if err != nil {
		return tls.Certificate{}, err
	}
	defer clear(key)
	return tls.X509KeyPair(cert, key)
}

func clientTLS(files material) (*tls.Config, error) {
	b, err := files("server_ca")
	if err != nil {
		return nil, err
	}
	ca, err := issuer(b)
	if err != nil {
		return nil, err
	}
	own, err := identity(files)
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	pool.AddCert(ca)
	return &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{own}, RootCAs: pool, ServerName: grantName, SessionTicketsDisabled: true,
		VerifyConnection: func(s tls.ConnectionState) error {
			if s.DidResume || !issuedBy(s.PeerCertificates, ca, x509.ExtKeyUsageServerAuth) || !onlyDNS(s.PeerCertificates[0], grantName) {
				return errNotGranted
			}
			return nil
		}}, nil
}

// issuedBy says that a valid certificate comes directly from this issuer and serves only
// this purpose.
func issuedBy(peer []*x509.Certificate, ca *x509.Certificate, use x509.ExtKeyUsage) bool {
	if len(peer) == 0 || ca == nil {
		return false
	}
	c, pool := peer[0], x509.NewCertPool()
	pool.AddCert(ca)
	chains, err := c.Verify(x509.VerifyOptions{Roots: pool, KeyUsages: []x509.ExtKeyUsage{use}})
	return err == nil && len(chains) == 1 && len(chains[0]) == 2 && !c.IsCA && len(c.ExtKeyUsage) == 1 && c.ExtKeyUsage[0] == use && len(c.UnknownExtKeyUsage) == 0
}

func onlyDNS(c *x509.Certificate, name string) bool {
	return len(c.DNSNames) == 1 && c.DNSNames[0] == name && len(c.URIs)+len(c.IPAddresses)+len(c.EmailAddresses) == 0
}

func onlyURI(c *x509.Certificate, name string) bool {
	return len(c.URIs) == 1 && c.URIs[0].String() == name && len(c.DNSNames)+len(c.IPAddresses)+len(c.EmailAddresses) == 0
}

// trustFrom returns the issuer of each role. A role without a valid one is refused later.
// Two roles may never share one, or either could act as the other.
func trustFrom(files material) (map[*role]*x509.Certificate, error) {
	trust := map[*role]*x509.Certificate{}
	for _, r := range grantRoles {
		b, err := files(r.trust)
		if err != nil {
			continue
		}
		ca, err := issuer(b)
		if errors.Is(err, errTwoIssuers) {
			return nil, err
		} else if err != nil {
			continue
		}
		for _, other := range trust {
			if bytes.Equal(other.RawSubjectPublicKeyInfo, ca.RawSubjectPublicKeyInfo) {
				return nil, errors.New("two roles share an issuer")
			}
		}
		trust[r] = ca
	}
	return trust, nil
}

func identify(trust map[*role]*x509.Certificate, peer []*x509.Certificate) *role {
	for _, r := range grantRoles {
		if ca := trust[r]; ca != nil && issuedBy(peer, ca, x509.ExtKeyUsageClientAuth) && onlyURI(peer[0], r.name) {
			return r
		}
	}
	return nil
}

func serverTLS(files material) (*tls.Config, map[*role]*x509.Certificate, error) {
	own, err := identity(files)
	if err != nil {
		return nil, nil, errors.New("the grant service needs its certificate and key")
	}
	trust, err := trustFrom(files)
	if err != nil {
		return nil, nil, err
	}
	// The issuers are checked per role in VerifyConnection, never as one common list.
	return &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{own}, ClientAuth: tls.RequireAnyClientCert, SessionTicketsDisabled: true,
		VerifyConnection: func(s tls.ConnectionState) error {
			if s.DidResume || identify(trust, s.PeerCertificates) == nil {
				return errNotGranted
			}
			return nil
		}}, trust, nil
}
