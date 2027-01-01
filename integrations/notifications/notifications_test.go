package notifications

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/StealthCat/FlowWatch/services/alerts"
)

var start = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
var at = start.Add(time.Minute)
var access = Access{Admin: true, Notify: true, Permitted: true, Expires: at.Add(2 * time.Hour)}

type request struct{ path, auth, body string }
type fixture struct {
	mock       *httptest.Server
	policy     Policy
	dispatcher *Dispatcher
	rule       *alerts.Evaluator
	event      alerts.Transition
	version    uint64
	reads      int
	mu         sync.Mutex
	requests   []request
}

const endpoint = "https://example.com/notify"

var pin = netip.MustParseAddr("192.0.2.10")

func (f *fixture) secret(context.Context) (string, error) {
	f.reads++
	if f.version == 0 {
		return "", fmt.Errorf("synthetic unavailable")
	}
	return fmt.Sprintf("synthetic-%d", f.version), nil
}

func setup(t *testing.T, codes ...int) *fixture {
	t.Helper()
	f := &fixture{version: 1}
	f.mock = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil || r.TLS.ServerName != "example.com" || r.Host != "example.com" || r.Method != "POST" || r.Header.Get("Content-Type") != "application/json" {
			t.Error("unexpected transport")
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error("read mock payload")
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		index := len(f.requests)
		f.requests = append(f.requests, request{r.RequestURI, r.Header.Get("Authorization"), string(body)})
		code := 204
		if index < len(codes) {
			code = codes[index]
		}
		if code >= 300 && code < 400 {
			w.Header().Set("Location", "/redirect?private=fixture")
		}
		w.WriteHeader(code)
		if code != 204 {
			_, _ = io.WriteString(w, "untrusted response content")
		}
	}))
	f.mock.Config.ErrorLog = log.New(io.Discard, "", 0)
	f.mock.StartTLS()
	t.Cleanup(f.mock.Close)
	f.policy = Policy{Enabled: true, Admin: true, Notify: true, EnabledAt: start,
		Category: alerts.Stall, Destination: endpoint, Allowlist: map[string]netip.Addr{endpoint: pin}, Cooldown: time.Minute}
	var err error
	f.dispatcher, err = newDispatcher(f.policy, f.secret, func(ctx context.Context, network, address string) (net.Conn, error) {
		if network != "tcp" || address != "192.0.2.10:443" {
			return nil, fmt.Errorf("unexpected dial target")
		}
		return (&net.Dialer{}).DialContext(ctx, network, f.mock.Listener.Addr().String())
	})
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(f.mock.Certificate())
	f.dispatcher.hook.transport.TLSClientConfig.RootCAs = roots
	f.rule, err = alerts.New(alerts.Policy{Kind: alerts.Stall, Enabled: true, Threshold: 60}, start)
	if err != nil {
		t.Fatal(err)
	}
	f.event = *f.rule.Tick(at)
	f.event.Reason = "private=fixture device-name"
	f.event.Evidence.Window.Records = 979797
	return f
}

func (f *fixture) calls() []request {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]request(nil), f.requests...)
}
func (f *fixture) try(seconds int) Status {
	return f.dispatcher.Try(context.Background(), at.Add(time.Duration(seconds)*time.Second), f.event, *f.rule, access)
}
func want(t *testing.T, got Status, state State, n int) {
	t.Helper()
	if got.State != state || got.Attempts != n || (state == Waiting) == got.Next.IsZero() {
		t.Fatalf("unexpected status %+v", got)
	}
}

func TestPolicyAndDisabledDefault(t *testing.T) {
	f := setup(t)
	off, err := New(Policy{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	want(t, off.Try(context.Background(), at, f.event, *f.rule, access), Off, 0)
	var zero Dispatcher
	want(t, zero.Status(), Off, 0)
	for _, change := range []func(*Policy){
		func(p *Policy) { p.Admin = false }, func(p *Policy) { p.Notify = false },
		func(p *Policy) { p.Allowlist = nil }, func(p *Policy) { p.Category = "arbitrary" },
		func(p *Policy) { p.EnabledAt = time.Time{} }, func(p *Policy) { p.Cooldown = 0 },
	} {
		p := f.policy
		change(&p)
		if _, err := New(p, f.secret); err == nil {
			t.Fatal("accepted missing gate")
		}
	}
	url := endpoint
	for _, dest := range []string{strings.Replace(url, "https:", "http:", 1), url + "?private=fixture", url + "#fragment", url + "/../other",
		strings.Replace(url, "https://", "https://user@", 1), "https://example.com:8443/notify", url + "%2fother", url + "?"} {
		p := f.policy
		p.Destination = dest
		p.Allowlist = map[string]netip.Addr{dest: pin}
		if _, err := New(p, f.secret); err == nil || strings.Contains(err.Error(), dest) {
			t.Fatal("destination accepted or disclosed")
		}
	}
	if len(f.calls()) != 0 || f.reads != 0 {
		t.Fatal("disabled side effect")
	}
}

func TestPreviewRedactionRotationAndDedup(t *testing.T) {
	f := setup(t, 503, 204)
	b, err := Preview(f.event)
	if err != nil || string(b) != `{"event_id":"preview","time":"2026-12-01T12:01:00Z","severity":"warning","category":"stall"}` || len(f.calls()) != 0 || f.reads != 0 {
		t.Fatal("unsafe preview")
	}
	s := f.try(0)
	want(t, s, Waiting, 1)
	if !s.Next.Equal(at.Add(time.Second)) {
		t.Fatal("first delay")
	}
	want(t, f.try(0), Waiting, 1)
	f.version = 2
	want(t, f.try(1), Delivered, 2)
	want(t, f.try(10), Delivered, 2)
	calls := f.calls()
	if len(calls) != 2 || f.reads != 2 || calls[0].auth != "Bearer synthetic-1" || calls[1].auth != "Bearer synthetic-2" {
		t.Fatal("rotation or duplicate")
	}
	var p payload
	if json.Unmarshal([]byte(calls[0].body), &p) != nil || len(p.ID) != 32 {
		t.Fatal("missing opaque ID")
	}
	for _, r := range calls {
		if r.path != "/notify" || r.body != strings.Replace(string(b), "preview", p.ID, 1) {
			t.Fatal("payload or ID changed")
		}
	}
	f.event.Policy.Kind = "private=fixture"
	if _, err := Preview(f.event); err == nil {
		t.Fatal("unapproved category")
	}
}

func TestNoRedirectOrPermanentRetry(t *testing.T) {
	for _, code := range []int{301, 302, 303, 307, 308, 400, 401, 403} {
		f := setup(t, code)
		want(t, f.try(0), Failed, 1)
		want(t, f.try(5), Failed, 1)
		if len(f.calls()) != 1 {
			t.Fatalf("followed or retried %d", code)
		}
	}
}

func TestBackoffBudget(t *testing.T) {
	f := setup(t, 429, 408, 500)
	want(t, f.try(0), Waiting, 1)
	s := f.try(1)
	want(t, s, Waiting, 2)
	if !s.Next.Equal(at.Add(3 * time.Second)) {
		t.Fatal("second delay")
	}
	want(t, f.try(2), Waiting, 2)
	want(t, f.try(3), Failed, 3)
	want(t, f.try(300), Failed, 3)
	if len(f.calls()) != 3 {
		t.Fatal("unbounded attempts")
	}
}

func TestTLSVerification(t *testing.T) {
	for _, config := range []*tls.Config{
		{RootCAs: x509.NewCertPool()},
		{ServerName: "mismatch.invalid"},
	} {
		f := setup(t)
		client := f.dispatcher.hook.transport.TLSClientConfig
		if client.InsecureSkipVerify || client.MinVersion < tls.VersionTLS12 {
			t.Fatal("TLS verification disabled")
		}
		if config.RootCAs != nil {
			client.RootCAs = config.RootCAs
		}
		client.ServerName = config.ServerName
		want(t, f.try(0), Waiting, 1)
		if len(f.calls()) != 0 {
			t.Fatal("unverified TLS reached handler")
		}
	}
}
func TestStopPendingRetry(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*fixture)
		state  State
	}{
		{"acknowledged", func(f *fixture) { f.rule.Acknowledge(at.Add(time.Second), f.event.Incident) }, Suppressed},
		{"maintenance", func(f *fixture) { f.rule.SetQuiet(at.Add(time.Second), true) }, Suppressed},
		{"resolved", func(f *fixture) { f.rule.Observe(alerts.Window{End: at.Add(time.Second), Seconds: 1}) }, Suppressed},
		{"withdrawn credential", func(f *fixture) { f.version = 0 }, Suppressed},
		{"disable", func(f *fixture) { f.dispatcher.Disable() }, Off},
		{"role revoked", func(f *fixture) {
			a := access
			a.Admin = false
			f.dispatcher.Try(context.Background(), at, f.event, *f.rule, a)
		}, Off},
		{"capability revoked", func(f *fixture) {
			a := access
			a.Notify = false
			f.dispatcher.Try(context.Background(), at, f.event, *f.rule, a)
		}, Off},
		{"revoked", func(f *fixture) { f.dispatcher.Try(context.Background(), at, f.event, *f.rule, Access{}) }, Off},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setup(t, 503)
			want(t, f.try(0), Waiting, 1)
			tc.change(f)
			attempts := 1
			if tc.state == Off {
				attempts = 0
			}
			want(t, f.try(1), tc.state, attempts)
			f.rule.SetQuiet(at.Add(2*time.Second), false)
			f.version = 3
			want(t, f.try(3), tc.state, attempts)
			if len(f.calls()) != 1 || f.dispatcher.id != "" {
				t.Fatal("resumed canceled event")
			}
		})
	}
}

func TestTimeAndScope(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*fixture)
	}{
		{"before enable", func(f *fixture) { f.dispatcher.enabledAt = at.Add(time.Second) }},
		{"future", func(f *fixture) { f.event.At = at.Add(time.Second) }},
		{"wrong category", func(f *fixture) { f.dispatcher.category = alerts.Decode }},
		{"wrong incident", func(f *fixture) { f.event.Incident++ }},
		{"pending", func(f *fixture) { f.event.To = alerts.Pending }},
		{"quiet", func(f *fixture) { f.rule.SetQuiet(at, true) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setup(t)
			tc.change(f)
			want(t, f.try(0), Suppressed, 0)
			if f.reads != 0 || len(f.calls()) != 0 {
				t.Fatal("suppression too late")
			}
		})
	}
	f := setup(t)
	want(t, f.try(3600), Expired, 0)
	g := setup(t)
	want(t, g.dispatcher.Try(context.Background(), at, g.event, *g.rule, Access{Admin: true, Notify: true, Permitted: true}), Expired, 0)
	h := setup(t, 503)
	want(t, h.dispatcher.Try(context.Background(), at, h.event, *h.rule, Access{Admin: true, Notify: true, Permitted: true, Expires: at.Add(time.Second)}), Expired, 1)
	want(t, h.try(2), Expired, 1)
	if len(h.calls()) != 1 {
		t.Fatal("retried past source retention")
	}
}

func TestCooldownAndReplay(t *testing.T) {
	f := setup(t)
	f.dispatcher.cooldown = 122 * time.Second
	old := f.event
	want(t, f.try(0), Delivered, 1)
	for i := 0; i < 2; i++ {
		f.rule.Observe(alerts.Window{End: f.rule.At.Add(time.Second), Seconds: 1})
		f.event = *f.rule.Tick(f.rule.At.Add(time.Minute))
		if i == 0 {
			want(t, f.try(61), Suppressed, 0)
		} else {
			want(t, f.try(122), Delivered, 1)
		}
	}
	f.event = old
	want(t, f.try(123), Delivered, 1)
	calls := f.calls()
	var a, b payload
	if len(calls) != 2 || json.Unmarshal([]byte(calls[0].body), &a) != nil || json.Unmarshal([]byte(calls[1].body), &b) != nil || a.ID == b.ID {
		t.Fatal("activation replayed or event ID reused")
	}
}
func TestCancellation(t *testing.T) {
	g := setup(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	want(t, g.dispatcher.Try(ctx, at, g.event, *g.rule, access), Suppressed, 0)
	if g.reads != 0 || len(g.calls()) != 0 {
		t.Fatal("canceled attempt")
	}
}

func ExamplePreview() {
	t := alerts.Transition{
		Serial: 1, Incident: 1, To: alerts.Active,
		At:     time.Date(2026, 12, 1, 12, 1, 0, 0, time.UTC),
		Policy: alerts.Policy{Enabled: true, Kind: alerts.Stall},
	}
	b, err := Preview(t)
	if err != nil {
		panic(err)
	}
	fmt.Println(string(b))
	// Output:
	// {"event_id":"preview","time":"2026-12-01T12:01:00Z","severity":"warning","category":"stall"}
}
func TestPinnedDestinationAgainstRebinding(t *testing.T) {
	f := setup(t, 503, 204)
	// setup rejects any dial other than the approved numeric address and
	// verifies the original TLS server name and Host on the local receiver.
	transport := f.dispatcher.hook.transport
	if transport.Proxy != nil {
		t.Fatal("proxy bypasses pin")
	}
	if conn, err := transport.DialContext(context.Background(), "tcp", "other.invalid:443"); err == nil {
		conn.Close()
		t.Fatal("alternate host dialed")
	}
	want(t, f.try(0), Waiting, 1)
	// Simulate a name now pointing at loopback. The in-flight policy cannot
	// be rebound by mutating its input map. A new approval must reject it.
	f.policy.Allowlist[endpoint] = netip.MustParseAddr("127.0.0.1")
	if _, err := New(f.policy, f.secret); err == nil {
		t.Fatal("accepted unsafe replacement")
	}
	want(t, f.try(1), Delivered, 2)
	if len(f.calls()) != 2 {
		t.Fatal("pinned retry did not reach mock")
	}
}

func TestEndpointAndSecretBoundaries(t *testing.T) {
	f := setup(t)
	d, err := New(f.policy, f.secret)
	if err != nil || d.Status().State != Ready || f.reads != 0 {
		t.Fatal("construction should only validate")
	}
	d.Disable()
	if _, err := New(f.policy, nil); err == nil {
		t.Fatal("accepted missing provider")
	}
	for _, addr := range []string{"0.0.0.0", "::", "::1", "127.0.0.1", "10.0.0.1", "169.254.1.1", "100.64.0.1", "224.0.0.1", "fe80::1", "fd00::1", "::ffff:127.0.0.1", "64:ff9b::7f00:1"} {
		p := f.policy
		p.Allowlist = map[string]netip.Addr{endpoint: netip.MustParseAddr(addr)}
		if _, err := New(p, f.secret); err == nil {
			t.Fatal("unsafe address accepted")
		}
	}
	for _, other := range []string{endpoint + "/other", "https://example.com.invalid/notify", "https://example.com/notify?x"} {
		p := f.policy
		p.Destination = other
		if _, err := New(p, f.secret); err == nil {
			t.Fatal("allowlist must match exactly")
		}
	}
	b, _ := json.Marshal(f.policy)
	if strings.Contains(string(b), endpoint) || strings.Contains(string(b), pin.String()) || strings.Contains(fmt.Sprintf("%#v", f.policy), endpoint) {
		t.Fatal("policy leaked")
	}
	for _, bad := range []string{"", "invalid\r\nX-Test: injected", strings.Repeat("a", 4097)} {
		g := setup(t)
		g.dispatcher.hook.credential = func(context.Context) (string, error) { return bad, nil }
		want(t, g.try(0), Suppressed, 0)
		if len(g.calls()) != 0 {
			t.Fatal("invalid credential transmitted")
		}
	}
	if len(f.calls()) != 0 || f.reads != 0 {
		t.Fatal("validation side effect")
	}
}

func TestRevocationBeforeRetryReadsNoSecret(t *testing.T) {
	for _, revoke := range []func(*Access){
		func(a *Access) { a.Admin = false }, func(a *Access) { a.Notify = false }, func(a *Access) { a.Permitted = false },
	} {
		f := setup(t, 503)
		want(t, f.try(0), Waiting, 1)
		a := access
		revoke(&a)
		want(t, f.dispatcher.Try(context.Background(), at.Add(time.Second), f.event, *f.rule, a), Off, 0)
		want(t, f.try(2), Off, 0)
		if f.reads != 1 || len(f.calls()) != 1 {
			t.Fatal("credential accessed after revocation")
		}
	}
}
