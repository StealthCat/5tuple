// Package alerts evaluates one rule per aggregate source in event time.
// There is no wall clock, storage, scheduler or delivery in this package.
package alerts

import (
	"errors"
	"math"
	"slices"
	"time"
)

type Kind string

const (
	Stall  Kind = "stall"
	Decode Kind = "decode"
	Volume Kind = "volume"
)

type Phase string

const (
	Disabled     Phase = "disabled"
	Pending      Phase = "pending"
	Active       Phase = "active"
	Acknowledged Phase = "acknowledged"
	Resolved     Phase = "resolved"
)

// Threshold and Clear use seconds of silence, fraction of accepted datagrams
// with decode errors, or multiple of median observed records/s respectively.
type Policy struct {
	Kind             Kind
	Enabled          bool
	Threshold, Clear float64
	Hold, Cooldown   time.Duration
	History          int // Volume only. Number of prior reliable windows in the median.
}

// Window projects a validated summary v1 window. Epoch is a separate caller
// assertion about sampling comparability. Zero means unknown.
type Window struct {
	End                                                    time.Time
	Seconds                                                float64
	Datagrams, Rejected, Invalid, MissingTemplate, Records uint64
	Epoch                                                  uint64
	Unreliable                                             bool // e.g. a history overlap or inconsistent counts
}

type Evidence struct {
	Window          Window
	Value, Baseline float64
	Samples         int
	Sustained       time.Duration
}

// A transition is a value copy. Scope its serial and incident numbers to
// the source and rule instance that owns the evaluator.
type Transition struct {
	Serial, Incident uint64
	At               time.Time
	From, To         Phase
	Reason           string
	Policy           Policy
	Evidence         Evidence
	CooldownUntil    time.Time
}

// Evaluator is a bounded JSON-checkpointable value. Treat fields as read-only.
// A single owner must serialize calls. Restore only trusted, same-policy state.
type Evaluator struct {
	Policy                       Policy
	Phase                        Phase
	Reason                       string
	Serial, Incident             uint64
	At, LastInput, CooldownUntil time.Time
	Quiet                        bool
	Evidence                     Evidence
	Rates                        []float64
	Epoch                        uint64
}

func New(p Policy, start time.Time) (*Evaluator, error) {
	if start.IsZero() || p.Hold < 0 || p.Cooldown < 0 ||
		!(p.Threshold > p.Clear && p.Clear >= 0) || math.IsInf(p.Threshold, 0) {
		return nil, errors.New("invalid rule limits or start time")
	}
	switch p.Kind {
	case Stall:
		if p.Threshold > (30 * 24 * time.Hour).Seconds() {
			return nil, errors.New("stall threshold exceeds history horizon")
		}
	case Decode:
		if p.Threshold > 1 {
			return nil, errors.New("decode threshold exceeds one")
		}
	case Volume:
		if p.Threshold <= 1 || p.History < 3 || p.History > 1440 {
			return nil, errors.New("volume needs a multiplier above one and 3 to 1440 windows")
		}
	default:
		return nil, errors.New("unknown rule")
	}
	e := &Evaluator{Policy: p, Phase: Resolved, At: start.UTC(), LastInput: start.UTC(), Reason: "waiting for input"}
	if !p.Enabled {
		e.Phase = Disabled
		e.Reason = "disabled by policy"
	}
	return e, nil
}

func (e *Evaluator) change(to Phase, reason string) *Transition {
	e.Reason = reason
	if e.Phase == to {
		return nil
	}
	from := e.Phase
	e.Phase = to
	e.Serial++
	if to == Active {
		e.Incident++
	}
	if to == Resolved && (from == Active || from == Acknowledged) {
		e.CooldownUntil = e.At.Add(e.Policy.Cooldown)
	}
	return &Transition{Serial: e.Serial, Incident: e.Incident, At: e.At, From: from, To: to,
		Reason: reason, Policy: e.Policy, Evidence: e.Evidence, CooldownUntil: e.CooldownUntil}
}

// Suppression breaks pending continuity. It never declares an open incident healthy.
func (e *Evaluator) suppress(reason string) *Transition {
	e.Reason = reason
	if e.Phase == Pending {
		return e.change(Resolved, reason)
	}
	return nil
}

// SetQuiet brackets planned maintenance. No pre-maintenance history or
// elapsed silence contributes to a new incident when collection resumes.
func (e *Evaluator) SetQuiet(at time.Time, on bool) *Transition {
	if !e.Policy.Enabled || at.Before(e.At) || e.Quiet == on {
		return nil
	}
	e.At = at.UTC()
	e.Quiet = on
	e.LastInput = e.At
	e.Rates = nil
	e.Epoch = 0
	if on {
		return e.suppress("planned quiet period")
	}
	return e.suppress("waiting for input")
}

func (e *Evaluator) Acknowledge(at time.Time, incident uint64) *Transition {
	if e.Quiet || e.Phase != Active || e.Incident != incident || at.Before(e.At) {
		return nil
	}
	e.At = at.UTC()
	return e.change(Acknowledged, "operator acknowledged")
}

// Tick advances the silence rule even if no window has ever arrived.
func (e *Evaluator) Tick(at time.Time) *Transition {
	if e.Policy.Kind != Stall || !e.Policy.Enabled || !at.After(e.At) {
		return nil
	}
	e.At = at.UTC()
	if e.Quiet {
		return nil
	}
	age := e.At.Sub(e.LastInput)
	e.Evidence = Evidence{Value: age.Seconds()}
	since := e.LastInput.Add(time.Duration(e.Policy.Threshold * float64(time.Second)))
	// A tick cannot resolve an incident: only an actual window proves recovery.
	if age.Seconds() < e.Policy.Threshold {
		return nil
	}
	return e.evaluate(max(0, e.At.Sub(later(since, e.CooldownUntil))))
}

func later(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// Observe expects oldest first, before a Tick for the same instant.
// A replay or late window cannot advance the clock or refresh liveness.
func (e *Evaluator) Observe(w Window) *Transition {
	if !e.Policy.Enabled || w.End.Before(e.At) || !w.End.After(e.LastInput) ||
		!(w.Seconds >= 1e-9 && w.Seconds <= 86400) {
		return nil
	}
	w.End = w.End.UTC()
	elapsed := time.Duration(math.Round(w.Seconds * float64(time.Second)))
	start := w.End.Add(-elapsed)
	gap := start.Sub(e.LastInput)
	previous := e.LastInput
	e.At, e.LastInput = w.End, w.End
	if e.Quiet {
		return nil
	}
	prior := e.Evidence.Sustained
	e.Evidence = Evidence{Window: w}
	if e.Policy.Kind == Stall {
		return e.evaluate(0)
	}
	if gap >= time.Second || gap <= -time.Second {
		e.Rates = nil
		return e.suppress("discontinuous coverage")
	}
	if w.Unreliable || w.Rejected > w.Datagrams || w.Invalid > w.Datagrams-w.Rejected ||
		w.MissingTemplate > w.Datagrams-w.Rejected-w.Invalid {
		e.Rates = nil
		return e.suppress("unreliable counters")
	}
	received := w.Datagrams - w.Rejected
	bad := w.Invalid + w.MissingTemplate
	if received == 0 {
		e.Rates = nil
		return e.suppress("no accepted datagrams")
	}
	switch e.Policy.Kind {
	case Decode:
		e.Evidence.Value = float64(bad) / float64(received)
	case Volume:
		if reason := e.volume(w, bad); reason != "" {
			return e.suppress(reason)
		}
	}
	covered := max(0, e.At.Sub(later(later(start, previous), e.CooldownUntil)))
	if e.Phase == Pending {
		covered += prior
	}
	return e.evaluate(covered)
}

func (e *Evaluator) volume(w Window, bad uint64) string {
	if w.Epoch == 0 || bad != 0 || w.Records == 0 {
		e.Rates = nil
		if w.Epoch == 0 {
			return "unknown sampling"
		}
		if bad != 0 {
			return "incomplete decoding"
		}
		return "no decoded records"
	}
	changed := e.Epoch != 0 && e.Epoch != w.Epoch
	if changed {
		e.Rates = nil
	}
	e.Epoch = w.Epoch
	rate := float64(w.Records) / w.Seconds
	e.Evidence.Samples = len(e.Rates)
	if len(e.Rates) < e.Policy.History {
		e.Rates = append(e.Rates, rate)
		if changed {
			return "sampling changed"
		}
		return "insufficient history"
	}
	sorted := slices.Clone(e.Rates)
	slices.Sort(sorted)
	mid := len(sorted) / 2
	baseline := (sorted[mid] + sorted[(len(sorted)-1)/2]) / 2
	e.Evidence.Baseline = baseline
	e.Evidence.Value = rate / baseline
	// Do not train on a spike or let an ongoing incident absorb itself.
	if e.Phase == Resolved && e.Evidence.Value < e.Policy.Threshold {
		copy(e.Rates, e.Rates[1:])
		e.Rates[len(e.Rates)-1] = rate
	}
	return ""
}

func (e *Evaluator) evaluate(covered time.Duration) *Transition {
	p := e.Policy
	if e.Phase == Active || e.Phase == Acknowledged {
		if e.Evidence.Value <= p.Clear {
			return e.change(Resolved, "recovered")
		}
		e.Reason = "above recovery threshold"
		return nil
	}
	// Windows are half-open. A window ending exactly at cooldown expiry
	// contains no eligible evidence, even for an instantaneous rule.
	if e.At.Before(e.CooldownUntil) || (p.Kind != Stall && e.At.Equal(e.CooldownUntil)) {
		return e.suppress("cooldown")
	}
	if e.Evidence.Value < p.Threshold {
		return e.change(Resolved, "below threshold")
	}
	e.Evidence.Sustained = covered
	if covered < p.Hold {
		return e.change(Pending, "threshold reached")
	}
	return e.change(Active, "duration met")
}
