package main

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"math/rand"
	"net"
	"net/netip"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

const testExporter = "00000000000000000000000000000001"

func noSink() (net.Conn, error) { return nil, net.ErrClosed }

type flowFeed struct {
	*feed
	sequence uint32
}

func newFlowFeed(t *testing.T) *flowFeed {
	f := &flowFeed{feed: newFeed(t)}
	f.now = time.Date(2026, 1, 1, 0, 0, 10, 0, time.UTC)
	f.flows = newFlowOutput(testExporter, time.Hour, noSink)
	return f
}

func (f *flowFeed) exported() uint32 { return uint32(f.now.Unix()) }

// rows sends one message now and returns the rows it queued.
func (f *flowFeed) rows(sets ...[]byte) []map[string]any {
	f.Helper()
	f.sequence++
	return f.raw(message(7, f.sequence, f.exported(), sets...))
}

func (f *flowFeed) raw(p []byte) []map[string]any {
	f.Helper()
	if s := f.send(1000, p); s.Invalid > 0 {
		f.Fatalf("invalid: %+v", s)
	}
	return f.take()
}

func (f *flowFeed) take() (out []map[string]any) {
	f.Helper()
	for _, r := range f.flows.queue {
		b, err := json.Marshal(r)
		if err != nil {
			f.Fatal(err)
		}
		var m map[string]any
		if err := json.Unmarshal(b, &m); err != nil {
			f.Fatal(err)
		}
		out = append(out, m)
	}
	f.flows.queue = nil
	return
}

func only(t *testing.T, rows []map[string]any, kind string) map[string]any {
	t.Helper()
	var found map[string]any
	for _, r := range rows {
		if r["kind"] == kind {
			if found != nil {
				t.Fatalf("several %s rows: %v", kind, rows)
			}
			found = r
		}
	}
	if found == nil {
		t.Fatalf("no %s row: %v", kind, rows)
	}
	return found
}

type element struct {
	id    uint16
	value []byte
}

func num(id uint16, size int, v uint64) element {
	b := binary.BigEndian.AppendUint64(nil, v)
	return element{id, b[8-size:]}
}

func ip(id uint16, s string) element { return element{id, netip.MustParseAddr(s).AsSlice()} }

func describe(id uint16, fields []element) (template, data []byte) {
	template = words(id, uint16(len(fields)))
	for _, e := range fields {
		template = append(template, words(e.id, uint16(len(e.value)))...)
		data = append(data, e.value...)
	}
	return set(2, template), set(id, data)
}

func (f *flowFeed) flow(fields ...element) map[string]any {
	f.Helper()
	template, data := describe(256, fields)
	return only(f.T, f.rows(template, data), "flow")["flow"].(map[string]any)
}

func TestFlowMapping(t *testing.T) {
	const second = uint64(1767225600) // 2026-01-01
	type values = map[string]any
	for name, tc := range map[string]struct {
		in   []element
		want values
	}{
		"IPv4": {
			[]element{num(152, 8, second*1000+999), num(153, 8, second*1000+2000), ip(8, "192.0.2.1"), ip(12, "198.51.100.2"),
				num(7, 2, 49152), num(11, 2, 443), num(4, 1, 6), num(10, 4, 1), num(14, 2, 22), num(58, 2, 0), num(59, 2, 40),
				num(1, 8, 9007199254740993), num(2, 4, 3), num(85, 8, 1<<64-1), num(86, 8, 0), num(61, 1, 0), ip(225, "203.0.113.1")},
			values{"start_utc": "2026-01-01T00:00:00.999Z", "end_utc": "2026-01-01T00:00:02Z", "family": 4., "src_addr": "192.0.2.1",
				"dst_addr": "198.51.100.2", "src_port": 49152., "dst_port": 443., "protocol": 6., "ingress_interface": 1.,
				"egress_interface": 22., "ingress_vlan": 0., "egress_vlan": 40., "bytes_delta": "9007199254740993", "packets_delta": "3",
				"bytes_total": "18446744073709551615", "packets_total": "0", "direction": "ingress", "nat_evidence": "post_translation_fields"},
		},
		"IPv6":           {[]element{ip(27, "2001:db8::1"), ip(28, "::ffff:192.0.2.1"), num(60, 1, 6)}, values{"family": 6., "src_addr": "2001:db8::1", "dst_addr": "::ffff:192.0.2.1"}},
		"missing fields": {[]element{num(1, 4, 0)}, values{"bytes_delta": "0"}},
		"both families, one used": {[]element{ip(8, "192.0.2.1"), ip(27, "::"), ip(28, "::")},
			values{"family": 4., "src_addr": "192.0.2.1"}},
		"both families used": {[]element{ip(8, "192.0.2.1"), ip(27, "2001:db8::1"), ip(28, "2001:db8::2")},
			values{"family": "unknown", "src_addr": "unknown", "dst_addr": "unknown"}},
		"version conflict":  {[]element{ip(8, "192.0.2.1"), num(60, 1, 6)}, values{"family": "unknown", "src_addr": "unknown"}},
		"other version":     {[]element{num(60, 1, 5)}, values{"family": "unknown"}},
		"repeated, same":    {[]element{num(1, 4, 9), num(1, 4, 9)}, values{"bytes_delta": "9"}},
		"repeated, differs": {[]element{num(1, 4, 9), num(1, 4, 8)}, values{"bytes_delta": "unknown"}},
		"wrong sizes": {[]element{num(7, 4, 80), num(1, 0, 0), {8, make([]byte, 3)}},
			values{"src_port": "unsupported", "bytes_delta": "unsupported", "family": 4., "src_addr": "unsupported"}},
		"reserved":          {[]element{num(58, 2, 4095), num(59, 2, 4094), num(61, 1, 2)}, values{"ingress_vlan": "unknown", "egress_vlan": 4094., "direction": "unknown"}},
		"seconds":           {[]element{num(150, 4, second), num(151, 4, second+1)}, values{"start_utc": "2026-01-01T00:00:00Z", "end_utc": "2026-01-01T00:00:01Z"}},
		"times agree":       {[]element{num(151, 4, second), num(153, 8, second*1000+5)}, values{"end_utc": "2026-01-01T00:00:00.005Z"}},
		"times conflict":    {[]element{num(151, 4, second+1), num(153, 8, second*1000+5)}, values{"end_utc": "unknown"}},
		"end before start":  {[]element{num(150, 4, second+1), num(151, 4, second)}, values{"start_utc": "unknown", "end_utc": "unknown"}},
		"other time units":  {[]element{num(22, 4, 1), num(155, 8, 1)}, values{"start_utc": "unsupported", "end_utc": "unsupported"}},
		"year above 9999":   {[]element{num(153, 8, 1<<63)}, values{"end_utc": "unsupported"}},
		"direct sampling":   {[]element{num(304, 2, 1), num(305, 4, 1), num(306, 4, 99)}, values{"sampling": values{"source": "record", "selector_algorithm": 1., "packet_interval": 1., "packet_space": 99.}}},
		"legacy sampling":   {[]element{num(34, 4, 100), num(35, 1, 0)}, values{"sampling": values{"source": "record", "legacy_interval": 100., "legacy_algorithm": 0.}}},
		"other sampling":    {[]element{num(311, 8, 1)}, values{"sampling": "unsupported"}},
		"sampling conflict": {[]element{num(34, 4, 1), num(34, 4, 2), num(35, 1, 1)}, values{"sampling": "unknown"}},
	} {
		t.Run(name, func(t *testing.T) {
			if got := newFlowFeed(t).flow(tc.in...); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got  %v\nwant %v", got, tc.want)
			}
		})
	}
}

func TestEnterpriseAndUnmappedFields(t *testing.T) {
	f := newFlowFeed(t)
	// Enterprise field with the number of octetDeltaCount, then ID 82.
	rows := f.rows(set(2, words(256, 2, 0x8001, 4, 0, 9, 82, 2)), set(256, []byte{1, 2, 3, 4, 'h', 'i'}))
	c := only(t, rows, "capabilities")["capabilities"].(map[string]any)
	if len(rows) != 1 || len(c["fields"].(map[string]any)) != 0 || f.flows.unmapped.Load() != 1 {
		t.Fatal(rows, f.flows.unmapped.Load())
	}
}

func TestFlowEnvelope(t *testing.T) {
	f := newFlowFeed(t)
	// The skipped unknown set keeps its position.
	rows := f.rows(value(999, 1), octetTemplate(256), set(256, words(0, 5, 0, 6)))
	if len(rows) != 3 {
		t.Fatal(rows)
	}
	for i, r := range rows[1:] {
		if r["set_index"] != 2. || r["record_index"] != float64(i) || r["template_revision"] != 1. || r["observation_domain"] != 7. ||
			r["exporter_id"] != testExporter || r["export_utc"] != "2026-01-01T00:00:10Z" || r["received_utc"] != "2026-01-01T00:00:10Z" ||
			r["sequence"] != 1. || !exporterID.MatchString(r["session_id"].(string)) || r["session_id"] != rows[0]["session_id"] {
			t.Fatal(r)
		}
	}
}

func revision(r map[string]any) any { return r["template_revision"] }

func TestTemplateRevisions(t *testing.T) {
	f := newFlowFeed(t)
	first := f.rows(octetTemplate(256), value(256, 1))
	session := first[0]["session_id"]
	if rows := f.rows(octetTemplate(256), value(256, 1)); len(rows) != 1 || revision(rows[0]) != 1. {
		t.Fatal("identical refresh", rows)
	}
	if rows := f.rows(otherTemplate(256), value(256, 1)); len(rows) != 2 || revision(rows[0]) != 2. || revision(rows[1]) != 2. {
		t.Fatal("replacement", rows)
	}
	f.rows(octetTemplate(299))    // keeps the stream
	f.rows(set(2, words(256, 0))) // withdrawal
	if rows := f.rows(otherTemplate(256), octetTemplate(300)); len(rows) != 2 || revision(rows[0]) != 3. {
		t.Fatal("reuse after withdrawal", rows)
	}
	// A late message with its own old layout has no known revision.
	f.send(1000, message(7, f.sequence-1, f.exported()-1, octetTemplate(256), value(256, 1)))
	if rows := f.take(); len(rows) != 0 || f.flows.withheld.Load() != 1 {
		t.Fatal("late layout", rows)
	}
	// Late data from before the current layout is withheld as well.
	f.now = f.now.Add(5 * time.Second)
	f.rows(octetTemplate(256))
	f.now = f.now.Add(5 * time.Second)
	f.rows(value(256, 1))
	if rows := f.raw(message(7, f.sequence-1, f.exported()-7, value(256, 1))); len(rows) != 0 || f.flows.withheld.Load() != 2 {
		t.Fatal("late data, older layout", rows)
	}
	if rows := f.raw(message(7, f.sequence-1, f.exported()-2, value(256, 1))); len(rows) != 1 || revision(rows[0]) != 4. || rows[0]["session_id"] != session {
		t.Fatal("late data, same layout", rows)
	}
	// Another port and a restart are other sessions.
	f.send(1001, message(7, f.sequence, f.exported(), octetTemplate(256)))
	if rows := f.take(); rows[0]["session_id"] == session || revision(rows[0]) != 1. {
		t.Fatal("other port", rows)
	}
	f.now = f.now.Add(time.Second)
	f.raw(message(7, 90000, f.exported(), octetTemplate(256)))
	f.now = f.now.Add(time.Second)
	if rows := f.raw(message(7, 1, f.exported(), octetTemplate(256))); rows[0]["session_id"] == session || revision(rows[0]) != 1. {
		t.Fatal("restart", rows)
	}
}

func TestRevisionMemoryIsBounded(t *testing.T) {
	f := newFlowFeed(t)
	first := f.rows(octetTemplate(256))[0]
	for id := 257; id <= 257+maxRevisions; id++ {
		f.rows(octetTemplate(uint16(id)))
		f.rows(octetTemplate(256)) // stays in use
	}
	rows := f.rows(value(256, 1))
	if len(rows) == 0 || rows[len(rows)-1]["session_id"] == first["session_id"] || revision(rows[len(rows)-1]) != 1. {
		t.Fatal(rows)
	}
	for _, st := range f.templates.streams {
		if len(st.revisions) > maxRevisions {
			t.Fatal(len(st.revisions))
		}
	}
}

// Options template 300: one scope field, then the sampling interval.
func samplingOptions(scope uint16, scopeValue, interval uint32) []byte {
	be := binary.BigEndian
	size, body := uint16(4), be.AppendUint32(nil, scopeValue)
	if scope == 145 {
		size, body = 2, body[2:]
	}
	return join(set(3, words(300, 2, 1, scope, size, 34, 4)), set(300, be.AppendUint32(body, interval)))
}

func TestScopedSampling(t *testing.T) {
	type values = map[string]any
	options := func(n float64) any { return values{"source": "options", "legacy_interval": n} }
	template, data := describe(256, []element{num(1, 4, 5), num(10, 4, 3), num(302, 4, 9)})
	flow := join(template, data)
	for name, tc := range map[string]struct {
		sets []byte
		want any
		cap  any
	}{
		"none":               {nil, nil, nil},
		"domain":             {samplingOptions(149, 7, 100), options(100), "supported"},
		"other domain":       {samplingOptions(149, 8, 100), nil, nil},
		"template":           {samplingOptions(145, 256, 100), options(100), "supported"},
		"other template":     {samplingOptions(145, 257, 100), nil, nil},
		"interface":          {samplingOptions(10, 3, 100), options(100), "supported"},
		"other interface":    {samplingOptions(10, 4, 100), nil, "supported"},
		"selector":           {samplingOptions(302, 9, 100), options(100), "supported"},
		"other selector":     {samplingOptions(302, 8, 100), nil, "supported"},
		"absent in record":   {samplingOptions(14, 1, 100), "unknown", "unknown"},
		"unrecognized scope": {samplingOptions(144, 1, 100), "unknown", "unknown"},
		"agreeing scopes":    {join(samplingOptions(149, 7, 100), samplingOptions(10, 3, 100)), "unknown", "unknown"},
		"selector beside value": {join(set(3, words(300, 3, 1, 149, 4, 34, 4, 302, 4)), set(300, words(0, 7, 0, 100, 0, 8))),
			nil, "supported"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFlowFeed(t)
			rows := f.rows(flow)
			if tc.sets != nil {
				rows = f.rows(tc.sets, flow)
			}
			if got := only(t, rows, "flow")["flow"].(values)["sampling"]; !reflect.DeepEqual(got, tc.want) {
				t.Errorf("flow: got %v, want %v", got, tc.want)
			}
			if tc.cap == nil {
				return
			}
			for _, r := range rows {
				if r["kind"] == "capabilities" && r["template_id"] == 256. {
					if got := r["capabilities"].(values)["fields"].(values)["sampling"]; got != tc.cap {
						t.Errorf("capability: got %v, want %v", got, tc.cap)
					}
					return
				}
			}
			t.Error("availability changed without a snapshot", rows)
		})
	}
}

func TestSamplingValidity(t *testing.T) {
	f := newFlowFeed(t)
	sampling := func(sets ...[]byte) any {
		t.Helper()
		var last map[string]any
		for _, r := range f.rows(sets...) {
			if r["kind"] == "flow" {
				last = r["flow"].(map[string]any)
			}
		}
		return last["sampling"]
	}
	template, _ := describe(256, []element{num(150, 4, 0)})
	started := func(ago int64) []byte {
		_, d := describe(256, []element{num(150, 4, uint64(f.now.Unix()-ago))})
		return d
	}
	f.rows(samplingOptions(149, 7, 100), template)
	f.now = f.now.Add(time.Minute)
	if sampling(started(10)) == "unknown" || sampling(started(61)) != "unknown" {
		t.Fatal("evidence must cover the start of the flow")
	}
	f.rows(samplingOptions(149, 7, 100)) // repeated, still valid from the start
	if sampling(started(10)) == "unknown" {
		t.Fatal("refresh")
	}
	f.rows(samplingOptions(149, 7, 200)) // changed
	if sampling(started(10)) != "unknown" || sampling(started(0)) == "unknown" {
		t.Fatal("change")
	}
	f.rows(octetTemplate(300))
	if sampling(started(0)) != "unknown" {
		t.Fatal("replaced options template")
	}
	// Direct evidence wins.
	f.rows(samplingOptions(149, 7, 100))
	direct, d := describe(257, []element{num(34, 4, 5)})
	if s := sampling(direct, d).(map[string]any); s["source"] != "record" || s["legacy_interval"] != 5. {
		t.Fatal(s)
	}
	for i := range uint32(maxSamplingScopes + 5) {
		f.rows(samplingOptions(10, i, 1))
	}
	st := f.templates.streams[streamKey{1000, 7}]
	if len(st.sampling.scopes) != maxSamplingScopes || sampling(started(0)) != "unknown" {
		t.Fatal("scope limit")
	}
	st.sampling.expire(f.now.Add(templateLifetime + time.Second))
	if len(st.sampling.scopes) != 0 || !st.sampling.overflow.IsZero() {
		t.Fatal("scope expiry")
	}
}

func TestObservationTimeLimits(t *testing.T) {
	f := newFlowFeed(t) // retention is one hour
	template, _ := describe(256, []element{num(151, 4, 0)})
	f.rows(template)
	for ago, want := range map[int64]int{0: 1, 3599: 1, 3601: 0, -299: 1, -301: 0} {
		_, d := describe(256, []element{num(151, 4, uint64(f.now.Unix()-ago))})
		if rows := f.rows(d); len(rows) != want {
			t.Errorf("%d seconds ago: %d rows", ago, len(rows))
		}
	}
	if f.flows.outdated.Load() != 2 {
		t.Fatal(f.flows.outdated.Load())
	}
}

// The mapping may not change what is counted, and default output has no trace of it.
func TestSummaryIsIndependent(t *testing.T) {
	r := rand.New(rand.NewSource(22))
	plain, detailed := newFeed(t), newFlowFeed(t)
	detailed.now = plain.now
	for i := range 3000 {
		p := randomFlows(r, uint32(i), uint32(plain.now.Unix()))
		if r.Intn(10) == 0 {
			p[16+r.Intn(len(p)-16)] ^= byte(1 + r.Intn(255))
		}
		if a, b := plain.send(1000, p), detailed.send(1000, p); a != b {
			t.Fatalf("%+v\n%+v", a, b)
		}
		detailed.take()
	}
	if b, _ := json.Marshal(plain.window); strings.Contains(string(b), "flow") {
		t.Fatal(string(b))
	}
}

// randomFlows builds valid messages from the elements we map, with odd sizes.
func randomFlows(r *rand.Rand, sequence, exported uint32) []byte {
	var sets [][]byte
	for range 1 + r.Intn(3) {
		id := uint16(256 + r.Intn(4))
		var fields []element
		for range 1 + r.Intn(12) {
			e := elements[r.Intn(len(elements))]
			b := make([]byte, e.width)
			if r.Intn(8) == 0 {
				b = make([]byte, 1+r.Intn(e.width))
			}
			switch {
			case e.id == 150 || e.id == 151:
				b = num(e.id, 4, uint64(exported)-uint64(r.Intn(100))).value
			case e.id == 152 || e.id == 153:
				b = num(e.id, 8, uint64(exported)*1000-uint64(r.Intn(100000))).value
			case r.Intn(3) > 0:
				r.Read(b)
			}
			fields = append(fields, element{e.id, b})
		}
		template, data := describe(id, fields)
		sets = append(sets, template, data)
	}
	if r.Intn(3) == 0 {
		scopes := []uint16{149, 145, 10, 302, 144}
		sets = append(sets, samplingOptions(scopes[r.Intn(len(scopes))], uint32(r.Intn(9)), uint32(r.Intn(3))))
	}
	return message(7, sequence, exported, sets...)
}

// TestWriteFlowRows writes synthetic rows for the checker in contracts/flow-v1.
func TestWriteFlowRows(t *testing.T) {
	path := os.Getenv("FLOWWATCH_FLOW_ROWS")
	if path == "" {
		t.Skip("set FLOWWATCH_FLOW_ROWS to an output file")
	}
	out, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	f, r, enc := newFlowFeed(t), rand.New(rand.NewSource(1)), json.NewEncoder(out)
	for i := range 5000 {
		if s := f.send(1000, randomFlows(r, uint32(i), f.exported())); s.Invalid > 0 {
			t.Fatal(s)
		}
		for _, row := range f.flows.queue {
			if err := enc.Encode(row); err != nil {
				t.Fatal(err)
			}
		}
		f.flows.queue = nil
	}
}

// BenchmarkFlowOutput compares the receive path with the option off, on with an
// absent sink, on with a sink that keeps up, and on with a full queue.
func BenchmarkFlowOutput(b *testing.B) {
	fields := []element{num(152, 8, 0), num(153, 8, 0), ip(8, "192.0.2.1"), ip(12, "198.51.100.2"),
		num(7, 2, 49152), num(11, 2, 443), num(4, 1, 6), num(10, 4, 1), num(14, 4, 2), num(1, 8, 900), num(2, 8, 3)}
	now := time.Now()
	fields[0], fields[1] = num(152, 8, uint64(now.UnixMilli()-2000)), num(153, 8, uint64(now.UnixMilli()-1000))
	template, data := describe(256, fields)
	const records = 20
	p := message(7, 1, uint32(now.Unix()), template, set(256, bytes.Repeat(data[4:], records)))
	for _, name := range []string{"off", "mapping", "full", "delivering"} {
		b.Run(name, func(b *testing.B) {
			c := collector{exporter: source.Addr()}
			s := &testSink{serve: func(_ int, conn net.Conn, _ *testSink) { confirm(conn) }}
			if name != "off" {
				c.flows = newFlowOutput(testExporter, time.Hour, s.dial)
			}
			if name == "delivering" {
				c.flows.start()
			}
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				c.receive(p, source, now)
				if name == "mapping" {
					c.flows.queue = c.flows.queue[:0]
				}
				for name == "delivering" && c.flows.full() {
					time.Sleep(50 * time.Microsecond)
				}
			}
			b.StopTimer()
			if name == "delivering" {
				c.flows.close()
			}
			b.ReportMetric(float64(b.N*records)/b.Elapsed().Seconds(), "records/s")
			if c.window.Records != uint64(b.N*records) {
				b.Fatal(c.window)
			}
		})
	}
}

// confirm answers rows without keeping them.
func confirm(conn net.Conn) {
	buf := make([]byte, 1<<16)
	for {
		n, err := conn.Read(buf)
		if err != nil {
			return
		}
		if _, err := conn.Write(bytes.Repeat([]byte{'\n'}, bytes.Count(buf[:n], []byte{'\n'}))); err != nil {
			return
		}
	}
}
