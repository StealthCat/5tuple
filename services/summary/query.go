package summary

import (
	"context"
	"database/sql"
	"errors"
	"math/big"
	"slices"
	"time"
)

// Gap reasons, as in the read API contract.
const (
	GapMissing = "missing"
	GapExpired = "expired"
	GapNotYet  = "not_yet"
)

// tolerance hides clock adjustments between two windows that follow each other directly.
// The offline dashboard also starts a gap at one second.
const tolerance = time.Second

// Gap is time without a stored window. What happened then is unknown, not zero.
type Gap struct {
	Start, End time.Time
	Reason     string
}

// Result is what the history holds for a range.
type Result struct {
	// Windows start inside the range, oldest first. Each is counted whole, so adjacent
	// ranges never count one twice.
	Windows []Window
	Gaps    []Gap
	// Overlap is time that more than one window claims. It is normal for a moment after a
	// clock change. If it keeps growing, two collectors share a source and totals are too high.
	Overlap time.Duration
}

// Totals adds the counts exactly. A sum can be larger than a uint64.
func (r Result) Totals() map[string]*big.Int {
	t := map[string]*big.Int{}
	for i, k := range Fields {
		sum := new(big.Int)
		for _, w := range r.Windows {
			sum.Add(sum, new(big.Int).SetUint64(w.Counts[i]))
		}
		t[k] = sum
	}
	return t
}

// CoveredSeconds adds the measured durations. Divide counts by it for a rate.
func (r Result) CoveredSeconds() (s float64) {
	for _, w := range r.Windows {
		s += w.Seconds
	}
	return s
}

// Read returns the windows and gaps of one source. The range includes from and excludes to.
func (s *Store) Read(ctx context.Context, source string, from, to time.Time) (Result, error) {
	var out Result
	if err := CheckSource(source); err != nil {
		return out, err
	}
	if !from.Before(to) || to.Sub(from) > MaxRetention {
		return out, errors.New("the range must be positive and at most 30 days")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	now := s.now()
	if err := s.loadPolicy(ctx, tx, now); err != nil {
		return out, err
	}
	horizon := s.horizon(now)
	newest, err := s.newest(ctx, tx, source, horizon)
	if err != nil {
		return out, err
	}
	// Expired rows are hidden here even if they have not been deleted yet. A window that
	// starts before the range still covers part of it.
	rows, err := tx.QueryContext(ctx, `SELECT end_ns, seconds, counts FROM windows
		WHERE source = ? AND start_ns < ? AND start_ns >= ? AND end_ns > ? ORDER BY start_ns, end_ns`,
		source, to.UnixNano(), from.Add(-maxWindow).UnixNano(), max(horizon.UnixNano(), from.UnixNano()-1))
	if err != nil {
		return out, err
	}
	defer rows.Close()
	covered := from
	gap := func(start, end time.Time) {
		if end.After(to) {
			end = to
		}
		cut := func(a, b time.Time, reason string) {
			if b.After(a) {
				out.Gaps = append(out.Gaps, Gap{a.UTC(), b.UTC(), reason})
			}
		}
		limit := func(t time.Time) time.Time { // t, kept inside start..end
			if t.Before(start) {
				return start
			}
			if t.After(end) {
				return end
			}
			return t
		}
		old, late := limit(horizon), end
		if !newest.IsZero() {
			late = limit(newest)
		}
		late = later(old, late)
		// Do not split off a sliver, such as when the range is exactly the retention.
		if old.Sub(start) < tolerance {
			old = start
		}
		if end.Sub(late) < tolerance {
			late = end
		}
		if late.Sub(old) < tolerance {
			late = old
		}
		cut(start, old, GapExpired)
		cut(old, late, GapMissing)
		cut(late, end, GapNotYet)
	}
	for rows.Next() {
		var end int64
		var w Window
		var counts string
		if err := rows.Scan(&end, &w.Seconds, &counts); err != nil {
			return out, err
		}
		if w.Counts, err = parseCounts(counts); err != nil {
			return out, err
		}
		w.End = time.Unix(0, end).UTC()
		start := w.Start()
		if !start.Before(from) {
			out.Windows = append(out.Windows, w)
		}
		switch d := start.Sub(covered); {
		case d >= tolerance:
			gap(covered, start)
		case d <= -tolerance && !start.Before(from):
			out.Overlap += min(-d, w.duration())
		}
		covered = later(covered, w.End)
	}
	if err := rows.Err(); err != nil {
		return out, err
	}
	if to.Sub(covered) >= tolerance {
		gap(covered, to)
	}
	return out, nil
}

func later(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

func (s *Store) newest(ctx context.Context, q queryer, source string, horizon time.Time) (time.Time, error) {
	var ns sql.NullInt64
	err := q.QueryRowContext(ctx, "SELECT max(end_ns) FROM windows WHERE source = ? AND end_ns > ?", source, horizon.UnixNano()).Scan(&ns)
	if err != nil || !ns.Valid {
		return time.Time{}, err
	}
	return time.Unix(0, ns.Int64).UTC(), nil
}

// Status describes how current a source is and what went wrong with its input.
type Status struct {
	// Policy and irreversible floor observed in this same read transaction.
	Retention time.Duration `json:"-"`
	Cutoff    time.Time     `json:"-"`

	State       string    // fresh, stale or empty
	Windows     int       // stored and not expired
	Oldest      time.Time // start of the oldest window
	Newest      time.Time // end of the newest window, idle or not
	LastReceipt time.Time // end of the newest window with datagrams from the exporter
	Lag         time.Duration
	StaleAfter  time.Duration
	Problems    Tally // by the minute they were recorded, within the retention
}

// Status describes stored data. It says nothing about the health of the gateway.
func (s *Store) Status(ctx context.Context, source string) (Status, error) {
	out := Status{State: "empty", StaleAfter: 2 * time.Minute, Problems: Tally{}}
	if err := CheckSource(source); err != nil {
		return out, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	now := s.now()
	if err := s.loadPolicy(ctx, tx, now); err != nil {
		return out, err
	}
	out.Retention = s.policy.Retention
	out.Cutoff = s.horizon(now).UTC()
	horizon := out.Cutoff.UnixNano()
	problems, err := tx.QueryContext(ctx, "SELECT reason, sum(count) FROM problems WHERE source = ? AND minute_ns > ? GROUP BY reason", source, horizon)
	if err != nil {
		return out, err
	}
	defer problems.Close()
	for problems.Next() {
		var reason Reason
		var n int
		if err := problems.Scan(&reason, &n); err != nil {
			return out, err
		}
		out.Problems[reason] = n
	}
	if err := problems.Err(); err != nil {
		return out, err
	}
	var oldest sql.NullInt64
	if err := tx.QueryRowContext(ctx, "SELECT count(*), min(start_ns) FROM windows WHERE source = ? AND end_ns > ?", source, horizon).Scan(&out.Windows, &oldest); err != nil {
		return out, err
	}
	if out.Windows == 0 {
		return out, nil
	}
	out.Oldest = time.Unix(0, oldest.Int64).UTC()

	rows, err := tx.QueryContext(ctx, "SELECT end_ns, seconds, counts FROM windows WHERE source = ? AND end_ns > ? ORDER BY end_ns DESC", source, horizon)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	var recent []float64
	for rows.Next() && (len(recent) < 60 || out.LastReceipt.IsZero()) {
		var end int64
		var seconds float64
		var text string
		if err := rows.Scan(&end, &seconds, &text); err != nil {
			return out, err
		}
		c, err := parseCounts(text)
		if err != nil {
			return out, err
		}
		t := time.Unix(0, end).UTC()
		if len(recent) == 0 {
			out.Newest = t
		}
		if len(recent) < 60 {
			recent = append(recent, seconds)
		}
		if out.LastReceipt.IsZero() && c[datagrams] > c[rejected] {
			out.LastReceipt = t
		}
	}
	if err := rows.Err(); err != nil {
		return out, err
	}
	slices.Sort(recent)
	typical := time.Duration(recent[len(recent)/2] * float64(time.Second))
	out.StaleAfter = max(out.StaleAfter, 3*typical)
	out.Lag = max(0, now.Sub(out.Newest))
	out.State = "fresh"
	if out.Lag > out.StaleAfter {
		out.State = "stale"
	}
	return out, nil
}
