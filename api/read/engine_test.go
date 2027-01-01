//go:build clickhouse

package read

import (
	"context"
	"crypto/rand"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestDisposableClickHouse always creates its own loopback container. It accepts
// no database address and never applies migrations to a caller-supplied server.
func TestDisposableClickHouse(t *testing.T) {
	const image = "clickhouse/clickhouse-server:25.8@sha256:0152dd511befe6a2c2ef53e930726179669b08116da78500b37c51c96ff5ee77"
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	admin, reader := rand.Text(), rand.Text()
	config, err := filepath.Abs("../../storage/clickhouse/server/flowwatch.xml")
	must(t, err)
	cmd := exec.CommandContext(ctx, "docker", "run", "-d", "--memory", "2g", "-p", "127.0.0.1::8123",
		"-v", config+":/etc/clickhouse-server/config.d/flowwatch.xml:ro", "-e", "CLICKHOUSE_USER=test_admin",
		"-e", "CLICKHOUSE_PASSWORD", "-e", "CLICKHOUSE_DEFAULT_ACCESS_MANAGEMENT=1", image)
	cmd.Env = append(os.Environ(), "CLICKHOUSE_PASSWORD="+admin)
	b, err := cmd.Output()
	must(t, err)
	id := strings.TrimSpace(string(b))
	if len(id) != 64 {
		t.Fatal("unexpected container ID")
	}
	t.Cleanup(func() {
		if err := exec.Command("docker", "rm", "-f", "-v", id).Run(); err != nil {
			t.Error("container cleanup failed")
		}
	})
	port, err := exec.CommandContext(ctx, "docker", "port", id, "8123/tcp").Output()
	must(t, err)
	endpoint := "http://" + strings.TrimSpace(string(port))
	ch, err := NewClickHouse(endpoint, "test_reader", reader, 24*time.Hour)
	must(t, err)
	execute := func(sql string) bool {
		r, err := http.NewRequestWithContext(ctx, "POST", endpoint, strings.NewReader(sql))
		must(t, err)
		r.SetBasicAuth("test_admin", admin)
		res, err := ch.client.Do(r)
		if err != nil {
			return false
		}
		defer res.Body.Close()
		return res.StatusCode == 200
	}
	for !execute("SELECT 1") {
		if ctx.Err() != nil {
			t.Fatal("server did not start")
		}
		time.Sleep(250 * time.Millisecond)
	}
	run := func(sql string) {
		t.Helper()
		if !execute(sql) {
			t.Fatal("fixture setup failed")
		}
	}
	run("CREATE DATABASE flowwatch")
	paths, err := filepath.Glob("../../storage/clickhouse/migrations/*.sql")
	must(t, err)
	for _, path := range paths {
		sql, err := os.ReadFile(path)
		must(t, err)
		for _, statement := range strings.Split(strings.ReplaceAll(string(sql), "\r\n", "\n"), ";\n") {
			if s := strings.TrimSpace(statement); s != "" {
				run(s)
			}
		}
	}
	run("CREATE USER test_reader IDENTIFIED BY '" + reader + "' DEFAULT ROLE flowwatch_read_flows")
	run("GRANT flowwatch_read_flows TO test_reader")
	run("INSERT INTO flowwatch.policy VALUES (1,true,now()-7200,now(),24,3,3)")
	run(`INSERT INTO flowwatch.events
 (exporter_id,session_id,observed_at,received_at,observed_from,hour,expires_at,family,src_addr,dst_addr,ingress_vlan,bytes_delta,direction)
 SELECT toUUID('00000000-0000-0000-0000-000000000001'),generateUUIDv4(),now()-120,now(),'export',
 toStartOfHour(now()-120),toStartOfHour(now()-120)+INTERVAL 24 HOUR,4,toIPv6('192.0.2.14'),toIPv6('198.51.100.42'),0,
 toUInt64('18446744073709551615'),'egress' FROM numbers(2)`)
	// Pair this synthetic policy with the writer's on-disk v1 format.
	recordDir := t.TempDir()
	grant := strings.Replace(grantFixture, "1798735491000000001", "1", 1)
	must(t, os.WriteFile(filepath.Join(recordDir, "detail.json"), []byte(grant), 0644))
	ch.grant = fakeGrant(RecordRevision(recordDir))
	l := setup(t, ch)
	now := time.Now().UTC()
	body := object{"range": span{now.Add(-time.Hour), now}, "limit": 1,
		"filter": object{"address": []string{"192.0.2.0/24"}, "vlan": []int{0}, "direction": []string{"egress"}}}
	page := l.query(l.admin, "queryFlows", body, 200)
	if page["totals"].(object)["bytes"].(object)["value"] != "36893488147419103230" {
		t.Fatal("filtered sum")
	}
	body["cursor"] = page["next_cursor"]
	l.query(l.admin, "queryFlows", body, 200)
	// Both compact projections must read the retention view. Even an
	// empty match preserves evidence from the two underlying events.
	for _, dimension := range []string{"vlan", "address"} {
		ranked := l.query(l.admin, "queryRankings", object{"range": body["range"], "dimension": dimension, "filter": body["filter"]}, 200)
		if ranked["totals"].(object)["bytes"].(object)["value"] != "36893488147419103230" {
			t.Fatal("ranking sum", dimension)
		}
	}
	for _, ip := range []string{"192.0.2.14", "2001:db8::1"} {
		entity := l.query(l.admin, "queryEntity", object{"range": body["range"], "entity": object{"kind": "address", "value": ip}}, 200)
		want := "2"
		if ip == "2001:db8::1" {
			want = "0"
		}
		if entity["as_source"].(object)["records"] != want || entity["coverage"].(object)["state"] == "none" {
			t.Fatal("entity or coverage mismatch")
		}
	}
	run("INSERT INTO flowwatch.policy VALUES (2,false,now(),now(),0,0,0)")
	l.query(l.admin, "queryFlows", body, 410)
}
