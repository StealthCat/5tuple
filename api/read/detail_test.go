package read

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// The fixture speaks the multipart ClickHouse HTTP protocol on loopback.
// The opt-in engine test exercises SQL separately.
func fixture(t *testing.T, h http.HandlerFunc) *ClickHouse {
	t.Helper()
	secret := rand.Text()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if !ok || user != "reader" || pass != secret || r.Method != "POST" || r.RequestURI != "/" {
			t.Error("unexpected transport")
			return
		}
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Error(err)
			return
		}
		sql := r.FormValue("query")
		if sql == selectPolicy {
			fmt.Fprintf(w, "1\t24\t%d\t1\n", time.Now().Add(-24*time.Hour).Unix())
			return
		}
		if !strings.Contains(sql, "FROM flowwatch.live_flows") || !strings.Contains(sql, "{source:UUID}") ||
			strings.Contains(sql, source) || r.FormValue("param_start") == "" || r.FormValue("param_end") == "" {
			t.Error("unbound query")
		}
		h(w, r)
	}))
	t.Cleanup(srv.Close)
	c, err := NewClickHouse(srv.URL, "reader", secret, 24*time.Hour)
	must(t, err)
	c.grant = fakeGrant(fixtureRevision)
	return c
}

func fixtureRevision(context.Context) (uint64, error) { return 1, nil }

func event(at time.Time, n int) object {
	return object{"session_id": "synthetic", "observation_domain": 42, "exported": at.Unix(), "sequence": 10, "set_index": 0, "record_index": n,
		"observed_ns": fmt.Sprint(at.UnixNano()), "received_ns": fmt.Sprint(at.Add(time.Second).UnixNano()), "observed_from": "end",
		"end_ns": fmt.Sprint(at.UnixNano()), "family": 4, "src_addr": "::ffff:192.0.2.14", "dst_addr": "::ffff:198.51.100.42",
		"protocol": 6, "dst_port": 443, "ingress_vlan": 0, "egress_vlan": 0, "bytes_delta": "18446744073709551615", "bytes_total": "10",
		"direction": "egress", "nat_evidence": "absent", "sampling": "record", "sampling_legacy_interval": 100, "selected": 1,
		"unknown_fields": []string{"src_port"}, "unsupported_fields": []string{"packets_delta"}}
}

func TestFlowSnapshotAndWithdrawal(t *testing.T) {
	start := time.Now().UTC().Truncate(time.Hour).Add(-time.Hour)
	var phase atomic.Int32
	c := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		write := func(row object) {
			if err := replayEncode(json.NewEncoder(w), row, r.FormValue("query")); err != nil {
				t.Error(err)
			}
		}
		if phase.Load() > 0 {
			write(event(start.Add(55*time.Minute), 3))
		}
		if phase.Load() < 2 {
			write(event(start.Add(time.Minute), 1))
		}
		b := event(start.Add(40*time.Minute), 2)
		b["sampling"] = "absent"
		write(b)
	})
	l := setup(t, c)
	l.start = start
	body := l.body()
	body["limit"] = 1
	body["order_by"] = "bytes"
	first := l.query(l.admin, "queryFlows", body, 200)
	totals := first["totals"].(object)
	if totals["bytes"].(object)["value"] != "36893488147419103230" || totals["packets"].(object)["value"] != nil ||
		first["sampling"].(object)["state"] != "mixed" {
		t.Fatal("incorrect observed totals")
	}
	row := first["flows"].([]any)[0].(object)
	fields := row["flow"].(object)
	if fields["src_addr"] != "192.0.2.14" || fields["src_port"] != "unknown" || fields["packets_delta"] != "unsupported" {
		t.Fatal("flow fidelity")
	}
	body["cursor"] = first["next_cursor"]
	l.query(l.admin, "queryWindows", object{"range": body["range"], "limit": 1, "cursor": body["cursor"]}, 400)
	body["order_by"] = "observed"
	l.query(l.admin, "queryFlows", body, 400)
	body["order_by"] = "bytes"
	phase.Store(1)
	second := l.query(l.admin, "queryFlows", body, 200)
	if second["flows"].([]any)[0].(object)["id"] == row["id"] || second["next_cursor"] != nil ||
		second["totals"].(object)["records"] != "2" {
		t.Fatal("unstable snapshot")
	}
	phase.Store(2)
	if l.query(l.admin, "queryFlows", body, 410)["error"] != "cursor_expired" {
		t.Fatal("withdrawal")
	}
}

func TestContractReplayAndFilters(t *testing.T) {
	var hits atomic.Int32
	c := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		sql := r.FormValue("query")
		if strings.Contains(sql, "192.0.2.") || strings.Contains(sql, "egress'") {
			t.Error("filter in SQL")
		}
		if strings.Contains(sql, "isIPAddressInRange") && !strings.Contains(sql, "family = 4") {
			t.Error("family missing")
		}
		start, err := strconv.ParseInt(r.FormValue("param_start"), 10, 64)
		if err != nil {
			t.Error("invalid start parameter")
			return
		}
		at := time.Unix(0, start).UTC()
		if err := replayEncode(json.NewEncoder(w), event(at, 1), sql); err != nil {
			t.Error(err)
		}
	})
	l := setup(t, c)
	for _, id := range []string{"queryRankings", "queryFlows", "queryEntity"} {
		l.query(l.viewer, id, l.body(), 403)
	}
	if hits.Load() != 0 {
		t.Fatal("viewer reached detail")
	}
	if l.query(l.viewer, "getStatus", nil, 200)["capabilities"].(object)["flows"] != "not_permitted" {
		t.Fatal("revealed detail settings")
	}
	if l.query(l.admin, "getStatus", nil, 200)["capabilities"].(object)["flows"] != "available" {
		t.Fatal("detail off")
	}
	b, err := os.ReadFile(contracts + "/examples.json")
	must(t, err)
	var examples []struct {
		Operation string
		Request   object
		Status    int
	}
	must(t, json.Unmarshal(b, &examples))
	for _, ex := range examples {
		switch ex.Status {
		case 200:
			l.query(l.admin, ex.Operation, ex.Request, 200)
		case 400:
			l.query(l.admin, ex.Operation, ex.Request, 400)
		}
	}
	body := object{"range": span{l.start, l.start.Add(time.Hour)}, "dimension": "vlan",
		"filter": object{"vlan": []int{0, 5}, "address": []string{"192.0.2.0/24"}, "direction": []string{"egress"}}}
	result := l.query(l.admin, "queryRankings", body, 200)
	item := result["items"].([]any)[0].(object)
	if item["key"] != float64(0) || item["totals"].(object)["records"] != "1" {
		t.Fatal("duplicate or missing VLAN zero")
	}
	n := hits.Load()
	for _, bad := range []object{
		{"order_by": "other"}, {"filter": object{"address": []string{"192.0.2.1/24"}}},
		{"range": span{l.start, l.start.Add(25 * time.Hour)}},
	} {
		q := l.body()
		for k, v := range bad {
			q[k] = v
		}
		l.query(l.admin, "queryFlows", q, 400)
	}
	if hits.Load() != n {
		t.Fatal("invalid request accessed data")
	}
}

func TestBackendCancellationAndRedaction(t *testing.T) {
	started := make(chan struct{})
	stopped := make(chan struct{})
	var n atomic.Int32
	c := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch n.Add(1) {
		case 1:
			http.Error(w, "private diagnostic", 500)
		case 2:
			fmt.Fprintln(w, "not JSON")
		default:
			close(started)
			select {
			case <-r.Context().Done():
				close(stopped)
			case <-time.After(3 * time.Second):
				t.Error("query not canceled")
			}
		}
	})
	l := setup(t, c)
	for range 2 {
		l.query(l.admin, "queryFlows", l.body(), 503)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r := req(l.admin, "POST", l.api["queryFlows"].Path, l.body()).WithContext(ctx)
	w := httptest.NewRecorder()
	done := make(chan struct{})
	go func() { l.handler.ServeHTTP(w, r); close(done) }()
	select {
	case <-started:
		cancel()
	case <-time.After(5 * time.Second):
		t.Fatal("no upstream request")
	}
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("upstream still running")
	}
	<-done
	if w.Code != 504 {
		t.Fatal(w.Code)
	}
}

type DetailRevision func(context.Context) (uint64, error)

func testID(rev uint64) grantID {
	return grantID{revision: rev, generation: strings.Repeat("a", 64), policyBound: true}
}
func fakeGrant(f DetailRevision) grantCheck {
	return func(ctx context.Context) (*grantHold, error) {
		if f == nil {
			return nil, unavailable
		}
		rev, e := f(ctx)
		if e != nil || rev == 0 {
			return nil, unavailable
		}
		return &grantHold{id: testID(rev), expires: time.Now().Add(time.Second), end: func(bool) error { return nil }}, nil
	}
}
