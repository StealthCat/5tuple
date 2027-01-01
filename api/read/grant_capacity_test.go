package read

import (
	"context"
	"github.com/StealthCat/FlowWatch/api/auth"
	"net/http"
	"net/http/httptest"
	"runtime"
	"sync/atomic"
	"testing"
	"time"
)

type heldWriter struct {
	http.ResponseWriter
	entered chan struct{}
	release chan struct{}
}

func (w heldWriter) Write(b []byte) (int, error) {
	w.entered <- struct{}{}
	<-w.release
	return w.ResponseWriter.Write(b)
}

type probeKey struct{}

func TestGrantCapacity(t *testing.T) {
	var active, peak, connections atomic.Int32
	count := func() func() {
		p := active.Add(1)
		if p > peak.Load() {
			for v := peak.Load(); v < p && !peak.CompareAndSwap(v, p); v = peak.Load() {
			}
		}
		return func() { active.Add(-1) }
	}
	c := fixture(t, func(w http.ResponseWriter, r *http.Request) {})
	if c.client.Transport.(*http.Transport).MaxConnsPerHost != 4 {
		t.Fatal("changed DB cap")
	}
	probe := make(chan struct{}, 8)
	unlock := make(chan struct{})
	c.grant = fakeGrant(func(ctx context.Context) (uint64, error) {
		connections.Add(1)
		select {
		case <-unlock:
			return 1, nil
		default:
		}
		if gate, ok := ctx.Value(probeKey{}).(*atomic.Bool); ok && gate.CompareAndSwap(false, true) {
			defer count()()
			probe <- struct{}{}
			select {
			case <-unlock:
			case <-ctx.Done():
				return 0, ctx.Err()
			}
		}
		return 1, nil
	})
	base := c.grant
	var held atomic.Int32
	c.grant = func(ctx context.Context) (*grantHold, error) {
		h, e := base(ctx)
		if e != nil {
			return nil, e
		}
		held.Add(1)
		h.end = func(ok bool) error {
			held.Add(-1)
			if !ok {
				t.Error("uncertain completion")
			}
			return nil
		}
		return h, nil
	}
	l := setup(t, c)
	l.add(0, 71)
	s := &service{Config: l.config, pages: newSnapshots(), historySlot: make(chan struct{}, 1), summaryPool: bounded(4, 1), detailPool: bounded(6, 3)}
	s.probes = make(chan struct{}, 3)
	entered := make(chan struct{}, 10)
	release := make(chan struct{})
	defer func() {
		select {
		case <-unlock:
		default:
			close(unlock)
		}
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	await := func(ch chan struct{}) {
		t.Helper()
		select {
		case <-ch:
		case <-time.After(time.Second):
			t.Fatal("barrier timeout")
		}
	}
	wait := func(match func() bool) {
		t.Helper()
		end := time.Now().Add(time.Second)
		for !match() {
			if time.Now().After(end) {
				t.Fatal("admission timeout")
			}
			runtime.Gosched()
		}
	}
	run := func(id string, held bool) chan int {
		out := make(chan int, 1)
		op := l.api[id]
		var b any = l.body()
		cookie := l.admin
		if id == "getStatus" {
			b = nil
		}
		if id == "queryWindows" {
			cookie = l.viewer
		}
		r := req(cookie, op.Method, op.Path, b)
		if id == "getStatus" || id == "queryFlows" {
			r = r.WithContext(context.WithValue(r.Context(), probeKey{}, new(atomic.Bool)))
		}
		go func() {
			w := httptest.NewRecorder()
			s.Auth.Protect(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if held {
					w = heldWriter{w, entered, release}
				}
				perm := auth.ReadSummary
				if id == "queryFlows" {
					perm = auth.ReadDetail
				}
				s.serve(w, r, op, perm)
			})).ServeHTTP(w, r)
			out <- w.Code
		}()
		return out
	}
	check := func(ch chan int, want int) {
		t.Helper()
		select {
		case got := <-ch:
			if got != want {
				t.Fatalf("got %d want %d", got, want)
			}
		case <-time.After(time.Second):
			t.Fatal("response timed out")
		}
	}
	var flows, stats []chan int
	for i := 0; i < 3; i++ {
		flows = append(flows, run("queryFlows", true))
		await(probe)
	}
	before := connections.Load()
	for i := 0; i < 3; i++ {
		flows = append(flows, run("queryFlows", true))
	}
	wait(func() bool { return len(s.detailPool.admission) == 6 })
	check(run("queryFlows", false), 429)
	if before != connections.Load() || len(s.detailPool.slots) != 3 {
		t.Fatal("waiting detail contacted grant")
	}
	check(run("queryWindows", false), 200)
	n := 3
	for i := 0; i < n; i++ {
		stats = append(stats, run("getStatus", true))
		await(probe)
		if len(s.historySlot) != 0 || (len(s.summaryPool.admission) != 0 || len(s.summaryPool.slots) != 0) {
			t.Fatal("resources retained")
		}
	}
	t.Logf("detail admitted/active %d/%d; simultaneous verifier calls=%d; summary admission/active=%d/%d; history=%d", len(s.detailPool.admission), len(s.detailPool.slots), peak.Load(), len(s.summaryPool.admission), len(s.summaryPool.slots), len(s.historySlot))
	if int(peak.Load()) != n+3 {
		t.Fatal("missing peak")
	}
	check(run("getStatus", false), 200)
	for i := 0; i < 10; i++ {
		check(run("queryWindows", false), 200)
	}
	close(unlock)
	for i := 0; i < 6; i++ {
		await(entered)
	}
	if held.Load() != 6 || len(s.probes) != 3 || len(s.detailPool.slots) != 3 {
		t.Fatal("lost holds")
	}
	for i := 0; i < 10; i++ {
		check(run("queryWindows", false), 200)
	}
	t.Log("10/10 windows during probes, 10/10 with 6 blocked writes")
	close(release)
	for _, o := range flows {
		check(o, 200)
	}
	for _, o := range stats {
		check(o, 200)
	}
	if held.Load() != 0 || len(s.detailPool.admission)+len(s.detailPool.slots)+len(s.probes)+len(s.summaryPool.admission)+len(s.summaryPool.slots)+len(s.historySlot) != 0 {
		t.Fatal("slots left")
	}
}
