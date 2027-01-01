package alerts

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"time"

	"github.com/StealthCat/FlowWatch/api/auth"
	inbox "github.com/StealthCat/FlowWatch/features/alerts"
	"github.com/StealthCat/FlowWatch/services/alerts"
	"github.com/StealthCat/FlowWatch/services/summary"
)

const (
	// delay is how long a finished window may take to arrive. Time is judged only after that.
	delay   = time.Minute
	poll    = 15 * time.Second
	stretch = 24 * time.Hour // most history that is evaluated, and saved, in one step
	late    = time.Hour      // how far before the newest window another one may start
	// patience is how long a pause may be before an empty history no longer proves silence.
	patience = 5 * time.Minute
	waiting  = 4 // previews that may wait for the history
)

type Options struct {
	Auth               *auth.Service
	History            string // path of the summary history. Alerts open it on their own
	Source             string
	Retention, Timeout time.Duration
	Rules, State       string // paths. Both are needed
	Log                *slog.Logger
}

// Unit is a running inbox.
type Unit struct {
	inbox     *inbox.Service
	store     *summary.Store
	file      *file // nil while the state cannot be used
	source    string
	retention time.Duration
	timeout   time.Duration
	now       func() time.Time
	slot      chan struct{} // one read at a time
	queue     chan struct{}
	log       *slog.Logger
}

// Open fails if the configuration is wrong. A state that cannot be used is no such failure:
// the routes then work, and say that nothing is evaluated.
func Open(o Options) (*Unit, error) { return open(o, time.Now) }

func open(o Options, now func() time.Time) (*Unit, error) {
	if o.Auth == nil || o.Rules == "" || o.State == "" || o.Log == nil {
		return nil, errors.New("alerts need sign-in, a rules file, a state file and a log")
	}
	rules, err := readRules(o.Rules, o.Source, now())
	if err != nil {
		return nil, err
	}
	store, err := summary.Open(o.History)
	if err != nil {
		return nil, errors.New("cannot open history for alerts")
	}
	u := &Unit{log: o.Log, store: store, source: o.Source, retention: o.Retention, timeout: o.Timeout, now: now, slot: make(chan struct{}, 1), queue: make(chan struct{}, waiting)}
	cfg := inbox.Config{Access: Access{o.Auth}, Log: o.Log, Rules: rules, History: u.preview, Retention: o.Retention, Timeout: o.Timeout, Now: now}
	u.file, err = claim(o.State)
	if err == nil {
		cfg.State, err = u.file.read()
	}
	if err == nil {
		cfg.Save = u.file.save
		u.inbox, err = inbox.New(cfg)
	}
	var why inbox.StateError
	if errors.As(err, &why) {
		if u.file != nil {
			u.file.close()
			u.file = nil
		}
		o.Log.Error("alert evaluation is suspended", "reason", string(why))
		cfg.State, cfg.Save, cfg.Suspended = nil, nil, string(why)
		u.inbox, err = inbox.New(cfg)
	}
	if err != nil {
		u.Close()
		return nil, errors.New("invalid alert configuration")
	}
	u.withdraw(context.Background()) // before anyone can ask
	return u, nil
}

// Register adds the routes. The mux must be behind the same sign-in.
func (u *Unit) Register(mux *http.ServeMux) { u.inbox.Register(mux) }

// Close gives up the history and the state file. Run must have returned.
func (u *Unit) Close() {
	u.store.Close()
	if u.file != nil {
		u.file.close()
	}
}

// use runs one read of the history at a time. Previews beyond a few are refused at once.
func (u *Unit) use(ctx context.Context, person bool, read func() error) error {
	if person {
		select {
		case u.queue <- struct{}{}:
			defer func() { <-u.queue }()
		default:
			return inbox.ErrBusy
		}
	}
	select {
	case u.slot <- struct{}{}:
		defer func() { <-u.slot }()
	case <-ctx.Done():
		return ctx.Err()
	}
	return read()
}

func (u *Unit) preview(ctx context.Context, source string, from, to time.Time) (ws []alerts.Window, err error) {
	err = u.use(ctx, true, func() error {
		ws, err = FromSummary(u.store)(ctx, source, from, to)
		return err
	})
	return
}

// Run evaluates new history until the context ends.
func (u *Unit) Run(ctx context.Context) {
	if u.file == nil {
		return
	}
	log := false
	t := time.NewTicker(poll)
	defer t.Stop()
	for {
		for more := true; more && ctx.Err() == nil; {
			more = u.step(ctx)
		}
		if why := u.inbox.Halted(); why != "" && !log {
			log = true
			u.log.Error("alert evaluation is suspended", "reason", why)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// step evaluates the next stretch and reports whether there is more to do right away.
func (u *Unit) step(ctx context.Context) bool {
	now := u.now().UTC()
	if u.inbox.Halted() != "" {
		u.withdraw(ctx)
		return false
	}
	mark := now.Add(-delay).Truncate(time.Minute)
	through, seen := u.inbox.Position()
	if !mark.After(through) {
		return false
	}
	in := inbox.Input{Through: mark}
	err := u.use(ctx, false, func() error {
		ctx, cancel := context.WithTimeout(ctx, u.timeout)
		defer cancel()
		st, err := u.store.Status(ctx, u.source)
		if err != nil {
			return err
		}
		u.inbox.Withdraw(gone(st, now)) // whatever else fails from here on
		horizon := now.Add(-u.retention)
		if !through.IsZero() {
			// What is older than the history was not silence. Nobody can know what it was.
			in.Unknown = later(horizon, st.Oldest)
			if st.Windows == 0 && mark.Sub(through) > patience {
				in.Unknown = mark // input that came during downtime may have been deleted again
			}
			if in.Unknown.After(mark) {
				in.Unknown = mark
			}
			if to := later(through, in.Unknown).Add(stretch); to.Before(mark) {
				in.Through = to
			}
		}
		from := seen
		if from.IsZero() {
			from = through
		}
		got, err := u.store.Read(ctx, u.source, later(horizon, from.Add(-late)), in.Through)
		for _, w := range got.Windows {
			if w.End.After(seen) && !w.End.After(in.Through) {
				in.Windows = append(in.Windows, Project(w))
			}
		}
		return err
	})
	if ctx.Err() != nil {
		return false
	}
	if err != nil {
		u.inbox.Trouble(inbox.HistoryFailed)
		return false
	}
	return u.inbox.Advance(in) == nil && in.Through.Before(mark)
}

// gone is the time before which nothing is stored. An empty history is a clear answer too: everything is gone.
func gone(st summary.Status, now time.Time) time.Time {
	if st.Windows == 0 {
		return now
	}
	return st.Oldest
}

// withdraw keeps deleted evidence off the page before the first evaluation and while nothing can be saved.
func (u *Unit) withdraw(ctx context.Context) {
	u.use(ctx, false, func() error {
		ctx, cancel := context.WithTimeout(ctx, u.timeout)
		defer cancel()
		st, err := u.store.Status(ctx, u.source)
		if err == nil {
			u.inbox.Withdraw(gone(st, u.now()))
		}
		return err
	})
}

func later(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

type ruleFile struct {
	Version int `json:"version"`
	Rules   []struct {
		ID        string      `json:"id"`
		Source    string      `json:"source_id"`
		Kind      alerts.Kind `json:"kind"`
		Threshold float64     `json:"threshold"`
		Hold      int64       `json:"hold_seconds"`
		Severity  string      `json:"severity"`
		Enabled   bool        `json:"enabled"`
	} `json:"rules"`
}

var errRules = errors.New("invalid alert rules file")

func readRules(path, source string, now time.Time) ([]inbox.Rule, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, errors.New("cannot read the alert rules file")
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		return nil, errRules
	}
	b, err := io.ReadAll(io.LimitReader(f, 64<<10+1))
	if err != nil || len(b) > 64<<10 {
		return nil, errRules
	}
	var in ruleFile
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if d.Decode(&in) != nil || d.Decode(new(any)) != io.EOF || in.Version != 1 || len(in.Rules) == 0 {
		return nil, errRules
	}
	var out []inbox.Rule
	for _, r := range in.Rules {
		if r.Source != source || r.Hold < 0 || r.Hold > 86400 {
			return nil, errRules // this API serves one source
		}
		out = append(out, inbox.Rule{ID: r.ID, Source: r.Source, Kind: r.Kind, Threshold: r.Threshold, Hold: time.Duration(r.Hold) * time.Second, Enabled: r.Enabled, Severity: r.Severity, Start: now})
	}
	return out, nil
}
