package main

import (
	"time"

	nf "github.com/netsampler/goflow2/v2/decoders/netflow"
)

const (
	// Together these cap retained template state at 32*256*256 fields of
	// 12 bytes, about 25 MB plus map overhead.
	maxStreams   = 32
	maxTemplates = 256 // per stream
	maxFields    = 256 // per template

	// A template not received again within its lifetime is dropped, even while
	// data keeps arriving. Common exporters resend at least every 30 minutes.
	templateLifetime = 90 * time.Minute
	streamIdle       = 30 * time.Minute

	// UDP reordering moves a sequence number back by a few records and an
	// export time by a few seconds. Beyond that, continuity is uncertain.
	reorderRecords = 4096
	reorderSeconds = 60
)

// A stream is one observation domain within one UDP source port's transport
// session. Template IDs have no meaning outside it.
type streamKey struct {
	port   uint16
	domain uint32
}

type stream struct {
	templates map[uint16]*storedTemplate
	seen      time.Time
	resetAt   time.Time // keep a short export-time fence across a detected reset
	resetTime uint32
	used      uint64
	sequence  uint32
	exported  uint32
	flow      *flowStream // nil unless the flow output is on
}

type storedTemplate struct {
	record   any
	received time.Time
	used     uint64
}

// templateStore holds bounded template state for the one allowed exporter.
// The clock counts operations, giving a strict order for eviction.
type templateStore struct {
	streams map[streamKey]*stream
	clock   uint64
}

func (s *templateStore) tick() uint64 {
	s.clock++
	return s.clock
}

// expire releases state that lookups would already refuse to use.
func (s *templateStore) expire(now time.Time) {
	for key, st := range s.streams {
		for id, t := range st.templates {
			if now.Sub(t.received) > templateLifetime {
				delete(st.templates, id)
			}
		}
		if (len(st.templates) == 0 && now.Sub(st.resetAt) > reorderSeconds*time.Second) || now.Sub(st.seen) > streamIdle {
			delete(s.streams, key)
		}
	}
}

// begin returns the template view for one message. Nothing it learns is kept
// until commit, so a message that turns out to be malformed changes nothing.
func (s *templateStore) begin(key streamKey, sequence, exported uint32, now time.Time) *messageTemplates {
	m := &messageTemplates{store: s, key: key, sequence: sequence, exported: exported, now: now}
	st := s.streams[key]
	if st == nil || now.Sub(st.seen) > streamIdle {
		return m
	}
	// A delayed pre-restart announcement can have a larger sequence number.
	if !st.resetAt.IsZero() && now.Sub(st.resetAt) <= reorderSeconds*time.Second && exported < st.resetTime && st.resetTime-exported <= reorderSeconds {
		m.late = true
		return m
	}
	if st.restarted(sequence, exported) {
		// The stored templates cannot be trusted. Unless the message is clearly
		// newer, it may also be a delayed one, so neither can its own.
		m.reset = true
		m.late = exported <= st.exported && st.exported-exported <= reorderSeconds
		return m
	}
	m.late = st.late(sequence, exported)
	m.stream = st
	return m
}

// restarted reports whether a header leaves it uncertain that the exporter
// process is still the one that sent the stored templates. Undecoded data is
// visible in the counts, data decoded with an obsolete layout is not.
func (st *stream) restarted(sequence, exported uint32) bool {
	if sequence >= st.sequence || sequence-st.sequence < 1<<20 {
		return false // moved forward, perhaps with loss or a counter wrap
	}
	if st.sequence-sequence > reorderRecords {
		return true
	}
	// A short step back is reordering, unless a fresh counter came later.
	return sequence < reorderRecords &&
		(exported > st.exported || st.exported-exported > reorderSeconds)
}

// late reports whether a message was sent before the newest one seen.
// Template-only messages can share a sequence number, so then time decides.
func (st *stream) late(sequence, exported uint32) bool {
	if exported > st.exported || st.exported-exported > reorderSeconds {
		return false
	}
	return int32(sequence-st.sequence) < 0 ||
		sequence == st.sequence && exported < st.exported
}

// messageTemplates is the decoder's template system for a single message.
// The decoder calls only AddTemplate and GetTemplate, always with the message's
// own version and domain. The embedded interface is nil.
type messageTemplates struct {
	nf.NetFlowTemplateSystem
	store    *templateStore
	key      streamKey
	stream   *stream // nil when there is no usable earlier state
	sequence uint32
	exported uint32
	late     bool
	reset    bool
	touched  []*storedTemplate
	now      time.Time
	added    map[uint16]any // a nil record makes the ID unknown
	order    []uint16
	flows    *flowMessage // nil unless the flow output is on
}

func (m *messageTemplates) AddTemplate(_ uint16, _ uint32, id uint16, record any) error {
	if id < 256 {
		return nil
	}
	if !usable(record) {
		record = nil
	}
	if m.added == nil {
		m.added = make(map[uint16]any)
	}
	m.added[id] = record
	m.order = append(m.order, id)
	if m.flows != nil {
		m.flows.define(id, record)
	}
	return nil
}

func (m *messageTemplates) GetTemplate(_ uint16, _ uint32, id uint16) (any, error) {
	if record, ok := m.added[id]; ok {
		if record == nil {
			return nil, nf.ErrorTemplateNotFound
		}
		return record, nil
	}
	if m.stream != nil {
		if t := m.stream.templates[id]; t != nil && m.now.Sub(t.received) <= templateLifetime {
			m.touched = append(m.touched, t)
			return t.record, nil
		}
	}
	return nil, nf.ErrorTemplateNotFound
}

// commit keeps what a well-formed message taught us. Only messages carrying a
// usable template create a stream, so other traffic cannot evict one.
func (m *messageTemplates) commit() {
	st := m.store.commit(m)
	if m.flows != nil {
		m.flows.finish(st)
	}
}

// commit returns the message's stream, which may not have been worth keeping.
// It is nil for a late message.
func (s *templateStore) commit(m *messageTemplates) *stream {
	st := m.stream
	// A reordered definition can describe data in that datagram but must
	// never supersede the layout used by subsequent in-order data.
	if m.late {
		if m.reset {
			s.invalidate(m.key, m.now)
		}
		return nil
	}
	for _, t := range m.touched {
		t.used = s.tick()
	}
	if st == nil {
		delete(s.streams, m.key)
		st = &stream{templates: make(map[uint16]*storedTemplate)}
		if m.reset {
			st.resetAt, st.resetTime = m.now, m.exported
		}
	}
	order := m.order
	if len(order) > maxTemplates {
		order = order[len(order)-maxTemplates:]
	}
	for _, id := range m.order[:len(m.order)-len(order)] {
		delete(st.templates, id) // superseded, even if not kept below
	}
	for _, id := range order {
		delete(st.templates, id)
		if m.added[id] == nil {
			continue
		}
		if len(st.templates) >= maxTemplates {
			evict(st.templates, func(t *storedTemplate) uint64 { return t.used })
		}
		st.templates[id] = &storedTemplate{m.added[id], m.now, s.tick()}
	}
	if len(st.templates) == 0 && (st.resetAt.IsZero() || m.now.Sub(st.resetAt) > reorderSeconds*time.Second) {
		delete(s.streams, m.key)
		return st
	}
	st.seen, st.used = m.now, s.tick()
	st.sequence, st.exported = m.sequence, m.exported
	if m.stream != nil {
		return st
	}
	if len(s.streams) >= maxStreams {
		evict(s.streams, func(st *stream) uint64 { return st.used })
	}
	if s.streams == nil {
		s.streams = make(map[streamKey]*stream)
	}
	s.streams[m.key] = st
	return st
}

// invalidate forgets a stream's templates but not its place in the sequence,
// so that definitions are only accepted again from newer messages.
func (s *templateStore) invalidate(key streamKey, now time.Time) {
	st := s.streams[key]
	clear(st.templates)
	st.resetAt, st.resetTime = now, st.exported
	st.seen, st.used = now, s.tick()
}

// evict removes the least recently used entry.
func evict[K comparable, V any](entries map[K]V, used func(V) uint64) {
	var oldest K
	least := ^uint64(0)
	for k, v := range entries {
		if u := used(v); u < least {
			oldest, least = k, u
		}
	}
	delete(entries, oldest)
}

// usable rejects withdrawals, oversized templates and templates made mostly of
// zero-length fields. The decoder allocates every field of every record, so the
// last kind turns one datagram into hundreds of megabytes.
func usable(record any) bool {
	var fields, empty int
	count := func(list []nf.Field) {
		fields += len(list)
		for _, f := range list {
			if f.Length == 0 {
				empty++
			}
		}
	}
	switch r := record.(type) {
	case nf.TemplateRecord:
		count(r.Fields)
	case nf.IPFIXOptionsTemplateRecord:
		count(r.Scopes)
		count(r.Options)
	}
	return fields > 0 && fields <= maxFields && empty <= fields/2
}
