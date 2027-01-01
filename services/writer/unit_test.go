package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"
)

const contract = "../../contracts/flow-v1/"

func readFile(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return bytes.ReplaceAll(b, []byte("\r\n"), []byte("\n"))
}

func TestSchemaMatchesContract(t *testing.T) {
	if !bytes.Equal(readFile(t, contract+"schema.json"), readFile(t, "flow-v1.schema.json")) {
		t.Fatal("flow-v1.schema.json differs from the contract. Copy it again and review the parser.")
	}
}

func parse(t *testing.T, line string) (event, error) {
	t.Helper()
	s, err := compileSchema()
	if err != nil {
		t.Fatal(err)
	}
	return parseEvent(s, []byte(line))
}

func contractLines(t *testing.T) []string {
	return strings.Split(strings.TrimSpace(string(readFile(t, contract+"valid.jsonl"))), "\n")
}

func TestContractCases(t *testing.T) {
	flows, capabilities := 0, 0
	for i, line := range contractLines(t) {
		switch _, err := parse(t, line); err {
		case nil:
			flows++
		case errCapabilities:
			capabilities++
		default:
			t.Errorf("valid line %d refused", i+1)
		}
	}
	if flows != 7 || capabilities != 4 {
		t.Errorf("%d flows and %d capabilities", flows, capabilities)
	}
	var cases []struct {
		Reason string
		Row    json.RawMessage
	}
	if err := json.Unmarshal(readFile(t, contract+"invalid.json"), &cases); err != nil || len(cases) == 0 {
		t.Fatal("no invalid cases", err)
	}
	for _, c := range cases {
		if _, err := parse(t, string(c.Row)); err != errInvalid {
			t.Errorf("%s: got %v", c.Reason, err)
		}
	}
	first := contractLines(t)[1]
	for name, line := range map[string]string{
		"blank": "", "trailing data": first + " {}", "bad UTF-8": first + "\xff", "truncated": first[:len(first)-1],
		"duplicate key":               strings.Replace(first, `"sequence":20`, `"sequence":20,"sequen\u0063e":20`, 1),
		"time ClickHouse can't store": strings.Replace(first, `"start_utc":"2026`, `"start_utc":"1926`, 1),
	} {
		if _, err := parse(t, line); err != errInvalid {
			t.Errorf("%s: got %v", name, err)
		}
	}
}

func TestFieldStates(t *testing.T) {
	lines := contractLines(t)
	e, err := parse(t, lines[5]) // zeros, absent, unsupported and unknown fields
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(e.row)
	for _, want := range []string{`"bytes_delta":"0"`, `"src_port":0`, `"bytes_total":null`, `"ingress_vlan":null`, `"dst_port":null`,
		`"src_addr":"::ffff:0.0.0.0"`, `"dst_addr":null`, `"unknown_fields":["dst_addr"]`, `"unsupported_fields":["dst_port"]`,
		`"sampling":"unknown"`, `"nat_evidence":"absent"`, `"observed_from":"export"`} {
		if !bytes.Contains(b, []byte(want)) {
			t.Errorf("missing %s in %s", want, b)
		}
	}
	original, _ := parse(t, lines[1])
	replay, _ := parse(t, lines[10])
	if original.row["content_hash"] != replay.row["content_hash"] {
		t.Error("a replay with a later receipt time must have the same content")
	}
	changed, _ := parse(t, strings.Replace(lines[1], `"protocol":6`, `"protocol":17`, 1))
	if original.row["content_hash"] == changed.row["content_hash"] {
		t.Error("different content must not have the same hash")
	}
	if original.row["observed_from"] != "end" || original.observed.Format(time.RFC3339) != "2026-01-01T00:00:02Z" {
		t.Error("observation time must be the flow end")
	}
}

func TestClientRefusesUnsafeURLs(t *testing.T) {
	for url, ok := range map[string]bool{
		"http://127.0.0.1:8123": true, "http://localhost:8123": true, "https://db.invalid:8443": true,
		"http://db.invalid:8123": false, "http://192.0.2.1:8123": false, "https://user:secret@db.invalid": false, "": false,
	} {
		if _, err := newClient(url, "u", ""); (err == nil) != ok {
			t.Errorf("%q: %v", url, err)
		}
	}
}

// Nothing may contact the database unless both switches are on.
func TestWriteIsOffByDefault(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls.Add(1) }))
	defer server.Close()
	t.Setenv("FLOWWATCH_CLICKHOUSE_URL", server.URL)
	t.Setenv("FLOWWATCH_CLICKHOUSE_USER", "TEST-ONLY")
	for _, on := range []string{"", "FLOWWATCH_FLOW_OUTPUT", "FLOWWATCH_DETAIL_STORAGE"} {
		t.Setenv("FLOWWATCH_FLOW_OUTPUT", "")
		t.Setenv("FLOWWATCH_DETAIL_STORAGE", "")
		if on != "" {
			t.Setenv(on, "on")
		}
		if err := run(context.Background(), []string{"write"}); err == nil || !strings.Contains(err.Error(), "storage is off") {
			t.Errorf("only %q set: %v", on, err)
		}
	}
	t.Setenv("FLOWWATCH_FLOW_OUTPUT", "on")
	if err := run(context.Background(), []string{"write", "-socket", "/x", "-block"}); err == nil || !strings.Contains(err.Error(), "exclude") {
		t.Error(err)
	}
	if calls.Load() != 0 {
		t.Errorf("%d database calls while off", calls.Load())
	}
}

func TestErrorsHideServerMessage(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-ClickHouse-Exception-Code", "27")
		http.Error(w, "Cannot parse 192.0.2.1", http.StatusBadRequest)
	}))
	defer server.Close()
	db, _ := newClient(server.URL, "u", "")
	err := db.exec(context.Background(), "SELECT 1", nil)
	if err == nil || strings.Contains(err.Error(), "192.0.2.1") || retryable(err) {
		t.Fatalf("got %v", err)
	}
}

func TestQueueLimitsAndAccounting(t *testing.T) {
	w, err := newWriter(nil, anyPolicy{}, granted)
	if err != nil {
		t.Fatal(err)
	}
	w.queue.limit = 3
	flow := contractLines(t)[1]
	input := strings.Repeat(flow+"\n", 5) + "{\"TEST-ONLY\":1}\n" + strings.Repeat("x", 3*maxLine) + "\n" + contractLines(t)[0]
	if err := w.read(context.Background(), strings.NewReader(receivedAt(input, time.Now()))); err != nil {
		t.Fatal(err)
	}
	w.settle() // nothing was written, so the three queued events count as dropped
	want := metrics{Received: 8, Capabilities: 1, RejectedInvalid: 2, DroppedQueueFull: 2, DroppedDisabled: 3}
	if got := w.metrics(); got != want {
		t.Errorf("got %+v", got)
	}
}

func TestAdmission(t *testing.T) {
	w, err := newWriter(nil, anyPolicy{}, granted)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 1, 2, 12, 30, 0, 0, time.UTC)
	w.now = func() time.Time { return now }
	p := policy{RawHours: 24, SinceMilli: now.Add(-23 * time.Hour).UnixMilli()}
	for _, c := range []struct {
		name         string
		at, exported time.Time
		want         metrics
	}{
		{"current", now, now, metrics{}},
		{"small skew", now.Add(4 * time.Minute), now, metrics{}},
		{"future", now.Add(6 * time.Minute), now, metrics{RejectedFuture: 1}},
		{"future export", now, now.Add(6 * time.Minute), metrics{RejectedFuture: 1}},
		{"before enable", now.Add(-23*time.Hour - time.Second), now, metrics{RejectedBeforeEnable: 1}},
		{"exported before enable", now, now.Add(-23*time.Hour - time.Second), metrics{RejectedBeforeEnable: 1}},
		// Its whole hour expires at 12:00, although the event itself is younger than 24 hours.
		{"expired", time.Date(2026, 1, 1, 12, 45, 0, 0, time.UTC), now, metrics{RejectedExpired: 1}},
	} {
		w.stats = metrics{}
		batch := w.admit(p, []queued{{event: event{observed: c.at, exported: c.exported, received: now, row: map[string]any{}}}})
		if w.stats != c.want || (len(batch) == 1) != (c.want == metrics{}) {
			t.Errorf("%s: %+v, %d admitted", c.name, w.stats, len(batch))
		}
	}
}

// The order between two writers is that of the host's clock, however long each event
// waited in memory.
func TestOrderFollowsHostClock(t *testing.T) {
	now := time.Date(2026, 1, 2, 12, 30, 0, 0, time.UTC)
	order := func(now time.Time, waited time.Duration) any {
		w, err := newWriter(nil, anyPolicy{}, granted)
		if err != nil {
			t.Fatal(err)
		}
		w.now, w.mono = func() time.Time { return now }, func() time.Duration { return waited }
		p := policy{RawHours: 24, SinceMilli: now.Add(-time.Hour).UnixMilli()}
		return w.admit(p, []queued{{event: event{observed: now, exported: now, received: now, row: map[string]any{}}, arrived: now}})[0].row["ingest_order"]
	}
	first, second := order(now, 50*time.Second), order(now.Add(time.Millisecond), 0)
	if first.(uint64) >= second.(uint64) {
		t.Errorf("%d, then %d", first, second)
	}
}

func TestMigrationChecksumIgnoresLineEndings(t *testing.T) {
	load := func(sql string) migration {
		m, err := readMigrations(fstest.MapFS{"migrations/0001_a.sql": {Data: []byte(sql)}})
		if err != nil || len(m) != 1 {
			t.Fatal(err)
		}
		return m[0]
	}
	a, b := load("SELECT 1;\nSELECT 2;\n"), load("SELECT 1;\r\nSELECT 2;\r\n")
	if a.checksum != b.checksum || len(a.statements) != 2 || len(b.statements) != 2 {
		t.Fatal("line endings change the migration")
	}
}

func TestSizing(t *testing.T) {
	s := sizing{RecordsPerSecond: 100, PeakFactor: 3, RawBytes: 60, RollupBytes: 200, Series: 25, policy: policy{RawHours: 24, HourlyDays: 30, DailyDays: 30}}
	raw, totals, disk := s.disk()
	// By hand: 8,640,000 x 60 and 25 x 751 x 200.
	if raw != 518400000 || totals != 3755000 || int(disk) != (522155000*2+2000000000)*10/9 {
		t.Errorf("%.0f %.0f %.0f", raw, totals, disk)
	}
	if (sizing{policy: s.policy}).print(&bytes.Buffer{}) == nil {
		t.Error("accepted a missing rate")
	}
}

func TestGatewayArguments(t *testing.T) {
	t.Setenv("FLOWWATCH_CLICKHOUSE_URL", "http://127.0.0.1:1") // nothing listens here
	t.Setenv("FLOWWATCH_CLICKHOUSE_USER", "TEST-ONLY")
	id := strings.Repeat("0", 31) + "1"
	for _, args := range [][]string{{}, {"-verify", id, "-remove", id}, {"-verify", strings.Repeat("0", 32)}, {"-verify", "gateway-1"}, {"-remove", strings.Repeat("A", 32)}} {
		err := run(context.Background(), append([]string{"gateway"}, args...))
		if err == nil || strings.Contains(err.Error(), "ClickHouse") {
			t.Errorf("%v: %v", args, err)
		}
	}
}

func TestDeadline(t *testing.T) {
	at := func(h int) time.Time { return time.Date(2026, 1, 1, h, 0, 0, 0, time.UTC) }
	long, short := policy{RawHours: 24}, policy{RawHours: 2, Changed: at(10).UnixMilli()}
	p := policy{RawHours: 24, Changed: at(12).UnixMilli()}
	p.history = []policy{long, short, p} // 2 hours applied from 10:00 to 12:00
	for start, want := range map[int]int{5: 7, 11: 13, 12: 14, 13: 13 + 24} {
		if got := p.deadline(events, at(start)); !got.Equal(at(want)) {
			t.Errorf("hour %d expires at %s, want hour %d", start, got, want)
		}
	}
}
