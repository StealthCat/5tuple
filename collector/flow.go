package main

import (
	"encoding/binary"
	"net/netip"
	"strconv"
	"time"

	nf "github.com/netsampler/goflow2/v2/decoders/netflow"
)

// Normalization to flow v1 (contracts/flow-v1). Nothing here runs unless the
// optional flow output is enabled.

// evidence says what is known about a field. The zero value is omitted.
type evidence uint8

const (
	absent evidence = iota
	observed
	unknown
	unsupported
)

func (e evidence) String() string {
	return [...]string{"absent", "supported", "unknown", "unsupported"}[e]
}

const (
	fStart = iota
	fEnd
	fFamily
	fSrcAddr
	fDstAddr
	fSrcPort
	fDstPort
	fProtocol
	fIngressInterface
	fEgressInterface
	fIngressVLAN
	fEgressVLAN
	fBytesDelta
	fPacketsDelta
	fBytesTotal
	fPacketsTotal
	fDirection
	fNAT
	fSampling
	flowFields
)

var flowNames = [flowFields]string{
	"start_utc", "end_utc", "family", "src_addr", "dst_addr", "src_port", "dst_port", "protocol",
	"ingress_interface", "egress_interface", "ingress_vlan", "egress_vlan",
	"bytes_delta", "packets_delta", "bytes_total", "packets_total", "direction", "nat_evidence", "sampling",
}

// number is an unsigned value and what is known about it.
type number struct {
	v     uint64
	state evidence
}

// put adds one more reading. Readings that disagree leave the value unknown.
func (n *number) put(b number) {
	if n.state == absent {
		*n = b
	} else if *n != b {
		*n = number{state: unknown}
	}
}

// Sampling values in schema order. The mask says which are present.
var samplingNames = [5]string{"legacy_interval", "legacy_algorithm", "selector_algorithm", "packet_interval", "packet_space"}

type sampling struct {
	options bool // from options data rather than the record itself
	mask    uint8
	v       [5]uint32
}

type flow struct {
	n        [flowFields]number // times are milliseconds since 1970
	src, dst netip.Addr
	sampling sampling
}

// unsignedField lists the plain unsigned elements: flow field and full size.
func unsignedField(element uint16) (field, size int) {
	switch element {
	case 1:
		return fBytesDelta, 8
	case 2:
		return fPacketsDelta, 8
	case 85:
		return fBytesTotal, 8
	case 86:
		return fPacketsTotal, 8
	case 4:
		return fProtocol, 1
	case 7:
		return fSrcPort, 2
	case 11:
		return fDstPort, 2
	case 10:
		return fIngressInterface, 4
	case 14:
		return fEgressInterface, 4
	case 58:
		return fIngressVLAN, 2
	case 59:
		return fEgressVLAN, 2
	case 61:
		return fDirection, 1
	}
	return -1, 0
}

// timeField lists timestamps. A zero size is a form flow v1 cannot carry:
// uptime, microseconds, nanoseconds and deltas.
func timeField(element uint16) (field, size int) {
	switch element {
	case 150:
		return fStart, 4
	case 151:
		return fEnd, 4
	case 152:
		return fStart, 8
	case 153:
		return fEnd, 8
	case 22, 154, 156, 158:
		return fStart, 0
	case 21, 155, 157, 159:
		return fEnd, 0
	}
	return -1, 0
}

// samplingField lists sampling evidence. A zero size is a recognized method
// that flow v1 has no field for.
func samplingField(element uint16) (index, size int) {
	switch element {
	case 34:
		return 0, 4
	case 35:
		return 1, 1
	case 304:
		return 2, 2
	case 305:
		return 3, 4
	case 306:
		return 4, 4
	case 48, 49, 50, 307, 308, 309, 310, 311, 396, 397, 398, 399:
		return 0, 0
	}
	return -1, 0
}

func natField(element uint16) bool {
	return element >= 225 && element <= 228 || element == 281 || element == 282
}

// unsigned reads a possibly shortened integer, RFC 7011 section 6.2.
func unsigned(b []byte, size int) number {
	if len(b) == 0 || len(b) > size {
		return number{state: unsupported}
	}
	var v uint64
	for _, x := range b {
		v = v<<8 | uint64(x)
	}
	return number{v, observed}
}

// Last millisecond that RFC 3339 can write.
const maxMillis = 253402300799999

type ipField struct {
	a     netip.Addr
	state evidence
}

func (a *ipField) put(b []byte, size int) {
	next := ipField{state: unsupported}
	if len(b) == size {
		ip, _ := netip.AddrFromSlice(b)
		next = ipField{ip, observed}
	}
	if a.state == absent {
		*a = next
	} else if *a != next {
		*a = ipField{state: unknown}
	}
}

// normalize maps one ordinary Data Record. Enterprise fields are ignored even
// when their numbers match standard ones.
func normalize(values []nf.DataField) flow {
	var f flow
	var seconds, millis [2]number
	var otherTime [2]bool
	var version number
	var v4, v6 [2]ipField
	for _, d := range values {
		if d.PenProvided {
			continue
		}
		b, _ := d.Value.([]byte)
		if i, size := unsignedField(d.Type); i >= 0 {
			f.n[i].put(unsigned(b, size))
			continue
		}
		if i, size := timeField(d.Type); i >= 0 {
			switch {
			case size == 0:
				otherTime[i] = true
			case len(b) != size:
				otherTime[i] = true // time types have no shortened form
			case size == 4:
				seconds[i].put(number{uint64(binary.BigEndian.Uint32(b)), observed})
			default:
				ms := number{binary.BigEndian.Uint64(b), observed}
				if ms.v > maxMillis {
					ms = number{state: unknown}
				}
				millis[i].put(ms)
			}
			continue
		}
		switch d.Type {
		case 60:
			version.put(unsigned(b, 1))
		case 8:
			v4[0].put(b, 4)
		case 12:
			v4[1].put(b, 4)
		case 27:
			v6[0].put(b, 16)
		case 28:
			v6[1].put(b, 16)
		default:
			if natField(d.Type) {
				f.n[fNAT].state = observed
			}
		}
	}
	for i := range 2 {
		f.n[fStart+i] = timestamp(seconds[i], millis[i], otherTime[i])
	}
	if s, e := &f.n[fStart], &f.n[fEnd]; s.state == observed && e.state == observed && e.v < s.v {
		*s, *e = number{state: unknown}, number{state: unknown}
	}
	for _, i := range []int{fIngressVLAN, fEgressVLAN} {
		if f.n[i].v > 4094 {
			f.n[i] = number{state: unknown}
		}
	}
	if f.n[fDirection].v > 1 {
		f.n[fDirection] = number{state: unknown}
	}
	f.setAddresses(version, v4, v6)
	f.sampling, f.n[fSampling].state = samplingValues(values)
	return f
}

func timestamp(seconds, millis number, other bool) number {
	switch {
	case seconds.state == unknown || millis.state == unknown:
		return number{state: unknown}
	case millis.state == observed:
		if seconds.state == observed && millis.v/1000 != seconds.v {
			return number{state: unknown}
		}
		return millis
	case seconds.state == observed:
		return number{seconds.v * 1000, observed}
	case other:
		return number{state: unsupported}
	}
	return number{}
}

// setAddresses picks one family. Some exporters send both and zero the unused
// one, which is only clear when the IP version is present too.
func (f *flow) setAddresses(version number, v4, v6 [2]ipField) {
	has4 := v4[0].state != absent || v4[1].state != absent
	has6 := v6[0].state != absent || v6[1].state != absent
	filler := func(pair [2]ipField) bool {
		for _, a := range pair {
			if a.state != absent && (a.state != observed || !a.a.IsUnspecified()) {
				return false
			}
		}
		return true
	}
	family, use := number{state: unknown}, [2]ipField{}
	switch {
	case version.state == absent && !has4 && !has6:
		return
	case version.state == absent && has4 != has6:
		family, use = number{4, observed}, v4
		if has6 {
			family, use = number{6, observed}, v6
		}
	case version == number{4, observed} && (!has6 || has4 && filler(v6)):
		family, use = version, v4
	case version == number{6, observed} && (!has4 || has6 && filler(v4)):
		family, use = version, v6
	default:
		if version.state == unsupported || version.state == observed && version.v != 4 && version.v != 6 {
			family.state = unsupported
		}
		for i := range use {
			if v4[i].state != absent || v6[i].state != absent {
				use[i].state = unknown
			}
		}
	}
	f.n[fFamily] = family
	f.src, f.n[fSrcAddr].state = use[0].a, use[0].state
	f.dst, f.n[fDstAddr].state = use[1].a, use[1].state
}

// samplingValues reads sampling evidence from a record or an options record.
func samplingValues(values []nf.DataField) (sampling, evidence) {
	var s sampling
	var n [5]number
	state := absent
	for _, d := range values {
		if d.PenProvided {
			continue
		}
		i, size := samplingField(d.Type)
		if i < 0 {
			continue
		}
		b, _ := d.Value.([]byte)
		if v := unsigned(b, size); v.state == observed {
			n[i].put(v)
		} else if state == absent {
			state = unsupported
		}
	}
	for i, v := range n {
		switch v.state {
		case unknown:
			return sampling{}, unknown
		case observed:
			s.mask |= 1 << i
			s.v[i] = uint32(v.v)
			state = observed
		}
	}
	return s, state
}

func (f *flow) empty() bool {
	for _, n := range f.n {
		if n.state != absent {
			return false
		}
	}
	return true
}

// observedAt is the flow's end, else its start, else the export time.
func (f *flow) observedAt(exported uint32) time.Time {
	for _, i := range []int{fEnd, fStart} {
		if f.n[i].state == observed {
			return time.UnixMilli(int64(f.n[i].v))
		}
	}
	return time.Unix(int64(exported), 0)
}

// capabilities says which fields a template can provide.
type capabilities struct {
	options bool
	fields  [flowFields]evidence
}

func describe(record any) capabilities {
	var c capabilities
	set := func(i int, ok bool) {
		if ok {
			c.fields[i] = observed
		} else if c.fields[i] == absent {
			c.fields[i] = unsupported
		}
	}
	fits := func(f nf.Field, size int) bool {
		return size > 0 && f.Length > 0 && (int(f.Length) <= size || f.Length == variableLength)
	}
	var fields []nf.Field
	switch t := record.(type) {
	case nf.TemplateRecord:
		fields = t.Fields
	case nf.IPFIXOptionsTemplateRecord:
		fields, c.options = t.Options, true
	}
	for _, f := range fields {
		if f.PenProvided {
			continue
		}
		if i, size := samplingField(f.Type); i >= 0 {
			set(fSampling, fits(f, size))
		}
		if c.options {
			continue
		}
		if i, size := unsignedField(f.Type); i >= 0 {
			set(i, fits(f, size))
		} else if i, size := timeField(f.Type); i >= 0 {
			set(i, size > 0 && (int(f.Length) == size || f.Length == variableLength))
		}
		sized := func(size uint16) bool { return f.Length == size || f.Length == variableLength }
		switch f.Type {
		case 60:
			set(fFamily, fits(f, 1))
		case 8, 27:
			ok := sized(4)
			if f.Type == 27 {
				ok = sized(16)
			}
			set(fSrcAddr, ok)
			set(fFamily, true)
		case 12, 28:
			ok := sized(4)
			if f.Type == 28 {
				ok = sized(16)
			}
			set(fDstAddr, ok)
			set(fFamily, true)
		default:
			if natField(f.Type) {
				set(fNAT, true)
			}
		}
	}
	return c
}

// event is one flow v1 row before encoding.
type event struct {
	session          string
	domain           uint32
	sequence         uint32
	exported         uint32
	received         time.Time
	expires          time.Time // must not be kept or sent from then on
	template         uint16
	revision         uint32
	setIndex, record uint16
	capabilities     *capabilities // nil for a flow
	flow             flow
}

// appendJSON writes one line. Every string is a fixed word, a hex token or a
// formatted address or time, so nothing needs escaping.
func (e *event) appendJSON(b []byte, exporter string) []byte {
	kind := "flow"
	if e.capabilities != nil {
		kind = "capabilities"
	}
	b = append(b, `{"schema":"flow-v1","kind":"`...)
	b = append(b, kind...)
	b = append(b, `","exporter_id":"`...)
	b = append(b, exporter...)
	b = append(b, `","session_id":"`...)
	b = append(b, e.session...)
	b = append(b, `","observation_domain":`...)
	b = strconv.AppendUint(b, uint64(e.domain), 10)
	b = append(b, `,"template_id":`...)
	b = strconv.AppendUint(b, uint64(e.template), 10)
	b = append(b, `,"template_revision":`...)
	b = strconv.AppendUint(b, uint64(e.revision), 10)
	b = append(b, `,"export_utc":"`...)
	b = time.Unix(int64(e.exported), 0).UTC().AppendFormat(b, "2006-01-02T15:04:05Z")
	b = append(b, `","received_utc":"`...)
	b = e.received.UTC().AppendFormat(b, "2006-01-02T15:04:05.999999999Z")
	b = append(b, `","sequence":`...)
	b = strconv.AppendUint(b, uint64(e.sequence), 10)
	if c := e.capabilities; c != nil {
		b = append(b, `,"capabilities":{"template_kind":"`...)
		if c.options {
			b = append(b, "options"...)
		} else {
			b = append(b, "data"...)
		}
		b = append(b, `","fields":{`...)
		first := true
		for i, state := range c.fields {
			if state != absent {
				b = appendKey(b, flowNames[i], &first)
				b = appendWord(b, state.String())
			}
		}
		return append(b, "}}}\n"...)
	}
	b = append(b, `,"set_index":`...)
	b = strconv.AppendUint(b, uint64(e.setIndex), 10)
	b = append(b, `,"record_index":`...)
	b = strconv.AppendUint(b, uint64(e.record), 10)
	b = append(b, `,"flow":{`...)
	first := true
	for i, n := range e.flow.n {
		if n.state == absent {
			continue
		}
		b = appendKey(b, flowNames[i], &first)
		if n.state != observed {
			b = appendWord(b, n.state.String())
			continue
		}
		switch i {
		case fStart, fEnd:
			b = append(b, '"')
			b = time.UnixMilli(int64(n.v)).UTC().AppendFormat(b, "2006-01-02T15:04:05.999Z")
			b = append(b, '"')
		case fSrcAddr:
			b = appendWord(b, e.flow.src.String())
		case fDstAddr:
			b = appendWord(b, e.flow.dst.String())
		case fBytesDelta, fPacketsDelta, fBytesTotal, fPacketsTotal:
			b = append(b, '"')
			b = strconv.AppendUint(b, n.v, 10)
			b = append(b, '"')
		case fDirection:
			b = appendWord(b, [2]string{"ingress", "egress"}[n.v])
		case fNAT:
			b = appendWord(b, "post_translation_fields")
		case fSampling:
			s, source := e.flow.sampling, "record"
			if s.options {
				source = "options"
			}
			b = append(b, `{"source":`...)
			b = appendWord(b, source)
			for j, name := range samplingNames {
				if s.mask&(1<<j) != 0 {
					more := false
					b = appendKey(b, name, &more)
					b = strconv.AppendUint(b, uint64(s.v[j]), 10)
				}
			}
			b = append(b, '}')
		default:
			b = strconv.AppendUint(b, n.v, 10)
		}
	}
	return append(b, "}}\n"...)
}

func appendKey(b []byte, key string, first *bool) []byte {
	if !*first {
		b = append(b, ',')
	}
	*first = false
	return append(appendWord(b, key), ':')
}

func appendWord(b []byte, s string) []byte {
	b = append(b, '"')
	b = append(b, s...)
	return append(b, '"')
}
