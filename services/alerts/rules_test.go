package alerts

import (
	"encoding/json"
	"go/parser"
	"go/token"
	"math"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

var zero = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

func at(sec int) time.Time { return zero.Add(time.Duration(sec) * time.Second) }

func sample(sec int, op string) Window {
	w := Window{End: at(sec), Seconds: 10, Datagrams: 120, Rejected: 20, Records: 100, Epoch: 1}
	switch op {
	case "idle":
		w.Datagrams, w.Rejected, w.Records = 0, 0, 0
	case "errors":
		w.Invalid, w.MissingTemplate = 10, 10
	case "gray":
		w.Invalid = 10
	case "unknown":
		w.Epoch = 0
	case "changed":
		w.Epoch = 2
	case "spike":
		w.Records = 300
	case "spike2":
		w.Epoch = 2
		w.Records = 300
	case "normal":
	default:
		panic(op)
	}
	return w
}

type scenario struct {
	Kind             Kind
	Threshold, Clear float64
	Hold             int
	Events           []struct {
		At   int
		Op   string
		Want Phase
	}
}

func replay(t *testing.T, s scenario, restart bool) []Transition {
	t.Helper()
	p := Policy{Kind: s.Kind, Enabled: true, Threshold: s.Threshold, Clear: s.Clear, Hold: time.Duration(s.Hold) * time.Second, Cooldown: 10 * time.Second, History: 3}
	e, err := New(p, zero)
	if err != nil {
		t.Fatal(err)
	}
	var log []Transition
	for _, step := range s.Events {
		if restart {
			b, err := json.Marshal(e)
			if err != nil {
				t.Fatal(err)
			}
			e = &Evaluator{}
			if err := json.Unmarshal(b, e); err != nil {
				t.Fatal(err)
			}
		}
		when := at(step.At)
		before := e.Phase
		var tr *Transition
		switch step.Op {
		case "tick":
			tr = e.Tick(when)
		case "ack":
			tr = e.Acknowledge(when, e.Incident)
		case "quiet", "resume":
			tr = e.SetQuiet(when, step.Op == "quiet")
		default:
			tr = e.Observe(sample(step.At, step.Op))
		}
		if e.Phase != step.Want || (tr == nil) != (before == step.Want) {
			t.Fatalf("%+v: phase %s reason %s transition %+v", step, e.Phase, e.Reason, tr)
		}
		if tr != nil {
			if tr.Serial != uint64(len(log)+1) || tr.From != before || tr.To != step.Want || tr.Reason == "" || tr.Policy != p || !tr.At.Equal(when) {
				t.Fatalf("evidence %+v", tr)
			}
			if tr.To == Active && (tr.Incident == 0 || tr.Evidence.Sustained < p.Hold || tr.Evidence.Value < p.Threshold) {
				t.Fatal(tr)
			}
			log = append(log, *tr)
		}
	}
	return log
}

func TestReplay(t *testing.T) {
	b, err := os.ReadFile("testdata/incidents.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []scenario
	if err := json.Unmarshal(b, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) != 3 {
		t.Fatal("missing scenario")
	}
	for _, s := range cases {
		t.Run(string(s.Kind), func(t *testing.T) {
			first := replay(t, s, false)
			if len(first) == 0 || !reflect.DeepEqual(first, replay(t, s, true)) || !reflect.DeepEqual(first, replay(t, s, false)) {
				t.Fatal("transition history changed after replay or restart")
			}
		})
	}
}

func TestDisableAndLimits(t *testing.T) {
	p := Policy{Kind: Volume, Threshold: 3, Clear: 1, History: 3}
	e, err := New(p, zero)
	if err != nil || e.Phase != Disabled || e.Observe(sample(10, "spike")) != nil || e.Tick(at(50)) != nil || len(e.Rates) != 0 {
		t.Fatal(e, err)
	}
	for _, bad := range []Policy{
		{Kind: Decode, Threshold: 1.1}, {Kind: Stall, Threshold: 1, Clear: 1},
		{Kind: Volume, Threshold: 2, History: 2}, {Kind: Volume, Threshold: math.Inf(1), History: 4},
		{Kind: Stall, Threshold: 10, Hold: -1}, {Kind: Decode, Threshold: math.NaN()}, {Kind: "other", Threshold: 10},
	} {
		if _, err := New(bad, zero); err == nil {
			t.Fatal(bad)
		}
	}
}

func TestEvidenceAndSuppression(t *testing.T) {
	p := Policy{Kind: Volume, Enabled: true, Threshold: 3, Clear: 1.5, History: 3}
	e, _ := New(p, zero)
	for i := 1; i <= 3; i++ {
		e.Observe(sample(10*i, "normal"))
		if e.Reason != "insufficient history" {
			t.Fatal(e)
		}
	}
	w := sample(40, "spike")
	w.Seconds = 9.5
	w.Records = 285
	tr := e.Observe(w)
	if tr == nil || tr.Evidence.Value != 3 || tr.Evidence.Baseline != 10 || tr.Evidence.Samples != 3 {
		t.Fatal(tr)
	}
	if e.Acknowledge(at(41), tr.Incident+1) != nil || e.Phase != Active {
		t.Fatal("stale acknowledgement")
	}
	for _, test := range []struct{ op, reason string }{
		{"unknown", "unknown sampling"}, {"errors", "incomplete decoding"}, {"idle", "no accepted datagrams"},
	} {
		w = sample(0, test.op)
		w.End = e.LastInput.Add(10 * time.Second)
		if e.Observe(w) != nil || e.Phase != Active || e.Reason != test.reason || len(e.Rates) != 0 {
			t.Fatal(e)
		}
	}
	if tr.Evidence.Window.Records != 285 {
		t.Fatal("mutable evidence")
	}
}

func TestBoundsAndGaps(t *testing.T) {
	e, _ := New(Policy{Kind: Decode, Enabled: true, Threshold: .2, Clear: .05, Hold: 15 * time.Second}, zero)
	e.Observe(sample(10, "errors"))
	if e.Observe(sample(21, "errors")) == nil || e.Reason != "discontinuous coverage" {
		t.Fatal(e)
	}
	if e.Observe(sample(20, "errors")) != nil || !e.At.Equal(at(21)) {
		t.Fatal("late input")
	}
	w := sample(31, "errors")
	w.Rejected = math.MaxUint64
	e.Observe(w)
	if e.Reason != "unreliable counters" {
		t.Fatal(e)
	}
	w = sample(41, "normal")
	w.Seconds = math.NaN()
	if e.Observe(w) != nil || !e.LastInput.Equal(at(31)) {
		t.Fatal("invalid window advanced clock")
	}
}

func TestNoDeliveryDependencies(t *testing.T) {
	files, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if f.IsDir() || !strings.HasSuffix(f.Name(), ".go") || strings.HasSuffix(f.Name(), "_test.go") {
			continue
		}
		tree, err := parser.ParseFile(token.NewFileSet(), f.Name(), nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, imp := range tree.Imports {
			switch imp.Path.Value {
			case `"errors"`, `"math"`, `"slices"`, `"time"`:
			default:
				t.Errorf("unexpected runtime dependency %s", imp.Path.Value)
			}
		}
	}
}

// Windows ending at cooldown expiry contribute no time. A straddling
// window contributes only the portion after expiry.
func TestCooldownAndHysteresis(t *testing.T) {
	e, _ := New(Policy{Kind: Decode, Enabled: true, Threshold: .2, Clear: .05, Hold: 10 * time.Second, Cooldown: 15 * time.Second}, zero)
	active := e.Observe(sample(10, "errors"))
	if active == nil || active.To != Active || active.Incident != 1 {
		t.Fatal(active)
	}
	if e.Observe(sample(20, "gray")) != nil || e.Phase != Active {
		t.Fatal(e)
	}
	w := sample(30, "normal")
	w.Invalid = 5
	resolved := e.Observe(w)
	if resolved == nil || resolved.To != Resolved || resolved.CooldownUntil != at(45) {
		t.Fatal(resolved)
	}
	if e.Observe(sample(40, "errors")) != nil || e.Reason != "cooldown" {
		t.Fatal(e)
	}
	pending := e.Observe(sample(50, "errors"))
	if pending == nil || pending.Evidence.Sustained != 5*time.Second || pending.To != Pending {
		t.Fatal(pending)
	}
	again := e.Observe(sample(60, "errors"))
	if again == nil || again.Incident != 2 || again.To != Active {
		t.Fatal(again)
	}
	if e.Acknowledge(at(61), 1) != nil || e.Phase != Active {
		t.Fatal("old acknowledgement crossed incidents")
	}
}

func TestNoInputAndIdleRecovery(t *testing.T) {
	e, _ := New(Policy{Kind: Stall, Enabled: true, Threshold: 30, Hold: 10 * time.Second}, zero)
	if e.Tick(at(29)) != nil {
		t.Fatal(e)
	}
	tr := e.Tick(at(40))
	if tr == nil || tr.To != Active || tr.Evidence.Value != 40 {
		t.Fatal(tr)
	}
	if e.Observe(sample(10, "idle")) != nil || e.Phase != Active {
		t.Fatal("late replay cleared stall")
	}
	if e.Observe(sample(50, "idle")) == nil || e.Phase != Resolved {
		t.Fatal(e)
	}
	for n := 60; n <= 3600; n += 10 {
		if e.Observe(sample(n, "idle")) != nil || e.Tick(at(n+1)) != nil {
			t.Fatal(e)
		}
	}
}

func TestBoundedMedian(t *testing.T) {
	e, _ := New(Policy{Kind: Volume, Enabled: true, Threshold: 3, Clear: 1.5, History: 4}, zero)
	for i := 1; i <= 100; i++ {
		w := sample(10*i, "normal")
		if i%2 == 0 {
			w.Records = 200
		}
		if e.Observe(w) != nil || len(e.Rates) > 4 {
			t.Fatal(e)
		}
	}
	if e.Evidence.Baseline != 15 {
		t.Fatal(e)
	}
	e.Observe(sample(1010, "changed"))
	if e.Reason != "sampling changed" || len(e.Rates) != 1 {
		t.Fatal(e)
	}
	w := sample(1020, "changed")
	w.Unreliable = true
	e.Observe(w)
	if e.Reason != "unreliable counters" || len(e.Rates) != 0 {
		t.Fatal(e)
	}
}
