package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

const testExporter = "00000000000000000000000000000001"

// flowFeed decodes messages with the output on and nothing reading its queue.
type flowFeed struct {
	*feed
	out  *flowOutput
	rows [][]byte
}

func newFlowFeed(t *testing.T) *flowFeed {
	f := &flowFeed{feed: newFeed(t), out: newFlowOutput(testExporter, "/nonexistent", 24*time.Hour, io.Discard)}
	f.flows = f.out
	return f
}

type row struct {
	Kind         string
	Session      string `json:"session_id"`
	Template     int    `json:"template_id"`
	Revision     int    `json:"template_revision"`
	SetIndex     int    `json:"set_index"`
	RecordIndex  int    `json:"record_index"`
	Flow         map[string]any
	Capabilities struct {
		Kind   string `json:"template_kind"`
		Fields map[string]string
	}
}

// give delivers a message exported now and returns the rows it produced.
func (f *flowFeed) give(port uint16, domain, sequence uint32, sets ...[]byte) []row {
	return f.giveAt(port, domain, sequence, uint32(f.now.Unix()), sets...)
}

func (f *flowFeed) giveAt(port uint16, domain, sequence, exported uint32, sets ...[]byte) []row {
	f.Helper()
	f.send(port, message(domain, sequence, exported, sets...))
	return f.take()
}

func (f *flowFeed) take() []row {
	f.Helper()
	var rows []row
	for _, e := range f.out.pop(nil, flowQueue) {
		line := e.appendJSON(nil, testExporter)
		f.rows = append(f.rows, line)
		var r row
		if err := json.Unmarshal(line, &r); err != nil {
			f.Fatalf("%v: %s", err, line)
		}
		rows = append(rows, r)
	}
	return rows
}

// one normalizes a single record described by alternating element, bytes.
func one(t *testing.T, fields ...any) map[string]any {
	t.Helper()
	f := newFlowFeed(t)
	f.now = time.Date(2026, 1, 1, 0, 0, 10, 0, time.UTC)
	template, body := words(256, uint16(len(fields)/2)), []byte{}
	for i := 0; i < len(fields); i += 2 {
		b := fields[i+1].([]byte)
		template = append(template, words(uint16(fields[i].(int)), uint16(len(b)))...)
		body = append(body, b...)
	}
	rows := f.give(1, 1, 0, set(2, template), set(256, body))
	if len(rows) == 1 {
		return nil
	}
	if len(rows) != 2 || rows[0].Kind != "capabilities" || rows[1].Kind != "flow" {
		t.Fatalf("%+v", rows)
	}
	return rows[1].Flow
}

func be(size int, v uint64) []byte { return binary.BigEndian.AppendUint64(nil, v)[8-size:] }

func ip(s string) []byte { return netip.MustParseAddr(s).AsSlice() }

func TestNormalize(t *testing.T) {
	const second = uint64(1767225600) // 2026-01-01T00:00:00Z
	a4, b4, a6, b6 := ip("192.0.2.1"), ip("198.51.100.2"), ip("2001:db8::1"), ip("2001:db8::2")
	none4, none6 := ip("0.0.0.0"), ip("::")
	type m = map[string]any
	for name, c := range map[string]struct {
		in   []any
		want m
	}{
		"ipv4": {[]any{8, a4, 12, b4, 7, be(2, 49152), 11, be(2, 443), 4, be(1, 6), 10, be(4, 1), 14, be(4, 22), 58, be(2, 0), 59, be(2, 40), 61, be(1, 0)},
			m{"family": 4., "src_addr": "192.0.2.1", "dst_addr": "198.51.100.2", "src_port": 49152., "dst_port": 443., "protocol": 6.,
				"ingress_interface": 1., "egress_interface": 22., "ingress_vlan": 0., "egress_vlan": 40., "direction": "ingress"}},
		"ipv6": {[]any{27, a6, 28, b6, 61, be(1, 1)}, m{"family": 6., "src_addr": "2001:db8::1", "dst_addr": "2001:db8::2", "direction": "egress"}},
		"counters stay exact and separate": {[]any{1, be(8, 1<<53+1), 2, be(3, 7), 85, be(8, 1<<64-1), 86, be(8, 0)},
			m{"bytes_delta": "9007199254740993", "packets_delta": "7", "bytes_total": "18446744073709551615", "packets_total": "0"}},
		"too wide for the field":     {[]any{7, be(4, 443), 4, be(1, 17)}, m{"src_port": "unsupported", "protocol": 17.}},
		"readings disagree":          {[]any{4, be(1, 6), 4, be(1, 17), 7, be(2, 9), 7, be(2, 9)}, m{"protocol": "unknown", "src_port": 9.}},
		"reserved vlan, bad flag":    {[]any{58, be(2, 4095), 59, be(2, 4094), 61, be(1, 2)}, m{"ingress_vlan": "unknown", "egress_vlan": 4094., "direction": "unknown"}},
		"both families":              {[]any{8, a4, 12, b4, 27, a6, 28, b6}, m{"family": "unknown", "src_addr": "unknown", "dst_addr": "unknown"}},
		"both families, one zero":    {[]any{8, a4, 12, b4, 27, none6, 28, none6}, m{"family": "unknown", "src_addr": "unknown", "dst_addr": "unknown"}},
		"version settles zero v6":    {[]any{60, be(1, 4), 8, a4, 12, b4, 27, none6, 28, none6}, m{"family": 4., "src_addr": "192.0.2.1", "dst_addr": "198.51.100.2"}},
		"version settles zero v4":    {[]any{60, be(1, 6), 8, none4, 12, none4, 27, a6, 28, b6}, m{"family": 6., "src_addr": "2001:db8::1", "dst_addr": "2001:db8::2"}},
		"version cannot settle":      {[]any{60, be(1, 4), 8, a4, 27, a6}, m{"family": "unknown", "src_addr": "unknown"}},
		"version contradicts":        {[]any{60, be(1, 6), 8, a4}, m{"family": "unknown", "src_addr": "unknown"}},
		"version only":               {[]any{60, be(1, 6)}, m{"family": 6.}},
		"other version":              {[]any{60, be(1, 5), 8, a4}, m{"family": "unsupported", "src_addr": "unknown"}},
		"tunnel layers":              {[]any{8, a4, 8, b4, 12, b4}, m{"family": 4., "src_addr": "unknown", "dst_addr": "198.51.100.2"}},
		"zero address is a value":    {[]any{8, none4}, m{"family": 4., "src_addr": "0.0.0.0"}},
		"milliseconds":               {[]any{152, be(8, second*1000+999), 153, be(8, second*1000+2000)}, m{"start_utc": "2026-01-01T00:00:00.999Z", "end_utc": "2026-01-01T00:00:02Z"}},
		"seconds agree":              {[]any{150, be(4, second), 152, be(8, second*1000+5)}, m{"start_utc": "2026-01-01T00:00:00.005Z"}},
		"seconds disagree":           {[]any{151, be(4, second+1), 153, be(8, second*1000)}, m{"end_utc": "unknown"}},
		"ends before it starts":      {[]any{150, be(4, second+1), 151, be(4, second)}, m{"start_utc": "unknown", "end_utc": "unknown"}},
		"uptime and microseconds":    {[]any{22, be(4, 5), 155, be(8, 5)}, m{"start_utc": "unsupported", "end_utc": "unsupported"}},
		"year beyond 9999":           {[]any{153, be(8, 1<<63), 4, be(1, 1)}, m{"end_utc": "unknown", "protocol": 1.}},
		"translation":                {[]any{225, a4, 227, be(2, 9)}, m{"nat_evidence": "post_translation_fields"}},
		"sampling in the record":     {[]any{305, be(4, 1), 306, be(4, 99), 304, be(2, 1)}, m{"sampling": m{"source": "record", "selector_algorithm": 1., "packet_interval": 1., "packet_space": 99.}}},
		"legacy sampling":            {[]any{34, be(4, 100), 35, be(1, 2)}, m{"sampling": m{"source": "record", "legacy_interval": 100., "legacy_algorithm": 2.}}},
		"unmapped sampling method":   {[]any{309, be(4, 5)}, m{"sampling": "unsupported"}},
		"conflicting sampling":       {[]any{34, be(4, 100), 34, be(4, 10)}, m{"sampling": "unknown"}},
		"nothing mapped is not sent": {[]any{136, be(1, 1)}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			if got := one(t, c.in...); !maps.EqualFunc(got, c.want, func(a, b any) bool { return reflect.DeepEqual(a, b) }) {
				t.Fatalf("got %v\nwant %v", got, c.want)
			}
		})
	}
}

func TestEnterpriseFieldsAreIgnored(t *testing.T) {
	f := newFlowFeed(t)
	// Enterprise 9 element 8 has the number of a source address.
	rows := f.give(1, 1, 0, set(2, words(256, 2, 0x8008, 4, 0, 9, 4, 1)), set(256, append(ip("192.0.2.66"), 6)))
	if len(rows) != 2 || len(rows[1].Flow) != 1 || len(rows[0].Capabilities.Fields) != 1 {
		t.Fatalf("%+v", rows)
	}
}

func TestPositionsAndSkippedSets(t *testing.T) {
	f := newFlowFeed(t)
	rows := f.give(1, 1, 0, octetTemplate(256), value(999, 1), set(256, words(0, 1, 0, 2)), value(256, 3))
	var at [][2]int
	for _, r := range rows[1:] {
		at = append(at, [2]int{r.SetIndex, r.RecordIndex})
	}
	if want := [][2]int{{2, 0}, {2, 1}, {3, 0}}; !reflect.DeepEqual(at, want) {
		t.Fatal(at)
	}
}

func revisions(rows []row) (out [][2]int) {
	for _, r := range rows {
		kind := 0
		if r.Kind == "flow" {
			kind = 1
		}
		out = append(out, [2]int{kind, r.Revision})
	}
	return out
}

func (f *flowFeed) expect(rows []row, want ...[2]int) {
	f.Helper()
	if got := revisions(rows); !reflect.DeepEqual(got, want) {
		f.Fatalf("got %v want %v", got, want)
	}
}

func TestTemplateRevisions(t *testing.T) {
	const c, d = 0, 1 // capabilities, data
	f := newFlowFeed(t)
	f.expect(f.give(1, 1, 0, octetTemplate(256), value(256, 1)), [2]int{c, 1}, [2]int{d, 1})
	f.expect(f.give(1, 1, 1, octetTemplate(256), value(256, 1)), [2]int{d, 1}) // refresh
	f.expect(f.give(1, 1, 2, otherTemplate(256), value(256, 1), octetTemplate(256), value(256, 1)),
		[2]int{c, 2}, [2]int{d, 2}, [2]int{c, 3}, [2]int{d, 3})
	f.give(1, 1, 4, octetTemplate(300)) // keeps the stream when 256 goes
	// A withdrawal over UDP is ignored: no rows, no revision advance, and
	// an identical refresh afterwards still keeps revision 3.
	f.expect(f.give(1, 1, 4, set(2, words(256, 0))))
	f.expect(f.give(1, 1, 4, octetTemplate(256)))
	// Genuine replacement advances to 4.
	f.expect(f.give(1, 1, 4, otherTemplate(256)), [2]int{c, 4})
	for range 5 { // keep the stream alive while 256 expires
		f.now = f.now.Add(templateLifetime / 4)
		f.give(1, 1, 4, octetTemplate(300))
	}
	f.expect(f.give(1, 1, 4, octetTemplate(256)), [2]int{c, 5}) // and after expiry
}

func TestLateMessages(t *testing.T) {
	f := newFlowFeed(t)
	base := uint32(f.now.Unix())
	f.giveAt(1, 1, 100, base, octetTemplate(256))
	f.giveAt(1, 1, 110, base+10, otherTemplate(256))
	// Sent before the replacement: which layout applied is not known.
	f.expect(f.giveAt(1, 1, 105, base+5, value(256, 1)))
	f.expect(f.giveAt(1, 1, 105, base+5, octetTemplate(256), value(256, 1)))
	// Sent after it, or carrying the layout in force.
	f.giveAt(1, 1, 120, base+20, value(256, 1))
	f.expect(f.giveAt(1, 1, 115, base+15, value(256, 1)), [2]int{1, 2})
	f.expect(f.giveAt(1, 1, 105, base+5, otherTemplate(256), value(256, 1)), [2]int{1, 2})
	if n := f.out.counts.uncertain.Load(); n != 2 {
		t.Fatal(n)
	}
}

func TestSessions(t *testing.T) {
	f := newFlowFeed(t)
	session := func(rows []row) string {
		t.Helper()
		if len(rows) == 0 {
			t.Fatal("no rows")
		}
		return rows[len(rows)-1].Session
	}
	a := session(f.give(1, 1, 9000, octetTemplate(256), value(256, 1)))
	if b := session(f.give(2, 1, 9000, octetTemplate(256))); a == b {
		t.Fatal("source ports share a session")
	}
	f.now = f.now.Add(time.Second)
	if b := session(f.give(1, 1, 9001, value(256, 1))); a != b {
		t.Fatal("session changed without a reason")
	}
	f.now = f.now.Add(time.Second)
	b := f.give(1, 1, 0, octetTemplate(256), value(256, 1)) // exporter restart
	if session(b) == a || b[0].Revision != 1 {
		t.Fatal("restart kept the session")
	}
	f.now = f.now.Add(streamIdle + time.Second)
	if c := session(f.give(1, 1, 1, octetTemplate(256))); c == session(b) {
		t.Fatal("idle expiry kept the session")
	}
	// Possibly delayed across a restart: dropped, not guessed.
	f.now = f.now.Add(time.Second)
	f.give(1, 1, 90000, octetTemplate(256))
	if rows := f.giveAt(1, 1, 80000, uint32(f.now.Unix())-5, octetTemplate(256), value(256, 1)); len(rows) != 0 {
		t.Fatal(rows)
	}
}

func TestMalformedMessageLeavesNoRows(t *testing.T) {
	f := newFlowFeed(t)
	if rows := f.give(1, 1, 0, octetTemplate(256), value(256, 1), set(256, words(1))); len(rows) != 0 || f.window.Invalid != 1 {
		t.Fatal(rows, f.window)
	}
	f.expect(f.give(1, 1, 0, octetTemplate(256)), [2]int{0, 1})
}

func TestRevisionMemoryIsBounded(t *testing.T) {
	f := newFlowFeed(t)
	first := f.give(1, 1, 0, octetTemplate(256))[0].Session
	for id := uint16(300); id < 300+3*maxRevisions; id++ {
		f.give(1, 1, 0, octetTemplate(id))
		for _, st := range f.templates.streams {
			if n := len(st.flow.revisions); n > maxRevisions {
				t.Fatal(n)
			}
		}
	}
	rows := f.give(1, 1, 0, octetTemplate(299+3*maxRevisions), value(299+3*maxRevisions, 1))
	if last := rows[len(rows)-1]; last.Session == first || last.Revision != 1 {
		t.Fatalf("%+v", last)
	}
}

// Options template 400: scope element, then packet interval and space.
func optionsTemplate(id, scope, size uint16) []byte {
	return set(3, words(id, 3, 1, scope, size, 305, 4, 306, 4))
}
func optionsData(id uint16, scope []byte, interval, space uint64) []byte {
	return set(id, bytes.Join([][]byte{scope, be(4, interval), be(4, space)}, nil))
}

func TestScopedSampling(t *testing.T) {
	f := newFlowFeed(t)
	selector := set(2, words(257, 2, 302, 8, 1, 4)) // selectorId, octets
	record := func(id uint64) []byte { return set(257, append(be(8, id), be(4, 5)...)) }
	last := func(rows []row) any {
		t.Helper()
		return rows[len(rows)-1].Flow["sampling"]
	}
	has := func(v any, space float64) bool {
		m, _ := v.(map[string]any)
		return m["source"] == "options" && m["packet_space"] == space
	}
	rows := f.give(1, 7, 0, octetTemplate(256), selector, optionsTemplate(400, 149, 4), optionsTemplate(401, 302, 4), value(256, 1))
	if last(rows) != nil {
		t.Fatal("sampling without evidence", rows)
	}
	if o := rows[2].Capabilities; o.Kind != "options" || !maps.Equal(o.Fields, map[string]string{"sampling": "supported"}) {
		t.Fatal(o)
	}
	// Another domain's scope does not apply.
	if rows := f.give(1, 7, 1, optionsData(400, be(4, 8), 1, 9), value(256, 1)); last(rows) != nil {
		t.Fatal(rows)
	}
	// This domain's does, and templates that gain it are announced.
	f.now = f.now.Add(time.Second)
	rows = f.give(1, 7, 3, optionsData(400, be(4, 7), 1, 99), value(256, 1))
	if !has(rows[0].Flow["sampling"], 99) {
		t.Fatal(rows)
	}
	announced := map[int]string{}
	for _, r := range rows[1:] {
		announced[r.Template] = r.Capabilities.Fields["sampling"]
	}
	if !maps.Equal(announced, map[int]string{256: "supported", 257: "supported"}) {
		t.Fatal(announced)
	}
	// Repeating the same values is not news.
	f.now = f.now.Add(time.Second)
	if rows := f.give(1, 7, 5, optionsData(400, be(4, 7), 1, 99)); len(rows) != 0 {
		t.Fatal(rows)
	}
	// Two applicable scopes that disagree leave it unknown. A selector that
	// does not match leaves the domain's values.
	rows = f.give(1, 7, 6, optionsData(401, be(4, 3), 1, 9), record(3))
	if rows[0].Flow["sampling"] != "unknown" {
		t.Fatal(rows)
	}
	if rows := f.give(1, 7, 8, record(4)); !has(last(rows), 99) {
		t.Fatal(rows)
	}
	// Direct evidence wins.
	direct := set(2, words(258, 2, 1, 4, 34, 4))
	rows = f.give(1, 7, 9, direct, set(258, append(be(4, 1), be(4, 50)...)))
	if s := last(rows).(map[string]any); s["source"] != "record" || s["legacy_interval"] != 50. {
		t.Fatal(rows)
	}
	// Ended before the values were known.
	f.now = f.now.Add(time.Second)
	timed := set(2, words(259, 1, 151, 4))
	rows = f.give(1, 7, 10, timed, set(259, be(4, uint64(f.now.Unix())-60)))
	if last(rows) != "unknown" {
		t.Fatal(rows)
	}
	// A delayed record, and a replaced options template.
	f.now = f.now.Add(time.Second)
	f.give(1, 7, 20, value(256, 1))
	if rows := f.giveAt(1, 7, 15, uint32(f.now.Unix())-1, value(256, 1)); last(rows) != "unknown" {
		t.Fatal(rows)
	}
	f.give(1, 7, 21, optionsTemplate(400, 149, 2))
	if rows := f.give(1, 7, 21, value(256, 1)); last(rows) != "unknown" {
		t.Fatal(rows)
	}
}

func TestExpiredAndFutureObservations(t *testing.T) {
	f := newFlowFeed(t)
	f.out.retention = time.Hour
	at := func(d time.Duration) []byte { return set(256, be(4, uint64(f.now.Add(d).Unix()))) }
	rows := f.give(1, 1, 0, set(2, words(256, 1, 151, 4)), at(-time.Hour+time.Second), at(-time.Hour), at(maxFuture), at(maxFuture+time.Second))
	if len(rows) != 3 || f.out.counts.untimely.Load() != 2 {
		t.Fatal(rows)
	}
}

// Every row goes through the contract's own checker, a separate module.
func TestRowsMatchContract(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("builds the flow v1 checker")
	}
	f := newFlowFeed(t)
	f.now = time.Date(2026, 1, 1, 0, 0, 10, 0, time.UTC)
	seed := uint32(3)
	next := func(n uint32) uint32 { seed = seed*1664525 + 1013904223; return seed >> 8 % n }
	elements := []uint16{1, 2, 4, 7, 8, 10, 11, 12, 14, 21, 22, 27, 28, 34, 35, 48, 58, 59, 60, 61, 85, 86, 136, 150, 151, 152, 153, 154, 225, 304, 305, 306, 309}
	sizes := []uint16{1, 2, 4, 8, 16}
	usual := map[uint16]uint16{8: 4, 12: 4, 27: 16, 28: 16, 150: 4, 151: 4, 152: 8, 153: 8, 1: 8, 85: 8, 4: 1, 60: 1, 61: 1, 7: 2, 11: 2, 58: 2, 59: 2}
	for i := range uint32(3000) {
		id := uint16(256 + next(8))
		n := 1 + next(8)
		template, body := words(id, uint16(n)), []byte{}
		for range n {
			e := elements[next(uint32(len(elements)))]
			size := sizes[next(5)]
			if u := usual[e]; u > 0 && next(4) > 0 {
				size = u
			}
			template = append(template, words(e, size)...)
			b := make([]byte, size)
			for j := range b {
				if next(3) > 0 {
					b[j] = byte(next(256))
				}
			}
			switch e {
			case 60:
				b[size-1] = byte(4 + 2*next(2))
			case 150, 151:
				if size == 4 {
					b = be(4, uint64(f.now.Unix())-uint64(next(3)))
				}
			case 152, 153:
				if size == 8 {
					b = be(8, uint64(f.now.UnixMilli())-uint64(next(3000)))
				}
			}
			body = append(body, b...)
		}
		f.give(1, 1+i%2, i, set(2, template), set(id, body), optionsTemplate(400, 149, 4), optionsData(400, be(4, uint64(1+next(3))), uint64(next(5)), uint64(next(100))))
	}
	if len(f.rows) < 4000 {
		t.Fatal("too few rows", len(f.rows))
	}
	cmd := exec.Command("go", "run", ".", "-")
	cmd.Dir = filepath.Join("..", "contracts", "flow-v1")
	cmd.Stdin = bytes.NewReader(bytes.Join(f.rows, nil))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	t.Logf("%d rows accepted", len(f.rows))
}

func TestFlowConfig(t *testing.T) {
	good := map[string]string{"FLOWWATCH_FLOW_OUTPUT": "on", "FLOWWATCH_DETAIL_STORAGE": "on", "FLOWWATCH_DETAIL_RETENTION": "24h",
		"FLOWWATCH_FLOW_EXPORTER_ID": testExporter, "FLOWWATCH_FLOW_SOCKET": filepath.Join(t.TempDir(), "sink")}
	try := func(change map[string]string) (*flowOutput, error) {
		env := maps.Clone(good)
		maps.Copy(env, change)
		return flowConfig(func(k string) string { return env[k] })
	}
	if o, err := try(nil); o == nil || err != nil {
		t.Fatal(err)
	}
	// A socket, retention or alias left behind enables nothing.
	for _, v := range []string{"", "off"} {
		if o, err := try(map[string]string{"FLOWWATCH_FLOW_OUTPUT": v, "FLOWWATCH_DETAIL_STORAGE": v}); o != nil || err != nil {
			t.Fatal(v, err)
		}
	}
	for key, values := range map[string][]string{
		"FLOWWATCH_FLOW_OUTPUT": {"", "off", "true", "ON"}, "FLOWWATCH_DETAIL_STORAGE": {"", "off", "1"},
		"FLOWWATCH_DETAIL_RETENTION": {"", "0", "59s", "25h", "-1h", "MARKER"},
		"FLOWWATCH_FLOW_EXPORTER_ID": {"", "MARKER", strings.ToUpper("abcdefabcdefabcdefabcdefabcdefab"), testExporter + "00"},
		"FLOWWATCH_FLOW_SOCKET":      {"", "MARKER", "tcp://192.0.2.1:1"},
	} {
		for _, v := range values {
			o, err := try(map[string]string{key: v})
			if o != nil || err == nil || strings.Contains(err.Error(), "MARKER") || strings.Contains(err.Error(), "192.0.2") {
				t.Errorf("%s=%q: %v", key, v, err)
			}
		}
	}
}

// --- Sink behavior ---

type sink struct {
	*testing.T
	path string
	l    net.Listener
}

func socketDir(t *testing.T) string {
	if runtime.GOOS != "linux" {
		t.Skip("socket permissions are checked on Linux")
	}
	dir, err := os.MkdirTemp("", "fw") // short: socket paths are limited to 107 bytes
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

func newSink(t *testing.T, path string) *sink {
	l, err := net.Listen("unix", path)
	if err == nil {
		err = os.Chmod(path, 0o600)
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	return &sink{t, path, l}
}

type log struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *log) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}
func (l *log) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func (o *flowOutput) balanced(t *testing.T) {
	t.Helper()
	c := &o.counts
	if got := c.sent.Load() + c.full.Load() + c.aged.Load() + c.stopped.Load(); got != c.produced.Load() || o.queued() != 0 {
		t.Fatalf("produced %d, accounted %d, queued %d", c.produced.Load(), got, o.queued())
	}
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); !ok(); time.Sleep(2 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("timed out: " + what)
		}
	}
}

func rowsAt(now time.Time, n int) []event {
	events := make([]event, n)
	for i := range events {
		events[i] = event{sequence: uint32(i), received: now, expires: now.Add(flowMaxAge), template: 256, revision: 1, exported: uint32(now.Unix())}
		events[i].flow.n[fProtocol] = number{6, observed}
	}
	return events
}

func sequences(t *testing.T, lines [][]byte) map[uint32]int {
	seen := map[uint32]int{}
	for _, line := range lines {
		var r struct{ Sequence uint32 }
		if err := json.Unmarshal(line, &r); err != nil {
			t.Fatalf("%v: %s", err, line)
		}
		seen[r.Sequence]++
	}
	return seen
}

func TestDeliveryAcrossSinkRestart(t *testing.T) {
	t.Parallel()
	path, logs := filepath.Join(socketDir(t), "s"), &log{}
	o := newFlowOutput(testExporter, path, time.Hour, logs)
	go o.run(20 * time.Millisecond)
	o.push(rowsAt(time.Now(), 5000), "", 0) // no sink yet
	eventually(t, "a failed connection", func() bool { return o.counts.dialFailures.Load() > 0 })

	s := newSink(t, path)
	conn, err := s.l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	// Read a little, then die with a row cut in half.
	r := bufio.NewReader(conn)
	var lines [][]byte
	for range 1000 {
		line, err := r.ReadBytes('\n')
		if err != nil {
			t.Fatal(err)
		}
		lines = append(lines, line)
	}
	conn.Close()
	s.l.Close()
	before := o.epoch.Load()

	s = newSink(t, path)
	if conn, err = s.l.Accept(); err != nil {
		t.Fatal(err)
	}
	r = bufio.NewReader(conn)
	for last := false; !last; {
		line, err := r.ReadBytes('\n')
		if err != nil {
			t.Fatal(err)
		}
		lines = append(lines, line)
		last = bytes.Contains(line, []byte(`"sequence":4999,`))
	}
	o.close()
	seen := sequences(t, lines)
	for i := range uint32(1000) {
		if seen[i] != 1 {
			t.Fatal("row lost or repeated", i, seen[i])
		}
	}
	// A row the dead sink never read from its socket cannot be recovered, but
	// at most a socket buffer's worth is affected.
	t.Logf("%d of 5000 distinct rows arrived", len(seen))
	if o.epoch.Load() == before {
		t.Fatal("reconnecting did not ask for new capabilities")
	}
	o.balanced(t)
	if !strings.Contains(logs.String(), "sink=down") || strings.Contains(logs.String(), path) {
		t.Fatal(logs)
	}
}

func TestSlowSinkGetsEveryRowOnce(t *testing.T) {
	t.Parallel()
	path := filepath.Join(socketDir(t), "s")
	s := newSink(t, path)
	o := newFlowOutput(testExporter, path, time.Hour, io.Discard)
	go o.run(time.Second)
	const n = 3000
	o.push(rowsAt(time.Now(), n), "", 0)
	conn, err := s.l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(flowWriteTimeout / 2) // the socket fills and the writer blocks
	r := bufio.NewReaderSize(conn, 512)
	var lines [][]byte
	for len(lines) < n {
		line, err := r.ReadBytes('\n')
		if err != nil {
			t.Fatal(err)
		}
		lines = append(lines, line)
	}
	o.close()
	if seen := sequences(t, lines); len(seen) != n || o.counts.writeFailures.Load() != 0 {
		t.Fatal(len(seen), o.counts.writeFailures.Load())
	}
	o.balanced(t)
}

func TestFullQueueDropsNewestAndNeverBlocks(t *testing.T) {
	t.Parallel()
	o := newFlowOutput(testExporter, "/nonexistent", time.Hour, io.Discard)
	start := time.Now()
	for range 20 {
		o.push(rowsAt(start, flowQueue/10), "", 0)
	}
	extra := []event{{capabilities: &capabilities{}, received: start, expires: start.Add(flowMaxAge)}}
	o.push(extra, "", 0)
	if n := o.counts.full.Load(); o.queued() != flowQueue || n != uint64(20*(flowQueue/10)-flowQueue+1) {
		t.Fatal(o.queued(), n)
	}
	if o.epoch.Load() != 1 {
		t.Fatal("losing a capabilities row went unnoticed")
	}
	if o.ring[0].sequence != 0 || o.ring[0].received != start {
		t.Fatal("oldest row was replaced")
	}
	go o.run(time.Second)
	o.close()
	o.balanced(t)
	for i := range o.ring {
		if o.ring[i] != (event{}) {
			t.Fatal("discarded row still in memory")
		}
	}
}

// Turning detail off means stopping the collector, so nothing may follow.
func TestCloseDiscardsAtOnce(t *testing.T) {
	path := filepath.Join(socketDir(t), "s")
	o := newFlowOutput(testExporter, path, time.Hour, io.Discard)
	go o.run(time.Second)
	o.push(rowsAt(time.Now(), 5000), "", 0)
	eventually(t, "a failed connection", func() bool { return o.counts.dialFailures.Load() > 0 })
	start := time.Now()
	o.close()
	if d := time.Since(start); d > time.Second || o.counts.stopped.Load() != 5000 || o.counts.sent.Load() != 0 {
		t.Fatal(d, o.counts.stopped.Load())
	}
	o.balanced(t)
}

// A stop must end a blocked write at once, and the final counts must match what
// the peer can read: a row counts as sent only if the socket took all of it.
func TestStopEndsBlockedWrite(t *testing.T) {
	t.Parallel()
	const rows = 5000
	for name, c := range map[string]struct {
		healthy bool
		stalled time.Duration // before the stop
	}{"healthy reader": {healthy: true}, "just stalled": {}, "stalled for 1 s": {stalled: time.Second}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(socketDir(t), "s")
			sink, out := newSink(t, path), &log{}
			o := newFlowOutput(testExporter, path, time.Hour, out)
			go o.run(time.Hour)
			o.push(rowsAt(time.Now(), rows), "", 0)
			conn, err := sink.l.Accept()
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			read := make(chan []byte, 1)
			drain := func() { b, _ := io.ReadAll(conn); read <- b }
			if c.healthy {
				go drain()
				eventually(t, "some rows", func() bool { return o.counts.sent.Load() > 0 })
			} else {
				last, since := uint64(0), time.Now()
				eventually(t, "a blocked write", func() bool {
					if n := o.counts.sent.Load(); n != last {
						last, since = n, time.Now()
					}
					return last > 0 && time.Since(since) > 50*time.Millisecond+c.stalled
				})
			}
			start := time.Now()
			o.close()
			took := time.Since(start)
			if !c.healthy {
				go drain()
			}
			b := <-read
			whole := b[:bytes.LastIndexByte(b, '\n')+1]
			seen := sequences(t, bytes.Split(bytes.TrimSuffix(whole, []byte("\n")), []byte("\n")))
			sent, lost := o.counts.sent.Load(), o.counts.stopped.Load()
			for i := range uint32(sent) {
				if seen[i] != 1 {
					t.Fatalf("row %d arrived %d times", i, seen[i])
				}
			}
			if len(seen) != int(sent) || sent+lost != rows || !c.healthy && lost == 0 {
				t.Errorf("%d whole rows arrived, %d counted as sent, %d as lost", len(seen), sent, lost)
			}
			if want := fmt.Sprintf("sent=%d lost_full=0 lost_aged=0 lost_shutdown=%d ", sent, lost); !strings.Contains(out.String(), want) {
				t.Errorf("want %q in the final report: %s", want, out)
			}
			o.balanced(t)
			if took > 500*time.Millisecond {
				t.Errorf("the stop took %v", took)
			}
			t.Logf("stopped in %v: %d sent, %d lost, %d bytes of an unfinished row", took.Round(time.Microsecond), sent, lost, len(b)-len(whole))
		})
	}
}

// The stop comes while a row is half written. net.Pipe has no buffer, so the
// reader decides exactly how much is taken.
func TestStopInsideRow(t *testing.T) {
	t.Parallel()
	for _, extra := range []int{0, 10} {
		o := newFlowOutput(testExporter, "", time.Hour, io.Discard)
		close(o.done) // run is not used here
		batch := rowsAt(time.Now(), 3)
		first := len(batch[0].appendJSON(nil, testExporter))
		var buf []byte
		for i := range batch {
			buf = batch[i].appendJSON(buf, testExporter)
		}
		client, server := net.Pipe()
		go func() {
			io.ReadFull(server, make([]byte, first+extra))
			o.close()
		}()
		var since time.Time
		start := time.Now()
		lines, ok := o.write(client, buf, batch, &since)
		if took := time.Since(start); lines != 1 || ok || took > 500*time.Millisecond {
			t.Errorf("%d bytes of the second row: %d lines, ok=%v after %v", extra, lines, ok, took)
		}
		// The same for a write that begins after the stop.
		start, since = time.Now(), time.Time{}
		lines, ok = o.write(client, buf, batch, &since)
		if took := time.Since(start); lines != 0 || ok || took > 500*time.Millisecond {
			t.Errorf("after the stop: %d lines, ok=%v after %v", lines, ok, took)
		}
		client.Close()
	}
}

func TestQueuedRowsAge(t *testing.T) {
	t.Parallel()
	if flowMaxAge+flowWriteTimeout > time.Minute {
		t.Fatal("rows could outlive the privacy limit")
	}
	o := newFlowOutput(testExporter, "/nonexistent", time.Hour, io.Discard)
	now := time.Now()
	o.push(rowsAt(now.Add(-flowMaxAge-time.Second), 1000), "", 0)
	o.push(rowsAt(now, 10), "", 0)
	// Behind more rows than one batch, so only the regular check can find it.
	deep := rowsAt(now, flowBatch+1)
	deep[flowBatch].expires = now.Add(100 * time.Millisecond)
	o.push(deep, "", 0)
	go o.run(time.Second)
	eventually(t, "old rows to go", func() bool { return o.counts.aged.Load() == 1001 })
	o.close()
	if n := o.counts.stopped.Load(); n != 10+flowBatch {
		t.Fatal(n)
	}
	o.balanced(t)
}

// A flow is dropped at the end of its retention even if it was accepted before,
// wherever it is in the queue.
func TestRetentionEndsWhileSinkIsAway(t *testing.T) {
	t.Parallel()
	path := filepath.Join(socketDir(t), "s")
	o := newFlowOutput(testExporter, path, time.Minute, io.Discard)
	c, plain := collector{exporter: source.Addr(), flows: o}, collector{exporter: source.Addr()}
	now := time.Now()
	var body []byte
	for _, age := range []time.Duration{10 * time.Second, 59 * time.Second, 5 * time.Second} {
		body = append(body, be(8, uint64(now.Add(-age).UnixMilli()))...)
	}
	p := message(1, 7, uint32(now.Unix()), set(2, words(256, 1, 153, 8)), set(256, body))
	plain.receive(bytes.Clone(p), source, now)
	c.receive(p, source, now)
	if c.window != plain.window || c.window.Records != 3 || o.queued() != 4 {
		t.Fatal(c.window, o.queued())
	}
	go o.run(time.Second)
	time.Sleep(2 * time.Second)
	s := newSink(t, path)
	conn, err := s.l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	r := bufio.NewReader(conn)
	var got []int
	for range 3 {
		line, err := r.ReadBytes('\n')
		if err != nil {
			t.Fatal(err)
		}
		var v row
		if err := json.Unmarshal(line, &v); err != nil {
			t.Fatal(err)
		}
		if v.Kind == "flow" {
			got = append(got, v.RecordIndex)
		}
	}
	o.close()
	if rest, _ := io.ReadAll(r); len(rest) > 0 || !reflect.DeepEqual(got, []int{0, 2}) || o.counts.aged.Load() != 1 || o.counts.sent.Load() != 3 {
		t.Fatal(got, len(rest), o.counts.aged.Load(), o.counts.sent.Load())
	}
	o.balanced(t)
}

func TestDeadlinesInAnyOrder(t *testing.T) {
	o := newFlowOutput(testExporter, "", time.Hour, io.Discard)
	now := time.Now()
	events := rowsAt(now, 6)
	events[1].expires, events[4].expires = now.Add(time.Second), now.Add(time.Second)
	events[4].capabilities = &capabilities{}
	o.head = len(o.ring) - 3 // wraps
	o.push(events, "", 0)
	if o.purge(now.Add(time.Second - 1)); o.queued() != 6 {
		t.Fatal("dropped early")
	}
	all := append([]event(nil), events...)
	batch := o.unexpired(all, now.Add(time.Second))
	if all[4] != (event{}) || all[5] != (event{}) {
		t.Fatal("expired row still in the batch's memory")
	}
	aged, epoch := o.counts.aged.Load(), o.epoch.Load()
	o.purge(now.Add(time.Second)) // exactly at the deadline
	if aged != 2 || o.counts.aged.Load() != 4 || epoch != 1 || o.epoch.Load() != 2 {
		t.Fatal(aged, o.counts.aged.Load(), epoch, o.epoch.Load())
	}
	for _, left := range [][]event{batch, o.pop(nil, 10)} {
		var seen []uint32
		for _, e := range left {
			seen = append(seen, e.sequence)
		}
		if !reflect.DeepEqual(seen, []uint32{0, 2, 3, 5}) {
			t.Fatal(seen)
		}
	}
	for i := range o.ring {
		if o.ring[i] != (event{}) {
			t.Fatal("expired row still in memory")
		}
	}
}

// A blocked write must not offer a row after its deadline. net.Pipe has no
// buffer, so the reader decides exactly how much is taken.
func TestBlockedWriteStopsAtDeadline(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		extra int // bytes of the second line
		ok    bool
	}{"between lines": {0, true}, "inside a line": {10, false}} {
		o := newFlowOutput(testExporter, "", time.Hour, io.Discard)
		batch := rowsAt(time.Now(), 3)
		batch[1].expires = time.Now().Add(150 * time.Millisecond)
		first := len(batch[0].appendJSON(nil, testExporter))
		var buf []byte
		for i := range batch {
			buf = batch[i].appendJSON(buf, testExporter)
		}
		client, server := net.Pipe()
		read := make(chan int)
		go func() {
			io.ReadFull(server, make([]byte, first+c.extra))
			time.Sleep(300 * time.Millisecond)
			server.SetReadDeadline(time.Now().Add(50 * time.Millisecond))
			more, _ := server.Read(make([]byte, 4096))
			read <- more
		}()
		var since time.Time
		start := time.Now()
		lines, ok := o.write(client, buf, batch, &since)
		if took := time.Since(start); lines != 1 || ok != c.ok || took > flowWriteTimeout/2 {
			t.Errorf("%s: %d lines, ok=%v after %v", name, lines, ok, took)
		}
		if more := <-read; more != 0 {
			t.Errorf("%s: %d bytes after the deadline", name, more)
		}
		client.Close()
	}
}

// Rows that keep expiring must not hide a sink that takes nothing.
func TestStuckSinkIsNoticedWhileRowsExpire(t *testing.T) {
	t.Parallel()
	o := newFlowOutput(testExporter, "", time.Hour, io.Discard)
	client, _ := net.Pipe() // never read
	defer client.Close()
	var since time.Time
	start := time.Now()
	for ok := true; ok; {
		batch := rowsAt(time.Now(), 1)
		batch[0].expires = time.Now().Add(100 * time.Millisecond)
		_, ok = o.write(client, batch[0].appendJSON(nil, testExporter), batch, &since)
		if time.Since(start) > 2*flowWriteTimeout {
			t.Fatal("still waiting")
		}
	}
	if took := time.Since(start); took < flowWriteTimeout {
		t.Fatal(took)
	}
}

func TestSinkMustBePrivate(t *testing.T) {
	dir := socketDir(t)
	path := filepath.Join(dir, "s")
	s := newSink(t, path)
	go func() {
		for {
			c, err := s.l.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	try := func(want bool) {
		t.Helper()
		c, err := dialSink(path)
		if (err == nil) != want {
			t.Fatal(err)
		}
		if c != nil {
			c.Close()
		}
	}
	try(true)
	os.Chmod(path, 0o602)
	try(false)
	os.Chmod(path, 0o660)
	try(true)
	os.Chmod(dir, 0o777)
	try(false)
	os.Chmod(dir, 0o700)
	link := filepath.Join(dir, "link")
	os.Symlink(path, link)
	path = link
	try(false)
	path = filepath.Join(dir, "file")
	os.WriteFile(path, nil, 0o600)
	try(false)
}

// total adds up summary lines, which must hold nothing but summary v1.
func total(t *testing.T, out *log) summary {
	var sum summary
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		if line == "" {
			continue
		}
		var s summary
		d := json.NewDecoder(strings.NewReader(line))
		d.DisallowUnknownFields()
		if err := d.Decode(&s); err != nil || s.Schema != 1 {
			t.Error(err, line)
		}
		sum.Datagrams += s.Datagrams
		sum.Records += s.Records
		sum.Octets += s.Octets
		sum.Missing += s.Missing + s.Invalid
	}
	return sum
}

// The summary stream must be the same whether the output is off, its sink is
// missing, or its sink accepts and never reads.
func TestSummariesDoNotDependOnSink(t *testing.T) {
	t.Parallel()
	dir := socketDir(t)
	stuck := newSink(t, filepath.Join(dir, "stuck"))
	// Never accepted: the kernel still completes the connection and then fills.
	const messages = 400 // 40 records each
	body := bytes.Repeat(words(0xc000, 0x0242, 0xc633, 0x6442, 4, 7, 0, 999), 40)
	run := func(t *testing.T, o *flowOutput) (summary, string) {
		sock, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if err != nil {
			t.Fatal(err)
		}
		defer sock.Close()
		client, err := net.DialUDP("udp4", nil, sock.LocalAddr().(*net.UDPAddr))
		if err != nil {
			t.Fatal(err)
		}
		defer client.Close()
		ctx, cancel := context.WithCancel(context.Background())
		if o != nil {
			go o.run(50 * time.Millisecond)
		}
		out, sent := &log{}, make(chan string, 1)
		go func() {
			defer cancel()
			client.Write(message(1, 0, uint32(time.Now().Unix()), set(2, words(256, 5, 8, 4, 12, 4, 58, 2, 10, 2, 1, 4))))
			for i := range messages {
				client.Write(message(1, uint32(i*40), uint32(time.Now().Unix()), set(256, body)))
				if i%40 != 39 {
					continue
				}
				// Small enough for the socket buffer, then wait for it to be counted.
				// The limit is shorter than one blocked write to the sink.
				for end := time.Now().Add(flowWriteTimeout * 3 / 4); total(t, out).Records < uint64((i+1)*40); time.Sleep(time.Millisecond) {
					if time.Now().After(end) {
						sent <- "collection stalled"
						return
					}
				}
			}
			sent <- ""
		}()
		if err := collect(ctx, sock, source.Addr(), 20*time.Millisecond, out, o); err != nil {
			t.Fatal(err)
		}
		if problem := <-sent; problem != "" {
			t.Fatal(problem)
		}
		if o != nil {
			o.close()
			o.balanced(t)
		}
		return total(t, out), out.String()
	}
	want := summary{Datagrams: messages + 1, Records: messages * 40, Octets: messages * 40 * 999}
	for name, path := range map[string]string{"off": "", "absent": filepath.Join(dir, "absent"), "stuck": stuck.path} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var o *flowOutput
			logs := &log{}
			if path != "" {
				o = newFlowOutput(testExporter, path, time.Hour, logs)
			}
			got, out := run(t, o)
			if got != want {
				t.Fatalf("got %+v\nwant %+v", got, want)
			}
			for _, marker := range []string{"192.0.2.66", "198.51.100.66", "flow-v1", dir, testExporter} {
				if strings.Contains(out+logs.String(), marker) {
					t.Fatalf("%q leaked", marker)
				}
			}
			if o != nil && o.counts.produced.Load() != messages*40+1 {
				t.Fatal(o.counts.produced.Load())
			}
		})
	}
}

// Whatever arrives, summaries match a collector without the output, and rows
// are single JSON lines.
func FuzzFlowRows(f *testing.F) {
	now := time.Unix(1767225610, 0)
	f.Add(message(1, 0, 1767225610, octetTemplate(256), value(256, 1)), value(256, 2))
	f.Add(message(1, 0, 1767225610, optionsTemplate(400, 149, 4), optionsData(400, be(4, 1), 1, 9), octetTemplate(256)), octetTemplate(256))
	f.Add(message(1, 0, 1767225610, set(2, words(256, 4, 27, 16, 153, 8, 58, 2, 34, 4))), set(256, make([]byte, 30)))
	f.Fuzz(func(t *testing.T, first, sets []byte) {
		if len(sets) > 60000 {
			return
		}
		plain := collector{exporter: source.Addr()}
		with := collector{exporter: source.Addr(), flows: newFlowOutput(testExporter, "", time.Hour, io.Discard)}
		with.flows.ring = with.flows.ring[:64]
		for i, p := range [][]byte{first, message(1, 1, 1767225611, sets), first} {
			at := now.Add(time.Duration(i) * time.Second)
			plain.receive(bytes.Clone(p), source, at)
			with.receive(p, source, at)
			clear(p) // the receive buffer is reused
		}
		if plain.window != with.window {
			t.Fatalf("%+v\n%+v", plain.window, with.window)
		}
		for _, e := range with.flows.pop(nil, flowQueue) {
			line := e.appendJSON(nil, testExporter)
			if !json.Valid(line) || bytes.Count(line, []byte("\n")) != 1 || e.revision == 0 || len(e.session) != 32 {
				t.Fatalf("%s", line)
			}
		}
	})
}

// Cost of one datagram of 25 ordinary records: without the output, on the
// receive path with it, and including delivery to a sink that reads.
func BenchmarkFlowOutput(b *testing.B) {
	layout := words(256, 13, 8, 4, 12, 4, 7, 2, 11, 2, 4, 1, 10, 4, 14, 4, 58, 2, 61, 1, 1, 8, 2, 8, 152, 8, 153, 8)
	now := time.Now()
	record := bytes.Join([][]byte{ip("192.0.2.1"), ip("198.51.100.2"), be(2, 50000), be(2, 443), be(1, 6), be(4, 1), be(4, 2), be(2, 10), be(1, 0),
		be(8, 1500), be(8, 3), be(8, uint64(now.UnixMilli()-900)), be(8, uint64(now.UnixMilli()))}, nil)
	for _, mode := range []string{"off", "queued", "delivered"} {
		b.Run(mode, func(b *testing.B) {
			c := collector{exporter: source.Addr()}
			if mode != "off" {
				path := filepath.Join(b.TempDir(), "s")
				c.flows = newFlowOutput(testExporter, path, time.Hour, io.Discard)
				if mode == "delivered" {
					l, err := net.Listen("unix", path)
					if err != nil {
						b.Fatal(err)
					}
					defer l.Close()
					os.Chmod(path, 0o600)
					os.Chmod(filepath.Dir(path), 0o700)
					go func() {
						if conn, err := l.Accept(); err == nil {
							io.Copy(io.Discard, conn)
						}
					}()
					go c.flows.run(time.Hour)
					defer c.flows.close()
				}
			}
			now := time.Now()
			data := message(1, 0, uint32(now.Unix()), set(256, bytes.Repeat(record, 25)))
			c.receive(message(1, 0, uint32(now.Unix()), set(2, layout)), source, now)
			b.ReportAllocs()
			b.ResetTimer()
			for i := range b.N {
				c.receive(data, source, time.Now())
				if i%1000 == 999 { // make room, so rows are kept rather than dropped
					if mode == "queued" {
						c.flows.head, c.flows.count = 0, 0
					}
					for mode == "delivered" && c.flows.queued() > flowQueue/2 {
						time.Sleep(100 * time.Microsecond)
					}
				}
			}
			for mode == "delivered" && c.flows.counts.sent.Load() < c.flows.counts.produced.Load() {
				time.Sleep(100 * time.Microsecond)
			}
			b.StopTimer()
			if c.window.Records != uint64(25*b.N) || mode != "off" &&
				(c.flows.counts.produced.Load() != uint64(25*b.N+1) || c.flows.counts.full.Load() > 0) {
				b.Fatal("rows were lost")
			}
		})
	}
}
