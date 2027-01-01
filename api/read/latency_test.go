package read

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Independent fixture order for the compact wire projections. This file also
// runs unchanged against 9e27252, which requests named JSON objects.
var replayColumns = strings.Fields(`observed_ns selected bytes_delta packets_delta sampling family src_addr dst_addr
 protocol dst_port ingress_interface egress_interface ingress_vlan egress_vlan
 received_ns observed_from session_id observation_domain exported sequence set_index record_index
 start_ns end_ns src_port bytes_total packets_total direction nat_evidence sampling_legacy_interval
 sampling_legacy_algorithm sampling_selector_algorithm sampling_packet_interval sampling_packet_space unknown_fields unsupported_fields`)

func replayRow(at time.Time, i int, narrow bool) object {
	v := event(at, i)
	for _, key := range replayColumns {
		if _, ok := v[key]; !ok {
			v[key] = nil
		}
	}
	v["session_id"] = "00000000-0000-0000-0000-000000000002"
	v["bytes_delta"] = strconv.Itoa(100 + i%1400)
	v["protocol"] = 17
	v["src_addr"] = fmt.Sprintf("::ffff:10.0.%d.%d", i%300/256, i%256)
	v["dst_addr"] = fmt.Sprintf("::ffff:198.18.%d.%d", i%20000/256, i%256)
	if i%10 < 3 {
		v["family"] = 6
		v["src_addr"] = fmt.Sprintf("2001:db8::%x", i%300)
		v["dst_addr"] = fmt.Sprintf("2001:db8:1::%x", i%20000)
	}
	if i%24 == 0 && i/24 < 2075 {
		v["family"] = 4
		v["src_addr"] = "::ffff:192.0.2.14"
		v["dst_addr"] = "::ffff:198.51.100.42"
		v["protocol"] = 6
	} else if narrow {
		v["selected"] = 0
	}
	if i%100 == 0 {
		v["received_ns"] = strconv.FormatInt(at.Add(5*time.Minute).UnixNano(), 10)
	}
	if i%2 == 0 {
		v["sampling"] = "absent"
		v["sampling_legacy_interval"] = nil
	}
	return v
}

func replayEncode(e *json.Encoder, v object, sql string) error {
	if !strings.Contains(sql, "JSONCompactEachRow") {
		return e.Encode(v)
	}
	columns := replayColumns
	if !strings.Contains(sql, "session_id") {
		columns = columns[:14]
	}
	a := make([]any, len(columns))
	for i, k := range columns {
		a[i] = v[k]
	}
	return e.Encode(a)
}

// Run explicitly with FLOWWATCH_REPLAY=20. Each sample includes authorization,
// multipart loopback HTTP, decoding, coverage, grouping/paging and response
// serialization. No disk, engine or fixture generation in the timed section.
func TestLatencyReplay(t *testing.T) {
	count := 1
	repeats := os.Getenv("FLOWWATCH_REPLAY")
	diagnostic := repeats != ""
	only := os.Getenv("FLOWWATCH_ROWS")
	if diagnostic {
		n, err := strconv.Atoi(repeats)
		if err != nil || n < 1 {
			t.Fatal("FLOWWATCH_REPLAY must be a positive sample count")
		}
		count = n
	} else if only != "" {
		t.Fatal("set FLOWWATCH_REPLAY to select diagnostic sizes")
	} else {
		only = "450"
	}
	sizes := replaySizes(only)
	if len(sizes) == 0 {
		t.Fatal("FLOWWATCH_ROWS selected no replay sizes")
	}
	runReplay(t, count, sizes, diagnostic)
}

func replaySizes(only string) []int {
	var sizes []int
	for _, size := range []int{49999, 50000, 50001, 450, 1800, 10800, 43200, 4500, 18000, 45000} {
		if only == "" || strings.Contains(","+only+",", fmt.Sprintf(",%d,", size)) {
			sizes = append(sizes, size)
		}
	}
	return sizes
}

func replayStatusOK(size, code int, diagnostic bool) bool {
	if diagnostic && code == http.StatusGatewayTimeout {
		return true
	}
	if size > 50000 {
		return code == http.StatusServiceUnavailable
	}
	return code == http.StatusOK
}

func TestReplayGuards(t *testing.T) {
	if len(replaySizes("999")) != 0 || !slices.Equal(replaySizes("50000,450"), []int{50000, 450}) {
		t.Fatal("unexpected selection")
	}
	for _, code := range []int{200, 503, 504} {
		if replayStatusOK(450, code, false) != (code == 200) {
			t.Fatal("smoke", code)
		}
		if replayStatusOK(50000, code, true) != (code == 200 || code == 504) {
			t.Fatal("allowed", code)
		}
		if replayStatusOK(50001, code, true) != (code == 503 || code == 504) {
			t.Fatal("refusal", code)
		}
	}
}

func runReplay(t *testing.T, count int, sizes []int, diagnostic bool) {
	var payload atomic.Pointer[[]byte]
	var sql atomic.Value
	c := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		sql.Store(r.FormValue("query"))
		if b := payload.Load(); b != nil {
			w.Write(*b)
		}
	})
	l := setup(t, c)
	start := l.start
	for _, size := range sizes {
		duration := time.Hour
		switch size {
		case 450, 4500, 45000:
			duration = 15 * time.Minute
		case 10800:
			duration = 6 * time.Hour
		case 43200:
			duration = 24 * time.Hour
		}
		for _, op := range []string{"queryRankings", "queryFlows", "queryEntity"} {
			for _, filtered := range []bool{false, true} {
				if filtered && (size < 49999 || op == "queryEntity") {
					continue
				}
				body := object{"range": span{start, start.Add(duration)}}
				switch op {
				case "queryRankings":
					body["dimension"] = "address"
					body["limit"] = 5
					body["order_by"] = "bytes"
				case "queryFlows":
					body["limit"] = 50
				case "queryEntity":
					body["entity"] = object{"kind": "address", "value": "192.0.2.14"}
				}
				if filtered {
					f := object{"protocol": []int{6}}
					f["address"] = []string{"192.0.2.14"}
					body["filter"] = f
				}
				payload.Store(nil)
				l.query(l.admin, op, body, 200)
				var buf bytes.Buffer
				enc := json.NewEncoder(&buf)
				for i := 0; i < size; i++ {
					at := start.Add(time.Duration(i) * duration / time.Duration(size))
					must(t, replayEncode(enc, replayRow(at, i, filtered || op == "queryEntity"), sql.Load().(string)))
				}
				b := buf.Bytes()
				payload.Store(&b)
				// Measure wire-only loopback cost separately; streaming overlaps decoding.
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(b) }))
				var wire []float64
				for i := 0; i < count; i++ {
					began := time.Now()
					res, e := server.Client().Get(server.URL)
					must(t, e)
					got, e := io.Copy(io.Discard, res.Body)
					res.Body.Close()
					must(t, e)
					if got != int64(len(b)) {
						t.Fatal("incomplete replay")
					}
					wire = append(wire, float64(time.Since(began))/1e6)
				}
				server.Close()
				slices.Sort(wire)
				timings := map[int][]float64{}
				codes := map[int]int{}
				var alloc uint64
				runtime.GC()
				for i := 0; i <= count; i++ {
					r := req(l.admin, "POST", l.api[op].Path, body)
					w := httptest.NewRecorder()
					var before, after runtime.MemStats
					runtime.ReadMemStats(&before)
					then := time.Now()
					l.handler.ServeHTTP(w, r)
					elapsed := time.Since(then)
					runtime.ReadMemStats(&after)
					if !replayStatusOK(size, w.Code, diagnostic) {
						t.Fatalf("%s %d %d", op, size, w.Code)
					}
					if i == 0 {
						continue
					}
					codes[w.Code]++
					timings[w.Code] = append(timings[w.Code], float64(elapsed)/1e6)
					alloc += after.TotalAlloc - before.TotalAlloc
				}
				for code, ms := range timings {
					slices.Sort(ms)
					pct := func(q float64) float64 { return ms[int(math.Ceil(float64(len(ms))*q))-1] }
					t.Logf("REPLAY %d %s %t n=%d p50=%.2f p95=%.2f allocMiB=%.2f wireMiB=%.2f wireMs=%.2f status=%d codes=%v", size, op, filtered, len(ms), pct(.5), pct(.95), float64(alloc)/float64(count)/(1<<20), float64(len(b))/(1<<20), wire[(count-1)/2], code, codes)
				}
			}
		}
	}
}
