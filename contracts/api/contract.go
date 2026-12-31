// Package contract checks requests and responses against the FlowWatch read API in openapi.json.
package contract

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

// Operation is one path and method from the specification.
type Operation struct {
	ID, Method, Path string
	Permission       string
	maxRange         time.Duration
	request          *jsonschema.Schema
	responses        map[int]*jsonschema.Schema
}

// API holds every operation by its operationId.
type API map[string]*Operation

// Code is an error code from the Error schema. It never contains input.
type Code string

func (c Code) Error() string { return string(c) }

const (
	InvalidRequest Code = "invalid_request"
	InvalidRange   Code = "invalid_range"
	RangeTooLong   Code = "range_too_long"
	InvalidFilter  Code = "invalid_filter"
	InvalidCursor  Code = "invalid_cursor"
)

// Load reads openapi.json from dir. It refers to ../flow-v1, so keep the repository layout.
func Load(dir string) (API, error) {
	file, err := filepath.Abs(filepath.Join(dir, "openapi.json"))
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	var doc struct {
		Paths map[string]map[string]struct {
			OperationID string          `json:"operationId"`
			Permission  string          `json:"x-permission"`
			MaxRange    int             `json:"x-max-range-seconds"`
			RequestBody json.RawMessage `json:"requestBody"`
			Responses   map[string]any  `json:"responses"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	c := jsonschema.NewCompiler()
	c.AssertFormat()
	compile := func(parts ...string) (*jsonschema.Schema, error) {
		for i, p := range parts {
			parts[i] = strings.NewReplacer("~", "~0", "/", "~1").Replace(p)
		}
		return c.Compile(file + "#/" + strings.Join(parts, "/"))
	}
	api := API{}
	for path, methods := range doc.Paths {
		for method, o := range methods {
			op := &Operation{ID: o.OperationID, Method: strings.ToUpper(method), Path: path, Permission: o.Permission,
				maxRange: time.Duration(o.MaxRange) * time.Second, responses: map[int]*jsonschema.Schema{}}
			if o.RequestBody != nil {
				if op.request, err = compile("paths", path, method, "requestBody", "content", "application/json", "schema"); err != nil {
					return nil, err
				}
			}
			for status := range o.Responses {
				n, err := strconv.Atoi(status)
				if err != nil {
					return nil, err
				}
				if op.responses[n], err = compile("paths", path, method, "responses", status, "content", "application/json", "schema"); err != nil {
					return nil, err
				}
			}
			api[op.ID] = op
		}
	}
	return api, nil
}

// Statuses lists the documented response codes.
func (o *Operation) Statuses() (out []int) {
	for s := range o.responses {
		out = append(out, s)
	}
	return out
}

// CheckRequest returns nil or a Code. Beyond the schema it checks the range and addresses.
func (o *Operation) CheckRequest(body []byte) error {
	if o.request == nil {
		return nil
	}
	v, err := jsonschema.UnmarshalJSON(bytes.NewReader(body))
	if err != nil {
		return InvalidRequest
	}
	var ve *jsonschema.ValidationError
	if err := o.request.Validate(v); errors.As(err, &ve) {
		return blame(ve)
	} else if err != nil {
		return InvalidRequest
	}
	var in struct {
		Range struct {
			From time.Time `json:"from_utc"`
			To   time.Time `json:"to_utc"`
		}
		Entity *struct{ Value string }
		Filter struct {
			Address []string
			Src     []string `json:"src_addr"`
			Dst     []string `json:"dst_addr"`
		}
	}
	if err := json.Unmarshal(body, &in); err != nil {
		return InvalidRequest
	}
	if !in.Range.From.Before(in.Range.To) {
		return InvalidRange
	}
	if in.Range.To.Sub(in.Range.From) > o.maxRange {
		return RangeTooLong
	}
	for _, list := range [][]string{in.Filter.Address, in.Filter.Src, in.Filter.Dst} {
		for _, s := range list {
			if _, err := ParsePrefix(s); err != nil {
				return InvalidFilter
			}
		}
	}
	if in.Entity != nil {
		if p, err := ParsePrefix(in.Entity.Value); err != nil || !p.IsSingleIP() || strings.Contains(in.Entity.Value, "/") {
			return InvalidRequest
		}
	}
	return nil
}

// blame turns the first failing top-level key into a code.
func blame(e *jsonschema.ValidationError) Code {
	for len(e.Causes) > 0 {
		e = e.Causes[0]
	}
	if len(e.InstanceLocation) > 0 {
		switch e.InstanceLocation[0] {
		case "range":
			return InvalidRange
		case "filter":
			return InvalidFilter
		case "cursor":
			return InvalidCursor
		}
	}
	return InvalidRequest
}

// ParsePrefix accepts an address literal, or a CIDR prefix with no host bits set.
func ParsePrefix(s string) (netip.Prefix, error) {
	if !strings.Contains(s, "/") {
		a, err := netip.ParseAddr(s)
		if err != nil || a.Zone() != "" || a.Is4In6() {
			return netip.Prefix{}, errors.New("not an address")
		}
		return netip.PrefixFrom(a, a.BitLen()), nil
	}
	p, err := netip.ParsePrefix(s)
	if err != nil || p != p.Masked() || p.Addr().Is4In6() {
		return netip.Prefix{}, errors.New("not a network prefix")
	}
	return p, nil
}

// CheckResponse checks the status, the no-store header and the body.
func (o *Operation) CheckResponse(status int, h http.Header, body []byte) error {
	s, ok := o.responses[status]
	if !ok {
		return fmt.Errorf("%s: status %d is not documented", o.ID, status)
	}
	if got := h.Get("Cache-Control"); got != "no-store" {
		return fmt.Errorf("%s: Cache-Control is %q, want no-store", o.ID, got)
	}
	if got := h.Get("Content-Type"); got != "application/json" {
		return fmt.Errorf("%s: Content-Type is %q", o.ID, got)
	}
	v, err := jsonschema.UnmarshalJSON(bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("%s: %w", o.ID, err)
	}
	if err := s.Validate(v); err != nil {
		return fmt.Errorf("%s: %w", o.ID, err)
	}
	return nil
}
