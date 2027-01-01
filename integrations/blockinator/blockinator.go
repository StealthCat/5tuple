// Package blockinator reads DNS decision history in the shape that Blockinator
// stores it. It never asks for a decision: that writes a row at the source.
//
// Blockinator has no supported read-only way to read its history, so the only
// source here is Mock, which holds made-up rows in memory. Nothing in this
// package opens a connection, a file or a database.
package blockinator

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/netip"
	"slices"
	"strings"
	"time"
)

const (
	MaxRows   = 500
	MaxWindow = time.Hour
)

// ErrUnavailable is the only failure reported, so no address or name can reach
// a log through an error.
var ErrUnavailable = errors.New("DNS history unavailable")

type Decision string

const (
	Allowed     Decision = "allowed"
	Blocked     Decision = "blocked"
	Whitelisted Decision = "whitelisted"
)

type Answer struct {
	Address netip.Addr
	TTL     time.Duration
}

// Lookup is one policy decision. It does not show that a resolver answered.
type Lookup struct {
	ID       uint64
	Time     time.Time
	Server   string
	Client   netip.Addr
	Name     string // ASCII, lower case, no final dot
	Type     string
	Decision Decision
	Reason   string
	Recorded bool // an answer was recorded, possibly an empty one. Blockinator records none.
	Answers  []Answer
}

type Page struct {
	Lookups   []Lookup // oldest first
	Truncated bool     // more rows matched; only the newest are here
	Gap       bool     // the history does not reach back to the start of the window
}

// Query is for one client and at most MaxWindow. To is exclusive.
type Query struct {
	Client   netip.Addr
	From, To time.Time
}

type row struct {
	ID     uint64  `json:"id"`
	TS     string  `json:"ts"`
	Server *string `json:"server_id"`
	Client string  `json:"client_ip"`
	Name   *string `json:"qname"`
	Type   *string `json:"qtype"`
	Class  *string `json:"qclass"`
	Block  flag    `json:"blocked"`
	Reason *string `json:"reason"`
	List   *string `json:"matched_list_type"`
	// Blockinator has no such column. Only invented fixtures fill it.
	Answers *[]struct {
		Address netip.Addr `json:"address"`
		TTL     *uint32    `json:"ttl_seconds"`
	} `json:"answers"`
}

// flag reads SQLite's 0 and 1 as well as JSON booleans, and refuses anything
// else: an unknown decision must not read as allowed.
type flag struct{ set, on bool }

func (f *flag) UnmarshalJSON(b []byte) error {
	switch string(b) {
	case "1", "true":
		*f = flag{true, true}
	case "0", "false":
		*f = flag{true, false}
	default:
		return ErrUnavailable
	}
	return nil
}

// Mock answers from rows in memory. It is for tests and previews only.
type Mock struct{ rows []Lookup }

// NewMock reads a JSON array of rows. It refuses all of them on any surprise:
// leaving one out could make an ambiguous result look certain.
func NewMock(b []byte) (*Mock, error) {
	var in []row
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if d.Decode(&in) != nil || in == nil {
		return nil, ErrUnavailable
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, ErrUnavailable
	}
	m, seen := &Mock{}, map[uint64]bool{}
	for _, r := range in {
		l, ok := r.lookup()
		if !ok || seen[l.ID] {
			return nil, ErrUnavailable
		}
		seen[l.ID] = true
		m.rows = append(m.rows, l)
	}
	slices.SortFunc(m.rows, func(a, b Lookup) int {
		if c := a.Time.Compare(b.Time); c != 0 {
			return c
		}
		if a.ID < b.ID {
			return -1
		}
		return 1
	})
	return m, nil
}

func (m *Mock) Lookups(ctx context.Context, q Query) (Page, error) {
	if ctx.Err() != nil || !q.Client.IsValid() || q.Client.Is4In6() || q.Client.Zone() != "" || !q.From.Before(q.To) || q.To.Sub(q.From) > MaxWindow {
		return Page{}, ErrUnavailable
	}
	// Blockinator drops its oldest rows by count, whoever they belong to. An
	// empty history cannot show how far back it goes.
	p := Page{Gap: len(m.rows) == 0 || m.rows[0].Time.After(q.From)}
	for _, l := range m.rows {
		if l.Client == q.Client && !l.Time.Before(q.From) && l.Time.Before(q.To) {
			l.Answers = slices.Clone(l.Answers)
			p.Lookups = append(p.Lookups, l)
		}
	}
	if extra := len(p.Lookups) - MaxRows; extra > 0 {
		p.Lookups, p.Truncated = p.Lookups[extra:], true
	}
	return p, nil
}

func (r row) lookup() (l Lookup, ok bool) {
	t, err := parseTime(r.TS)
	a, err2 := netip.ParseAddr(r.Client)
	if err != nil || err2 != nil || a.Zone() != "" || r.ID == 0 || !r.Block.set {
		return l, false
	}
	if c := text(r.Class); c != "" && !strings.EqualFold(c, "IN") {
		return l, false
	}
	l = Lookup{ID: r.ID, Time: t, Server: text(r.Server), Client: a.Unmap(), Name: text(r.Name), Type: strings.ToUpper(text(r.Type)),
		Reason: text(r.Reason), Decision: Allowed, Recorded: r.Answers != nil}
	if len(l.Name) > 1 {
		l.Name = strings.ToLower(strings.TrimSuffix(l.Name, "."))
	}
	if !plain(l.Server, 255) || !plain(l.Name, 253) || !plain(l.Type, 16) || !plain(l.Reason, 64) {
		return l, false
	}
	// The same rule as Blockinator's own decision filter.
	switch {
	case r.Block.on:
		l.Decision = Blocked
	case text(r.List) == "whitelist" || slices.Contains([]string{"whitelist_match", "endpoint_whitelisted", "scope_whitelisted"}, l.Reason):
		l.Decision = Whitelisted
	}
	if r.Answers == nil {
		return l, true
	}
	for _, x := range *r.Answers {
		if !x.Address.IsValid() || x.Address.Zone() != "" || x.TTL == nil || *x.TTL > 1<<31-1 {
			return l, false
		}
		l.Answers = append(l.Answers, Answer{x.Address.Unmap(), time.Duration(*x.TTL) * time.Second})
	}
	return l, true
}

// Blockinator writes ISO 8601 with an offset. Older rows use the database's own
// UTC format without one.
func parseTime(s string) (time.Time, error) {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		t, err = time.Parse("2006-01-02 15:04:05.999999", s)
	}
	return t.UTC(), err
}

func text(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func plain(s string, max int) bool {
	return len(s) <= max && !strings.ContainsFunc(s, func(r rune) bool { return r < ' ' || r > '~' })
}
