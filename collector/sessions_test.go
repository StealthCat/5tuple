package main

import (
	"bytes"
	"encoding/binary"
	"net/netip"
	"testing"
	"time"
)

// Assemble framed sets without modifying the shared fixtures in main_test.
func message(domain, seq, exported uint32, sets ...[]byte) []byte {
	p := make([]byte, 16)
	for _, set := range sets {
		p = append(p, set[16:]...)
	}
	be := binary.BigEndian
	be.PutUint16(p, 10)
	be.PutUint16(p[2:], uint16(len(p)))
	be.PutUint32(p[4:], exported)
	be.PutUint32(p[8:], seq)
	be.PutUint32(p[12:], domain)
	return p
}

func TestPortRotation(t *testing.T) {
	c := collector{exporter: source.Addr()}
	now := time.Unix(100, 0)
	port := func(i int) netip.AddrPort { return netip.AddrPortFrom(source.Addr(), source.Port()+uint16(i)) }
	for i := 0; i < maxPorts; i++ {
		c.receive(template, port(i), now)
		now = now.Add(time.Second)
	}
	c.receive(data4, port(0), now)
	c.receive(data4, port(maxPorts), now)
	c.receive(template, port(maxPorts), now)
	for i := 0; i <= maxPorts; i++ {
		c.receive(data4, port(i), now)
	}
	if _, ok := c.sessions[port(1).Port()]; ok || len(c.sessions) != maxPorts || c.window.Records != maxPorts+1 || c.window.Missing != 2 {
		t.Fatalf("ports %d, window %+v", len(c.sessions), c.window)
	}
}

func TestTemplateLifetime(t *testing.T) {
	c := collector{exporter: source.Addr()}
	now := time.Unix(100, 0)
	c.receive(template, source, now)
	c.receive(template6, source, now)
	c.receive(template6, source, now.Add(lifetime/2))
	c.receive(data4, source, now.Add(lifetime-time.Second))
	// Data traffic does not refresh a template. Expire even between sweeps.
	c.receive(message(1, 0, 0, data4, data6), source, now.Add(lifetime))
	c.expire(now.Add(lifetime))
	if got := len(c.sessions[source.Port()].value[1].value.templates); got != 1 || c.window.Missing != 1 || c.window.Records != 2 || c.window.IPv6 != 1 {
		t.Fatalf("templates %d, window %+v", got, c.window)
	}
	c.expire(now.Add(2 * lifetime))
	if len(c.sessions) != 0 {
		t.Fatal("idle port retained")
	}
	c.receive(data6, source, now.Add(2*lifetime))
	if c.window.Missing != 2 || len(c.sessions) != 0 {
		t.Fatal(c.window)
	}
}

func TestRestartAndSequenceWrap(t *testing.T) {
	for _, tc := range []struct {
		name                string
		prev, seq, exported uint32
		reset               bool
	}{
		{"restart", 1200, 0, 101, true},
		{"clock regression", 1200, 1201, 99, true},
		{"equal", 1200, 1200, 100, false},
		{"loss", 1200, 1234, 101, false},
		{"wrap", 0xffffffff, 0, 101, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := collector{exporter: source.Addr()}
			now := time.Unix(100, 0)
			c.receive(message(1, tc.prev, 100, template), source, now)
			c.receive(message(2, 5, 100, template6), source, now)
			c.receive(message(1, tc.seq, tc.exported, data4), source, now)
			c.receive(message(2, 6, 101, data6), source, now)
			if tc.reset {
				if c.window.Missing != 1 || c.window.IPv4 != 0 {
					t.Fatal(c.window)
				}
				c.receive(message(1, tc.seq+1, 102, template, data4), source, now)
			}
			if c.window.Records != 2 || c.window.IPv4 != 1 || c.window.IPv6 != 1 || c.window.Invalid != 0 {
				t.Fatal(c.window)
			}
		})
	}
}

func TestDelayedTemplateAfterRestart(t *testing.T) {
	c := collector{exporter: source.Addr()}
	now := time.Unix(100, 0)
	c.receive(message(1, 500, 100, template), source, now)
	c.receive(message(1, 0, 120, data4), source, now)
	c.expire(now)
	c.receive(message(1, 501, 101, template), source, now)
	c.receive(message(1, 1, 121, data4), source, now)
	c.receive(message(1, 2, 122, template, data4), source, now)
	if c.window.Missing != 2 || c.window.Records != 1 || c.window.Templates != 2 {
		t.Fatal(c.window)
	}
}

func TestWireOrderAndReplacement(t *testing.T) {
	c := collector{exporter: source.Addr()}
	now := time.Unix(100, 0)
	// A later template cannot retroactively decode earlier sets. Multiple
	// unknown sets count as one missing-template message, even alongside data.
	c.receive(message(1, 0, 10, data4, data4, template, data4), source, now)
	c.receive(message(1, 1, 10, packet(2, words(256, 1, 27, 16)), packet(256, data6[20:])), source, now)
	c.receive(message(1, 2, 10, packet(3, words(256, 2, 1, 149, 4, 34, 4)), packet(256, words(0, 1, 0, 100))), source, now)
	want := summary{Datagrams: 3, Templates: 3, Missing: 1, Records: 2, IPv4: 1, IPv6: 1, VLAN: 1, Interfaces: 1, Octets: 999, Options: 1, Sampling: 1}
	if c.window != want {
		t.Fatalf("got %+v want %+v", c.window, want)
	}
}

func TestPartialSets(t *testing.T) {
	now := time.Unix(100, 0)
	for name, bad := range map[string][]byte{
		"short template":   packet(2, words(257, 2, 8, 4)),
		"short enterprise": packet(2, words(257, 1, 0x8008, 4)),
		"empty field":      packet(2, words(257, 1, 8, 0)),
		"reserved ID":      packet(2, words(10, 1, 8, 4)),
		"bad scopes":       packet(3, words(257, 1, 2, 149, 4)),
		"zero scopes":      packet(3, words(257, 1, 0, 149, 4)),
		"oversize":         packet(2, append(words(257, maxFields+1), bytes.Repeat(words(8, 4), maxFields+1)...)),
		"short data":       packet(256, words(1, 2)),
		"trailing data":    packet(256, append(bytes.Clone(data4[20:]), 1)),
	} {
		t.Run(name, func(t *testing.T) {
			c := collector{exporter: source.Addr()}
			c.receive(message(1, 0, 1, template, data4, bad), source, now)
			c.receive(data4, source, now)
			if c.window != (summary{Datagrams: 2, Invalid: 1, Missing: 1}) || len(c.sessions) != 0 {
				t.Fatal(c.window)
			}
		})
	}
}

func TestVariableAndPaddedRecords(t *testing.T) {
	c := collector{exporter: source.Addr()}
	now := time.Unix(100, 0)
	c.receive(packet(2, words(256, 2, 1, 0xffff, 8, 4)), source, now)
	for _, b := range [][]byte{{5, 1, 2, 3, 4}, {255, 0, 10, 1, 2}, {1, 2, 3, 4, 5}} {
		c.receive(packet(256, b), source, now)
	}
	c.receive(packet(2, words(256, 0)), source, now) // UDP withdrawal is ignored
	c.receive(packet(256, []byte{1, 42, 192, 0, 2, 1, 0, 0}), source, now)
	if c.window != (summary{Datagrams: 6, Templates: 1, Invalid: 3, Records: 1, Octets: 42, IPv4: 1}) {
		t.Fatal(c.window)
	}
}
