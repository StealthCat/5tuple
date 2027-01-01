// Package savedviews holds expiring investigation definitions, never query results.
// A service must supply current authorization and the v1 query validator.
package savedviews

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

const version = 1

// Grant is populated from the current authenticated session and source policy.
// Owner must be a stable account ID scoped to the site, never a display name.
type Grant struct {
	// Denied is zero on success. Only session loss and service failure
	// need a distinct status. Other denials return a generic 403.
	Denied     int
	Owner      string
	ReadDetail bool
	Retention  time.Duration
	Until      time.Time
}

type Definition struct {
	Version int             `json:"version"`
	Name    string          `json:"name"`
	Minutes int             `json:"minutes"`
	End     *time.Time      `json:"end_utc"` // nil for a rolling interval
	Filter  json.RawMessage `json:"filter,omitempty"`
	Columns []string        `json:"columns"`
}

type entry struct {
	owner   string
	created time.Time
	expires time.Time
	Definition
}

type command struct {
	Action string      `json:"action"`
	ID     string      `json:"id,omitempty"`
	Name   string      `json:"name,omitempty"`
	View   *Definition `json:"view,omitempty"`
}

type summary struct {
	ID      string    `json:"id"`
	Name    string    `json:"name"`
	Expires time.Time `json:"expires"`
}

type Store struct {
	mu         sync.Mutex
	entries    map[string]entry
	authorize  func(*http.Request) Grant
	checkQuery func([]byte) error
	now        func() time.Time
}

// New requires the queryFlows operation's CheckRequest method. No routes are
// installed here. Mount only inside the authenticated, CSRF-protected service.
func New(authorize func(*http.Request) Grant, checkQuery func([]byte) error, now func() time.Time) *Store {
	if now == nil {
		now = time.Now
	}
	return &Store{entries: make(map[string]entry), authorize: authorize, checkQuery: checkQuery, now: now}
}

func (s *Store) Revoke(owner string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, v := range s.entries {
		if v.owner == owner {
			delete(s.entries, id)
		}
	}
}

func (s *Store) purge(now time.Time) {
	for id, v := range s.entries {
		if !now.Before(v.expires) {
			delete(s.entries, id)
		}
	}
}

// Purge lets a host retire expired entries during idle periods.
func (s *Store) Purge() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.purge(s.now())
}

func validName(name string) bool {
	return strings.TrimSpace(name) != "" && utf8.RuneCountInString(name) <= 80 &&
		strings.IndexFunc(name, unicode.IsControl) < 0
}

func (g Grant) denial(now time.Time) int {
	if g.Denied == http.StatusUnauthorized || g.Denied == http.StatusServiceUnavailable {
		return g.Denied
	}
	if g.Denied != 0 || !g.ReadDetail || g.Owner == "" || g.Retention <= 0 || g.Retention > 24*time.Hour || !now.Before(g.Until) {
		return http.StatusForbidden
	}
	return 0
}

func earlier(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

func (v entry) deadline(g Grant) time.Time {
	origin := v.created
	if v.End != nil {
		origin = v.End.Add(-time.Duration(v.Minutes) * time.Minute)
	}
	return earlier(g.Until, origin.Add(g.Retention))
}

var columns = []string{"observed_utc", "src_addr", "dst_addr", "protocol", "src_port", "dst_port", "bytes_delta", "packets_delta", "direction", "family", "ingress_vlan", "egress_vlan", "ingress_interface", "egress_interface"}

func (s *Store) valid(v Definition, now time.Time) bool {
	if v.Version != version || !validName(v.Name) || v.Minutes < 1 || v.Minutes > 1440 || len(v.Columns) == 0 || len(v.Columns) > len(columns) {
		return false
	}
	for i, k := range v.Columns {
		if !slices.Contains(columns, k) || slices.Contains(v.Columns[:i], k) {
			return false
		}
	}
	end := now.UTC().Truncate(time.Minute)
	if v.End != nil {
		if v.End.After(end) || !v.End.Equal(v.End.Truncate(time.Minute)) {
			return false
		}
		end = v.End.UTC()
	}
	q := map[string]any{"range": map[string]time.Time{"from_utc": end.Add(-time.Duration(v.Minutes) * time.Minute), "to_utc": end}}
	if len(v.Filter) > 0 {
		q["filter"] = v.Filter
	}
	body, err := json.Marshal(q)
	return err == nil && s.checkQuery(body) == nil
}

func (s *Store) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	if r.Method != http.MethodPost || r.URL.RawQuery != "" || s.authorize == nil || s.checkQuery == nil {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	g := s.authorize(r)
	if status := g.denial(s.now()); status != 0 {
		w.WriteHeader(status)
		return
	}
	media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	dec.DisallowUnknownFields()
	var c command
	if media != "application/json" || dec.Decode(&c) != nil || dec.Decode(new(any)) != io.EOF {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	status, body := s.apply(r, g.Owner, c)
	w.WriteHeader(status)
	if body != nil {
		_ = json.NewEncoder(w).Encode(body)
	}
}

func (s *Store) apply(r *http.Request, owner string, c command) (int, any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Recheck after both the upload and lock wait. The callback must not
	// reenter this store. No client-supplied account identifiers are used.
	g := s.authorize(r)
	now := s.now().UTC()
	if status := g.denial(now); status != 0 {
		return status, nil
	}
	if r.Context().Err() != nil || owner != g.Owner {
		return 403, nil
	}
	s.purge(now)
	list := []summary{}
	for id, v := range s.entries {
		if v.owner != g.Owner {
			continue
		}
		v.expires = earlier(v.expires, v.deadline(g))
		if !now.Before(v.expires) || time.Duration(v.Minutes)*time.Minute > g.Retention {
			delete(s.entries, id)
			continue
		}
		s.entries[id] = v
		list = append(list, summary{id, v.Name, v.expires})
	}
	switch c.Action {
	case "list":
		slices.SortFunc(list, func(a, b summary) int {
			if a.Name == b.Name {
				return strings.Compare(a.ID, b.ID)
			}
			return strings.Compare(a.Name, b.Name)
		})
		return 200, list
	case "save":
		if c.View == nil || !s.valid(*c.View, now) || time.Duration(c.View.Minutes)*time.Minute > g.Retention {
			return 400, nil
		}
		if len(list) >= 50 || len(s.entries) >= 1000 {
			return 429, nil
		}
		v := entry{owner: g.Owner, created: now, Definition: *c.View}
		v.expires = v.deadline(g)
		if !now.Before(v.expires) {
			return 400, nil
		}
		var key [16]byte
		if _, err := rand.Read(key[:]); err != nil {
			return 503, nil
		}
		id := hex.EncodeToString(key[:])
		s.entries[id] = v
		return 201, summary{id, v.Name, v.expires}
	case "get", "rename", "delete":
		v, ok := s.entries[c.ID]
		if !ok || v.owner != g.Owner {
			return 404, nil
		}
		if c.Action == "delete" {
			delete(s.entries, c.ID)
			return 204, nil
		}
		if !s.valid(v.Definition, now) {
			return 409, nil
		}
		if c.Action == "rename" {
			if !validName(c.Name) {
				return 400, nil
			}
			v.Name = c.Name
			s.entries[c.ID] = v
			return 200, summary{c.ID, v.Name, v.expires}
		}
		return 200, v.Definition
	}
	return 400, nil
}
