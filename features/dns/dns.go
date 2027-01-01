// Package dns shows bounded lookup history for one address and says how far it
// supports a name for one flow. Filtering is left to the page: a filter here
// could make an ambiguous result look certain. A lookup is never evidence of a
// connection. Blockinator records no answers, so its history never gives a name.
package dns

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"time"

	"github.com/StealthCat/FlowWatch/integrations/blockinator"
)

const (
	Lookback = 15 * time.Minute // before a flow starts
	Skew     = 2 * time.Second  // between the resolver's and the exporter's clocks
	Oldest   = 24 * time.Hour   // flow detail is never kept longer
)

// State says what the returned timeline can be used for.
type State string

const (
	Disabled    State = "disabled"
	NoSource    State = "no_source" // switched on, but no supported source is connected
	Unavailable State = "unavailable"
	Ready       State = "ready" // what the source returned; logging there can still lose rows
)

// Link says how far the lookups support a name for the selected flow.
type Link string

const (
	TimeUnknown Link = "time_unknown" // the exporter did not report a start
	Reassigned  Link = "reassigned"   // the address changed device in the window
	NoAnswers   Link = "no_answers"   // lookups seen, but no answer recorded
	Incomplete  Link = "incomplete"   // a lookup or an answer is missing
	None        Link = "none"         // no lookup seen from this address
	BlockedOnly Link = "blocked_only"
	AnyDevice   Link = "client_unknown" // the address may ask for several devices
	Unmatched   Link = "unmatched"      // answers recorded, none holds the address in time
	Ambiguous   Link = "ambiguous"      // several names
	Consistent  Link = "consistent"
)

// Holder says who held the address in a window. Only an address that an
// operator lists and the identity service confirms counts as one device.
type Holder string

const (
	OneDevice Holder = "one"
	Changed   Holder = "changed"
	Unknown   Holder = "unknown"
)

type Access struct {
	Detail, Identity, DNS bool // site switches
	Admin                 bool
}

var (
	ErrForbidden = errors.New("not allowed")
	ErrInvalid   = errors.New("invalid request")
)

type Source interface {
	Lookups(context.Context, blockinator.Query) (blockinator.Page, error)
}

type Service struct {
	Source    Source                                                         // nil without a supported source
	Authorize func(context.Context) (Access, error)                          // reads the current session every time
	Holder    func(context.Context, netip.Addr, time.Time, time.Time) Holder // from the identity service
	Single    []netip.Addr                                                   // addresses an operator vouches for as one device each
	Now       func() time.Time
}

type Flow struct {
	Remote netip.Addr
	Start  time.Time // zero when not reported
}

type Request struct {
	Client   netip.Addr
	From, To time.Time // ignored with Flow, which sets its own window
	Flow     *Flow
}

type Event struct {
	Time     time.Time            `json:"time_utc"`
	Server   string               `json:"server,omitempty"`
	Name     string               `json:"name"`
	Type     string               `json:"type"`
	Decision blockinator.Decision `json:"decision"`
	Reason   string               `json:"reason"`
	Answer   string               `json:"answer"` // not_recorded, none, other, holds_address, expired
}

type Result struct {
	State     State      `json:"state"`
	From      *time.Time `json:"from_utc,omitempty"`
	To        *time.Time `json:"to_utc,omitempty"`
	Truncated bool       `json:"truncated"`
	Gap       bool       `json:"gap"`
	Events    []Event    `json:"events"`
	Link      Link       `json:"link,omitempty"`
	Names     []string   `json:"names,omitempty"`
	Client    Holder     `json:"client,omitempty"`
}

func (s *Service) allowed(ctx context.Context) (on bool, err error) {
	a, err := s.Authorize(ctx)
	if err != nil || !a.Admin {
		return false, ErrForbidden // the same answer whether or not the feature is on
	}
	return a.Detail && a.Identity && a.DNS, nil
}

// Timeline checks access before reading and again before returning. Nothing is
// kept between calls.
func (s *Service) Timeline(ctx context.Context, r Request) (Result, error) {
	on, err := s.allowed(ctx)
	if err != nil {
		return Result{}, err
	}
	if !on {
		return Result{State: Disabled, Events: []Event{}}, nil
	}
	if r.Flow != nil && !r.Flow.Start.IsZero() {
		r.From, r.To = r.Flow.Start.Add(-Lookback), r.Flow.Start.Add(Skew)
	}
	if !check(r, s.Now()) { // the window itself, also when a flow sets it
		return Result{}, ErrInvalid
	}
	if s.Source == nil {
		return Result{State: NoSource, Events: []Event{}}, nil
	}
	out := Result{State: Ready, Events: []Event{}}
	if r.Flow != nil && r.Flow.Start.IsZero() {
		out.Link = TimeUnknown // never replaced by export or arrival time
		return out, nil
	}
	from, to := r.From.UTC(), r.To.UTC()
	out.From, out.To = &from, &to
	page, err := s.Source.Lookups(ctx, blockinator.Query{Client: r.Client, From: r.From, To: r.To})
	holder := Unknown
	if err == nil && s.Holder != nil {
		holder = s.Holder(ctx, r.Client, r.From, r.To)
		if holder == OneDevice && !slices.Contains(s.Single, r.Client) {
			holder = Unknown // not listed: an empty list cannot show that a client is unique
		}
	}
	// Access can be withdrawn while the source is answering.
	if on, err := s.allowed(ctx); err != nil {
		return Result{}, err
	} else if !on {
		return Result{State: Disabled, Events: []Event{}}, nil
	}
	if ctx.Err() != nil {
		return Result{}, ctx.Err()
	}
	if err != nil {
		out.State = Unavailable
		return out, nil
	}
	out.Truncated, out.Gap, out.Client = page.Truncated, page.Gap, holder
	if r.Flow != nil {
		out.Link, out.Names = link(*r.Flow, page, holder)
	}
	for _, l := range page.Lookups {
		e := Event{l.Time, l.Server, l.Name, l.Type, l.Decision, l.Reason, "not_recorded"}
		if l.Recorded {
			e.Answer = "other"
			if len(l.Answers) == 0 {
				e.Answer = "none"
			}
			if r.Flow != nil {
				if held, live := holds(l, *r.Flow); live {
					e.Answer = "holds_address"
				} else if held {
					e.Answer = "expired"
				}
			}
		}
		out.Events = append(out.Events, e)
	}
	return out, nil
}

func check(r Request, now time.Time) bool {
	recent := func(t time.Time) bool { return !t.Before(now.Add(-Oldest)) && !t.After(now) }
	ok := func(a netip.Addr) bool {
		return a.IsValid() && !a.Is4In6() && a.Zone() == "" && !a.IsUnspecified() && !a.IsMulticast()
	}
	if !ok(r.Client) || r.Flow != nil && !ok(r.Flow.Remote) {
		return false
	}
	if r.Flow != nil && r.Flow.Start.IsZero() {
		return true // nothing will be read
	}
	return recent(r.From) && recent(r.To) && r.From.Before(r.To) && r.To.Sub(r.From) <= blockinator.MaxWindow
}

// holds reports whether an answer held the remote address, and whether it was
// still within its lifetime when the flow started.
func holds(l blockinator.Lookup, f Flow) (held, live bool) {
	for _, a := range l.Answers {
		if a.Address == f.Remote {
			held = true
			live = live || !f.Start.After(l.Time.Add(a.TTL+Skew)) && !f.Start.Before(l.Time.Add(-Skew))
		}
	}
	return held, live
}

func link(f Flow, p blockinator.Page, h Holder) (Link, []string) {
	var names []string
	recorded, gap, passed := false, false, false
	for _, l := range p.Lookups {
		if l.Decision == blockinator.Blocked {
			continue // a refused lookup cannot have supplied the address
		}
		passed = true
		recorded = recorded || l.Recorded
		_, live := holds(l, f)
		gap = gap || !l.Recorded || live && l.Name == "" // could hold the address under another name
		if live && l.Name != "" && !slices.Contains(names, l.Name) {
			names = append(names, l.Name)
		}
	}
	slices.Sort(names)
	switch {
	case h == Changed:
		return Reassigned, nil
	case passed && !recorded:
		return NoAnswers, nil
	case p.Truncated || p.Gap:
		return Incomplete, nil
	case len(p.Lookups) == 0:
		return None, nil
	case !passed:
		return BlockedOnly, nil
	case h != OneDevice:
		return AnyDevice, nil
	case len(names) > 1:
		return Ambiguous, names
	case gap:
		return Incomplete, nil // the missing answer may hold the address too
	case len(names) == 1:
		return Consistent, names
	}
	return Unmatched, nil
}
