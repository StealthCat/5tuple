package main

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"math"
	"slices"
	"time"

	nf "github.com/netsampler/goflow2/v2/decoders/netflow"
)

const (
	maxRevisions     = 1024 // per stream, including templates no longer stored
	maxScopes        = 64   // remembered options sampling records per stream
	maxMessageEvents = 4096 // from one datagram

	// Clocks may differ a little. Observations further ahead are refused.
	maxFuture = 5 * time.Minute
)

// flowStream is what flow v1 needs to remember about a stream. It lives and
// dies with the stream, so a restart or idle expiry starts a new session.
type flowStream struct {
	session   string
	revisions map[uint16]revision
	scopes    []scopedSampling
}

type revision struct {
	n        uint32
	sequence uint32 // of the message that first brought this layout
	exported uint32
	epoch    uint32 // output epoch of the last capabilities row
	caps     capabilities
}

// scopedSampling is sampling configuration from options data and what it applies to.
type scopedSampling struct {
	template uint16
	revision uint32
	match    []scopeField
	sampling sampling
	state    evidence
	since    uint32 // export time from which these values are known
	received time.Time
}

type scopeField struct {
	element uint16
	value   string // without leading zeros
}

func newFlowStream() *flowStream {
	var token [16]byte
	if _, err := rand.Read(token[:]); err != nil {
		panic("no system randomness")
	}
	return &flowStream{session: hex.EncodeToString(token[:]), revisions: make(map[uint16]revision)}
}

// definition is a template announced in the current message. A zero revision
// cannot be placed in the order of definitions.
type definition struct {
	id     uint16
	record any // nil when withdrawn or refused
	revision
}

// flowMessage gathers the rows of one message. Like the template view it
// belongs to, it has no effect until the whole message proves well formed.
type flowMessage struct {
	out       *flowOutput
	view      *messageTemplates
	defs      []definition
	scopes    []scopedSampling
	events    []event
	unmapped  uint64
	uncertain uint64
	untimely  uint64
	excess    uint64
}

func (m *flowMessage) state() *flowStream {
	if m.view.stream == nil {
		return nil
	}
	return m.view.stream.flow
}

// release hands the event buffer to the next message, without its contents.
func (m *flowMessage) release() {
	clear(m.events)
	m.out.scratch = m.events[:0]
}

func (m *flowMessage) event(template uint16, rev uint32) event {
	return event{domain: m.view.key.domain, sequence: m.view.sequence, exported: m.view.exported,
		received: m.view.now, expires: m.view.now.Add(flowMaxAge), template: template, revision: rev}
}

// add keeps the event unless the message already holds too many.
func (m *flowMessage) add(e event) {
	if len(m.events) < maxMessageEvents {
		m.events = append(m.events, e)
	} else {
		m.excess++
	}
}

// live returns the stored layout and its revision, if it can still be used.
func (m *flowMessage) live(id uint16) (any, revision, bool) {
	st := m.view.stream
	if st == nil || st.flow == nil {
		return nil, revision{}, false
	}
	t, r := st.templates[id], st.flow.revisions[id]
	if t == nil || r.n == 0 || m.view.now.Sub(t.received) > templateLifetime {
		return nil, r, false
	}
	return t.record, r, true
}

// define numbers a template. An identical refresh keeps its revision. Anything
// else, including reuse after withdrawal or expiry, gets the next one.
func (m *flowMessage) define(id uint16, record any) {
	current, r, ok := m.live(id)
	if d := m.latest(id); d != nil {
		current, r, ok = d.record, d.revision, d.record != nil
	}
	same := ok && record != nil && sameLayout(current, record)
	if m.view.late {
		// An older definition is only placeable when it is still in force.
		if !same {
			r = revision{}
		}
		m.defs = append(m.defs, definition{id, record, r})
		return
	}
	if record != nil && !same {
		r = revision{n: r.n + 1, sequence: m.view.sequence, exported: m.view.exported}
	}
	if record != nil {
		caps := describe(record)
		m.addScopedSampling(&caps, id)
		if epoch := m.out.epoch.Load(); !same || r.epoch != epoch || r.caps != caps {
			r.epoch, r.caps = epoch, caps
			e := m.event(id, r.n)
			e.capabilities = &caps
			m.add(e)
		}
	}
	m.defs = append(m.defs, definition{id, record, r})
}

func (m *flowMessage) latest(id uint16) *definition {
	for i := len(m.defs) - 1; i >= 0; i-- {
		if m.defs[i].id == id {
			return &m.defs[i]
		}
	}
	return nil
}

func sameLayout(a, b any) bool {
	switch x := a.(type) {
	case nf.TemplateRecord:
		y, ok := b.(nf.TemplateRecord)
		return ok && slices.Equal(x.Fields, y.Fields)
	case nf.IPFIXOptionsTemplateRecord:
		y, ok := b.(nf.IPFIXOptionsTemplateRecord)
		return ok && slices.Equal(x.Scopes, y.Scopes) && slices.Equal(x.Options, y.Options)
	}
	return false
}

// revisionOf returns the revision that describes data in this message, or zero
// if a delayed message may predate the stored layout.
func (m *flowMessage) revisionOf(id uint16) uint32 {
	if d := m.latest(id); d != nil {
		return d.n
	}
	_, r, ok := m.live(id)
	if !ok || m.view.late && (int32(m.view.sequence-r.sequence) < 0 ||
		m.view.sequence == r.sequence && m.view.exported < r.exported) {
		return 0
	}
	return r.n
}

func (m *flowMessage) observe(set any, index int, id uint16) {
	switch fs := set.(type) {
	case nf.DataFlowSet:
		rev := m.revisionOf(id)
		if rev == 0 {
			m.uncertain += uint64(len(fs.Records))
			return
		}
		for i, r := range fs.Records {
			f := normalize(r.Values)
			m.applyScopedSampling(&f, r.Values, id)
			if f.empty() {
				m.unmapped++
				continue
			}
			at := f.observedAt(m.view.exported)
			deadline := at.Add(m.out.retention)
			if !m.view.now.Before(deadline) || at.Sub(m.view.now) > maxFuture {
				m.untimely++
				continue
			}
			e := m.event(id, rev)
			e.setIndex, e.record, e.flow = uint16(index), uint16(i), f
			if deadline.Before(e.expires) {
				e.expires = deadline
			}
			m.add(e)
		}
	case nf.OptionsDataFlowSet:
		// A delayed message cannot say what applies now.
		if rev := m.revisionOf(id); rev != 0 && !m.view.late {
			for _, r := range fs.Records {
				m.learn(r, id, rev)
			}
		}
	}
}

// learn remembers sampling values from an options record with their scope.
func (m *flowMessage) learn(r nf.OptionsDataRecord, id uint16, rev uint32) {
	values, state := samplingValues(r.OptionsValues)
	if state == absent || len(m.scopes) >= maxScopes {
		return
	}
	values.options = true
	s := scopedSampling{template: id, revision: rev, sampling: values, state: state, since: m.view.exported, received: m.view.now}
	for _, d := range r.ScopesValues {
		b, _ := d.Value.([]byte)
		if d.PenProvided || len(b) == 0 {
			return // a scope that cannot be matched
		}
		s.match = append(s.match, scopeField{d.Type, trimmed(b)})
	}
	for _, d := range r.OptionsValues {
		if b, _ := d.Value.([]byte); d.Type == 302 && !d.PenProvided {
			s.match = append(s.match, scopeField{d.Type, trimmed(b)})
		}
	}
	m.scopes = append(m.scopes, s)
}

func trimmed(b []byte) string { return string(bytes.TrimLeft(b, "\x00")) }

func number32(v uint32) string { return trimmed(binary.BigEndian.AppendUint32(nil, v)) }

func (s *scopedSampling) sameScope(o *scopedSampling) bool {
	return s.template == o.template && slices.Equal(s.match, o.match)
}

// everyScope calls f for what the stream knew and what this message added.
func (m *flowMessage) everyScope(f func(s *scopedSampling)) {
	if st := m.state(); st != nil {
		for i := range st.scopes {
			s := &st.scopes[i]
			if !slices.ContainsFunc(m.scopes, func(n scopedSampling) bool { return n.sameScope(s) }) {
				f(s)
			}
		}
	}
	for i := range m.scopes {
		if !slices.ContainsFunc(m.scopes[i+1:], func(n scopedSampling) bool { return n.sameScope(&m.scopes[i]) }) {
			f(&m.scopes[i])
		}
	}
}

// current reports whether the options template behind s is still in force.
func (m *flowMessage) current(s *scopedSampling) bool {
	if m.view.now.Sub(s.received) > templateLifetime {
		return false
	}
	if d := m.latest(s.template); d != nil {
		return d.record != nil && d.n == s.revision
	}
	_, r, ok := m.live(s.template)
	return ok && r.n == s.revision
}

// applyScopedSampling fills in sampling from options data when the record has
// no mapped evidence of its own and exactly one configuration applies.
func (m *flowMessage) applyScopedSampling(f *flow, values []nf.DataField, id uint16) {
	if state := f.n[fSampling].state; state == observed || state == unknown {
		return
	}
	var found *scopedSampling
	conflict := false
	m.everyScope(func(s *scopedSampling) {
		if !s.matches(values, m.view.key.domain, id) {
			return
		}
		// A delayed message, a flow that ended before the values were known, and
		// a retired template all leave it unclear what applied.
		ended := f.observedAt(m.view.exported)
		if m.view.late || !m.current(s) || ended.Unix() < int64(s.since) ||
			found != nil && (found.sampling != s.sampling || found.state != s.state) {
			conflict = true
		}
		found = s
	})
	switch {
	case conflict:
		f.n[fSampling].state = unknown
	case found != nil:
		f.sampling, f.n[fSampling].state = found.sampling, found.state
	}
}

func (s *scopedSampling) matches(values []nf.DataField, domain uint32, id uint16) bool {
	for _, want := range s.match {
		ok := false
		switch want.element {
		case 149:
			ok = want.value == number32(domain)
		case 145:
			ok = want.value == number32(uint32(id))
		default:
			for _, d := range values {
				if b, _ := d.Value.([]byte); d.Type == want.element && !d.PenProvided && len(b) > 0 {
					ok = trimmed(b) == want.value
					break
				}
			}
		}
		if !ok {
			return false
		}
	}
	return len(s.match) > 0
}

// addScopedSampling reports sampling that options data provides for a whole
// domain or template. Narrower scopes depend on each record.
func (m *flowMessage) addScopedSampling(c *capabilities, id uint16) {
	if c.options || c.fields[fSampling] == observed {
		return
	}
	m.everyScope(func(s *scopedSampling) {
		if m.current(s) && s.matches(nil, m.view.key.domain, id) && c.fields[fSampling] != observed {
			c.fields[fSampling] = s.state
		}
	})
}

// finish hands over the rows of a message whose templates were just committed
// to st.
func (m *flowMessage) finish(st *stream) {
	c := &m.out.counts
	c.unmapped.Add(m.unmapped)
	c.uncertain.Add(m.uncertain)
	c.untimely.Add(m.untimely)
	if m.view.late {
		// Without a stream no template had a revision, so there are no rows.
		if len(m.events) > 0 {
			m.out.push(m.events, m.view.stream.flow.session, m.excess)
		}
		return
	}
	if st.flow == nil {
		st.flow = newFlowStream()
	}
	fs := st.flow
	for _, d := range m.defs {
		if d.n > 0 {
			fs.revisions[d.id] = d.revision
		}
	}
	spent := len(fs.revisions) > maxRevisions || slices.ContainsFunc(m.defs, func(d definition) bool { return d.n == math.MaxUint32 })
	changed := false
	for _, s := range m.scopes {
		i := slices.IndexFunc(fs.scopes, func(o scopedSampling) bool { return o.sameScope(&s) })
		if i < 0 {
			if len(fs.scopes) >= maxScopes {
				fs.scopes = slices.Delete(fs.scopes, 0, 1)
			}
			fs.scopes, changed = append(fs.scopes, s), true
			continue
		}
		if old := fs.scopes[i]; old.revision == s.revision && old.sampling == s.sampling && old.state == s.state {
			s.since = old.since
		} else {
			changed = true
		}
		fs.scopes[i] = s
	}
	if changed {
		m.refresh(st)
	}
	m.out.push(m.events, fs.session, m.excess)
	if spent {
		st.flow = renewed(st)
	}
}

// refresh announces templates whose sampling evidence has just changed.
func (m *flowMessage) refresh(st *stream) {
	m.view.stream, m.defs, m.scopes = st, nil, nil // everything is stored by now
	ids := make([]uint16, 0, len(st.templates))
	for id := range st.templates {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		record, r, ok := m.live(id)
		if !ok {
			continue
		}
		caps := describe(record)
		m.addScopedSampling(&caps, id)
		if caps == r.caps {
			continue
		}
		r.caps, r.epoch = caps, m.out.epoch.Load()
		st.flow.revisions[id] = r
		e := m.event(id, r.n)
		e.capabilities = &caps
		m.add(e)
	}
}

// renewed starts a new session when revisions can no longer be tracked. The
// stored templates start again at 1 and are announced at their next refresh.
func renewed(st *stream) *flowStream {
	fs := newFlowStream()
	for id := range st.templates {
		old := st.flow.revisions[id]
		fs.revisions[id] = revision{n: 1, sequence: old.sequence, exported: old.exported, epoch: old.epoch - 1}
	}
	return fs
}
