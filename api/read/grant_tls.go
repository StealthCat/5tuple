package read

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"io"
	"net"
	"os"
	"path/filepath"
	"time"
)

const grantClientURI = "urn:5tuple:lab:grant-client"

// No grant mounts or startup dependency. Only the API's own disposable
// identity and the grant service's issuer are read, afresh for every check.
func labGrant() grantCheck {
	return grantClient{
		identity: func() (*tls.Config, error) { return grantIdentity("/run/grant-client") },
		dial:     (&net.Dialer{}).DialContext,
	}.check
}

func credential(path string) ([]byte, error) {
	const limit = 64 << 10
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > limit {
		return nil, unavailable
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, unavailable
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || len(b) > limit || len(b) == 0 {
		return nil, unavailable
	}
	return b, nil
}

func grantIdentity(dir string) (*tls.Config, error) {
	ca, e := credential(filepath.Join(dir, "server_ca"))
	if e != nil {
		return nil, unavailable
	}
	cert, e := credential(filepath.Join(dir, "cert"))
	if e != nil {
		return nil, unavailable
	}
	key, e := credential(filepath.Join(dir, "key"))
	if e != nil {
		return nil, unavailable
	}
	defer clear(key)
	return grantTLS(ca, cert, key)
}

func grantTLS(ca, cert, key []byte) (*tls.Config, error) {
	block, rest := pem.Decode(ca)
	if block == nil || block.Type != "CERTIFICATE" || len(bytes.TrimSpace(rest)) != 0 || !bytes.HasPrefix(ca, []byte("-----BEGIN CERTIFICATE-----")) {
		return nil, unavailable
	}
	root, e := x509.ParseCertificate(block.Bytes)
	if e != nil || !root.IsCA || root.CheckSignatureFrom(root) != nil {
		return nil, unavailable
	}
	pair, e := tls.X509KeyPair(cert, key)
	if e != nil || len(pair.Certificate) != 1 {
		return nil, unavailable
	}
	leaf, e := x509.ParseCertificate(pair.Certificate[0])
	if e != nil || !grantLeaf(leaf, x509.ExtKeyUsageClientAuth) || len(leaf.DNSNames) != 0 || len(leaf.URIs) != 1 || leaf.URIs[0].String() != grantClientURI || leaf.CheckSignatureFrom(root) == nil {
		return nil, unavailable
	}
	pool := x509.NewCertPool()
	pool.AddCert(root)
	return &tls.Config{Certificates: []tls.Certificate{pair}, RootCAs: pool, ServerName: "grant",
		MinVersion: tls.VersionTLS13, MaxVersion: tls.VersionTLS13, SessionTicketsDisabled: true,
		VerifyConnection: func(state tls.ConnectionState) error {
			if state.DidResume || len(state.VerifiedChains) != 1 || len(state.VerifiedChains[0]) != 2 || !state.VerifiedChains[0][1].Equal(root) {
				return unavailable
			}
			peer := state.VerifiedChains[0][0]
			if !grantLeaf(peer, x509.ExtKeyUsageServerAuth) || len(peer.URIs) != 0 || len(peer.DNSNames) != 1 || peer.DNSNames[0] != "grant" {
				return unavailable
			}
			return nil
		}}, nil
}

func grantLeaf(cert *x509.Certificate, purpose x509.ExtKeyUsage) bool {
	now := time.Now()
	return !cert.IsCA && !now.Before(cert.NotBefore) && now.Before(cert.NotAfter) && len(cert.IPAddresses) == 0 && len(cert.EmailAddresses) == 0 &&
		len(cert.ExtKeyUsage) == 1 && cert.ExtKeyUsage[0] == purpose && len(cert.UnknownExtKeyUsage) == 0
}
