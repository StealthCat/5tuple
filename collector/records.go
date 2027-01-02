package main

import (
	"encoding/binary"

	nf "github.com/netsampler/goflow2/v2/decoders/netflow"
)

// variableLength marks a field whose size is given in each record.
const variableLength = 0xffff

// GoFlow2 fills a record that runs past the end of its set with whatever bytes
// are left, and can read padding as a record. These functions return how many
// bytes of a set body are whole records, so that the decoder sees only those.
// They report false unless the body is one or more whole records followed by
// zero padding shorter than any record, as RFC 7011 section 3.3.1 requires.

func dataRecords(body []byte, template any) (int, bool) {
	var scopes, fields []nf.Field
	switch t := template.(type) {
	case nf.TemplateRecord:
		fields = t.Fields
	case nf.IPFIXOptionsTemplateRecord:
		scopes, fields = t.Scopes, t.Options
	}
	shortest, variable := 0, false
	for _, list := range [2][]nf.Field{scopes, fields} {
		for _, f := range list {
			if f.Length == variableLength {
				shortest++ // at least its length byte
				variable = true
			} else {
				shortest += int(f.Length)
			}
		}
	}
	if shortest == 0 {
		return 0, false
	}
	n := 0
	if !variable {
		n = len(body) / shortest * shortest
	}
	for variable && len(body)-n >= shortest {
		for _, list := range [2][]nf.Field{scopes, fields} {
			for _, f := range list {
				size := int(f.Length)
				if f.Length == variableLength {
					if n >= len(body) {
						return 0, false
					}
					size = int(body[n])
					n++
					if size == 255 {
						if len(body)-n < 2 {
							return 0, false
						}
						size = int(binary.BigEndian.Uint16(body[n:]))
						n += 2
					}
				}
				if size > len(body)-n {
					return 0, false
				}
				n += size
			}
		}
	}
	return n, n > 0 && !nonzero(body[n:])
}

// templateRecords returns the template records of a set body without padding
// and withdrawals, and how many withdrawals it left out. It also refuses
// reserved template IDs, which is how surplus padding reads, and options
// templates without a possible scope.
//
// A withdrawal is an ID and a field count of 0, without a scope count even in
// an options set, where the decoder would expect one. The set's own ID stands
// for all its templates. See RFC 7011 section 8.1.
func templateRecords(body []byte, options bool) (records []byte, withdrawn int, ok bool) {
	// A header and one field.
	header, shortest, all := 4, 8, 2
	if options {
		header, shortest, all = 6, 10, 3
	}
	n := 0
	for n < len(body) {
		rest := body[n:]
		if len(rest) < shortest && !nonzero(rest) {
			break
		}
		if len(rest) < 4 {
			return nil, 0, false
		}
		id, count := int(binary.BigEndian.Uint16(rest)), int(binary.BigEndian.Uint16(rest[2:]))
		if count == 0 && (id >= 256 || id == all) {
			if withdrawn == 0 {
				records = append(records, body[:n]...) // leave the message as received
			}
			withdrawn++
			n += 4
			continue
		}
		if id < 256 || len(rest) < header {
			return nil, 0, false
		}
		if options {
			if scopes := int(binary.BigEndian.Uint16(rest[4:])); scopes == 0 || scopes > count {
				return nil, 0, false
			}
		}
		start := n
		n += header
		for range count {
			if len(body)-n < 4 {
				return nil, 0, false
			}
			enterprise := body[n]&0x80 != 0
			n += 4
			if enterprise {
				if len(body)-n < 4 {
					return nil, 0, false
				}
				n += 4
			}
		}
		if withdrawn > 0 {
			records = append(records, body[start:n]...)
		}
	}
	if withdrawn == 0 {
		records = body[:n]
	}
	return records, withdrawn, n > 0
}
