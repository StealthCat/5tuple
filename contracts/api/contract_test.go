package contract

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strings"
	"testing"
)

type example struct {
	Name, Operation, Scenario string
	Request, Response         json.RawMessage
	Status                    int
}

var headers = http.Header{"Cache-Control": {"no-store"}, "Content-Type": {"application/json"}}

func load(t *testing.T) (API, map[string]example) {
	t.Helper()
	api, err := Load(".")
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile("examples.json")
	if err != nil {
		t.Fatal(err)
	}
	var list []example
	if err := json.Unmarshal(b, &list); err != nil {
		t.Fatal(err)
	}
	byName := map[string]example{}
	for _, e := range list {
		byName[e.Name] = e
	}
	if len(byName) != len(list) {
		t.Fatal("example names must be unique")
	}
	return api, byName
}

func TestExamples(t *testing.T) {
	api, examples := load(t)
	covered := map[string]bool{}
	for name, e := range examples {
		op := api[e.Operation]
		if op == nil {
			t.Fatalf("%s: unknown operation", name)
		}
		if err := op.CheckResponse(e.Status, headers, e.Response); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if err := op.CheckRequest(e.Request); (err != nil) != (e.Status == 400 && !strings.Contains(string(e.Response), "cursor")) {
			t.Errorf("%s: request check gave %v for status %d", name, err, e.Status)
		}
		if e.Status == 200 {
			covered[e.Operation] = true
		}
	}
	for id := range api {
		if !covered[id] {
			t.Errorf("%s has no successful example", id)
		}
	}
}

// A schema that accepts anything would pass TestExamples, so break good examples and expect a refusal.
func TestResponsesRejected(t *testing.T) {
	api, examples := load(t)
	for _, c := range []struct{ example, old, new string }{
		{"windows", `"records":"`, `"records":-1,"x":"`},
		{"windows", `"covered_seconds":60`, `"covered_seconds":0`},
		{"windows", `"gaps_truncated":false`, `"gaps_truncated":false,"sender":"192.0.2.1"`},
		{"windows", `"next_cursor"`, `"cursor"`},
		{"flows", `"src_addr":"`, `"src_name":"`},
		{"flows", `"protocol":`, `"protocol":-`},
		{"rankings by address", `"state":"`, `"state":"probably `},
		{"status for an admin", `Z"`, `+01:00"`},
	} {
		e := examples[c.example]
		var compact strings.Builder
		b, _ := json.Marshal(e.Response)
		compact.Write(b)
		if !strings.Contains(compact.String(), c.old) {
			t.Fatalf("%s does not contain %s", c.example, c.old)
		}
		bad := strings.Replace(compact.String(), c.old, c.new, 1)
		if api[e.Operation].CheckResponse(e.Status, headers, []byte(bad)) == nil {
			t.Errorf("%s: accepted %s", c.example, c.new)
		}
	}
	e := examples["flows"]
	if api[e.Operation].CheckResponse(200, http.Header{"Content-Type": {"application/json"}}, e.Response) == nil {
		t.Error("accepted a cacheable response")
	}
	if api[e.Operation].CheckResponse(404, headers, []byte(`{"error":"forbidden"}`)) == nil {
		t.Error("accepted an undocumented status")
	}
}

func TestRequests(t *testing.T) {
	api, _ := load(t)
	const hour = `"range":{"from_utc":"2026-12-01T13:00:00Z","to_utc":"2026-12-01T14:00:00Z"}`
	for _, c := range []struct {
		op, body string
		want     error
	}{
		{"queryWindows", `{` + hour + `}`, nil},
		{"queryWindows", `{"range":{"from_utc":"2026-11-01T14:00:00Z","to_utc":"2026-12-01T14:00:00Z"}}`, nil},
		{"queryWindows", `{"range":{"from_utc":"2026-11-01T13:59:59Z","to_utc":"2026-12-01T14:00:00Z"}}`, RangeTooLong},
		{"queryFlows", `{"range":{"from_utc":"2026-11-30T14:00:00Z","to_utc":"2026-12-01T14:00:00Z"}}`, nil},
		{"queryFlows", `{"range":{"from_utc":"2026-11-30T13:59:59Z","to_utc":"2026-12-01T14:00:00Z"}}`, RangeTooLong},
		{"queryFlows", `{"range":{"from_utc":"2026-12-01T14:00:00Z","to_utc":"2026-12-01T14:00:00Z"}}`, InvalidRange},
		{"queryFlows", `{"range":{"from_utc":"2026-12-01T14:00:00+01:00","to_utc":"2026-12-01T14:00:00Z"}}`, InvalidRange},
		{"queryFlows", `{"range":{"from_utc":"2026-02-30T14:00:00Z","to_utc":"2026-12-01T14:00:00Z"}}`, InvalidRange},
		{"queryFlows", `{}`, InvalidRequest},
		{"queryFlows", `not json`, InvalidRequest},
		{"queryFlows", `{` + hour + `} {}`, InvalidRequest},
		{"queryFlows", `{` + hour + `,"sql":"x"}`, InvalidRequest},
		{"queryFlows", `{` + hour + `,"limit":201}`, InvalidRequest},
		{"queryFlows", `{` + hour + `,"order_by":"records; drop"}`, InvalidRequest},
		{"queryFlows", `{` + hour + `,"cursor":""}`, InvalidCursor},
		{"queryFlows", `{` + hour + `,"filter":{"address":["192.0.2.0/24","2001:db8::/32","192.0.2.1"],"vlan":[0]}}`, nil},
		{"queryFlows", `{` + hour + `,"filter":{"address":["192.0.2.1/24"]}}`, InvalidFilter},
		{"queryFlows", `{` + hour + `,"filter":{"address":["192.0.2.0/33"]}}`, InvalidFilter},
		{"queryFlows", `{` + hour + `,"filter":{"src_addr":["fe80::1%eth0"]}}`, InvalidFilter},
		{"queryFlows", `{` + hour + `,"filter":{"dst_addr":["::ffff:192.0.2.1"]}}`, InvalidFilter},
		{"queryFlows", `{` + hour + `,"filter":{"port":[65536]}}`, InvalidFilter},
		{"queryFlows", `{` + hour + `,"filter":{"port":[]}}`, InvalidFilter},
		{"queryFlows", `{` + hour + `,"filter":{"hostname":["x"]}}`, InvalidFilter},
		{"queryRankings", `{` + hour + `,"dimension":"country"}`, InvalidRequest},
		{"queryEntity", `{` + hour + `,"entity":{"kind":"address","value":"2001:db8::8"}}`, nil},
		{"queryEntity", `{` + hour + `,"entity":{"kind":"address","value":"192.0.2.0/24"}}`, InvalidRequest},
	} {
		if err := api[c.op].CheckRequest([]byte(c.body)); !errors.Is(err, c.want) {
			t.Errorf("%s %s: got %v, want %v", c.op, c.body, err, c.want)
		}
	}
}
