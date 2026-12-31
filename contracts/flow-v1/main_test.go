package main

import (
	"bytes"
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestFixtures(t *testing.T) {
	if err := run([]string{"valid.jsonl"}); err != nil {
		t.Fatal(err)
	}
	s, err := compile()
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Reason string          `json:"reason"`
		Error  string          `json:"error"`
		Row    json.RawMessage `json:"row"`
	}
	if err := json.Unmarshal(fixture(t, "invalid.json"), &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) == 0 {
		t.Fatal("no negative cases")
	}
	for _, tc := range cases {
		t.Run(tc.Reason, func(t *testing.T) {
			if len(tc.Row) == 0 || tc.Reason == "" {
				t.Fatal("incomplete fixture")
			}
			if err := validate(s, tc.Row); err == nil || err.Error() != tc.Error {
				t.Fatalf("expected %q, got %v", tc.Error, err)
			}
		})
	}
}

// Keep the vocabulary shared with capability consumers in sync.
func TestCapabilitiesCoverFlow(t *testing.T) {
	var schema struct {
		Defs map[string]struct {
			Properties map[string]struct {
				PropertyNames struct{ Enum []string }
			}
		} `json:"$defs"`
	}
	if err := json.Unmarshal(schemaJSON, &schema); err != nil {
		t.Fatal(err)
	}
	fields := schema.Defs["flow"].Properties
	names := schema.Defs["capabilities"].Properties["fields"].PropertyNames.Enum
	if len(names) == 0 || len(names) != len(fields) {
		t.Fatal("capability field count differs")
	}
	for field := range fields {
		if !slices.Contains(names, field) {
			t.Errorf("missing capability %s", field)
		}
	}
}

func TestStream(t *testing.T) {
	s, err := compile()
	if err != nil {
		t.Fatal(err)
	}
	line, _, _ := bytes.Cut(fixture(t, "valid.jsonl"), []byte("\n"))
	first := strings.TrimSpace(string(line))
	if err := check(s, strings.NewReader(first+"\r\n"+first)); err != nil {
		t.Fatal(err)
	}
	for name, input := range map[string]string{
		"blank":          "",
		"truncated":      first[:len(first)-1],
		"trailing":       first + " {}",
		"invalid UTF-8":  first + "\xff",
		"duplicate key":  strings.Replace(first, `"fields":`, `"fields":{},"f\u0069elds":`, 1),
		"not an integer": strings.Replace(first, `"sequence":20`, `"sequence":2e1`, 1),
		"private field":  `{"TEST-ONLY-17":"192.0.2.1"}`,
		"oversize":       strings.Repeat(" ", 1<<16) + first,
	} {
		t.Run(name, func(t *testing.T) {
			err := check(s, strings.NewReader(first+"\n"+input+"\n"))
			if err == nil || !strings.HasPrefix(err.Error(), "line 2: ") || strings.Contains(err.Error(), "TEST-ONLY") || strings.Contains(err.Error(), "192.0.2.1") {
				t.Fatalf("expected redacted failure on line 2, got %v", err)
			}
		})
	}
	if err := check(s, strings.NewReader("")); err == nil {
		t.Fatal("accepted empty input")
	}
}

func TestCounterBounds(t *testing.T) {
	s, err := compile()
	if err != nil {
		t.Fatal(err)
	}
	lines := bytes.Split(fixture(t, "valid.jsonl"), []byte("\n"))
	var row map[string]any
	if err := json.Unmarshal(lines[1], &row); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"bytes_delta", "packets_delta", "bytes_total", "packets_total"} {
		for _, v := range []string{"0", "9007199254740993", "18446744073709551615", "18446744073709551616", "unknown", "unsupported"} {
			row["flow"] = map[string]any{field: v}
			b, err := json.Marshal(row)
			if err != nil {
				t.Fatal(err)
			}
			err = validate(s, b)
			if (err != nil) != (v == "18446744073709551616") {
				t.Errorf("%s=%s: %v", field, v, err)
			}
		}
	}
}

// Check that the replay and replacement example stays usable by downstream
// tests. The line validator deliberately has no deduplication state.
func TestReplayFixture(t *testing.T) {
	type key struct {
		Exporter string `json:"exporter_id"`
		Session  string `json:"session_id"`
		Domain   uint32 `json:"observation_domain"`
		Export   string `json:"export_utc"`
		Sequence uint32 `json:"sequence"`
		Set      uint16 `json:"set_index"`
		Record   uint16 `json:"record_index"`
	}
	seen := map[key]int{}
	rows := bytes.Split(bytes.TrimSpace(fixture(t, "valid.jsonl")), []byte("\n"))
	flows := 0
	for i, raw := range rows {
		var row struct {
			key
			Kind string `json:"kind"`
		}
		if err := json.Unmarshal(raw, &row); err != nil {
			t.Fatal(err)
		}
		if row.Kind != "flow" {
			continue
		}
		flows++
		if prior, ok := seen[row.key]; ok {
			if prior != 1 || i != 10 {
				t.Fatalf("unexpected replay at line %d", i+1)
			}
			var a, b map[string]any
			if err := json.Unmarshal(rows[prior], &a); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(raw, &b); err != nil {
				t.Fatal(err)
			}
			if a["received_utc"] == b["received_utc"] {
				t.Fatal("expected later receipt")
			}
			delete(a, "received_utc")
			delete(b, "received_utc")
			if !reflect.DeepEqual(a, b) {
				t.Fatal("replay changed original evidence")
			}
		}
		seen[row.key] = i
	}
	if len(rows) != 11 || flows != 7 || len(seen) != 6 {
		t.Fatal("fixture disagrees with README")
	}
}
