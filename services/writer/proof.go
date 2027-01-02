package main

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

// An opt-in needs two proofs that maintain's expiry works: one before the policy is turned on,
// and one before the grant. The contract and its cases are in testdata/grant/PROOF.md and
// proof-v1.json. For disposable labs with synthetic data only.
//
// A proof says only what maintain reports. It never counts as a maintenance run, and nothing
// may call expiry or a deletion verified because of it.

const (
	proofTime   = 30 * time.Second  // for a challenge, and from phase off to the proof of phase on
	attemptTime = 150 * time.Second // for one opt-in, from step 4 to its end
	shortQuery  = 128               // bytes of a question
	longQuery   = 256               // of one of the four below
)

// The four questions have their own version, and more than one value.
const askIssue, askFetch, askProve, askConsume = "5tuple-issue", "5tuple-fetch", "5tuple-prove", "5tuple-consume"

const phaseOff, phaseOn = "off", "on"

var proofQuestions = map[string]struct {
	by     *role
	fields *regexp.Regexp // the whole question: its name, the attempt, and its values
	answer *regexp.Regexp // the same for the answer
}{
	askIssue:   {roleEnable, frame("issue", "(off|on)", anyHash, anyHash), frame("issued", anyHash)},
	askFetch:   {roleMaintain, frame("fetch", anyHash), frame("fetched", "(off|on)", anyHash)},
	askProve:   {roleMaintain, frame("prove", anyHash, anyHash), frame("proved", anyHash)},
	askConsume: {roleEnable, frame("consume", anyHash), frame("consumed|pending", anyHash)},
}

const anyHash = "([0-9a-f]{64})"

func frame(name string, fields ...string) *regexp.Regexp {
	return regexp.MustCompile(`^(5tuple-(?:` + name + `)) 2 ([0-9a-f]{32}) ` + strings.Join(fields, " ") + `\n$`)
}

// longest is how many bytes of a question from this role the service reads, given how it begins.
func (r *role) longest(begins []byte) int {
	for name, q := range proofQuestions {
		if q.by == r && strings.HasPrefix(string(begins), name+" 2 ") {
			return longQuery
		}
	}
	return shortQuery
}

// prover asks the grant service one of the four questions, and returns the values of its answer.
// errRefused is the service's clear no. After any other error, nobody knows what it did.
type prover func(ctx context.Context, question string, values ...string) ([]string, error)

func proving(r *role, addr string, files material) prover {
	return func(ctx context.Context, question string, values ...string) ([]string, error) {
		attempt := newAttempt()
		sent := strings.Join(append([]string{question, "2", attempt}, values...), " ") + "\n"
		q, ok := proofQuestions[question]
		if !ok || q.by != r || !q.fields.MatchString(sent) {
			return nil, errors.New("not a question of this role")
		}
		b, err := askOnce(ctx, addr, files, sent)
		if err != nil {
			return nil, err
		}
		if b == "" {
			return nil, errRefused
		}
		m := q.answer.FindStringSubmatch(b)
		about := question == askProve || question == askConsume // the challenge that was asked about
		if m == nil || m[2] != attempt || about && m[3] != values[0] {
			return nil, errNotGranted
		}
		return slices.Delete(m, 2, 3)[1:], nil
	}
}

var errRefused = fmt.Errorf("the grant service refused it: %w", errNotGranted)

// in says whether less than limit has passed on a clock that only goes forward. A clock that
// could not be read is negative, and then the answer is no.
func in(limit, from, now time.Duration) bool {
	return from >= 0 && now >= from && now-from < limit
}

func databaseHash(uuid string) string {
	return hashOf([]byte("5tuple-database 1 " + strings.ToLower(uuid) + "\n"))
}

// binding is what both sides must have read by themselves. prepared is the hash of the record.
func binding(uuid, prepared, phase string, p policy) string {
	what := fmt.Sprintf("off %d %d", p.Revision, p.rows)
	if phase == phaseOn {
		what = fmt.Sprintf("on %d %d %d %d %d", p.Revision, p.SinceMilli, p.RawHours, p.HourlyDays, p.DailyDays)
	}
	return hashOf([]byte("5tuple-binding 1 " + databaseHash(uuid) + " " + prepared + " " + what + "\n"))
}

func challengeHash(life string, serial uint64, phase, prepared, binding string) string {
	return hashOf(fmt.Appendf(nil, "5tuple-challenge 1 %s %d %s %s %s\n", life, serial, phase, prepared, binding))
}

// dbSelf is what the database says about itself.
type dbSelf struct {
	UUID string `json:"uuid"`
	At   int64  `json:"at"` // Unix milliseconds
}

var anyUUID = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)

func askServer(ctx context.Context, db *client) (dbSelf, error) {
	rows, err := query[dbSelf](ctx, db, "SELECT toString(serverUUID()) AS uuid, toUnixTimestamp64Milli(now64(3, 'UTC')) AS at", nil)
	if err != nil {
		return dbSelf{}, err
	}
	if len(rows) != 1 || !anyUUID.MatchString(strings.ToLower(rows[0].UUID)) {
		return dbSelf{}, errors.New("unexpected reply from ClickHouse")
	}
	return rows[0], nil
}

// rest waits, unless ctx ends first.
func rest(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

// reading is where a step of enable began: on its own clock first, then on the database's.
type reading struct {
	clock time.Duration
	at    int64 // Unix milliseconds
}

var (
	errTooLate = errors.New("the opt-in took too long")
	errNoProof = errors.New("maintain has not proved in time that expiry works")
)

// proven has maintain prove one phase, and returns where the step began that counts. It begins
// again after a refusal, without a reply and when a challenge is too old, until over says that
// there is no time left. look returns the policy that the binding is calculated from.
//
// If a reply to consume is lost, the challenge may have been consumed, and then the service's
// own 30 s are running. So the first such beginning goes on to count, however often this begins
// again. One that the service clearly refused consumed nothing, and does not count.
func (c command) proven(ctx context.Context, db *client, phase, prepared string, over func(reading) error, look func() (policy, error)) (reading, error) {
	var first *reading
	for try := 0; ; try++ {
		if try > 0 {
			if err := rest(ctx, c.every()); err != nil {
				return reading{}, err
			}
		}
		now := reading{clock: c.boot()}
		counts := func() reading {
			if first != nil {
				return *first
			}
			return now
		}
		if err := over(counts()); err != nil {
			return reading{}, errors.Join(errNoProof, err)
		}
		s, err := askServer(ctx, db)
		if err != nil {
			return reading{}, err
		}
		now.at = s.At
		p, err := look()
		if err != nil {
			return reading{}, err
		}
		if err := over(counts()); err != nil {
			return reading{}, errors.Join(errNoProof, err)
		}
		issued, err := c.prove(ctx, askIssue, phase, prepared, binding(s.UUID, prepared, phase, p))
		if err != nil {
			continue
		}
		for in(proofTime, now.clock, c.boot()) {
			if err := rest(ctx, c.every()); err != nil {
				return reading{}, err
			}
			said, err := c.prove(ctx, askConsume, issued[1])
			if errors.Is(err, errRefused) {
				break
			}
			if err != nil {
				if phase == phaseOff && first == nil {
					kept := now
					first = &kept
				}
				break
			}
			if said[0] == "5tuple-consumed" {
				return counts(), nil
			}
		}
	}
}

func (c command) every() time.Duration {
	if c.pause > 0 {
		return c.pause
	}
	return time.Second
}

// probed are the tables whose partition 0 a proof drops. It begins in 1970, so it is always due,
// and it must be empty: this tries the right to delete, and deletes nothing.
var probed = []string{"incoming", "events", "conflicts", "hourly", "daily"}

// answer looks whether the grant service wants a proof, and gives one only if everything is
// clear. Call it after an ordinary run without an error. It returns false if there was nothing to do.
func (m *maintainer) answer(ctx context.Context, r *maintenanceResult) (bool, error) {
	rec, err := m.record()
	if err != nil || rec.State != statePrepared || m.prove == nil {
		return false, nil
	}
	// The lock comes before everything that could disturb another maintainer, also its sessions.
	if err := m.alone(); err != nil {
		return false, err
	}
	if !m.quiet { // after a start, and after any deletion without a clear end
		p, err := loadPolicy(ctx, m.db)
		if err == nil {
			err = m.db.settle(ctx, p)
		}
		if err != nil {
			return false, err
		}
		m.quiet = true
	}
	prepared := hashOf(rec.line())
	began := m.boot()
	got, err := m.prove(ctx, askFetch, prepared)
	if err != nil {
		return false, nil // usually there is no challenge
	}
	// It must end in time by itself, also if the host's clock stands still meanwhile.
	sweep, cancel := context.WithTimeout(ctx, proofTime)
	defer cancel()
	b, err := m.sweep(sweep, rec, got[1], r)
	if err != nil {
		m.quiet = false
		return true, fmt.Errorf("no proof for the opt-in: %w", err)
	}
	if !in(proofTime, began, m.boot()) {
		return true, fmt.Errorf("no proof for the opt-in: %w", errTooLate)
	}
	if _, err := m.prove(ctx, askProve, got[2], b); err != nil {
		return true, fmt.Errorf("the proof for the opt-in was not accepted: %w", err)
	}
	return true, nil
}

// sight is what a proof is about, as maintain reads it.
type sight struct {
	uuid string
	p    policy
}

// sees reads everything anew, and fails unless it fits the phase and the prepared record.
func (m *maintainer) sees(ctx context.Context, rec record, phase string) (sight, error) {
	if now, err := m.record(); err != nil || now != rec {
		return sight{}, errChangedMeanwhile
	}
	s, err := askServer(ctx, m.db)
	if err != nil {
		return sight{}, err
	}
	p, err := loadPolicy(ctx, m.db)
	if err != nil {
		return sight{}, err
	}
	fits := p.rows > 0 && !p.tied && !p.Enabled
	if phase == phaseOn {
		fits = p.on() && p.Revision == rec.Revision && p.SinceMilli == rec.SinceMilli
	}
	if !fits {
		return sight{}, errors.New("the policy does not fit the opt-in")
	}
	return sight{s.UUID, p}, nil
}

// sweep deletes and returns the binding, or fails. Nobody tells it what the binding should be.
func (m *maintainer) sweep(ctx context.Context, rec record, phase string, r *maintenanceResult) (string, error) {
	before, err := m.sees(ctx, rec, phase)
	if err != nil {
		return "", err
	}
	now := m.now()
	if err := m.clocksAgree(ctx, now); err != nil {
		return "", err
	}
	// Before every statement: whatever is sent now must not arrive in another state.
	same := func() error {
		p, err := loadPolicy(ctx, m.db)
		if err != nil {
			return err
		}
		if now, err := m.record(); err != nil || now != rec || p.Revision != before.p.Revision || p.rows != before.p.rows {
			return errChangedMeanwhile
		}
		return nil
	}
	db := m.db.as(maintainID)
	if phase == phaseOff {
		if err := m.oldestIsFree(ctx); err != nil {
			return "", err
		}
		if err := purge(ctx, db, same); err != nil {
			return "", err
		}
	}
	if err := m.oldestIsFree(ctx); err != nil {
		return "", err
	}
	s, err := db.open(ctx, expiring, probed...)
	if err != nil {
		return "", err
	}
	for _, table := range probed {
		if err := whenFree(ctx, same, func() error { return s.exec(ctx, table, dropPartition(0), nil) }); err != nil {
			return "", err
		}
	}
	if phase == phaseOn {
		err = m.expire(ctx, before.p, now, true, r)
	} else if left, e := storedRows(ctx, m.db); e != nil {
		err = e
	} else if left > 0 {
		err = errors.New("activity data is still stored after deleting it")
	}
	if err != nil {
		return "", err
	}
	after, err := m.sees(ctx, rec, phase)
	if err != nil {
		return "", err
	}
	prepared := hashOf(rec.line())
	b := binding(after.uuid, prepared, phase, after.p)
	if after.p.rows != before.p.rows || b != binding(before.uuid, prepared, phase, before.p) {
		return "", errChangedMeanwhile
	}
	return b, nil
}

// oldestIsFree fails if partition 0 of a probed table has rows. Ordinary expiry deletes those.
func (m *maintainer) oldestIsFree(ctx context.Context) error {
	for _, table := range probed {
		parts, err := m.partitions(ctx, table)
		if err != nil {
			return err
		}
		for _, e := range parts {
			if e.Start == 0 && e.Rows > 0 {
				return errors.New("there are rows from 1970, so nothing may be tried on them")
			}
		}
	}
	return nil
}
