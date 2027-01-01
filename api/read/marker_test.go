package read

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/StealthCat/FlowWatch/api/auth"
)

const markerFixture = "withdrawn-1798735491000"

func TestMarkerDirectory(t *testing.T) {
	dir := t.TempDir()
	if clearOfWithdrawals(t.Context(), filepath.Join(dir, "missing")) {
		t.Fatal("unverifiable listing")
	}
	for _, name := range []string{"withdrawn-0123456789012", "withdrawn-123456789012", "withdrawn-12345678901234", "withdrawn-1798735491000.tmp", "detail.json"} {
		must(t, os.WriteFile(filepath.Join(dir, name), nil, 0644))
	}
	if !clearOfWithdrawals(t.Context(), dir) {
		t.Fatal("non-marker interfered")
	}
	if clearOfWithdrawals(t.Context(), filepath.Join(dir, "detail.json")) {
		t.Fatal("not a directory")
	}
	must(t, os.Mkdir(filepath.Join(dir, markerFixture), 0700))
	if clearOfWithdrawals(t.Context(), dir) {
		t.Fatal("marker name ignored")
	}
}

func TestMarkerOverridesMatchingGrant(t *testing.T) {
	dir := t.TempDir()
	must(t, os.WriteFile(filepath.Join(dir, "detail.json"), []byte(grantFixture), 0644))
	marker := filepath.Join(dir, markerFixture)
	var calls atomic.Int32
	var withdraw atomic.Bool
	start := time.Now().UTC().Truncate(time.Hour).Add(-time.Hour)
	db := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		sql := r.FormValue("query")
		if sql == selectPolicy {
			fmt.Fprintf(w, "1\t24\t%d\t1798735491000000001\n", time.Now().Add(-24*time.Hour).Unix())
			return
		}
		if withdraw.Load() {
			if err := os.WriteFile(marker, nil, 0644); err != nil {
				t.Error(err)
			}
		}
		if err := replayEncode(json.NewEncoder(w), event(start.Add(time.Minute), 1), sql); err != nil {
			t.Error(err)
		}
	}))
	defer db.Close()
	open := func() *lab {
		c, err := NewClickHouse(db.URL, "reader", "synthetic", 24*time.Hour)
		must(t, err)
		c.grant = fakeGrant(RecordRevision(dir))
		l := setup(t, c)
		l.start = start
		return l
	}
	l := open()
	if l.query(l.admin, "getStatus", nil, 200)["capabilities"].(object)["flows"] != "available" ||
		l.query(l.admin, "queryFlows", l.body(), 200)["totals"].(object)["records"] != "1" {
		t.Fatal("positive control")
	}
	before := calls.Load()
	withdraw.Store(true)
	l.query(l.admin, "queryFlows", l.body(), 503)
	if calls.Load() != before+2 {
		t.Fatal("unexpected transport after withdrawal")
	}
	before = calls.Load()
	for _, app := range []*lab{l, open()} {
		st := app.query(app.admin, "getStatus", nil, 200)
		for _, capability := range []string{"flows", "rankings", "entities"} {
			if st["capabilities"].(object)[capability] != "unavailable" || st["retention"].(object)["detail_seconds"] != nil {
				t.Fatal("stale status")
			}
		}
		app.query(app.admin, "queryFlows", app.body(), 503)
		app.query(app.admin, "queryWindows", app.body(), 200)
	}
	if calls.Load() != before {
		t.Fatal("backend contacted despite marker")
	}
}

func TestMarkerDuringFinalAuthorization(t *testing.T) {
	for _, perm := range []auth.Permission{auth.ReadSummary, auth.ReadDetail} {
		dir := t.TempDir()
		must(t, os.WriteFile(filepath.Join(dir, "detail.json"), []byte(grantFixture), 0644))
		check := RecordRevision(dir)
		rev, err := check(t.Context())
		must(t, err)
		guard := responseGuard{binding: testID(rev), detail: &ClickHouse{grant: fakeGrant(check)}, allowed: func(context.Context, auth.Permission) error {
			// A fallback rename may leave a marker whose bytes still look like a grant.
			must(t, os.WriteFile(filepath.Join(dir, markerFixture), []byte(grantFixture), 0644))
			return nil
		}}
		w := httptest.NewRecorder()
		guard.release(t.Context(), w, perm, object{"rows": []string{"private"}, "capabilities": object{"flows": "available"}}, nil)
		if w.Code != 503 || w.Body.String() != "{\"error\":\"unavailable\"}\n" {
			t.Fatal("late response escaped", perm)
		}
	}
}
