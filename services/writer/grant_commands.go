package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

type connector func() (*client, error)

// command is what enable and disable need. They are the only programs that change the
// record and the live folder.
type command struct {
	record  records
	live    records // empty for disable-durable
	connect connector
	ask     authority
	prove   prover // only enable needs this and boot
	clock   func() time.Time
	boot    func() time.Duration // goes on while the host sleeps
	// at is a test barrier: it is called before each step of enable.
	at func(step int)
	// pause is how long enable waits before it asks again. 0 means one second.
	pause time.Duration
	// wait is how long the drain may take, in all. 0 means drainLimit.
	wait time.Duration
}

// drainLimit is how long disable waits, in all, until no API answer holds detail any more.
const drainLimit = time.Minute

// The steps between 4 and 5, and between 5 and 6, in which maintain proves that expiry works.
const step4a, step5a = 40, 50

// databaseLimit is the same for everything that it does in the database.
const databaseLimit = 5 * time.Minute

func (c command) ready() error {
	if err := c.record.check(); err != nil {
		return err
	}
	if !filepath.IsAbs(string(c.live)) {
		return errors.New(liveEnv + " must be the absolute path of the live folder")
	}
	a, err := os.Stat(string(c.record))
	if err != nil {
		return err
	}
	b, err := os.Stat(string(c.live))
	if err != nil {
		return err
	}
	if os.SameFile(a, b) {
		return errors.New("the record and the live folder must be two folders")
	}
	return nil
}

var (
	errNotConfirmed = errors.New("the opt-in is not confirmed: run disable")
	errMaybeActive  = errors.New("DETAIL MAY BE ACTIVE: run disable now")
)

// enable starts on a store that is proven to be off and empty, and refuses everything else.
// The record comes last, so nothing is permitted before every other step is confirmed. It
// holds no lock while it waits for the database or the service, and after any failure only
// disable leads back.
func (c command) enable(ctx context.Context, p policy) error {
	step := func(n int) {
		if c.at != nil {
			c.at(n)
		}
	}
	step(1)
	if err := errors.Join(p.check(), c.ready()); err != nil {
		return err
	}
	now := c.clock()
	before, err := c.record.read()
	switch {
	case err != nil:
		return fmt.Errorf("the detail record does not prove that storage is off: run disable first: %w", err)
	case before.State == stateEnabled:
		return errors.New("storage is on. To change the limits, run disable first. It deletes everything")
	case before.State != stateOff:
		return errors.New("a change or withdrawal is not finished: run disable first")
	case !c.live.empty():
		return errors.New("the live folder is not empty: run disable first")
	case now.UnixMilli() < before.WithdrawnAt:
		return errors.New("the clock is behind the last withdrawal")
	}
	db, err := c.connect()
	if err != nil {
		return err
	}
	seen, err := loadPolicy(ctx, db)
	if err != nil {
		return err
	}
	p.Enabled, p.SinceMilli, p.Changed = true, now.UnixMilli(), now.UnixMilli()
	if p.Revision, err = optInRevision(seen, now); err != nil {
		return err
	}
	if len(seen.enabled) >= maxOptIns {
		return errors.New("the database has had as many opt-ins as it may: make a new lab")
	}
	if !seen.closed(before) {
		return errors.New("the detail record is older than the last opt-in in the database: run disable first")
	}
	if now.UnixMilli() < seen.Changed {
		return errors.New("the clock is behind the last change of the policy")
	}
	if rows, err := storedRows(ctx, db); err != nil {
		return err
	} else if rows > 0 {
		return errors.New("activity data is stored although storage is off: run disable first")
	}
	// A service may hold it for a moment, for an answer that it refuses.
	short, stop := context.WithTimeout(ctx, lockLimit)
	defer stop()
	lock, err := c.alone(short)
	if err != nil {
		return err
	}
	lock.Close()

	step(2)
	prepared, err := c.record.change(func(old record, token string) (record, error) {
		if old != before || !c.live.empty() {
			return record{}, errChangedMeanwhile
		}
		r := record{Version: 1, State: stateEnabled, Revision: p.Revision, SinceMilli: p.SinceMilli, Token: token}
		r.Generation, r.State = r.generation(), statePrepared
		return r, nil
	})
	if errors.Is(err, errChangedMeanwhile) && prepared == (record{}) {
		return err // nothing was written
	} else if err != nil {
		return errors.Join(errNotConfirmed, err)
	}
	step(3)
	err = c.locked(prepared, record{}, func() error {
		f, err := os.OpenFile(filepath.Join(string(c.live), admission), os.O_CREATE|os.O_RDONLY, 0o644)
		if err != nil {
			return err
		}
		return errors.Join(f.Close(), c.live.publish(prepared))
	})
	if err != nil {
		return errors.Join(errNotConfirmed, err)
	}
	step(4)
	id := hashOf(prepared.line())
	if err := c.ask(ctx, askPrepared, id); err != nil {
		return errors.Join(errNotConfirmed, err)
	}
	// The service's 150 s have begun before this yes, so they never end after these.
	began := c.boot()
	inTime := func(since reading) error {
		if now := c.boot(); !in(attemptTime, began, now) || !in(proofTime, since.clock, now) {
			return errTooLate
		}
		return nil
	}
	if err := db.settle(ctx, seen); err != nil {
		return errors.Join(errNotConfirmed, err)
	}
	still := func() error { return c.holds(prepared, prepared) }
	step(step4a)
	off, err := c.proven(ctx, db, phaseOff, id, inTime, func() (policy, error) {
		now, err := loadPolicy(ctx, db)
		if err == nil && (now.Enabled || now.tied || now.Revision != seen.Revision || now.rows != seen.rows) {
			err = errChangedMeanwhile
		}
		return now, errors.Join(err, still())
	})
	if err != nil {
		return errors.Join(errNotConfirmed, err)
	}
	// From here on never back: phase off is never asked for again. The database gets the policy
	// at most once. It is sent again only after a clear refusal as busy (216 or 373), because then
	// nothing has started. That is the same statement with the same times, for at most a second,
	// and only after another look at the records and the clock. After any other reply, or none,
	// it is never sent again.
	step(5)
	err = turnOn(ctx, db, seen, p, off.at, func() error { return errors.Join(still(), inTime(off)) })
	if err = errors.Join(err, inTime(off)); err != nil {
		return errors.Join(errNotConfirmed, err)
	}
	// The binding of phase on comes only from a row that was read here. It is never calculated
	// in advance: a row that comes late would otherwise still get its proof.
	step(step5a)
	on, err := c.proven(ctx, db, phaseOn, id, func(reading) error { return inTime(off) }, func() (policy, error) {
		now, err := loadPolicy(ctx, db)
		if err == nil && (!now.on() || !now.same(p)) {
			err = errOtherPolicy
		}
		return now, errors.Join(err, still())
	})
	if err != nil {
		return errors.Join(errNotConfirmed, err)
	}
	step(6)
	grant, written := prepared.grant(), false
	err = c.locked(prepared, prepared, func() error {
		if err := inTime(on); err != nil {
			return err
		}
		written = true
		if err := c.live.publish(grant); err != nil {
			return err
		}
		step(7)
		// The database is asked only briefly, because disable may be waiting for this lock.
		short, stop := context.WithTimeout(ctx, lockLimit/2)
		defer stop()
		if err := confirmPolicy(short, db, p); err != nil {
			return err
		}
		if err := c.holds(prepared, grant); err != nil {
			return err
		}
		if err := inTime(on); err != nil {
			return err
		}
		if err := c.record.publish(grant); err != nil {
			return err
		}
		return c.holds(grant, grant)
	})
	if err != nil && !written {
		return errors.Join(errNotConfirmed, err)
	} else if err != nil {
		return errors.Join(errMaybeActive, err)
	}
	step(8)
	// A late answer does not say that there is no grant, and nobody asks again.
	err = c.ask(ctx, askActive, grant.generation())
	if !in(attemptTime, began, c.boot()) {
		err = errors.Join(err, errTooLate)
	}
	if err != nil {
		return errors.Join(errMaybeActive, err)
	}
	return nil
}

// holds checks that the two folders hold exactly these records, and no marker. The zero
// record means an empty folder.
func (c command) holds(rec, live record) error {
	r, err := c.record.read()
	if err != nil || r != rec {
		return errChangedMeanwhile
	}
	if live == (record{}) {
		if !c.live.empty() {
			return errChangedMeanwhile
		}
		return nil
	}
	if l, err := c.live.read(); err != nil || l != live {
		return errChangedMeanwhile
	}
	return nil
}

// locked does something while no other command can change the record.
func (c command) locked(rec, live record, do func() error) error {
	unlock, err := c.record.lock()
	if err != nil {
		return err
	}
	defer unlock()
	c.record.clear()
	c.live.clear()
	if err := c.holds(rec, live); err != nil {
		return err
	}
	return do()
}

// withdrawal is what disable reports, also if it fails. It holds no activity. Only if all
// of the first three are true does disable succeed, and only then does the record say off.
type withdrawal struct {
	Recorded bool `json:"request_recorded"` // it would survive a restart
	Fenced   bool `json:"access_fenced"`    // no API answer holds detail, and no new one can begin
	Purged   bool `json:"purge_verified"`   // the database is off and empty, and nothing can arrive late

	RequestedAt string `json:"requested_at"`
	DeleteBy    string `json:"delete_by"` // 24 hours later. The limits of the policy may end earlier
	// BlockedBy is what keeps new readers out: "detail record" also after a restart, "live
	// folder" only until then, "database" only as long as this database stays.
	BlockedBy string `json:"blocked_by"`
	Deleted   bool   `json:"deletion_confirmed"` // the same as Purged
	Deadline  string `json:"deadline"`           // DeleteBy is open, met, missed or unproven
}

const blockedByNothing = "NOTHING"

type disableOptions struct {
	asked time.Time // when the withdrawal was really asked for, if that was before now
	// fresh says that a test harness has just made every folder and the database itself.
	// There is no other proof that no grant ever existed.
	fresh bool
}

// disable blocks every new use first, without keys, the database or the service. Then it
// waits until nobody holds detail any more, and deletes. An earlier time of withdrawal
// that is already known always counts.
func (c command) disable(ctx context.Context, o disableOptions) (withdrawal, error) {
	now := c.clock()
	durable := c.live == ""
	if o.asked.IsZero() {
		o.asked = now
	}
	at := min(o.asked.UnixMilli(), now.UnixMilli())
	before, unreadable := c.record.read()
	_, statErr := os.Lstat(filepath.Join(string(c.record), recordName))
	missing := unreadable != nil && errors.Is(statErr, os.ErrNotExist)
	if unreadable == nil && before.State == stateWithdrawn {
		at = min(at, before.WithdrawnAt)
	}
	out := withdrawal{BlockedBy: "detail record", Deadline: "open"}

	// An earlier disable may have reached only the live folder. If that does not show the
	// grant or its withdrawal any more, such a request may be lost.
	lost := unreadable != nil || before.State != stateOff
	if !durable {
		if marked, err := c.live.markers(); err == nil && len(marked) > 0 {
			at = min(at, marked[0].WithdrawnAt)
		}
		if l, err := c.live.read(); err == nil {
			lost = lost && (unreadable != nil || l.generation() == "" || l.generation() != before.generation())
		}
	}

	// The live folder first. This needs no lock, and the service sees it at once.
	liveErr, liveUsed := errors.New("there is no live folder"), true
	if !durable {
		liveErr = c.live.check()
		if liveErr == nil {
			liveUsed = c.live.used()
			if l, err := c.live.read(); err != nil || l.State != stateWithdrawn || l.WithdrawnAt > at {
				liveErr = c.live.mark(at)
			}
		}
	}

	// Under the lock, this is decided once: whether anything was ever allowed since the
	// last complete withdrawal, and if so, which grant.
	generation, floor := "", uint64(0)
	wasOff, untouched := false, false
	name := func(old record) string {
		g := old.generation()
		if !durable && g != "" {
			if l, err := c.live.read(); err == nil && l.generation() != "" && l.generation() != g {
				return "" // two grants: no single question covers them
			}
		}
		return g
	}
	r, blocked := c.record.change(func(old record, token string) (record, error) {
		if old.State == stateWithdrawn {
			at = min(at, old.WithdrawnAt)
		}
		floor = old.Revision
		if !durable && !liveUsed {
			liveUsed = c.live.used()
		}
		if old.State == stateOff && (!liveUsed || liveErr != nil) {
			wasOff, old.Token = true, token // it stays off, and an opt-in that has begun stops
			return old, nil
		}
		untouched = missing && old == (record{}) && !liveUsed
		generation = name(old)
		return record{Version: 1, State: stateWithdrawn, WithdrawnAt: at, Token: token, Generation: generation}, nil
	})
	out.Recorded = blocked == nil
	if blocked != nil {
		blocked = fmt.Errorf("the withdrawal could not be written to the detail record: %w", blocked)
		wasOff, untouched = false, false
		// Whoever holds the lock may be stuck, so do not wait for it again.
		old, err := c.record.read()
		if err == nil {
			generation, floor = name(old), max(floor, old.Revision)
		}
		if err == nil && old.State == stateWithdrawn && old.WithdrawnAt <= at {
			out.Recorded = true
		} else if err == nil && old.State == stateOff {
			// Nothing to take away. A marker would only hide that it was off, and an opt-in
			// that is writing right now finds the one in the live folder.
		} else if err := c.record.mark(at); err == nil {
			out.Recorded = true
		} else {
			blocked = errors.Join(blocked, err)
			if err := c.record.remove(); err != nil {
				blocked, out.BlockedBy = errors.Join(blocked, err), "live folder"
				if liveErr != nil {
					out.BlockedBy = blockedByNothing
				}
			}
		}
	}
	out.RequestedAt = time.UnixMilli(at).UTC().Format(time.RFC3339Nano)
	due := time.UnixMilli(at).Add(withdrawalLimit)
	out.DeleteBy = due.UTC().Format(time.RFC3339Nano)

	// Both can take long, and neither may wait for the other.
	limit := c.wait
	if limit == 0 {
		limit = drainLimit
	}
	never := wasOff || untouched && o.fresh // as far as the folders say
	var drained *os.File
	drainErr := errors.New("nobody can confirm that detail is no longer in use: the grant that was withdrawn is unknown")
	waited := make(chan struct{})
	outer, end := context.WithTimeout(ctx, limit)
	defer end()
	go func() {
		defer close(waited)
		switch {
		case durable:
			drainErr = errors.New("this command cannot confirm that detail is no longer in use: run disable")
		case liveErr != nil:
			drainErr = fmt.Errorf("the live folder could not be closed: %w", liveErr)
		case never:
			drained, drainErr = c.alone(outer)
		case generation != "":
			drained, drainErr = c.drain(outer, generation)
		}
	}()

	ctx, cancel := context.WithTimeout(ctx, databaseLimit)
	defer cancel()
	db, err := c.connect()
	var found uint64
	var p policy
	counting, unproven, proven := c.clock(), false, false
	if err == nil {
		if p, err = loadPolicy(ctx, db); err == nil {
			found, err = storedRows(ctx, db)
			unproven = lost && (p.Enabled || found > 0)
		}
		learned := err
		stays, _ := c.record.read() // not withdrawn only if it could not be written
		look := func() error {
			if s, err := c.record.read(); err == nil && s.State != stateWithdrawn && s.State != stateOff && (blocked == nil || s != stays) {
				return errChangedMeanwhile // a later opt-in has begun
			}
			return nil
		}
		err = errors.Join(err, withdraw(ctx, db, floor, now, look))
		// Nothing was allowed since the last off, or ever in a new lab. Only the database
		// can say so.
		switch {
		case learned != nil:
		case untouched && o.fresh:
			proven = p.rows == 0 && found == 0
		case wasOff && p.closed(r):
			proven = true
		case wasOff && liveErr == nil:
			// The database contradicts the record, which must not stay off.
			r, blocked = c.record.change(func(old record, token string) (record, error) {
				return record{Version: 1, State: stateWithdrawn, WithdrawnAt: min(at, now.UnixMilli()), Token: token}, nil
			})
			out.Recorded = blocked == nil
		}
	}
	<-waited
	if never && !proven {
		drainErr = errors.Join(drainErr, errors.New("nobody can confirm that detail is no longer in use: the database does not prove that the last grant was drained"))
	}
	if drained != nil {
		defer drained.Close() // until off is written, so that no service can begin anew before
	}
	out.Fenced = drainErr == nil
	out.Purged, out.Deleted = err == nil, err == nil

	// From here on, only the time after the deletion counts. It may have taken long.
	late := c.clock().After(due)
	switch {
	case err != nil && late:
		out.Deadline = "missed"
	case err != nil:
	case counting.After(due) && found > 0: // it was still there when it was too late
		out.Deadline = "missed"
	case late || unproven: // it may have been deleted in time, here or by maintenance, or not
		out.Deadline = "unproven"
	default:
		out.Deadline = "met"
	}
	if out.BlockedBy == blockedByNothing && out.Purged {
		out.BlockedBy = "database"
	}
	if err != nil {
		err = fmt.Errorf("deletion is not confirmed, so run disable again: %w", err)
	}
	if out.BlockedBy == blockedByNothing || out.BlockedBy == "database" {
		err = errors.Join(errors.New("DETAIL IS NOT BLOCKED. Stop the grant service, the API and the writer, and do not start them with detail until disable has succeeded"), err)
	}
	if blocked != nil {
		blocked = fmt.Errorf("repair the folder of the detail record and run disable again: %w", blocked)
	}
	if err := errors.Join(err, blocked, drainErr); err != nil {
		return out, err
	}
	return out, c.finish(r, p.opened)
}

// used says whether the live folder holds more than empty markers, which disable leaves if
// there is nothing to take away. If that is unknown, it counts as used.
func (d records) used() bool {
	files, err := os.ReadDir(string(d))
	if err != nil {
		return true
	}
	for _, f := range files {
		if f.Name() == admission {
			continue
		}
		info, err := f.Info()
		if err != nil || !markerName.MatchString(f.Name()) || info.Size() > 0 || !info.Mode().IsRegular() {
			return true
		}
	}
	return false
}

// finish empties the live folder and then writes off, in this order: a service begins anew
// only once it sees both. opened is when the last opt-in in the database began. Every off must
// be newer, so that it can be told from an older one.
func (c command) finish(r record, opened int64) error {
	unlock, err := c.record.lock()
	if err != nil {
		return err
	}
	defer unlock()
	c.record.clear()
	if now, err := c.record.read(); err != nil || now != r {
		return errChangedMeanwhile
	}
	files, err := os.ReadDir(string(c.live))
	if err != nil {
		return err
	}
	for _, f := range files {
		if name := f.Name(); name == recordName || markerName.MatchString(name) || temporaryName.MatchString(name) {
			err = errors.Join(err, os.Remove(filepath.Join(string(c.live), name)))
		}
	}
	if err = errors.Join(err, c.live.sync()); err != nil {
		return err
	}
	if !c.live.empty() {
		return errors.New("there is something in the live folder that does not belong there")
	}
	if r.State == stateOff {
		return nil
	}
	off := record{Version: 1, State: stateOff, WithdrawnAt: max(r.WithdrawnAt, opened+1), Token: rand.Text()}
	return c.record.publish(off)
}
