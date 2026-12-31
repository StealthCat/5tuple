package main

import (
	"encoding/binary"
	"maps"
	"time"
)

// The collector admits one exporter on one listener. Per-level limits bound
// that sender to 128 domains and 4096 templates, including options templates.
// Limit the width too, since a template owns a slice of field descriptors.
const (
	maxPorts     = 16
	maxDomains   = 8  // per source port
	maxTemplates = 32 // per domain
	maxFields    = 256
	lifetime     = 30 * time.Minute
)

type entry[V any] struct {
	value V
	last  time.Time
}

// Single owner (collect). Small bounded maps keep lookups cheap. Scan only
// on insertion at capacity, breaking equal-time ties by ID.
type cache[K ~uint16 | ~uint32, V any] map[K]entry[V]

func (m cache[K, V]) get(id K, now time.Time) (V, bool) {
	e, ok := m[id]
	if ok && now.Sub(e.last) < lifetime {
		return e.value, true
	}
	var zero V
	return zero, false
}

func (m cache[K, V]) put(id K, value V, now time.Time, limit int) {
	if _, ok := m[id]; !ok && len(m) >= limit {
		var victim K
		var oldest time.Time
		first := true
		for k, e := range m {
			if first || e.last.Before(oldest) || (e.last.Equal(oldest) && k < victim) {
				oldest, victim, first = e.last, k, false
			}
		}
		delete(m, victim)
	}
	m[id] = entry[V]{value, now}
}

type session = cache[uint32, domain]

type domain struct {
	sequence   uint32
	exportTime uint32
	templates  cache[uint16, layout]
}

// Sweep idle senders at window boundaries. get also enforces the lifetime
// between sweeps. Only a template announcement extends its lifetime.
func (c *collector) expire(now time.Time) {
	for port, s := range c.sessions {
		for id, d := range s.value {
			t := d.value.templates
			for k, e := range t {
				if now.Sub(e.last) >= lifetime {
					delete(t, k)
				}
			}
			// A reset keeps just an export-time watermark until refresh or
			// expiry, to reject delayed pre-restart announcements.
			if len(t) == 0 && (t != nil || now.Sub(d.last) >= lifetime) {
				delete(s.value, id)
			}
		}
		if len(s.value) == 0 {
			delete(c.sessions, port)
		}
	}
}

// decode receives a framed IPFIX message. A sequence regression can indicate
// reuse after a restart, or UDP reordering. Fail closed for this domain only.
// Equal sequences are normal for templates. Use serial arithmetic for wrap.
func (c *collector) decode(p []byte, port uint16, now time.Time) bool {
	be := binary.BigEndian
	exported, seq, id := be.Uint32(p[4:]), be.Uint32(p[8:]), be.Uint32(p[12:])
	s, _ := c.sessions.get(port, now)
	d, known := s.get(id, now)
	if known && exported < d.exportTime {
		// An older UDP message cannot safely replace a newer layout, nor
		// can its data be interpreted with the current one.
		for p = p[16:]; len(p) > 0; p = p[be.Uint16(p[2:]):] {
			if be.Uint16(p) >= 256 {
				c.window.Missing++
				break
			}
		}
		return true
	}
	if known && seq < d.sequence && int32(seq-d.sequence) < 0 {
		d = domain{sequence: seq, exportTime: exported}
		s.put(id, d, now, maxDomains)
	}

	// Process in wire order so a template can describe a later set, never
	// an earlier one. Publish neither counts nor new layouts on malformed
	// input. Data-only messages don't need to copy the template map.
	next := c.window
	staged := false
	for p = p[16:]; len(p) > 0; {
		setID, n := be.Uint16(p), int(be.Uint16(p[2:]))
		body := p[4:n]
		p = p[n:]
		if setID == 2 || setID == 3 {
			if !staged {
				d.templates = maps.Clone(d.templates)
				if d.templates == nil {
					d.templates = make(cache[uint16, layout])
				}
				staged = true
			}
			if !d.readTemplates(body, setID == 3, now, &next) {
				return false
			}
			continue
		}
		t, ok := d.templates.get(setID, now)
		if !ok {
			next.Missing = c.window.Missing + 1
			continue
		}
		if !t.readData(body, &next) {
			return false
		}
	}
	c.window = next
	// Unknown data alone must never displace a working session.
	if len(d.templates) > 0 {
		if c.sessions == nil {
			c.sessions = make(cache[uint16, session])
		}
		if s == nil {
			s = make(session)
		}
		d.sequence, d.exportTime = seq, exported
		s.put(id, d, now, maxDomains)
		c.sessions.put(port, s, now, maxPorts)
	}
	return true
}
