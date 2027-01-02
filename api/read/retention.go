package read

import (
	"context"
	"time"

	"github.com/StealthCat/FlowWatch/services/summary"
)

func (s *service) historyStatus(ctx context.Context) (summary.Status, error) {
	st, err := s.History.Status(ctx, s.Source)
	if err == nil && (st.Retention < time.Hour || st.Retention > summary.MaxRetention || st.Cutoff.IsZero()) {
		err = unavailable
	}
	return st, err
}

func earlierDeadline(until *time.Time, t time.Time) {
	if until.IsZero() || t.Before(*until) {
		*until = t
	}
}

// The store already enforces its own moving horizon and durable floor. During
// recovery the process may have a shorter limit. Apply that limit before
// computing totals, bucket counts, page membership or freshness.
func trimSummary(r *summary.Result, limits span, cutoff time.Time) {
	if cutoff.Before(limits.From) {
		return
	}
	kept := r.Windows[:0]
	end := minTime(cutoff, limits.To)
	for _, w := range r.Windows {
		// Retention runs from the end, including for a straddling window.
		if w.End.After(cutoff) {
			kept = append(kept, w)
			end = minTime(end, w.Start())
		}
	}
	r.Windows = kept
	if !end.After(limits.From) {
		return
	}
	gaps := []summary.Gap{{Start: limits.From, End: end, Reason: summary.GapExpired}}
	for _, g := range r.Gaps {
		if !g.End.After(end) {
			continue
		}
		if g.Start.Before(end) {
			g.Start = end
		}
		if g.Reason == summary.GapExpired && g.Start.Equal(gaps[0].End) {
			gaps[0].End = g.End
			continue
		}
		gaps = append(gaps, g)
	}
	r.Gaps = gaps
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

func trimFreshness(st summary.Status, cutoff time.Time) summary.Status {
	if !st.Newest.After(cutoff) {
		return summary.Status{State: "empty", StaleAfter: 2 * time.Minute}
	}
	if !st.LastReceipt.After(cutoff) {
		st.LastReceipt = time.Time{}
	}
	// Do not disclose a cadence inferred from older windows.
	if st.Oldest.Before(cutoff) {
		st.StaleAfter = 2 * time.Minute
		st.State = "fresh"
		if st.Lag > st.StaleAfter {
			st.State = "stale"
		}
	}
	return st
}
