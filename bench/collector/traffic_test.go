package main

import (
	"bytes"
	"encoding/binary"
	"net"
	"testing"
	"time"
)

// walk returns the number of bytes in each set of a message, by set ID.
func walk(t *testing.T, b []byte) map[uint16]int {
	t.Helper()
	be := binary.BigEndian
	if be.Uint16(b) != 10 || int(be.Uint16(b[2:])) != len(b) {
		t.Fatalf("bad header % x", b[:16])
	}
	sets := map[uint16]int{}
	for p := b[16:]; len(p) > 0; {
		n := int(be.Uint16(p[2:]))
		if n <= 4 || n > len(p) {
			t.Fatalf("bad set length %d", n)
		}
		sets[be.Uint16(p)] += n - 4
		p = p[n:]
	}
	return sets
}

func size(fields []field) (n int) {
	for _, f := range fields {
		n += int(f.size)
	}
	return n
}

func TestMixesMatchTheirCounts(t *testing.T) {
	sizes := map[string]map[uint16]int{
		"small": {256: size(v4Fields)},
		"full":  {256: size(v4Fields)},
		"mixed": {256: size(v4Fields), 257: size(v6Fields), 258: size(vlFields), 259: size(samplingFields)},
	}
	for _, m := range mixes() {
		for _, b := range m.data {
			if len(b) > 1472 {
				t.Errorf("%s: %d bytes would fragment on Ethernet", m.Name, len(b))
			}
			var records uint64
			for id, n := range walk(t, b) {
				each := size(v4Fields)
				if s := sizes[m.Name]; s != nil {
					each = s[id]
				}
				if each == 0 || n%each != 0 {
					t.Fatalf("%s: set %d has %d bytes", m.Name, id, n)
				}
				records += uint64(n / each)
			}
			if records != m.perData.Records+m.perData.Options {
				t.Errorf("%s: %d records, declared %d", m.Name, records, m.perData.Records+m.perData.Options)
			}
		}
		for _, b := range m.templates {
			walk(t, b)
		}
	}
}

func TestTrafficIsDeterministic(t *testing.T) {
	a, b := mixes(), mixes()
	for i := range a {
		for j := range a[i].data {
			// Bytes 4 to 8 hold the export time.
			if !bytes.Equal(a[i].data[j][8:], b[i].data[j][8:]) {
				t.Fatalf("%s message %d differs between builds", a[i].Name, j)
			}
		}
	}
}

func TestVerify(t *testing.T) {
	for _, m := range mixes() {
		wrongOctets := m.expected(1, 100)
		wrongOctets.Octets++
		extraTemplate := m.expected(1, 100)
		extraTemplate.Templates += m.perTemplate.Templates
		for _, tc := range []struct {
			name     string
			sent     tally
			received uint64
			got      counts
			ok       bool
		}{
			{"lossless", tally{1, 100, 0}, 101, m.expected(1, 100), true},
			{"data dropped", tally{2, 100, 3}, 99, m.expected(2, 97), true},
			{"refresh dropped", tally{2, 100, 1}, 101, m.expected(1, 100), true},
			{"refresh and data dropped", tally{2, 100, 4}, 98, m.expected(1, 97), true},
			// One data message reported as a template: 101 datagrams either way.
			{"data counted as a template", tally{1, 100, 0}, 101, m.expected(2, 99), false},
			{"template counted as data", tally{2, 100, 0}, 102, m.expected(1, 101), false},
			{"data swapped for a dropped refresh", tally{2, 100, 1}, 101, m.expected(2, 100), false},
			{"loss the kernel did not report", tally{1, 100, 0}, 100, m.expected(1, 99), false},
			{"received but not decoded", tally{1, 100, 0}, 101, m.expected(1, 99), false},
			{"drops that did not happen", tally{1, 100, 1}, 101, m.expected(1, 100), false},
			{"wrong octets", tally{1, 100, 0}, 101, wrongOctets, false},
			{"extra template", tally{1, 100, 0}, 101, extraTemplate, false},
		} {
			if err := m.verify(tc.sent, tc.received, tc.got); (err == nil) != tc.ok {
				t.Errorf("%s, %s: %v", m.Name, tc.name, err)
			}
		}
	}
}

func TestAnnounceStopsOnSendFailure(t *testing.T) {
	conn, err := net.DialUDP("udp4", nil, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 9})
	if err != nil {
		t.Fatal(err)
	}
	conn.Close() // every write now fails
	m := mixes()[3]
	g := &generator{conn: conn, mix: m, pending: len(m.templates)}
	if err := g.announce(); err == nil || g.failed != 1 || g.template != 0 {
		t.Fatalf("err %v, %d failed, %d sent", err, g.failed, g.template)
	}
}

func TestRecoveryNeedsSuccessfulSends(t *testing.T) {
	if !(result{}).recovered() || (result{RecoveryFails: 1}).recovered() || (result{RecoveryDrops: 1}).recovered() {
		t.Fatal("recovery must have no drops and no send errors")
	}
}

func TestParseProc(t *testing.T) {
	const table = "  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode ref pointer drops\n" +
		"  7: 0100007F:0807 00000000:0000 07 00000000:00000300 00:00000000 00000000 65532        0 4242 2 0000000000000000 17\n"
	if s, ok := parseSocket(table, "127.0.0.1", 2055); !ok || s != (socketState{768, 17}) {
		t.Errorf("socket = %+v, %v", s, ok)
	}
	if _, ok := parseSocket(table, "127.0.0.1", 2056); ok {
		t.Error("found a socket on the wrong port")
	}
	cpu, err := parseCPU("12 (odd ) name) S 1 1 1 0 -1 0 0 0 0 0 150 50 0 0 20 0 1 0 1 1 1")
	if err != nil || cpu != 2*time.Second {
		t.Errorf("cpu = %v, %v", cpu, err)
	}
}
