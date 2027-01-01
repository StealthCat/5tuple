// Package oidc verifies optional OpenID Connect sign-ins. The host owns sessions.
package oidc

import (
	"errors"
	"sync"
	"time"

	"github.com/StealthCat/FlowWatch/api/auth"
)

// Identity is separate from all local account names and IDs.
type Identity struct{ Issuer, Subject string }
type Mapping struct {
	Identity
	Role auth.Role
}

type policy struct {
	mu      sync.RWMutex
	entries map[Identity]*Mapping
}

// Grant contains no provider tokens. Session adapters must recheck Current
// before each authorization decision, including after slow work.
type Grant struct {
	policy  *policy
	entry   *Mapping
	expires time.Time
}

func (g Grant) Current() (Mapping, bool) {
	if g.entry == nil || !time.Now().Before(g.expires) {
		return Mapping{}, false
	}
	g.policy.mu.RLock()
	defer g.policy.mu.RUnlock()
	if g.policy.entries[g.entry.Identity] != g.entry {
		return Mapping{}, false
	}
	return *g.entry, true
}

// ReplaceMappings installs a complete validated policy. A changed or removed
// mapping ends its grants, even if restored later. Promotion requires sign-in.
func (c *Client) ReplaceMappings(rows []Mapping) error {
	next := make(map[Identity]*Mapping, len(rows))
	for _, row := range rows {
		if row.Issuer != c.issuer || row.Subject == "" || len(row.Subject) > 255 ||
			(row.Role != auth.Viewer && row.Role != auth.Admin) || next[row.Identity] != nil {
			return errors.New("invalid or duplicate OIDC mapping")
		}
		next[row.Identity] = &row
	}
	c.policy.mu.Lock()
	defer c.policy.mu.Unlock()
	for id, row := range next {
		if old := c.policy.entries[id]; old != nil && old.Role == row.Role {
			next[id] = old
		}
	}
	c.policy.entries = next
	return nil
}

func (c *Client) grant(subject string, expiry time.Time) (Grant, bool) {
	c.policy.mu.RLock()
	defer c.policy.mu.RUnlock()
	row := c.policy.entries[Identity{c.issuer, subject}]
	if row == nil || !time.Now().Before(expiry) {
		return Grant{}, false
	}
	return Grant{&c.policy, row, expiry}, true
}
