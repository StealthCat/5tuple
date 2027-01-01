package inbox

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"math"
	"slices"
	"time"

	"github.com/StealthCat/FlowWatch/services/alerts"
)

// MaxState bounds the saved state. The limits on rules and incidents keep real states below it.
const MaxState = 16 << 20

const (
	stateVersion = 1
	maxRules     = 16
	maxSteps     = 8               // an incident has at most four
	maxAhead     = 5 * time.Minute // a saved time later than this means that the clock went back
)

// Reasons for suspended evaluation. The page explains each of them.
const (
	StateMissing      = "state_missing"
	StateDamaged      = "state_damaged"
	StateIncompatible = "state_incompatible" // another version, or a rule ID that now means something else
	StateUnsafe       = "state_unsafe"       // other accounts could read or replace the file
	StateInUse        = "state_in_use"
	StateAhead        = "state_ahead"
	StateUnwritable   = "state_unwritable"
	StateReplaced     = "state_replaced"    // someone else changed the file while it was in use
	StateUnconfirmed  = "state_unconfirmed" // the new state is in place, but the disk did not confirm it
	HistoryFailed     = "history_unavailable"
)

// StateError says why a saved state cannot be used. Its text is one of the reasons above.
type StateError string

func (e StateError) Error() string { return string(e) }

const errDamaged = StateError(StateDamaged)

// limit is the pair that a person can change.
type limit struct {
	Threshold float64
	Hold      time.Duration
}

type savedState struct {
	Version int
	Through time.Time
	Rules   []savedRule
}

type savedRule struct {
	ID, Source         string
	Kind               alerts.Kind
	Changed            bool  // the limits in force were set in the inbox
	Base               limit // the configured limits at that time
	Revision, QuietRev int64
	LastInput, Quiet   time.Time
	Eval               alerts.Evaluator
	Pending            []savedStep
	Incidents          []savedIncident
}

type savedIncident struct {
	ID                              string
	Revision                        int64
	Phase                           alerts.Phase
	Started, Opened, Ended, Snoozed time.Time
	Policy                          alerts.Policy
	Steps                           []savedStep
}

type savedStep struct {
	At       time.Time
	To       alerts.Phase
	Reason   string
	Evidence alerts.Evidence
	Oldest   time.Time
}

// EmptyState is what an operator creates once, on purpose.
func EmptyState() []byte {
	b, _ := json.Marshal(savedState{Version: stateVersion})
	return b
}

func saveSteps(in []step) (out []savedStep) {
	for _, x := range in {
		out = append(out, savedStep{x.at, x.to, x.reason, x.evidence, x.oldest})
	}
	return
}

func loadSteps(in []savedStep) (out []step) {
	for _, x := range in {
		out = append(out, step{x.At, x.To, x.Reason, x.Evidence, x.Oldest})
	}
	return
}

// encode must be called with the lock held.
func (s *Service) encode() ([]byte, error) {
	out := savedState{Version: stateVersion, Through: s.through}
	for _, r := range s.rules {
		x := savedRule{ID: r.ID, Source: r.Source, Kind: r.Kind, Changed: r.changed, Base: r.base, Revision: r.revision, QuietRev: r.quietRev,
			LastInput: r.lastInput, Quiet: r.quiet, Eval: *r.eval, Pending: saveSteps(r.pending)}
		for _, i := range r.incidents {
			x.Incidents = append(x.Incidents, savedIncident{i.id, i.revision, i.phase, i.started, i.opened, i.ended, i.snoozed, i.policy, saveSteps(i.steps)})
		}
		out.Rules = append(out.Rules, x)
	}
	b, err := json.Marshal(out)
	if err == nil && len(b) > MaxState {
		err = errors.New("the alert state is too large")
	}
	return b, err
}

func (r *savedRule) valid(now time.Time) error {
	e, open := &r.Eval, 0
	p := policy(r.Kind, e.Policy.Threshold, e.Policy.Hold)
	p.Enabled = e.Policy.Enabled
	if _, err := alerts.New(p, e.At); err != nil {
		return errDamaged
	}
	if p != e.Policy {
		return StateError(StateIncompatible) // this version would judge differently
	}
	late := now.Add(maxAhead)
	if e.At.After(late) || e.LastInput.After(late) || r.LastInput.After(late) || r.Quiet.After(late.Add(maxPause)) {
		return StateError(StateAhead)
	}
	if !opaque.MatchString(r.ID) || !opaque.MatchString(r.Source) || r.Revision <= 0 || r.QuietRev <= 0 || len(r.Incidents) > maxIncidents ||
		len(r.Pending) > 1 || len(e.Rates) > p.History || (e.Phase == alerts.Pending) != (len(r.Pending) == 1) ||
		(e.Phase == alerts.Disabled) == p.Enabled || p.Enabled && e.Quiet == r.Quiet.IsZero() {
		return errDamaged
	}
	seen := map[string]bool{}
	for n, i := range r.Incidents {
		if !opaque.MatchString(i.ID) || seen[i.ID] || i.Revision <= 0 || i.Opened.IsZero() || len(i.Steps) > maxSteps || i.Policy.Kind != r.Kind {
			return errDamaged
		}
		seen[i.ID] = true
		if i.Opened.After(late) || i.Ended.After(late) || i.Snoozed.After(late.Add(maxPause)) {
			return StateError(StateAhead)
		}
		switch i.Phase {
		case alerts.Resolved:
			if i.Ended.IsZero() {
				return errDamaged
			}
		case alerts.Active, alerts.Acknowledged:
			open++
			if n != len(r.Incidents)-1 || i.Phase != e.Phase || !i.Ended.IsZero() {
				return errDamaged
			}
		default:
			return errDamaged
		}
	}
	if judged := e.Phase == alerts.Active || e.Phase == alerts.Acknowledged; judged != (open == 1) || !judged && e.Phase != alerts.Pending && e.Phase != alerts.Resolved && e.Phase != alerts.Disabled {
		return errDamaged // an open alert never disappears, and never appears from nothing
	}
	return nil
}

// decode replaces the state of every rule. It changes nothing if it fails.
// The caller holds the lock, or nobody else knows the service yet.
func (s *Service) decode(b []byte, now time.Time) error {
	if len(b) > MaxState {
		return errDamaged
	}
	var head struct{ Version int }
	if json.Unmarshal(b, &head) != nil || head.Version == 0 {
		return errDamaged
	}
	if head.Version != stateVersion {
		return StateError(StateIncompatible)
	}
	var in savedState
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if d.Decode(&in) != nil || d.Decode(new(any)) != io.EOF || len(in.Rules) > maxRules {
		return errDamaged
	}
	if in.Through.After(now.Add(maxAhead)) {
		return StateError(StateAhead)
	}
	saved := map[string]*savedRule{}
	for n := range in.Rules {
		x := &in.Rules[n]
		if err := x.valid(now); err != nil {
			return err
		}
		if saved[x.ID] != nil {
			return errDamaged
		}
		saved[x.ID] = x
	}
	type pause struct {
		until    time.Time
		revision int64
	}
	paused := map[string]pause{}
	for _, x := range in.Rules {
		if x.Eval.Policy.Enabled {
			paused[x.Source] = pause{x.Quiet, x.QuietRev}
		}
	}
	rules := make([]*ruleState, len(s.rules))
	for n, was := range s.rules {
		r := *was
		rules[n] = &r
		if x := saved[r.ID]; x != nil {
			if x.Source != r.Source || x.Kind != r.Kind {
				return StateError(StateIncompatible)
			}
			r.adopt(x, now)
		}
		// Maintenance covers a whole source, so a rule that is new or back on joins it.
		if p, ok := paused[r.Source]; ok && r.Enabled {
			r.quiet, r.quietRev = p.until, p.revision
			r.eval.SetQuiet(r.eval.At, !p.until.IsZero())
		}
	}
	s.rules, s.through = rules, in.Through
	return nil
}

// adopt takes over a saved rule and then compares it with the configuration.
func (r *ruleState) adopt(x *savedRule, now time.Time) {
	r.eval, r.changed, r.base = &x.Eval, x.Changed, x.Base
	r.revision, r.quietRev, r.lastInput, r.quiet = x.Revision, x.QuietRev, x.LastInput, x.Quiet
	r.pending, r.incidents, r.confirm = loadSteps(x.Pending), nil, false
	for _, i := range x.Incidents {
		r.incidents = append(r.incidents, &incident{i.ID, i.Revision, i.Phase, i.Started, i.Opened, i.Ended, i.Snoozed, i.Policy, loadSteps(i.Steps)})
	}
	if was := r.eval.Policy; was.Enabled != r.Enabled {
		// Time spent turned off was not watched, so a rule that comes back starts now.
		r.restart(limit{was.Threshold, was.Hold}, later(now.UTC(), r.eval.At), now, "rule turned off")
	}
	switch {
	case r.base == r.configured():
	case r.changed:
		// The limits set in the inbox were meant for other configured limits. A person has to choose.
		r.confirm = r.Enabled
	default:
		r.base = r.configured()
		r.restart(r.base, r.eval.At, now, "limits changed")
	}
}

func (r *ruleState) configured() limit { return limit{r.Threshold, r.Hold} }

// restart gives the rule a new evaluator. An open incident closes, which is not a recovery.
func (r *ruleState) restart(l limit, start, now time.Time, reason string) error {
	p := policy(r.Kind, l.Threshold, l.Hold)
	p.Enabled = r.Enabled
	e, err := alerts.New(p, start)
	if err != nil {
		return err
	}
	if i := r.open(); i != nil {
		i.add(step{at: now, to: alerts.Resolved, reason: reason})
	}
	if !r.quiet.IsZero() {
		e.SetQuiet(e.At, true)
	}
	r.eval, r.pending, r.confirm = e, nil, false
	r.revision++
	return nil
}

// commit saves what a change left behind. If that fails, it goes back to the state before.
// After a StateError nothing is saved or changed again until a restart.
func (s *Service) commit(back []byte, now time.Time) error {
	if s.cfg.Save == nil {
		return nil
	}
	b, err := s.encode()
	if err == nil {
		err = s.cfg.Save(b)
	}
	var lost StateError
	if errors.As(err, &lost) {
		s.halted = string(lost)
	}
	if lost == StateUnconfirmed {
		return errUnconfirmed // the file has the new state, so memory keeps it too
	}
	if err != nil {
		if s.decode(back, now) != nil {
			s.halted = StateDamaged // cannot happen: it was encoded a moment ago
		}
		s.trouble = StateUnwritable
		return errUnsaved
	}
	if s.trouble == StateUnwritable {
		s.trouble = ""
	}
	return nil
}

// before remembers the state for commit.
func (s *Service) before() ([]byte, error) {
	if s.cfg.Save == nil {
		return nil, nil
	}
	return s.encode()
}

// Input is the next stretch of one source's history.
type Input struct {
	Windows []alerts.Window // not yet observed, oldest first
	Gone    time.Time       // windows that started before this are no longer stored. Zero says nothing about it
	Unknown time.Time       // what happened before this can no longer be known
	Through time.Time       // all input up to here has arrived
}

// Position says how far the rules have been evaluated, and when the newest observed window ended.
func (s *Service) Position() (through, seen time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range s.rules {
		seen = later(seen, r.lastInput)
	}
	return s.through, seen
}

// Advance evaluates one stretch in minute steps and saves the result together with its position.
// It is all or nothing, so a failed call can be repeated. Every rule must be about the same source.
func (s *Service) Advance(in Input) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.halted != "" {
		return errSuspended
	}
	if s.cfg.Suspended != "" || len(s.rules) == 0 {
		return nil
	}
	if slices.ContainsFunc(s.rules, func(r *ruleState) bool { return r.Source != s.rules[0].Source }) {
		return errors.New("the rules are about several sources")
	}
	now := s.cfg.Now()
	back, err := s.before()
	if err != nil {
		return err
	}
	at := s.through
	if at.IsZero() {
		at = in.Through.Add(-time.Minute)
	}
	if in.Unknown.After(at) {
		at = in.Unknown
		for _, r := range s.rules {
			r.skip(s, at)
		}
		s.through = later(s.through, at.UTC())
	}
	for ws := in.Windows; at.Before(in.Through); {
		if at = at.Add(time.Minute); at.After(in.Through) {
			at = in.Through
		}
		for len(ws) > 0 && !ws[0].End.After(at) {
			s.observe(s.rules[0].Source, ws[0])
			ws = ws[1:]
		}
		s.tick(at)
	}
	s.withdraw(in.Gone)
	s.expire(now)
	if err := s.commit(back, now); err != nil {
		return err
	}
	s.trouble = ""
	return nil
}

// skip passes over time that nobody can judge any more. It is neither silence nor a recovery.
func (r *ruleState) skip(s *Service, to time.Time) {
	r.wake(to)
	if r.confirm || !r.quiet.IsZero() {
		return
	}
	r.record(s, r.eval.SetQuiet(r.eval.At, true))
	r.eval.SetQuiet(later(to, r.eval.At), false)
}

// Withdraw removes evidence from windows that started before gone, because the history no longer has them.
// It changes only what is shown. Advance does the same and saves it.
func (s *Service) Withdraw(gone time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.withdraw(gone)
}

// withdraw keeps every incident and its phase. Missing measurements are no recovery.
func (s *Service) withdraw(gone time.Time) {
	if gone.IsZero() {
		return
	}
	limit := gone.Add(-time.Microsecond) // window lengths are rounded
	clear := func(steps []step) {
		for n := range steps {
			if x := &steps[n]; !x.evidence.Window.End.IsZero() && x.oldest.Before(limit) {
				x.evidence, x.oldest = alerts.Evidence{}, time.Time{}
			}
		}
	}
	for _, r := range s.rules {
		for _, i := range r.incidents {
			clear(i.steps)
		}
		clear(r.pending)
		r.forget(limit)
	}
}

// forget drops the evaluator's own measurements if any of them come from a window that started before limit.
// A limit that is being exceeded must then last again from the start, and a baseline is learned again.
func (r *ruleState) forget(limit time.Time) {
	e := r.eval
	if !e.Evidence.Window.End.IsZero() && r.reach(e.Evidence).Before(limit) {
		e.Evidence = alerts.Evidence{}
	}
	span := time.Duration(float64(len(e.Rates)) * e.Evidence.Window.Seconds * float64(time.Second))
	if len(e.Rates) > 0 && (e.Evidence.Window.End.IsZero() || r.lastInput.Add(-span).Before(limit)) {
		e.Rates = nil
	}
}

// reach is when the oldest window in this evidence started. The sustained period and the baseline go back
// further than its own window. Where the sustained period began is known, unless that was withdrawn itself.
func (r *ruleState) reach(e alerts.Evidence) time.Time {
	length := time.Duration(math.Round(e.Window.Seconds * float64(time.Second)))
	at := e.Window.End.Add(-max(length, e.Sustained) - time.Duration(e.Samples)*length)
	if e.Sustained > 0 && len(r.pending) > 0 && !r.pending[0].oldest.IsZero() && r.pending[0].oldest.Before(at) {
		at = r.pending[0].oldest
	}
	return at
}

// Halted says why the state may not be changed again before a restart, or is empty.
func (s *Service) Halted() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.halted
}

// Trouble says why evaluation cannot go on, until the next Advance succeeds.
func (s *Service) Trouble(reason string) {
	s.mu.Lock()
	s.trouble = reason
	s.mu.Unlock()
}
