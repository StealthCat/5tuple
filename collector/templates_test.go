package main

import (
	"encoding/binary"
	"encoding/json"
	"math/rand"
	"net/netip"
	"os"
	"runtime"
	"strconv"
	"testing"
	"time"
)

var epoch = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

// message wraps sets in an IPFIX header with explicit restart evidence.
func message(domain, sequence, exported uint32, sets ...[]byte) []byte {
	b := words(10, 0)
	for _, v := range []uint32{exported, sequence, domain} {
		b = binary.BigEndian.AppendUint32(b, v)
	}
	for _, s := range sets {
		b = append(b, s...)
	}
	binary.BigEndian.PutUint16(b[2:], uint16(len(b)))
	return b
}

func set(id uint16, body []byte) []byte {
	return append(words(id, uint16(4+len(body))), body...)
}

// octetTemplate describes 4 bytes of octetDeltaCount, otherTemplate 4 bytes of
// an unrelated counter, so decoding with the wrong one changes the octets sum.
func octetTemplate(id uint16) []byte { return set(2, words(id, 1, 1, 4)) }
func otherTemplate(id uint16) []byte { return set(2, words(id, 1, 2, 4)) }
func value(id, v uint16) []byte      { return set(id, words(0, v)) }

type feed struct {
	*testing.T
	collector
	now time.Time
}

func newFeed(t *testing.T) *feed {
	return &feed{t, collector{exporter: source.Addr()}, epoch}
}

// send delivers one message and returns the counters it alone produced.
func (f *feed) send(port uint16, p []byte) summary {
	f.window = summary{}
	f.receive(p, netip.AddrPortFrom(source.Addr(), port), f.now)
	f.bounded()
	return f.window
}

func (f *feed) bounded() {
	f.Helper()
	if n := len(f.templates.streams); n > maxStreams {
		f.Fatalf("%d streams", n)
	}
	for _, st := range f.templates.streams {
		if n := len(st.templates); (n == 0 && st.resetAt.IsZero()) || n > maxTemplates {
			f.Fatalf("%d templates in a stream", n)
		}
	}
}

func (f *feed) decoded(s summary, octets uint64) {
	f.Helper()
	if s.Records != 1 || s.Octets != octets || s.Missing+s.Invalid != 0 {
		f.Fatalf("want one record of %d octets, got %+v", octets, s)
	}
}

func (f *feed) missing(s summary) {
	f.Helper()
	if s.Missing != 1 || s.Records+s.Options+s.Octets+s.Invalid != 0 {
		f.Fatalf("want undecoded data, got %+v", s)
	}
}

func TestPortRotationKeepsActiveStream(t *testing.T) {
	f := newFeed(t)
	f.send(1000, message(1, 0, 0, octetTemplate(256)))
	for port := uint16(2000); port < 2000+4*maxStreams; port++ {
		f.send(port, message(1, 0, 0, octetTemplate(256)))
		f.decoded(f.send(1000, message(1, 0, 0, value(256, 7))), 7)
	}
	f.missing(f.send(2000, message(1, 0, 0, value(256, 7))))
}

func TestTrafficWithoutTemplatesCannotEvict(t *testing.T) {
	f := newFeed(t)
	f.send(1000, message(1, 0, 0, octetTemplate(256)))
	for i := uint16(0); i < 4*maxStreams; i++ {
		f.missing(f.send(2000+i, message(uint32(i), 0, 0, value(256, 7))))
	}
	f.decoded(f.send(1000, message(1, 0, 0, value(256, 7))), 7)
}

func TestDomainAndTemplateLimits(t *testing.T) {
	f := newFeed(t)
	for d := uint32(0); d < 4*maxStreams; d++ {
		f.send(1000, message(d, 0, 0, octetTemplate(256)))
	}
	f.missing(f.send(1000, message(0, 0, 0, value(256, 7))))
	f.decoded(f.send(1000, message(4*maxStreams-1, 0, 0, value(256, 7))), 7)

	// One at a time, an ID in use survives. All at once, the last ones do.
	f = newFeed(t)
	f.send(1000, message(1, 0, 0, octetTemplate(256)))
	var all []byte
	for id := uint16(300); id < 300+4*maxTemplates; id++ {
		f.send(1000, message(1, 0, 0, octetTemplate(id)))
		f.decoded(f.send(1000, message(1, 0, 0, value(256, 7))), 7)
		all = append(all, octetTemplate(id)...)
	}
	f.missing(f.send(1000, message(1, 0, 0, value(300, 7))))
	f.send(1000, message(1, 0, 0, all))
	f.missing(f.send(1000, message(1, 0, 0, value(300, 7))))
	f.decoded(f.send(1000, message(1, 0, 0, value(299+4*maxTemplates, 7))), 7)
}

func TestTemplateReplacement(t *testing.T) {
	f := newFeed(t)
	f.send(1000, message(1, 0, 0, octetTemplate(256)))
	f.decoded(f.send(1000, message(1, 0, 0, value(256, 7))), 7)
	f.decoded(f.send(1000, message(1, 0, 0, otherTemplate(256), value(256, 7))), 0)
	f.decoded(f.send(1000, message(1, 0, 0, value(256, 7))), 0)
	// A definition we refuse still retires the one it replaces.
	f.send(1000, message(1, 0, 0, set(2, words(256, 0))))
	f.missing(f.send(1000, message(1, 0, 0, value(256, 7))))
}

func TestTemplateExpiry(t *testing.T) {
	f := newFeed(t)
	f.send(1000, message(1, 0, 0, octetTemplate(256), octetTemplate(257)))
	for f.now.Sub(epoch) < templateLifetime {
		f.now = f.now.Add(10 * time.Minute)
		f.decoded(f.send(1000, message(1, 0, 0, value(256, 7))), 7)
		f.send(1000, message(1, 0, 0, octetTemplate(257)))
	}
	f.now = f.now.Add(time.Second)
	f.missing(f.send(1000, message(1, 0, 0, value(256, 7))))
	f.decoded(f.send(1000, message(1, 0, 0, value(257, 7))), 7)
	f.templates.expire(f.now)
	if st := f.templates.streams[streamKey{1000, 1}]; st == nil || len(st.templates) != 1 {
		t.Fatal("expired template retained or live one dropped")
	}
	f.now = f.now.Add(streamIdle + time.Second)
	f.missing(f.send(1000, message(1, 0, 0, value(257, 7))))
	f.templates.expire(f.now)
	if len(f.templates.streams) != 0 {
		t.Fatal("idle stream retained")
	}
}

func TestExporterRestart(t *testing.T) {
	for name, tc := range map[string]struct {
		lastSeq, lastTime, seq, time uint32
		restart                      bool
	}{
		"restart":                     {90_000, 1000, 0, 1030, true},
		"same second":                 {90_000, 1000, 0, 1000, true},
		"clock slightly behind":       {90_000, 1000, 0, 995, true},
		"clock reset":                 {90_000, 1000, 0, 5, true},
		"few records before":          {40, 1000, 3, 1030, true},
		"few records and clock reset": {40, 1000, 0, 5, true},
		"from a high sequence":        {3_000_000_000, 1000, 0, 1030, true},
		"first 5000 records lost":     {90_000, 1000, 5000, 1030, true},
		"first message far above":     {90_000, 1000, 50_000, 1030, true},
		"above cutoff, same second":   {90_000, 1000, 5000, 1000, true},
		"slightly unordered counter":  {90_000, 1000, 89_990, 1001, false},
		"20 million records lost":     {90_000, 1000, 20_090_000, 1030, false},
		"counter wrapped":             {1<<32 - 5, 1000, 4, 1001, false},
		"constant sequence":           {0, 1000, 0, 1030, false},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFeed(t)
			f.send(1000, message(1, tc.lastSeq, tc.lastTime, octetTemplate(256), octetTemplate(257)))
			f.send(1000, message(2, tc.lastSeq, tc.lastTime, octetTemplate(256)))
			next := func(sets ...[]byte) summary {
				return f.send(1000, message(1, tc.seq, tc.time, sets...))
			}
			if tc.restart {
				// The ID is unknown until redefined, then uses only the new layout.
				f.missing(next(value(256, 7)))
				f.missing(next(value(256, 7)))
				if tc.time <= tc.lastTime && tc.lastTime-tc.time <= reorderSeconds {
					// Possibly a delayed message: its definition is not kept,
					// one from a newer message is.
					next(octetTemplate(256))
					f.missing(next(value(256, 7)))
					tc.time = tc.lastTime + 1
				}
				next(otherTemplate(256))
				f.decoded(next(value(256, 7)), 0)
				f.missing(next(value(257, 7)))
			} else {
				f.decoded(next(value(256, 7)), 7)
				// The newest message still defines the layout.
				next(otherTemplate(256))
				f.decoded(next(value(256, 7)), 0)
				f.decoded(next(value(257, 7)), 7)
			}
			// Another observation domain is unaffected.
			f.decoded(f.send(1000, message(2, tc.lastSeq, tc.lastTime, value(256, 7))), 7)
		})
	}
	t.Run("templates arrive first", func(t *testing.T) {
		f := newFeed(t)
		f.send(1000, message(1, 90_000, 1000, octetTemplate(256), octetTemplate(257)))
		f.send(1000, message(1, 0, 1001, otherTemplate(256)))
		f.decoded(f.send(1000, message(1, 0, 1001, value(256, 7))), 0)
		f.missing(f.send(1000, message(1, 1, 1001, value(257, 7))))
	})
}

// The first message to arrive after a restart can be well past zero, and can
// reuse an ID for another layout. Nothing may be decoded with the old one.
func TestRestartAboveCutoffWithChangedLayout(t *testing.T) {
	f := newFeed(t)
	octetsThenPort := set(2, words(256, 2, 1, 4, 10, 4))
	portThenOctets := set(2, words(256, 2, 10, 4, 1, 4))
	data := set(256, words(0, 3, 0, 40))
	f.send(1000, message(1, 90_000, 1000, octetsThenPort))
	f.send(1000, message(2, 90_000, 1000, octetsThenPort))
	f.decoded(f.send(1000, message(1, 90_000, 1000, data)), 3)

	for i := uint32(0); i < 5; i++ {
		f.missing(f.send(1000, message(1, reorderRecords+904+i, 1030+i, data)))
		f.decoded(f.send(1000, message(2, 90_001+i, 1030+i, data)), 3)
	}
	// A delayed announcement from the old process does not bring it back.
	f.send(1000, message(1, 90_001, 1001, octetsThenPort))
	f.missing(f.send(1000, message(1, 5010, 1036, data)))
	f.send(1000, message(1, 5011, 1037, portThenOctets))
	f.decoded(f.send(1000, message(1, 5011, 1037, data)), 40)
}

// A message far behind may be a delayed one or come from a restarted exporter
// with a slow clock. Either way the old layout goes and its own is not kept.
func TestAmbiguousMessageIsNotTrusted(t *testing.T) {
	for name, exported := range map[string]uint32{"older": 995, "same second": 1000} {
		t.Run("delayed, "+name, func(t *testing.T) {
			f := newFeed(t)
			f.send(1000, message(1, 90_000, 1000, otherTemplate(256)))
			f.send(1000, message(1, 85_000, exported, octetTemplate(256)))
			f.missing(f.send(1000, message(1, 90_001, 1001, value(256, 7))))
			// Repeats change nothing, also after a sweep.
			f.templates.expire(f.now)
			f.send(1000, message(1, 85_001, exported, octetTemplate(256)))
			f.missing(f.send(1000, message(1, 90_002, 1002, value(256, 7))))
			f.send(1000, message(1, 90_003, 1003, otherTemplate(256)))
			f.decoded(f.send(1000, message(1, 90_003, 1003, value(256, 7))), 0)
		})
		t.Run("restarted, "+name, func(t *testing.T) {
			f := newFeed(t)
			f.send(1000, message(1, 90_000, 1000, otherTemplate(256)))
			// Its own definition still describes data in the same datagram.
			f.decoded(f.send(1000, message(1, 0, exported, octetTemplate(256), value(256, 7))), 7)
			f.missing(f.send(1000, message(1, 1, exported, value(256, 7))))
			f.send(1000, message(1, 2, 1001, octetTemplate(256)))
			f.decoded(f.send(1000, message(1, 2, 1001, value(256, 7))), 7)
			// Nor does the old process get its layout back afterwards.
			f.send(1000, message(1, 90_001, 1000, otherTemplate(256)))
			f.decoded(f.send(1000, message(1, 3, 1002, value(256, 7))), 7)
		})
	}
	// A malformed message is no evidence at all.
	f := newFeed(t)
	f.send(1000, message(1, 90_000, 1000, octetTemplate(256)))
	if s := f.send(1000, message(1, 85_000, 995, set(2, words(258, 9, 1, 4)))); s.Invalid != 1 {
		t.Fatal(s)
	}
	f.decoded(f.send(1000, message(1, 90_001, 1001, value(256, 7))), 7)
}

// Widely separated counters in one stream look the same as restarts. That has
// to stay visible as missing templates.
func TestInterleavedCountersAreVisible(t *testing.T) {
	f := newFeed(t)
	f.send(1000, message(1, 90_000, 1000, octetTemplate(256)))
	f.missing(f.send(1000, message(1, 50_000, 1001, value(256, 7))))
	f.missing(f.send(1000, message(1, 90_001, 1002, value(256, 7))))
}

func TestOrdinarySequenceChangesKeepTemplates(t *testing.T) {
	f := newFeed(t)
	f.send(1000, message(1, 1<<32-2, 1000, octetTemplate(256)))
	for _, m := range [][2]uint32{
		{3, 1001},              // wraps
		{1<<32 - 1, 1000},      // reordered across the wrap
		{4, 1001},              // continues
		{2, 1001},              // reordered within a second
		{1 << 20, 1500},        // loss
		{1<<20 + 1, 1498},      // clock adjusted back
		{1<<20 + 1, 1498},      // duplicate
		{1<<20 + 2, 1<<32 - 1}, // clock far ahead
	} {
		f.decoded(f.send(1000, message(1, m[0], m[1], value(256, 7))), 7)
	}
}

func TestPartialAndMalformedMessages(t *testing.T) {
	f := newFeed(t)
	// Unknown sets do not hide the sets around them.
	s := f.send(1000, message(1, 0, 0, value(300, 9), octetTemplate(256), value(256, 7), value(301, 9)))
	if s.Missing != 1 || s.Records != 1 || s.Octets != 7 || s.Templates != 1 {
		t.Fatal(s)
	}
	// Trailing bytes shorter than a record are padding.
	f.decoded(f.send(1000, message(1, 0, 0, set(256, words(0, 7, 0)))), 7)
	// A message that fails later must not leave its earlier templates, nor
	// its restart evidence, behind.
	truncated := set(2, words(258, 9, 1, 4))
	for _, sequence := range []uint32{0, 1 << 31} {
		s = f.send(1000, message(1, sequence, 1, otherTemplate(256), octetTemplate(257), truncated))
		if s.Invalid != 1 || s.Templates != 0 {
			t.Fatal(s)
		}
	}
	f.missing(f.send(1000, message(1, 0, 0, value(257, 7))))
	f.decoded(f.send(1000, message(1, 0, 0, value(256, 7))), 7)
}

// zeroPadded is a template whose records are one byte on the wire but expand
// to n decoded fields.
func zeroPadded(id uint16, n int) []byte {
	w := []uint16{id, uint16(n), 4, 1}
	for i := 1; i < n; i++ {
		w = append(w, 4, 0)
	}
	return set(2, words(w...))
}

func TestRefusedTemplates(t *testing.T) {
	wide := []uint16{256, maxFields + 1}
	for i := 0; i <= maxFields; i++ {
		wide = append(wide, 1, 4)
	}
	for name, template := range map[string][]byte{
		"too many fields": set(2, words(wide...)),
		"zero padded":     zeroPadded(256, maxFields),
		"reserved ID":     octetTemplate(255),
	} {
		f := newFeed(t)
		f.send(1000, message(1, 0, 0, template))
		if len(f.templates.streams) != 0 {
			t.Fatal(name)
		}
	}
	f := newFeed(t)
	f.send(1000, message(1, 0, 0, zeroPadded(256, maxFields)))
	p := message(1, 0, 0, set(256, make([]byte, 60000)))
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	f.missing(f.send(1000, p))
	runtime.ReadMemStats(&after)
	if n := after.TotalAlloc - before.TotalAlloc; n > 1<<20 {
		t.Fatalf("one datagram allocated %d bytes", n)
	}
}

// TestStress fills every limit with maximum-size templates while one stream
// keeps working. FLOWWATCH_STRESS sets the number of datagrams.
func TestStress(t *testing.T) {
	n := 5000
	if v := os.Getenv("FLOWWATCH_STRESS"); v != "" {
		var err error
		if n, err = strconv.Atoi(v); err != nil || n < 1 {
			t.Fatal("FLOWWATCH_STRESS must be a positive integer")
		}
	}
	f := newFeed(t)
	rng := rand.New(rand.NewSource(1))
	f.send(1000, message(1, 0, 0, octetTemplate(256)))
	largest := set(256, make([]byte, 65000))
	var peak uint64
	for i := 0; i < n; i++ {
		f.now = f.now.Add(10 * time.Millisecond)
		if i%1000 == 0 {
			f.send(1000, message(1, 0, 0, octetTemplate(256)))
			f.templates.expire(f.now)
		}
		// 60 ports by 4 domains, eight 256-field templates per datagram.
		var sets [][]byte
		for j := 0; j < 8; j++ {
			w := []uint16{uint16(256 + rng.Intn(4*maxTemplates)), maxFields}
			for k := 0; k < maxFields; k++ {
				w = append(w, uint16(rng.Intn(400)), uint16(rng.Intn(2)))
			}
			sets = append(sets, set(2, words(w...)))
		}
		port, domain := uint16(2000+i/2000%60), uint32(rng.Intn(4))
		f.send(port, message(domain, uint32(i), uint32(i/100), sets...))
		if i%100 == 0 {
			// One-byte records with the most fields per byte we accept.
			f.send(port, message(domain, uint32(i), uint32(i/100), set(2, words(256, 2, 4, 1, 4, 0)), largest))
		}
		f.decoded(f.send(1000, message(1, 0, 0, value(256, 7))), 7)
		if i%(n/20+1) == 0 {
			var m runtime.MemStats
			runtime.GC()
			runtime.ReadMemStats(&m)
			peak = max(peak, m.HeapAlloc)
		}
	}
	t.Logf("%d datagrams, peak live heap %d KiB", n, peak>>10)
	if peak > 64<<20 {
		t.Fatal("template state exceeds its budget")
	}
}

// FuzzReceive replays a sequence of messages. Each is a length byte pair and a
// body, with framing repaired so that inputs reach the template logic.
func FuzzReceive(f *testing.F) {
	entry := func(ps ...[]byte) (b []byte) {
		for _, p := range ps {
			b = append(binary.BigEndian.AppendUint16(b, uint16(len(p))), p...)
		}
		return b
	}
	f.Add(entry(template, data4, template6, data6))
	f.Add(entry(message(1, 9, 9, octetTemplate(256)), message(1, 0, 10, value(256, 7)), message(1, 0, 10, otherTemplate(256), value(256, 7))))
	f.Add(entry(message(1, 0, 0, zeroPadded(256, 300)), message(1, 0, 0, set(256, make([]byte, 500)))))
	f.Add(entry(message(1, 0, 0, set(3, words(258, 2, 1, 149, 4, 34, 4))), message(1, 0, 0, set(258, words(0, 1, 0, 100)))))
	f.Add(entry(message(1, 0, 0, set(2, words(256, 1, 1, 0xffff))), message(1, 0, 0, set(256, []byte{255, 0, 9, 1}))))
	f.Add(entry(message(1, 0, 0, set(2, words(256, 0))), nil, words(10, 0)))
	f.Fuzz(func(t *testing.T, in []byte) {
		feed := newFeed(t)
		detailed := newFeed(t)
		detailed.flows = newFlowOutput(testExporter, 24*time.Hour, noSink)
		known := map[[2]uint32]bool{}
		for len(in) >= 2 {
			n := min(int(binary.BigEndian.Uint16(in)), len(in)-2)
			p := append([]byte(nil), in[2:2+n]...)
			in = in[2+n:]
			if n >= 4 {
				binary.BigEndian.PutUint16(p[2:], uint16(n))
			}
			feed.now = feed.now.Add(time.Minute)
			s := feed.send(1000, p)
			detailed.now = feed.now
			if other := detailed.send(1000, p); other != s {
				t.Fatalf("flow output changed the summary: %+v, %+v", s, other)
			}
			for _, r := range detailed.flows.queue[:min(len(detailed.flows.queue), 32)] {
				if r.Session == "" || r.Revision == 0 || (r.Flow == nil) == (r.Capabilities == nil) {
					t.Fatalf("incomplete row: %+v", r)
				}
				if _, err := json.Marshal(r); err != nil {
					t.Fatal(err)
				}
			}
			detailed.flows.queue = nil
			if s.Datagrams != 1 || s.Invalid+s.Missing > 1 {
				t.Fatalf("%+v", s)
			}
			if s.Invalid == 1 && s != (summary{Datagrams: 1, Invalid: 1}) {
				t.Fatalf("malformed message was counted: %+v", s)
			}
			if !framed(p) {
				continue
			}
			// No records may come from IDs never defined in this domain.
			domain, defined := binary.BigEndian.Uint32(p[12:]), s.Templates > 0
			for q := p[16:]; len(q) > 0; q = q[binary.BigEndian.Uint16(q[2:]):] {
				if id := binary.BigEndian.Uint16(q); id >= 256 {
					defined = defined || known[[2]uint32{domain, uint32(id)}]
				}
			}
			if !defined && s.Records+s.Options > 0 {
				t.Fatalf("decoded without a template: %+v", s)
			}
			if st := feed.templates.streams[streamKey{1000, domain}]; st != nil {
				for id := range st.templates {
					known[[2]uint32{domain, uint32(id)}] = true
				}
			}
		}
	})
}

func TestDelayedTemplateCannotReplaceNewerLayout(t *testing.T) {
	for _, seq := range []uint32{9, 10} {
		f := newFeed(t)
		f.send(1000, message(1, 10, 1000, octetTemplate(256)))
		// The delayed definition applies within its own datagram only.
		f.decoded(f.send(1000, message(1, seq, 999, otherTemplate(256), value(256, 7))), 0)
		f.decoded(f.send(1000, message(1, 11, 1001, value(256, 7))), 7)
	}
}

func TestDelayedTemplateAfterRestart(t *testing.T) {
	f := newFeed(t)
	f.send(1000, message(1, 500, 100, octetTemplate(256)))
	f.missing(f.send(1000, message(1, 0, 120, value(256, 7))))
	f.templates.expire(f.now)
	// A delayed announcement from before the reset cannot repopulate this stream.
	f.send(1000, message(1, 501, 101, octetTemplate(256)))
	f.missing(f.send(1000, message(1, 1, 121, value(256, 7))))
	f.decoded(f.send(1000, message(1, 2, 122, otherTemplate(256), value(256, 7))), 0)
	f.send(1000, message(1, 502, 102, octetTemplate(256)))
	f.decoded(f.send(1000, message(1, 3, 123, value(256, 7))), 0)
}
