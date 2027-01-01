package inbox

import (
	"time"

	"github.com/StealthCat/FlowWatch/services/alerts"
)

const (
	lookback = 24 * time.Hour
	maxSpans = 100
)

// unusable lists the evaluator's reasons for not judging a window.
var unusable = map[string]bool{"planned quiet period": true, "discontinuous coverage": true, "unreliable counters": true,
	"no accepted datagrams": true, "unknown sampling": true, "incomplete decoding": true, "no decoded records": true,
	"sampling changed": true, "insufficient history": true, "waiting for input": true}

type span struct {
	From *string `json:"from_utc"`
	To   *string `json:"to_utc"`
}

type previewBody struct {
	Status    string     `json:"status"` // ok, insufficient or unavailable
	Reason    *string    `json:"reason"`
	Range     span       `json:"range"`
	Limits    limitsBody `json:"limits"`
	Stored    int        `json:"stored_windows"`
	Evaluated int        `json:"evaluated_windows"`
	Missing   float64    `json:"missing_seconds"`
	Open      float64    `json:"open_seconds"`
	Opened    int        `json:"opened"`
	Spans     []span     `json:"spans"` // the newest ones, oldest first
}

// replay runs the real evaluator over past windows. Past maintenance is not known, so it is not applied.
func replay(p alerts.Policy, ws []alerts.Window, from, to time.Time) (previewBody, error) {
	out := previewBody{Status: "insufficient", Range: span{stamp(from), stamp(to)}, Limits: limits(p), Spans: []span{}, Missing: to.Sub(from).Seconds()}
	waiting := "waiting for input"
	out.Reason = &waiting
	if len(ws) == 0 {
		return out, nil
	}
	// Time before the first stored window is unknown, so it is not counted as silence.
	start := ws[0].End.Add(-time.Duration(ws[0].Seconds * float64(time.Second)))
	e, err := alerts.New(p, start)
	if err != nil {
		return out, err
	}
	var opened time.Time
	note := func(t *alerts.Transition) {
		if t == nil {
			return
		}
		if t.To == alerts.Active {
			opened = t.At
			out.Opened++
		} else if !opened.IsZero() && t.To == alerts.Resolved {
			out.Spans = append(out.Spans, span{stamp(opened), stamp(t.At)})
			out.Open += t.At.Sub(opened).Seconds()
			opened = time.Time{}
		}
	}
	clock := start
	advance := func(until time.Time) {
		for clock = clock.Add(time.Minute); clock.Before(until); clock = clock.Add(time.Minute) {
			note(e.Tick(clock))
		}
		clock = until
	}
	for _, w := range ws {
		if w.End.After(to) {
			break
		}
		if p.Kind == alerts.Stall {
			advance(w.End)
		}
		note(e.Observe(w))
		out.Stored++
		out.Missing -= w.Seconds
		if !unusable[e.Reason] {
			out.Evaluated++
		}
	}
	if p.Kind == alerts.Stall {
		advance(to)
		note(e.Tick(to))
	}
	out.Missing = max(0, out.Missing)
	if out.Evaluated == 0 {
		if out.Stored > 0 {
			reason := e.Reason
			out.Reason = &reason
			if reason != "insufficient history" {
				out.Status = "unavailable"
			}
		}
		return out, nil
	}
	if !opened.IsZero() {
		out.Spans = append(out.Spans, span{stamp(opened), nil})
		out.Open += to.Sub(opened).Seconds()
	}
	if n := len(out.Spans); n > maxSpans {
		out.Spans = out.Spans[n-maxSpans:]
	}
	out.Status, out.Reason = "ok", nil
	return out, nil
}
