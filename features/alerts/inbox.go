// Package inbox keeps alert incidents for people to triage. It runs the #39
// evaluator, adds snoozes and maintenance, and serves them to signed-in accounts.
// It sends nothing anywhere and starts no background work.
package inbox

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"log/slog"
	"regexp"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/StealthCat/FlowWatch/services/alerts"
)

const (
	maxPause     = 24 * time.Hour // longest snooze or maintenance
	maxIncidents = 200            // per rule
	maxRetention = 30 * 24 * time.Hour
)

// Rule is trusted configuration. ID and Source are opaque and 32 hex digits long.
type Rule struct {
	ID, Source string
	Kind       alerts.Kind
	Threshold  float64
	Hold       time.Duration
	Enabled    bool      // a rule judges nothing until this is set
	Severity   string    // warning unless set to critical
	Start      time.Time // where evaluation begins
}

// History returns past windows of one source, oldest first.
type History func(ctx context.Context, source string, from, to time.Time) ([]alerts.Window, error)

// Access asks the sign-in service about the request's session as it is now.
// Return ErrSignedOut or ErrForbidden. Any other error means that it is unavailable.
type Access interface {
	Read(ctx context.Context) error
	// Manage also returns the opaque account ID, if there is one, for the audit log.
	Manage(ctx context.Context) (actor string, err error)
}

var (
	ErrSignedOut = errors.New("not signed in")
	ErrForbidden = errors.New("not permitted")
	// ErrBusy is what a History returns when too many previews wait already.
	ErrBusy = errors.New("too many requests")
)

type Config struct {
	Access  Access
	Log     *slog.Logger // audit events. Delete them within 7 days
	Rules   []Rule
	History History
	// Retention is how long the source windows may be kept. Evidence expires with them.
	Retention time.Duration
	Timeout   time.Duration // for a preview
	Now       func() time.Time

	// State is what Save stored last. New fails with a StateError if it cannot be used.
	State []byte
	// Save stores the state durably. A change counts only once this has succeeded. Nil keeps it in memory.
	// A StateError stops everything until a restart. StateUnconfirmed also says that the new state is in place.
	// Any other error must mean that the old state is, and the next change tries again.
	Save func([]byte) error
	// Suspended is why nothing may be evaluated, or empty. The rules are then shown as turned off.
	Suspended string
}

type step struct {
	at       time.Time
	to       alerts.Phase
	reason   string
	evidence alerts.Evidence
	oldest   time.Time // when the oldest window behind this evidence ended
}

type incident struct {
	id                     string
	revision               int64
	phase                  alerts.Phase
	started, opened, ended time.Time
	snoozed                time.Time
	policy                 alerts.Policy
	steps                  []step
}

type ruleState struct {
	Rule
	eval      *alerts.Evaluator
	changed   bool  // the limits in force were set in the inbox
	base      limit // the configured limits at that time
	confirm   bool  // those no longer match, so the rule waits for an administrator
	revision  int64
	lastInput time.Time
	quiet     time.Time // maintenance ends then
	quietRev  int64     // the same for every rule of a source
	pending   []step
	incidents []*incident // oldest first. Only the last can be open
}

// Service is safe for concurrent use.
type Service struct {
	cfg     Config
	mu      sync.Mutex
	rules   []*ruleState
	through time.Time
	trouble string // why evaluation has stopped for now
	halted  string // why it has stopped until a restart
	newID   func() string
}

var opaque = regexp.MustCompile(`^[0-9a-f]{32}$`)

func policy(k alerts.Kind, threshold float64, hold time.Duration) alerts.Policy {
	p := alerts.Policy{Kind: k, Enabled: true, Threshold: threshold, Hold: hold, Cooldown: 5 * time.Minute}
	switch k {
	case alerts.Decode:
		p.Clear = threshold / 4
	case alerts.Volume:
		p.Clear, p.History = 1+(threshold-1)/4, 60
	}
	return p
}

func New(c Config) (*Service, error) {
	if c.Access == nil || c.Log == nil || c.History == nil || c.Retention <= 0 || c.Retention > maxRetention || c.Timeout <= 0 {
		return nil, errors.New("access, log, history, retention and timeout are required")
	}
	if c.Now == nil {
		c.Now = time.Now
	}
	s := &Service{cfg: c, newID: func() string {
		b := make([]byte, 16)
		rand.Read(b)
		return hex.EncodeToString(b)
	}}
	// Revisions start at the clock, so a page from before a restart never matches by accident.
	revision := c.Now().UnixMilli()
	for _, r := range c.Rules {
		if !opaque.MatchString(r.ID) || !opaque.MatchString(r.Source) || s.rule(r.ID) != nil {
			return nil, errors.New("rule and source IDs must be unique opaque IDs")
		}
		if r.Severity == "" {
			r.Severity = "warning"
		}
		if r.Severity != "warning" && r.Severity != "critical" {
			return nil, errors.New("severity must be warning or critical")
		}
		p := policy(r.Kind, r.Threshold, r.Hold)
		if c.Suspended != "" {
			r.Enabled = false
		}
		p.Enabled = r.Enabled
		e, err := alerts.New(p, r.Start)
		if err != nil {
			return nil, err
		}
		s.rules = append(s.rules, &ruleState{Rule: r, eval: e, base: limit{r.Threshold, r.Hold}, revision: revision, quietRev: revision})
	}
	if len(s.rules) > maxRules {
		return nil, errors.New("at most 16 rules")
	}
	if c.State != nil {
		if err := s.decode(c.State, c.Now()); err != nil {
			return nil, err
		}
		s.expire(c.Now())
	}
	return s, nil
}

func (s *Service) rule(id string) *ruleState {
	for _, r := range s.rules {
		if r.ID == id {
			return r
		}
	}
	return nil
}

func later(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// Observe takes the windows of one source, oldest first.
func (s *Service) Observe(source string, w alerts.Window) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.observe(source, w)
}

func (s *Service) observe(source string, w alerts.Window) {
	for _, r := range s.rules {
		if r.Source == source {
			r.wake(w.End)
			r.lastInput = later(r.lastInput, w.End.UTC())
			if !r.confirm {
				r.record(s, r.eval.Observe(w))
			}
		}
	}
}

// Tick says that all input up to at has been observed. Without it no stall is ever found.
func (s *Service) Tick(at time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tick(at)
}

func (s *Service) tick(at time.Time) {
	s.through = later(s.through, at.UTC())
	for _, r := range s.rules {
		r.wake(at)
		if !r.confirm {
			r.record(s, r.eval.Tick(at))
		}
	}
}

// wake ends maintenance that was due by now.
func (r *ruleState) wake(now time.Time) {
	if !r.quiet.IsZero() && !r.quiet.After(now) {
		r.resume(r.quiet)
	}
}

func (r *ruleState) resume(at time.Time) {
	r.eval.SetQuiet(later(at, r.eval.At), false)
	r.quiet = time.Time{}
	r.quietRev++
}

func (r *ruleState) open() *incident {
	if n := len(r.incidents); n > 0 && r.incidents[n-1].phase != alerts.Resolved {
		return r.incidents[n-1]
	}
	return nil
}

func (r *ruleState) record(s *Service, t *alerts.Transition) {
	if t == nil {
		return
	}
	e := t.Evidence
	x := step{at: t.At, to: t.To, reason: t.Reason, evidence: e, oldest: t.At}
	if !e.Window.End.IsZero() {
		// The sustained period and the baseline carry data from earlier windows.
		x.oldest = e.Window.End.Add(-e.Sustained - time.Duration(float64(e.Samples)*e.Window.Seconds*float64(time.Second)))
	}
	now := r.open()
	switch {
	case t.To == alerts.Active:
		begin := t.At.Add(-e.Sustained)
		if r.Kind == alerts.Stall {
			begin = t.At.Add(-time.Duration(e.Value * float64(time.Second)))
		}
		r.incidents = append(r.incidents, &incident{id: s.newID(), revision: 1, phase: t.To, started: begin, opened: t.At, policy: t.Policy, steps: append(r.pending, x)})
		if len(r.incidents) > maxIncidents {
			r.incidents = slices.Delete(r.incidents, 0, 1)
		}
		r.pending = nil
	case now != nil:
		now.add(x)
	case t.To == alerts.Pending:
		r.pending = []step{x}
	default:
		r.pending = nil
	}
}

func (i *incident) add(x step) {
	i.steps = append(i.steps, x)
	i.phase = x.to
	i.revision++
	if x.to == alerts.Resolved {
		i.ended, i.snoozed = x.at, time.Time{}
	}
}

// expire removes what may no longer be kept: old evidence first, then whole incidents.
func (s *Service) expire(now time.Time) {
	limit := now.Add(-s.cfg.Retention)
	for _, r := range s.rules {
		r.incidents = slices.DeleteFunc(r.incidents, func(i *incident) bool { return i.phase == alerts.Resolved && !i.ended.After(limit) })
		for _, i := range r.incidents {
			i.steps = slices.DeleteFunc(i.steps, func(x step) bool { return !x.at.After(limit) })
			for n := range i.steps {
				if !i.steps[n].oldest.After(limit) {
					i.steps[n].evidence = alerts.Evidence{}
					i.steps[n].oldest = time.Time{}
				}
			}
		}
		// The evaluator holds the newest window and its baseline. A gap this long ends both anyway.
		if !r.lastInput.After(limit) {
			r.eval.Rates = nil
			if !r.eval.Evidence.Window.End.IsZero() {
				r.eval.Evidence = alerts.Evidence{}
			}
		}
	}
}

// refusal is a fixed code that is safe to return and to log.
type refusal string

func (r refusal) Error() string { return string(r) }

const (
	errChanged     refusal = "changed"
	errMaintenance refusal = "maintenance"
	errInvalid     refusal = "invalid_request"
	errUnsaved     refusal = "not_saved"
	errSuspended   refusal = "suspended"
	errUnconfirmed refusal = "not_confirmed"
)

func (s *Service) act(id string, revision int64, action string, until, now time.Time) error {
	for _, r := range s.rules {
		i := r.open()
		if i == nil || i.id != id {
			continue
		}
		if i.revision != revision {
			return errChanged
		}
		switch action {
		case "acknowledge":
			if !r.quiet.IsZero() {
				return errMaintenance
			}
			// Use the evaluator's own time. The wall clock would make it drop the next window,
			// which usually ended a moment before it arrives.
			t := r.eval.Acknowledge(r.eval.At, r.eval.Incident)
			if t == nil {
				return errChanged
			}
			t.At = now
			r.record(s, t)
			return nil
		case "snooze":
			if !until.After(now) || until.After(now.Add(maxPause)) {
				return errInvalid
			}
			i.snoozed = until
		case "unsnooze":
			i.snoozed = time.Time{}
		default:
			return errInvalid
		}
		i.revision++
		return nil
	}
	return errChanged // resolved, expired or never there. The caller is allowed to read all three
}

func (s *Service) maintain(source string, revision int64, until, now time.Time) error {
	if !until.IsZero() && (!until.After(now) || until.After(now.Add(maxPause))) {
		return errInvalid
	}
	var found []*ruleState
	for _, r := range s.rules {
		if r.Source == source && r.Enabled {
			found = append(found, r)
		}
	}
	if len(found) == 0 {
		return errInvalid
	}
	if found[0].quietRev != revision || until.IsZero() && found[0].quiet.IsZero() {
		return errChanged
	}
	for _, r := range found {
		if until.IsZero() {
			r.resume(r.eval.At)
			continue
		}
		r.record(s, r.eval.SetQuiet(r.eval.At, true))
		r.quiet = until
		r.quietRev++
	}
	return nil
}

// change starts a new evaluator, so history, cooldown and any open incident end here.
func (s *Service) change(id string, revision int64, threshold float64, hold time.Duration, now time.Time) error {
	r := s.rule(id)
	if r == nil || !r.Enabled {
		return errInvalid
	}
	if _, err := alerts.New(policy(r.Kind, threshold, hold), now); err != nil {
		return errInvalid
	}
	if r.revision != revision {
		return errChanged
	}
	start := r.eval.At
	if r.confirm {
		start = later(start, s.through) // nothing was judged while the rule waited
	}
	l := limit{threshold, hold}
	if r.restart(l, start, now, "limits changed") != nil {
		return errInvalid
	}
	r.base, r.changed = r.configured(), l != r.configured()
	return nil
}

func count(n uint64) string { return strconv.FormatUint(n, 10) }
