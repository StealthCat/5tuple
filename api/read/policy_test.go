package read

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestDetailPolicyUTC(t *testing.T) {
	at := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	for _, d := range []time.Duration{-1, 0, 1} {
		now := at.Add(d)
		p, err := parsePolicy(fmt.Sprintf("1\t2\t%d\t1", now.Add(-2*time.Hour).Unix()), 24*time.Hour, now)
		must(t, err)
		want := at.Add(-time.Hour)
		if d < 0 {
			want = want.Add(-time.Hour)
		}
		if !p.floor.Equal(want) || p.retention != 2*time.Hour {
			t.Fatal("UTC hour boundary", d)
		}
	}
}

func TestStoredDetailPolicy(t *testing.T) {
	var answer atomic.Value
	var data, checks atomic.Int32
	var disableDuringRead, shortenDuringRead atomic.Bool
	const off = "0\t0\t4102444800\t1\n"
	on := func(hours int) string {
		return fmt.Sprintf("1\t%d\t%d\t1\n", hours, time.Now().Add(-time.Duration(hours)*time.Hour).Unix())
	}
	answer.Store(on(24))
	db := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.FormValue("query") == selectPolicy {
			checks.Add(1)
			body := answer.Load().(string)
			if body == "outage" {
				http.Error(w, "private", 503)
				return
			}
			fmt.Fprint(w, body)
			return
		}
		data.Add(1)
		if shortenDuringRead.Load() {
			answer.Store(on(2))
		}
		if disableDuringRead.Load() {
			answer.Store(off)
		}
	}))
	defer db.Close()
	c, err := NewClickHouse(db.URL, "reader", "synthetic", 6*time.Hour)
	must(t, err)
	c.grant = fakeGrant(fixtureRevision)
	l := setup(t, c)
	status := func(state string, seconds any) {
		t.Helper()
		st := l.query(l.admin, "getStatus", nil, 200)
		for _, k := range []string{"flows", "entities", "rankings"} {
			if st["capabilities"].(object)[k] != state || st["retention"].(object)["detail_seconds"] != seconds {
				t.Fatal("stale status", k, state)
			}
		}
	}
	l.query(l.viewer, "getStatus", nil, 200)
	l.query(l.viewer, "queryFlows", l.body(), 403)
	if checks.Load() != 0 {
		t.Fatal("policy exposed to viewer")
	}
	status("available", float64(21600))
	shortenDuringRead.Store(true)
	l.query(l.admin, "queryFlows", l.body(), 503)
	shortenDuringRead.Store(false)
	status("available", float64(7200))
	if l.query(l.admin, "queryFlows", l.body(), 200)["totals"].(object)["records"] != "0" {
		t.Fatal("allowed empty")
	}
	disableDuringRead.Store(true)
	l.query(l.admin, "queryFlows", l.body(), 403)
	disableDuringRead.Store(false)
	for range 2 {
		status("disabled", nil)
		l.query(l.admin, "queryFlows", l.body(), 403)
		l.install()
	}
	for _, bad := range []string{"outage", "", on(2) + on(2), "1\t2\t0\t1\n", "1\t25\t3\t1\n", strings.TrimSuffix(on(2), "1\n") + "0\n", "bad\n", strings.Repeat("1", 129), "1\t2\t123"} {
		answer.Store(bad)
		status("unavailable", nil)
		l.query(l.admin, "queryFlows", l.body(), 503)
		l.query(l.admin, "queryWindows", l.body(), 200)
	}
	if data.Load() != 3 {
		t.Fatal("data read without verified policy")
	}
	answer.Store(on(24))
	status("available", float64(21600))
}

func TestDetailLimitBeforeTotals(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Hour)
	c := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		for i, at := range []time.Time{now.Add(-2 * time.Hour), now.Add(-time.Hour)} {
			if err := replayEncode(json.NewEncoder(w), event(at, i), r.FormValue("query")); err != nil {
				t.Error(err)
			}
		}
	})
	c.retention = 2 * time.Hour
	l := setup(t, c)
	q := object{"range": span{now.Add(-3 * time.Hour), now}, "limit": 1}
	got := l.query(l.admin, "queryFlows", q, 200)
	if got["totals"].(object)["records"] != "1" || got["next_cursor"] != nil {
		t.Fatal("expired detail entered totals or snapshot")
	}
}
