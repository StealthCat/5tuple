package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"net"
	"net/netip"
	"strings"
	"testing"
	"time"
)

func words(v ...uint16) []byte {
	var b []byte
	for _, x := range v {
		b = binary.BigEndian.AppendUint16(b, x)
	}
	return b
}
func packet(id uint16, data []byte) []byte {
	return append(words(10, uint16(20+len(data)), 0, 0, 0, 0, 0, 1, id, uint16(4+len(data))), data...)
}

var source = netip.MustParseAddrPort("127.0.0.1:40000")
var template = packet(2, words(256, 5, 8, 4, 12, 4, 58, 2, 10, 2, 1, 4))
var data4 = packet(256, words(0xc000, 0x0201, 0xc633, 0x6402, 4, 7, 0, 999))
var template6 = packet(2, words(257, 1, 27, 16))
var data6 = packet(257, words(0x2001, 0xdb8, 0, 0, 0, 0, 0, 1))

func TestDecoder(t *testing.T) {
	c := collector{exporter: source.Addr()}
	for _, p := range [][]byte{data4, template, data4, template6, data6,
		packet(3, words(258, 2, 1, 149, 4, 34, 4)), packet(258, words(0, 1, 0, 100))} {
		c.receive(p, source, time.Now())
	}
	want := summary{Datagrams: 7, Missing: 1, Templates: 3, Records: 2, Options: 1, IPv4: 1, IPv6: 1, VLAN: 1, Interfaces: 1, Sampling: 1, Octets: 999}
	if c.window != want {
		t.Fatalf("%+v", c.window)
	}
}

func TestIsolation(t *testing.T) {
	c := collector{exporter: source.Addr()}
	now := time.Now()
	c.receive(template, netip.MustParseAddrPort("127.0.0.2:40000"), now)
	c.receive(data4, source, now)
	c.receive(template, source, now)
	c.receive(data4, netip.AddrPortFrom(source.Addr(), 40001), now)
	other := bytes.Clone(data4)
	other[15] = 2
	c.receive(other, source, now)
	c.receive(data4, source, now.Add(time.Hour))
	if c.window.Rejected != 1 || c.window.Missing != 4 || c.window.Records != 0 {
		t.Fatal(c.window)
	}
}

func TestBadMessages(t *testing.T) {
	c := collector{exporter: source.Addr()}
	bad := bytes.Clone(template)
	bad[19]++
	for _, p := range [][]byte{nil, words(9, 0), bad, template[:20], packet(2, words(256, 2, 8, 4))} {
		c.receive(p, source, time.Now())
	}
	if c.window.Invalid != 5 {
		t.Fatal(c.window)
	}
}

func TestConfiguration(t *testing.T) {
	for _, v := range []string{"", "0.0.0.0", "::", "8.8.8.8", "gateway", "192.168.0.0/16"} {
		t.Setenv("FLOWWATCH_BIND", v)
		if _, err := address("FLOWWATCH_BIND"); err == nil {
			t.Fatal(v)
		}
	}
	t.Setenv("FLOWWATCH_BIND", "10.1.0.2")
	t.Setenv("FLOWWATCH_EXPORTER", "10.1.0.1")
	t.Setenv("FLOWWATCH_INTERVAL", "0s")
	if err := run(context.Background()); err == nil {
		t.Fatal("accepted zero duration")
	}
}

func TestLoopback(t *testing.T) {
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
	for _, p := range [][]byte{template, data4, template6, data6} {
		if _, err := client.Write(p); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	var buf bytes.Buffer
	if err := collect(ctx, sock, source.Addr(), 50*time.Millisecond, &buf, nil); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) < 2 || strings.Contains(buf.String(), "192.0.2.1") || strings.Contains(buf.String(), "2001:db8") {
		t.Fatal(buf.String())
	}
	for i, line := range lines {
		var s summary
		if err := json.Unmarshal([]byte(line), &s); err != nil {
			t.Fatal(err)
		}
		if s.Schema != 1 || s.Seconds <= 0 || s.End.IsZero() {
			t.Fatal(s)
		}
		if i == 0 && (s.IPv4 != 1 || s.IPv6 != 1 || s.Records != 2 || s.Octets != 999) {
			t.Fatal(s)
		}
		if i > 0 && s.Datagrams != 0 {
			t.Fatal(s)
		}
	}
}
