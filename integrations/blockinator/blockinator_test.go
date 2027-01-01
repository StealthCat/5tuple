package blockinator

import (
	"context"
	"fmt"
	"net/netip"
	"os"
	"strings"
	"testing"
	"time"
)

var (
	at     = time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC)
	client = netip.MustParseAddr("192.0.2.10")
	window = Query{client, at, at.Add(time.Minute)}
)

const good = `{"id":1,"ts":"2026-07-01T12:00:01+00:00","client_ip":"192.0.2.10","qname":"a.test","qtype":"A","blocked":0}`

func list(rows ...string) []byte { return []byte("[" + strings.Join(rows, ",") + "]") }

func with(t *testing.T, a, b string) string {
	t.Helper()
	s := strings.Replace(good, a, b, 1)
	if s == good {
		t.Fatal("no change: " + a)
	}
	return s
}

func read(t *testing.T, b []byte, q Query) Page {
	t.Helper()
	m, err := NewMock(b)
	if err != nil {
		t.Fatal(err)
	}
	p, err := m.Lookups(context.Background(), q)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// Made-up rows written by Blockinator's own storage code; see the README.
func TestBlockinatorRows(t *testing.T) {
	b, err := os.ReadFile("testdata/rows.json")
	if err != nil {
		t.Fatal(err)
	}
	p := read(t, b, window)
	if len(p.Lookups) != 4 {
		t.Fatal(len(p.Lookups))
	}
	for i, want := range []Lookup{{Name: "www.example.test", Type: "A", Decision: Allowed}, {Name: "ads.example.test", Type: "A", Decision: Blocked},
		{Name: "ok.example.test", Type: "A", Decision: Whitelisted}, {Name: "v6.example.test", Type: "AAAA", Decision: Allowed}} {
		if g := p.Lookups[i]; g.Name != want.Name || g.Type != want.Type || g.Decision != want.Decision || g.Recorded || g.Time.Nanosecond() != 250e6 {
			t.Errorf("row %d: %+v", i, g)
		}
	}
}

func TestBadRowsRefuseAll(t *testing.T) {
	if _, err := NewMock(list(good)); err != nil {
		t.Fatal("control row refused")
	}
	for name, b := range map[string][]byte{
		"no decision": list(with(t, `,"blocked":0`, "")), "null decision": list(with(t, `"blocked":0`, `"blocked":null`)), "odd decision": list(with(t, `"blocked":0`, `"blocked":2`)),
		"raw request": list(with(t, `"blocked":0`, `"blocked":0,"request_json":"{}"`)), "client name": list(with(t, `"blocked":0`, `"blocked":0,"client_name":"x"`)),
		"duplicate": list(good, good), "no id": list(with(t, `"id":1`, `"id":0`)), "no client": list(with(t, "192.0.2.10", "laptop")), "zone": list(with(t, "192.0.2.10", "fe80::1%eth0")),
		"control": list(with(t, "a.test", `a\u001b.test`)), "bidi": list(with(t, "a.test", `a\u202e.test`)), "long name": list(with(t, "a.test", strings.Repeat("a", 254))),
		"class": list(with(t, `"qtype":"A"`, `"qtype":"A","qclass":"CH"`)), "time": list(with(t, "2026-07-01T12:00:01+00:00", "soon")),
		"answer without lifetime": list(with(t, `"blocked":0`, `"blocked":0,"answers":[{"address":"203.0.113.1"}]`)),
		"empty answer":            list(with(t, `"blocked":0`, `"blocked":0,"answers":[{"ttl_seconds":1}]`)),
		"one bad of two":          list(good, with(t, `"id":1,"ts":"2026-07-01T12:00:01+00:00"`, `"id":2,"ts":""`)),
		"null":                    []byte("null"), "trailing": append(list(good), "[]"...), "html": []byte("<html>"),
	} {
		if m, err := NewMock(b); err != ErrUnavailable || m != nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestReads(t *testing.T) {
	p := read(t, list(
		`{"id":2,"ts":"2026-07-01 12:00:05.5","client_ip":"::ffff:192.0.2.10","qname":"B.Test.","qtype":"aaaa","blocked":false,"answers":[{"address":"2001:db8::1","ttl_seconds":30}]}`,
		with(t, `"id":1`, `"answers":[],"id":1`),
		`{"id":3,"ts":"2026-07-01T14:00:05.5+02:00","client_ip":"192.0.2.10","qname":null,"qtype":null,"blocked":true,"answers":null}`), window)
	a, b, c := p.Lookups[0], p.Lookups[1], p.Lookups[2]
	if a.ID != 1 || !a.Recorded || len(a.Answers) != 0 || b.ID != 2 || b.Name != "b.test" || b.Type != "AAAA" || b.Client != client || b.Answers[0].TTL != 30*time.Second || c.ID != 3 || c.Recorded || c.Decision != Blocked || c.Name != "" {
		t.Fatalf("%+v", p)
	}
	for _, reason := range []string{"whitelist_match", "endpoint_whitelisted", "scope_whitelisted"} { // these carry no list type
		if p := read(t, list(with(t, `"blocked":0`, `"blocked":0,"reason":"`+reason+`"`)), window); p.Lookups[0].Decision != Whitelisted {
			t.Error(reason)
		}
	}
}

func TestBounds(t *testing.T) {
	stamp := func(id int, ts, ip string) string {
		return fmt.Sprintf(`{"id":%d,"ts":"2026-07-01T%s+00:00","client_ip":"%s","qname":"n%d.test","qtype":"A","blocked":0}`, id, ts, ip, id)
	}
	p := read(t, list(stamp(1, "11:59:59", "192.0.2.10"), stamp(2, "12:00:00", "192.0.2.10"), stamp(3, "12:00:30", "192.0.2.11"), stamp(4, "12:01:00", "192.0.2.10")), window)
	if len(p.Lookups) != 1 || p.Lookups[0].ID != 2 || p.Truncated || p.Gap {
		t.Fatalf("only this client, from the start to just before the end: %+v", p)
	}
	rows := make([]string, MaxRows+1)
	for i := range rows {
		rows[i] = stamp(i+1, "12:00:00", "192.0.2.10")
	}
	if p := read(t, list(rows[:MaxRows]...), window); len(p.Lookups) != MaxRows || p.Truncated || p.Gap {
		t.Error("exactly the limit", len(p.Lookups), p.Truncated, p.Gap)
	}
	if p := read(t, list(rows...), window); len(p.Lookups) != MaxRows || !p.Truncated || p.Lookups[0].ID != 2 {
		t.Error("the newest rows, marked", len(p.Lookups), p.Truncated)
	}
	// The history starts inside the window, or is empty.
	if p := read(t, list(good), window); !p.Gap || len(p.Lookups) != 1 {
		t.Error("gap at the start not marked")
	}
	if p := read(t, list(), window); !p.Gap || len(p.Lookups) != 0 {
		t.Error("empty history not marked")
	}
	m, _ := NewMock(list(good))
	ended, stop := context.WithCancel(context.Background())
	stop()
	if _, err := m.Lookups(ended, window); err != ErrUnavailable {
		t.Error("answered after cancellation")
	}
	for _, q := range []Query{{}, {client, at, at}, {client, at, at.Add(MaxWindow + 1)}, {netip.MustParseAddr("::ffff:192.0.2.10"), at, at.Add(1)}, {netip.MustParseAddr("fe80::1%eth0"), at, at.Add(1)}} {
		if _, err := m.Lookups(context.Background(), q); err != ErrUnavailable {
			t.Error("answered an unbounded query")
		}
	}
}
