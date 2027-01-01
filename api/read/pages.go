package read

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"sync"
	"time"
)

// Keep membership fingerprints, never a cached page of private rows. Each
// continuation re-reads through the current retention and withdrawal rules.
type digest = [32]byte
type snapshot struct {
	members  map[digest]bool
	coverage object
	until    time.Time
}
type snapshots struct {
	mu      sync.Mutex
	key     []byte
	entries map[string]*snapshot
}

func newSnapshots() snapshots {
	return snapshots{key: []byte(rand.Text()), entries: make(map[string]*snapshot)}
}

type page struct {
	store   *snapshots
	binding digest
	id      string
	snap    *snapshot
	offset  int
}

func (s *snapshots) open(account, operation string, body []byte, token string) (*page, error) {
	var fields object
	if len(body) > 0 {
		if err := json.Unmarshal(body, &fields); err != nil {
			return nil, invalid
		}
	}
	delete(fields, "cursor")
	data, _ := json.Marshal([]any{account, operation, fields})
	p := &page{store: s, binding: sha256.Sum256(data)}
	if token == "" {
		return p, nil
	}
	b, err := base64.RawURLEncoding.Strict().DecodeString(token)
	if err != nil || len(b) != 16+4+sha256.Size || base64.RawURLEncoding.EncodeToString(b) != token || !hmac.Equal(b[20:], p.mac(b[:20])) {
		return nil, invalidCursor
	}
	p.id = string(b[:16])
	p.offset = int(binary.BigEndian.Uint32(b[16:20]))
	s.mu.Lock()
	p.snap = s.entries[p.id]
	s.mu.Unlock()
	if p.snap == nil || !time.Now().Before(p.snap.until) {
		return nil, expired
	}
	return p, nil
}
func (p *page) mac(b []byte) []byte {
	h := hmac.New(sha256.New, p.store.key)
	h.Write(p.binding[:])
	h.Write(b)
	return h.Sum(nil)
}

func pin[T any](ctx context.Context, p *page, rows []T, coverage object, fingerprint func(T) digest) ([]T, object, error) {
	if p.snap == nil {
		members := make(map[digest]bool, len(rows))
		for _, row := range rows {
			if err := ctx.Err(); err != nil {
				return nil, nil, err
			}
			members[fingerprint(row)] = true
		}
		if len(members) != len(rows) {
			return nil, nil, unavailable
		}
		p.snap = &snapshot{members, coverage, time.Now().Add(5 * time.Minute)}
		return rows, coverage, nil
	}
	kept := rows[:0]
	for _, row := range rows {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		if p.snap.members[fingerprint(row)] {
			kept = append(kept, row)
		}
	}
	if len(kept) != len(p.snap.members) {
		return nil, nil, expired
	}
	return kept, p.snap.coverage, nil
}

func (p *page) next(end, total int) any {
	if end >= total {
		return nil
	}
	if p.id == "" {
		var id [16]byte
		rand.Read(id[:])
		p.id = string(id[:])
		s := p.store
		s.mu.Lock()
		now := time.Now()
		oldest := ""
		for k, v := range s.entries {
			if !now.Before(v.until) {
				delete(s.entries, k)
				continue
			}
			if oldest == "" || v.until.Before(s.entries[oldest].until) {
				oldest = k
			}
		}
		if len(s.entries) >= 16 {
			delete(s.entries, oldest)
		}
		s.entries[p.id] = p.snap
		s.mu.Unlock()
	}
	b := binary.BigEndian.AppendUint32([]byte(p.id), uint32(end))
	return base64.RawURLEncoding.EncodeToString(append(b, p.mac(b)...))
}
