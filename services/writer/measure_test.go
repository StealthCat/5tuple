package main

import (
	"context"
	"fmt"
	"math/rand"
	"os"
	"strings"
	"testing"
	"time"
)

// TestMeasure measures what sizing needs. The flows are synthetic: 200 local hosts,
// 5,000 remote ones and random ports and counters, so they compress badly.
func TestMeasure(t *testing.T) {
	if os.Getenv("FLOWWATCH_MEASURE") != "1" {
		t.Skip("set FLOWWATCH_MEASURE=1 as well to measure row size and speed")
	}
	s := startServer(t)
	s.setUp()
	// Two whole hours that are far enough from expiry.
	now := time.Now().UTC()
	from := now.Truncate(time.Hour).Add(-3 * time.Hour)
	s.enable(keep, now.Add(-24*time.Hour))
	s.maintain(s.maintainer(now))

	const n = 500000
	r := rand.New(rand.NewSource(1))
	var input strings.Builder
	for i := range n {
		end := from.Add(time.Duration(i) * 2 * time.Hour / n)
		local, remote := fmt.Sprintf("10.0.0.%d", 1+r.Intn(200)), fmt.Sprintf("198.18.%d.%d", r.Intn(20), r.Intn(250))
		packets := 1 + r.Intn(1<<r.Intn(16))
		fmt.Fprintf(&input, `{"schema":"flow-v1","kind":"flow","exporter_id":"00000000000000000000000000000001","session_id":"00000000000000000000000000000002",`+
			`"observation_domain":1,"template_id":256,"template_revision":1,"export_utc":%q,"received_utc":%q,"sequence":%d,"set_index":0,"record_index":%d,`+
			`"flow":{"start_utc":%q,"end_utc":%q,"family":4,"src_addr":%q,"dst_addr":%q,"src_port":%d,"dst_port":443,"protocol":6,"ingress_interface":1,"egress_interface":2,`+
			`"bytes_delta":"%d","packets_delta":"%d","direction":"ingress","sampling":"unknown"}}`+"\n",
			end.Add(time.Second).Format("2006-01-02T15:04:05Z"), end.Add(time.Second+time.Duration(r.Intn(1e8))).Format(time.RFC3339Nano), i, i%20,
			end.Add(-time.Duration(r.Intn(60000))*time.Millisecond).Format("2006-01-02T15:04:05.000Z"), end.Format("2006-01-02T15:04:05.000Z"),
			local, remote, 32768+r.Intn(28000), packets*(64+r.Intn(1400)), packets)
	}
	w := s.writer(now)
	w.batchSize = 5000 // the default
	began := time.Now()
	w.queueAge = day // the receipt times are part of the measurement
	if err := feedAsIs(w, input.String()); err != nil {
		t.Fatal(err)
	}
	took := time.Since(began)
	if w.metrics().Written != n {
		t.Fatalf("%+v", w.metrics())
	}
	t.Logf("written: %d events, %.0f per second", n, n/took.Seconds())
	size := "SELECT round(sum(bytes_on_disk) / sum(rows), 1), count() FROM system.parts WHERE active AND database = 'flowwatch' AND table = "
	t.Logf("incoming, bytes per row and parts: %s", s.value("test_admin", size+"'incoming'"))
	m := s.maintainer(now)
	began = time.Now()
	result := s.maintain(m)
	t.Logf("check of %d events and rollup of %d hours: %s", result.Admitted, result.HoursBuilt, time.Since(began).Round(time.Millisecond))
	s.expect("test_read_totals", "SELECT sum(flows) FROM flowwatch.live_hourly", fmt.Sprint(n))
	t.Logf("events, bytes per row and parts: %s", s.value("test_admin", size+"'events'"))
	if err := s.admin.exec(context.Background(), "OPTIMIZE TABLE flowwatch.events FINAL", nil); err != nil {
		t.Fatal(err)
	}
	t.Logf("events, bytes per row and parts when merged: %s", s.value("test_admin", size+"'events'"))
	t.Logf("container memory: %s", docker(t, "stats", "--no-stream", "--format", "{{.MemUsage}}", s.container))
}
