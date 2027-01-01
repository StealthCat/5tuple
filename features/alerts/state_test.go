package inbox

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/StealthCat/FlowWatch/features/alerts/scene"
	"github.com/StealthCat/FlowWatch/services/alerts"
)

// disk is a saved state that outlives the service.
type disk struct {
	*lab
	rules []Rule
	state []byte
	full  bool
	fail  error // returned by the next saves
	after bool  // ... which are in place all the same
	ids   int
}

func (d *disk) save(b []byte) error {
	if d.full {
		return errors.New("disk full")
	}
	if d.fail == nil || d.after {
		d.state = bytes.Clone(b)
	}
	return d.fail
}

// start opens the service from the saved state, like a new process.
func (d *disk) start() error {
	s, err := New(Config{Access: d.lab, Log: d.s.cfg.Log, Rules: d.rules, Retention: d.s.cfg.Retention, Timeout: time.Second, Now: d.clock, History: d.s.cfg.History, State: d.state, Save: d.save})
	if err != nil {
		return err
	}
	s.newID = func() string { d.ids++; return id(0xe00 + d.ids) }
	d.lab.s = s
	d.h = nil
	d.lab.mount()
	return nil
}

func onDisk(t testing.TB, now time.Time, rules ...Rule) *disk {
	t.Helper()
	d := &disk{lab: setup(t, now, rules...), rules: rules, state: EmptyState()}
	must(t, d.start())
	return d
}

func (d *disk) restart() {
	d.t.Helper()
	must(d.t, d.start())
}

// feed advances to now like the real feed: windows that are newer than the position, then the clock.
func (d *disk) feed(source int, ws []alerts.Window, unknown time.Time) {
	d.t.Helper()
	_, seen := d.s.Position()
	in := Input{Through: d.clock().Truncate(time.Minute), Unknown: unknown}
	for _, w := range ws {
		if w.End.After(seen) && !w.End.After(in.Through) {
			in.Windows = append(in.Windows, w)
		}
	}
	must(d.t, d.s.Advance(in))
}

func stall() Rule {
	return Rule{ID: id(0xb1), Source: id(1), Kind: alerts.Stall, Threshold: 180, Hold: 5 * time.Minute, Enabled: true, Severity: "critical", Start: at(12, 0)}
}

// A restart before every minute of a synthetic day must change nothing, including IDs and revisions.
func TestRestartEveryMinute(t *testing.T) {
	for source := 1; source <= 4; source++ {
		var rules []Rule
		for n, k := range []alerts.Kind{alerts.Decode, alerts.Stall, alerts.Volume} {
			rules = append(rules, Rule{ID: id(0xa0 + n), Source: id(source), Kind: k, Threshold: map[alerts.Kind]float64{alerts.Decode: .2, alerts.Stall: 180, alerts.Volume: 3}[k], Hold: 5 * time.Minute, Enabled: true, Start: at(14, 0).Add(-24 * time.Hour)})
		}
		ws := scene.Windows(source, 0)
		run := func(often bool) (list string) {
			d := onDisk(t, at(14, 0).Add(-24*time.Hour), rules...)
			// The revisions of a new state start at the clock, which is the same in both runs.
			for now := at(14, 0).Add(-24 * time.Hour); !now.After(at(14, 0)); now = now.Add(time.Minute) {
				d.set(now)
				if often {
					d.restart()
				}
				d.feed(source, ws, time.Time{})
				if often {
					d.feed(source, ws, time.Time{}) // the same input again
				}
			}
			return d.send(d.admin, "GET", "/api/alerts", nil, 200).Body.String()
		}
		one, many := run(false), run(true)
		if one != many || source == 1 && !strings.Contains(one, `"phase":"active"`) {
			t.Fatalf("source %d\n%s\n%s", source, one, many)
		}
	}
}

// One long catch-up finds the same incidents as running all the time.
func TestCatchUpAfterDowntime(t *testing.T) {
	ws := scene.Windows(2, 0)
	var got [2]listBody
	for n, step := range []time.Duration{time.Minute, 24 * time.Hour} {
		r := stall()
		r.Source, r.Start = id(2), at(14, 0).Add(-24*time.Hour)
		d := onDisk(t, r.Start, r)
		d.feed(2, ws, time.Time{})
		for now := r.Start.Add(step); !now.After(at(14, 0)); now = now.Add(step) {
			d.set(now)
			d.restart()
			d.feed(2, ws, time.Time{})
		}
		got[n] = d.list()
	}
	if len(got[0].Incidents) != 1 || !reflect.DeepEqual(got[0], got[1]) {
		t.Fatalf("%+v\n%+v", got[0], got[1])
	}
}

func TestRestartKeepsTriage(t *testing.T) {
	d := onDisk(t, at(12, 0), decode)
	d.set(at(12, 1))
	d.feed(1, []alerts.Window{window(at(12, 1), 50)}, time.Time{})
	i := d.list().Incidents[0]
	d.send(d.admin, "POST", "/api/alerts/actions", ack(i), 200)
	i = d.list().Incidents[0]
	d.send(d.admin, "POST", "/api/alerts/actions", obj{"id": i.ID, "revision": i.Revision, "action": "snooze", "until_utc": "2026-12-01T13:00:00Z"}, 200)
	rule := d.list().Rules[0]
	d.send(d.admin, "POST", "/api/alerts/maintenance", obj{"source_id": id(1), "revision": rule.QuietRev, "until_utc": "2026-12-01T12:30:00Z"}, 200)
	before := d.list()
	d.restart()
	if got := d.list(); !reflect.DeepEqual(got, before) || got.Incidents[0].Phase != alerts.Acknowledged || *got.Incidents[0].Snoozed != "2026-12-01T13:00:00Z" {
		t.Fatalf("%+v", got)
	}
	// A revision from before the restart still names the same state, and only once.
	again := obj{"id": i.ID, "revision": before.Incidents[0].Revision, "action": "unsnooze"}
	d.send(d.admin, "POST", "/api/alerts/actions", again, 200)
	d.send(d.admin, "POST", "/api/alerts/actions", again, 409)

	// Both deadlines pass while the service is down. Neither moves, and the alert stays open through the gap.
	d.restart()
	d.set(at(13, 30))
	d.restart()
	d.feed(1, []alerts.Window{window(at(13, 30), 50)}, time.Time{})
	got := d.list()
	if got.Rules[0].Quiet != nil || got.Rules[0].Reason != "discontinuous coverage" || len(got.Incidents) != 1 || got.Incidents[0].Phase != alerts.Acknowledged || got.Incidents[0].Resolved != nil {
		t.Fatalf("%+v", got)
	}
}

// History that is gone is neither silence nor recovery.
func TestExpiredDowntime(t *testing.T) {
	d := onDisk(t, at(12, 0), stall())
	d.set(at(12, 1))
	d.feed(1, []alerts.Window{window(at(12, 1), 0)}, time.Time{})
	d.set(at(18, 0))
	d.restart()
	d.feed(1, nil, at(17, 59))
	if got := d.list(); len(got.Incidents) != 0 || got.Rules[0].Phase != alerts.Resolved {
		t.Fatalf("an unknown gap opened an alert: %+v", got)
	}
	d.set(at(18, 9))
	d.feed(1, nil, time.Time{})
	if got := d.list(); len(got.Incidents) != 1 || got.Incidents[0].Phase != alerts.Active || got.Incidents[0].Timeline[1].Evidence.Value != 480 {
		t.Fatalf("%+v", got)
	}
	d.set(at(23, 0))
	d.restart()
	d.feed(1, nil, at(22, 59))
	if got := d.list(); len(got.Incidents) != 1 || got.Incidents[0].Phase != alerts.Active {
		t.Fatalf("an unknown gap closed an alert: %+v", got)
	}
}

func TestEvidenceOfWithdrawnHistory(t *testing.T) {
	d := onDisk(t, at(12, 0), decode)
	d.set(at(12, 1))
	d.feed(1, []alerts.Window{window(at(12, 1), 50)}, time.Time{})
	if d.list().Incidents[0].Timeline[0].Evidence == nil {
		t.Fatal("no evidence")
	}
	d.set(at(12, 5))
	d.s.Withdraw(at(12, 4))
	must(t, d.s.Advance(Input{Through: at(12, 5)}))
	i := d.list().Incidents[0]
	if i.Phase != alerts.Active || i.Timeline[0].Evidence != nil || bytes.Contains(d.state, []byte(`"Value":0.25`)) && strings.Count(string(d.state), `"Value":0.25`) > 1 {
		t.Fatalf("%+v\n%s", i, d.state)
	}
	// Once the retention has passed, the evaluator's own copy of the last window goes too.
	d.s.cfg.Retention = time.Hour
	d.set(at(13, 30))
	must(t, d.s.Advance(Input{Through: at(13, 30)}))
	if bytes.Contains(d.state, []byte("0.25")) || bytes.Contains(d.state, []byte(`"Datagrams":200`)) {
		t.Fatalf("expired evidence is still saved: %s", d.state)
	}
}

func TestChangedConfiguration(t *testing.T) {
	override := func(d *disk, limit float64) {
		d.send(d.admin, "POST", "/api/alerts/rules", obj{"rule_id": decode.ID, "threshold": limit, "hold_seconds": 0, "revision": d.list().Rules[0].Revision}, 200)
	}
	with := func(limit float64) []Rule { r := decode; r.Threshold = limit; return []Rule{r} }
	bad := []alerts.Window{window(at(12, 5), 50)}

	d := onDisk(t, at(12, 0), decode)
	override(d, .1)
	d.restart()
	if r := d.list().Rules[0]; r.Limits.Threshold != .1 || r.Reason != "waiting for input" {
		t.Fatalf("lost the limits set in the inbox: %+v", r)
	}

	// The configuration changes as well. The rule waits and says why, and input opens nothing.
	d.rules = with(.3)
	d.restart()
	d.set(at(12, 5))
	d.feed(1, bad, time.Time{})
	got := d.list()
	if r := got.Rules[0]; r.Reason != "limits need confirmation" || r.Limits.Threshold != .3 || len(got.Incidents) != 0 {
		t.Fatalf("%+v", got)
	}
	d.restart() // and still waits
	if r := d.list().Rules[0]; r.Reason != "limits need confirmation" {
		t.Fatalf("%+v", r)
	}
	back := *d
	d.rules = with(.2) // the operator takes the change back
	d.restart()
	if r := d.list().Rules[0]; r.Limits.Threshold != .1 || r.Reason == "limits need confirmation" {
		t.Fatalf("%+v", r)
	}
	*d = back
	d.rules = with(.3)
	d.restart()
	override(d, .3) // confirmed as configured
	d.restart()
	d.set(at(12, 6))
	d.feed(1, []alerts.Window{window(at(12, 6), 100)}, time.Time{})
	if got := d.list(); got.Rules[0].Limits.Threshold != .3 || len(got.Incidents) != 1 {
		t.Fatalf("%+v", got)
	}

	// Without limits from the inbox the configuration simply applies. The open alert closes and says why.
	d.rules = with(.9)
	d.restart()
	got = d.list()
	if i := got.Incidents[0]; got.Rules[0].Limits.Threshold != .9 || i.Phase != alerts.Resolved || i.Timeline[len(i.Timeline)-1].Reason != "limits changed" {
		t.Fatalf("%+v", got)
	}
	// Turned off and on again.
	d.rules[0].Enabled = false
	d.restart()
	if r := d.list().Rules[0]; r.Phase != alerts.Disabled {
		t.Fatalf("%+v", r)
	}
	d.rules[0].Enabled = true
	d.restart()
	if r := d.list().Rules[0]; r.Phase != alerts.Resolved || r.Reason != "waiting for input" {
		t.Fatalf("%+v", r)
	}
	// An ID keeps its meaning.
	d.rules[0].Source = id(2)
	if err := d.start(); err != StateError(StateIncompatible) {
		t.Fatal(err)
	}
}

func TestTurningARuleOffClosesItsAlert(t *testing.T) {
	d := onDisk(t, at(12, 0), decode)
	d.set(at(12, 1))
	d.feed(1, []alerts.Window{window(at(12, 1), 50)}, time.Time{})
	off := decode
	off.Enabled = false
	d.rules = []Rule{off}
	d.restart()
	i := d.list().Incidents[0]
	if i.Phase != alerts.Resolved || i.Timeline[len(i.Timeline)-1].Reason != "rule turned off" {
		t.Fatalf("%+v", i)
	}
}

func TestNewRuleJoinsMaintenance(t *testing.T) {
	d := onDisk(t, at(12, 0), decode)
	d.send(d.admin, "POST", "/api/alerts/maintenance", obj{"source_id": id(1), "revision": d.list().Rules[0].QuietRev, "until_utc": "2026-12-01T13:00:00Z"}, 200)
	d.rules = []Rule{stall(), decode} // the new one comes first
	d.set(at(12, 10))
	d.restart()
	d.set(at(12, 40))
	d.feed(1, nil, time.Time{})
	got := d.list()
	if len(got.Incidents) != 0 || got.Rules[0].Quiet == nil || got.Rules[0].QuietRev != got.Rules[1].QuietRev {
		t.Fatalf("%+v", got)
	}
	d.send(d.admin, "POST", "/api/alerts/maintenance", obj{"source_id": id(1), "revision": got.Rules[0].QuietRev, "until_utc": nil}, 200)
}

// A change that cannot be saved did not happen.
func TestFullDisk(t *testing.T) {
	d := onDisk(t, at(12, 0), decode)
	d.set(at(12, 1))
	d.feed(1, []alerts.Window{window(at(12, 1), 50)}, time.Time{})
	before, kept := d.list(), bytes.Clone(d.state)
	d.full = true
	d.code(d.send(d.admin, "POST", "/api/alerts/actions", ack(before.Incidents[0]), 503), "unavailable")
	d.code(d.send(d.admin, "POST", "/api/alerts/rules", obj{"rule_id": decode.ID, "threshold": .1, "hold_seconds": 0, "revision": before.Rules[0].Revision}, 503), "unavailable")
	d.set(at(12, 2))
	if d.s.Advance(Input{Windows: []alerts.Window{window(at(12, 2), 0)}, Through: at(12, 2)}) == nil {
		t.Fatal("lost input")
	}
	got := d.list()
	if got.Evaluation.State != "suspended" || *got.Evaluation.Reason != StateUnwritable || !reflect.DeepEqual(got.Incidents, before.Incidents) || !reflect.DeepEqual(got.Through, before.Through) || !bytes.Equal(d.state, kept) {
		t.Fatalf("%+v", got)
	}
	if log := d.audits(); strings.Count(log, "result=refused reason=not_saved") != 2 || strings.Contains(log, "result=ok") {
		t.Fatal(log)
	}
	d.full = false
	d.feed(1, []alerts.Window{window(at(12, 2), 0)}, time.Time{})
	if got := d.list(); got.Evaluation.State != "running" || got.Incidents[0].Phase != alerts.Resolved {
		t.Fatalf("%+v", got)
	}
}

func TestUnusableState(t *testing.T) {
	d := onDisk(t, at(12, 0), decode)
	d.set(at(12, 1))
	d.feed(1, []alerts.Window{window(at(12, 1), 50)}, time.Time{})
	good := string(d.state)
	change := func(edit func(x *savedState)) string {
		var x savedState
		must(t, json.Unmarshal([]byte(good), &x))
		edit(&x)
		b, err := json.Marshal(x)
		must(t, err)
		return string(b)
	}
	for name, c := range map[string]struct{ state, want string }{
		"empty":               {"", StateDamaged},
		"cut off":             {good[:len(good)/2], StateDamaged},
		"trailing data":       {good + "{}", StateDamaged},
		"unknown field":       {strings.Replace(good, `"Through"`, `"Extra":1,"Through"`, 1), StateDamaged},
		"no version":          {"{}", StateDamaged},
		"newer version":       {strings.Replace(good, `"Version":1`, `"Version":2`, 1), StateIncompatible},
		"too large":           {good + strings.Repeat(" ", MaxState), StateDamaged},
		"rule twice":          {change(func(x *savedState) { x.Rules = append(x.Rules, x.Rules[0]) }), StateDamaged},
		"open alert is gone":  {change(func(x *savedState) { x.Rules[0].Incidents = nil }), StateDamaged},
		"alert from nothing":  {change(func(x *savedState) { x.Rules[0].Eval.Phase = alerts.Resolved }), StateDamaged},
		"unknown phase":       {change(func(x *savedState) { x.Rules[0].Eval.Phase, x.Rules[0].Incidents[0].Phase = "odd", "odd" }), StateDamaged},
		"no start":            {change(func(x *savedState) { x.Rules[0].Eval.At = time.Time{} }), StateDamaged},
		"other policy":        {change(func(x *savedState) { x.Rules[0].Eval.Policy.Cooldown++ }), StateIncompatible},
		"other kind":          {change(func(x *savedState) { x.Rules[0].Source = id(7) }), StateIncompatible},
		"from the future":     {change(func(x *savedState) { x.Through = at(13, 0) }), StateAhead},
		"evaluated ahead":     {change(func(x *savedState) { x.Rules[0].Eval.At = at(13, 0) }), StateAhead},
		"quiet without end":   {change(func(x *savedState) { x.Rules[0].Eval.Quiet = true }), StateDamaged},
		"snoozed for a year":  {change(func(x *savedState) { x.Rules[0].Incidents[0].Snoozed = at(12, 0).AddDate(1, 0, 0) }), StateAhead},
		"id that is not ours": {change(func(x *savedState) { x.Rules[0].Incidents[0].ID = "<b>" }), StateDamaged},
	} {
		d.state = []byte(c.state)
		if err := d.start(); err != StateError(c.want) {
			t.Errorf("%s: %v, want %s", name, err, c.want)
		}
	}
	d.state = []byte(good)
	d.restart()
}

func TestSuspended(t *testing.T) {
	l := setup(t, at(12, 0))
	cfg := l.s.cfg
	cfg.Rules, cfg.Suspended = []Rule{decode}, StateMissing
	s, err := New(cfg)
	must(t, err)
	l.s = s
	l.mount()
	must(t, s.Advance(Input{Windows: []alerts.Window{window(at(12, 1), 50)}, Through: at(12, 5)}))
	got := l.list()
	if got.Evaluation.State != "suspended" || *got.Evaluation.Reason != StateMissing || got.Through != nil || got.Rules[0].Phase != alerts.Disabled || len(got.Incidents) != 0 {
		t.Fatalf("%+v", got)
	}
	for path, body := range map[string]obj{
		"rules": {"rule_id": decode.ID, "threshold": .1, "hold_seconds": 0, "revision": got.Rules[0].Revision}, "maintenance": {"source_id": id(1), "revision": got.Rules[0].QuietRev, "until_utc": "2026-12-01T13:00:00Z"},
	} {
		l.code(l.send(l.admin, "POST", "/api/alerts/"+path, body, 503), "unavailable")
		l.code(l.send(l.viewer, "POST", "/api/alerts/"+path, body, 403), "forbidden")
	}
}

// The largest state that the limits allow must still fit, or saving would stop one day.
func TestLargestStateFits(t *testing.T) {
	var rules []Rule
	for n := range maxRules {
		rules = append(rules, Rule{ID: id(0x100 + n), Source: id(1), Kind: alerts.Volume, Threshold: 1.0000000000000002, Hold: 86399 * time.Second, Enabled: true, Start: at(12, 0)})
	}
	d := onDisk(t, at(12, 0), rules...)
	long := at(12, 0).Add(123456789)
	w := alerts.Window{End: long, Seconds: 59.123456789012345, Datagrams: 1 << 63, Rejected: 1 << 63, Invalid: 1 << 63, MissingTemplate: 1 << 63, Records: 1 << 63, Epoch: 1 << 63}
	e := alerts.Evidence{Window: w, Value: 1.2345678901234567e-300, Baseline: 1.2345678901234567e+300, Samples: 60, Sustained: 1 << 62}
	for n, r := range d.s.rules {
		for range 60 {
			r.eval.Rates = append(r.eval.Rates, 1.2345678901234567e-300)
		}
		for i := range maxIncidents {
			x := &incident{id: id(n*1000 + i), revision: 1 << 60, phase: alerts.Resolved, started: long, opened: long, ended: long, snoozed: long, policy: r.eval.Policy}
			for range 4 {
				x.steps = append(x.steps, step{long, alerts.Acknowledged, "discontinuous coverage and more", e, long})
			}
			r.incidents = append(r.incidents, x)
		}
	}
	b, err := d.s.encode()
	must(t, err)
	t.Log("largest state:", len(b), "bytes")
	d.state = b
	d.restart()
	if fmt.Sprint(len(d.s.rules[3].incidents)) != fmt.Sprint(maxIncidents) {
		t.Fatal("lost incidents")
	}
}

// A change that is saved says nothing about the history.
func TestHistoryTroubleOutlastsAChange(t *testing.T) {
	d := onDisk(t, at(12, 0), decode)
	d.s.Trouble(HistoryFailed)
	d.send(d.admin, "POST", "/api/alerts/rules", obj{"rule_id": decode.ID, "threshold": .1, "hold_seconds": 0, "revision": d.list().Rules[0].Revision}, 200)
	if got := d.list(); got.Evaluation.State != "suspended" || *got.Evaluation.Reason != HistoryFailed {
		t.Fatalf("%+v", got)
	}
	d.set(at(12, 1))
	d.feed(1, nil, time.Time{})
	if got := d.list(); got.Evaluation.State != "running" {
		t.Fatalf("%+v", got)
	}
}

// After a state is lost or in doubt, nothing is changed or saved until a restart.
func TestHaltedUntilRestart(t *testing.T) {
	for _, after := range []bool{false, true} {
		reason := StateReplaced
		if after {
			reason = StateUnconfirmed
		}
		d := onDisk(t, at(12, 0), decode)
		d.set(at(12, 1))
		d.feed(1, []alerts.Window{window(at(12, 1), 50)}, time.Time{})
		i := d.list().Incidents[0]
		d.fail, d.after = StateError(reason), after
		d.code(d.send(d.admin, "POST", "/api/alerts/actions", ack(i), 503), "unavailable")
		d.fail = nil // the next save would work, but must not be tried
		kept := bytes.Clone(d.state)
		got := d.list()
		want := alerts.Active
		if after {
			want = alerts.Acknowledged // memory and disk agree
		}
		if got.Evaluation.State != "suspended" || *got.Evaluation.Reason != reason || got.Can.Triage || got.Incidents[0].Phase != want || d.s.Halted() != reason {
			t.Fatalf("%+v", got)
		}
		now := got.Incidents[0]
		d.send(d.admin, "POST", "/api/alerts/actions", obj{"id": now.ID, "revision": now.Revision, "action": "snooze", "until_utc": "2026-12-01T13:00:00Z"}, 503)
		d.set(at(12, 2))
		if d.s.Advance(Input{Windows: []alerts.Window{window(at(12, 2), 0)}, Through: at(12, 2)}) == nil || !bytes.Equal(d.state, kept) {
			t.Fatal("went on")
		}
		d.s.Trouble(HistoryFailed) // must not hide the worse reason
		if r := d.list().Evaluation.Reason; *r != reason {
			t.Fatal(*r)
		}
		d.restart()
		if got := d.list(); got.Evaluation.State != "running" || !got.Can.Triage || got.Incidents[0].Phase != want {
			t.Fatalf("%+v", got)
		}
	}
}

// Withdrawal reaches every place that holds measurements, and changes no phase.
func TestWithdrawalReachesEverything(t *testing.T) {
	slow := decode
	slow.Hold = 10 * time.Minute
	d := onDisk(t, at(12, 0), slow)
	for m := 1; m <= 5; m++ {
		d.set(at(12, m))
		d.feed(1, []alerts.Window{window(at(12, m), 50)}, time.Time{})
	}
	r := d.s.rules[0]
	if r.eval.Phase != alerts.Pending || r.pending[0].evidence.Value == 0 || r.eval.Evidence.Sustained != 5*time.Minute {
		t.Fatalf("%+v", r.eval)
	}
	d.s.Withdraw(at(11, 59))
	must(t, d.s.Advance(Input{Through: at(12, 5)})) // all of it is still stored
	if r.eval.Evidence.Window.End.IsZero() || r.pending[0].evidence.Value == 0 {
		t.Fatal("removed stored evidence")
	}
	// The first two minutes go. They carry part of the sustained time, so that starts again.
	d.s.Withdraw(at(12, 2))
	must(t, d.s.Advance(Input{Through: at(12, 5)}))
	d.restart()
	r = d.s.rules[0]
	if r.eval.Phase != alerts.Pending || r.eval.Evidence != (alerts.Evidence{}) || r.pending[0].evidence != (alerts.Evidence{}) || bytes.Contains(d.state, []byte(`"Invalid":10`)) {
		t.Fatalf("%s", d.state)
	}
	for m := 6; m <= 14; m++ {
		d.set(at(12, m))
		d.feed(1, []alerts.Window{window(at(12, m), 50)}, time.Time{})
	}
	if len(d.list().Incidents) != 0 {
		t.Fatal("deleted data still counted")
	}
	d.set(at(12, 15))
	d.feed(1, []alerts.Window{window(at(12, 15), 50)}, time.Time{})
	if i := d.list().Incidents; len(i) != 1 || i[0].Phase != alerts.Active {
		t.Fatalf("%+v", i)
	}
	// A learned baseline goes too, when any of it is gone.
	e := r.eval
	e.Rates = []float64{1, 2, 3}
	e.Evidence = alerts.Evidence{Window: alerts.Window{End: at(12, 15), Seconds: 60}}
	d.s.Withdraw(at(12, 10))
	if len(e.Rates) != 3 {
		t.Fatal("forgot a stored baseline")
	}
	d.s.Withdraw(at(12, 13))
	if e.Rates != nil {
		t.Fatal("kept a withdrawn baseline")
	}
}

// Withdrawn time must not count towards the hold, even if the next window completes it in the same step.
func TestWithdrawalBeforeTheWindowThatCompletesTheHold(t *testing.T) {
	slow := decode
	slow.Hold = 10 * time.Minute
	d := onDisk(t, at(12, 0), slow)
	for m := 1; m <= 9; m++ {
		d.set(at(12, m))
		d.feed(1, []alerts.Window{window(at(12, m), 50)}, time.Time{})
	}
	if r := d.s.rules[0]; len(r.incidents) != 0 || r.eval.Evidence.Sustained != 9*time.Minute {
		t.Fatalf("%+v", r.eval)
	}
	d.set(at(12, 10))
	d.s.Withdraw(at(12, 2))
	d.feed(1, []alerts.Window{window(at(12, 10), 50)}, at(12, 2))
	d.restart()
	if r := d.s.rules[0]; len(d.list().Incidents) != 0 || r.eval.Phase != alerts.Pending || r.eval.Evidence.Sustained != time.Minute {
		t.Fatalf("%+v", r.eval)
	}
	for m := 11; m <= 19; m++ {
		if len(d.list().Incidents) != 0 {
			t.Fatal("too early at", m)
		}
		d.set(at(12, m))
		d.feed(1, []alerts.Window{window(at(12, m), 50)}, at(12, 2))
	}
	if i := d.list().Incidents; len(i) != 1 || i[0].Phase != alerts.Active {
		t.Fatalf("%+v", i)
	}
}
