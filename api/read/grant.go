package read

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net"
	"time"
)

const (
	grantAddress    = "grant:9443"
	exchangeLimit   = time.Second
	completionLimit = 45 * time.Second
)

// A binding is a comparison target only. Every authorization requires a
// fresh connection. Never use the previous answer to skip a check.
type grantID struct {
	revision   uint64
	generation string
	// The reviewed wire carries no attestation of start and retention.
	// Only synthetic test doubles currently provide bound decisions.
	policyBound bool
}

type grantCheck func(context.Context) (*grantHold, error)

type grantHold struct {
	id      grantID
	expires time.Time
	end     func(bool) error
}

func (h *grantHold) finish(complete bool) error {
	end := h.end
	h.end = nil
	if end == nil {
		return unavailable
	}
	return end(complete)
}

func (c *ClickHouse) acquire(ctx context.Context, expected grantID) (*grantHold, error) {
	if ctx.Err() != nil || c.grant == nil {
		return nil, unavailable
	}
	h, err := c.grant(ctx)
	if err != nil || h == nil {
		return nil, unavailable
	}
	if ctx.Err() != nil || !time.Now().Before(h.expires) || (expected.revision != 0 && expected != h.id) {
		// This decision is irrevocably discarded. An uncertain transport
		// must never be turned into a successful completion.
		h.finish(ctx.Err() == nil)
		return nil, unavailable
	}
	return h, nil
}

func parseGrant(raw []byte, nonce string) (grantID, error) {
	var a struct {
		Version    int    `json:"version"`
		Nonce      string `json:"nonce"`
		Revision   uint64 `json:"revision"`
		Generation string `json:"generation"`
	}
	if len(raw) > 256 || json.Unmarshal(raw, &a) != nil || a.Version != 1 || a.Nonce != nonce ||
		a.Revision == 0 || a.Revision > math.MaxInt64 || len(a.Generation) != 64 {
		return grantID{}, unavailable
	}
	b, err := hex.DecodeString(a.Generation)
	if err != nil || hex.EncodeToString(b) != a.Generation {
		return grantID{}, unavailable
	}
	canonical, err := json.Marshal(a)
	if err != nil || !bytes.Equal(raw, append(canonical, '\n')) {
		return grantID{}, unavailable
	}
	return grantID{revision: a.Revision, generation: a.Generation}, nil
}

// crypto/tls can also report io.EOF on transport EOF at a record
// boundary. Require the peer's orderly TLS half-close, not bare EOF.
type grantTransport struct {
	net.Conn
	lost bool
}

func (t *grantTransport) Read(b []byte) (int, error) {
	n, e := t.Conn.Read(b)
	if e != nil {
		t.lost = true
	}
	return n, e
}

type grantClient struct {
	identity func() (*tls.Config, error)
	dial     func(context.Context, string, string) (net.Conn, error)
}

func (g grantClient) check(parent context.Context) (*grantHold, error) {
	start := time.Now()
	ctx, cancel := context.WithDeadline(parent, start.Add(exchangeLimit))
	defer cancel()
	deadline, _ := ctx.Deadline()
	config, e := g.identity()
	if e != nil || ctx.Err() != nil {
		return nil, unavailable
	}
	raw, e := g.dial(ctx, "tcp", grantAddress)
	if e != nil {
		return nil, unavailable
	}
	stop := context.AfterFunc(ctx, func() { raw.Close() })
	handedOff := false
	defer func() {
		if !handedOff {
			stop()
			raw.Close()
		}
	}()
	if raw.SetDeadline(deadline) != nil {
		return nil, unavailable
	}
	transport := &grantTransport{Conn: raw}
	// A server that skips the client certificate request is not mutual TLS.
	config = config.Clone()
	sent := false
	pair := config.Certificates[0]
	config.Certificates = nil
	config.GetClientCertificate = func(req *tls.CertificateRequestInfo) (*tls.Certificate, error) {
		if req.SupportsCertificate(&pair) != nil {
			return nil, unavailable
		}
		sent = true
		return &pair, nil
	}
	conn := tls.Client(transport, config)
	if conn.HandshakeContext(ctx) != nil || !sent || conn.ConnectionState().DidResume {
		return nil, unavailable
	}
	var challenge [16]byte
	if _, e = rand.Read(challenge[:]); e != nil {
		return nil, unavailable
	}
	nonce := hex.EncodeToString(challenge[:])
	if _, e = fmt.Fprintf(conn, "5tuple-grant 1 %s\n", nonce); e != nil {
		return nil, unavailable
	}
	line, e := io.ReadAll(io.LimitReader(conn, 257))
	if e != nil || transport.lost {
		return nil, unavailable
	}
	id, e := parseGrant(line, nonce)
	if e != nil || !stop() || ctx.Err() != nil || !time.Now().Before(deadline) {
		return nil, unavailable
	}
	// Do not attach a cancellation callback to a held decision. Only the
	// owner of the dispatch/write knows whether it is safe to acknowledge.
	handedOff = true
	return &grantHold{id, deadline, func(ok bool) error {
		defer raw.Close()
		limit := start.Add(completionLimit)
		if !ok || parent.Err() != nil || !time.Now().Before(limit) {
			return unavailable
		}
		// Limit a stalled done write too. Never extend the original hold.
		until := time.Now().Add(exchangeLimit)
		if until.After(limit) {
			until = limit
		}
		if d, ok := parent.Deadline(); ok && d.Before(until) {
			until = d
		}
		if raw.SetWriteDeadline(until) != nil {
			return unavailable
		}
		if _, err := fmt.Fprintf(conn, "5tuple-done 1 %s\n", nonce); err != nil {
			return unavailable
		}
		timer := time.AfterFunc(time.Until(until), func() { raw.Close() })
		defer timer.Stop()
		if conn.CloseWrite() != nil || !time.Now().Before(until) {
			return unavailable
		}
		return nil
	}}, nil
}
