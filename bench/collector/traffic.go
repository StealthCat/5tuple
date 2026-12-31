package main

import (
	"encoding/binary"
	"fmt"
	"math/rand"
	"net"
	"time"
)

// counts holds what the collector should report for some messages.
type counts struct {
	Datagrams uint64 `json:"datagrams"`
	Rejected  uint64 `json:"rejected"`
	Invalid   uint64 `json:"invalid"`
	Missing   uint64 `json:"missing_template"`
	Templates uint64 `json:"templates"`
	Options   uint64 `json:"options"`
	Records   uint64 `json:"records"`
	IPv4      uint64 `json:"ipv4"`
	IPv6      uint64 `json:"ipv6"`
	VLAN      uint64 `json:"vlan"`
	Octets    uint64 `json:"octets"`
}

func (c *counts) add(d counts) {
	c.Datagrams += d.Datagrams
	c.Rejected += d.Rejected
	c.Invalid += d.Invalid
	c.Missing += d.Missing
	c.Templates += d.Templates
	c.Options += d.Options
	c.Records += d.Records
	c.IPv4 += d.IPv4
	c.IPv6 += d.IPv6
	c.VLAN += d.VLAN
	c.Octets += d.Octets
}

func (c counts) minus(d counts) counts {
	return counts{c.Datagrams - d.Datagrams, c.Rejected - d.Rejected, c.Invalid - d.Invalid, c.Missing - d.Missing,
		c.Templates - d.Templates, c.Options - d.Options, c.Records - d.Records, c.IPv4 - d.IPv4, c.IPv6 - d.IPv6,
		c.VLAN - d.VLAN, c.Octets - d.Octets}
}

// message is one datagram and the counts it should add. The sequence number
// and export time are filled in when it is sent.
type message struct {
	bytes []byte
	want  counts
}

type field struct{ id, size uint16 }

type layout struct {
	id     uint16
	fields []field
}

var (
	common = []field{{7, 2}, {11, 2}, {4, 1}, {1, 8}, {2, 8}, {10, 4}, {14, 4}}
	v4     = layout{256, append([]field{{8, 4}, {12, 4}}, common...)}
	v6     = layout{257, append([]field{{27, 16}, {28, 16}}, common...)}
	vlan   = layout{258, append([]field{{8, 4}, {12, 4}, {58, 2}}, common...)}
)

func (l layout) size() (n int) {
	for _, f := range l.fields {
		n += int(f.size)
	}
	return n
}

const (
	largest     = 1400 // bytes of IPFIX per datagram, to fit a 1500-byte link
	cycle       = 1000 // messages before a mix repeats, templates included
	optionsID   = 300
	extraLayout = 400 // first ID of layouts that are announced but not used
)

var mixes = []struct{ name, about string }{
	{"full", "datagrams filled with IPv4, IPv6 and VLAN records, templates once per 1000"},
	{"single", "one IPv4 record per datagram, templates once per 1000"},
	{"templates", "8 templates of 20 fields and 10 records in every datagram"},
}

// generate returns the same messages for the same mix every time.
func generate(mix string) ([]message, error) {
	r := rand.New(rand.NewSource(8))
	announce := set(2, v4.template(), v6.template(), vlan.template())
	// Sampling options: scope is the observation domain, value the interval.
	options := set(3, u16(optionsID, 2, 1, 149, 4, 34, 4))
	first := newMessage(counts{Templates: 4, Options: 1}, announce, options, set(optionsID, u16(0, 1, 0, 100)))
	list := []message{first}
	for len(list) < cycle {
		switch mix {
		case "full":
			l := v4
			if n := r.Intn(100); n >= 85 {
				l = vlan
			} else if n >= 60 {
				l = v6
			}
			data, want := l.records(r, (largest-20)/l.size())
			list = append(list, newMessage(want, data))
		case "single":
			data, want := v4.records(r, 1)
			list = append(list, newMessage(want, data))
		case "templates":
			records := [][]byte{v4.template()}
			for i := range uint16(7) {
				l := layout{id: extraLayout + i}
				for f := range uint16(20) {
					l.fields = append(l.fields, field{f + 1, 4})
				}
				records = append(records, l.template())
			}
			data, want := v4.records(r, 10)
			want.Templates = 8
			list = append(list, newMessage(want, set(2, records...), data))
		default:
			return nil, fmt.Errorf("unknown mix %q", mix)
		}
	}
	return list, nil
}

func (l layout) template() []byte {
	b := u16(l.id, uint16(len(l.fields)))
	for _, f := range l.fields {
		b = append(b, u16(f.id, f.size)...)
	}
	return b
}

// records returns a data set. Addresses come from documentation ranges.
func (l layout) records(r *rand.Rand, n int) ([]byte, counts) {
	var b []byte
	want := counts{Records: uint64(n)}
	for range n {
		for _, f := range l.fields {
			switch f.id {
			case 8:
				b = append(b, 192, 0, 2, byte(1+r.Intn(254)))
			case 12:
				b = append(b, 198, 51, 100, byte(1+r.Intn(254)))
			case 27, 28:
				b = append(b, 0x20, 0x01, 0x0d, 0xb8, 0, 0, 0, 0, 0, 0, 0, 0, 0, byte(f.id), 0, byte(1+r.Intn(254)))
			case 1:
				octets := uint64(40 + r.Intn(1_000_000))
				want.Octets += octets
				b = binary.BigEndian.AppendUint64(b, octets)
			default:
				for range f.size - 1 {
					b = append(b, 0)
				}
				b = append(b, byte(1+r.Intn(250)))
			}
		}
	}
	switch l.id {
	case v6.id:
		want.IPv6 = uint64(n)
	case vlan.id:
		want.IPv4, want.VLAN = uint64(n), uint64(n)
	default:
		want.IPv4 = uint64(n)
	}
	return set(l.id, b), want
}

func u16(values ...uint16) (b []byte) {
	for _, v := range values {
		b = binary.BigEndian.AppendUint16(b, v)
	}
	return b
}

func set(id uint16, parts ...[]byte) []byte {
	b := u16(id, 0)
	for _, p := range parts {
		b = append(b, p...)
	}
	binary.BigEndian.PutUint16(b[2:], uint16(len(b)))
	return b
}

func newMessage(want counts, sets ...[]byte) message {
	b := make([]byte, 16)
	for _, s := range sets {
		b = append(b, s...)
	}
	binary.BigEndian.PutUint16(b, 10)
	binary.BigEndian.PutUint16(b[2:], uint16(len(b)))
	binary.BigEndian.PutUint32(b[12:], 1)
	want.Datagrams = 1
	return message{b, want}
}

type generator struct {
	conn     *net.UDPConn
	messages []message
	next     int
	sequence uint32
	sent     counts
}

func (g *generator) one(now time.Time) error {
	m := g.messages[g.next]
	g.next = (g.next + 1) % len(g.messages)
	binary.BigEndian.PutUint32(m.bytes[4:], uint32(now.Unix()))
	binary.BigEndian.PutUint32(m.bytes[8:], g.sequence)
	if _, err := g.conn.Write(m.bytes); err != nil {
		return fmt.Errorf("send failed: %w", err)
	}
	g.sequence += uint32(m.want.Records + m.want.Options)
	g.sent.add(m.want)
	return nil
}

// steady sends at an even rate and returns how long it took. It spins between
// datagrams, because sleeping would turn an even rate into small bursts. If it
// falls behind by more than a millisecond it does not catch up, so a pause in
// the generator shows as a lower rate and not as a burst.
func (g *generator) steady(rate int, length time.Duration) (time.Duration, error) {
	gap := time.Second / time.Duration(rate)
	start := time.Now()
	due := start
	for {
		now := time.Now()
		if now.Sub(start) >= length {
			return now.Sub(start), nil
		}
		if now.Before(due) {
			continue
		}
		if now.Sub(due) > time.Millisecond {
			due = now
		}
		due = due.Add(gap)
		if err := g.one(now); err != nil {
			return 0, err
		}
	}
}

// burst sends n datagrams as fast as it can.
func (g *generator) burst(n int) (time.Duration, error) {
	start := time.Now()
	for range n {
		if err := g.one(time.Now()); err != nil {
			return 0, err
		}
	}
	return time.Since(start), nil
}
