package read

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Simulate a selective or no-match ranking. Every source event counts
// against the refusal limit, even if none contributes to the answer.
func TestProjectionRangeLimit(t *testing.T) {
	at := time.Date(2026, 12, 1, 13, 0, 0, 0, time.UTC)
	var count atomic.Int32
	var line bytes.Buffer
	row := event(at, 1)
	row["selected"] = 0
	must(t, replayEncode(json.NewEncoder(&line), row, "JSONCompactEachRow"))
	ch := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write(bytes.Repeat(line.Bytes(), int(count.Load())))
	})
	q := request{Range: span{at, at.Add(time.Minute)}, Dimension: "address", Filter: filter{Protocol: []uint64{17}}}
	for _, n := range []int{49999, 50000, 50001} {
		count.Store(int32(n))
		rows, err := ch.read(context.Background(), source, q, testID(1))
		if n > 50000 {
			if err != unavailable || rows != nil {
				t.Fatal("expected full refusal")
			}
		} else if err != nil || len(rows) != n || rows[0].selected {
			t.Fatal("lost source coverage", n, len(rows), err)
		}
	}
	q.Range = span{at.Add(-time.Minute), at}
	count.Store(1)
	if rows, err := ch.read(t.Context(), source, q, testID(1)); err != unavailable || rows != nil {
		t.Fatal("accepted exclusive end")
	}
}

// Deliberately partial minutes, one unselected minute, one missing minute.
// These expectations use the API representation, independent of column positions.
func TestProjectionEquivalence(t *testing.T) {
	base := time.Now().UTC().Truncate(time.Hour).Add(-time.Hour)
	start, end := base.Add(15*time.Second), base.Add(3*time.Minute+15*time.Second)
	v4 := event(start, 1)
	v6 := event(end.Add(-time.Millisecond), 2)
	v6["family"], v6["src_addr"], v6["dst_addr"] = 6, "2001:db8::1", "2001:db8::2"
	v6["sampling"] = "absent"
	v6["bytes_delta"] = "0"
	v6["protocol"] = 17
	hidden := event(base.Add(time.Minute), 3)
	hidden["selected"] = 0
	var empty, changed atomic.Bool
	ch := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		sql := r.FormValue("query")
		if !strings.Contains(sql, "LIMIT 50001") || !strings.Contains(sql, "FORMAT JSONCompactEachRow") ||
			!strings.Contains(sql, "observed_at < fromUnixTimestamp64Nano({end:Int64})") {
			t.Error("lost query bounds")
		}
		for _, original := range []object{v6, hidden, v4} {
			row := object{}
			for k, v := range original {
				row[k] = v
			}
			if empty.Load() {
				row["selected"] = 0
			}
			if changed.Load() {
				row["bytes_total"] = "999"
			}
			if err := replayEncode(json.NewEncoder(w), row, sql); err != nil {
				t.Error(err)
			}
		}
	})
	l := setup(t, ch)
	window := span{start, end}
	args := object{"range": window, "order_by": "bytes", "limit": 1}
	page := l.query(l.admin, "queryFlows", args, 200)
	cover := page["coverage"].(object)
	gaps := cover["gaps"].([]any)
	if cover["state"] != "partial" || len(gaps) != 1 || gaps[0].(object)["start_utc"] != utc(base.Add(2*time.Minute)) ||
		gaps[0].(object)["end_utc"] != utc(base.Add(3*time.Minute)) {
		t.Fatal("coverage must include unmatched events", cover)
	}
	totals := object{"records": "2", "bytes": object{"value": "18446744073709551615", "reported_records": "2"}, "packets": object{"value": nil, "reported_records": "0"}}
	check := func(data object) {
		t.Helper()
		if !reflect.DeepEqual(data["coverage"], cover) || !reflect.DeepEqual(data["totals"], totals) ||
			!reflect.DeepEqual(data["sampling"], object{"state": "mixed", "records_with_evidence": "1"}) {
			t.Fatal("projection mismatch", data["totals"], data["sampling"])
		}
	}
	check(page)
	first := page["flows"].([]any)[0].(object)
	key, _ := json.Marshal([]any{"synthetic", 42, start.Unix(), 10, 0, 1})
	hash := sha256.Sum256(append([]byte(source), key...))
	if first["id"] != fmt.Sprintf("%x", hash[:16]) || first["observed_utc"] != utc(start) || first["received_utc"] != utc(start.Add(time.Second)) {
		t.Fatal("replay identity or boundary changed")
	}
	expected := object{"family": float64(4), "src_addr": "192.0.2.14", "dst_addr": "198.51.100.42", "dst_port": float64(443),
		"src_port": "unknown", "ingress_vlan": float64(0), "egress_vlan": float64(0), "protocol": float64(6), "bytes_delta": "18446744073709551615", "bytes_total": "10", "packets_delta": "unsupported",
		"direction": "egress", "end_utc": utc(start), "sampling": object{"source": "record", "legacy_interval": float64(100)}}
	if !reflect.DeepEqual(first["flow"], expected) {
		t.Fatal("field mismatch", first["flow"])
	}
	args["cursor"] = page["next_cursor"]
	second := l.query(l.admin, "queryFlows", args, 200)
	check(second)
	if second["flows"].([]any)[0].(object)["flow"].(object)["src_addr"] != "2001:db8::1" || second["next_cursor"] != nil {
		t.Fatal("wrong page")
	}
	for dim, n := range map[string]int{"address": 4, "src_addr": 2, "dst_addr": 2, "protocol": 2, "dst_port": 1, "interface": 0, "vlan": 1} {
		ranked := l.query(l.admin, "queryRankings", object{"range": window, "dimension": dim}, 200)
		check(ranked)
		if len(ranked["items"].([]any)) != n {
			t.Fatal("wrong distinct count", dim)
		}
	}
	changed.Store(true)
	l.query(l.admin, "queryFlows", args, 410)
	empty.Store(true)
	for op, body := range map[string]object{
		"queryEntity":   {"range": window, "entity": object{"kind": "address", "value": "2001:db8::7"}},
		"queryRankings": {"range": window, "dimension": "address", "filter": object{"protocol": []int{1}}},
		"queryFlows":    {"range": window, "filter": object{"protocol": []int{1}}},
	} {
		data := l.query(l.admin, op, body, 200)
		if !reflect.DeepEqual(data["coverage"], cover) || data["sampling"].(object)["state"] != "none" {
			t.Fatal("empty match lost evidence", op)
		}
	}
}

func TestProjectionRefusesMalformedRows(t *testing.T) {
	for _, patch := range []object{{"selected": 2}, {"src_addr": "invalid"}, {"observed_ns": nil}, {"bytes_delta": "18446744073709551616"}, {"received_ns": "bad"}, {"observed_from": "bad"}, {"session_id": nil}, {"unsupported_fields": []any{17}}} {
		v := event(time.Now(), 1)
		for k, x := range patch {
			v[k] = x
		}
		var b bytes.Buffer
		must(t, replayEncode(json.NewEncoder(&b), v, "session_id JSONCompactEachRow"))
		var row compactRow
		must(t, json.Unmarshal(b.Bytes(), &row))
		if _, err := row.decode(source, true, ""); err == nil {
			t.Fatal("accepted malformed event", patch)
		}
		if _, err := row[:len(row)-1].decode(source, true, ""); err == nil {
			t.Fatal("accepted truncated event")
		}
	}
}
