package read

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/StealthCat/FlowWatch/services/summary"
)

// A restored 24-hour store can come up before history applies the API's
// shorter limit. No history writer or cleanup runs after the fixture loads.
func TestRestoredSummaryLimit(t *testing.T) {
	l := setup(t, nil)
	l.start = time.Now().UTC().Truncate(time.Minute).Add(-90 * time.Minute)
	l.add(0, 999)
	l.add(45, 7)
	l.add(46, 9)
	l.config.SummaryRetention = time.Hour
	l.install()
	for range 2 {
		q := l.body()
		q["limit"] = 1
		first := l.query(l.viewer, "queryWindows", q, 200)
		assertRetained(t, first, 2)
		if first["next_cursor"] == nil {
			t.Fatal("missing next page")
		}
		q["cursor"] = first["next_cursor"]
		last := l.query(l.viewer, "queryWindows", q, 200)
		assertRetained(t, last, 2)
		if last["next_cursor"] != nil {
			t.Fatal("expired member in snapshot")
		}
		buckets := l.body()
		buckets["bucket_seconds"] = 3600
		assertRetained(t, l.query(l.admin, "queryWindows", buckets, 200), 2)
		l.install()
	}
}

// A successful store read with no policy is not evidence of an empty site.
type missingPolicy struct{ History }

func (m missingPolicy) Status(context.Context, string) (summary.Status, error) {
	return summary.Status{State: "empty"}, nil
}
func TestSummaryPolicyRefusal(t *testing.T) {
	l := setup(t, nil)
	l.start = time.Now().UTC().Truncate(time.Minute).Add(-3 * time.Hour)
	l.add(0, 999)
	l.config.SummaryRetention = time.Hour
	l.install()
	st := l.query(l.admin, "getStatus", nil, 200)
	if st["freshness"].(object)["state"] != "empty" || st["retention"].(object)["summary_seconds"] != float64(3600) {
		t.Fatal("expired freshness")
	}
	out := l.query(l.viewer, "queryWindows", l.body(), 200)
	cover := out["coverage"].(object)
	if cover["state"] != "none" || cover["gaps"].([]any)[0].(object)["reason"] != "expired" || out["range"].(object)["from_utc"] != utc(l.start) || len(out["rows"].([]any)) != 0 {
		t.Fatal("expired range was not preserved as unknown")
	}
	l.config.History = missingPolicy{l.store}
	l.install()
	l.query(l.admin, "getStatus", nil, 503)
	l.query(l.viewer, "queryWindows", l.body(), 503)
}

func TestExactSummaryExpiry(t *testing.T) {
	cutoff := time.Date(2026, 12, 1, 13, 0, 0, 123, time.UTC)
	for _, d := range []time.Duration{-1, 0, 1} {
		w := summary.Window{End: cutoff.Add(d), Seconds: 60}
		st := summary.Status{Newest: w.End, LastReceipt: w.End, State: "stale"}
		r := summary.Result{Windows: []summary.Window{w}}
		trimSummary(&r, span{cutoff.Add(-2 * time.Minute), cutoff.Add(time.Minute)}, cutoff)
		fresh := trimFreshness(st, cutoff)
		if (len(r.Windows) == 1) != (d > 0) || fresh.Newest.IsZero() != (d <= 0) || fresh.LastReceipt.IsZero() != (d <= 0) {
			t.Fatal("end cutoff", d)
		}
	}
}

type policyChange struct {
	History
	change func()
}

func (p policyChange) Read(ctx context.Context, source string, from, to time.Time) (summary.Result, error) {
	r, err := p.History.Read(ctx, source, from, to)
	p.change()
	return r, err
}

func TestSummaryChangeDuringRead(t *testing.T) {
	l := setup(t, nil)
	l.start = time.Now().UTC().Truncate(time.Minute).Add(-90 * time.Minute)
	l.add(0, 999)
	l.add(45, 7)
	l.add(46, 9)
	change := func(retention time.Duration) {
		writer, err := summary.Create(filepath.Join(filepath.Dir(l.path), "history.db"), summary.Policy{Retention: retention, MaxWindows: 1000})
		must(t, err)
		must(t, writer.Close())
	}
	q := l.body()
	q["limit"] = 1
	l.config.History = policyChange{l.store, func() { change(time.Hour) }}
	l.install()
	first := l.query(l.admin, "queryWindows", q, 200)
	assertRetained(t, first, 2)
	l.config.History = l.store
	l.install()
	for _, duration := range []time.Duration{time.Hour, 24 * time.Hour} {
		change(duration)
		if got := l.query(l.admin, "getStatus", nil, 200)["retention"].(object)["summary_seconds"]; got != duration.Seconds() {
			t.Fatal("stale policy", got)
		}
		assertRetained(t, l.query(l.admin, "queryWindows", q, 200), 2)
	}
}

func TestSummaryCursorAfterShortening(t *testing.T) {
	l := setup(t, nil)
	l.start = time.Now().UTC().Truncate(time.Minute).Add(-90 * time.Minute)
	l.add(0, 999)
	l.add(45, 7)
	q := l.body()
	q["limit"] = 1
	q["cursor"] = l.query(l.viewer, "queryWindows", q, 200)["next_cursor"]
	writer, err := summary.Create(filepath.Join(filepath.Dir(l.path), "history.db"), summary.Policy{Retention: time.Hour, MaxWindows: 1000})
	must(t, err)
	must(t, writer.Close())
	l.query(l.viewer, "queryWindows", q, 410)
}

func assertRetained(t *testing.T, answer object, windows int) {
	t.Helper()
	totals := answer["totals"].(object)
	if totals["counts"].(object)["octets"] != "16" || totals["windows"] != float64(windows) || totals["covered_seconds"] != float64(windows*60) {
		t.Fatal("expired data contributed to totals")
	}
	for _, row := range answer["rows"].([]any) {
		if row.(object)["counts"].(object)["octets"] == "999" {
			t.Fatal("expired row")
		}
	}
}
