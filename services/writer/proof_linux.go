package main

import (
	"syscall"
	"time"
	"unsafe"
)

// bootTime goes on while the host sleeps. It is negative if it cannot be read.
func bootTime() time.Duration {
	const clockBoottime = 7
	var ts syscall.Timespec
	if _, _, e := syscall.Syscall(syscall.SYS_CLOCK_GETTIME, clockBoottime, uintptr(unsafe.Pointer(&ts)), 0); e != 0 {
		return -1
	}
	return time.Duration(ts.Nano())
}

type stage int

const (
	issued stage = iota
	fetched
	proved
	consumed
	over
)

type challenge struct {
	id, phase, binding string
	issued             time.Duration
	stage              stage
}

// proofState is the proof's part of the one attempt that a witness follows. Nothing of it is
// stored, and a new service knows nothing of it. Every name of a rule in
// testdata/grant/proof-v1.json is one condition here or in witness.look. All times come from
// clock, and every look reads it after both folders.
type proofState struct {
	clock  func() time.Duration
	life   string // of this service
	serial uint64

	now time.Duration // of the last look
	// Of this attempt.
	began   *time.Duration // when step 4 was first answered with yes
	both    bool           // both folders were prepared
	granted bool           // the live folder has held the grant, and it was permitted
	current *challenge     // the newest one
	offDone bool           // that, or the one before phase on, is a consumed phase off
	onAsked bool
	anchor  *time.Duration // the issue of the first phase off that was consumed
	permit  *challenge     // the consumed one that permits the grant
}

// begin forgets everything about an earlier attempt.
func (x *proofState) begin() {
	*x = proofState{clock: x.clock, life: x.life, serial: x.serial, now: x.now}
}

// end takes challenge and permission away.
func (x *proofState) end() { x.current, x.permit = nil, nil }

func (x *proofState) inAttempt() bool { return x.began != nil && in(attemptTime, *x.began, x.now) }

// afterOff says that the 30 s from the first consumed phase off are not over.
func (x *proofState) afterOff() bool { return x.anchor == nil || in(proofTime, *x.anchor, x.now) }

func (x *proofState) fresh(c *challenge) bool { return in(proofTime, c.issued, x.now) && x.inAttempt() }

// permits says whether the grant may become active at this moment.
func (x *proofState) permits() bool {
	return x.permit != nil && x.permit.phase == phaseOn && x.fresh(x.permit)
}

// moves closes the attempt unless its folders go the one permitted way: both prepared, then the
// live folder with the grant, then the record too. A folder that could not be read is the zero
// record. It decides before the state can become enabled.
func (w *witness) moves(rec, live record) {
	x := &w.proof
	is := func(r record, state string) bool { return r.State == state && r.generation() == w.generation }
	switch {
	case is(rec, statePrepared) && is(live, statePrepared) && !x.granted:
		x.both = true
	case !x.both && !is(rec, stateEnabled) && !is(live, stateEnabled):
		// The opt-in is still writing them.
	case is(live, stateEnabled) && (is(rec, statePrepared) || is(rec, stateEnabled)) && x.permits():
		x.granted = true
	default:
		w.state = closed
	}
}

func (w *witness) follows(prepared string) bool {
	return w.state == statePrepared && w.agreed.State == statePrepared && prepared == w.preparation
}

// issue returns a new challenge, or "". Then nothing has changed.
func (w *witness) issue(phase, prepared, binding string) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.look()
	x := &w.proof
	switch {
	case !w.follows(prepared), !x.inAttempt(), !x.afterOff():
		return ""
	case phase == phaseOn && !x.offDone, phase == phaseOff && x.onAsked:
		return ""
	}
	if phase == phaseOff {
		x.offDone = false
	}
	x.onAsked = x.onAsked || phase == phaseOn
	x.permit = nil
	x.serial++
	x.current = &challenge{id: challengeHash(x.life, x.serial, phase, prepared, binding), phase: phase, binding: binding, issued: x.now}
	return x.current.id
}

// challenge returns the newest challenge if it can still be used. Call it after a look.
func (w *witness) challenge() *challenge {
	c := w.proof.current
	if !w.follows(w.preparation) || c == nil || c.stage == over || !w.proof.fresh(c) {
		return nil
	}
	return c
}

// fetch hands the challenge out once.
func (w *witness) fetch(prepared string) (phase, id string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.look()
	c := w.challenge()
	if c == nil || !w.follows(prepared) || c.stage != issued {
		return "", ""
	}
	c.stage = fetched
	return c.phase, c.id
}

// prove accepts one proof. A wrong or late one ends the challenge. The same one again is refused
// and changes nothing.
func (w *witness) prove(id, binding string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.look()
	x, c := &w.proof, w.challenge()
	if c == nil || c.id != id || c.stage != fetched {
		return false
	}
	if c.binding != binding {
		c.stage = over
		return false
	}
	// This process may have been held up since the look. So the clock again, last of all.
	x.now = x.clock()
	if !x.fresh(c) {
		return false
	}
	if c.phase == phaseOn && !x.afterOff() {
		c.stage = over
		return false
	}
	c.stage = proved
	return true
}

// consume uses a proved challenge up, and returns "consumed", "pending" or "".
func (w *witness) consume(id string) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.look()
	x, c := &w.proof, w.challenge()
	switch {
	case c == nil || c.id != id || c.stage == consumed:
		return ""
	case c.stage != proved:
		return "pending"
	}
	c.stage, x.permit = consumed, c
	if c.phase == phaseOff {
		x.offDone = true
		if x.anchor == nil {
			x.anchor = &c.issued
		}
	}
	return "consumed"
}

// reply decides one of the four questions, and returns the whole answer, or "" for a refusal.
func (w *witness) reply(r *role, sent []byte) string {
	for question, q := range proofQuestions {
		m := q.fields.FindStringSubmatch(string(sent))
		if m == nil || q.by != r {
			continue
		}
		name, tail := "", ""
		switch question {
		case askIssue:
			name, tail = "issued", w.issue(m[3], m[4], m[5])
		case askFetch:
			phase, id := w.fetch(m[3])
			if id != "" {
				name, tail = "fetched", phase+" "+id
			}
		case askProve:
			if w.prove(m[3], m[4]) {
				name, tail = "proved", m[3]
			}
		case askConsume:
			name = w.consume(m[3])
			if name != "" {
				tail = m[3]
			}
		}
		if tail == "" {
			return ""
		}
		return "5tuple-" + name + " 2 " + m[2] + " " + tail + "\n"
	}
	return ""
}
