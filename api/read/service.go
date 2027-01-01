// Package read serves the private v1 API under the existing session middleware.
package read

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"time"

	"github.com/StealthCat/FlowWatch/api/auth"
	contract "github.com/StealthCat/FlowWatch/contracts/api"
	"github.com/StealthCat/FlowWatch/services/summary"
)

type object = map[string]any

type History interface {
	Status(context.Context, string) (summary.Status, error)
	Read(context.Context, string, time.Time, time.Time) (summary.Result, error)
}

type Config struct {
	Auth             *auth.Service
	Contracts        string
	History          History
	Source           string
	SummaryRetention time.Duration
	Detail           *ClickHouse // nil keeps detail switched off
	Timeout          time.Duration
	// Routes adds private routes behind the same sign-in. Each handler checks its own permission.
	Routes []func(*http.ServeMux)
}

type service struct {
	Config
	pages                   snapshots
	historySlot             chan struct{}
	summaryPool, detailPool capacity
	probes                  chan struct{}
}

type capacity struct {
	admission, slots chan struct{}
}

func bounded(admit, active int) capacity {
	return capacity{make(chan struct{}, admit), make(chan struct{}, active)}
}

type span struct {
	From time.Time `json:"from_utc"`
	To   time.Time `json:"to_utc"`
}
type request struct {
	Range     span
	Source    string `json:"source_id"`
	Bucket    int    `json:"bucket_seconds"`
	Limit     int
	Cursor    string
	Order     string `json:"order_by"`
	Dimension string
	Filter    filter
	Entity    struct{ Value string }
}

// New installs local sign-in and the contract routes on one protected mux.
func New(cfg Config) (http.Handler, error) {
	if cfg.Auth == nil || cfg.History == nil || summary.CheckSource(cfg.Source) != nil ||
		cfg.SummaryRetention < time.Hour || cfg.SummaryRetention > summary.MaxRetention ||
		cfg.Timeout <= 0 || cfg.Timeout > 30*time.Second {
		return nil, errors.New("invalid read service configuration")
	}
	api, err := contract.Load(cfg.Contracts)
	if err != nil {
		return nil, err
	}
	// Two concurrent overviews request six rankings and four windows.
	// Reserve one of four active queries for status and windows so
	// stalled detail reads cannot starve summaries.
	s := &service{
		Config: cfg, pages: newSnapshots(), historySlot: make(chan struct{}, 1),
		summaryPool: bounded(4, 1), detailPool: bounded(6, 3), probes: make(chan struct{}, 3),
	}
	mux := http.NewServeMux()
	cfg.Auth.Register(mux)
	for _, op := range api {
		perm := auth.ReadDetail
		switch op.ID {
		case "getStatus", "queryWindows":
			perm = auth.ReadSummary
		case "queryRankings", "queryFlows", "queryEntity":
		default:
			return nil, errors.New("unknown read operation")
		}
		if op.Permission != string(perm) {
			return nil, errors.New("unexpected permission")
		}
		mux.HandleFunc(op.Method+" "+op.Path, func(w http.ResponseWriter, r *http.Request) { s.serve(w, r, op, perm) })
	}
	for _, add := range cfg.Routes {
		add(mux)
	}
	return cfg.Auth.Protect(mux), nil
}

type failure struct {
	status int
	code   string
}

func (f failure) Error() string { return f.code }

var (
	unavailable   = failure{503, "unavailable"}
	timeout       = failure{504, "timeout"}
	forbidden     = failure{403, "forbidden"}
	expired       = failure{410, "cursor_expired"}
	invalidCursor = failure{400, "invalid_cursor"}
	invalid       = failure{400, "invalid_request"}
)

func fail(w http.ResponseWriter, err error) {
	var f failure
	switch {
	case errors.Is(err, auth.ErrSignedOut):
		f = failure{401, "sign_in_required"}
	case errors.Is(err, auth.ErrForbidden):
		f = forbidden
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		f = timeout
	case !errors.As(err, &f):
		f = unavailable
	}
	w.WriteHeader(f.status)
	json.NewEncoder(w).Encode(object{"error": f.code})
}

func (s *service) serve(w http.ResponseWriter, r *http.Request, op *contract.Operation, p auth.Permission) {
	w.Header().Set("Content-Type", "application/json")
	pool := s.summaryPool
	if p == auth.ReadDetail {
		pool = s.detailPool
	}
	ctx, cancel := context.WithTimeout(r.Context(), s.Timeout)
	defer cancel()
	if err := s.Auth.Allowed(ctx, p); err != nil {
		fail(w, err)
		return
	}
	if p == auth.ReadDetail && s.Detail == nil {
		fail(w, forbidden)
		return
	}
	id, role, err := s.Auth.Principal(ctx)
	if err != nil {
		fail(w, err)
		return
	}
	select {
	case pool.admission <- struct{}{}:

	default:
		w.Header().Set("Retry-After", "1")
		fail(w, failure{429, "too_many_requests"})
		return
	}
	active, admitted := false, true
	release := func() {
		if active {
			<-pool.slots
			active = false
		}
		if admitted {
			<-pool.admission
			admitted = false
		}
	}
	defer release()
	var q request
	var body []byte
	if op.ID != "getStatus" {
		mt, _, e := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if e != nil || mt != "application/json" {
			fail(w, failure{415, "json_required"})
			return
		}
		body, err = io.ReadAll(http.MaxBytesReader(w, r.Body, 16<<10))
		if err != nil {
			var tooBig *http.MaxBytesError
			if errors.As(err, &tooBig) {
				fail(w, failure{413, "invalid_request"})
			} else {
				fail(w, invalid)
			}
			return
		}
		if err = op.CheckRequest(body); err != nil {
			fail(w, failure{400, err.Error()})
			return
		}
		q.Limit = map[string]int{"queryWindows": 5000, "queryFlows": 50, "queryRankings": 10}[op.ID]
		if op.ID == "queryEntity" {
			q.Bucket = 300
		}
		if json.Unmarshal(body, &q) != nil {
			fail(w, invalid)
			return
		}
		// Both history stores use signed nanosecond epochs.
		for _, at := range []time.Time{q.Range.From, q.Range.To} {
			if !time.Unix(0, at.UnixNano()).Equal(at) {
				fail(w, failure{400, "invalid_range"})
				return
			}
		}
	}
	page, err := s.pages.open(id, op.ID, body, q.Cursor)
	if err != nil {
		fail(w, err)
		return
	}
	select {
	case pool.slots <- struct{}{}:
		active = true
	case <-ctx.Done():
		fail(w, ctx.Err())
		return
	}
	guard := responseGuard{releasePool: release, detail: s.Detail, allowed: s.Auth.Allowed}
	defer func() {
		if guard.cancelProbe != nil {
			guard.cancelProbe()
			<-s.probes
		}
	}()
	out, err := s.query(ctx, op.ID, p, role, q, page, &guard)
	guard.release(ctx, w, p, out, err)
}

type responseGuard struct {
	until       time.Time
	binding     grantID
	policy      *detailPolicy
	releasePool func()
	probe       context.Context
	cancelProbe context.CancelFunc
	detail      *ClickHouse
	allowed     func(context.Context, auth.Permission) error
}

// Repeat the policy read after aggregation and serialization. All
// optional status work shares one deadline, including the last hold.
func (g responseGuard) finalGrant(ctx context.Context) (*grantHold, error) {
	if !g.binding.policyBound {
		return nil, unavailable
	}
	if g.policy != nil {
		after, e := g.detail.policy(ctx, &g.binding)
		if e == nil && !after.enabled {
			return nil, forbidden
		}
		if e != nil || after != *g.policy {
			return nil, unavailable
		}
	}
	return g.detail.acquire(ctx, g.binding)
}

func (g responseGuard) release(ctx context.Context, w http.ResponseWriter, p auth.Permission, out object, err error) {
	var result []byte
	if err == nil {
		result, err = json.Marshal(out)
	}
	// Never stream a partial response before checking for revocation.
	if e := g.allowed(ctx, p); e != nil {
		fail(w, e)
		return
	}
	if ctx.Err() != nil {
		fail(w, ctx.Err())
		return
	}
	if err != nil {
		fail(w, err)
		return
	}
	var h *grantHold
	complete := false
	if g.binding.revision != 0 {
		checkCtx := ctx
		if g.probe != nil {
			checkCtx = g.probe
		}
		h, err = g.finalGrant(checkCtx)
		if h != nil {
			defer func() { h.finish(complete && checkCtx.Err() == nil) }()
		}
		if err != nil && g.probe == nil {
			fail(w, err)
			return
		}
		if e := g.allowed(ctx, auth.ReadDetail); e != nil {
			complete = checkCtx.Err() == nil
			fail(w, e)
			return
		}
		if ctx.Err() != nil {
			fail(w, ctx.Err())
			return
		}
		if err == nil && (checkCtx.Err() != nil || !time.Now().Before(h.expires)) {
			err = unavailable
		}
		if err != nil {
			complete = checkCtx.Err() == nil
			if g.probe == nil {
				fail(w, err)
				return
			}
			// Only the optional status fields may degrade. Recheck authorization
			// and the summary lifetime even when the detail deadline has elapsed.
			for _, key := range []string{"flows", "rankings", "entities"} {
				out["capabilities"].(object)[key] = "unavailable"
			}
			out["retention"].(object)["detail_seconds"] = nil
			result, err = json.Marshal(out)
			if err != nil {
				fail(w, unavailable)
				return
			}
			if e := g.allowed(ctx, p); e != nil {
				fail(w, e)
				return
			}
			if ctx.Err() != nil {
				fail(w, ctx.Err())
				return
			}
		}
	}
	if !g.until.IsZero() && !time.Now().Before(g.until) {
		complete = true
		// A boundary passed during aggregation, serialization or the auth recheck.
		fail(w, unavailable)
		return
	}
	n, e := w.Write(result)
	complete = e == nil && n == len(result) && ctx.Err() == nil
}

func (s *service) query(ctx context.Context, op string, perm auth.Permission, role auth.Role, q request, page *page, guard *responseGuard) (object, error) {
	// The history handle refreshes mutable retention policy on each operation.
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case s.historySlot <- struct{}{}:
	}
	// The session may have ended while the body was arriving or the
	// request was queued behind a different history read.
	if err := s.Auth.Allowed(ctx, perm); err != nil {
		<-s.historySlot
		return nil, err
	}
	st, err := s.historyStatus(ctx)
	var result summary.Result
	unknown := q.Source != "" && q.Source != s.Source

	if err == nil && op == "queryWindows" && !unknown {
		if err = s.Auth.Allowed(ctx, perm); err == nil {
			result, err = s.History.Read(ctx, s.Source, q.Range.From, q.Range.To)
			if err == nil {
				// The store may have shortened its policy while the read was pending.
				st, err = s.historyStatus(ctx)
			}
		}
	}
	<-s.historySlot
	if err != nil {
		return nil, err
	}

	retention := min(st.Retention, s.SummaryRetention)
	cutoff := time.Now().UTC().Add(-retention)
	if st.Cutoff.After(cutoff) {
		cutoff = st.Cutoff
	}
	st = trimFreshness(st, cutoff)
	fresh := freshness(st)
	for _, end := range []time.Time{st.Newest, st.LastReceipt} {
		if !end.IsZero() {
			earlierDeadline(&guard.until, end.Add(retention))
		}
	}
	switch op {
	case "getStatus":
		guard.releasePool()
		return s.status(ctx, role, fresh, retention, guard)
	case "queryWindows":
		if !unknown {
			trimSummary(&result, q.Range, cutoff)
			for _, w := range result.Windows {
				earlierDeadline(&guard.until, w.End.Add(retention))
			}
		}
		return s.windows(ctx, q, result, unknown, page, fresh)
	}
	if err = s.Auth.Allowed(ctx, auth.ReadDetail); err != nil {
		return nil, err
	}
	var binding grantID
	policy, err := s.Detail.policy(ctx, &binding)
	if err != nil {
		return nil, err
	}
	if !policy.enabled {
		if page.snap != nil {
			return nil, expired
		}
		return nil, forbidden
	}
	if err = s.Auth.Allowed(ctx, auth.ReadDetail); err != nil {
		return nil, err
	}
	rows, err := s.Detail.read(ctx, s.Source, q, binding)
	if err != nil {
		return nil, err
	}
	guard.binding = binding
	guard.policy = &policy
	kept := rows[:0]
	for _, row := range rows {
		if !row.at.Before(policy.floor) {
			kept = append(kept, row)
			earlierDeadline(&guard.until, row.at.UTC().Truncate(time.Hour).Add(policy.retention))
		}
	}
	return s.detail(ctx, op, q, kept, page, fresh, policy.floor)
}

func freshness(st summary.Status) object {
	var end, receipt, lag any
	if !st.Newest.IsZero() {
		end = st.Newest
		lag = st.Lag.Seconds()
	}
	if !st.LastReceipt.IsZero() {
		receipt = st.LastReceipt
	}
	return object{"state": st.State, "newest_window_end_utc": end, "last_receipt_utc": receipt, "lag_seconds": lag, "stale_after_seconds": st.StaleAfter.Seconds()}
}

func (s *service) status(ctx context.Context, role auth.Role, fresh object, retention time.Duration, guard *responseGuard) (object, error) {
	state, other := "not_permitted", "not_permitted"
	var retained any
	if role == auth.Admin {
		state, other = "disabled", "disabled"
		if s.Detail != nil {
			err := s.Auth.Allowed(ctx, auth.ReadDetail)
			if err == nil {
				select {
				case s.probes <- struct{}{}:
					guard.probe, guard.cancelProbe = context.WithTimeout(ctx, s.Timeout/2)
				default:
					state = "unavailable"
				}
				if guard.probe != nil {
					// A failed detail backend must not consume the entire status deadline.
					var binding grantID
					policy, e := s.Detail.policy(guard.probe, &binding)
					switch {
					case e != nil:
						state = "unavailable"
					case policy.enabled:
						guard.binding = binding
						guard.policy = &policy
						state = "available"
						retained = int(policy.retention.Seconds())
					}
				}
			} else if !errors.Is(err, auth.ErrForbidden) {
				return nil, err
			}
		}
	}
	caps := object{"summary_windows": "available", "rankings": state, "flows": state, "entities": state, "identity": other, "export": other}
	return object{"now_utc": time.Now().UTC(), "capabilities": caps, "freshness": fresh,
		"sources":   []object{{"source_id": s.Source, "freshness": fresh}},
		"retention": object{"summary_seconds": int(retention.Seconds()), "detail_seconds": retained},
		"limits":    object{"summary_range_seconds": 2592000, "detail_range_seconds": 86400, "windows_page": 5000, "flows_page": 200, "rankings": 100}}, nil
}
