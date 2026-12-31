package main

import (
	"encoding/binary"
	"io"
	"net"
	"reflect"
	"runtime"
	"testing"
)

// recount reads messages back with its own small parser and checks that the
// expected counts match what the bytes hold.
func recount(t *testing.T, list []message) (total counts) {
	t.Helper()
	be := binary.BigEndian
	fields := map[uint16][][2]uint16{}
	for i, m := range list {
		b := m.bytes
		if be.Uint16(b) != 10 || int(be.Uint16(b[2:])) != len(b) || len(b) > largest {
			t.Fatalf("message %d: bad header or size %d", i, len(b))
		}
		got := counts{Datagrams: 1}
		for b = b[16:]; len(b) > 0; b = b[be.Uint16(b[2:]):] {
			id, body := be.Uint16(b), b[4:be.Uint16(b[2:])]
			switch id {
			case 2:
				for len(body) > 0 {
					n := int(be.Uint16(body[2:]))
					var list [][2]uint16
					for f := range n {
						list = append(list, [2]uint16{be.Uint16(body[4+4*f:]), be.Uint16(body[6+4*f:])})
					}
					fields[be.Uint16(body)] = list
					body = body[4+4*n:]
					got.Templates++
				}
			case 3:
				got.Templates++
			case optionsID:
				got.Options++
			default:
				if fields[id] == nil {
					t.Fatalf("message %d: template %d not sent yet", i, id)
				}
				for len(body) > 0 {
					got.Records++
					for _, f := range fields[id] {
						switch f[0] {
						case 1:
							got.Octets += be.Uint64(body)
						case 8:
							got.IPv4++
						case 27:
							got.IPv6++
						case 58:
							got.VLAN++
						}
						body = body[f[1]:]
					}
				}
			}
		}
		if got != m.want {
			t.Fatalf("message %d holds %+v, claims %+v", i, got, m.want)
		}
		total.add(got)
	}
	return total
}

func TestTraffic(t *testing.T) {
	want := map[string]counts{
		"single":    {Records: 999, Templates: 4, IPv4: 999},
		"templates": {Records: 9990, Templates: 7996, IPv4: 9990},
	}
	for _, m := range mixes {
		a, err := generate(m.name)
		if err != nil || len(a) != cycle {
			t.Fatal(len(a), err)
		}
		if b, _ := generate(m.name); !reflect.DeepEqual(a, b) {
			t.Fatalf("%s changes between runs", m.name)
		}
		got := recount(t, a)
		if w, ok := want[m.name]; ok && (got.Records != w.Records || got.Templates != w.Templates || got.IPv4 != w.IPv4) {
			t.Fatalf("%s: %+v", m.name, got)
		}
		if m.name == "full" && (got.IPv4 == 0 || got.IPv6 == 0 || got.VLAN == 0 || got.IPv4+got.IPv6 != got.Records) {
			t.Fatalf("%+v", got)
		}
	}
	if _, err := generate("typo"); err == nil {
		t.Fatal("accepted an unknown mix")
	}
}

func TestParseSocket(t *testing.T) {
	table := []byte(`   sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode ref pointer drops
  100: 0200007F:0807 00000000:0000 07 00000000:00000001 00:00000000 00000000     0        0 1 2 0000000000000000 9
  101: 0100007F:0807 00000000:0000 07 00000000:00000900 00:00000000 00000000     0        0 1 2 0000000000000000 17
`)
	if s, err := parseSocket(table, socket); err != nil || s != (socketState{queued: 0x900, drops: 17}) {
		t.Fatal(s, err)
	}
	if _, err := parseSocket(table[:200], socket); err == nil {
		t.Fatal("found a socket that is not there")
	}
}

func TestCheck(t *testing.T) {
	sent := counts{Datagrams: 10, Records: 20}
	for name, tc := range map[string]struct {
		r  result
		ok bool
	}{
		"all decoded":        {result{sent: sent, got: sent}, true},
		"drops explain loss": {result{sent: sent, got: counts{Datagrams: 8, Records: 16}, drops: 2}, true},
		"loss unexplained":   {result{sent: sent, got: counts{Datagrams: 8, Records: 16}, drops: 1}, false},
		"wrong record count": {result{sent: sent, got: counts{Datagrams: 10, Records: 19}}, false},
		"missing template":   {result{sent: sent, got: counts{Datagrams: 8, Missing: 1}, drops: 2}, false},
	} {
		if err := tc.r.check(); (err == nil) != tc.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// A short run against a real local collector.
func TestRun(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("needs Linux")
	}
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.ParseIP(bind), Port: 2055})
	if err != nil {
		t.Skip("127.0.0.1:2055 is in use")
	}
	conn.Close()
	o := options{root: "../..", seconds: 1, rates: []int{500}, bursts: []int{20}, mixes: []string{"single"}}
	if err := run(o, io.Discard); err != nil {
		t.Fatal(err)
	}
}
