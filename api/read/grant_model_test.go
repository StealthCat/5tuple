package read

import (
	"testing"
	"testing/synctest"
	"time"
)

// Independent contract oracle for 50a882e. The API never implements
// administration, service admission or the durable withdrawal latch.
type serviceModel struct {
	places    chan struct{}
	held      int
	uncertain bool
}

func (s *serviceModel) admit() bool {
	select {
	case s.places <- struct{}{}:
		return true
	default:
		return false
	}
}
func (s *serviceModel) finish(witness bool) {
	if !witness {
		s.uncertain = true
	}
	s.held--
	<-s.places
}
func (s *serviceModel) clear() bool { return !s.uncertain && s.held == 0 }
func TestGrantSaturatedCompletion(t *testing.T) {
	for loss := -1; loss < 6; loss++ {
		synctest.Test(t, func(t *testing.T) {
			p := peers(t)
			s := serviceModel{places: make(chan struct{}, 16)}
			var holds [6]*grantHold
			var observed [6]chan bool
			for i := range holds {
				if !s.admit() {
					t.Fatal("API refused")
				}
				peer := p
				if loss == i {
					peer.fault = "lost done"
				}
				check, done := peer.connect(t)
				h, e := check(t.Context())
				must(t, e)
				s.held++
				holds[i], observed[i] = h, done
			}
			// Four identified non-API roles and six pending handshakes.
			for range 4 + 6 {
				if !s.admit() {
					t.Fatal("early refusal")
				}
			}
			if s.admit() || s.clear() {
				t.Fatal("admitted arrival 17 or drained while busy")
			}
			synctest.Wait()
			for i, h := range holds {
				e := h.finish(true)
				witnessed := <-observed[i]
				if witnessed != (i != loss) || (e == nil) != witnessed {
					t.Fatal("wrong completion")
				}
				s.finish(witnessed)
			}
			if len(s.places) != 10 || s.clear() != (loss < 0) {
				t.Fatal("lost answer cleared lock")
			}
		})
	}
}
func TestGrantDrainBudgetModel(t *testing.T) {
	// A single virtual 60 s across lock wait and witness. Never issue
	// a drain request using the API identity.
	for _, tc := range []struct {
		wait, reply time.Duration
		want        bool
	}{
		{0, 100 * time.Millisecond, true},
		{59 * time.Second, 500 * time.Millisecond, true},
		{59500 * time.Millisecond, 900 * time.Millisecond, false},
		{61 * time.Second, 0, false},
	} {
		if (tc.wait+tc.reply < 60*time.Second) != tc.want {
			t.Fatal("wrong drain decision")
		}
	}
}

func TestGrantResetOnBControl(t *testing.T) {
	// Pinned service-v2 loss trace. Mutate only the latch at prepare B.
	// The readiness gate stays closed in both branches.
	for _, reset := range []bool{false, true} {
		s := serviceModel{places: make(chan struct{}, 16)}
		if !s.admit() {
			t.Fatal("first decision")
		}
		s.held++
		s.finish(false)
		firstWrong := -1
		for _, step := range []struct {
			index int
			event string
		}{
			{11, "lock"}, {13, "off"}, {14, "prepared B"}, {16, "ready"}, {19, "serving"}, {20, "allow"}, {22, "withdrawn B"}, {23, "lock"}, {24, "drained"},
		} {
			ready := false
			switch step.event {
			case "prepared B":
				if reset {
					s.uncertain = false
				}
			case "lock":
				ready = s.clear()
			case "ready", "serving", "allow", "drained":
				// A new generation has no independent exclusion proof.
				ready = false
			}
			if ready && firstWrong < 0 {
				firstWrong = step.index
			}
		}
		if reset && firstWrong != 23 || !reset && firstWrong != -1 {
			t.Fatal("loss latch control", reset, firstWrong)
		}
	}
}
