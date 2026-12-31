package main

import (
	"bytes"
	"encoding/binary"
	"maps"
	"net/netip"
	"strconv"
	"time"

	nf "github.com/netsampler/goflow2/v2/decoders/netflow"
)

// This file maps decoded records to flow v1, see contracts/flow-v1. Values are
// nil when absent, or one of these words when present but not usable.
const (
	unknown     = "unknown"     // ambiguous or conflicting
	unsupported = "unsupported" // recognized, but not a form we can normalize
	supported   = "supported"
)

// elements lists every information element we look at, with its natural size.
// Shorter unsigned integers are valid, longer ones are not.
var elements = []struct {
	id    uint16
	width int
}{
	{1, 8}, {2, 8}, {85, 8}, {86, 8}, // octets and packets, delta and total
	{4, 1}, {7, 2}, {11, 2}, {10, 4}, {14, 4}, {58, 2}, {59, 2}, {60, 1}, {61, 1},
	{8, 4}, {12, 4}, {27, 16}, {28, 16}, // addresses, exact size
	{150, 4}, {151, 4}, {152, 8}, {153, 8}, // start and end times we use
	{21, 4}, {22, 4}, {154, 8}, {155, 8}, {156, 8}, {157, 8}, {158, 4}, {159, 4}, // and do not
	{225, 4}, {226, 4}, {227, 2}, {228, 2}, {281, 16}, {282, 16}, // post-NAT
	{34, 4}, {35, 1}, {304, 2}, {305, 4}, {306, 4}, // sampling we map
	{49, 1}, {50, 4}, {307, 4}, {308, 4}, {309, 4}, {310, 4}, {311, 8}, {396, 8}, {397, 8}, {398, 8}, {399, 8}, // and do not
	{48, 1}, {145, 2}, {149, 4}, {302, 8}, // what sampling applies to
}

const elementSlots = 64

// slots maps an element ID to its place in elements, plus one.
var slots = func() (t [400]uint8) {
	if len(elements) > elementSlots {
		panic("elementSlots is too small")
	}
	for i, e := range elements {
		t[e.id] = uint8(i + 1)
	}
	return
}()

func slot(id uint16) int {
	if int(id) >= len(slots) {
		return -1
	}
	return int(slots[id]) - 1
}

// fieldValues indexes the fields of one record that we may use.
type fieldValues [elementSlots]struct {
	b              []byte
	seen, conflict bool
}

func (v *fieldValues) read(fields []nf.DataField) {
	for _, f := range fields {
		i := slot(f.Type)
		if f.PenProvided || i < 0 {
			continue
		}
		b, _ := f.Value.([]byte)
		e := &v[i]
		if e.seen {
			e.conflict = e.conflict || !bytes.Equal(e.b, b)
			continue
		}
		e.b, e.seen = b, true
	}
}

func (v *fieldValues) seen(ids ...uint16) bool {
	for _, id := range ids {
		if v[slot(id)].seen {
			return true
		}
	}
	return false
}

// number returns nil, a uint64 or a status word.
func (v *fieldValues) number(id uint16) any {
	i := slot(id)
	e := &v[i]
	switch {
	case !e.seen:
		return nil
	case e.conflict:
		return unknown
	case len(e.b) == 0 || len(e.b) > elements[i].width || len(e.b) > 8:
		return unsupported
	}
	var n uint64
	for _, x := range e.b {
		n = n<<8 | uint64(x)
	}
	return n
}

func (v *fieldValues) counter(id uint16) any {
	n := v.number(id)
	if n, ok := n.(uint64); ok {
		return strconv.FormatUint(n, 10)
	}
	return n
}

func (v *fieldValues) vlan(id uint16) any {
	n := v.number(id)
	if n, ok := n.(uint64); ok && n > 4094 {
		return unknown
	}
	return n
}

func (v *fieldValues) address(id uint16) any {
	i := slot(id)
	e := &v[i]
	switch {
	case !e.seen:
		return nil
	case e.conflict:
		return unknown
	case len(e.b) != elements[i].width:
		return unsupported
	}
	a, _ := netip.AddrFromSlice(e.b)
	return a.String()
}

// addresses returns the family and both addresses. A template can carry fields
// for both families and leave one zero, so only nonzero addresses decide then.
func (v *fieldValues) addresses() (family, src, dst any) {
	has4, has6 := v.seen(8, 12), v.seen(27, 28)
	version := v.number(60)
	switch {
	case has4 && has6:
		used4 := nonzero(v[slot(8)].b) || nonzero(v[slot(12)].b)
		used6 := nonzero(v[slot(27)].b) || nonzero(v[slot(28)].b)
		switch {
		case used4 && !used6:
			family = uint64(4)
		case used6 && !used4:
			family = uint64(6)
		case !used4 && !used6 && version != nil:
			family = version
		default:
			family = unknown
		}
	case has4:
		family = uint64(4)
	case has6:
		family = uint64(6)
	default:
		family = version
	}
	if n, ok := family.(uint64); version != nil && version != family || ok && n != 4 && n != 6 {
		family = unknown
	}
	switch family {
	case uint64(4):
		return family, v.address(8), v.address(12)
	case uint64(6):
		return family, v.address(27), v.address(28)
	}
	if v.seen(8, 27) {
		src = unknown
	}
	if v.seen(12, 28) {
		dst = unknown
	}
	return family, src, dst
}

// moment returns nil, a time.Time or a status word.
func (v *fieldValues) moment(millis, seconds uint16, others ...uint16) any {
	ms, s := v.number(millis), v.number(seconds)
	switch ms := ms.(type) {
	case uint64:
		if s != nil && s != ms/1000 {
			return unknown
		}
		if ms > 253402300799999 { // the last millisecond of year 9999
			return unsupported
		}
		return time.UnixMilli(int64(ms)).UTC()
	case string:
		return ms
	}
	switch s := s.(type) {
	case uint64:
		return time.Unix(int64(s), 0).UTC()
	case string:
		return s
	}
	if v.seen(others...) {
		return unsupported
	}
	return nil
}

type flowValues struct {
	Start        any `json:"start_utc,omitempty"`
	End          any `json:"end_utc,omitempty"`
	Family       any `json:"family,omitempty"`
	Src          any `json:"src_addr,omitempty"`
	Dst          any `json:"dst_addr,omitempty"`
	SrcPort      any `json:"src_port,omitempty"`
	DstPort      any `json:"dst_port,omitempty"`
	Protocol     any `json:"protocol,omitempty"`
	Ingress      any `json:"ingress_interface,omitempty"`
	Egress       any `json:"egress_interface,omitempty"`
	IngressVLAN  any `json:"ingress_vlan,omitempty"`
	EgressVLAN   any `json:"egress_vlan,omitempty"`
	BytesDelta   any `json:"bytes_delta,omitempty"`
	PacketsDelta any `json:"packets_delta,omitempty"`
	BytesTotal   any `json:"bytes_total,omitempty"`
	PacketsTotal any `json:"packets_total,omitempty"`
	Direction    any `json:"direction,omitempty"`
	NAT          any `json:"nat_evidence,omitempty"`
	Sampling     any `json:"sampling,omitempty"`
}

// flow maps everything except sampling evidence from options records. It also
// returns the known start and end, zero if there is none.
func (v *fieldValues) flow() (f flowValues, start, end time.Time) {
	f.Start = v.moment(152, 150, 22, 154, 156, 158)
	f.End = v.moment(153, 151, 21, 155, 157, 159)
	start, _ = f.Start.(time.Time)
	end, _ = f.End.(time.Time)
	if !start.IsZero() && !end.IsZero() && end.Before(start) {
		f.Start, f.End = unknown, unknown
		start, end = time.Time{}, time.Time{}
	}
	f.Family, f.Src, f.Dst = v.addresses()
	f.SrcPort, f.DstPort, f.Protocol = v.number(7), v.number(11), v.number(4)
	f.Ingress, f.Egress = v.number(10), v.number(14)
	f.IngressVLAN, f.EgressVLAN = v.vlan(58), v.vlan(59)
	f.BytesDelta, f.PacketsDelta = v.counter(1), v.counter(2)
	f.BytesTotal, f.PacketsTotal = v.counter(85), v.counter(86)
	switch d := v.number(61).(type) {
	case uint64:
		f.Direction = unknown
		if d < 2 {
			f.Direction = [2]string{"ingress", "egress"}[d]
		}
	case string:
		f.Direction = d
	}
	if v.seen(natElements...) {
		f.NAT = "post_translation_fields"
	}
	if e, ok := v.sampling(); ok {
		f.Sampling = e.value("record")
	}
	return f, start, end
}

var (
	natElements        = []uint16{225, 226, 227, 228, 281, 282}
	mappedSampling     = []uint16{34, 35, 304, 305, 306}
	recognizedSampling = []uint16{49, 50, 307, 308, 309, 310, 311, 396, 397, 398, 399}
)

// samplingEvidence is what one record says about sampling.
type samplingEvidence struct {
	status string // set if unusable
	have   [5]bool
	number [5]uint32 // in the order of mappedSampling
}

type samplingValue struct {
	Source            string  `json:"source"`
	LegacyInterval    *uint32 `json:"legacy_interval,omitempty"`
	LegacyAlgorithm   *uint32 `json:"legacy_algorithm,omitempty"`
	SelectorAlgorithm *uint32 `json:"selector_algorithm,omitempty"`
	PacketInterval    *uint32 `json:"packet_interval,omitempty"`
	PacketSpace       *uint32 `json:"packet_space,omitempty"`
}

func (v *fieldValues) sampling() (e samplingEvidence, ok bool) {
	for i, id := range mappedSampling {
		switch n := v.number(id).(type) {
		case uint64:
			e.have[i], e.number[i] = true, uint32(n)
			ok = true
		case string:
			ok = true
			if e.status != unknown {
				e.status = n
			}
		}
	}
	if !ok && v.seen(recognizedSampling...) {
		return samplingEvidence{status: unsupported}, true
	}
	if e.status != "" {
		e = samplingEvidence{status: e.status}
	}
	return e, ok
}

func (e samplingEvidence) value(source string) any {
	if e.status != "" {
		return e.status
	}
	at := func(i int) *uint32 {
		if !e.have[i] {
			return nil
		}
		return &e.number[i]
	}
	return samplingValue{source, at(0), at(1), at(2), at(3), at(4)}
}

const maxSamplingScopes = 64 // per stream

// samplingScopes holds sampling evidence from options records, by scope.
type samplingScopes struct {
	scopes   map[string]samplingScope
	overflow time.Time // some evidence was not kept then, so none is conclusive
}

type samplingScope struct {
	conditions []condition
	evidence   samplingEvidence
	since      uint32 // export time from which this value holds
	received   time.Time
	template   uint16
	revision   uint32
}

// condition is one scope field. An element we cannot compare is zero.
type condition struct {
	element uint16
	value   uint64
}

func (s *samplingScopes) learn(r nf.OptionsDataRecord, t *storedTemplate, exported uint32, now time.Time) {
	var options fieldValues
	options.read(r.OptionsValues)
	evidence, ok := options.sampling()
	if !ok {
		return
	}
	scope := samplingScope{evidence: evidence, since: exported, received: now, template: t.id, revision: t.revision}
	for _, f := range r.ScopesValues {
		var v fieldValues
		v.read([]nf.DataField{f})
		c := condition{}
		switch f.Type {
		case 10, 14, 48, 145, 149, 302:
			if n, ok := v.numberIfSeen(f.Type); ok {
				c = condition{f.Type, n}
			}
		}
		scope.conditions = append(scope.conditions, c)
	}
	// A selector named beside the values limits them just as a scope does.
	for _, id := range []uint16{48, 302} {
		if n, ok := options.numberIfSeen(id); ok {
			scope.conditions = append(scope.conditions, condition{id, n})
		} else if options.seen(id) {
			scope.conditions = append(scope.conditions, condition{})
		}
	}
	key := make([]byte, 0, 32)
	for _, c := range scope.conditions {
		key = binary.BigEndian.AppendUint64(binary.BigEndian.AppendUint16(key, c.element), c.value)
	}
	old, exists := s.scopes[string(key)]
	if exists && old.evidence == evidence {
		scope.since = old.since
	}
	if !exists && len(s.scopes) >= maxSamplingScopes {
		s.overflow = now
		return
	}
	if s.scopes == nil {
		s.scopes = make(map[string]samplingScope)
	}
	s.scopes[string(key)] = scope
}

// expire forgets evidence that was not repeated in time.
func (s *samplingScopes) expire(now time.Time) {
	for key, scope := range s.scopes {
		if now.Sub(scope.received) > templateLifetime {
			delete(s.scopes, key)
		}
	}
	if now.Sub(s.overflow) > templateLifetime {
		s.overflow = time.Time{}
	}
}

func (v *fieldValues) numberIfSeen(id uint16) (uint64, bool) {
	n, ok := v.number(id).(uint64)
	return n, ok
}

// lookup finds the evidence that applies to a record or template. The match
// function compares elements that depend on it. Anything short of a clear and
// single answer is unknown.
func (st *stream) lookup(domain uint32, id uint16, now time.Time, match func(condition) (matches, certain bool)) (found samplingEvidence, since uint32, ok bool) {
	if !st.sampling.overflow.IsZero() {
		return samplingEvidence{status: unknown}, 0, true
	}
next:
	for _, s := range st.sampling.scopes {
		certain := true
		for _, c := range s.conditions {
			var matches, sure bool
			switch c.element {
			case 0:
				matches = true
			case 149:
				matches, sure = c.value == uint64(domain), true
			case 145:
				matches, sure = c.value == uint64(id), true
			default:
				matches, sure = match(c)
			}
			if sure && !matches {
				continue next
			}
			certain = certain && sure
		}
		t := st.templates[s.template]
		current := t != nil && t.revision == s.revision && now.Sub(t.received) <= templateLifetime && now.Sub(s.received) <= templateLifetime
		if !certain || !current || len(s.conditions) == 0 || ok && found != s.evidence {
			return samplingEvidence{status: unknown}, 0, true
		}
		found, since, ok = s.evidence, max(since, s.since), true
	}
	return
}

// snapshot is what was last announced about a template revision.
type snapshot struct {
	sent     bool
	sampling string
	lost     uint64 // value of flowOutput.lostSnapshots at the time

	// Fixed properties of the template, filled in on first use.
	kind   string
	fields map[string]string
	has    [elementSlots]bool
}

type capabilities struct {
	Kind   string            `json:"template_kind"`
	Fields map[string]string `json:"fields"`
}

// templateFields describes what a template can provide by itself.
func templateFields(record any) (kind string, fields map[string]string, has [elementSlots]bool) {
	fields = make(map[string]string)
	usable := [elementSlots]bool{}
	add := func(list []nf.Field) {
		for _, f := range list {
			i := slot(f.Type)
			if f.PenProvided || i < 0 {
				continue
			}
			has[i] = true
			width := elements[i].width
			fits := int(f.Length) <= width && f.Length > 0
			if width == 16 || f.Type == 8 || f.Type == 12 {
				fits = int(f.Length) == width
			}
			usable[i] = usable[i] || fits || f.Length == variableLength
		}
	}
	any := func(set [elementSlots]bool, ids []uint16) bool {
		for _, id := range ids {
			if set[slot(id)] {
				return true
			}
		}
		return false
	}
	set := func(name string, mapped []uint16, others ...uint16) {
		if any(usable, mapped) {
			fields[name] = supported
		} else if any(has, mapped) || any(has, others) {
			fields[name] = unsupported
		}
	}
	kind = "data"
	switch r := record.(type) {
	case nf.IPFIXOptionsTemplateRecord:
		kind = "options"
		add(r.Options)
		set("sampling", mappedSampling, recognizedSampling...)
		return
	case nf.TemplateRecord:
		add(r.Fields)
	}
	set("start_utc", []uint16{150, 152}, 22, 154, 156, 158)
	set("end_utc", []uint16{151, 153}, 21, 155, 157, 159)
	set("family", []uint16{60, 8, 12, 27, 28})
	set("src_addr", []uint16{8, 27})
	set("dst_addr", []uint16{12, 28})
	for name, id := range map[string]uint16{
		"src_port": 7, "dst_port": 11, "protocol": 4, "ingress_interface": 10, "egress_interface": 14,
		"ingress_vlan": 58, "egress_vlan": 59, "bytes_delta": 1, "packets_delta": 2,
		"bytes_total": 85, "packets_total": 86, "direction": 61,
	} {
		set(name, []uint16{id})
	}
	if any(has, natElements) {
		fields["nat_evidence"] = supported
	}
	set("sampling", mappedSampling, recognizedSampling...)
	return
}

type decodedSet struct {
	index    int
	template *storedTemplate   // for data
	defined  []*storedTemplate // for templates
	set      any
}

// envelope is shared by the rows of one message and template.
type envelope struct {
	Schema   string `json:"schema"`
	Kind     string `json:"kind"`
	Exporter string `json:"exporter_id"`
	Session  string `json:"session_id"`
	Domain   uint32 `json:"observation_domain"`
	Template uint16 `json:"template_id"`
	Revision uint32 `json:"template_revision"`
	Exported string `json:"export_utc"`
	Received string `json:"received_utc"`
	Sequence uint32 `json:"sequence"`
}

type row struct {
	envelope
	SetIndex     any           `json:"set_index,omitempty"`
	RecordIndex  any           `json:"record_index,omitempty"`
	Flow         *flowValues   `json:"flow,omitempty"`
	Capabilities *capabilities `json:"capabilities,omitempty"`

	expires time.Time
}

// emit queues the rows of a message that has been counted and committed. The
// stream is nil when it is uncertain which exporter process sent it.
func (o *flowOutput) emit(m *messageTemplates, st *stream, sets []decodedSet) {
	if st != nil && st.session == "" {
		st.session = newSession()
	}
	exported := time.Unix(int64(m.exported), 0).UTC()
	row := func(kind string, t *storedTemplate) *row {
		return &row{envelope: envelope{
			Schema: "flow-v1", Kind: kind, Exporter: o.exporter, Session: st.session,
			Domain: m.key.domain, Template: t.id, Revision: t.revision,
			Exported: exported.Format(time.RFC3339), Received: m.now.UTC().Format(time.RFC3339Nano),
			Sequence: m.sequence,
		}, expires: m.now.Add(queueLifetime)}
	}
	announce := func(t *storedTemplate) {
		if t == nil || t.revision == 0 || m.late {
			return
		}
		if t.snapshot.fields == nil {
			t.snapshot.kind, t.snapshot.fields, t.snapshot.has = templateFields(t.record)
		}
		sampling := st.templateSampling(m.key.domain, t, m.now)
		lost := o.lostSnapshots.Load()
		if t.snapshot.sent && t.snapshot.sampling == sampling && t.snapshot.lost == lost {
			return
		}
		r := row("capabilities", t)
		fields := maps.Clone(t.snapshot.fields)
		if sampling != "" {
			fields["sampling"] = sampling
		}
		r.Capabilities = &capabilities{t.snapshot.kind, fields}
		if o.push(r) {
			t.snapshot.sent, t.snapshot.sampling, t.snapshot.lost = true, sampling, lost
		}
	}
	for _, d := range sets {
		switch fs := d.set.(type) {
		case nf.TemplateFlowSet, nf.IPFIXOptionsTemplateFlowSet:
			if st == nil {
				continue
			}
			for _, t := range d.defined {
				announce(t)
			}
		case nf.OptionsDataFlowSet:
			if st == nil || m.late || d.template.revision == 0 {
				continue
			}
			announce(d.template)
			for _, r := range fs.Records {
				st.sampling.learn(r, d.template, m.exported, m.now)
			}
		case nf.DataFlowSet:
			// A delayed message may predate the layout we now hold for its ID.
			if st == nil || d.template.revision == 0 || m.older && m.exported <= d.template.defined {
				o.withheld.Add(uint64(len(fs.Records)))
				continue
			}
			announce(d.template)
			base := row("flow", d.template)
			for i, record := range fs.Records {
				if o.full() {
					o.queueFull.Add(uint64(len(fs.Records) - i))
					break
				}
				var v fieldValues
				v.read(record.Values)
				f, start, end := v.flow()
				observed := end
				if observed.IsZero() {
					observed = start
				}
				if observed.IsZero() {
					observed = exported
				}
				if age := m.now.Sub(observed); age > o.retention || age < -maxFuture {
					o.outdated.Add(1)
					continue
				}
				if f == (flowValues{}) {
					o.unmapped.Add(1)
					continue
				}
				if f.Sampling == nil {
					if start.IsZero() {
						start = observed
					}
					f.Sampling = st.recordSampling(m, d.template, &v, start)
				}
				r := *base
				r.SetIndex, r.RecordIndex, r.Flow = d.index, i, f.formatted()
				if expires := observed.Add(o.retention); expires.Before(r.expires) {
					r.expires = expires
				}
				o.push(&r)
			}
		}
	}
}

func (f flowValues) formatted() *flowValues {
	for _, t := range []*any{&f.Start, &f.End} {
		if v, ok := (*t).(time.Time); ok {
			*t = v.Format(time.RFC3339Nano)
		}
	}
	return &f
}

func (st *stream) recordSampling(m *messageTemplates, t *storedTemplate, v *fieldValues, start time.Time) any {
	e, since, ok := st.lookup(m.key.domain, t.id, m.now, func(c condition) (bool, bool) {
		n, ok := v.numberIfSeen(c.element)
		return n == c.value, ok
	})
	if !ok {
		return nil
	}
	if m.late || start.Unix() < int64(since) {
		return unknown
	}
	return e.value("options")
}

// templateSampling is the sampling capability, empty if there is no evidence.
func (st *stream) templateSampling(domain uint32, t *storedTemplate, now time.Time) string {
	if own := t.snapshot.fields["sampling"]; own != "" {
		return own
	}
	if _, ok := t.record.(nf.IPFIXOptionsTemplateRecord); ok || len(st.sampling.scopes) == 0 && st.sampling.overflow.IsZero() {
		return ""
	}
	status := ""
	e, _, ok := st.lookup(domain, t.id, now, func(c condition) (bool, bool) {
		return true, t.snapshot.has[slot(c.element)]
	})
	if ok {
		if status = e.status; status == "" {
			status = supported
		}
	}
	return status
}
