package notifications

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"time"
)

// Mock owns its loopback listener. Configuration can only approve this exact
// endpoint. Neither the URL supplied by the caller nor any redirect is dialed.
type Mock struct {
	server    *httptest.Server
	transport *http.Transport
}

func NewMock(handler http.Handler) *Mock {
	if handler == nil {
		handler = http.NotFoundHandler()
	}
	server := httptest.NewUnstartedServer(handler)
	server.Config.ErrorLog = log.New(io.Discard, "", 0)
	server.StartTLS()
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	return &Mock{server: server, transport: &http.Transport{
		TLSClientConfig:        &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12},
		DisableKeepAlives:      true,
		MaxResponseHeaderBytes: 8192,
	}}
}

// Close retires the mock. Serialize it with dispatcher calls.
func (m *Mock) Close() {
	m.transport = nil
	m.server.Close()
}

func (m *Mock) URL() string { return m.server.URL + "/notify" }

func (m *Mock) allowed(p Policy) bool {
	return m != nil && m.server != nil && m.transport != nil &&
		p.Destination == m.URL() && slices.Contains(p.Allowlist, m.URL())
}

func (m *Mock) post(ctx context.Context, body []byte, generation uint64, remaining time.Duration) int {
	ctx, cancel := context.WithTimeout(ctx, min(remaining, 3*time.Second))
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.URL(), bytes.NewReader(body))
	if err != nil {
		return 0
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer synthetic-"+strconv.FormatUint(generation, 10))
	// One round trip, no redirect handling, cookies, proxy or response body logging.
	resp, err := m.transport.RoundTrip(req)
	if err != nil {
		return 0
	}
	resp.Body.Close()
	return resp.StatusCode
}
