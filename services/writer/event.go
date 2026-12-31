package main

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net/netip"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

// A copy of contracts/flow-v1/schema.json. TestSchemaMatchesContract keeps it
// identical, and the contract's own cases are run against this parser.
//
//go:embed flow-v1.schema.json
var schemaJSON []byte

func compileSchema() (*jsonschema.Schema, error) {
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(schemaJSON))
	if err != nil {
		return nil, err
	}
	c := jsonschema.NewCompiler()
	c.AssertFormat()
	if err := c.AddResource("schema.json", doc); err != nil {
		return nil, err
	}
	return c.Compile("schema.json")
}

var (
	errInvalid      = errors.New("invalid")
	errCapabilities = errors.New("capabilities")
)

// event is one validated flow, ready to insert.
type event struct {
	observed time.Time
	exported time.Time
	received time.Time      // by the collector
	row      map[string]any // column values, except those set at insert time
}

func (e event) hour() time.Time { return e.observed.Truncate(time.Hour) }

func readValue(d *json.Decoder, depth int) (any, error) {
	token, err := d.Token()
	if err != nil {
		return nil, err
	}
	switch v := token.(type) {
	case json.Delim:
		if v != '{' || depth >= 3 {
			return nil, errInvalid
		}
		object := map[string]any{}
		for d.More() {
			key, err := d.Token()
			if err != nil {
				return nil, err
			}
			name, ok := key.(string)
			if !ok {
				return nil, errInvalid
			}
			if _, exists := object[name]; exists {
				return nil, errInvalid
			}
			if object[name], err = readValue(d, depth+1); err != nil {
				return nil, err
			}
		}
		_, err = d.Token()
		return object, err
	case json.Number:
		if _, err := strconv.ParseUint(string(v), 10, 32); err != nil {
			return nil, errInvalid
		}
	}
	return token, nil
}

var (
	numberFields  = []string{"family", "src_port", "dst_port", "protocol", "ingress_interface", "egress_interface", "ingress_vlan", "egress_vlan"}
	counterFields = []string{"bytes_delta", "packets_delta", "bytes_total", "packets_total"}
	enumFields    = []string{"direction", "nat_evidence", "sampling"}
	samplingKeys  = []string{"legacy_interval", "legacy_algorithm", "selector_algorithm", "packet_interval", "packet_space"}
)

// storable is the range of a ClickHouse DateTime.
func storable(t time.Time) bool { return t.Unix() >= 0 && t.Unix() < 1<<32 }

func parseTime(raw any) (time.Time, bool) {
	s, _ := raw.(string)
	t, err := time.Parse(time.RFC3339Nano, s)
	return t.UTC(), err == nil && storable(t)
}

// parseEvent validates one line. Errors are fixed and never contain input.
func parseEvent(schema *jsonschema.Schema, line []byte) (event, error) {
	d := json.NewDecoder(bytes.NewReader(line))
	d.UseNumber()
	value, err := readValue(d, 0)
	if err != nil || !utf8.Valid(line) {
		return event{}, errInvalid
	}
	if _, err := d.Token(); err != io.EOF {
		return event{}, errInvalid
	}
	if schema.Validate(value) != nil {
		return event{}, errInvalid
	}
	in := value.(map[string]any)
	if in["kind"] == "capabilities" {
		return event{}, errCapabilities
	}
	flow := in["flow"].(map[string]any)

	unknown, unsupported := []string{}, []string{}
	// observed returns a field's value, or nil after noting why there is none.
	observed := func(name string) any {
		switch v := flow[name]; v {
		case "unknown":
			unknown = append(unknown, name)
			return nil
		case "unsupported":
			unsupported = append(unsupported, name)
			return nil
		default:
			return v
		}
	}

	row := map[string]any{
		"exporter_id": uuid(in["exporter_id"].(string)), "session_id": uuid(in["session_id"].(string)),
		"observation_domain": in["observation_domain"], "sequence": in["sequence"],
		"set_index": in["set_index"], "record_index": in["record_index"],
		"template_id": in["template_id"], "template_revision": in["template_revision"],
	}
	exported, ok := parseTime(in["export_utc"])
	received, ok2 := parseTime(in["received_utc"])
	if !ok || !ok2 {
		return event{}, errInvalid
	}
	row["export_at"] = dateTime(exported)

	e := event{observed: exported, exported: exported.Truncate(time.Second), received: received, row: row}
	row["observed_from"] = "export"
	var start, end time.Time
	for _, f := range []struct {
		name, source string
		at           *time.Time
	}{{"start_utc", "start", &start}, {"end_utc", "end", &end}} {
		row[f.name] = nil
		if v := observed(f.name); v != nil {
			if *f.at, ok = parseTime(v); !ok {
				return event{}, errInvalid
			}
			row[f.name] = millis(*f.at)
			e.observed, row["observed_from"] = *f.at, f.source
		}
	}
	if !start.IsZero() && !end.IsZero() && end.Before(start) {
		return event{}, errInvalid
	}
	row["observed_at"], row["hour"] = millis(e.observed), dateTime(e.hour())

	for _, name := range numberFields {
		row[name] = observed(name)
	}
	for _, name := range []string{"src_addr", "dst_addr"} {
		row[name] = nil
		if v := observed(name); v != nil {
			a, err := netip.ParseAddr(v.(string))
			family := json.Number("6")
			if a.Is4() {
				family = "4"
			}
			if err != nil || a.Zone() != "" || flow["family"] != family {
				return event{}, errInvalid
			}
			row[name] = netip.AddrFrom16(a.As16()).String()
		}
	}
	for _, name := range counterFields {
		row[name] = observed(name)
		if v, ok := row[name].(string); ok {
			if _, err := strconv.ParseUint(v, 10, 64); err != nil {
				return event{}, errInvalid
			}
		}
	}
	for _, name := range enumFields {
		switch v := flow[name].(type) {
		case nil:
			row[name] = "absent"
		case string:
			row[name] = v
		case map[string]any: // sampling evidence
			row[name] = v["source"]
		}
	}
	evidence, _ := flow["sampling"].(map[string]any)
	for _, key := range samplingKeys {
		row["sampling_"+key] = evidence[key]
	}
	row["unknown_fields"], row["unsupported_fields"] = unknown, unsupported

	// Receipt time is not part of an event's content. Map keys are sorted.
	content, err := json.Marshal(row)
	if err != nil {
		return event{}, errInvalid
	}
	sum := sha256.Sum256(content)
	row["content_hash"] = binary.BigEndian.Uint64(sum[:])
	row["received_at"] = received.Format("2006-01-02 15:04:05.000000000")
	return e, nil
}

func uuid(hex string) string {
	return hex[:8] + "-" + hex[8:12] + "-" + hex[12:16] + "-" + hex[16:20] + "-" + hex[20:]
}
