package main

import (
	"encoding/binary"
	"maps"
	"time"

	nf "github.com/netsampler/goflow2/v2/decoders/netflow"
)

// Hard limits on state kept for the one configured exporter. Together they
// bound memory whatever the sender does. See collector/README.md.
const (
	maxStreams        = 64  // source port and observation domain pairs
	maxTemplates      = 128 // per stream
	maxTemplateFields = 512 // scope and option fields included
	templateLifetime  = 30 * time.Minute
	sweepInterval     = time.Minute

	// Restart detection. UDP reordering moves a sequence number back by a few
	// records and an export time by a few seconds. Beyond these it is a restart.
	reorderRecords = 4096
	reorderSeconds = 60
)

type streamKey struct {
	port   uint16
	domain uint32
}

type storedTemplate struct {
	value   any
	defined time.Time // last received, controls expiry
	used    uint64    // last received or used to decode, controls eviction
}

// stream holds the templates of one observation domain on one source port.
// Template IDs have no meaning outside it.
type stream struct {
	templates map[uint16]*storedTemplate
	sequence  uint32
	exported  uint32
	used      uint64
}

type store struct {
	streams map[streamKey]*stream
	tick    uint64
	swept   time.Time
}

// message is the decoder's view of the store for one datagram. Changes are
// made on a copy, so a datagram that turns out to be invalid leaves no trace.
// The decoder only calls AddTemplate and GetTemplate.
type message struct {
	nf.NetFlowTemplateSystem
	store     *store
	key       streamKey
	now       time.Time
	sequence  uint32
	exported  uint32
	restarted bool
	templates map[uint16]*storedTemplate
	copied    bool
}

// begin expects a datagram that has passed framed.
func (s *store) begin(p []byte, port uint16, now time.Time) *message {
	if now.Sub(s.swept) >= sweepInterval {
		s.sweep(now)
	}
	s.tick++
	be := binary.BigEndian
	m := &message{
		store:    s,
		key:      streamKey{port, be.Uint32(p[12:])},
		now:      now,
		exported: be.Uint32(p[4:]),
		sequence: be.Uint32(p[8:]),
	}
	if st := s.streams[m.key]; st != nil {
		m.restarted = st.restarted(m.sequence, m.exported)
		if !m.restarted {
			m.templates = st.templates
		}
	}
	return m
}

// restarted reports whether a header shows that the exporter process started
// again on the same port, which makes its earlier template IDs meaningless.
func (st *stream) restarted(sequence, exported uint32) bool {
	if sequence >= st.sequence || sequence >= reorderRecords {
		return false
	}
	if sequence-st.sequence < 1<<20 { // the counter wrapped
		return false
	}
	return st.sequence-sequence > reorderRecords ||
		exported > st.exported || st.exported-exported > reorderSeconds
}

func (m *message) GetTemplate(_ uint16, _ uint32, id uint16) (any, error) {
	t := m.templates[id]
	if t == nil || expired(t, m.now) {
		return nil, nf.ErrorTemplateNotFound
	}
	m.store.tick++
	t.used = m.store.tick
	return t.value, nil
}

func (m *message) AddTemplate(_ uint16, _ uint32, id uint16, value any) error {
	if id < 256 {
		return nil // set padding or a reserved ID, never usable for data
	}
	if !m.copied {
		m.copied = true
		m.templates = maps.Clone(m.templates)
		if m.templates == nil {
			m.templates = make(map[uint16]*storedTemplate)
		}
	}
	// The old definition is obsolete even if the new one is unusable.
	delete(m.templates, id)
	if !usable(value) {
		return nil
	}
	if len(m.templates) >= maxTemplates {
		evict(m.templates, func(t *storedTemplate) uint64 { return t.used })
	}
	m.store.tick++
	m.templates[id] = &storedTemplate{value: value, defined: m.now, used: m.store.tick}
	return nil
}

// commit keeps the outcome of a datagram that decoded.
func (m *message) commit() {
	s := m.store
	st := s.streams[m.key]
	if len(m.templates) == 0 {
		// Without templates there is nothing to remember, so datagrams with
		// unknown data cannot push out streams that are in use.
		delete(s.streams, m.key)
		return
	}
	if st == nil {
		if s.streams == nil {
			s.streams = make(map[streamKey]*stream)
		}
		if len(s.streams) >= maxStreams {
			evict(s.streams, func(st *stream) uint64 { return st.used })
		}
		st = &stream{sequence: m.sequence, exported: m.exported}
		s.streams[m.key] = st
	}
	st.templates = m.templates
	st.used = s.tick
	if m.restarted || m.sequence-st.sequence < 1<<31 {
		st.sequence, st.exported = m.sequence, m.exported
	}
}

func (s *store) sweep(now time.Time) {
	s.swept = now
	for key, st := range s.streams {
		maps.DeleteFunc(st.templates, func(_ uint16, t *storedTemplate) bool { return expired(t, now) })
		if len(st.templates) == 0 {
			delete(s.streams, key)
		}
	}
}

func expired(t *storedTemplate, now time.Time) bool {
	return now.Sub(t.defined) > templateLifetime
}

// evict removes the least recently used entry.
func evict[K comparable, V any](m map[K]V, used func(V) uint64) {
	var oldest K
	lowest := ^uint64(0)
	for k, v := range m {
		if u := used(v); u < lowest {
			oldest, lowest = k, u
		}
	}
	delete(m, oldest)
}

// usable refuses templates that are empty, very large, or that would expand
// to far more decoded fields than there are bytes in the data. The decoder
// allocates every field of every record, including zero-length ones.
func usable(value any) bool {
	var fields, size int
	count := func(list []nf.Field) {
		fields += len(list)
		for _, f := range list {
			if f.Length == 0xffff {
				size++ // variable length, at least its length byte
			} else {
				size += int(f.Length)
			}
		}
	}
	switch t := value.(type) {
	case nf.TemplateRecord:
		count(t.Fields)
	case nf.IPFIXOptionsTemplateRecord:
		count(t.Scopes)
		count(t.Options)
	}
	return fields > 0 && fields <= maxTemplateFields && fields <= 4*size
}
