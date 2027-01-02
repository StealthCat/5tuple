package main

import (
	"bytes"
	"encoding/binary"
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

type collector struct {
	exporter  netip.Addr
	templates templateStore
	window    summary
	flows     *flowOutput // nil unless the optional flow output is on
}

// The listener and exporter IPs are fixed, so template state is keyed by UDP
// source port, observation domain and template ID.
func (c *collector) receive(p []byte, from netip.AddrPort, now time.Time) {
	s := &c.window
	s.Datagrams++
	if from.Addr() != c.exporter {
		s.Rejected++
		return
	}
	if !framed(p) || !c.decode(p, from.Port(), now) {
		s.Invalid++
	}
}

// decode counts a framed message. If any part of it is malformed it reports
// false, and neither the window nor the template state has changed.
func (c *collector) decode(p []byte, port uint16, now time.Time) bool {
	be := binary.BigEndian
	domain := be.Uint32(p[12:])
	templates := c.templates.begin(streamKey{port, domain}, be.Uint32(p[8:]), be.Uint32(p[4:]), now)
	if c.flows != nil {
		templates.flows = &flowMessage{out: c.flows, view: templates, events: c.flows.scratch}
		defer templates.flows.release()
	}
	s := c.window
	missing := false
	index := -1
	for p = p[16:]; len(p) > 0; {
		index++
		id, end := be.Uint16(p), int(be.Uint16(p[2:]))
		body := p[4:end]
		var raw []byte
		if id < 256 {
			records, withdrawn, ok := templateRecords(body, id == 3)
			if !ok {
				return false
			}
			// RFC 7011 section 8.4: ignore withdrawals over UDP. They still
			// count as template records received.
			s.Templates += uint64(withdrawn)
			if len(records) == 0 {
				p = p[end:]
				continue
			}
			raw = p[:4+len(records)]
			if withdrawn > 0 {
				raw = append(p[:4:4], records...)
			}
		} else {
			template, err := templates.GetTemplate(10, domain, id)
			if err != nil {
				missing = true
				p = p[end:]
				continue
			}
			n, ok := dataRecords(body, template)
			if !ok {
				return false
			}
			raw = p[:4+n]
		}
		// The set header still includes any padding and withdrawals. The
		// decoder reads up to the end of the buffer.
		set, err := nf.DecodeMessageCommonFlowSet(bytes.NewBuffer(raw), templates, domain, 10)
		if err != nil {
			return false
		}
		s.count(set)
		if templates.flows != nil {
			templates.flows.observe(set, index, id)
		}
		p = p[end:]
	}
	if missing {
		s.Missing++
	}
	templates.commit()
	c.window = s
	return true
}

func (s *summary) count(set any) {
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
		case 34, 35, 48, 49, 50, 304, 305, 306, 307, 308, 309, 310, 311, 396, 397, 398, 399:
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
