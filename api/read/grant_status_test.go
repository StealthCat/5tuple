package read

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/StealthCat/FlowWatch/api/auth"
)

func checkUnavailable(t *testing.T, st object) {
	t.Helper()
	caps := st["capabilities"].(object)
	if caps["summary_windows"] != "available" || st["retention"].(object)["detail_seconds"] != nil {
		t.Fatal("summary or lifetime")
	}
	for _, name := range []string{"flows", "rankings", "entities"} {
		if caps[name] != "unavailable" {
			t.Fatal("stale capability", name)
		}
	}
}

func TestGrantDenialBeforePolicy(t *testing.T) {
	var dispatched atomic.Int32
	db := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { dispatched.Add(1) }))
	defer db.Close()
	c, e := NewClickHouse(db.URL, "reader", "synthetic", 6*time.Hour)
	must(t, e)
	l := setup(t, c)
	p := peers(t)
	for _, mode := range []string{"deny", "absent"} {
		t.Run(mode, func(t *testing.T) {
			attempts := 0
			p.fault = mode
			c.grant = func(ctx context.Context) (*grantHold, error) {
				attempts++
				if mode == "absent" {
					return (grantClient{identity: func() (*tls.Config, error) { return p.client, nil }, dial: func(context.Context, string, string) (net.Conn, error) { return nil, unavailable }}).check(ctx)
				}
				check, done := p.connect(t)
				h, e := check(ctx)
				if e == nil || <-done {
					t.Fatal("accepted denial")
				}
				return h, e
			}
			checkUnavailable(t, l.query(l.admin, "getStatus", nil, 200))
			l.query(l.admin, "queryFlows", l.body(), 503)
			l.query(l.admin, "queryWindows", l.body(), 200)
			if dispatched.Load() != 0 || attempts != 2 {
				t.Fatal("unexpected dispatch or fallback")
			}
		})
	}
}

func TestGrantStatusBudget(t *testing.T) {
	c := fixture(t, func(http.ResponseWriter, *http.Request) { t.Error("data query") })
	l := setup(t, c)
	s := &service{Config: l.config, pages: newSnapshots(), historySlot: make(chan struct{}, 1), summaryPool: bounded(4, 1), detailPool: bounded(6, 3), probes: make(chan struct{}, 3)}
	s.Timeout = time.Second
	op := l.api["getStatus"]
	for _, mode := range []string{"final timeout", "lost policy completion", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var first time.Time
			calls, ends := 0, 0
			c.grant = func(check context.Context) (*grantHold, error) {
				calls++
				d, ok := check.Deadline()
				if !ok {
					t.Fatal("missing deadline")
				}
				if calls == 1 {
					first = d
					if time.Until(d) > s.Timeout/2 {
						t.Fatal("oversized budget")
					}
				} else if !d.Equal(first) {
					t.Fatal("probe deadline restarted")
				}
				if calls == 5 {
					if len(s.probes) != 1 || len(s.historySlot)+len(s.summaryPool.admission)+len(s.summaryPool.slots) != 0 {
						t.Fatal("probe retained summary resources")
					}
					if mode == "cancel" {
						cancel()
					}
					<-check.Done()
					return nil, check.Err()
				}
				h, e := fakeGrant(fixtureRevision)(check)
				h.end = func(ok bool) error {
					ends++
					if !ok {
						t.Error("unexpected lost decision")
					}
					if calls == 4 && mode == "lost policy completion" {
						return unavailable
					}
					return nil
				}
				return h, e
			}
			w := httptest.NewRecorder()
			r := req(l.admin, op.Method, op.Path, nil).WithContext(ctx)
			s.Auth.Protect(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { s.serve(w, r, op, auth.ReadSummary) })).ServeHTTP(w, r)
			if ends != 4 || calls != 5 && mode != "lost policy completion" || len(s.probes)+len(s.historySlot)+len(s.summaryPool.admission)+len(s.summaryPool.slots) != 0 {
				t.Fatal("wrong resource release", calls, ends)
			}
			if mode == "cancel" {
				if w.Code == 200 || strings.Contains(w.Body.String(), "capabilities") {
					t.Fatal("released on cancellation")
				}
				return
			}
			if w.Code != 200 {
				t.Fatal("summary lost", w.Code)
			}
			var st object
			must(t, json.Unmarshal(w.Body.Bytes(), &st))
			checkUnavailable(t, st)
		})
	}
}

func TestGrantStatusFallbackGuards(t *testing.T) {
	for _, mode := range []string{"expired", "revoked"} {
		g := responseGuard{probe: t.Context(), binding: testID(1), detail: &ClickHouse{}, allowed: func(_ context.Context, p auth.Permission) error {
			if mode == "revoked" && p == auth.ReadDetail {
				return auth.ErrForbidden
			}
			return nil
		}}
		if mode == "expired" {
			g.until = time.Now().Add(-time.Second)
		}
		w := httptest.NewRecorder()
		g.release(t.Context(), w, auth.ReadSummary, object{"capabilities": object{"flows": "available"}, "retention": object{"detail_seconds": 3600}}, nil)
		if w.Code == 200 || strings.Contains(w.Body.String(), "capabilities") {
			t.Fatal("unsafe fallback", mode)
		}
	}
}
