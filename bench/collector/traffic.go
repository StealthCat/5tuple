package main

import (
	"encoding/binary"
	"fmt"
	"math/rand"
	"time"
)

// counts mirrors the summary v1 counters that the traffic can predict.
type counts struct {
	Templates, Options, Records, IPv4, IPv6, VLAN, Interfaces, Sampling, Octets uint64
}

func (c counts) times(n uint64) counts {
	return counts{c.Templates * n, c.Options * n, c.Records * n, c.IPv4 * n, c.IPv6 * n,
		c.VLAN * n, c.Interfaces * n, c.Sampling * n, c.Octets * n}
}

func (c counts) plus(o counts) counts {
	return counts{c.Templates + o.Templates, c.Options + o.Options, c.Records + o.Records,
		c.IPv4 + o.IPv4, c.IPv6 + o.IPv6, c.VLAN + o.VLAN, c.Interfaces + o.Interfaces,
		c.Sampling + o.Sampling, c.Octets + o.Octets}
}

// A mix is a repeating pattern of datagrams. Every data message in a mix has the
// same counts, and so does every template message. Decoded totals can therefore
// be checked against what was sent even when the kernel dropped some datagrams.
type mix struct {
	Name, About  string
	templates    [][]byte // one full refresh
	data         [][]byte // varied addresses, sent in rotation
	perTemplate  counts
	perData      counts
	sequenceStep uint32 // data records per data message
}

const refreshEvery = 1000 // data messages between template refreshes

type field struct{ id, size uint16 }

var (
	v4Fields = []field{{8, 4}, {12, 4}, {7, 2}, {11, 2}, {4, 1}, {10, 4}, {14, 4}, {2, 8}, {1, 8}, {152, 8}, {153, 8}}
	v6Fields = []field{{27, 16}, {28, 16}, {7, 2}, {11, 2}, {4, 1}, {10, 4}, {14, 4}, {2, 8}, {1, 8}, {152, 8}, {153, 8}}
	vlFields = append([]field{{58, 2}}, v4Fields...)
	// selectorId is the scope; then selectorAlgorithm, interval and space.
	samplingFields = []field{{302, 8}, {304, 2}, {305, 4}, {306, 4}}
)

const octetsPerRecord = 1500

func u16(b []byte, v uint16) []byte { return binary.BigEndian.AppendUint16(b, v) }
func u32(b []byte, v uint32) []byte { return binary.BigEndian.AppendUint32(b, v) }
func u64(b []byte, v uint64) []byte { return binary.BigEndian.AppendUint64(b, v) }

func set(id uint16, body []byte) []byte {
	return append(u16(u16(nil, id), uint16(len(body)+4)), body...)
}

func message(sets ...[]byte) []byte {
	b := make([]byte, 16)
	for _, s := range sets {
		b = append(b, s...)
	}
	binary.BigEndian.PutUint16(b, 10)
	binary.BigEndian.PutUint16(b[2:], uint16(len(b)))
	binary.BigEndian.PutUint32(b[4:], uint32(time.Now().Unix()))
	binary.BigEndian.PutUint32(b[12:], 1) // observation domain
	return b
}

func template(id uint16, scopes int, fields []field) []byte {
	b := u16(u16(nil, id), uint16(len(fields)))
	if scopes > 0 {
		b = u16(b, uint16(scopes))
	}
	for _, f := range fields {
		b = u16(u16(b, f.id), f.size)
	}
	return b
}

// record fills a flow record. Addresses use the documentation ranges.
func record(r *rand.Rand, fields []field) []byte {
	var b []byte
	for _, f := range fields {
		switch f.id {
		case 8, 12:
			b = append(b, 192, 0, 2, byte(1+r.Intn(254)))
		case 27, 28:
			b = u32(append(b, 0x20, 0x01, 0x0d, 0xb8, 0, 0, 0, 0, 0, 0, 0, 0), 1+r.Uint32()>>1)
		case 1:
			b = u64(b, octetsPerRecord)
		default:
			v := u64(nil, uint64(1+r.Intn(200)))
			b = append(b, v[8-f.size:]...)
		}
	}
	return b
}

func records(r *rand.Rand, n int, fields []field) []byte {
	var b []byte
	for range n {
		b = append(b, record(r, fields)...)
	}
	return b
}

func mixes() []mix {
	const variants = 256
	build := func(name, about string, seed int64, perTemplate, perData counts, templates [][]byte, data func(r *rand.Rand, i int) []byte) mix {
		m := mix{Name: name, About: about, templates: templates, perTemplate: perTemplate, perData: perData,
			sequenceStep: uint32(perData.Records + perData.Options)}
		r := rand.New(rand.NewSource(seed))
		for i := range variants {
			m.data = append(m.data, data(r, i))
		}
		return m
	}
	flows := func(v4, v6, vlan uint64) counts {
		n := v4 + v6 + vlan
		return counts{Records: n, IPv4: v4 + vlan, IPv6: v6, VLAN: vlan, Interfaces: n, Octets: n * octetsPerRecord}
	}

	mixed := flows(8, 6, 4)
	mixed.Options, mixed.Sampling = 1, 1

	const manyTemplates, setsPerMessage, templatesPerMessage = 64, 16, 16
	var many [][]byte
	for first := 0; first < manyTemplates; first += templatesPerMessage {
		var b []byte
		for i := first; i < first+templatesPerMessage; i++ {
			b = append(b, template(uint16(256+i), 0, v4Fields)...)
		}
		many = append(many, message(set(2, b)))
	}

	return []mix{
		build("small", "1 IPv4 record per datagram, 1 template", 1, counts{Templates: 1}, flows(1, 0, 0),
			[][]byte{message(set(2, template(256, 0, v4Fields)))},
			func(r *rand.Rand, _ int) []byte { return message(set(256, records(r, 1, v4Fields))) }),
		build("full", "25 IPv4 records per datagram, 1 template", 2, counts{Templates: 1}, flows(25, 0, 0),
			[][]byte{message(set(2, template(256, 0, v4Fields)))},
			func(r *rand.Rand, _ int) []byte { return message(set(256, records(r, 25, v4Fields))) }),
		build("mixed", "8 IPv4, 6 IPv6, 4 VLAN and 1 sampling options record per datagram, 4 templates", 3,
			counts{Templates: 4}, mixed,
			[][]byte{message(
				set(2, append(append(template(256, 0, v4Fields), template(257, 0, v6Fields)...), template(258, 0, vlFields)...)),
				set(3, template(259, 1, samplingFields)))},
			func(r *rand.Rand, _ int) []byte {
				return message(set(256, records(r, 8, v4Fields)), set(257, records(r, 6, v6Fields)),
					set(258, records(r, 4, vlFields)), set(259, records(r, 1, samplingFields)))
			}),
		build("many-templates", "16 sets of 1 IPv4 record per datagram, rotating over 64 templates", 4,
			counts{Templates: templatesPerMessage}, flows(setsPerMessage, 0, 0), many,
			func(r *rand.Rand, i int) []byte {
				var sets [][]byte
				for j := range setsPerMessage {
					id := uint16(256 + (i*setsPerMessage+j)%manyTemplates)
					sets = append(sets, set(id, records(r, 1, v4Fields)))
				}
				return message(sets...)
			}),
	}
}

// expected returns the counts for datagrams that were received and decoded.
func (m mix) expected(templateMessages, dataMessages uint64) counts {
	return m.perTemplate.times(templateMessages).plus(m.perData.times(dataMessages))
}

// tally is what the generator and kernel know, independent of the collector.
type tally struct {
	Templates, Data uint64 // messages sent
	Drops           uint64 // datagrams the kernel discarded
}

// verify checks the collector's totals against an independent tally. Template
// and record counts each give a number of messages. Neither may exceed what was
// sent, and the shortfall must equal the kernel's drops. Without drops this
// means every counter must match the traffic sent.
func (m mix) verify(sent tally, received uint64, got counts) error {
	templates, data := got.Templates/m.perTemplate.Templates, got.Records/m.perData.Records
	switch {
	case got != m.expected(templates, data):
		return fmt.Errorf("counters are inconsistent: %+v", got)
	case templates > sent.Templates || data > sent.Data:
		return fmt.Errorf("decoded %d template and %d data messages but sent only %d and %d", templates, data, sent.Templates, sent.Data)
	case templates+data != received:
		return fmt.Errorf("received %d datagrams but decoded %d", received, templates+data)
	case sent.Templates-templates+sent.Data-data != sent.Drops:
		return fmt.Errorf("%d template and %d data messages missing, but the kernel dropped %d",
			sent.Templates-templates, sent.Data-data, sent.Drops)
	}
	return nil
}
