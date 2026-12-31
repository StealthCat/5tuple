// Command api serves synthetic FlowWatch read API responses on loopback.
package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"os"
	"slices"
	"strings"
	"time"

	contract "github.com/StealthCat/FlowWatch/contracts/api"
)

var scenarios = []string{"healthy", "aggregate", "viewer", "signed-out", "empty", "stale", "gaps", "large-counters",
	"delayed", "error", "timeout", "throttled", "expired-cursor"}

const (
	maxBody    = 16 << 10
	cursorLife = 10 * time.Minute
)

type mock struct {
	api      contract.API
	scenario string
	clock    func() time.Time
	delay    time.Duration
}

func (m mock) handler() http.Handler {
	mux := http.NewServeMux()
	for _, op := range m.api {
		mux.HandleFunc(op.Method+" "+op.Path, func(w http.ResponseWriter, r *http.Request) { m.serve(w, r, op) })
	}
	return mux
}

func reply(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(body)
}

func fail(w http.ResponseWriter, status int, code string) { reply(w, status, object{"error": code}) }

func (m mock) serve(w http.ResponseWriter, r *http.Request, op *contract.Operation) {
	now := m.clock()
	s := store{m.scenario, now, now}
	if h := r.Header.Get("X-Mock-Scenario"); h != "" {
		s.scenario = h
	}
	if !slices.Contains(scenarios, s.scenario) {
		http.Error(w, "unknown X-Mock-Scenario; use one of: "+strings.Join(scenarios, ", "), http.StatusBadRequest)
		return
	}
	if s.scenario == "delayed" {
		select {
		case <-time.After(m.delay):
		case <-r.Context().Done():
			return
		}
	}

	// Access comes first, before the body is read.
	switch {
	case s.scenario == "signed-out":
		fail(w, http.StatusUnauthorized, "sign_in_required")
		return
	case op.Permission != "read_summary" && (s.scenario == "viewer" || s.scenario == "aggregate"):
		fail(w, http.StatusForbidden, "forbidden")
		return
	case s.scenario == "throttled":
		w.Header().Set("Retry-After", "5")
		fail(w, http.StatusTooManyRequests, "too_many_requests")
		return
	}
	if op.ID == "getStatus" {
		reply(w, http.StatusOK, s.status())
		return
	}

	if t, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || t != "application/json" {
		fail(w, http.StatusUnsupportedMediaType, "json_required")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err != nil {
		var big *http.MaxBytesError
		if errors.As(err, &big) {
			fail(w, http.StatusRequestEntityTooLarge, "invalid_request")
		} else {
			fail(w, http.StatusBadRequest, "invalid_request")
		}
		return
	}
	if err := op.CheckRequest(body); err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	switch s.scenario {
	case "error":
		fail(w, http.StatusServiceUnavailable, "unavailable")
		return
	case "timeout":
		fail(w, http.StatusGatewayTimeout, "timeout")
		return
	}

	q := request{Order: "", Limit: map[string]int{"queryWindows": 5000, "queryRankings": 10, "queryFlows": 50}[op.ID]}
	if op.ID == "queryEntity" {
		q.Bucket = 300
	}
	if err := json.Unmarshal(body, &q); err != nil {
		fail(w, http.StatusBadRequest, "invalid_request")
		return
	}
	if op.ID == "queryRankings" && q.Order == "peers" && !slices.Contains([]string{"address", "src_addr", "dst_addr"}, q.Dimension) {
		fail(w, http.StatusBadRequest, "invalid_request")
		return
	}

	offset, bind := 0, binding(op.ID, s.scenario, q)
	if q.Cursor != "" {
		c, err := openCursor(q.Cursor, bind)
		if err != nil {
			fail(w, http.StatusBadRequest, "invalid_cursor")
			return
		}
		pinned := time.Unix(0, c.Now).UTC()
		if s.scenario == "expired-cursor" || now.Sub(pinned) > cursorLife {
			fail(w, http.StatusGone, "cursor_expired")
			return
		}
		offset, s.now = c.Offset, pinned
		// Expired data must not be served, and leaving it out would shift the pages.
		retained := summaryRetained
		if op.ID == "queryFlows" {
			retained = detailRetained
		}
		if s.lost(q.Range, retained) {
			fail(w, http.StatusGone, "cursor_expired")
			return
		}
	}
	switch op.ID {
	case "queryWindows":
		out, next := s.windows(q, offset)
		out["next_cursor"] = cursor(next, s.now, bind)
		reply(w, http.StatusOK, out)
	case "queryFlows":
		out, next := s.list(q, offset)
		out["next_cursor"] = cursor(next, s.now, bind)
		reply(w, http.StatusOK, out)
	case "queryRankings":
		reply(w, http.StatusOK, s.rankings(q))
	case "queryEntity":
		reply(w, http.StatusOK, s.entity(q))
	}
}

type position struct {
	Offset int
	Now    int64
	Bind   []byte
}

// The key is public because the data is synthetic. A real service needs a secret one.
var cursorKey = []byte("flowwatch mock cursor")

func sign(b []byte) []byte {
	h := hmac.New(sha256.New, cursorKey)
	h.Write(b)
	return h.Sum(nil)[:16]
}

// binding ties a cursor to everything in the request except the cursor.
func binding(op, scenario string, q request) []byte {
	q.Cursor = ""
	b, _ := json.Marshal([]any{op, scenario, q})
	return sign(b)
}

func cursor(offset int, now time.Time, bind []byte) any {
	if offset == 0 {
		return nil
	}
	b, _ := json.Marshal(position{offset, now.UnixNano(), bind})
	return base64.RawURLEncoding.EncodeToString(append(sign(b), b...))
}

func openCursor(s string, bind []byte) (p position, err error) {
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil || len(b) < 16 || !hmac.Equal(b[:16], sign(b[16:])) {
		return p, errors.New("not a cursor")
	}
	if err := json.Unmarshal(b[16:], &p); err != nil || !hmac.Equal(p.Bind, bind) {
		return p, errors.New("cursor from another request")
	}
	return p, nil
}

func loopback(hostport string) bool {
	host, _, err := net.SplitHostPort(hostport)
	if err != nil {
		host = hostport
	}
	a, err := netip.ParseAddr(strings.Trim(host, "[]"))
	return host == "localhost" || err == nil && a.IsLoopback()
}

// localOnly stops a website from reaching the mock through a DNS name it controls.
func localOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !loopback(r.Host) {
			http.Error(w, "use a loopback address", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func run() error {
	listen := flag.String("listen", "127.0.0.1:8088", "loopback address and port")
	scenario := flag.String("scenario", "healthy", "default scenario: "+strings.Join(scenarios, ", "))
	now := flag.String("now", "2026-12-01T14:00:20Z", `fixed clock in UTC, or "live"`)
	delay := flag.Duration("delay", 3*time.Second, "wait in the delayed scenario")
	static := flag.String("static", "", "also serve this directory, so a page and the API share an origin")
	dir := flag.String("contract", "../../contracts/api", "directory holding openapi.json")
	flag.Parse()

	if !slices.Contains(scenarios, *scenario) {
		return errors.New("unknown scenario")
	}
	host, _, err := net.SplitHostPort(*listen)
	if err != nil || !loopback(net.JoinHostPort(host, "0")) {
		return errors.New("listen must be a loopback address and port")
	}
	clock := func() time.Time { return time.Now().UTC() }
	if *now != "live" {
		fixed, err := time.Parse(time.RFC3339, *now)
		if err != nil {
			return errors.New(`now must be an RFC 3339 time or "live"`)
		}
		clock = func() time.Time { return fixed.UTC() }
	}
	api, err := contract.Load(*dir)
	if err != nil {
		return err
	}
	mux := http.NewServeMux()
	mux.Handle("/api/", mock{api, *scenario, clock, *delay}.handler())
	if *static != "" {
		mux.Handle("/", http.FileServer(http.Dir(*static)))
	}
	l, err := net.Listen("tcp", *listen)
	if err != nil {
		return err
	}
	log.Printf("synthetic data only: http://%s scenario=%s", l.Addr(), *scenario)
	server := http.Server{Handler: localOnly(mux), ReadHeaderTimeout: 5 * time.Second}
	return server.Serve(l)
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
