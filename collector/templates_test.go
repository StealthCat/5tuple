package main

import (
	"bytes"
	"encoding/binary"
	"math/rand"
	"net"
	"net/netip"
	"os"
	"runtime"
	"slices"
	"testing"
	"time"
)

// message10 frames sets with a chosen export time, sequence and domain.
func message10(exported, sequence, domain uint32, sets ...[]byte) []byte {
	body := slices.Concat(sets...)
	b := words(10, uint16(16+len(body)))
	b = binary.BigEndian.AppendUint32(b, exported)
	b = binary.BigEndian.AppendUint32(b, sequence)
	b = binary.BigEndian.AppendUint32(b, domain)
	return append(b, body...)
}

func set(id uint16, data []byte) []byte {
	return append(words(id, uint16(4+len(data))), data...)
}

func port(p uint16) netip.AddrPort { return netip.AddrPortFrom(source.Addr(), p) }

var (
	octets4 = set(2, words(256, 1, 1, 4))        // octetDeltaCount, 4 bytes
	octets8 = set(2, words(256, 2, 10, 4, 1, 4)) // interface, then octets
	value8  = set(256, words(0, 5, 0, 7))        // two records or one
	short   = set(256, words(0, 5, 0))           // one record and a partial one
	badSet  = set(2, words(300, 9, 1, 4))        // claims nine fields, has one
	epoch   = time.Unix(1_800_000_000, 0)
)

func newCollector() *collector { return &collector{exporter: source.Addr()} }

func (c *collector) take() summary {
	s := c.window
	c.window = summary{}
	return s
}

func expect(t *testing.T, c *collector, want summary) {
	t.Helper()
	if got := c.take(); got != want {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}
}

func TestSessionReuse(t *testing.T) {
	c := newCollector()
	c.receive(message10(1, 0, 1, octets4), source, epoch)
	for i := range 20 {
		c.receive(message10(2, uint32(i), 1, value8), source, epoch.Add(time.Duration(i)*time.Minute))
	}
	expect(t, c, summary{Datagrams: 21, Templates: 1, Records: 40, Octets: 240})
}

func TestTemplateReplacement(t *testing.T) {
	c := newCollector()
	c.receive(message10(1, 0, 1, octets4, value8), source, epoch)
	expect(t, c, summary{Datagrams: 1, Templates: 1, Records: 2, Octets: 12})
	c.receive(message10(1, 2, 1, octets8, value8), source, epoch)
	expect(t, c, summary{Datagrams: 1, Templates: 1, Records: 1, Interfaces: 1, Octets: 7})

	// A definition without fields retires the ID instead of keeping the old one.
	c.receive(message10(1, 3, 1, set(2, words(256, 0)), value8), source, epoch)
	expect(t, c, summary{Datagrams: 1, Templates: 1, Missing: 1})
}

func TestTemplateExpiry(t *testing.T) {
	c := newCollector()
	c.receive(message10(1, 0, 1, octets4), source, epoch)
	// Data alone does not extend a definition, a refresh does.
	c.receive(message10(1, 0, 1, value8), source, epoch.Add(templateLifetime))
	expect(t, c, summary{Datagrams: 2, Templates: 1, Records: 2, Octets: 12})
	c.receive(message10(1, 2, 1, value8), source, epoch.Add(templateLifetime+time.Second))
	expect(t, c, summary{Datagrams: 1, Missing: 1})

	c.receive(message10(1, 2, 1, octets4), source, epoch.Add(time.Hour))
	c.receive(message10(1, 2, 1, octets4), source, epoch.Add(time.Hour+20*time.Minute))
	c.receive(message10(1, 2, 1, value8), source, epoch.Add(time.Hour+40*time.Minute))
	expect(t, c, summary{Datagrams: 3, Templates: 2, Records: 2, Octets: 12})

	// Any later datagram retires state left by streams that went quiet.
	c.receive(message10(1, 0, 9, value8), source, epoch.Add(3*time.Hour))
	if n := len(c.store.streams); n != 0 {
		t.Fatalf("%d stale streams", n)
	}
}

func TestPartialAndInvalidMessages(t *testing.T) {
	c := newCollector()
	// Whole records count, trailing bytes do not become another record.
	c.receive(message10(1, 0, 1, octets4, short), source, epoch)
	expect(t, c, summary{Datagrams: 1, Templates: 1, Records: 1, Octets: 5})
	// Decodable sets survive an unknown one in the same message.
	c.receive(message10(1, 1, 1, set(999, words(1, 2)), value8), source, epoch)
	expect(t, c, summary{Datagrams: 1, Missing: 1, Records: 2, Octets: 12})
	// A message that fails part way changes nothing, new ID or old.
	c.receive(message10(1, 3, 1, octets8, set(2, words(400, 1, 1, 4)), badSet), source, epoch)
	c.receive(message10(1, 3, 1, value8), source, epoch)
	c.receive(message10(1, 5, 1, set(400, words(0, 1))), source, epoch)
	expect(t, c, summary{Datagrams: 3, Invalid: 1, Missing: 1, Records: 2, Octets: 12})
}

func TestExporterRestart(t *testing.T) {
	for name, tc := range map[string]struct {
		lastTime, lastSeq, time, seq uint32
		restart                      bool
	}{
		"restart":                {100, 9000, 130, 0, true},
		"restart, few records":   {100, 40, 130, 3, true},
		"restart, same second":   {100, 9000, 100, 0, true},
		"restart, clock reset":   {1_800_000_000, 40, 12, 0, true},
		"restart, high sequence": {100, 1 << 31, 130, 0, true},
		"next message":           {100, 40, 130, 41, false},
		"lost messages":          {100, 40, 130, 900_000, false},
		"constant sequence":      {100, 0, 130, 0, false},
		"reordered":              {100, 40, 99, 20, false},
		"reordered, same second": {100, 40, 100, 20, false},
		"counter wrapped":        {100, ^uint32(0) - 5, 130, 4, false},
		"not a fresh counter":    {100, 90_000, 130, 50_000, false},
	} {
		t.Run(name, func(t *testing.T) {
			c := newCollector()
			c.receive(message10(tc.lastTime, tc.lastSeq, 1, octets4), source, epoch)
			c.receive(message10(tc.lastTime, tc.lastSeq, 2, octets4), source, epoch)
			c.take()
			c.receive(message10(tc.time, tc.seq, 1, value8), source, epoch)
			if tc.restart {
				expect(t, c, summary{Datagrams: 1, Missing: 1})
				// Still unknown until the exporter describes it again.
				c.receive(message10(tc.time, tc.seq, 1, value8), source, epoch)
				expect(t, c, summary{Datagrams: 1, Missing: 1})
				c.receive(message10(tc.time+1, tc.seq, 1, octets8, value8), source, epoch)
				expect(t, c, summary{Datagrams: 1, Templates: 1, Records: 1, Interfaces: 1, Octets: 7})
			} else {
				expect(t, c, summary{Datagrams: 1, Records: 2, Octets: 12})
			}
			// The other domain has its own sequence and keeps its templates.
			c.receive(message10(tc.lastTime, tc.lastSeq, 2, value8), source, epoch)
			expect(t, c, summary{Datagrams: 1, Records: 2, Octets: 12})
		})
	}
}

func TestPortRotationKeepsActiveStream(t *testing.T) {
	c := newCollector()
	c.receive(message10(1, 0, 1, octets4), source, epoch)
	for i := range uint16(1000) {
		c.receive(message10(1, 0, 1, octets4), port(1000+i), epoch)
		if i%(maxStreams/2) == 0 {
			c.receive(message10(1, 0, 1, value8), source, epoch)
		}
	}
	c.take()
	c.receive(message10(1, 0, 1, value8), source, epoch)
	expect(t, c, summary{Datagrams: 1, Records: 2, Octets: 12})
	if n := len(c.store.streams); n != maxStreams {
		t.Fatalf("%d streams", n)
	}
}

func TestUnknownDataTakesNoSpace(t *testing.T) {
	c := newCollector()
	c.receive(message10(1, 0, 1, octets4), source, epoch)
	for i := range uint32(10_000) {
		c.receive(message10(1, 0, 2+i, value8), port(uint16(i)), epoch)
	}
	if n := len(c.store.streams); n != 1 {
		t.Fatalf("%d streams", n)
	}
	c.take()
	c.receive(message10(1, 0, 1, value8), source, epoch)
	expect(t, c, summary{Datagrams: 1, Records: 2, Octets: 12})
}

func TestTemplateLimitKeepsUsedTemplate(t *testing.T) {
	c := newCollector()
	c.receive(message10(1, 0, 1, octets4), source, epoch)
	c.receive(message10(1, 0, 2, octets4), source, epoch)
	for id := uint16(1000); id < 3000; id++ {
		c.receive(message10(1, 0, 1, set(2, words(id, 1, 1, 4)), value8), source, epoch)
	}
	if got := c.take(); got.Missing != 0 || got.Records != 4000 {
		t.Fatalf("%+v", got)
	}
	if n := len(c.store.streams[streamKey{source.Port(), 1}].templates); n != maxTemplates {
		t.Fatalf("%d templates", n)
	}
	// The flood stayed inside its own domain.
	c.receive(message10(1, 0, 2, value8), source, epoch)
	expect(t, c, summary{Datagrams: 1, Records: 2, Octets: 12})
}

// expansion returns a template with zero-length fields around one byte, and
// data that would decode to records times fields entries.
func expansion(fields int) (template, data []byte) {
	w := words(256, uint16(fields), 4, 1)
	for range fields - 1 {
		w = append(w, words(210, 0)...)
	}
	return message10(1, 0, 1, set(2, w)), message10(1, 0, 1, set(256, make([]byte, 60_000)))
}

func TestRefusedTemplates(t *testing.T) {
	wide := words(256, maxTemplateFields+1)
	for range maxTemplateFields + 1 {
		wide = append(wide, words(1, 4)...)
	}
	expanding, _ := expansion(500)
	for name, p := range map[string][]byte{
		"too many fields": message10(1, 0, 1, set(2, wide)),
		"only empty data": message10(1, 0, 1, set(2, words(256, 1, 210, 0))),
		"expanding":       expanding,
	} {
		c := newCollector()
		c.receive(message10(1, 0, 1, octets4), source, epoch)
		c.receive(p, source, epoch)
		c.receive(message10(1, 0, 1, value8), source, epoch)
		if got := c.take(); got != (summary{Datagrams: 3, Templates: 2, Missing: 1}) {
			t.Fatalf("%s: %+v", name, got)
		}
	}
}

func bounded(t testing.TB, c *collector) {
	t.Helper()
	if len(c.store.streams) > maxStreams {
		t.Fatalf("%d streams", len(c.store.streams))
	}
	for _, st := range c.store.streams {
		if len(st.templates) == 0 || len(st.templates) > maxTemplates {
			t.Fatalf("%d templates", len(st.templates))
		}
	}
}

// flood returns hostile but well-formed datagrams: maximum-size templates in
// every stream, expansion attempts, unknown data and corrupted copies.
func flood(r *rand.Rand) []byte {
	switch r.Intn(8) {
	case 0:
		a, _ := expansion(15_000)
		return a
	case 1:
		_, b := expansion(2)
		return b
	default:
		var sets []byte
		for range 1 + r.Intn(30) {
			w := words(uint16(256+r.Intn(1000)), maxTemplateFields)
			for range maxTemplateFields {
				w = append(w, words(uint16(1+r.Intn(400)), 1)...)
			}
			sets = append(sets, set(2, w)...)
		}
		p := message10(r.Uint32(), r.Uint32(), uint32(r.Intn(8)), sets)
		if r.Intn(4) == 0 {
			p[16+r.Intn(len(p)-16)] ^= 0xff
		}
		return p
	}
}

// full returns datagrams that fill one stream with the largest templates.
func full() (ps [][]byte) {
	for id := uint16(256); id < 256+maxTemplates; id++ {
		w := words(id, maxTemplateFields)
		for range maxTemplateFields {
			w = append(w, words(1, 1)...)
		}
		ps = append(ps, message10(1, 0, 1, set(2, w)))
	}
	return ps
}

func TestStress(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	c := newCollector()
	now := epoch
	for i := range uint16(maxStreams) {
		for _, p := range full() {
			c.receive(p, port(i), now)
		}
	}
	report(t, c, maxStreams*maxTemplates)
	for i := range 6000 {
		now = now.Add(20 * time.Millisecond)
		c.receive(flood(r), port(uint16(r.Intn(40))), now)
		if i%200 == 0 {
			bounded(t, c)
		}
	}
	bounded(t, c)
	report(t, c, 1)
	// Ordinary traffic works straight after.
	c.take()
	c.receive(message10(1, 0, 77, octets4, value8), source, now)
	expect(t, c, summary{Datagrams: 1, Templates: 1, Records: 2, Octets: 12})
}

func report(t *testing.T, c *collector, atLeast int) {
	t.Helper()
	total := 0
	for _, st := range c.store.streams {
		total += len(st.templates)
	}
	var m runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&m)
	runtime.KeepAlive(c)
	t.Logf("%d streams, %d templates, %d MiB live heap, %d MiB from OS", len(c.store.streams), total, m.HeapAlloc>>20, m.Sys>>20)
	if total < atLeast || m.HeapAlloc > 96<<20 {
		t.Fatal("outside limits")
	}
}

// Input is a series of datagrams, each with a length, a port and a delay.
func FuzzReceive(f *testing.F) {
	pack := func(ps ...[]byte) (b []byte) {
		for i, p := range ps {
			b = append(binary.BigEndian.AppendUint16(b, uint16(len(p))), byte(i%2), 1)
			b = append(b, p...)
		}
		return
	}
	expanding, data := expansion(500)
	f.Add(pack(template, data4, template6, data6))
	f.Add(pack(message10(9, 9000, 1, octets4), message10(10, 0, 1, value8), message10(11, 0, 1, octets8, value8)))
	f.Add(pack(message10(1, 0, 1, octets4, badSet), message10(1, 0, 1, short)))
	f.Add(pack(packet(3, words(258, 2, 1, 149, 4, 34, 4)), packet(258, words(0, 1, 0, 100))))
	f.Add(pack(message10(1, 0, 1, set(2, words(256, 2, 82, 0xffff, 1, 4))), message10(1, 0, 1, set(256, []byte{2, 'a', 'b', 0, 0, 0, 1}))))
	f.Add(pack(expanding, data[:200]))
	f.Fuzz(func(t *testing.T, b []byte) {
		c := newCollector()
		now := epoch
		for len(b) >= 4 {
			n := min(int(binary.BigEndian.Uint16(b)), len(b)-4)
			now = now.Add(time.Duration(b[3]) * time.Minute)
			p := b[4 : 4+n]
			before := bytes.Clone(p)
			c.receive(p, port(uint16(b[2])), now)
			if !bytes.Equal(before, p) {
				t.Fatal("datagram modified")
			}
			b = b[4+n:]
		}
		bounded(t, c)
		if s := c.window; s.Invalid+s.Missing > s.Datagrams || s.IPv4 > s.Records || s.IPv6 > s.Records {
			t.Fatalf("%+v", s)
		}
	})
}

// TestSend floods a running collector, then checks nothing itself: read the
// collector's summaries. It is skipped unless FLOWWATCH_TEST_TARGET is set.
func TestSend(t *testing.T) {
	target, err := netip.ParseAddrPort(os.Getenv("FLOWWATCH_TEST_TARGET"))
	if err != nil || !target.Addr().IsLoopback() {
		t.Skip("set FLOWWATCH_TEST_TARGET to a loopback address and port")
	}
	dial := func() *net.UDPConn {
		conn, err := net.DialUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 2)}, net.UDPAddrFromAddrPort(target))
		if err != nil {
			t.Fatal(err)
		}
		return conn
	}
	send := func(conn *net.UDPConn, p []byte) {
		if _, err := conn.Write(p); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Millisecond)
	}
	r := rand.New(rand.NewSource(1))
	var conns []*net.UDPConn
	for range 40 {
		conn := dial()
		defer conn.Close()
		conns = append(conns, conn)
	}
	for range maxStreams {
		conn := dial()
		defer conn.Close()
		for _, p := range full() {
			send(conn, p)
		}
	}
	a, b := expansion(15_000)
	send(conns[0], a)
	send(conns[0], b)
	for range 10_000 {
		send(conns[r.Intn(len(conns))], flood(r))
	}
	time.Sleep(3 * time.Second) // let the collector finish a window
	good := dial()
	defer good.Close()
	send(good, message10(1, 0, 77, octets4))
	for i := range uint32(100) {
		send(good, message10(1, 2*i, 77, value8))
	}
}
