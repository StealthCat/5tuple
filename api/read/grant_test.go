package read

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/StealthCat/FlowWatch/api/auth"
)

func TestGrantFrame(t *testing.T) {
	const nonce = "00112233445566778899aabbccddeeff"
	frame := fmt.Sprintf("{\"version\":1,\"nonce\":%q,\"revision\":7,\"generation\":%q}\n", nonce, testID(7).generation)
	for _, rev := range []string{"1", "1798735491000000001", "9223372036854775807"} {
		id, e := parseGrant([]byte(strings.Replace(frame, ":7,", ":"+rev+",", 1)), nonce)
		if e != nil || fmt.Sprint(id.revision) != rev || id.policyBound {
			t.Fatal(rev)
		}
	}
	for _, rev := range []string{"0", "-1", "07", "7e0", "\"7\"", "9223372036854775808", "18446744073709551616"} {
		if _, e := parseGrant([]byte(strings.Replace(frame, ":7,", ":"+rev+",", 1)), nonce); e == nil {
			t.Fatal(rev)
		}
	}
	for _, bad := range []string{"", frame[:len(frame)-1], frame + frame, frame + " ", strings.Repeat("a", 257),
		strings.Replace(frame, nonce, strings.ToUpper(nonce), 1), strings.Replace(frame, "aaa", "AAA", 1),
		strings.Replace(frame, "aaa", "aa", 1), strings.Replace(frame, "{", "{\"version\":1,", 1),
		strings.Replace(frame, "{", "{\"extra\":1,", 1), strings.Replace(frame, "{", "{ ", 1),
		strings.Replace(frame, "\n", "\r\n", 1), strings.Replace(frame, ":1,", ":2,", 1)} {
		if _, e := parseGrant([]byte(bad), nonce); e == nil {
			t.Fatal("accepted malformed answer")
		}
	}
}

// A preexisting substitution is different from a change between the two
// queries. The grant names no approved limits, and the current view omits
// the start, hourly and daily limits. Repetition cannot supply that proof.
func TestGrantMissingBinding(t *testing.T) {
	type policy struct{ start, raw, hourly, daily int }
	approved := policy{1, 24, 30, 365}
	var answer atomic.Value
	var data atomic.Int32
	db := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.FormValue("query") == selectPolicy {
			fmt.Fprint(w, answer.Load().(string))
			return
		}
		data.Add(1)
	}))
	defer db.Close()
	c, e := NewClickHouse(db.URL, "reader", "synthetic", 6*time.Hour)
	must(t, e)
	p := peers(t)
	var exchanges atomic.Int32
	c.grant = func(ctx context.Context) (*grantHold, error) {
		check, done := p.connect(t)
		h, e := check(ctx)
		if e != nil {
			return nil, e
		}
		exchanges.Add(1)
		finish := h.end
		h.end = func(ok bool) error {
			e := finish(ok)
			if !<-done {
				t.Error("missing completion")
			}
			return e
		}
		return h, nil
	}
	l := setup(t, c)
	now := time.Now().UTC().Truncate(time.Second)
	project := func(p policy) string {
		return fmt.Sprintf("1\t%d\t%d\t1\n", p.raw, now.Add(-time.Duration(p.raw)*time.Hour).Unix())
	}
	for _, changed := range []policy{approved, {2, 24, 30, 365}, {1, 23, 30, 365}, {1, 24, 29, 365}, {1, 24, 30, 364}} {
		if (project(approved) == project(changed)) != (approved.raw == changed.raw) {
			t.Fatal("projection")
		}
		answer.Store(project(changed))
		for range 2 {
			l.query(l.admin, "queryFlows", l.body(), 503)
		}
		st := l.query(l.admin, "getStatus", nil, 200)
		if st["capabilities"].(object)["flows"] != "unavailable" || st["retention"].(object)["detail_seconds"] != nil {
			t.Fatal("unbound status")
		}
	}
	answer.Store("0\t0\t4102444800\t1\n")
	if l.query(l.admin, "getStatus", nil, 200)["capabilities"].(object)["flows"] != "disabled" {
		t.Fatal("disabled state")
	}
	l.query(l.admin, "queryWindows", l.body(), 200)
	if data.Load() != 0 || exchanges.Load() != 16 {
		t.Fatal("unexpected transport count", data.Load(), exchanges.Load())
	}
}

func TestGrantLateChanges(t *testing.T) {
	for _, change := range []string{"raw", "generation", "tie", "absent", "rolling"} {
		t.Run(change, func(t *testing.T) {
			var n atomic.Int32
			at := time.Now().UTC().Truncate(time.Hour).Add(-12 * time.Hour)
			db := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.FormValue("query") != selectPolicy {
					return
				}
				hours, cut := 24, at
				if n.Add(1) > 1 {
					switch change {
					case "raw":
						hours = 23
					case "rolling":
						cut = at.Add(time.Second)
					case "absent":
						return
					case "tie":
						fmt.Fprintf(w, "1\t24\t%d\t1\n", cut.Unix())
					}
				}
				fmt.Fprintf(w, "1\t%d\t%d\t1\n", hours, cut.Unix())
			}))
			defer db.Close()
			c, e := NewClickHouse(db.URL, "reader", "synthetic", 6*time.Hour)
			must(t, e)
			c.grant = func(ctx context.Context) (*grantHold, error) {
				h, e := fakeGrant(fixtureRevision)(ctx)
				if n.Load() == 2 && change == "generation" {
					h.id.generation = strings.Repeat("b", 64)
				}
				return h, e
			}
			l := setup(t, c)
			want := 503
			if change == "rolling" {
				want = 200
			}
			l.query(l.admin, "queryFlows", l.body(), want)
			if n.Load() != 2 {
				t.Fatal("missing final probe")
			}
		})
	}
}

type partialWrite struct{ http.ResponseWriter }

func (partialWrite) Write([]byte) (int, error) { return 1, context.Canceled }

func TestGrantFinalWrite(t *testing.T) {
	for _, mode := range []string{"account", "expired", "partial", "cancel", "ok"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			completed, ended, acquired := false, false, false
			c := &ClickHouse{grant: func(ctx context.Context) (*grantHold, error) {
				acquired = true
				h, _ := fakeGrant(fixtureRevision)(ctx)
				if mode == "expired" {
					h.expires = time.Now().Add(-time.Second)
				}
				h.end = func(ok bool) error { ended = true; completed = ok; return nil }
				return h, nil
			}}
			g := responseGuard{detail: c, binding: testID(1), allowed: func(context.Context, auth.Permission) error {
				if acquired && mode == "account" {
					return auth.ErrForbidden
				}
				if acquired && mode == "cancel" {
					cancel()
				}
				return nil
			}}
			w := httptest.NewRecorder()
			var out http.ResponseWriter = w
			if mode == "partial" {
				out = partialWrite{w}
			}
			g.release(ctx, out, auth.ReadSummary, object{"flows": "private"}, nil)
			if !ended || completed != (mode != "partial" && mode != "cancel") || strings.Contains(w.Body.String(), "private") != (mode == "ok") {
				t.Fatal("bad release")
			}
		})
	}
}
