package recovery

import (
	"bytes"
	"time"
)

type Row struct {
	Store   string `json:"store"`
	Gateway string `json:"gateway"`
	End     string `json:"end_utc"`
	Count   uint64 `json:"count"`
}
type Manifest struct {
	Identity
	Captured string `json:"captured_utc"`
	Summary  int    `json:"summary_seconds"`
	Detail   int    `json:"detail_seconds"`
	Rows     []Row  `json:"rows"`
}

type policy struct {
	limit   int
	floor   time.Time
	removed map[string]bool
}

func validLimit(store string, seconds int) bool {
	if store == "summary" {
		return seconds >= 3600 && seconds <= 30*86400 && seconds%3600 == 0
	}
	return seconds >= 3*86400 && seconds <= 30*86400 && seconds%86400 == 0
}

func (p *policy) advance(at time.Time) {
	cutoff := at.Add(-time.Duration(p.limit) * time.Second)
	if cutoff.After(p.floor) {
		p.floor = cutoff
	}
}

// Rows all predate the journal. No grant can undo a prior withdrawal.
func (p *policy) apply(c Change, at time.Time) {
	p.advance(at)
	switch c.Action {
	case "retention":
		if c.Seconds < p.limit || c.Phase == "complete" {
			p.limit = c.Seconds
		}
	case "disable":
		p.floor = at
	case "remove_gateway":
		p.removed[c.Gateway] = true
	}
	p.advance(at)
}

func (c Change) valid() bool {
	if c.Scope != "summary" && c.Scope != "detail" && c.Scope != "both" {
		return false
	}
	switch c.Action {
	case "retention":
		return c.Gateway == "" && validLimit(c.Scope, c.Seconds) && (c.Scope != "both" || validLimit("summary", c.Seconds))
	case "remove_gateway", "add_gateway":
		return opaque.MatchString(c.Gateway) && c.Seconds == 0
	case "disable", "enable", "authorize_recovery":
		return c.Gateway == "" && c.Seconds == 0
	}
	return false
}

func replay(data, log []byte, cp Checkpoint, now time.Time, final bool) ([]Row, error) {
	var m Manifest
	if len(log) > maxSize || cp.Manifest != digest(data) || cp.Changes != digest(log) || decode(data, &m) != nil ||
		cp.Identity != m.Identity || m.Version != 1 || !opaque.MatchString(m.Source) || !opaque.MatchString(m.Generation) ||
		!validLimit("summary", m.Summary) || !validLimit("detail", m.Detail) || m.Rows == nil {
		return nil, refused
	}
	captured, e := utc(m.Captured)
	if e != nil || captured.After(now) || now.Sub(captured) >= 7*24*time.Hour {
		return nil, refused
	}
	stores := map[string]*policy{
		"summary": {limit: m.Summary, removed: map[string]bool{}},
		"detail":  {limit: m.Detail, removed: map[string]bool{}},
	}
	last, rev := captured, m.Start
	var pending *Change
	for len(log) > 0 {
		line, rest, ok := bytes.Cut(log, []byte{'\n'})
		log = rest
		var c Change
		if !ok || decode(line, &c) != nil || c.Identity != m.Identity || c.Revision == 0 || c.Revision != rev+1 || !c.valid() {
			return nil, refused
		}
		at, err := utc(c.Effective)
		if err != nil || at.Before(last) || at.After(now) {
			return nil, refused
		}
		if pending == nil {
			if c.Phase != "intent" {
				return nil, refused
			}
			pending = &c
		} else {
			if c.Phase != "complete" && c.Phase != "failed" {
				return nil, refused
			}
			expected := *pending
			expected.Revision, expected.Phase, expected.Effective = c.Revision, c.Phase, c.Effective
			if c != expected {
				return nil, refused
			}
			pending = nil
		}
		for store, p := range stores {
			if c.Scope == "both" || c.Scope == store {
				p.apply(c, at)
			}
		}
		last, rev = at, c.Revision
	}
	if rev != cp.Revision || (final && pending != nil) {
		return nil, refused
	}
	for _, p := range stores {
		p.advance(now)
	}
	kept := []Row{}
	type key struct{ store, gateway, end string }
	seen := map[key]bool{}
	for _, row := range m.Rows {
		p := stores[row.Store]
		end, e := utc(row.End)
		id := key{row.Store, row.Gateway, row.End}
		if e != nil || p == nil || !opaque.MatchString(row.Gateway) || seen[id] || end.After(captured) {
			return nil, refused
		}
		seen[id] = true
		if row.Store == "detail" {
			if end != end.Truncate(time.Hour) {
				return nil, refused
			}
			if end.Add(-time.Hour).Before(p.floor) {
				continue
			}
		}
		if end.After(p.floor) && !p.removed[row.Gateway] {
			kept = append(kept, row)
		}
	}
	return kept, nil
}
