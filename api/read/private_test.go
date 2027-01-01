package read

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestStorageTrust(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil || r.URL.Path != "/" {
			t.Error("redirect followed or no TLS")
		}
		calls.Add(1)
		http.Redirect(w, r, "/blocked", http.StatusTemporaryRedirect)
	}))
	server.Config.ErrorLog = log.New(io.Discard, "", 0)
	server.StartTLS()
	defer server.Close()
	roots := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	for _, s := range []string{"http://10.1.0.2:8123", "http://db:8123", "https://192.0.2.1:443", "https://[::]:8443", "https://user:pw@db:8443", "https://db:8443/?query=x", "https://db:0", "https://db:99999"} {
		for _, ca := range [][]byte{nil, roots} {
			if _, err := NewClickHouseWithCA(s, "reader", "fixture", 24*time.Hour, ca); err == nil {
				t.Fatal("untrusted endpoint")
			}
		}
	}
	for _, ca := range [][]byte{nil, []byte("invalid")} {
		if _, err := NewClickHouseWithCA("https://db:8443", "reader", "fixture", 24*time.Hour, ca); err == nil {
			t.Fatal("missing CA")
		}
	}
	for _, addr := range []string{"10.1.0.2:8443", "[fd00::2]:8443"} {
		must(t, checkDestination(addr, false))
	}
	for _, addr := range []string{"192.0.2.1:8443", "[2001:db8::1]:8443", "127.0.0.1:8443", "169.254.0.1:8443", "0.0.0.0:8443"} {
		if checkDestination(addr, false) == nil {
			t.Fatal("nonprivate DNS destination")
		}
	}
	for _, mode := range []string{"wrong-root", "wrong-name", "redirect"} {
		c, err := NewClickHouseWithCA(server.URL, "reader", "fixture", 24*time.Hour, roots)
		must(t, err)
		c.grant = fakeGrant(fixtureRevision)
		tr := c.client.Transport.(*http.Transport)
		switch mode {
		case "wrong-name":
			tr.TLSClientConfig.ServerName = "wrong.invalid"
		case "wrong-root":
			tr.TLSClientConfig.RootCAs = x509.NewCertPool()
		}
		if tr.TLSClientConfig.MinVersion < tls.VersionTLS12 || tr.TLSClientConfig.InsecureSkipVerify {
			t.Fatal("TLS validation disabled")
		}
		ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
		_, err = c.read(ctx, source, request{Range: span{time.Now().Add(-time.Hour), time.Now()}}, testID(1))
		cancel()
		tr.CloseIdleConnections()
		if err != unavailable {
			t.Fatal("expected redacted storage rejection")
		}
		if mode != "redirect" && calls.Load() != 0 {
			t.Fatal("unverified TLS reached handler")
		}
	}
	if calls.Load() != 1 {
		t.Fatal("expected one authenticated request and no redirect")
	}
}
