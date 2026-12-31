package main

import (
	"bytes"
	"encoding/binary"
	"time"

	nf "github.com/netsampler/goflow2/v2/decoders/netflow"
)

type layout struct {
	fields   []nf.Field
	scopes   int // zero for ordinary data
	minSize  int
	variable bool
}

func padding(p []byte) bool {
	return !nonzero(p)
}

// Read the count before allocating fields. GoFlow2's default template
// system has no capacity, expiry or per-record width policy.
func (d *domain) readTemplates(p []byte, options bool, now time.Time, s *summary) bool {
	buf := bytes.NewBuffer(p)
	if buf.Len() < 4 {
		return false
	}
	for buf.Len() >= 4 {
		header := buf.Next(4)
		id, count := binary.BigEndian.Uint16(header), int(binary.BigEndian.Uint16(header[2:]))
		if count == 0 {
			// RFC 7011 §8.4: ignore template withdrawals over UDP.
			continue
		}
		if id < 256 || count > maxFields || count > buf.Len()/4 {
			return false
		}
		t := layout{fields: make([]nf.Field, count)}
		if options {
			t.scopes = int(binary.BigEndian.Uint16(buf.Next(2)))
			if t.scopes == 0 || t.scopes > count {
				return false
			}
		}
		for i := range t.fields {
			f := &t.fields[i]
			if nf.DecodeField(buf, f, true) != nil || f.Length == 0 {
				return false
			}
			if f.Length == 0xffff {
				t.variable = true
				t.minSize++ // shortest length prefix
			} else {
				t.minSize += int(f.Length)
			}
		}
		if t.minSize > 65535-20 {
			return false
		}
		d.templates.put(id, t, now, maxTemplates)
		s.Templates++
	}
	return padding(buf.Bytes())
}

// A variable field may consume bytes needed by the following fields.
// bytes.Buffer.Next returns short reads without an error, so check first.
func (t layout) fits(p []byte) bool {
	for _, f := range t.fields {
		n := int(f.Length)
		if n == 0xffff {
			if len(p) == 0 {
				return false
			}
			n, p = int(p[0]), p[1:]
			if n == 255 {
				if len(p) < 2 {
					return false
				}
				n, p = int(binary.BigEndian.Uint16(p)), p[2:]
			}
		}
		if len(p) < n {
			return false
		}
		p = p[n:]
	}
	return true
}

// Consume one record at a time. Only the summary survives this call.
func (t layout) readData(p []byte, s *summary) bool {
	if len(p) < t.minSize {
		return false
	}
	buf := bytes.NewBuffer(p)
	for buf.Len() >= t.minSize {
		if t.variable && !t.fits(buf.Bytes()) {
			return false
		}
		fields, err := nf.DecodeDataSetUsingFields(10, buf, t.fields)
		if err != nil {
			return false
		}
		if t.scopes > 0 {
			s.Options++
		} else {
			s.Records++
		}
		s.observe(fields[t.scopes:], t.scopes > 0)
	}
	return padding(buf.Bytes())
}
