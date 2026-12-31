// Command flow-v1 validates one synthetic FlowWatch event per line.
package main

import (
	"bufio"
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

//go:embed schema.json
var schemaJSON []byte

func compile() (*jsonschema.Schema, error) {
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

// The wire format has objects and scalars only. Decode keys before checking
// uniqueness, so escaped spellings cannot silently replace earlier evidence.
func readValue(d *json.Decoder, depth int) (any, error) {
	token, err := d.Token()
	if err != nil {
		return nil, err
	}
	switch v := token.(type) {
	case json.Delim:
		if v != '{' || depth >= 3 {
			return nil, errors.New("unexpected container")
		}
		obj := make(map[string]any)
		for d.More() {
			key, err := d.Token()
			if err != nil {
				return nil, err
			}
			name, ok := key.(string)
			if !ok {
				return nil, errors.New("expected key")
			}
			if _, exists := obj[name]; exists {
				return nil, errors.New("duplicate key")
			}
			value, err := readValue(d, depth+1)
			if err != nil {
				return nil, err
			}
			obj[name] = value
		}
		_, err = d.Token()
		return obj, err
	case json.Number:
		// All numeric tokens are bounded integers. Counters travel as strings.
		if _, err := strconv.ParseUint(string(v), 10, 32); err != nil {
			return nil, err
		}
	}
	return token, nil
}

func measured(flow map[string]any, name string) (string, bool) {
	v, ok := flow[name].(string)
	return v, ok && v != "unknown" && v != "unsupported"
}

// Return fixed reasons only. Schema errors can contain private keys or values.
func validate(s *jsonschema.Schema, line []byte) error {
	d := json.NewDecoder(bytes.NewReader(line))
	d.UseNumber()
	value, err := readValue(d, 0)
	if err != nil || !utf8.Valid(line) {
		return errors.New("invalid wire encoding")
	}
	if _, err := d.Token(); err != io.EOF {
		return errors.New("trailing data")
	}
	if err := s.Validate(value); err != nil {
		return errors.New("schema violation")
	}
	flow, ok := value.(map[string]any)["flow"].(map[string]any)
	if !ok {
		return nil
	}
	for _, key := range []string{"src_addr", "dst_addr"} {
		if raw, ok := measured(flow, key); ok {
			addr, err := netip.ParseAddr(raw)
			family := json.Number("6")
			if addr.Is4() {
				family = "4"
			}
			if err != nil || addr.Zone() != "" || flow["family"] != family {
				return errors.New("address family mismatch")
			}
		}
	}
	for _, key := range []string{"bytes_delta", "packets_delta", "bytes_total", "packets_total"} {
		if raw, ok := measured(flow, key); ok {
			if _, err := strconv.ParseUint(raw, 10, 64); err != nil {
				return errors.New("counter exceeds uint64")
			}
		}
	}
	start, hasStart := measured(flow, "start_utc")
	end, hasEnd := measured(flow, "end_utc")
	if hasStart && hasEnd {
		a, errA := time.Parse(time.RFC3339Nano, start)
		b, errB := time.Parse(time.RFC3339Nano, end)
		if errA != nil || errB != nil || b.Before(a) {
			return errors.New("invalid flow interval")
		}
	}
	return nil
}

func check(s *jsonschema.Schema, r io.Reader) error {
	scanner := bufio.NewScanner(r)
	n := 0
	for scanner.Scan() {
		n++
		if err := validate(s, scanner.Bytes()); err != nil {
			return fmt.Errorf("line %d: %w", n, err)
		}
	}
	if scanner.Err() != nil {
		return fmt.Errorf("line %d: read failed or line too long", n+1)
	}
	if n == 0 {
		return errors.New("empty stream")
	}
	return nil
}

func run(args []string) error {
	if len(args) != 1 {
		return errors.New("usage: flow-v1 FILE|-")
	}
	s, err := compile()
	if err != nil {
		return fmt.Errorf("compile embedded schema: %w", err)
	}
	if args[0] == "-" {
		return check(s, os.Stdin)
	}
	f, err := os.Open(args[0])
	if err != nil {
		return errors.New("cannot open input")
	}
	defer f.Close()
	return check(s, f)
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
