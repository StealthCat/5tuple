package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"
)

// proveAll goes through both phases, as far as the service lets it. Only tests that are not
// about the proofs use this.
func proveAll(w *witness, g record) bool {
	prepared, same, ok := hashOf(g.preparation().line()), strings.Repeat("c", 64), false
	w.answers(askPrepared, prepared)
	for _, phase := range []string{phaseOff, phaseOn} {
		id := w.issue(phase, prepared, same)
		w.fetch(prepared)
		ok = w.prove(id, same) && w.consume(id) == "consumed"
	}
	return ok
}

type hashed struct{ Name, Uuid, Line, Sha256 string }

type proofCase struct {
	Name    string
	Steps   [][]any
	Control *struct {
		Without    string
		Wrong_step int
	}
}

type proofFixture struct {
	Revision  int
	Attempt   string
	Rules     map[string]string
	Scenarios []proofCase

	Databases, Bindings, Challenges []hashed

	Questions []struct {
		Name, Bytes string
		Valid       bool
	}
	Reads []struct {
		Role, Sent, Bytes string
		Reads_at_most     int
		Valid             bool
	}
	Answers []struct {
		Name, Question, Bytes, Then string
		Means                       *string
	}
	Roles []struct {
		Role, Question string
		May_ask        bool
	}
}

func proofCases(t testing.TB) (f proofFixture) {
	fixture(t, "proof-v1.json", &f)
	if f.Revision != 4 || len(f.Scenarios) != 158 || len(f.Rules) != 30 || len(f.Questions) != 68 || len(f.Reads) != 31 || len(f.Answers) != 51 || len(f.Roles) != 20 || len(f.Bindings) != 14 {
		t.Fatal("these are not the cases of revision 4")
	}
	return f
}

// What is hashed, asked, read and answered.
func TestProofFrames(t *testing.T) {
	f := proofCases(t)
	uuids := map[string]string{}
	for _, d := range f.Databases {
		if uuids[databaseHash(d.Uuid)] = d.Uuid; databaseHash(strings.ToUpper(d.Uuid)) != d.Sha256 {
			t.Errorf("database %s", d.Uuid)
		}
	}
	for _, b := range f.Bindings {
		w, p := strings.Fields(b.Line), policy{}
		ok := false
		if w[4] == phaseOff {
			n, _ := fmt.Sscan(strings.Join(w[5:], " "), &p.Revision, &p.rows)
			ok = n == 2
		} else {
			n, _ := fmt.Sscan(strings.Join(w[5:], " "), &p.Revision, &p.SinceMilli, &p.RawHours, &p.HourlyDays, &p.DailyDays)
			ok = n == 5
		}
		if got := binding(uuids[w[2]], w[3], w[4], p); !ok || got != b.Sha256 || hashOf([]byte(b.Line)) != got {
			t.Errorf("binding %q: %s", b.Name, got)
		}
	}
	for i, c := range f.Challenges {
		w := strings.Fields(c.Line)
		if got := challengeHash(w[2], uint64(i+1), w[4], w[5], w[6]); got != c.Sha256 {
			t.Errorf("challenge %q: %s", c.Name, got)
		}
	}

	short := map[string]string{"issue": askIssue, "fetch": askFetch, "prove": askProve, "consume": askConsume}
	valid := func(bytes string) (by *role) {
		for _, q := range proofQuestions {
			if q.fields.MatchString(bytes) {
				by = q.by
			}
		}
		return by
	}
	l, g := newLab(t), grants(t)["A"]
	s, err := startGrants(t, recordDir(t), liveDir(t), l.server)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range f.Questions {
		if (valid(c.Bytes) != nil) != c.Valid {
			t.Errorf("question %q", c.Name)
		}
		for _, name := range []string{"enable", "maintain"} { // nothing is prepared, so each is refused
			if out, _ := exchange(s.addr, l.clients[name], c.Bytes); out != "" {
				t.Errorf("question %q from %s: %q", c.Name, name, out)
			}
		}
	}
	for _, c := range f.Reads {
		r := roleNames[c.Role]
		if r == nil {
			continue // without a role, the service ends the connection before it reads anything
		}
		if got := r.longest([]byte(c.Bytes)); got != c.Reads_at_most || c.Valid != (valid(c.Bytes) == r) {
			t.Errorf("%s, %s: reads %d bytes", c.Role, c.Sent, got)
		}
		// Also in two pieces: first too little to recognize it.
		for _, cut := range []int{0, 5, 16, 127} {
			cut = min(cut, len(c.Bytes))
			took, ended := readsOf(t, s.addr, l.clients[c.Role], c.Bytes[:cut], c.Bytes[cut:])
			if !ended {
				t.Errorf("%s, %s, cut at %d: the service waits after %s", c.Role, c.Sent, cut, took)
			}
		}
	}

	// Every role with every question, while the service could answer all of them.
	prepared := hashOf(g.preparation().line())
	asked := 0
	for _, c := range f.Roles {
		s, _ := preparedLab(t, l)
		same := f.Bindings[0].Sha256
		id := ""
		if c.Question != "issue" {
			if id = s.issue(phaseOff, prepared, same); c.Question != "fetch" {
				s.fetch(prepared)
			}
			if c.Question == "consume" && !s.prove(id, same) {
				t.Fatal("not proved")
			}
		}
		sent := map[string]string{"issue": "off " + prepared + " " + same, "fetch": prepared, "prove": id + " " + same, "consume": id}[c.Question]
		out, _ := exchange(s.addr, l.clients[c.Role], short[c.Question]+" 2 "+f.Attempt+" "+sent+"\n")
		if got := out != ""; got != c.May_ask || got && proofQuestions[short[c.Question]].answer.FindString(out) != out {
			t.Errorf("%s asks %s: %q", c.Role, c.Question, out)
		}
		values := strings.Fields(sent)
		if _, err := proving(roleNames[c.Role], s.addr, l.clients[c.Role].get)(context.Background(), short[c.Question], values...); err == nil && !c.May_ask {
			t.Errorf("%s asks %s", c.Role, c.Question)
		}
		asked++
		s.kill()
	}
	if asked != 20 {
		t.Errorf("%d combinations", asked)
	}

	// What the clients accept from a service.
	conf, _, err := serverTLS(l.server.get)
	if err != nil {
		t.Fatal(err)
	}
	var all sync.WaitGroup
	for _, c := range f.Answers {
		challenge := f.Challenges[0].Sha256
		values := map[string][]string{"issue": {phaseOff, prepared, f.Bindings[0].Sha256}, "fetch": {prepared}, "prove": {challenge, f.Bindings[0].Sha256}, "consume": {challenge}}[c.Question]
		addr := fakeGrant(t, conf, func(c2 *tls.Conn, sent string) {
			out := strings.ReplaceAll(c.Bytes, f.Attempt, strings.Fields(sent)[2])
			_, _ = c2.Write([]byte(out))
			switch c.Then {
			case "end":
				_ = c2.CloseWrite()
				_, _ = io.ReadAll(c2)
			case "reset":
				_ = c2.NetConn().(*net.TCPConn).SetLinger(0)
			default:
				time.Sleep(1200 * time.Millisecond)
			}
		})
		r := proofQuestions[short[c.Question]].by
		id := l.clients["enable"]
		if r == roleMaintain {
			id = l.clients["maintain"]
		}
		all.Go(func() {
			began := time.Now()
			got, err := proving(r, addr, id.get)(context.Background(), short[c.Question], values...)
			if (err == nil) != (c.Means != nil) || err == nil && (got[0] != "5tuple-"+*c.Means || got[len(got)-1] != challenge) || time.Since(began) > 1800*time.Millisecond {
				t.Errorf("answer %q: %q, %v after %s", c.Name, got, err, time.Since(began))
			}
			// Only the orderly end without a byte is a clear no.
			if errors.Is(err, errRefused) != (c.Bytes == "" && c.Then == "end") {
				t.Errorf("answer %q: %v", c.Name, err)
			}
		})
	}
	all.Wait()
}

// readsOf sends a question in two pieces and says whether the service ends by itself. The client
// never ends the stream.
func readsOf(t *testing.T, addr string, id files, a, b string) (took time.Duration, ended bool) {
	t.Helper()
	conf, err := clientTLS(id.get)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	_ = raw.SetDeadline(time.Now().Add(2 * time.Second))
	c := tls.Client(strict{raw}, conf)
	began := time.Now()
	if a != "" {
		_, _ = c.Write([]byte(a))
		time.Sleep(time.Millisecond)
	}
	_, _ = c.Write([]byte(b))
	_, err = io.ReadAll(c)
	return time.Since(began), !errors.Is(err, os.ErrDeadlineExceeded)
}

// preparedLab is a service whose folders both hold the preparation of grant A, and that has
// answered step 4.
func preparedLab(t *testing.T, l *lab, edit ...func(*grantService)) (*running, *place) {
	t.Helper()
	g := grants(t)["A"]
	e := &place{recordDir(t), liveDir(t)}
	e.record.write(t, string(record{1, stateOff, 0, 0, 1, "T", ""}.line()))
	s, err := startGrants(t, e.record, e.live, l.server, edit...)
	if err != nil {
		t.Fatal(err)
	}
	e.record.write(t, string(g.preparation().line()))
	e.live.write(t, string(g.preparation().line()))
	if !s.answers(askPrepared, hashOf(g.preparation().line())) {
		t.Fatal("step 4 was refused")
	}
	return s, e
}

// labClock is CLOCK_BOOTTIME for a service and the commands. It moves only if a test moves it.
// After hold, it also moves right before it is read for the n-th time in a step: as if the
// service had been held up there.
type labClock struct {
	sync.Mutex
	boot, awake time.Duration // awake stops while the host sleeps
	reads, at   int
	by          time.Duration
	onlyAwake   bool // control: the wrong clock
	broken      bool // it cannot be read, and goes on
}

func newLabClock() *labClock { return &labClock{boot: 5000 * time.Second, awake: 5000 * time.Second} }

func (c *labClock) now() time.Duration {
	c.Lock()
	defer c.Unlock()
	if c.reads++; c.at > 0 && c.reads == c.at {
		c.boot, c.awake, c.at = c.boot+c.by, c.awake+c.by, 0
	}
	if c.broken {
		return -1
	}
	if c.onlyAwake {
		return c.awake
	}
	return c.boot
}

func (c *labClock) peek() time.Duration {
	c.Lock()
	defer c.Unlock()
	return c.boot
}

func (c *labClock) pass(d time.Duration, asleep bool) {
	c.Lock()
	defer c.Unlock()
	if c.boot += d; !asleep {
		c.awake += d
	}
}

func (c *labClock) readable(yes bool) {
	c.Lock()
	defer c.Unlock()
	c.broken = !yes
}

func (c *labClock) hold(n int, by time.Duration) {
	c.Lock()
	defer c.Unlock()
	c.at, c.by = n, by
}

func (c *labClock) step() {
	c.Lock()
	defer c.Unlock()
	c.reads = 0
}

// playProof returns the first step with a wrong result, or -1. Every question goes over a real
// connection with the identity of its role.
func playProof(t *testing.T, l *lab, known map[string]record, bindings map[string]string, steps [][]any, onlyAwake bool) int {
	t.Helper()
	rec, live, clock := recordDir(t), liveDir(t), newLabClock()
	clock.onlyAwake = onlyAwake
	if peekLab != nil {
		peekLab(clock.peek)
	}
	rec.write(t, string(record{1, stateOff, 0, 0, 1, "T", ""}.line()))
	services, asleep, ids := map[string]*running{}, map[string]bool{}, map[string]string{}
	defer func() {
		for _, s := range services {
			s.kill()
		}
	}()
	line := func(what string) string {
		state, name, _ := strings.Cut(what, " ")
		switch g := known[name]; state {
		case "prepared":
			return string(g.preparation().line())
		case "grant":
			return string(g.line())
		case "withdrawn":
			return string(record{1, stateWithdrawn, 0, 0, 1798735500000, "T", g.generation()}.line())
		case "off":
			return string(record{1, stateOff, 0, 0, 1798735500000, "U", ""}.line())
		case "damaged":
			return "{"
		}
		t.Fatalf("unknown line %q", what)
		return ""
	}
	prepared := func(name string) string {
		if known[name] == (record{}) {
			t.Fatalf("unknown grant %q", name)
		}
		return hashOf(known[name].preparation().line())
	}
	challenge := func(name string) string {
		if id := ids[name]; id != "" {
			return id
		}
		return hashOf([]byte(name)) // it was refused, so there is none
	}
	ctx := context.Background()
	for i, step := range steps {
		arg := func(n int) string { s, _ := step[n].(string); return s }
		seconds := func() time.Duration {
			return time.Duration(step[1].(float64)*1000+0.5) * time.Millisecond
		}
		clock.step()
		var s *running
		if len(step) > 1 {
			s = services[arg(1)]
		}
		proof := func(r *role, question string, values ...string) []string {
			if s == nil || s.dead {
				return nil
			}
			name := map[*role]string{roleEnable: "enable", roleMaintain: "maintain"}[r]
			out, err := proving(r, s.addr, l.clients[name].get)(ctx, question, values...)
			if err != nil && !errors.Is(err, errRefused) {
				t.Errorf("step %d, %v: %v", i, step, err)
			}
			return out
		}
		ask := func(r, question, id string) bool {
			return s != nil && !s.dead && asking(roleNames[r], s.addr, l.clients[r].get)(ctx, question, id) == nil
		}
		var got any
		look := false
		switch arg(0) {
		case "start":
			n, err := startGrants(t, rec, live, l.server, func(s *grantService) { s.proof.clock = clock.now })
			if err != nil {
				t.Fatal(err)
			}
			services[arg(1)] = n
		case "kill":
			s.kill()
		case "asleep":
			asleep[arg(1)] = true
		case "wait", "suspend":
			clock.pass(seconds(), arg(0) == "suspend")
			look = true
		case "clock":
			clock.readable(step[1].(bool))
		case "pause_in_look":
			clock.hold(1, seconds())
		case "pause_in_proof":
			clock.hold(2, seconds())
		case "record":
			rec.write(t, line(arg(1)))
			look = true
		case "live":
			look = true
			if arg(1) == "marker" {
				must(0, live.mark(1798735500000))
				break
			}
			names := must(os.ReadDir(string(live)))
			if arg(1) != "empty" {
				live.write(t, line(arg(1)))
			}
			for _, f := range names {
				if f.Name() != admission && (arg(1) == "empty" || f.Name() != recordName) {
					must(0, os.Remove(filepath.Join(string(live), f.Name())))
				}
			}
		case "issue":
			out := proof(roleEnable, askIssue, arg(2), prepared(arg(3)), bindings[arg(4)])
			if got = out != nil; out != nil {
				ids[arg(5)] = out[1]
			}
		case "fetch":
			out := proof(roleMaintain, askFetch, prepared(arg(2)))
			got = out != nil && (step[3] == nil || out[2] == challenge(arg(3)))
		case "prove":
			got = proof(roleMaintain, askProve, challenge(arg(2)), bindings[arg(3)]) != nil
		case "consume":
			got = "refused"
			if out := proof(roleEnable, askConsume, challenge(arg(2))); out != nil {
				got = strings.TrimPrefix(out[0], "5tuple-")
			}
		case "ready":
			got = ask("enable", askPrepared, prepared(arg(2)))
		case "serving":
			got = ask("enable", askActive, known[arg(2)].generation())
		case "store":
			got = ask("writer", askStore, known[arg(2)].generation())
		case "promote":
			got = ask("maintain", askPromote, known[arg(2)].generation())
		case "detail":
			a, err := askAllow(s.addr, l.clients["api"])
			if got = err == nil; err == nil {
				a.complete()
			}
		case "drained":
			got = ask("disable", askDrained, known[arg(2)].generation())
		default:
			t.Fatalf("unknown step %v", step)
		}
		for name, s := range services {
			if look && !asleep[name] && !s.dead {
				s.see()
			}
		}
		if got != nil && got != step[len(step)-1] {
			return i
		}
	}
	return -1
}

func (f proofFixture) play(t *testing.T, l *lab, steps [][]any, onlyAwake bool) int {
	t.Helper()
	bindings := map[string]string{}
	for _, b := range f.Bindings {
		bindings[b.Name] = b.Sha256
	}
	return playProof(t, l, grants(t), bindings, steps, onlyAwake)
}

func TestProofCases(t *testing.T) {
	f, l := proofCases(t), newLab(t)
	for _, c := range f.Scenarios {
		t.Run(c.Name, func(t *testing.T) {
			if i := f.play(t, l, c.Steps, false); i >= 0 {
				t.Errorf("step %d is wrong: %v", i, c.Steps[i])
			}
		})
	}
}

// moreCases are others that the reviewers asked for, in the same form.
func moreCases(t *testing.T) (cases map[string][][]any) {
	t.Helper()
	// s1 has answered step 4, and c1 is a consumed phase off of this moment.
	proofs := `OFF("c1",true), FETCH("c1",true), PROVE("c1","A off",true), CONSUME("c1","consumed"), ON("c2",true), FETCH("c2",true), PROVE("c2","A on",true), CONSUME("c2","consumed")`
	late := `PREPARED, WAIT(140), ` + proofs + `, ["asleep","s1"], GRANT` // nobody looks until the next question
	none := `["store","s1","A",false], ["promote","s1","A",false], ["detail","s1",false], SERVING(false),
		["kill","s1"], ["start","s2"], ["store","s2","A",false], ["promote","s2","A",false], ["detail","s2",false], ["serving","s2","A",false]`
	long := strings.NewReplacer("BOTH", "PREPARED, "+proofs, "LATE", late, "NONE", none)
	text := strings.NewReplacer(
		"PREPARED", `["start","s1"],["record","prepared A"],["live","prepared A"],["ready","s1","A",true]`,
		"OFF(", `["issue","s1","off","A","A off",`, "ON(", `["issue","s1","on","A","A on",`, "FETCH(", `["fetch","s1","A",`,
		"PROVE(", `["prove","s1",`, "CONSUME(", `["consume","s1",`, "WAIT(", `["wait",`, "GRANT", `["live","grant A"],["record","grant A"]`,
		"SERVING(", `["serving","s1","A",`, ")", "]").Replace(long.Replace(`{
	"a proof stalls from 149 s to exactly 150 s": [PREPARED, WAIT(125), OFF("c1",true), FETCH("c1",true), PROVE("c1","A off",true), CONSUME("c1","consumed"),
		WAIT(15), ON("c2",true), FETCH("c2",true), ["asleep","s1"], WAIT(9), ["pause_in_proof",1], PROVE("c2","A on",false), CONSUME("c2","refused"), GRANT, SERVING(false)],
	"the same, and it ends 1 ms before": [PREPARED, WAIT(125), OFF("c1",true), FETCH("c1",true), PROVE("c1","A off",true), CONSUME("c1","consumed"),
		WAIT(15), ON("c2",true), FETCH("c2",true), ["asleep","s1"], WAIT(9), ["pause_in_proof",0.999], PROVE("c2","A on",true), CONSUME("c2","consumed"), GRANT, SERVING(true)],
	"phase off stalls from 149 s to exactly 150 s": [PREPARED, WAIT(125), OFF("c1",true), FETCH("c1",true), ["asleep","s1"], WAIT(24), ["pause_in_proof",1], PROVE("c1","A off",false), CONSUME("c1","refused")],
	"phase on asked too early and refused, then phase off": [PREPARED, ON("c1",false), OFF("c2",true), ON("c3",false), FETCH("c2",true), ON("c3",false), PROVE("c2","A off",true), ON("c3",false),
		CONSUME("c2","consumed"), OFF("c4",true), ON("c5",false), FETCH("c4",true), PROVE("c4","A off",true), CONSUME("c4","consumed"), ON("c5",true), FETCH("c5",true), PROVE("c5","A on",true), CONSUME("c5","consumed"), GRANT, SERVING(true)],
	"a late wrong binding closes its challenge": [PREPARED, OFF("c1",true), FETCH("c1",true), PROVE("c1","A off",true), CONSUME("c1","consumed"), WAIT(5), ON("c2",true), FETCH("c2",true),
		WAIT(26), PROVE("c2","A on, other start",false), PROVE("c2","A on",false), CONSUME("c2","refused"), ON("c3",false), OFF("c4",false), GRANT, SERVING(false)],
	"a proof in time is consumed later, at 59.999 s": [PREPARED, OFF("c1",true), FETCH("c1",true), PROVE("c1","A off",true), CONSUME("c1","consumed"), WAIT(29.999), ON("c2",true), FETCH("c2",true),
		PROVE("c2","A on",true), WAIT(29.999), CONSUME("c2","consumed"), GRANT, SERVING(true)],
	"restarted between proof and consumption": [PREPARED, OFF("c1",true), FETCH("c1",true), PROVE("c1","A off",true), ["kill","s1"], ["start","s2"], ["consume","s2","c1","refused"], ["ready","s2","A",false],
		["issue","s2","off","A","A off","c2",false], ["fetch","s2","A",null,false], GRANT, ["serving","s2","A",false], ["store","s2","A",false], ["drained","s2","A",false]],
	"restarted after the last consumption": [PREPARED, OFF("c1",true), FETCH("c1",true), PROVE("c1","A off",true), CONSUME("c1","consumed"), ON("c2",true), FETCH("c2",true), PROVE("c2","A on",true), CONSUME("c2","consumed"),
		["kill","s1"], ["start","s2"], GRANT, ["serving","s2","A",false], ["live","marker"], ["record","withdrawn A"], ["drained","s2","A",false]],
	"withdrawn right after a proof in time": [PREPARED, OFF("c1",true), FETCH("c1",true), PROVE("c1","A off",true), ["live","marker"], CONSUME("c1","refused"), ["record","withdrawn A"], OFF("c2",false), FETCH(null,false), ["drained","s1","A",true]],
	"withdrawn after the last consumption": [PREPARED, OFF("c1",true), FETCH("c1",true), PROVE("c1","A off",true), CONSUME("c1","consumed"), ON("c2",true), FETCH("c2",true), PROVE("c2","A on",true), CONSUME("c2","consumed"),
		["live","marker"], ["live","grant A"], ["record","grant A"], SERVING(false), ["record","withdrawn A"], ["drained","s1","A",true]],
	"everything is replayed": [PREPARED, OFF("c1",true), FETCH("c1",true), FETCH(null,false), PROVE("c1","A off",true), PROVE("c1","A off",false), CONSUME("c1","consumed"), CONSUME("c1","refused"), PROVE("c1","A off",false), FETCH(null,false),
		ON("c2",true), CONSUME("c1","refused"), PROVE("c1","A off",false), FETCH("c2",true), PROVE("c2","A off",false), PROVE("c2","A on",false), CONSUME("c2","refused"), ON("c3",true), FETCH("c3",true), PROVE("c3","A on",true), CONSUME("c3","consumed"), CONSUME("c3","refused"), GRANT, SERVING(true)],
	"lost replies in both phases": [PREPARED, OFF("c1",true), FETCH("c1",true), PROVE("c1","A off",true), CONSUME("c1","consumed"), WAIT(10), OFF("c2",true), FETCH("c2",true), PROVE("c2","A off",true), CONSUME("c2","consumed"), WAIT(10), OFF("c3",true), FETCH("c3",true), PROVE("c3","A off",true), CONSUME("c3","consumed"),
		WAIT(5), ON("c4",true), FETCH("c4",true), PROVE("c4","A on",true), CONSUME("c4","consumed"), ON("c5",true), FETCH("c5",true), WAIT(4.999), PROVE("c5","A on",true), CONSUME("c5","consumed"), GRANT, SERVING(true)],
	"the clock cannot be read": [PREPARED, OFF("c1",true), FETCH("c1",true), ["wait",-10000], PROVE("c1","A off",false), CONSUME("c1","refused"), OFF("c2",false)],
	"step 4 is first asked with an unreadable clock": [["start","s1"], ["record","prepared A"], ["live","prepared A"], ["clock",false], ["ready","s1","A",false], ["ready","s1","A",false], OFF("c1",false), ["clock",true],
		OFF("c1",false), WAIT(200), ["ready","s1","A",true], OFF("c2",true), FETCH("c2",true), PROVE("c2","A off",true), CONSUME("c2","consumed"), ON("c3",true), FETCH("c3",true), PROVE("c3","A on",true), CONSUME("c3","consumed"), GRANT, SERVING(true)],
	"step 4 is asked again with an unreadable clock, 1 ms before the 150 s": [PREPARED, WAIT(60), ["clock",false], ["ready","s1","A",false], OFF("c1",false), WAIT(30), ["ready","s1","A",false], ["clock",true],
		["ready","s1","A",true], WAIT(59.999), OFF("c2",true), FETCH("c2",true), PROVE("c2","A off",true), CONSUME("c2","consumed")],
	"the same at exactly 150 s": [PREPARED, WAIT(60), ["clock",false], ["ready","s1","A",false], WAIT(30), ["clock",true], ["ready","s1","A",true], WAIT(60), OFF("c1",false), ["ready","s1","A",true], OFF("c1",false)],
	"a challenge over an unreadable clock": [PREPARED, OFF("c1",true), ["clock",false], FETCH(null,false), ["ready","s1","A",false], ["clock",true], WAIT(29.999), FETCH("c1",true), ["clock",false], PROVE("c1","A off",false), ["clock",true], PROVE("c1","A off",true), WAIT(0.001), CONSUME("c1","refused")],
	"a grant that is first seen with an unreadable clock": [BOTH, ["asleep","s1"], ["clock",false], GRANT, SERVING(false), ["clock",true], SERVING(false), ["store","s1","A",false]],
	"withdrawal and drain need no clock": [BOTH, GRANT, SERVING(true), ["clock",false], ["detail","s1",true], ["live","marker"], ["detail","s1",false], ["record","withdrawn A"], ["drained","s1","A",true]],
	"two enabled records, first seen at exactly 150 s by the writer": [LATE, WAIT(10), ["store","s1","A",false], NONE],
	"the same by maintain": [LATE, WAIT(10), ["promote","s1","A",false], NONE],
	"the same by the API": [LATE, WAIT(10), ["detail","s1",false], NONE],
	"the same by enable": [LATE, WAIT(10), SERVING(false), NONE],
	"the same, 1 ms earlier": [LATE, WAIT(9.999), ["store","s1","A",true], WAIT(100), ["promote","s1","A",true], ["detail","s1",true], SERVING(true)],
	"two enabled records, first seen exactly 30 s after the issue of phase on": [BOTH, ["asleep","s1"], GRANT, WAIT(30), ["store","s1","A",false], NONE],
	"the same, 1 ms earlier than that": [BOTH, ["asleep","s1"], GRANT, WAIT(29.999), ["store","s1","A",true], ["promote","s1","A",true], ["detail","s1",true]],
	"two enabled records, and a service that starts only then": [BOTH, ["kill","s1"], GRANT, ["start","s2"], ["store","s2","A",false], ["promote","s2","A",false], ["detail","s2",false], ["serving","s2","A",false], ["drained","s2","A",false]]
	}`))
	if err := json.Unmarshal([]byte(text), &cases); err != nil {
		t.Fatal(err)
	}
	return cases
}

func TestProofMoreCases(t *testing.T) {
	f, l, cases := proofCases(t), newLab(t), moreCases(t)
	for name, steps := range cases {
		t.Run(name, func(t *testing.T) {
			if i := f.play(t, l, steps, false); i >= 0 {
				t.Errorf("step %d is wrong: %v", i, steps[i])
			}
		})
	}
	if len(cases) != 27 {
		t.Errorf("%d cases", len(cases))
	}
}

// setWithout exists only in the program that TestProofControls builds.
var setWithout func(rule string)

// Every control of the fixtures: without the named rule, exactly the named step goes wrong. The
// rules are not switches in the program. This builds it again from a copy in which each can be
// left out.
func TestProofControls(t *testing.T) {
	f := proofCases(t)
	if setWithout == nil {
		buildWithout(t, f)
		return
	}
	l, n, used := newLab(t), 0, map[string]bool{}
	for _, c := range f.Scenarios {
		setWithout("")
		if i := f.play(t, l, c.Steps, false); i >= 0 {
			t.Errorf("%s: with all rules, step %d is wrong", c.Name, i)
		}
		if c.Control == nil {
			continue
		}
		rule := c.Control.Without
		if f.Rules[rule] == "" {
			t.Errorf("unknown rule %q", rule)
		}
		setWithout(rule)
		if i := f.play(t, l, c.Steps, rule == "suspend counts"); i != c.Control.Wrong_step {
			t.Errorf("%s: without %q, step %d is wrong, not %d", c.Name, rule, i, c.Control.Wrong_step)
		}
		n, used[rule] = n+1, true
	}
	if n != 104 || len(used) != len(f.Rules) {
		t.Errorf("%d controls for %d rules", n, len(used))
	}
	// Two that came with the implementation.
	more := moreCases(t)
	for _, c := range []struct {
		name, rule string
		wrong      int
	}{
		{"step 4 is first asked with an unreadable clock", "a readable clock in step 4", 4},
		{"step 4 is asked again with an unreadable clock, 1 ms before the 150 s", "a readable clock in step 4", 6},
		{"the same at exactly 150 s", "an unreadable clock keeps the start", 11},
	} {
		setWithout(c.rule)
		if i := f.play(t, l, more[c.name], false); i != c.wrong {
			t.Errorf("%s: without %q, step %d is wrong, not %d", c.name, c.rule, i, c.wrong)
		}
	}
	t.Logf("%d controls for %d rules", n, len(used))
}

// Each of these places must exist exactly as often as it says.
var leavingOut = map[string][]struct {
	times    int
	old, new string
}{
	"grant_linux.go": {
		{1, "w.agreed, w.withdrawn, w.ended = record{}, false, false\n", "w.agreed, w.withdrawn, w.ended = record{}, false, false\nearly := w.proof.peek()\n"},
		{1, "	w.proof.now = w.proof.clock()\n", "	w.proof.now = w.proof.clock()\nif without == \"clock after the folders\" { w.proof.now = early }\n"},
		{1, "if w.clean && len(seen) > 0 {", "if (w.clean || without == \"off seen first\" && w.state == \"\") && len(seen) > 0 {"},
		{1, "		yes := w.follows(id) && w.proof.now >= 0\n", "		if w.proof.now < 0 && without == \"an unreadable clock keeps the start\" { w.proof.began = nil }\n		yes := w.follows(id) && (w.proof.now >= 0 || without == \"a readable clock in step 4\")\n"},
		{1, "if yes && w.proof.began == nil {", "if yes && (w.proof.began == nil || without == \"the start never moves\") {"},
	},
	"proof_linux.go": {
		{1, "	*x = proofState{clock: x.clock, life: x.life, serial: x.serial, now: x.now}\n", "	kept := x.current\n	*x = proofState{clock: x.clock, life: x.life, serial: x.serial, now: x.now}\n	if without == \"attempt end\" { x.current = kept }\n"},
		{1, "func (x *proofState) end() { x.current, x.permit = nil, nil }", "func (x *proofState) end() { x.permit = nil; if without != \"attempt end\" { x.current = nil } }"},
		{1, "x.began != nil && in(attemptTime, *x.began, x.now)", "x.began != nil && (without == \"one budget\" || in(attemptTime, *x.began, x.now))"},
		{1, "return in(proofTime, c.issued, x.now) && x.inAttempt()", "return in(proofTime, from(c), x.now) && (x.inAttempt() || without == \"attempt end\" && x.began == nil)"},
		{1, "return x.permit != nil && x.permit.phase == phaseOn && x.fresh(x.permit)", "return without == \"permission to activate\" || x.permit != nil && (x.permit.phase == phaseOn || without == \"phase on to activate\") && (x.fresh(x.permit) || without == \"activation in time\" && x.inAttempt())"},
		{1, "&& !x.granted:", "&& (!x.granted || without == \"a change ends the attempt\"):"},
		{1, "	default:\n		w.state = closed\n", "	case is(live, stateEnabled) && (is(rec, statePrepared) || is(rec, stateEnabled)):\n		x.permit = nil\n		if without != \"a refused grant stays refused\" { w.state = closed }\n	case without != \"a change ends the attempt\":\n		w.state = closed\n"},
		{1, "&& prepared == w.preparation\n", "&& (prepared == w.preparation || without == \"this attempt\")\n"},
		{1, "	switch {\n	case !w.follows(prepared), !x.inAttempt(), !x.afterOff():\n", "	if x.current == nil && (without == \"150 s from step 4\" && x.began != nil || without == \"step 4 first\" && x.began == nil && w.follows(prepared)) { began := x.now; x.began = &began }\n	switch {\n	case !w.follows(prepared), !x.inAttempt(), !x.afterOff() && !(without == \"off still fresh\" && phase == phaseOn) && !(without == \"no late phase off\" && phase == phaseOff):\n"},
		{1, "case phase == phaseOn && !x.offDone, phase == phaseOff && x.onAsked:", "case phase == phaseOn && !x.offDone && without != \"off before on\", phase == phaseOff && x.onAsked && without != \"phases go forward\":"},
		{1, "	if phase == phaseOff {\n		x.offDone = false\n", "	if phase == phaseOff && without != \"a new phase off undoes the old one\" {\n		x.offDone = false\n"},
		{1, "	x.permit = nil\n	x.serial++\n", "	if without != \"a new challenge takes the permission\" { x.permit = nil }\n	x.serial++\n	if x.current != nil && without == \"only the newest\" { older[x.current.id] = x.current }\n"},
		{1, "c.stage != issued {", "c.stage != issued && without != \"handed out once\" {"},
		{1, "	c.stage = fetched\n", "	c.stage = max(c.stage, fetched)\n"},
		{2, "x, c := &w.proof, w.challenge()", "x, c := &w.proof, byID(w, id)"},
		{1, "c.stage != fetched {", "c.stage != fetched && !(c.stage == issued && without == \"fetched first\") {"},
		{1, "	if c.binding != binding {\n		c.stage = over\n", "	if c.binding != binding && without != \"binding compared\" {\n		if without != \"one proof\" { c.stage = over }\n"},
		{1, "	x.now = x.clock()\n", "	if without != \"clock again at the proof\" { x.now = x.clock() }\n"},
		{1, "c.phase == phaseOn && !x.afterOff() {", "c.phase == phaseOn && !x.afterOff() && without != \"on proved in time\" {"},
		{1, "	c.stage = proved\n", "	c.stage = proved\n	provedAt[c.id] = x.now\n"},
		{1, "c.stage == consumed:", "c.stage == consumed && without != \"consumed once\":"},
		{1, "case c.stage != proved:", "case c.stage != proved && c.stage != consumed:"},
		{1, "if x.anchor == nil {", "if x.anchor == nil || without == \"the first consumed off counts\" {"},
	},
}

const leftOut = `package main

import "time"

var (
	without  string
	older    = map[string]*challenge{}
	provedAt = map[string]time.Duration{}
)

func (x *proofState) peek() time.Duration {
	if peekClock != nil {
		return peekClock()
	}
	return x.now
}

var peekClock func() time.Duration

func from(c *challenge) time.Duration {
	if at, ok := provedAt[c.id]; ok && without == "age from issue" {
		return at
	}
	return c.issued
}

func byID(w *witness, id string) *challenge {
	if c := older[id]; c != nil && without == "only the newest" && w.proof.fresh(c) {
		return c
	}
	return w.challenge()
}
`

const leftOutTest = `package main

import "time"

func init() {
	setWithout = func(rule string) { without = rule }
	peekLab = func(peek func() time.Duration) { peekClock = peek }
}
`

// peekLab lets a control read the clock without counting it.
var peekLab func(peek func() time.Duration)

func buildWithout(t *testing.T, f proofFixture) {
	dir := t.TempDir()
	here := must(os.Getwd())
	replace := map[string]string{}
	save := func(name, text string) {
		path := filepath.Join(dir, name)
		must(0, os.WriteFile(path, []byte(text), 0o600))
		replace[filepath.Join(here, name)] = path
	}
	named := ""
	for name, changes := range leavingOut {
		text := string(must(os.ReadFile(name)))
		for _, c := range changes {
			if n := strings.Count(text, c.old); n != c.times {
				t.Fatalf("%s: %q is there %d times", name, c.old, n)
			}
			text = strings.ReplaceAll(text, c.old, c.new)
		}
		named += text
		save(name, text)
	}
	save("zz_without.go", leftOut)
	save("zz_without_test.go", leftOutTest)
	named += leftOut
	for rule := range f.Rules {
		if rule != "suspend counts" && !strings.Contains(named, fmt.Sprintf("%q", rule)) {
			t.Errorf("nothing leaves out %q", rule)
		}
	}
	overlay := filepath.Join(dir, "overlay.json")
	must(0, os.WriteFile(overlay, must(json.Marshal(map[string]any{"Replace": replace})), 0o600))
	cmd := exec.Command("go", "test", "-count=1", "-v", "-timeout=150s", "-overlay", overlay, "-run", "^TestProofControls$", ".")
	out, err := cmd.CombinedOutput()
	for _, line := range strings.Split(string(out), "\n") {
		if strings.Contains(line, "proof_linux_test.go") {
			t.Log(strings.TrimSpace(line))
		}
	}
	if err != nil || !strings.Contains(string(out), "104 controls for 30 rules") {
		t.Errorf("%v\n%s", err, out)
	}
}

// optIn is a site whose service and commands share a clock that the test moves. The database's
// clock cannot be moved, so what it is asked for its time can be made older instead.
type optIn struct {
	*site
	db    *server
	clock *labClock
	began time.Duration // when the last opt-in was answered in step 4

	sent, asked map[string]int // statements, and questions with their phase
	sends       []string       // the policy, each time that it is sent, with all its values

	// For one opt-in. Each may be nil.
	policyRow func(sql string) string                                                          // when the policy is sent
	older     func(n int) time.Duration                                                        // how much older the n-th reading of the database's clock is made
	question  func(ask prover, ctx context.Context, name string, v []string) ([]string, error) // instead of asking
	looked    func()                                                                           // after enable has read its clock
	lose      bool                                                                             // the reply to the policy
	refuse    func(n int) *http.Response                                                       // instead of sending the policy for the n-th time
	cut       bool                                                                             // and do not even wait for it
}

func newOptIn(t *testing.T, db *server, edit ...func(*grantService)) *optIn {
	o := &optIn{site: newSite(t, nil), db: db, clock: newLabClock()}
	o.edit = edit
	o.connect = func() (*client, error) {
		readings := 0
		c := db.client("test_policy").tapped(func(sql string, _ url.Values) string {
			switch {
			case strings.Contains(sql, "{until:Int64}"): // not a withdrawal
				o.sent["policy"]++
				if o.policyRow != nil {
					sql = o.policyRow(sql)
				}
			case strings.Contains(sql, "serverUUID()") && o.older != nil:
				sql = strings.Replace(sql, "now64(3, 'UTC'))", fmt.Sprintf("now64(3, 'UTC')) - %d", o.older(readings).Milliseconds()), 1)
				readings++
			}
			return sql
		})
		h := *c.http
		h.Transport = losing{h.Transport, &o.lose, &o.cut, o}
		c.http = &h
		return c, nil
	}
	o.boot = func() time.Duration {
		now := o.clock.now()
		if o.looked != nil {
			o.looked()
		}
		return now
	}
	ask, prove := o.ask, o.command.prove
	o.ask = func(ctx context.Context, question, id string) error {
		if question == askPrepared {
			o.began = o.clock.peek()
		}
		return ask(ctx, question, id)
	}
	o.command.prove = func(ctx context.Context, question string, v ...string) ([]string, error) {
		o.asked[question]++
		if question == askIssue {
			o.asked[v[0]]++
		}
		if o.question != nil {
			return o.question(prove, ctx, question, v)
		}
		return prove(ctx, question, v...)
	}
	o.reset()
	o.fresh()
	o.service.mu.Lock()
	o.service.proof.clock = o.clock.now
	o.service.mu.Unlock()
	return o
}

func (o *optIn) reset() {
	o.policyRow, o.older, o.question, o.looked, o.lose, o.cut, o.at = nil, nil, nil, nil, false, false, nil
	o.sent, o.asked, o.sends, o.refuse = map[string]int{}, map[string]int{}, nil, nil
}

// until moves the clock to that many seconds after step 4.
func (o *optIn) until(seconds float64) {
	o.clock.pass(o.began+time.Duration(seconds*1000)*time.Millisecond-o.clock.peek(), false)
}

func (o *optIn) policy() policy {
	o.t.Helper()
	return must(loadPolicy(context.Background(), o.db.client("test_policy")))
}

// issue asks for a challenge that enable would not ask for. The binding is the one of this policy.
func (o *optIn) issue(phase string, p policy) (string, error) {
	prepared := hashOf(o.prepared().line())
	self := must(askServer(context.Background(), o.db.client("test_policy")))
	out, err := o.asEnable(askIssue, phase, prepared, binding(self.UUID, prepared, phase, p))
	if err != nil {
		return "", err
	}
	return out[1], nil
}

func (o *optIn) asEnable(question string, v ...string) ([]string, error) {
	return proving(roleEnable, o.addr, o.lab.clients["enable"].get)(context.Background(), question, v...)
}

// consumed says whether the service has accepted the proof for this challenge.
func (o *optIn) consumed(id string) bool {
	out, err := o.asEnable(askConsume, id)
	return err == nil && out[0] == "5tuple-consumed"
}

// stopAt is an enable that is killed right before this step.
func (o *optIn) stopAt(step int) {
	o.t.Helper()
	o.at = func(n int) {
		if n == step {
			panic("killed")
		}
	}
	if killed, err := o.tryOn(context.Background()); !killed {
		o.t.Fatal(err)
	}
	o.at = nil
}

func (o *optIn) prepared() record {
	for _, d := range []records{o.record, o.live} {
		if r, err := d.read(); err == nil && r.State == statePrepared {
			return r
		}
	}
	o.t.Fatal("nothing is prepared")
	return record{}
}

// losing performs the insert of a policy, and then loses its reply.
type losing struct {
	next    http.RoundTripper
	on, cut *bool
	o       *optIn
}

func (l losing) RoundTrip(r *http.Request) (*http.Response, error) {
	b, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	r = r.Clone(r.Context())
	r.Body = io.NopCloser(bytes.NewReader(b))
	if strings.Contains(string(b), "{until:Int64}") {
		l.o.sends = append(l.o.sends, r.URL.RawQuery+" "+string(b))
		if f := l.o.refuse; f != nil {
			if res := f(len(l.o.sends)); res != nil {
				return res, nil
			}
		}
	}
	if *l.cut && strings.Contains(string(b), "{until:Int64}") {
		r = r.Clone(context.WithoutCancel(r.Context()))
		go func() {
			if res, err := l.next.RoundTrip(r); err == nil {
				res.Body.Close()
			}
		}()
		time.Sleep(300 * time.Millisecond)
		return nil, errors.New("TEST-ONLY")
	}
	res, err := l.next.RoundTrip(r)
	if err == nil && *l.on && strings.Contains(string(b), "{until:Int64}") {
		res.Body.Close()
		return nil, errors.New("TEST-ONLY")
	}
	return res, err
}

func howItEnded(err error) string {
	switch {
	case err == nil:
		return "active"
	case errors.Is(err, errMaybeActive):
		return "detail may be active"
	case errors.Is(err, errNotConfirmed):
		return "not confirmed"
	}
	return "refused"
}

// Every case of enable in the fixtures, with the real command, service, maintenance and database.
func TestProofOptIn(t *testing.T) {
	db := startServer(t)
	db.setUp()
	var f struct {
		Enable_cases []struct {
			Name, Expect string
			Policy_on    any
			Grant        bool
		}
	}
	fixture(t, "proof-v1.json", &f)
	o := newOptIn(t, db)
	ctx := context.Background()
	// The long cases: a phase off that is consumed only after 110 s, and phase on at 130 s.
	long := func(look, seen, answer float64) {
		o.at = func(step int) {
			switch step {
			case step4a:
				o.until(20) // so phase off is issued at 20, 50, 80 and 110 s
			case step5a:
				o.until(130)
			case 7:
				o.until(look)
				o.looked = func() { o.until(seen); o.looked = nil }
			case 8:
				o.service.see() // as it does every 100 ms
				o.until(answer)
			}
		}
		o.question = func(ask prover, ctx context.Context, name string, v []string) ([]string, error) {
			if name == askConsume && o.clock.peek()-o.began < 110*time.Second {
				o.clock.pass(10*time.Second, false)
				return proving(roleEnable, o.addr, o.lab.clients["enable"].get)(ctx, name, v...)
			}
			return ask(ctx, name, v...)
		}
	}
	// The reply to the first consumption is lost, and the next begins 20 s later.
	lost := func() {
		o.question = func(ask prover, ctx context.Context, name string, v []string) ([]string, error) {
			out, err := ask(ctx, name, v...)
			if name == askConsume && o.clock.peek() == o.began {
				if err != nil || out[0] != "5tuple-consumed" {
					t.Errorf("not consumed: %q, %v", out, err)
				}
				o.clock.pass(20*time.Second, false)
				return nil, errNotGranted
			}
			return out, err
		}
	}
	held := func(at int, asleep bool) {
		o.at = func(step int) {
			if step == at {
				o.clock.pass(31*time.Second, asleep)
			}
		}
	}
	slowAnswer := func() {
		o.policyRow = func(sql string) string { o.clock.pass(31500*time.Millisecond, false); return sql }
	}
	beforePhaseOn := func(asleep bool) {
		o.question = func(ask prover, ctx context.Context, name string, v []string) ([]string, error) {
			if name == askIssue && v[0] == phaseOn {
				o.clock.pass(31500*time.Millisecond, asleep)
			}
			out, err := ask(ctx, name, v...)
			if name == askIssue && v[0] == phaseOn && !errors.Is(err, errRefused) {
				t.Errorf("phase on after 31.5 s: %v", err)
			}
			return out, err
		}
	}
	none := func(t *testing.T, what string, n, want int) {
		t.Helper()
		if n != want {
			t.Errorf("%s: %d times, not %d", what, n, want)
		}
	}
	type check = func(t *testing.T)
	cases := map[string]func() check{
		"step 5 answers after 31.5 s with success": func() check {
			slowAnswer()
			return func(t *testing.T) { none(t, "phase on", o.asked[phaseOn], 0) }
		},
		"the same, and enable asks for phase on anyway": func() check {
			slowAnswer()
			return func(t *testing.T) {
				if _, err := o.issue(phaseOn, o.policy()); !errors.Is(err, errRefused) {
					t.Error(err)
				}
			}
		},
		"held up for 31 s before step 5 sends": func() check {
			held(5, false)
			return func(t *testing.T) { none(t, "the policy was sent", o.sent["policy"], 0) }
		},
		"held up after the last look at the clock in step 5, asks for phase on at 31.5 s": func() check {
			beforePhaseOn(false)
			return func(t *testing.T) { none(t, "phase on", o.asked[phaseOn], 1) }
		},
		"the host sleeps for 31 s at that point": func() check {
			beforePhaseOn(true)
			return func(t *testing.T) { none(t, "phase on", o.asked[phaseOn], 1) }
		},
		"no reply to policy on": func() check {
			o.lose = true
			return func(t *testing.T) {
				none(t, "the policy was sent", o.sent["policy"], 1)
				none(t, "phase off", o.asked[phaseOff], 1)
				none(t, "phase on", o.asked[phaseOn], 0)
			}
		},
		"policy on reports success, but the row is not there or not the newest": func() check {
			o.policyRow = func(sql string) string { return sql + " AND 1 = 0" }
			return func(t *testing.T) { none(t, "phase on", o.asked[phaseOn], 0) }
		},
		"held up for 31 s before step 6":         func() check { held(6, false); return nil },
		"held up for 31 s between steps 6 and 7": func() check { held(7, false); return func(t *testing.T) { o.record.state(t, statePrepared) } },
		"held up for 31 s right before the rename of step 7": func() check {
			o.at = func(step int) {
				if step == 7 {
					o.looked = func() { o.clock.pass(31*time.Second, false); o.looked = nil }
				}
			}
			return func(t *testing.T) { o.record.state(t, stateEnabled) }
		},
		"step 4 refused, or its reply lost": func() check {
			ask := o.ask
			o.ask = func(ctx context.Context, question, id string) error {
				return errors.Join(ask(ctx, question, id), errNotGranted)
			}
			return func(t *testing.T) { o.ask = ask; none(t, "questions", len(o.asked), 0) }
		},
		"exactly 150 s at a look before the rename of step 6": func() check {
			long(0, 0, 0)
			at := o.at
			o.at = func(step int) {
				if at(step); step == 6 {
					o.until(150)
				}
			}
			return func(t *testing.T) { none(t, "phase on", o.asked[phaseOn], 1); o.live.state(t, statePrepared) }
		},
		"exactly 150 s at the look right before the rename of step 7": func() check {
			long(150, 150, 150)
			return func(t *testing.T) { o.live.state(t, stateEnabled); o.record.state(t, statePrepared) }
		},
		"held up after that look, and the service first sees the grant after the 150 s": func() check { long(149.9, 150.9, 151); return nil },
		"the same, first seen at exactly 150 s":                                         func() check { long(149.8, 150, 150.1); return nil },
		"the same, first seen in time, and step 8 in time":                              func() check { long(149.7, 149.8, 149.9); return nil },
		"first seen in time, and the answer of step 8 comes at exactly 150 s or later":  func() check { long(149.8, 149.9, 150); return nil },
		"first seen in time, and step 8 has no answer": func() check {
			ask, n := o.ask, 0
			o.ask = func(ctx context.Context, question, id string) error {
				err := ask(ctx, question, id)
				if question == askActive {
					n++
					err = errNotGranted
				}
				return err
			}
			return func(t *testing.T) { o.ask = ask; none(t, "step 8", n, 1) }
		},
		"issue refused again and again in 4a": func() check {
			o.question = func(_ prover, _ context.Context, _ string, _ []string) ([]string, error) {
				o.clock.pass(10*time.Second, false)
				return nil, errRefused
			}
			return func(t *testing.T) {
				none(t, "phase off", o.asked[phaseOff], 15)
				none(t, "phase on", o.asked[phaseOn], 0)
			}
		},
		"phase off asked again while policy on has no reply, 30 s or more after the issue of the first consumed one": func() check {
			p := o.policy()
			o.lose = true
			return func(t *testing.T) {
				for _, at := range []float64{30, 40} {
					o.until(at)
					if _, err := o.issue(phaseOff, p); !errors.Is(err, errRefused) {
						t.Errorf("after %.0f s: %v", at, err)
					}
				}
			}
		},
		"FAILING CONTROL: the same within these 30 s, then the row comes in time": func() check {
			p := o.policy()
			o.policyRow = func(sql string) string { // it is sent, and its row is not there yet
				o.until(20)
				id := must(o.issue(phaseOff, p))
				if did, err := o.m.answer(ctx, &maintenanceResult{}); !did || err != nil {
					t.Errorf("maintain: %t, %v", did, err)
				}
				if !o.consumed(id) {
					t.Error("phase off again was refused")
				}
				return sql
			}
			return nil
		},
		"no reply to consume in 4a, begun again, second database time 20 s after the first, and policy on starts 32 s after the first": func() check {
			lost()
			o.at = func(step int) {
				if step == 5 {
					o.until(32)
				}
			}
			return func(t *testing.T) {
				none(t, "phase off", o.asked[phaseOff], 2)
				none(t, "the policy was sent", o.sent["policy"], 0)
			}
		},
		"the same, and policy on starts after 29.9 s and runs for 3 s": func() check {
			lost()
			o.at = func(step int) {
				if step == 5 {
					o.until(29.9)
				}
			}
			o.older = func(n int) time.Duration { return []time.Duration{25 * time.Second, 5 * time.Second, 0}[n] }
			o.policyRow = func(sql string) string { o.clock.pass(3*time.Second, false); return sql + " AND sleep(3) = 0" }
			return func(t *testing.T) {
				none(t, "phase off", o.asked[phaseOff], 2)
				none(t, "phase on", o.asked[phaseOn], 0)
				none(t, "the policy was sent", o.sent["policy"], 1)
			}
		},
		"phase on asked at 29.6 s with a binding made in advance, and the row comes at 34.4 s": func() check {
			o.at = func(step int) {
				if step != 5 {
					return
				}
				r := o.prepared()
				p := keep
				p.Enabled, p.Revision, p.SinceMilli, p.Changed = true, r.Revision, r.SinceMilli, r.SinceMilli
				o.until(29.6)
				id := must(o.issue(phaseOn, p)) // nobody can see yet that the row is missing
				o.until(34.4)
				must(0, db.client("test_policy").exec(ctx, policyRow, p.params()))
				o.until(34.5)
				did, err := o.m.answer(ctx, &maintenanceResult{})
				if !did || !errors.Is(err, errRefused) { // the sweep was clear, and the service refused
					t.Errorf("maintain: %t, %v", did, err)
				}
				if o.consumed(id) {
					t.Error("phase on was accepted")
				}
				// An enable that goes on anyway.
				for _, d := range []records{o.live, o.record} {
					d.write(t, string(r.grant().line()))
				}
				o.until(59.5)
				if o.service.answers(askActive, r.Generation) || o.permitted() {
					t.Error("a late row led to a grant")
				}
				panic("killed")
			}
			return nil
		},
		"the row is read in time, but the sweep of phase on ends 30 s or more after the issue of the first consumed phase off": func() check {
			o.at = func(step int) {
				if step == step5a {
					o.until(20)
					o.m.db = o.m.db.tapped(func(sql string, _ url.Values) string {
						if strings.Contains(sql, "flowwatch.daily DROP PARTITION ID '0'") {
							o.until(30)
						}
						return sql
					})
				}
			}
			return func(t *testing.T) { o.m = nil; none(t, "phase on", o.asked[phaseOn], 1) }
		},
		"restarted at any point after step 2": func() check {
			for _, step := range []int{3, 4, step4a, 5, step5a, 6, 7, 8} {
				o.at = func(n int) {
					if n == step {
						panic("killed")
					}
				}
				o.tryOn(ctx)
				o.at = nil
				if err := o.enable(ctx, keep); err == nil || step != 8 && o.permitted() {
					t.Errorf("before step %d: %v", step, err)
				}
				o.off()
				o.now = o.now.Add(time.Millisecond)
			}
			o.at = func(n int) {
				if n == 3 {
					panic("killed")
				}
			}
			return nil
		},
		"maintain is not running": func() check {
			o.question = func(_ prover, ctx context.Context, name string, v []string) ([]string, error) {
				o.clock.pass(time.Second, false)
				return proving(roleEnable, o.addr, o.lab.clients["enable"].get)(ctx, name, v...)
			}
			return func(t *testing.T) {
				if took := o.clock.peek() - o.began; took < 149*time.Second || took > 152*time.Second {
					t.Errorf("ended after %s", took)
				}
				none(t, "phase on", o.asked[phaseOn], 0)
			}
		},
		"a service without this exchange": func() check {
			o.question = func(_ prover, ctx context.Context, name string, v []string) ([]string, error) {
				o.clock.pass(10*time.Second, false)
				return nil, errRefused // what f4cb73a says to a question that it does not know
			}
			return nil
		},
		"an older enable with this service": func() check {
			o.at = func(step int) {
				if step == step4a {
					r := o.prepared()
					for _, d := range []records{o.live, o.record} {
						d.write(t, string(r.grant().line()))
						o.service.see()
					}
					if o.service.answers(askActive, r.Generation) || o.permitted() {
						t.Error("a grant without a proof")
					}
					panic("killed")
				}
			}
			return nil
		},
		"everything succeeds": func() check { return nil },
	}
	if len(cases) != len(f.Enable_cases) || len(cases) != 30 {
		t.Fatalf("%d cases, and %d in the fixtures", len(cases), len(f.Enable_cases))
	}
	for _, c := range f.Enable_cases {
		prepare := cases[c.Name]
		if prepare == nil {
			t.Fatalf("no test for %q", c.Name)
		}
		t.Run(c.Name, func(t *testing.T) {
			began := time.Now()
			defer o.recover1(t)
			o.now = o.now.Add(time.Millisecond)
			o.service.see()
			after := prepare()
			killed, err := o.tryOn(ctx)
			got, want := howItEnded(err), "not confirmed"
			switch {
			case strings.Contains(strings.ToLower(c.Expect), "detail may be active"):
				want = "detail may be active"
			case c.Grant && !strings.HasPrefix(c.Expect, "forbidden"), strings.HasPrefix(c.Name, "FAILING CONTROL"):
				want = "active"
			case strings.HasPrefix(c.Expect, "refused until"), strings.HasPrefix(c.Expect, "no grant is ever"), strings.HasPrefix(c.Name, "phase on asked at 29.6"):
				want = "" // it was killed, or is another program
			}
			if want != got && want != "" || killed != (want == "") {
				t.Errorf("%s, killed %t: %v", got, killed, err)
			}
			if want, ok := c.Policy_on.(bool); ok && o.policy().on() != want {
				t.Errorf("policy on is %t", !want)
			}
			if got := o.permitted(); got != c.Grant {
				t.Errorf("permitted is %t", got)
			}
			if r, err := o.record.read(); err == nil && r.Generation+r.generation() != "" {
				for name, q := range map[string]string{"writer": askStore, "maintain": askPromote} {
					if got := asking(roleNames[name], o.addr, o.lab.clients[name].get)(ctx, q, r.generation()) == nil; got != c.Grant {
						t.Errorf("%s is %t", q, got)
					}
				}
			}
			if n := o.sent["policy"]; n > 1 && !strings.HasPrefix(c.Name, "restarted") {
				t.Errorf("the policy was sent %d times", n)
			}
			db.expect("test_admin", "SELECT count() FROM flowwatch.maintenance", "0")
			if left := db.left(); left != "" {
				t.Error(left)
			}
			if after != nil {
				after(t)
			}
			t.Logf("%s, killed %t, after %s", got, killed, time.Since(began).Round(time.Millisecond))
		})
	}
}

// tryOn is enable. A test may kill it with a panic at any step.
func (o *optIn) tryOn(ctx context.Context) (killed bool, err error) {
	defer func() {
		if p := recover(); p == "killed" {
			killed = true
		} else if p != nil {
			panic(p)
		}
	}()
	return false, o.enable(ctx, keep)
}

// recover1 is what always leads back: disable, and only then another opt-in.
func (o *optIn) recover1(t *testing.T) {
	t.Helper()
	o.reset()
	if r, err := o.record.read(); err == nil && r.State != stateOff && o.enable(context.Background(), keep) == nil {
		t.Error("another opt-in before disable")
	}
	o.off()
	if o.permitted() || o.policy().Enabled {
		t.Error("still on after disable")
	}
}

// Which reading counts if 4a begins more than once. Only the first consumption that could have
// succeeded decides: a clear refusal before it does not.
func TestProofReadings(t *testing.T) {
	db := startServer(t)
	db.setUp()
	o := newOptIn(t, db)
	// 4a begins at 0, where the service refuses the challenge. At 10 s and at 20 s the reply to
	// consume is lost, and at 25 s it arrives.
	begins := []float64{0, 10, 20, 25}
	replies := func(t *testing.T) {
		n := 0
		o.question = func(ask prover, ctx context.Context, name string, v []string) ([]string, error) {
			if v[0] == phaseOff && n == 0 {
				n++
				o.until(begins[n])
				return nil, errRefused
			}
			out, err := ask(ctx, name, v...)
			if name == askConsume && n < 3 {
				if err != nil || out[0] != "5tuple-consumed" {
					t.Errorf("not consumed: %q, %v", out, err)
				}
				n++
				o.until(begins[n])
				return nil, errNotGranted
			}
			return out, err
		}
	}
	for _, c := range []struct {
		name     string
		at       float64 // when the policy is sent
		database bool    // only the database's clock says so, and enable has not noticed
		want     string
		sent     int
	}{
		// The real clock of the database goes on too, so this leaves it 5 s. TestProofDatabaseTime has the exact limit.
		{"25 s after the one at 10 s", 35, true, "active", 1},
		{"29.999 s after it, by enable's own clock", 39.999, false, "active", 1}, // and the clock stands still until phase on
		{"exactly 30 s after it, by enable's own clock", 40, false, "not confirmed", 0},
		{"30 s after it, by the database's clock", 40, true, "not confirmed", 1},
		{"32 s after it, by the database's clock", 42, true, "not confirmed", 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			defer o.recover1(t)
			o.now = o.now.Add(time.Millisecond)
			replies(t)
			if c.database {
				o.older = func(n int) time.Duration {
					if n >= len(begins) {
						return 0
					}
					return time.Duration((c.at - begins[n]) * float64(time.Second))
				}
			}
			o.at = func(step int) {
				if step == 5 && !c.database {
					o.until(c.at)
				}
				if step == step5a && c.want != "active" && c.database {
					t.Error("went on without the row")
				}
			}
			o.looked = nil
			err := o.enable(context.Background(), keep)
			if howItEnded(err) != c.want || o.sent["policy"] != c.sent || o.asked[phaseOff] != 4 {
				t.Errorf("%v, sent %d times, phase off %d times", err, o.sent["policy"], o.asked[phaseOff])
			}
			if on := o.policy().on(); on != (c.want == "active") || o.permitted() != (c.want == "active") {
				t.Errorf("policy on is %t", on)
			}
		})
	}

	// The service alone also counts from the first consumed one, which was issued at 10 s.
	t.Run("the service", func(t *testing.T) {
		defer o.recover1(t)
		o.now = o.now.Add(time.Millisecond)
		replies(t)
		p := o.policy()
		o.at = func(step int) {
			if step == 5 {
				o.until(39.999)
				must(o.issue(phaseOff, p))
				o.until(40)
				if _, err := o.issue(phaseOff, p); !errors.Is(err, errRefused) {
					t.Error(err)
				}
				panic("killed")
			}
		}
		if killed, err := o.tryOn(context.Background()); !killed {
			t.Error(err)
		}
	})

	// Between two questions, enable really waits.
	t.Run("one second", func(t *testing.T) {
		defer o.recover1(t)
		o.now = o.now.Add(time.Millisecond)
		pause := o.pause
		o.pause = 0
		defer func() { o.pause = pause }()
		var at []time.Time
		o.question = func(prover, context.Context, string, []string) ([]string, error) {
			at = append(at, time.Now())
			if len(at) == 3 {
				o.until(150)
			}
			return nil, errRefused
		}
		err := o.enable(context.Background(), keep)
		if howItEnded(err) != "not confirmed" || !errors.Is(err, errNoProof) || len(at) != 3 || at[1].Sub(at[0]) < time.Second || at[2].Sub(at[1]) < time.Second {
			t.Errorf("%v, %v", err, at)
		}
	})
}

// The condition in policy on, with both times of the fixtures instead of the real clock.
func TestProofDatabaseTime(t *testing.T) {
	db := startServer(t)
	db.setUp()
	var f struct {
		Database_time []struct {
			Name                                        string
			Read_at_s, Database_time_s, Read_again_at_s float64
			Inserted                                    bool
			Control                                     *struct{ Without string }
		}
	}
	fixture(t, "proof-v1.json", &f)
	if len(f.Database_time) != 12 {
		t.Fatal("cases are missing")
	}
	ctx, controls := context.Background(), 0
	milli := func(s float64) int64 { return int64(s*1000 + 0.5) }
	for _, c := range f.Database_time {
		try := func(from int64) bool {
			db.exec("TRUNCATE TABLE flowwatch.policy")
			p := keep
			p.Enabled, p.Revision, p.SinceMilli, p.Changed = true, 7, 1798735490000, 1798735490000
			n := 0
			client := db.client("test_policy").tapped(func(sql string, _ url.Values) string {
				if strings.Contains(sql, "{until:Int64}") {
					n = strings.Count(sql, "toUnixTimestamp64Milli(now64(3, 'UTC'))")
					sql = strings.ReplaceAll(sql, "toUnixTimestamp64Milli(now64(3, 'UTC'))", fmt.Sprint(milli(c.Database_time_s)))
					if strings.Contains(c.Name, "runs for 3 s") {
						sql += " AND sleep(3) = 0"
					}
				}
				return sql
			})
			err := turnOn(ctx, client, policy{}, p, from, always)
			in := db.value("test_admin", "SELECT count() FROM flowwatch.policy") == "1"
			if n != 2 || in != (err == nil) || !in && !errors.Is(err, errOtherPolicy) {
				t.Errorf("%s: inserted %t, %v", c.Name, in, err)
			}
			return in
		}
		if got := try(milli(c.Read_at_s)); got != c.Inserted {
			t.Errorf("%s: inserted %t", c.Name, got)
		}
		if c.Control != nil {
			controls++
			from := milli(c.Database_time_s) // without the time, it would always fit
			if c.Control.Without == "the first reading" {
				from = milli(c.Read_again_at_s)
			}
			if !try(from) {
				t.Errorf("%s: the control without %s changes nothing", c.Name, c.Control.Without)
			}
		}
	}
	if controls != 5 {
		t.Errorf("%d controls", controls)
	}
}

// A policy that arrives too late is never the newest after disable, and never permits anything.
func TestProofLatePolicy(t *testing.T) {
	db := startServer(t)
	db.setUp()
	var f struct {
		Late_policy []struct {
			Name              string
			Policy_rows_added any
		}
	}
	fixture(t, "proof-v1.json", &f)
	ctx := context.Background()
	type lateCase func(t *testing.T, o *optIn)
	on := func() string { return db.value("test_admin", "SELECT countIf(enabled) FROM flowwatch.policy") }
	runs := func() bool {
		return db.value("test_admin", "SELECT count() FROM system.processes WHERE query_id = '"+policyID+"' AND query LIKE '%sleep(%'") == "1"
	}
	late := func(t *testing.T, o *optIn) {
		o.policyRow = func(sql string) string { o.clock.pass(31500*time.Millisecond, false); return sql }
		if err := o.enable(ctx, keep); howItEnded(err) != "not confirmed" {
			t.Error(err)
		}
	}
	// nothing is what holds for every late row, until disable has confirmed everything.
	nothing := func(t *testing.T, o *optIn) {
		t.Helper()
		g := record{}
		if r, err := o.record.read(); err == nil {
			g = r
		}
		for name, q := range map[string]string{"enable": askActive, "writer": askStore, "maintain": askPromote} {
			if asking(roleNames[name], o.addr, o.lab.clients[name].get)(ctx, q, g.generation()) == nil {
				t.Errorf("%s was answered", q)
			}
		}
		if o.permitted() {
			t.Error("the API was permitted")
		}
		w := must(newWriter(db.client("test_writer"), o.record, o.ask))
		if err := w.begin(ctx); !errors.Is(err, errDisabled) && !errors.Is(err, errNotGranted) {
			t.Errorf("the writer: %v", err)
		}
		if o.enable(ctx, keep) == nil {
			t.Error("another opt-in")
		}
		db.expect("test_admin", "SELECT count() FROM flowwatch.maintenance", "0")
		if left := db.left(); left != "" {
			t.Error(left)
		}
	}
	confirmed := func(t *testing.T, o *optIn) {
		t.Helper()
		o.reset()
		o.now = o.now.Add(time.Millisecond)
		if out, err := o.disable(ctx, disableOptions{}); err != nil {
			t.Errorf("%+v, %v", out, err)
		}
		o.record.state(t, stateOff)
		if p := o.policy(); p.Enabled || p.tied || p.Revision <= slices.Max(p.optIns()) {
			t.Errorf("the newest policy is %+v", p)
		}
	}
	// later is another command, a moment after the one that still runs.
	later := func(o *optIn) command {
		c, now := o.site.command, o.now.Add(time.Millisecond)
		c.clock = func() time.Time { return now }
		return c
	}
	slow := func(o *optIn, seconds string) (ended chan error) {
		o.policyRow = func(sql string) string { return sql + seconds }
		ended = make(chan error, 1)
		go func() { ended <- o.enable(ctx, keep) }()
		waitFor(t, runs)
		return ended
	}
	cases := map[string]lateCase{
		"the row ends after 31.5 s, then disable": func(t *testing.T, o *optIn) {
			late(t, o)
			nothing(t, o)
			confirmed(t, o)
		},
		"disable begins while the statement runs": func(t *testing.T, o *optIn) {
			ended := slow(o, " AND sleep(2.5) = 0")
			other := later(o)
			if out, err := other.disable(ctx, disableOptions{}); err != nil || runs() {
				t.Errorf("%+v, %v", out, err)
			}
			if err := <-ended; howItEnded(err) != "not confirmed" {
				t.Error(err)
			}
			confirmed(t, o)
		},
		"the statement runs longer than disable waits": func(t *testing.T, o *optIn) {
			ended := slow(o, " AND sleep(3) = 0")
			short, stop := context.WithTimeout(ctx, time.Second)
			defer stop()
			other := later(o)
			if _, err := other.disable(short, disableOptions{}); err == nil || !runs() {
				t.Errorf("disable: %v", err)
			}
			o.record.state(t, stateWithdrawn)
			if err := <-ended; howItEnded(err) != "not confirmed" {
				t.Error(err)
			}
			nothing(t, o)
			confirmed(t, o)
		},
		"the statement starts only after the off row": func(t *testing.T, o *optIn) {
			reached, goOn := make(chan bool), make(chan bool)
			o.policyRow = func(sql string) string { reached <- true; <-goOn; return sql }
			ended := make(chan error, 1)
			go func() { ended <- o.enable(ctx, keep) }()
			<-reached
			other := later(o)
			if out, err := other.disable(ctx, disableOptions{}); err != nil {
				t.Errorf("%+v, %v", out, err)
			}
			goOn <- true
			if err := <-ended; howItEnded(err) != "not confirmed" {
				t.Error(err)
			}
			if p := o.policy(); p.Enabled {
				t.Error("it turned storage on")
			}
			confirmed(t, o)
		},
		"no reply, and the row comes 5 s later": func(t *testing.T, o *optIn) {
			o.cut = true
			o.policyRow = func(sql string) string { return sql + " AND sleep(2.5) = 0 AND sleep(2.5) = 0" }
			if err := o.enable(ctx, keep); howItEnded(err) != "not confirmed" {
				t.Error(err)
			}
			if !runs() || on() != "0" {
				t.Fatal("the statement is not running any more")
			}
			began := time.Now()
			confirmed(t, o)
			if runs() || time.Since(began) < 2*time.Second {
				t.Errorf("disable did not wait: %s", time.Since(began))
			}
		},
		"the database is killed while the statement runs": func(t *testing.T, o *optIn) {
			ended := slow(o, " AND sleep(3) = 0")
			docker(t, "kill", "-s", "KILL", db.container)
			if err := <-ended; howItEnded(err) != "not confirmed" {
				t.Error(err)
			}
			docker(t, "start", db.container)
			db.connect()
			t.Logf("%s rows", on())
			confirmed(t, o)
		},
		"the database is killed after the late row": func(t *testing.T, o *optIn) {
			late(t, o)
			docker(t, "kill", "-s", "KILL", db.container)
			docker(t, "start", db.container)
			db.connect()
			nothing(t, o)
			confirmed(t, o)
		},
		"enable is restarted after the late row": func(t *testing.T, o *optIn) {
			late(t, o)
			for range 3 {
				if err := o.enable(ctx, keep); howItEnded(err) != "refused" {
					t.Error(err)
				}
			}
			nothing(t, o)
			confirmed(t, o)
		},
		"the service is restarted after the late row": func(t *testing.T, o *optIn) {
			late(t, o)
			o.service.kill()
			o.serve()
			o.service.see()
			nothing(t, o)
			for range 2 {
				o.now = o.now.Add(time.Millisecond)
				if out, err := o.disable(ctx, disableOptions{}); err == nil || !out.Deleted || out.Fenced {
					t.Errorf("%+v, %v", out, err)
				}
				o.record.state(t, stateWithdrawn)
			}
			if o.policy().Enabled || db.left() != "" {
				t.Error("it was not turned off and emptied")
			}
		},
	}
	if len(f.Late_policy) != len(cases) || len(cases) != 9 {
		t.Fatal("cases are missing")
	}
	for _, c := range f.Late_policy {
		t.Run(c.Name, func(t *testing.T) {
			db.exec("TRUNCATE TABLE flowwatch.policy")
			o := newOptIn(t, db)
			cases[c.Name](t, o)
			if want, ok := c.Policy_rows_added.(float64); ok && on() != fmt.Sprint(want) {
				t.Errorf("%s rows were added", on())
			}
		})
	}
}

// stuck never answers a statement that begins with this, until the request is given up.
type stuck struct {
	next    http.RoundTripper
	sql     string
	reached chan bool
}

func (s stuck) RoundTrip(r *http.Request) (*http.Response, error) {
	b, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	if strings.Contains(string(b), s.sql) {
		select {
		case s.reached <- true:
		default:
		}
		<-r.Context().Done()
		return nil, r.Context().Err()
	}
	r = r.Clone(r.Context())
	r.Body = io.NopCloser(bytes.NewReader(b))
	return s.next.RoundTrip(r)
}

func (c *client) stuck(sql string) (*client, chan bool) {
	same, h := *c, *c.http
	s := stuck{h.Transport, sql, make(chan bool, 1)}
	h.Transport, same.http = s, &h
	return &same, s.reached
}

// hoursAgo is the database's hour n hours ago, as SQL.
func hoursAgo(n int) string { return fmt.Sprintf("toStartOfHour(now() - toIntervalHour(%d))", n) }

func addDue(db *server) {
	db.exec("INSERT INTO flowwatch.events (sequence, observed_at, hour, expires_at) SELECT 9999, now() - toIntervalHour(30), " + hoursAgo(30) + ", " + hoursAgo(6))
	if left := db.left(); left != "events=1" {
		db.t.Fatalf("what should be due is %q", left)
	}
}

// What makes maintain prove, and what makes it stay silent. Every case has a real challenge.
func TestProofSweep(t *testing.T) {
	db := startServer(t)
	db.setUp()
	var f struct {
		Sweep []struct {
			Name, Phase   string
			Missing_right []string
			Proves        bool
			Fetches       *bool
			Probes_sent   *int
			Control       *struct{ Without, Expect string }
		}
		Sweep_statements struct {
			Off, On struct{ Empties, Drops_partition_0_of []string }
		}
	}
	fixture(t, "proof-v1.json", &f)
	if len(f.Sweep) != 51 {
		t.Fatalf("%d cases", len(f.Sweep))
	}
	db.exec("SYSTEM STOP TTL MERGES") // or the database could remove the rows of a case by itself
	ctx := context.Background()
	o := newOptIn(t, db)
	var m *maintainer
	var id string
	lose := func(n *int, when func(sql string) bool) { // every n-th reply
		c, h := *m.db, *m.db.http
		h.Transport, c.http = lossy{h.Transport, func(sql string) bool { *n++; return when(sql) }}, &h
		m.db = &c
	}
	change := func(do func(sql string, q url.Values) string) { m.db = m.db.tapped(do) }
	once := func(begins string, do func()) {
		done := false
		change(func(sql string, _ url.Values) string {
			if !done && strings.Contains(sql, begins) {
				done = true
				do()
			}
			return sql
		})
	}
	again := func(phase string) { id = must(o.issue(phase, o.policy())) }
	answer := func() (bool, error) { return m.answer(ctx, &maintenanceResult{}) }
	oldest := "DROP PARTITION ID '0'"
	// The sessions from before cannot be asked for.
	unsettled := func(on *bool) {
		change(func(sql string, q url.Values) string {
			if *on && q.Get("close_session") == "1" {
				return "SELECT TEST_ONLY"
			}
			return sql
		})
	}
	// What a case does before maintain looks. Its phase is the one of the fixtures, or this.
	type sweepCase struct {
		phase string
		do    func(t *testing.T)
		after func(t *testing.T)
	}
	nothing := func(*testing.T) {}
	cases := map[string]sweepCase{
		"phase off, all twelve statements succeed, 0 rows left": {"", nothing, nil},
		"phase on, all five probes succeed, every due partition dropped, none left": {"", func(*testing.T) { addDue(db) }, func(t *testing.T) {
			if left := db.left(); left != "" {
				t.Error(left)
			}
		}},
		"phase on, nothing was due": {"", nothing, nil},
		"one deletion failed": {phaseOff, func(*testing.T) {
			change(func(sql string, _ url.Values) string {
				if sql == "TRUNCATE TABLE flowwatch.hours" {
					return "TRUNCATE TABLE flowwatch.test_only"
				}
				return sql
			})
		}, func(t *testing.T) {
			if m.quiet {
				t.Error("it does not ask for old sessions again")
			}
		}},
		"a reply to a deletion was lost": {phaseOn, func(*testing.T) {
			lose(new(int), func(sql string) bool { return strings.Contains(sql, oldest) })
		}, func(t *testing.T) {
			m.db = db.client("test_maintenance")
			blocked := true
			unsettled(&blocked)
			again(phaseOn)
			if did, err := answer(); did || err == nil {
				t.Errorf("it asked for a challenge: %t, %v", did, err)
			}
			blocked = false
			if did, err := answer(); !did || err != nil || !o.consumed(id) {
				t.Errorf("then: %t, %v", did, err)
			}
		}},
		"maintain has just started, and an old deletion session has not ended or cannot be asked for": {phaseOn, func(*testing.T) {
			blocked := true
			unsettled(&blocked)
			addDue(db)
		}, func(t *testing.T) {
			blocked := true
			m = o.site.maintainer()
			unsettled(&blocked)
			if _, err := m.run(ctx); err != nil || db.left() != "" {
				t.Errorf("the ordinary expiry: %v, %s", err, db.left())
			}
			// The same with a real statement of an earlier process, which the database has accepted.
			held, s := db.client("test_maintenance").as(maintainID).slowed("TRUNCATE TABLE flowwatch.checking")
			ended := make(chan error, 1)
			go func() { ended <- purge(ctx, held, always) }()
			<-s.reached
			m = o.site.maintainer()
			if did, err := answer(); did || err == nil {
				t.Errorf("with an old statement on its way: %t, %v", did, err)
			}
			close(s.goOn)
			if err := <-ended; err != nil {
				t.Log(err)
			}
			if did, err := answer(); !did || err != nil || !o.consumed(id) {
				t.Errorf("after it: %t, %v", did, err)
			}
		}},
		"maintain has just started, and the database says that all old sessions have ended": {phaseOn, nothing, func(t *testing.T) {
			if !m.quiet {
				t.Error("it did not ask")
			}
		}},
		"partition 0 of one of the five tables has rows before the probes": {phaseOn, func(*testing.T) {
			db.exec("INSERT INTO flowwatch.events (sequence, hour, expires_at) SELECT 1, toDateTime(0, 'UTC'), toDateTime(3600, 'UTC')")
		}, func(t *testing.T) {
			if _, err := m.run(ctx); err != nil || db.left() != "" {
				t.Errorf("the ordinary expiry: %v, %s", err, db.left())
			}
			for _, phase := range []string{phaseOn, phaseOff} {
				if phase == phaseOff {
					o.recover1(t)
					o.now = o.now.Add(time.Millisecond)
					o.stopAt(step4a)
				}
				for _, table := range probed {
					column := "hour"
					if table == "daily" || table == "hourly" {
						column = "day"
					}
					db.exec("INSERT INTO flowwatch." + table + " (" + column + ", expires_at) SELECT toDateTime(0, 'UTC'), toDateTime(3600, 'UTC')")
					m = o.site.maintainer()
					change(func(sql string, _ url.Values) string {
						if strings.Contains(sql, oldest) || strings.HasPrefix(sql, "TRUNCATE") {
							t.Errorf("%s, %s: sent %s", phase, table, sql)
						}
						return sql
					})
					again(phase)
					if did, err := answer(); !did || err == nil || o.consumed(id) {
						t.Errorf("%s, %s: %t, %v", phase, table, did, err)
					}
					db.exec("TRUNCATE TABLE flowwatch." + table)
				}
			}
		}},
		"due data is still there at the end": {phaseOn, func(*testing.T) {
			addDue(db)
			change(func(sql string, _ url.Values) string {
				if strings.Contains(sql, "DROP PARTITION") && !strings.Contains(sql, oldest) {
					return "SELECT 1"
				}
				return sql
			})
		}, func(t *testing.T) { db.exec("TRUNCATE TABLE flowwatch.events") }},
		"the ordinary expiry before the fetch failed": {phaseOn, nil, nil},
		"another maintain has the lock":               {phaseOn, nil, nil},
		"the sweep began before the fetch":            {phaseOn, nil, nil},
		"the policy changed between the first and the last look": {phaseOn, func(*testing.T) {
			once(oldest, func() {
				db.exec("INSERT INTO flowwatch.policy SELECT * REPLACE (revision + 1 AS revision) FROM flowwatch.policy ORDER BY revision DESC LIMIT 1")
			})
		}, nil},
		"the record changed between the first and the last look": {phaseOn, func(t *testing.T) {
			once(oldest, func() { must(0, o.record.mark(o.now.UnixMilli())) })
		}, nil},
		"the newest policy is tied": {phaseOn, func(*testing.T) {
			db.exec("INSERT INTO flowwatch.policy SELECT * FROM flowwatch.policy ORDER BY revision DESC LIMIT 1")
		}, nil},
		"no policy row": {phaseOff, func(*testing.T) { db.exec("TRUNCATE TABLE flowwatch.policy") }, nil},
		"fetched phase is off, but the policy is on": {phaseOff, func(t *testing.T) {
			p := keep
			r := o.prepared()
			p.Enabled, p.Revision, p.SinceMilli, p.Changed = true, r.Revision, r.SinceMilli, r.SinceMilli
			must(0, db.client("test_policy").exec(ctx, policyRow, p.params()))
		}, nil},
		"fetched phase is on, but the policy is off": {phaseOn, func(*testing.T) {
			db.exec("INSERT INTO flowwatch.policy SELECT * REPLACE (revision + 1 AS revision, false AS enabled) FROM flowwatch.policy ORDER BY revision DESC LIMIT 1")
		}, nil},
		"phase on, the revision is not the one of the prepared record": {phaseOn, func(*testing.T) {
			db.exec("INSERT INTO flowwatch.policy SELECT * REPLACE (revision + 1 AS revision) FROM flowwatch.policy ORDER BY revision DESC LIMIT 1")
		}, nil},
		"phase on, the start is not the one of the prepared record": {phaseOn, func(t *testing.T) {
			p := o.policy()
			db.exec("TRUNCATE TABLE flowwatch.policy")
			p.SinceMilli++
			must(0, db.client("test_policy").exec(ctx, policyRow, p.params()))
		}, nil},
		"clock difference to the database too large": {phaseOn, func(*testing.T) { m.now = func() time.Time { return time.Now().Add(time.Minute) } }, nil},
		"29.9 s since just before the fetch":         {phaseOn, func(*testing.T) { once(oldest, func() { o.clock.pass(29900*time.Millisecond, false) }) }, nil},
		"exactly 30 s since just before the fetch": {phaseOff, func(t *testing.T) {
			once(oldest, func() { o.clock.pass(30*time.Second, true) })
			ask := m.prove
			m.prove = func(ctx context.Context, question string, v ...string) ([]string, error) {
				if question == askProve {
					t.Error("it sent a proof")
				}
				return ask(ctx, question, v...)
			}
		}, nil},
		"phase on, in time for its own challenge, but 30 s since the issue of the first consumed phase off": {"", nil, nil},
		"FAILING CONTROL: the right to empty a table is lost after phase off": {"", func(*testing.T) { db.exec("REVOKE TRUNCATE ON flowwatch.hours FROM flowwatch_maintenance") },
			func(*testing.T) { db.exec("GRANT TRUNCATE ON flowwatch.hours TO flowwatch_maintenance") }},
		"FAILING CONTROL: somebody else has removed the due rows": {phaseOn, func(*testing.T) {
			addDue(db)
			once(oldest, func() { db.exec("TRUNCATE TABLE flowwatch.events") })
		}, nil},
	}
	rights := 0
	for _, c := range f.Sweep {
		t.Run(c.Name, func(t *testing.T) {
			defer o.recover1(t)
			o.now = o.now.Add(time.Millisecond)
			s, known := cases[c.Name]
			phase := c.Phase
			if phase == "" {
				phase = s.phase
			}
			if phase == "" {
				phase = phaseOn
			}
			if c.Missing_right != nil {
				known = true
				rights++
				what := c.Missing_right[0] + " ON flowwatch." + c.Missing_right[1]
				s.do = func(*testing.T) { db.exec("REVOKE " + what + " FROM flowwatch_maintenance") }
				s.after = func(*testing.T) { db.exec("GRANT " + what + " TO flowwatch_maintenance") }
			}
			if !known {
				t.Fatal("no test")
			}
			o.stopAt(map[string]int{phaseOff: step4a, phaseOn: step5a}[phase])
			if phase == phaseOff && o.policy().rows == 0 {
				t.Fatal("there is no policy to bind")
			}
			fetches, probes, sent := 0, 0, map[string]int{}
			begin := func() {
				m = o.site.maintainer()
				ask := m.prove
				m.prove = func(ctx context.Context, question string, v ...string) ([]string, error) {
					if question == askFetch {
						fetches++
					}
					return ask(ctx, question, v...)
				}
				change(func(sql string, _ url.Values) string {
					if strings.Contains(sql, "TRUNCATE") || strings.Contains(sql, "DROP PARTITION") {
						if sent[sql]++; fetches == 0 {
							t.Errorf("sent before the fetch: %s", sql)
						}
					}
					if strings.Contains(sql, oldest) {
						probes++
					}
					return sql
				})
			}
			begin()
			again(phase)
			if s.do != nil {
				s.do(t)
			}
			var did bool
			var err error
			switch c.Name {
			case "the ordinary expiry before the fetch failed":
				if !m.between(ctx, 1500*time.Millisecond, false) || fetches != 0 {
					t.Errorf("%d fetches", fetches)
				}
				if o.consumed(id) {
					t.Error("proved")
				}
				if !m.between(ctx, 1500*time.Millisecond, true) || fetches == 0 || !o.consumed(id) {
					t.Errorf("after an ordinary run without an error: %d fetches", fetches)
				}
				return
			case "another maintain has the lock":
				folder := must(os.Open(string(o.record)))
				must(0, flock(folder, 2|4)) // LOCK_EX, LOCK_NB
				m.alone = o.record.single()
				did, err = answer()
				if did || err == nil || o.consumed(id) || fetches != 0 {
					t.Errorf("%t, %v", did, err)
				}
				// Nor does it touch the sessions of the other one.
				change(func(sql string, q url.Values) string {
					if q.Has("session_id") {
						t.Error("it asked for a session")
					}
					return sql
				})
				_, _ = answer()
				folder.Close()
				begin()
				m.alone = o.record.single()
				if did, err = answer(); !did || err != nil || !o.consumed(id) {
					t.Errorf("after that: %t, %v", did, err)
				}
				return
			case "the sweep began before the fetch":
				again(phase) // so the first one is over
				if did, err = answer(); !did || err != nil {
					t.Errorf("%t, %v", did, err)
				}
				first, n := id, len(sent)
				again(phase)
				if o.consumed(first) || o.consumed(id) {
					t.Error("a sweep from before counts")
				}
				if did, err = answer(); !did || err != nil || !o.consumed(id) || len(sent) != n {
					t.Errorf("its own sweep: %t, %v", did, err)
				}
				for sql, n := range sent {
					if n != 2 {
						t.Errorf("%d times: %s", n, sql)
					}
				}
				return
			case "phase on, in time for its own challenge, but 30 s since the issue of the first consumed phase off":
				o.clock.pass(20*time.Second, false)
				again(phase)
				once(oldest, func() { o.clock.pass(10*time.Second, false) })
			}
			did, err = answer()
			proved := o.consumed(id)
			if proved != c.Proves || proved && (!did || err != nil) {
				t.Errorf("proves %t: %t, %v", proved, did, err)
			}
			if c.Fetches != nil && (fetches > 0) != *c.Fetches || c.Probes_sent != nil && probes != *c.Probes_sent {
				t.Errorf("%d fetches, %d probes", fetches, probes)
			}
			if proved && c.Name != "FAILING CONTROL: somebody else has removed the due rows" && !strings.Contains(c.Name, "every due partition") {
				want := f.Sweep_statements.Off
				if phase == phaseOn {
					want = f.Sweep_statements.On
				}
				if len(sent) != len(want.Empties)+len(want.Drops_partition_0_of) {
					t.Errorf("sent %v", sent)
				}
				for _, table := range want.Empties {
					if sent["TRUNCATE TABLE flowwatch."+table] != 1 {
						t.Errorf("%s was not emptied once", table)
					}
				}
				for _, table := range want.Drops_partition_0_of {
					if sent["ALTER TABLE flowwatch."+table+" "+oldest] != 1 {
						t.Errorf("no probe on %s", table)
					}
				}
			}
			if c.Control != nil { // without the probes
				again(phase)
				m = o.site.maintainer()
				change(func(sql string, _ url.Values) string {
					if strings.Contains(sql, oldest) {
						return "SELECT 1"
					}
					return sql
				})
				if did, err := answer(); !did || err != nil || !o.consumed(id) {
					t.Errorf("without %s: %t, %v", c.Control.Without, did, err)
				}
			}
			if s.after != nil {
				s.after(t)
			}
		})
	}
	if rights != 25 || rights+len(cases) != len(f.Sweep) {
		t.Errorf("%d cases about rights, and %d others", rights, len(cases))
	}
}

// lossy performs a statement, and then loses its reply.
type lossy struct {
	next http.RoundTripper
	when func(sql string) bool
}

func (l lossy) RoundTrip(r *http.Request) (*http.Response, error) {
	b, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	r = r.Clone(r.Context())
	r.Body = io.NopCloser(bytes.NewReader(b))
	res, err := l.next.RoundTrip(r)
	if err == nil && l.when(string(b)) {
		res.Body.Close()
		return nil, errors.New("TEST-ONLY")
	}
	return res, err
}

// Neither the service nor a proof keeps ordinary expiry, deletion or disable from their work.
func TestProofIndependence(t *testing.T) {
	db := startServer(t)
	db.setUp()
	var f struct {
		Independence []struct {
			Name                             string
			Expiry, Deletion, Disable_blocks bool
			Drain_confirmed, Opt_in          *bool
			Ends_within_s                    float64
		}
	}
	fixture(t, "proof-v1.json", &f)
	if len(f.Independence) != 8 {
		t.Fatal("cases are missing")
	}
	db.exec("SYSTEM STOP TTL MERGES")
	ctx := context.Background()
	hold := func(t *testing.T, o *optIn, name string, n int) {
		for range n {
			raw := must(net.Dial("tcp", o.addr))
			t.Cleanup(func() { raw.Close() })
			if name != "" {
				must(0, tls.Client(strict{raw}, must(clientTLS(o.lab.clients[name].get))).Handshake())
			}
		}
		time.Sleep(50 * time.Millisecond) // until the service has given them their places
	}
	before := map[string]func(t *testing.T, o *optIn){
		"the service is away": func(t *testing.T, o *optIn) { o.service.kill() },
		"all six places for unidentified connections are taken":                               func(t *testing.T, o *optIn) { hold(t, o, "", maxUnknown) },
		"maintain's place is taken":                                                           func(t *testing.T, o *optIn) { hold(t, o, "maintain", roleMaintain.places) },
		"enable's place is taken":                                                             func(t *testing.T, o *optIn) { hold(t, o, "enable", roleEnable.places) },
		"an hour comes due while a proof is under way":                                        nil,
		"disable while a proof is under way":                                                  nil,
		"an opt-in stays prepared for an hour, and maintain looks at the record every second": nil,
		"maintain is told to end while it looks or sweeps":                                    nil,
	}
	for _, c := range f.Independence {
		t.Run(c.Name, func(t *testing.T) {
			do, known := before[c.Name]
			if !known {
				t.Fatal("no test")
			}
			db.exec("TRUNCATE TABLE flowwatch.policy")
			o := newOptIn(t, db, func(s *grantService) { s.limit = time.Minute })
			o.stopAt(step5a)
			addDue(db)
			m := o.site.maintainer()
			id := must(o.issue(phaseOn, o.policy()))
			ordinary := func() {
				t.Helper()
				if _, err := m.run(ctx); err != nil || db.left() != "" {
					t.Errorf("expiry: %v, %s", err, db.left())
				}
			}
			disabled := func() {
				t.Helper()
				if db.left() == "" {
					addDue(db)
				}
				o.now = o.now.Add(time.Millisecond)
				out, err := o.disable(ctx, disableOptions{})
				if !out.Recorded || !out.Deleted || db.left() != "" || c.Drain_confirmed != nil && (err == nil) != *c.Drain_confirmed {
					t.Errorf("disable: %+v, %v", out, err)
				}
				o.service.see()
			}
			switch c.Name {
			case "an hour comes due while a proof is under way":
				ordinary()
				m.db = m.db.tapped(func(sql string, _ url.Values) string {
					if strings.Contains(sql, "flowwatch.daily DROP PARTITION ID '0'") {
						addDue(db)
					}
					return sql
				})
				if did, err := m.answer(ctx, &maintenanceResult{}); !did || err != nil || !o.consumed(id) {
					t.Errorf("%t, %v", did, err)
				}
				ordinary()
				disabled()
			case "disable while a proof is under way":
				done := false
				m.db = m.db.tapped(func(sql string, _ url.Values) string {
					if !done && strings.Contains(sql, "DROP PARTITION ID '0'") {
						done = true
						disabled()
					}
					return sql
				})
				if did, err := m.answer(ctx, &maintenanceResult{}); !did || err == nil || o.consumed(id) || !done {
					t.Errorf("%t, %v", did, err)
				}
				if o.permitted() {
					t.Error("permitted")
				}
			case "an opt-in stays prepared for an hour, and maintain looks at the record every second":
				// Nothing to answer: the ordinary run is not late.
				if _, err := o.asEnable(askConsume, id); err != nil {
					t.Error(err)
				}
				o.clock.pass(time.Hour, false)
				looks := 0
				ask := m.prove
				m.prove = func(ctx context.Context, question string, v ...string) ([]string, error) {
					looks++
					return ask(ctx, question, v...)
				}
				began := time.Now()
				if !m.between(ctx, 3500*time.Millisecond, true) || looks != 3 || time.Since(began) > 4500*time.Millisecond {
					t.Errorf("%d looks in %s", looks, time.Since(began))
				}
				ordinary()
				disabled()
			case "maintain is told to end while it looks or sweeps":
				for _, sql := range []string{"serverUUID()", "DROP PARTITION ID '0'"} {
					o.reset()
					must(o.issue(phaseOn, o.policy()))
					m = o.site.maintainer()
					var reached chan bool
					m.db, reached = m.db.stuck(sql)
					running, stop := context.WithCancel(ctx)
					ended := make(chan time.Time, 1)
					go func() { m.between(running, time.Minute, true); ended <- time.Now() }()
					<-reached
					told := time.Now()
					stop()
					if took := (<-ended).Sub(told); took > time.Duration(c.Ends_within_s)*time.Second {
						t.Errorf("%s: ended after %s", sql, took)
					}
				}
				disabled()
			default:
				do(t, o)
				ordinary()
				if did, _ := m.answer(ctx, &maintenanceResult{}); did && c.Name != "enable's place is taken" {
					t.Error("a proof")
				}
				if o.consumed(id) || o.permitted() {
					t.Error("an opt-in")
				}
				disabled()
				o.question = func(ask prover, ctx context.Context, name string, v []string) ([]string, error) {
					o.clock.pass(5*time.Second, false)
					return ask(ctx, name, v...)
				}
				if o.enable(ctx, keep) == nil || o.policy().Enabled {
					t.Error("another opt-in")
				}
			}
		})
	}
}

// The longest that a proof can delay an ordinary run: the database never answers a sweep. That
// ends after 30 s of the real clock, also if the one of the service stands still.
func TestProofStuckSweep(t *testing.T) {
	db := startServer(t)
	db.setUp()
	db.exec("SYSTEM STOP TTL MERGES")
	ctx, o := context.Background(), newOptIn(t, db)
	o.stopAt(step5a)
	addDue(db)
	id := must(o.issue(phaseOn, o.policy()))
	m := o.site.maintainer()
	m.db, _ = m.db.stuck("DROP PARTITION ID '0'")
	began := time.Now()
	did, err := m.answer(ctx, &maintenanceResult{})
	took := time.Since(began)
	if !did || err == nil || took > proofTime+time.Second || o.consumed(id) {
		t.Errorf("%t, %v after %s", did, err, took)
	}
	t.Logf("the sweep ended after %s", took.Round(time.Millisecond))
	m.db = db.client("test_maintenance")
	if _, err := m.run(ctx); err != nil || db.left() != "" {
		t.Errorf("the ordinary run after it: %v, %s", err, db.left())
	}
	o.recover1(t)
}

// The proofs themselves record no run of maintenance, so the writer still waits for the first
// full one, and for its minute after that.
func TestProofThenMaintenance(t *testing.T) {
	db := startServer(t)
	db.setUp()
	o := newOptIn(t, db)
	ctx := context.Background()
	// One deletion of a proof has no clear reply, and a later challenge succeeds.
	o.m = o.site.maintainer()
	n := 0
	c, h := *o.m.db, *o.m.db.http
	h.Transport, c.http = lossy{h.Transport, func(sql string) bool { n++; return n == 12 }}, &h
	o.m.db = &c
	o.now = time.Now().Add(-time.Second)
	o.question = func(ask prover, ctx context.Context, name string, v []string) ([]string, error) {
		out, err := ask(ctx, name, v...)
		if err == nil && out[0] == "5tuple-pending" {
			o.clock.pass(10*time.Second, false)
		}
		return out, err
	}
	if err := o.enable(ctx, keep); err != nil || o.asked[phaseOff] < 2 {
		t.Fatalf("%v, phase off %d times", err, o.asked[phaseOff])
	}
	w := must(newWriter(db.client("test_writer"), o.record, o.ask))
	w.quiet = quietStart
	mono := time.Duration(0)
	w.mono = func() time.Duration { return mono }
	takes := func() bool { return w.opens.Load() > 0 && mono >= time.Duration(w.opens.Load()) }
	waits := func() {
		t.Helper()
		db.expect("test_admin", "SELECT count() FROM flowwatch.maintenance", "0")
		if err := w.begin(ctx); !errors.Is(err, errNoRun) || takes() {
			t.Errorf("the writer does not wait: %v", err)
		}
	}
	waits()
	good := o.m.db
	o.m.settled = 0
	o.m.db = db.client("test_maintenance").tapped(func(sql string, q url.Values) string {
		if q.Get("close_session") == "1" {
			return "SELECT TEST_ONLY"
		}
		return sql
	})
	if _, err := o.m.run(ctx); err == nil {
		t.Error("a full run without asking for the old sessions")
	}
	waits()
	o.m.db = good
	if _, err := o.m.run(ctx); err != nil {
		t.Fatal(err)
	}
	db.expect("test_admin", "SELECT count() FROM flowwatch.maintenance", "1")
	if err := w.begin(ctx); err != nil || takes() {
		t.Errorf("right after the run: %v", err)
	}
	mono = quietStart - 1
	if takes() {
		t.Error("before its minute")
	}
	if mono = quietStart; !takes() {
		t.Error("it still waits after its minute")
	}
	o.off()
}

// How long both sweeps and the policy between them take, with the real clock. This only
// measures: the limits are those of the contract.
func TestProofTimes(t *testing.T) {
	db := startServer(t)
	db.setUp()
	ctx := context.Background()
	o := newOptIn(t, db)
	o.clock = nil
	o.service.mu.Lock()
	o.service.proof.clock = bootTime
	o.service.mu.Unlock()
	o.boot, o.pause = bootTime, 0
	o.site.m = o.site.maintainer()
	o.ask = func(ctx context.Context, question, id string) error {
		name := map[string]string{askPrepared: "enable", askActive: "enable", askDrained: "disable"}[question]
		return asking(roleNames[name], o.addr, o.lab.clients[name].get)(ctx, question, id)
	}
	var sweeps []time.Duration
	answer := o.site.m.prove
	var fetched time.Duration
	o.site.m.prove = func(ctx context.Context, question string, v ...string) ([]string, error) {
		if question == askFetch {
			fetched = bootTime()
		} else {
			sweeps = append(sweeps, bootTime()-fetched)
		}
		return answer(ctx, question, v...)
	}
	for _, load := range []int{0, 0, 0, 4, 4, 4} {
		busy, stop := context.WithCancel(ctx)
		var all sync.WaitGroup
		for range load {
			all.Go(func() {
				for busy.Err() == nil {
					_ = db.admin.exec(busy, "SELECT sum(cityHash64(number)) FROM numbers_mt(200000000) SETTINGS max_threads = 2", nil)
				}
			})
		}
		if load > 0 {
			time.Sleep(200 * time.Millisecond)
		}
		sweeps = nil
		var at [60]time.Duration
		o.at = func(step int) { at[step] = bootTime() }
		o.now = o.now.Add(time.Millisecond)
		err := o.enable(ctx, keep)
		end := bootTime()
		stop()
		all.Wait()
		if err != nil || len(sweeps) != 2 {
			t.Errorf("%v, %d sweeps", err, len(sweeps))
		} else {
			r := func(d time.Duration) time.Duration { return d.Round(time.Millisecond) }
			t.Logf("%d queries beside it: phase off %s, policy %s, phase on %s, first issue until the second proof at most %s of 30 s, all %s of 150 s",
				load, r(sweeps[0]), r(at[step5a]-at[5]), r(sweeps[1]), r(at[6]-at[step4a]), r(end-at[4]))
		}
		o.at = nil
		o.off()
	}
}

// Only a clear refusal before the statement starts lets enable send the policy again, and only
// the same one, within the same limits.
func TestProofPolicySends(t *testing.T) {
	db := startServer(t)
	db.setUp()
	o := newOptIn(t, db)
	ctx := context.Background()
	refusal := func(code string, body io.Reader) *http.Response {
		return &http.Response{StatusCode: 500, Header: http.Header{"X-Clickhouse-Exception-Code": {code}}, Body: io.NopCloser(body)}
	}
	// first refuses the first n with this code. Then do happens, and the next one goes through.
	first := func(n int, code string, do func()) func() {
		return func() {
			o.refuse = func(i int) *http.Response {
				if i > n {
					return nil
				}
				if i == n && do != nil {
					do()
				}
				return refusal(code, strings.NewReader("TEST-ONLY"))
			}
		}
	}
	at := func(seconds float64) func() { return func() { o.until(seconds) } }
	late := func(f func()) func() { // phase off is issued 125 s after step 4
		return func() {
			f()
			o.at = func(step int) {
				if step == step4a {
					o.until(125)
				}
			}
		}
	}
	for _, c := range []struct {
		name   string
		do     func()
		sends  int // 0: as often as it takes
		want   string
		policy bool
	}{
		{"at once", func() {}, 1, "active", true},
		{"the query ID is really taken for a while", func() {
			o.at = func(step int) {
				if step != 5 {
					return
				}
				go func() { _ = db.client("test_policy").as(policyID).exec(ctx, "SELECT sleep(0.4)", nil) }()
				waitFor(t, func() bool {
					return db.value("test_admin", "SELECT count() FROM system.processes WHERE query_id = '"+policyID+"'") == "1"
				})
			}
		}, 0, "active", true},
		{"216 twice, then success", first(2, "216", nil), 3, "active", true},
		{"373 twice, then success", first(2, "373", nil), 3, "active", true},
		{"always busy", first(1000, "216", nil), 0, "not confirmed", false},
		{"busy, and 1 ms is left of the 30 s", first(1, "216", at(29.999)), 2, "active", true},
		{"busy until exactly 30 s", first(1, "216", at(30)), 1, "not confirmed", false},
		{"busy, and 1 ms is left of the 150 s", late(first(1, "216", at(149.999))), 2, "active", true},
		{"busy until exactly 150 s", late(first(1, "216", at(150))), 1, "not confirmed", false},
		{"busy, and the clock cannot be read", first(1, "216", func() { o.clock.readable(false) }), 1, "not confirmed", false},
		{"busy, and then withdrawn in the live folder", first(1, "216", func() { must(0, o.live.mark(o.now.UnixMilli())) }), 1, "not confirmed", false},
		{"busy, and then withdrawn in the record", first(1, "373", func() { must(0, o.record.mark(o.now.UnixMilli())) }), 1, "not confirmed", false},
		{"another error", first(1, "241", nil), 1, "not confirmed", false},
		{"an error without a code", first(1, "", nil), 1, "not confirmed", false},
		{"busy, but the reply breaks off", func() {
			o.refuse = func(int) *http.Response { return refusal("216", iotest.ErrReader(io.ErrUnexpectedEOF)) }
		}, 1, "not confirmed", false},
		{"written, and the reply is lost", func() { o.lose = true }, 1, "not confirmed", true},
		{"no reply while it runs", func() {
			o.cut = true
			o.policyRow = func(sql string) string { return sql + " AND sleep(1) = 0" }
		}, 1, "not confirmed", true},
		{"busy, then written, and the reply is lost", func() { first(1, "216", nil)(); o.lose = true }, 2, "not confirmed", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			defer o.recover1(t)
			o.now = o.now.Add(time.Millisecond)
			c.do()
			began := time.Now()
			err := o.enable(ctx, keep)
			took := time.Since(began)
			o.clock.readable(true)
			n := len(o.sends)
			if howItEnded(err) != c.want || c.sends > 0 && n != c.sends || c.sends == 0 && (n < 2 || n > 25) || took > 10*time.Second {
				t.Errorf("sent %d times in %s: %v", n, took, err)
			}
			for _, s := range o.sends {
				if s != o.sends[0] || !strings.Contains(s, "query_id="+policyID) {
					t.Errorf("another statement: %s", s)
				}
			}
			on := 0
			if c.want == "active" {
				on = 1
			}
			if o.asked[phaseOff] != 1 || o.asked[phaseOn] != on {
				t.Errorf("phase off %d times, phase on %d times", o.asked[phaseOff], o.asked[phaseOn])
			}
			waitFor(t, func() bool {
				return db.value("test_admin", "SELECT count() FROM system.processes WHERE query_id = '"+policyID+"'") == "0"
			})
			if got := o.policy().Enabled; got != c.policy || o.permitted() != (c.want == "active") {
				t.Errorf("policy on is %t", got)
			}
			if len(o.sends) != n {
				t.Error("sent again later")
			}
		})
	}
}

// Expiry and withdrawal go on while the service cannot read its clock. Only an opt-in stops.
func TestProofUnreadableClock(t *testing.T) {
	db := startServer(t)
	db.setUp()
	db.exec("SYSTEM STOP TTL MERGES")
	o := newOptIn(t, db)
	ctx := context.Background()
	again := func() {
		o.recover1(t)
		o.now = o.now.Add(time.Millisecond)
	}
	// The service refuses step 4, so nothing is asked and nothing sent.
	o.boot = bootTime
	o.clock.readable(false)
	if err := o.enable(ctx, keep); howItEnded(err) != "not confirmed" || len(o.asked)+len(o.sends) != 0 {
		t.Errorf("the service without a clock: %v, %v", err, o.asked)
	}
	again()
	// The command alone has none: it has its yes, and stops.
	o.clock.readable(true)
	o.boot = func() time.Duration { return -1 }
	if err := o.enable(ctx, keep); howItEnded(err) != "not confirmed" || !errors.Is(err, errTooLate) || len(o.asked)+len(o.sends) != 0 {
		t.Errorf("enable without a clock: %v, %v", err, o.asked)
	}
	again()
	o.boot = o.clock.now

	o.stopAt(step5a)
	id := must(o.issue(phaseOn, o.policy()))
	addDue(db)
	o.clock.readable(false)
	m := o.site.maintainer()
	if did, _ := m.answer(ctx, &maintenanceResult{}); did {
		t.Error("a challenge was handed out")
	}
	if _, err := m.run(ctx); err != nil || db.left() != "" {
		t.Errorf("the ordinary expiry: %v, %s", err, db.left())
	}
	addDue(db)
	o.now = o.now.Add(time.Millisecond)
	if out, err := o.disable(ctx, disableOptions{}); err != nil || db.left() != "" {
		t.Errorf("disable: %+v, %v", out, err)
	}
	o.clock.readable(true)
	if o.consumed(id) {
		t.Error("the old challenge still works")
	}
	again()
	if err := o.enable(ctx, keep); err != nil {
		t.Errorf("with the clock back: %v", err)
	}
	o.off()
}
