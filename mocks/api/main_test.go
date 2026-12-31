package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	contract "github.com/StealthCat/FlowWatch/contracts/api"
)

var update = flag.Bool("update", false, "rewrite contracts/api/examples.json from the mock")

const examplesFile = "../../contracts/api/examples.json"

var start = time.Date(2026, 12, 1, 14, 0, 20, 0, time.UTC)

type client struct {
	t   *testing.T
	api contract.API
	h   http.Handler
	now time.Time
}

func newClient(t *testing.T) *client {
	t.Helper()
	api, err := contract.Load("../../contracts/api")
	if err != nil {
		t.Fatal(err)
	}
	c := &client{t: t, api: api, now: start}
	c.h = mock{api, "healthy", func() time.Time { return c.now }, 20 * time.Millisecond}.handler()
	return c
}

// call sends one request and always checks the response against the contract.
func (c *client) call(scenario, op, body string) (int, map[string]any) {
	c.t.Helper()
	o := c.api[op]
	r := httptest.NewRequest(o.Method, o.Path, strings.NewReader(body))
	r.Header.Set("X-Mock-Scenario", scenario)
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	c.h.ServeHTTP(w, r)
	if err := o.CheckResponse(w.Code, w.Result().Header, w.Body.Bytes()); err != nil {
		c.t.Fatalf("%s %s %s: %v", scenario, op, body, err)
	}
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		c.t.Fatal(err)
	}
	return w.Code, out
}

func (c *client) ok(scenario, op, body string) map[string]any {
	c.t.Helper()
	code, out := c.call(scenario, op, body)
	if code != 200 {
		c.t.Fatalf("%s %s %s: %d %v", scenario, op, body, code, out)
	}
	return out
}

func at(v any, path ...any) any {
	for _, p := range path {
		if i, ok := p.(int); ok {
			v = v.([]any)[i]
		} else {
			v = v.(map[string]any)[p.(string)]
		}
	}
	return v
}

func number(v any) *big.Int {
	n, ok := new(big.Int).SetString(v.(string), 10)
	if !ok {
		panic(v)
	}
	return n
}

func between(from, to string) string {
	return fmt.Sprintf(`"range":{"from_utc":"2026-%sZ","to_utc":"2026-%sZ"}`, from, to)
}

var (
	hour  = between("12-01T13:00:00", "12-01T14:00:00")
	day   = between("11-30T14:00:20", "12-01T14:00:20")
	month = between("11-01T14:00:20", "12-01T14:00:20")
)

func TestExamples(t *testing.T) {
	c := newClient(t)
	five := between("12-01T13:40:00", "12-01T13:42:00")
	type example struct {
		Name      string          `json:"name"`
		Scenario  string          `json:"scenario"`
		Operation string          `json:"operation"`
		Request   json.RawMessage `json:"request"`
		Status    int             `json:"status"`
		Response  any             `json:"response"`
	}
	list := []example{
		{Name: "status for an admin", Scenario: "healthy", Operation: "getStatus"},
		{Name: "status for a viewer", Scenario: "viewer", Operation: "getStatus"},
		{Name: "status with detail switched off", Scenario: "aggregate", Operation: "getStatus"},
		{Name: "status when stale", Scenario: "stale", Operation: "getStatus"},
		{Name: "status with nothing stored", Scenario: "empty", Operation: "getStatus"},
		{Name: "status with a failing store", Scenario: "error", Operation: "getStatus"},
		{Name: "windows", Scenario: "aggregate", Operation: "queryWindows", Request: []byte(`{` + five + `}`)},
		{Name: "idle windows are zeros", Scenario: "healthy", Operation: "queryWindows", Request: []byte(`{` + between("12-01T03:00:00", "12-01T03:02:00") + `}`)},
		{Name: "windows around a gap", Scenario: "gaps", Operation: "queryWindows", Request: []byte(`{` + between("12-01T13:47:00", "12-01T13:53:00") + `}`)},
		{Name: "windows with nothing stored", Scenario: "empty", Operation: "queryWindows", Request: []byte(`{` + five + `}`)},
		{Name: "hourly buckets, first page", Scenario: "healthy", Operation: "queryWindows", Request: []byte(`{` + day + `,"bucket_seconds":3600,"limit":2}`)},
		{Name: "rankings by address", Scenario: "healthy", Operation: "queryRankings", Request: []byte(`{` + hour + `,"dimension":"address","order_by":"bytes","limit":3}`)},
		{Name: "rankings by destination port", Scenario: "healthy", Operation: "queryRankings", Request: []byte(`{` + hour + `,"dimension":"dst_port"}`)},
		{Name: "flows", Scenario: "healthy", Operation: "queryFlows", Request: []byte(`{` + five + `,"limit":3}`)},
		{Name: "filtered flows", Scenario: "healthy", Operation: "queryFlows", Request: []byte(`{` + hour + `,"filter":{"address":["192.0.2.0/24"],"protocol":[1]},"limit":2}`)},
		{Name: "flows with counters above 2^53", Scenario: "large-counters", Operation: "queryFlows", Request: []byte(`{` + five + `,"order_by":"bytes","limit":1}`)},
		{Name: "one address", Scenario: "healthy", Operation: "queryEntity", Request: []byte(`{` + between("12-01T13:40:00", "12-01T13:50:00") + `,"entity":{"kind":"address","value":"192.0.2.14"}}`)},
		{Name: "an address with conflicting names", Scenario: "healthy", Operation: "queryEntity", Request: []byte(`{` + five + `,"entity":{"kind":"address","value":"192.0.2.32"}}`)},
		{Name: "an address never seen", Scenario: "healthy", Operation: "queryEntity", Request: []byte(`{` + five + `,"entity":{"kind":"address","value":"192.0.2.200"}}`)},
		{Name: "signed out", Scenario: "signed-out", Operation: "queryFlows", Request: []byte(`{` + five + `}`)},
		{Name: "viewer asks for flows", Scenario: "viewer", Operation: "queryFlows", Request: []byte(`{` + five + `}`)},
		{Name: "detail switched off", Scenario: "aggregate", Operation: "queryRankings", Request: []byte(`{` + five + `,"dimension":"address"}`)},
		{Name: "invalid prefix", Scenario: "healthy", Operation: "queryFlows", Request: []byte(`{` + five + `,"filter":{"address":["192.0.2.1/24"]}}`)},
		{Name: "range too long", Scenario: "healthy", Operation: "queryFlows", Request: []byte(`{` + month + `}`)},
		{Name: "cursor from elsewhere", Scenario: "healthy", Operation: "queryFlows", Request: []byte(`{` + five + `,"cursor":"bm90LWEtY3Vyc29y"}`)},
		{Name: "store failing", Scenario: "error", Operation: "queryFlows", Request: []byte(`{` + five + `}`)},
		{Name: "query timed out", Scenario: "timeout", Operation: "queryWindows", Request: []byte(`{` + five + `}`)},
		{Name: "throttled", Scenario: "throttled", Operation: "getStatus"},
	}
	for i := range list {
		e := &list[i]
		e.Status, e.Response = c.call(e.Scenario, e.Operation, string(e.Request))
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", " ")
	if err := enc.Encode(list); err != nil {
		t.Fatal(err)
	}
	if *update {
		if err := os.WriteFile(examplesFile, b.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(examplesFile)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(bytes.ReplaceAll(want, []byte("\r\n"), []byte("\n")), b.Bytes()) {
		t.Fatal("examples.json differs from the mock; review the change, then run: go test -run TestExamples -update")
	}
}

func TestEveryScenarioFollowsTheContract(t *testing.T) {
	t.Parallel()
	c := newClient(t)
	want := map[string][3]int{ // status, windows, detail
		"signed-out": {401, 401, 401}, "viewer": {200, 200, 403}, "aggregate": {200, 200, 403},
		"error": {200, 503, 503}, "timeout": {200, 504, 504}, "throttled": {429, 429, 429},
	}
	for _, s := range scenarios {
		w, ok := want[s]
		if !ok {
			w = [3]int{200, 200, 200}
		}
		for op, o := range c.api {
			body, code := `{`+hour+`}`, w[1]
			switch {
			case op == "getStatus":
				body, code = "", w[0]
			case o.Permission == "read_detail":
				code = w[2]
			}
			switch op {
			case "queryRankings":
				body = `{` + hour + `,"dimension":"address"}`
			case "queryEntity":
				body = `{` + hour + `,"entity":{"kind":"address","value":"192.0.2.14"}}`
			}
			if got, out := c.call(s, op, body); got != code {
				t.Errorf("%s %s: got %d %v, want %d", s, op, got, out, code)
			}
		}
	}
}

func TestAccessIsCheckedBeforeInput(t *testing.T) {
	t.Parallel()
	c := newClient(t)
	for scenario, want := range map[string]int{"signed-out": 401, "viewer": 403, "aggregate": 403} {
		if code, _ := c.call(scenario, "queryFlows", "not json"); code != want {
			t.Errorf("%s: got %d, want %d", scenario, code, want)
		}
	}
	// A viewer cannot learn whether detail is switched on.
	out := c.ok("viewer", "getStatus", "")
	for _, k := range []string{"rankings", "flows", "entities", "identity", "export"} {
		if at(out, "capabilities", k) != "not_permitted" {
			t.Errorf("viewer sees %s as %v", k, at(out, "capabilities", k))
		}
	}
	if at(out, "retention", "detail_seconds") != nil {
		t.Error("viewer sees detail retention")
	}
}

func TestErrorsDoNotEchoInput(t *testing.T) {
	t.Parallel()
	c := newClient(t)
	const marker = "lookup-16.invalid"
	for _, body := range []string{
		`{` + hour + `,"filter":{"address":["` + marker + `"]}}`, `{` + hour + `,"` + marker + `":1}`,
		`{` + hour + `,"cursor":"` + marker + `"}`, marker,
	} {
		code, out := c.call("healthy", "queryFlows", body)
		if b, _ := json.Marshal(out); code != 400 || strings.Contains(string(b), marker) {
			t.Errorf("%d %s", code, b)
		}
	}
	if code, _ := c.call("healthy", "queryFlows", strings.Repeat(" ", maxBody+1)); code != 413 {
		t.Errorf("oversized body gave %d", code)
	}
	r := httptest.NewRequest("POST", "/api/v1/flows/query", strings.NewReader("{}"))
	w := httptest.NewRecorder()
	c.h.ServeHTTP(w, r)
	if err := c.api["queryFlows"].CheckResponse(415, w.Result().Header, w.Body.Bytes()); err != nil || w.Code != 415 {
		t.Errorf("missing content type gave %d: %v", w.Code, err)
	}
}

func TestTotalsReconcile(t *testing.T) {
	t.Parallel()
	c := newClient(t)
	windows := c.ok("healthy", "queryWindows", `{`+day+`}`)
	records := number(at(windows, "totals", "counts", "records"))

	sum := new(big.Int)
	for _, r := range at(windows, "rows").([]any) {
		sum.Add(sum, number(at(r, "counts", "records")))
	}
	if sum.Cmp(records) != 0 || records.Sign() == 0 {
		t.Errorf("rows add up to %v, totals say %v", sum, records)
	}

	// Windows start on the minute, so compare whole hours with the flows themselves.
	w := c.ok("healthy", "queryWindows", `{`+hour+`}`)
	f := c.ok("healthy", "queryFlows", `{`+hour+`}`)
	r := c.ok("healthy", "queryRankings", `{`+hour+`,"dimension":"src_addr","limit":100}`)
	for name, got := range map[string]any{"flows": at(f, "totals", "records"), "rankings": at(r, "totals", "records")} {
		if got != at(w, "totals", "counts", "records") {
			t.Errorf("%s: %v records, windows say %v", name, got, at(w, "totals", "counts", "records"))
		}
	}
	if at(f, "totals", "bytes", "value") != at(w, "totals", "counts", "octets") {
		t.Error("flow bytes and window octets differ")
	}
	items := new(big.Int)
	for _, it := range at(r, "items").([]any) {
		items.Add(items, number(at(it, "totals", "records")))
	}
	if items.Add(items, number(at(r, "without_key"))).String() != at(r, "totals", "records") {
		t.Error("ranking items do not add up to the total")
	}

	// Adjacent ranges and every bucket size give the same total.
	first := c.ok("healthy", "queryWindows", `{`+between("12-01T13:00:00", "12-01T13:20:30")+`}`)
	second := c.ok("healthy", "queryWindows", `{`+between("12-01T13:20:30", "12-01T14:00:00")+`}`)
	split := new(big.Int).Add(number(at(first, "totals", "counts", "records")), number(at(second, "totals", "counts", "records")))
	if split.String() != at(w, "totals", "counts", "records") {
		t.Error("adjacent ranges count a window twice or not at all")
	}
	for _, size := range []string{"300", "3600", "86400"} {
		b := c.ok("healthy", "queryWindows", `{`+day+`,"bucket_seconds":`+size+`}`)
		if !reflect.DeepEqual(at(b, "totals"), at(windows, "totals")) {
			t.Errorf("bucket %s changes the totals", size)
		}
	}
}

func pages(c *client, op, list, body string) (rows []any, count int) {
	next := ""
	for {
		out := c.ok("healthy", op, `{`+body+next+`}`)
		rows = append(rows, at(out, list).([]any)...)
		count++
		if at(out, "next_cursor") == nil {
			return rows, count
		}
		next = `,"cursor":"` + at(out, "next_cursor").(string) + `"`
		c.now = c.now.Add(61 * time.Second) // a new window arrives, which must not shift the pages
	}
}

func TestPaging(t *testing.T) {
	t.Parallel()
	for _, order := range []string{"observed", "bytes", "packets"} {
		c := newClient(t)
		whole := between("12-01T13:30:00", "12-01T15:00:00")
		rows, n := pages(c, "queryFlows", "flows", whole+`,"limit":37,"order_by":"`+order+`"`)
		seen := map[any]bool{}
		for _, r := range rows {
			seen[at(r, "id")] = true
		}
		c.now = start
		total := at(c.ok("healthy", "queryFlows", `{`+whole+`}`), "totals", "records")
		if n < 3 || len(seen) != len(rows) || fmt.Sprint(len(rows)) != total {
			t.Errorf("%s: %d pages, %d rows, %d distinct, total %v", order, n, len(rows), len(seen), total)
		}
	}
	c := newClient(t)
	// Starts far enough inside the retention that nothing expires while paging.
	rows, n := pages(c, "queryWindows", "rows", between("11-01T14:20:00", "12-01T14:00:20"))
	if len(rows) != 30*24*60-20 || n != 9 {
		t.Errorf("30 days gave %d rows on %d pages", len(rows), n)
	}
}

// Data that expires between two pages must not be served, and its snapshot ends with it.
func TestPagingAtTheRetentionEdge(t *testing.T) {
	t.Parallel()
	for _, x := range []struct {
		op, list, from, limit string
		retained              time.Duration
	}{
		{"queryFlows", "flows", "11-30T14:05:00", "20", detailRetained},
		{"queryWindows", "rows", "11-01T14:05:00", "5000", summaryRetained},
	} {
		c := newClient(t)
		oldest, err := time.Parse(time.RFC3339, "2026-"+x.from+"Z")
		if err != nil {
			t.Fatal(err)
		}
		deadline := oldest.Add(x.retained) // when the first minute of the range expires
		body := between(x.from, "12-01T14:00:00") + `,"limit":` + x.limit
		next := at(c.ok("healthy", x.op, `{`+body+`}`), "next_cursor").(string)
		page := func() (int, map[string]any) { return c.call("healthy", x.op, `{`+body+`,"cursor":"`+next+`"}`) }

		c.now = deadline.Add(-time.Second)
		code, out := page()
		if code != 200 {
			t.Fatalf("%s: just before expiry: %d %v", x.op, code, out)
		}
		next = at(out, "next_cursor").(string) // still pinned to the first page
		for _, late := range []time.Duration{0, time.Second} {
			c.now = deadline.Add(late)
			if c.now.Sub(start) >= cursorLife {
				t.Fatal("the cursor is old enough to end by itself")
			}
			if code, out := page(); code != 410 || at(out, "error") != "cursor_expired" {
				t.Errorf("%s: %v after expiry: %d %v", x.op, late, code, out)
			}
		}
		// Starting again works, says what is gone and serves nothing past its deadline.
		again := c.ok("healthy", x.op, `{`+body+`}`)
		if at(again, "coverage", "gaps", 0, "reason") != "expired" || at(again, "coverage", "gaps", 0, "end_utc") != utc(oldest.Add(minute)) {
			t.Errorf("%s: coverage after expiry: %v", x.op, at(again, "coverage"))
		}
		if x.op == "queryWindows" && at(again, x.list, 0, "start_utc") != utc(oldest.Add(minute)) {
			t.Errorf("oldest row: %v", at(again, x.list, 0, "start_utc"))
		}
	}

	// Expiry outside the requested range does not end a cursor.
	c := newClient(t)
	body := between("11-30T14:20:00", "11-30T15:20:00") + `,"limit":20`
	next := at(c.ok("healthy", "queryFlows", `{`+body+`}`), "next_cursor").(string)
	c.now = start.Add(cursorLife)
	c.ok("healthy", "queryFlows", `{`+body+`,"cursor":"`+next+`"}`)
}

func TestCursorRules(t *testing.T) {
	t.Parallel()
	c := newClient(t)
	cur := at(c.ok("healthy", "queryFlows", `{`+hour+`,"limit":5}`), "next_cursor").(string)
	for name, body := range map[string]string{
		"another range":  `{` + day + `,"limit":5,"cursor":"` + cur + `"}`,
		"another filter": `{` + hour + `,"limit":5,"filter":{"protocol":[6]},"cursor":"` + cur + `"}`,
		"tampered":       `{` + hour + `,"limit":5,"cursor":"A` + cur[1:] + `"}`,
	} {
		if code, out := c.call("healthy", "queryFlows", body); code != 400 || at(out, "error") != "invalid_cursor" {
			t.Errorf("%s: %d %v", name, code, out)
		}
	}
	good := `{` + hour + `,"limit":5,"cursor":"` + cur + `"}`
	if code, _ := c.call("stale", "queryFlows", good); code != 400 {
		t.Error("a cursor works for another view of the data")
	}
	c.now = start.Add(cursorLife + time.Second)
	if code, out := c.call("healthy", "queryFlows", good); code != 410 || at(out, "error") != "cursor_expired" {
		t.Errorf("old cursor: %d %v", code, out)
	}
}

func TestZeroMissingAndFailureDiffer(t *testing.T) {
	t.Parallel()
	c := newClient(t)
	idle := c.ok("healthy", "queryWindows", `{`+between("12-01T03:00:00", "12-01T03:20:00")+`}`)
	if at(idle, "coverage", "state") != "complete" || at(idle, "totals", "counts", "records") != "0" || at(idle, "totals", "windows") != 20.0 {
		t.Errorf("idle: %v", at(idle, "totals"))
	}
	gaps := c.ok("gaps", "queryWindows", `{`+hour+`}`)
	if at(gaps, "coverage", "state") != "partial" || at(gaps, "totals", "windows") != 56.0 ||
		at(gaps, "coverage", "gaps", 0, "start_utc") != "2026-12-01T13:48:00Z" || at(gaps, "coverage", "gaps", 0, "end_utc") != "2026-12-01T13:52:00Z" {
		t.Errorf("gaps: %v", at(gaps, "coverage"))
	}
	if none := c.ok("empty", "queryWindows", `{`+hour+`}`); at(none, "coverage", "state") != "none" {
		t.Errorf("empty: %v", at(none, "coverage"))
	}
	old := c.ok("healthy", "queryFlows", `{`+between("11-28T00:00:00", "11-28T01:00:00")+`}`)
	if at(old, "coverage", "state") != "none" || at(old, "coverage", "reasons", 0) != "expired" || at(old, "totals", "records") != "0" {
		t.Errorf("expired: %v", at(old, "coverage"))
	}
	ahead := c.ok("healthy", "queryWindows", `{`+between("12-01T13:59:00", "12-01T14:10:00")+`}`)
	if at(ahead, "coverage", "reasons", 0) != "not_yet" {
		t.Errorf("future: %v", at(ahead, "coverage"))
	}
}

func TestFiltersAndExactCounters(t *testing.T) {
	t.Parallel()
	c := newClient(t)
	all := c.ok("healthy", "queryFlows", `{`+day+`,"limit":1}`)
	split := new(big.Int)
	for _, f := range []string{"4", "6"} {
		out := c.ok("healthy", "queryFlows", `{`+day+`,"filter":{"family":[`+f+`]}}`)
		split.Add(split, number(at(out, "totals", "records")))
		for _, r := range at(out, "flows").([]any) {
			if fmt.Sprint(at(r, "flow", "family")) != f {
				t.Fatal("wrong family")
			}
		}
	}
	if split.String() != at(all, "totals", "records") {
		t.Error("families do not add up")
	}
	// ICMP has no ports. It must not match port 0.
	if out := c.ok("healthy", "queryFlows", `{`+day+`,"filter":{"port":[0]}}`); at(out, "totals", "records") != "0" {
		t.Error("absent ports match zero")
	}
	// VLAN 0 is an observed value.
	if out := c.ok("healthy", "queryFlows", `{`+day+`,"filter":{"vlan":[0]}}`); at(out, "totals", "records") == "0" {
		t.Error("VLAN 0 is treated as absent")
	}
	big := c.ok("large-counters", "queryFlows", `{`+hour+`,"order_by":"bytes","limit":1}`)
	if at(big, "flows", 0, "flow", "bytes_delta") != "9007199254740993" || len(at(big, "totals", "packets", "value").(string)) < 21 {
		t.Errorf("large counters were rounded or capped: %v", at(big, "totals"))
	}
	if code, _ := c.call("healthy", "queryRankings", `{`+hour+`,"dimension":"protocol","order_by":"peers"}`); code != 400 {
		t.Error("peers accepted for protocols")
	}
}

func TestLoopbackOnly(t *testing.T) {
	t.Parallel()
	for host, want := range map[string]bool{"127.0.0.1:8088": true, "localhost:8088": true, "[::1]:8088": true, "0.0.0.0:8088": false,
		"192.0.2.1:8088": false, "flowwatch.example:8088": false, ":8088": false, "127.0.0.1.example": false} {
		if loopback(host) != want {
			t.Errorf("%s: want %v", host, want)
		}
	}
	h := localOnly(http.NotFoundHandler())
	r := httptest.NewRequest("GET", "http://rebind.example/", nil)
	w := httptest.NewRecorder()
	if h.ServeHTTP(w, r); w.Code != http.StatusForbidden {
		t.Errorf("foreign host got %d", w.Code)
	}
}
