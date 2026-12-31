package main

import (
	"bytes"
	"net/netip"
	"runtime"
	"testing"
	"time"
)

func wideTemplate(id uint16) []byte {
	fields := bytes.Repeat(words(4, 1), maxFields)
	return packet(2, append(words(id, maxFields), fields...))
}

func TestTemplateStress(t *testing.T) {
	c := collector{exporter: source.Addr()}
	now := time.Unix(100, 0)
	var from netip.AddrPort
	var domainID uint32
	// Churn every level past capacity, then retain the maximum number of
	// maximum-width layouts at once. No wall-clock sleeps or live traffic.
	for port := 0; port < 2*maxPorts; port++ {
		from = netip.AddrPortFrom(source.Addr(), source.Port()+uint16(port))
		for domainID = 0; domainID < 2*maxDomains; domainID++ {
			for i := 0; i < 2*maxTemplates; i++ {
				now = now.Add(time.Millisecond)
				c.receive(message(domainID, 0, 1, wideTemplate(uint16(256+i))), from, now)
			}
		}
	}
	const total = maxPorts * maxDomains * maxTemplates
	if c.window.Templates != 8*total || c.window.Invalid != 0 || len(c.sessions) != maxPorts {
		t.Fatal(c.window)
	}
	for _, s := range c.sessions {
		if len(s.value) != maxDomains {
			t.Fatalf("domains %d", len(s.value))
		}
		for _, d := range s.value {
			if len(d.value.templates) != maxTemplates {
				t.Fatalf("templates %d", len(d.value.templates))
			}
			for id, e := range d.value.templates {
				if id < 256+maxTemplates || len(e.value.fields) != maxFields {
					t.Fatal("wrong retained layout", id)
				}
			}
		}
	}
	runtime.GC()
	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)
	t.Logf("%d templates, %d fields each, heap in use %d bytes, heap allocated %d bytes, runtime Sys %d bytes", total, maxFields, mem.HeapInuse, mem.HeapAlloc, mem.Sys)

	// An evicted domain and template both miss. The newest layout still
	// works, and reannouncing the evicted template restores decoding.
	data := packet(256, make([]byte, maxFields))
	last := packet(256+2*maxTemplates-1, make([]byte, maxFields))
	c.receive(message(0, 0, 2, last), from, now)
	c.receive(message(domainID-1, 0, 2, data, last), from, now)
	c.receive(message(domainID-1, 1, 3, wideTemplate(256), data), from, now)
	if c.window.Missing != 2 || c.window.Records != 2 || c.window.Invalid != 0 {
		t.Fatal(c.window)
	}
	c.expire(now.Add(lifetime))
	if len(c.sessions) != 0 {
		t.Fatal("cache did not drain")
	}
	c.receive(message(1, 0, 4, data4, template, data4), source, now.Add(lifetime))
	if c.window.Missing != 3 || c.window.Records != 3 || c.window.Octets != 999 {
		t.Fatal(c.window)
	}
}

func FuzzReceive(f *testing.F) {
	for _, p := range [][]byte{
		template, data4, template6, data6, wideTemplate(256),
		packet(3, words(258, 2, 1, 149, 4, 34, 4)),
		packet(2, words(256, 1, 8, 0)), packet(2, words(256, 65535)),
		message(1, 1, 1, template, data4, data6),
		message(1, 0, 0, packet(2, words(256, 1, 1, 0xffff)), packet(256, []byte{255})),
	} {
		f.Add(p)
	}
	f.Fuzz(func(t *testing.T, p []byte) {
		c := collector{exporter: source.Addr()}
		now := time.Unix(100, 0)
		c.receive(p, source, now)
		if c.window.Invalid != 0 && (len(c.sessions) != 0 || c.window.Records != 0 || c.window.Templates != 0) {
			t.Fatal("invalid message committed state")
		}
		// Exercise inner decoders even if mutation broke the outer frame.
		if len(p) > 0 && len(p) <= 65535-20 {
			c.receive(packet(2, p), source, now)
			c.receive(packet(3, p), source, now)
			c.receive(template, source, now)
			c.receive(packet(256, p), source, now)
		}
		c.expire(now.Add(lifetime))
		c.window = summary{}
		c.receive(data4, source, now.Add(lifetime))
		if c.window != (summary{Datagrams: 1, Missing: 1}) {
			t.Fatal(c.window)
		}
	})
}
