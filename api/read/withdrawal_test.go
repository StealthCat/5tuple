package read

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/StealthCat/FlowWatch/api/auth"
)

func TestDetailRevision(t *testing.T) {
	var revision atomic.Uint64
	var probes, reads atomic.Int32
	var change atomic.Bool
	revision.Store(1)
	cutoff := time.Now().Add(-24 * time.Hour).Unix()
	db := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.FormValue("query") == selectPolicy {
			probes.Add(1)
			fmt.Fprintf(w, "1\t24\t%d\t%d\n", cutoff, revision.Load())
			return
		}
		reads.Add(1)
		if change.Load() {
			revision.Add(1)
		}
	}))
	defer db.Close()
	c, err := NewClickHouse(db.URL, "reader", "synthetic", 24*time.Hour)
	must(t, err)
	l := setup(t, c)
	for _, check := range []DetailRevision{nil, func(context.Context) (uint64, error) { return 0, nil }, func(context.Context) (uint64, error) { return 1, unavailable }} {
		c.grant = fakeGrant(check)
		l.install()
		l.query(l.admin, "queryFlows", l.body(), 503)
		st := l.query(l.admin, "getStatus", nil, 200)
		if st["capabilities"].(object)["flows"] != "unavailable" {
			t.Fatal("unverified status")
		}
		l.query(l.viewer, "queryFlows", l.body(), 403)
		l.query(l.admin, "queryWindows", l.body(), 200)
	}
	if probes.Load() != 0 || reads.Load() != 0 {
		t.Fatal("contacted backend before local clearance")
	}
	// Permit the initial policy transport and its result, then rotate
	// the local grant immediately before the data SELECT.
	var checks atomic.Int32
	c.grant = fakeGrant(func(context.Context) (uint64, error) {
		if checks.Add(1) > 2 {
			return 2, nil
		}
		return 1, nil
	})
	l.query(l.admin, "queryFlows", l.body(), 503)
	if probes.Load() != 1 || reads.Load() != 0 {
		t.Fatal("data sent under a changed grant")
	}
	probes.Store(0)
	c.grant = fakeGrant(func(context.Context) (uint64, error) { return revision.Load(), nil })
	change.Store(true)
	l.query(l.admin, "queryFlows", l.body(), 503)
	if probes.Load() != 1 || reads.Load() != 1 {
		t.Fatal("changed grant must block second policy transport")
	}
	change.Store(false)
	l.query(l.admin, "queryFlows", l.body(), 200)
}

func TestWithdrawalDuringFinalAuthorization(t *testing.T) {
	for _, perm := range []auth.Permission{auth.ReadDetail, auth.ReadSummary} {
		for _, after := range []uint64{0, 2} {
			var revision atomic.Uint64
			revision.Store(1)
			waiting, resume, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
			guard := responseGuard{binding: testID(1), detail: &ClickHouse{grant: fakeGrant(func(context.Context) (uint64, error) { return revision.Load(), nil })},
				allowed: func(context.Context, auth.Permission) error { close(waiting); <-resume; return nil }}
			w := httptest.NewRecorder()
			go func() {
				defer close(done)
				guard.release(t.Context(), w, perm, object{"rows": []string{"private"}, "capabilities": object{"flows": "available"}}, nil)
			}()
			<-waiting
			revision.Store(after)
			close(resume)
			<-done
			if w.Code != 503 || w.Body.String() != "{\"error\":\"unavailable\"}\n" {
				t.Fatal("released stale response", perm, after)
			}
		}
	}
}
