package inbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"time"

	"github.com/StealthCat/FlowWatch/services/alerts"
)

const maxBody = 4 << 10

type limitsBody struct {
	Threshold float64 `json:"threshold"`
	Clear     float64 `json:"clear"`
	Hold      float64 `json:"hold_seconds"`
	Cooldown  float64 `json:"cooldown_seconds"`
}

type windowBody struct {
	Start           *string `json:"start_utc"`
	End             *string `json:"end_utc"`
	Datagrams       string  `json:"datagrams"`
	Rejected        string  `json:"rejected"`
	Invalid         string  `json:"invalid"`
	MissingTemplate string  `json:"missing_template"`
	Records         string  `json:"records"`
}

type evidenceBody struct {
	Value     float64     `json:"value"`
	Baseline  *float64    `json:"baseline"`
	Samples   int         `json:"samples"`
	Sustained float64     `json:"sustained_seconds"`
	Window    *windowBody `json:"window"`
}

type stepBody struct {
	At       *string       `json:"at_utc"`
	To       alerts.Phase  `json:"to"`
	Reason   string        `json:"reason"`
	Evidence *evidenceBody `json:"evidence"` // null for a limit change or once it has expired
}

type incidentBody struct {
	ID       string       `json:"id"`
	Rule     string       `json:"rule_id"`
	Source   string       `json:"source_id"`
	Kind     alerts.Kind  `json:"kind"`
	Severity string       `json:"severity"`
	Phase    alerts.Phase `json:"phase"`
	Revision int64        `json:"revision"`
	Started  *string      `json:"started_utc"`
	Opened   *string      `json:"opened_utc"`
	Resolved *string      `json:"resolved_utc"`
	Snoozed  *string      `json:"snoozed_until_utc"`
	Limits   limitsBody   `json:"limits"`
	Timeline []stepBody   `json:"timeline"`
}

type ruleBody struct {
	ID        string       `json:"id"`
	Source    string       `json:"source_id"`
	Kind      alerts.Kind  `json:"kind"`
	Severity  string       `json:"severity"`
	Phase     alerts.Phase `json:"phase"`
	Reason    string       `json:"reason"`
	Revision  int64        `json:"revision"`
	LastInput *string      `json:"last_input_utc"`
	Quiet     *string      `json:"quiet_until_utc"`
	QuietRev  int64        `json:"maintenance_revision"`
	Limits    limitsBody   `json:"limits"`
}

type can struct {
	Triage bool `json:"triage"`
	Rules  bool `json:"rules"`
}

type evaluation struct {
	State  string  `json:"state"` // running or suspended
	Reason *string `json:"reason"`
}

type listBody struct {
	Now     *string `json:"now_utc"`
	Through *string `json:"evaluated_through_utc"`
	// Evaluation says whether the rules are being judged at all.
	Evaluation evaluation     `json:"evaluation"`
	Can        can            `json:"can"`
	Rules      []ruleBody     `json:"rules"`
	Incidents  []incidentBody `json:"incidents"`
}

func stamp(t time.Time) *string {
	if t.IsZero() {
		return nil
	}
	s := t.UTC().Format(time.RFC3339Nano)
	return &s
}

func limits(p alerts.Policy) limitsBody {
	return limitsBody{p.Threshold, p.Clear, p.Hold.Seconds(), p.Cooldown.Seconds()}
}

func evidence(x step) *evidenceBody {
	e := x.evidence
	if e == (alerts.Evidence{}) {
		return nil
	}
	out := &evidenceBody{Value: e.Value, Samples: e.Samples, Sustained: e.Sustained.Seconds()}
	if e.Baseline > 0 {
		out.Baseline = &e.Baseline
	}
	if w := e.Window; !w.End.IsZero() {
		out.Window = &windowBody{stamp(w.End.Add(-time.Duration(w.Seconds * float64(time.Second)))), stamp(w.End), count(w.Datagrams),
			count(w.Rejected), count(w.Invalid), count(w.MissingTemplate), count(w.Records)}
	}
	return out
}

// list must be called with the lock held.
func (s *Service) list(now time.Time, admin bool) listBody {
	halted := s.cfg.Suspended + s.halted // never both
	may := admin && halted == ""         // nothing can be changed without a state
	out := listBody{Now: stamp(now), Through: stamp(s.through), Evaluation: evaluation{State: "running"}, Can: can{may, may}, Rules: []ruleBody{}, Incidents: []incidentBody{}}
	why := halted
	if why == "" {
		why = s.trouble
	}
	if why != "" {
		out.Evaluation = evaluation{"suspended", &why}
	}
	for _, r := range s.rules {
		reason, p := r.eval.Reason, r.eval.Policy
		if r.confirm {
			reason, p = "limits need confirmation", policy(r.Kind, r.Threshold, r.Hold)
		}
		out.Rules = append(out.Rules, ruleBody{r.ID, r.Source, r.Kind, r.Severity, r.eval.Phase, reason, r.revision, stamp(r.lastInput), stamp(r.quiet), r.quietRev, limits(p)})
		for _, i := range r.incidents {
			b := incidentBody{i.id, r.ID, r.Source, r.Kind, r.Severity, i.phase, i.revision, stamp(i.started), stamp(i.opened), stamp(i.ended), stamp(i.snoozed), limits(i.policy), []stepBody{}}
			for _, x := range i.steps {
				b.Timeline = append(b.Timeline, stepBody{stamp(x.at), x.to, x.reason, evidence(x)})
			}
			out.Incidents = append(out.Incidents, b)
		}
	}
	return out
}

// Register adds the routes. The sign-in service must wrap the mux, for the session and the origin check.
func (s *Service) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/alerts", s.serveList)
	for path, h := range map[string]http.HandlerFunc{
		"actions": s.serveAction, "maintenance": s.serveMaintenance, "preview": s.servePreview, "rules": s.serveRule,
	} {
		// Answer before the handler sees the body. A denial is the same whether or not the target exists.
		mux.HandleFunc("POST /api/alerts/"+path, func(w http.ResponseWriter, r *http.Request) {
			if actor, err := s.cfg.Access.Manage(r.Context()); err != nil {
				if errors.Is(err, ErrForbidden) {
					s.audit(actor, path, "denied", "not_permitted", "")
				}
				deny(w, err)
				return
			}
			h(w, r)
		})
	}
}

func send(w http.ResponseWriter, code int, body any) {
	b, err := json.Marshal(body)
	if err != nil {
		code, b = http.StatusInternalServerError, []byte(`{"error":"unavailable"}`)
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(code)
	w.Write(b)
}

func fail(w http.ResponseWriter, code int, name string) {
	send(w, code, map[string]string{"error": name})
}

func deny(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrSignedOut):
		fail(w, http.StatusUnauthorized, "sign_in_required")
	case errors.Is(err, ErrForbidden):
		fail(w, http.StatusForbidden, "forbidden")
	default:
		fail(w, http.StatusServiceUnavailable, "unavailable")
	}
}

// audit holds opaque IDs and fixed codes only, like the events of api/auth.
func (s *Service) audit(actor, action, result, reason, target string) {
	s.cfg.Log.Info("audit", "actor", actor, "action", action, "result", result, "reason", reason, "target", target)
}

func read(r *http.Request, into any) error {
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/json" {
		return errInvalid
	}
	b, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
	if err != nil || len(b) > maxBody {
		return errInvalid
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if d.Decode(into) != nil || d.Decode(new(any)) != io.EOF {
		return errInvalid
	}
	return nil
}

func (s *Service) serveList(w http.ResponseWriter, r *http.Request) {
	if err := s.cfg.Access.Read(r.Context()); err != nil {
		deny(w, err)
		return
	}
	out, err := s.snapshot(r.Context())
	if err != nil {
		deny(w, err)
		return
	}
	send(w, http.StatusOK, out)
}

// snapshot asks for both permissions under the lock, because the session can end while the request waits
// for it. Only a clear "forbidden" makes a viewer. Any other failure goes back to the caller.
func (s *Service) snapshot(ctx context.Context) (listBody, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, denied := s.cfg.Access.Manage(ctx)
	if denied != nil && !errors.Is(denied, ErrForbidden) {
		return listBody{}, denied
	}
	if err := s.cfg.Access.Read(ctx); err != nil {
		return listBody{}, err
	}
	now := s.cfg.Now()
	for _, x := range s.rules {
		x.wake(now)
	}
	s.expire(now)
	return s.list(now, denied == nil), nil
}

// write applies one change. It asks for the permission again under the lock, right before the change,
// because the body can arrive slowly and other changes can take their turn first.
func (s *Service) write(w http.ResponseWriter, r *http.Request, action, target string, bad error, apply func(now time.Time) error) {
	s.mu.Lock()
	actor, denied := s.cfg.Access.Manage(r.Context())
	err := bad
	if denied == nil && err == nil && s.cfg.Suspended+s.halted != "" {
		err = errSuspended
	}
	if denied == nil && err == nil {
		now := s.cfg.Now()
		for _, x := range s.rules {
			x.wake(now)
		}
		s.expire(now)
		var back []byte
		if back, err = s.before(); err != nil {
			err = errUnsaved
		} else if err = apply(now); err == nil {
			err = s.commit(back, now)
		}
	}
	s.mu.Unlock()
	if denied != nil {
		s.audit(actor, action, "denied", "revoked", "")
		deny(w, denied)
		return
	}
	var no refusal
	if errors.As(err, &no) {
		code := http.StatusConflict
		if no == errInvalid {
			code, target = http.StatusBadRequest, "" // it may hold input
		} else if no == errChanged && (action == "acknowledge" || action == "snooze" || action == "unsnooze") {
			target = "" // the ID may have matched nothing
		}
		s.audit(actor, action, "refused", string(no), target)
		if no == errUnsaved || no == errSuspended || no == errUnconfirmed {
			fail(w, http.StatusServiceUnavailable, "unavailable")
			return
		}
		fail(w, code, string(no))
		return
	}
	s.audit(actor, action, "ok", "", target)
	send(w, http.StatusOK, struct{}{})
}

func parseTime(text string) (time.Time, error) {
	t, err := time.Parse(time.RFC3339, text)
	if err != nil || t.IsZero() {
		return t, errInvalid
	}
	return t.UTC(), nil
}

func (s *Service) serveAction(w http.ResponseWriter, r *http.Request) {
	var b struct {
		ID       string  `json:"id"`
		Revision int64   `json:"revision"`
		Action   string  `json:"action"`
		Until    *string `json:"until_utc"`
	}
	err := read(r, &b)
	name := "alert"
	switch b.Action {
	case "acknowledge", "snooze", "unsnooze":
		name = b.Action
	default:
		err = errInvalid
	}
	var until time.Time
	if err == nil && (b.Until != nil) != (b.Action == "snooze") {
		err = errInvalid
	}
	if err == nil && b.Until != nil {
		until, err = parseTime(*b.Until)
	}
	s.write(w, r, name, b.ID, err, func(now time.Time) error { return s.act(b.ID, b.Revision, b.Action, until, now) })
}

func (s *Service) serveMaintenance(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Source   string  `json:"source_id"`
		Revision int64   `json:"revision"`
		Until    *string `json:"until_utc"`
	}
	err := read(r, &b)
	var until time.Time
	if err == nil && b.Until != nil {
		until, err = parseTime(*b.Until)
	}
	name := "maintenance_on"
	if b.Until == nil {
		name = "maintenance_off"
	}
	s.write(w, r, name, b.Source, err, func(now time.Time) error { return s.maintain(b.Source, b.Revision, until, now) })
}

type limitRequest struct {
	Rule      string  `json:"rule_id"`
	Threshold float64 `json:"threshold"`
	Hold      int64   `json:"hold_seconds"`
}

func (l limitRequest) hold() (time.Duration, error) {
	if l.Hold < 0 || l.Hold > 86400 {
		return 0, errInvalid
	}
	return time.Duration(l.Hold) * time.Second, nil
}

func (s *Service) serveRule(w http.ResponseWriter, r *http.Request) {
	var b struct {
		limitRequest
		Revision int64 `json:"revision"`
	}
	err := read(r, &b)
	hold, bad := b.hold()
	if err == nil {
		err = bad
	}
	s.write(w, r, "limits", b.Rule, err, func(now time.Time) error { return s.change(b.Rule, b.Revision, b.Threshold, hold, now) })
}

func (s *Service) servePreview(w http.ResponseWriter, r *http.Request) {
	var b limitRequest
	err := read(r, &b)
	hold, bad := b.hold()
	if err == nil {
		err = bad
	}
	var p alerts.Policy
	var source string
	s.mu.Lock()
	// The body can arrive slowly and the lock can be busy, so ask again before anything is looked up or read.
	if _, e := s.cfg.Access.Manage(r.Context()); e != nil {
		s.mu.Unlock()
		deny(w, e)
		return
	}
	to := s.through
	if x := s.rule(b.Rule); err == nil && x != nil {
		p, source = policy(x.Kind, b.Threshold, hold), x.Source
		if _, e := alerts.New(p, s.cfg.Now()); e != nil {
			err = errInvalid
		}
	} else {
		err = errInvalid
	}
	s.mu.Unlock()
	if err != nil {
		fail(w, http.StatusBadRequest, string(errInvalid))
		return
	}
	if to.IsZero() {
		to = s.cfg.Now()
	}
	from := to.Add(-min(lookback, s.cfg.Retention))
	ctx, cancel := context.WithTimeout(r.Context(), s.cfg.Timeout)
	defer cancel()
	ws, err := s.cfg.History(ctx, source, from, to)
	var out previewBody
	if err == nil {
		out, err = replay(p, ws, from, to)
	}
	if _, e := s.cfg.Access.Manage(r.Context()); e != nil {
		deny(w, e) // the session may have ended while the history was read
		return
	}
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		fail(w, http.StatusGatewayTimeout, "timeout")
	case errors.Is(err, ErrBusy):
		w.Header().Set("Retry-After", "1")
		fail(w, http.StatusTooManyRequests, "too_many_requests")
	case err != nil:
		fail(w, http.StatusServiceUnavailable, "unavailable")
	default:
		send(w, http.StatusOK, out)
	}
}
