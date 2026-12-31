package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"net/netip"
	"time"

	nf "github.com/netsampler/goflow2/v2/decoders/netflow"
)

type summary struct {
	Schema     int       `json:"schema"`
	End        time.Time `json:"end_utc"`
	Seconds    float64   `json:"seconds"`
	Datagrams  uint64    `json:"datagrams"`
	Rejected   uint64    `json:"rejected"`
	Invalid    uint64    `json:"invalid"`
	Missing    uint64    `json:"missing_template"`
	Templates  uint64    `json:"templates"`
	Options    uint64    `json:"options"`
	Records    uint64    `json:"records"`
	IPv4       uint64    `json:"ipv4"`
	IPv6       uint64    `json:"ipv6"`
	VLAN       uint64    `json:"vlan"`
	Interfaces uint64    `json:"interfaces"`
	Sampling   uint64    `json:"sampling"`
	Octets     uint64    `json:"octets"`
}

type session struct {
	templates nf.NetFlowTemplateSystem
	last      time.Time
}

type collector struct {
	exporter netip.Addr
	sessions map[uint16]session
	window   summary
}

// The listener and exporter IPs are fixed. GoFlow2 keys by observation
// domain and template ID within each UDP source port's transport session.
func (c *collector) receive(p []byte, from netip.AddrPort, now time.Time) {
	s := &c.window
	s.Datagrams++
	if from.Addr() != c.exporter {
		s.Rejected++
		return
	}
	if !framed(p) {
		s.Invalid++
		return
	}
	if c.sessions == nil {
		c.sessions = make(map[uint16]session)
	}
	state := c.sessions[from.Port()]
	if state.templates == nil || now.Sub(state.last) > 30*time.Minute {
		if len(c.sessions) >= 16 {
			clear(c.sessions)
		}
		state.templates = nf.CreateTemplateSystem()
	}
	state.last = now
	c.sessions[from.Port()] = state
	var pkt nf.IPFIXPacket
	err := nf.DecodeMessageIPFIX(bytes.NewBuffer(p[2:]), state.templates, &pkt)
	if errors.Is(err, nf.ErrorTemplateNotFound) {
		s.Missing++
	} else if err != nil {
		s.Invalid++
		return
	}
	for _, set := range pkt.FlowSets {
		switch fs := set.(type) {
		case nf.TemplateFlowSet:
			s.Templates += uint64(len(fs.Records))
		case nf.IPFIXOptionsTemplateFlowSet:
			s.Templates += uint64(len(fs.Records))
		case nf.DataFlowSet:
			for _, r := range fs.Records {
				s.Records++
				s.observe(r.Values, false)
			}
		case nf.OptionsDataFlowSet:
			for _, r := range fs.Records {
				s.Options++
				s.observe(r.OptionsValues, true)
			}
		}
	}
}

// Check datagram and set boundaries before passing bytes to the decoder.
func framed(p []byte) bool {
	be := binary.BigEndian
	if len(p) < 20 || be.Uint16(p) != 10 || int(be.Uint16(p[2:])) != len(p) {
		return false
	}
	for p = p[16:]; len(p) > 0; {
		if len(p) < 4 {
			return false
		}
		id, n := be.Uint16(p), int(be.Uint16(p[2:]))
		if n <= 4 || n > len(p) || (id != 2 && id != 3 && id < 256) {
			return false
		}
		p = p[n:]
	}
	return true
}

func (s *summary) observe(fields []nf.DataField, options bool) {
	var v4, v6, vlan, iface, sample bool
	for _, f := range fields {
		if f.PenProvided {
			continue
		}
		b, _ := f.Value.([]byte)
		if len(b) == 0 {
			continue
		}
		switch f.Type {
		case 34, 35, 48, 49, 50, 305, 306, 307, 308, 309, 310, 311, 396, 397, 398, 399:
			sample = true
		}
		if options {
			continue
		}
		switch f.Type {
		case nf.IPFIX_FIELD_octetDeltaCount:
			if len(b) <= 8 {
				var value uint64
				for _, x := range b {
					value = value<<8 | uint64(x)
				}
				s.Octets += value
			}
		case 8, 12:
			v4 = v4 || len(b) == 4 && nonzero(b)
		case 27, 28:
			v6 = v6 || len(b) == 16 && nonzero(b)
		case 58, 59, 243, 245, 254, 255:
			vlan = vlan || nonzero(b)
		case 10, 14, 252, 253:
			iface = iface || nonzero(b)
		}
	}
	if v4 {
		s.IPv4++
	}
	if v6 {
		s.IPv6++
	}
	if vlan {
		s.VLAN++
	}
	if iface {
		s.Interfaces++
	}
	if sample {
		s.Sampling++
	}
}

func nonzero(b []byte) bool {
	for _, x := range b {
		if x != 0 {
			return true
		}
	}
	return false
}
