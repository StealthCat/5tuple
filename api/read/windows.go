package read

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"slices"
	"time"

	"github.com/StealthCat/FlowWatch/services/summary"
)

func coverage(source string, gaps []summary.Gap, stored bool) object {
	reasons := []string{}
	list := []object{}
	for _, g := range gaps {
		if !slices.Contains(reasons, g.Reason) {
			reasons = append(reasons, g.Reason)
		}
		if len(list) < 1000 {
			list = append(list, object{"source_id": source, "start_utc": g.Start, "end_utc": g.End, "reason": g.Reason})
		}
	}
	state := "complete"
	if !stored {
		state = "none"
	} else if len(gaps) > 0 {
		state = "partial"
	}
	return object{"state": state, "reasons": reasons, "gaps": list, "gaps_truncated": len(gaps) > len(list)}
}

func counts(r summary.Result) object {
	m := object{}
	for name, n := range r.Totals() {
		m[name] = n.String()
	}
	return object{"windows": len(r.Windows), "covered_seconds": r.CoveredSeconds(), "counts": m}
}

func (s *service) windows(ctx context.Context, q request, r summary.Result, unknown bool, p *page, fresh object) (object, error) {
	if len(r.Windows) > 100000 {
		return nil, unavailable
	}
	cover := coverage(s.Source, r.Gaps, len(r.Windows) > 0)
	if unknown {
		cover["reasons"] = []string{"missing"}
	}
	size := time.Duration(q.Bucket) * time.Second
	if p.snap != nil || len(r.Windows) > q.Limit {
		var err error
		r.Windows, cover, err = pin(ctx, p, r.Windows, cover, func(w summary.Window) digest {
			b, _ := json.Marshal(w)
			return sha256.Sum256(b)
		})
		if err != nil {
			return nil, err
		}
	}
	rows := []object{}
	n := 0
	for i := 0; i < len(r.Windows); {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		w := r.Windows[i]
		start, end := w.Start(), w.End
		j := i + 1
		if size > 0 {
			start = start.Truncate(size)
			end = start.Add(size)
			for j < len(r.Windows) && r.Windows[j].Start().Before(end) {
				j++
			}
		}
		if n >= p.offset && len(rows) < q.Limit {
			row := counts(summary.Result{Windows: r.Windows[i:j]})
			row["start_utc"], row["end_utc"], row["source_id"] = start, end, s.Source
			rows = append(rows, row)
		}
		i = j
		n++
	}
	return object{"range": q.Range, "rows": rows, "totals": counts(r), "coverage": cover, "freshness": fresh, "next_cursor": p.next(p.offset+len(rows), n)}, nil
}
