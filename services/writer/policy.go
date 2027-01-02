package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// policy is the stored retention decision. The zero value means off.
type policy struct {
	Enabled    bool   `json:"enabled"`
	SinceMilli int64  `json:"since"`
	RawHours   int    `json:"raw_hours"`
	HourlyDays int    `json:"hourly_days"`
	DailyDays  int    `json:"daily_days"`
	Revision   uint64 `json:"revision"`
	Changed    int64  `json:"changed"` // Unix milliseconds

	Counted int `json:"counted"` // rows in the table, by the database

	history []policy // every policy since storage was last off, this one last
	opened  int64    // when the last opt-in of all began, in Unix milliseconds
	enabled []uint64 // the revision of every opt-in, the newest last
	rows    int      // in the table, also older ones
	tied    bool     // another row has the same revision, so nobody can tell which one counts
}

type tier int

const (
	events tier = iota
	hourly
	daily
)

func (p policy) limit(t tier) time.Duration {
	switch t {
	case events:
		return time.Duration(p.RawHours) * time.Hour
	case hourly:
		return time.Duration(p.HourlyDays) * day
	}
	return time.Duration(p.DailyDays+1) * day // counted from the end of the day
}

// deadline is when an hour (events) or day (totals) expires. Each limit applies to
// everything that started before the limit was replaced, and the shortest one wins.
// The view flowwatch.cutoffs is the same rule.
func (p policy) deadline(t tier, start time.Time) time.Time {
	at := start.Add(p.limit(t))
	for i := 0; i+1 < len(p.history); i++ {
		replaced := time.UnixMilli(p.history[i+1].Changed).Truncate(time.Second)
		if d := start.Add(p.history[i].limit(t)); !start.After(replaced) && d.Before(at) {
			at = d
		}
	}
	return at
}

func (p policy) since() time.Time { return time.UnixMilli(p.SinceMilli).UTC() }

// The privacy policy's ceilings. The database enforces them as well.
func (p policy) check() error {
	if p.RawHours < 2 || p.RawHours > 24 {
		return errors.New("raw retention must be 2 to 24 hours")
	}
	if p.HourlyDays < 3 || p.HourlyDays > 30 || p.DailyDays < 3 || p.DailyDays > 30 {
		// A day's hours must outlive the last event that can still arrive for it.
		return errors.New("hourly and daily retention must be 3 to 30 days")
	}
	return nil
}

// loadPolicy returns the newest policy. One that is tied may not be used, whatever it says.
// If one of the tied rows is off, the result is off.
func loadPolicy(ctx context.Context, db *client) (policy, error) {
	rows, err := query[policy](ctx, db, `SELECT revision, enabled, toUnixTimestamp64Milli(enabled_since) AS since,
		toUnixTimestamp64Milli(changed_at) AS changed, raw_hours, hourly_days, daily_days,
		count() OVER () AS counted FROM flowwatch.policy ORDER BY revision, enabled DESC`, nil)
	if err != nil {
		return policy{}, err
	}
	for _, r := range rows {
		if r.Counted != len(rows) {
			return policy{}, errors.New("the database did not return the whole policy")
		}
	}
	return newest(rows), nil
}

// newest needs the rows in the order of loadPolicy.
func newest(rows []policy) policy {
	if len(rows) == 0 {
		return policy{}
	}
	p := rows[len(rows)-1]
	for _, r := range rows {
		p.history = append(p.history, r)
		if r.Enabled {
			p.opened, p.enabled = max(p.opened, r.SinceMilli), append(p.enabled, r.Revision)
		} else {
			p.history = nil
		}
	}
	p.rows, p.tied = len(rows), len(rows) > 1 && rows[len(rows)-2].Revision == p.Revision
	return p
}

// optIns returns the revision of every opt-in in the database, and 0 for the time before.
func (p policy) optIns() []uint64 { return append([]uint64{0}, p.enabled...) }

// closed says that this off is newer than every opt-in in the database. Nobody can have
// used detail since then. An older one, such as from a copy, says nothing about the last grant.
func (p policy) closed(off record) bool {
	return off.State == stateOff && !p.Enabled && !p.tied && p.opened < off.WithdrawnAt
}

// on says whether the policy permits storage.
func (p policy) on() bool { return p.Enabled && !p.tied && p.check() == nil }

// unchanged is true only while the newest policy is exactly this one, without a second row
// of its revision, and on. Every insert contains it, so one that was held back stores
// nothing after a withdrawal, also if storage is on again. bind sets its parameters.
const unchanged = `(SELECT countIf(revision = {revision:UInt64}) = 1
	AND countIf(revision = {revision:UInt64} AND enabled AND toUnixTimestamp64Milli(enabled_since) = {since:Int64}
		AND raw_hours = {raw:UInt8} AND hourly_days = {hourly:UInt8} AND daily_days = {daily:UInt8}) = 1
	AND countIf(revision > {revision:UInt64}) = 0 FROM flowwatch.policy)`

func (p policy) bind(ps params) params {
	ps["revision"], ps["since"], ps["raw"], ps["hourly"], ps["daily"] = p.Revision, p.SinceMilli, p.RawHours, p.HourlyDays, p.DailyDays
	return ps
}

// same compares everything that a grant was given for, not only the revision.
func (p policy) same(o policy) bool {
	return p.Revision == o.Revision && p.SinceMilli == o.SinceMilli && p.RawHours == o.RawHours && p.HourlyDays == o.HourlyDays && p.DailyDays == o.DailyDays
}

// Each kind of statement has one fixed query ID. The database runs only one at a time with
// the same ID, so a withdrawal can find out whether one is still running.
const insertID, maintainID, policyID = "5tuple-insert", "5tuple-maintain", "5tuple-policy"

// extra adds fixed values to every request of a client.
type extra struct {
	next   http.RoundTripper
	values url.Values
}

func (e extra) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	q := r.URL.Query()
	for name, v := range e.values {
		q[name] = v
	}
	r.URL.RawQuery = q.Encode()
	return e.next.RoundTrip(r)
}

func (c *client) with(name, value string) *client {
	same, h := *c, *c.http
	h.Transport = extra{h.Transport, url.Values{name: {value}}}
	same.http = &h
	return &same
}

func (c *client) as(id string) *client { return c.with("query_id", id) }

// Only an INSERT can contain a condition. Any other change runs in a database session, so that
// a new opt-in can find out whether one from before may still arrive. Its name comes from the
// newest opt-in, so it can be asked for: see settle. Two programs can use the same name, so
// each also sets parameters that only it knows, and its statement gets its table only from
// there. If somebody closes the session and another program opens the name again, the
// statement fails.
//
// Open the session first, then check that the change is still right, then send it.
type session struct {
	db  *client
	key string
}

// promptness is how long an unused session stays. That only cleans up, and proves nothing:
// a request that has been accepted holds its session without any limit.
const promptness = 5 * time.Second

// Expiry and every purge use names of their own, so that an old promotion cannot block them.
const promoting, expiring = "5tuple-", "5tuple-expiry-"

func sessionName(kind string, optIn uint64) string { return kind + strconv.FormatUint(optIn, 10) }

func (c *client) open(ctx context.Context, kind string, tables ...string) (s session, err error) {
	s.key = "k" + strings.ToLower(rand.Text())
	set := make([]string, len(tables))
	for i, table := range tables {
		set[i] = fmt.Sprintf("param_%s_%s = '%s'", s.key, table, table)
	}
	err = whenFree(ctx, always, func() error {
		p, err := loadPolicy(ctx, c)
		if err != nil {
			return err
		}
		s.db = c.with("session_id", sessionName(kind, slices.Max(p.optIns()))).with("session_timeout", fmt.Sprint(int(promptness/time.Second)))
		return s.db.exec(ctx, "SET "+strings.Join(set, ", "), nil)
	})
	return s, err
}

// exec sends a change of one of the session's tables, which takes the place of %s.
func (s session) exec(ctx context.Context, table, sql string, p params) error {
	return s.db.with("session_check", "1").exec(ctx, fmt.Sprintf(sql, "flowwatch.{"+s.key+"_"+table+":Identifier}"), p)
}

// maxOptIns limits how many names settle asks for, and settleLimit how long that may take.
// The policy table never shrinks, so after that many opt-ins there is no other.
const maxOptIns, settleLimit = 100, 5 * time.Second

// settle proves that no change from a session of one of these opt-ins can arrive any more. It
// asks only for sessions of its own account. Call it once nobody opens one of them any more,
// or finds it right to use it.
func (c *client) settle(ctx context.Context, p policy) error {
	if len(p.enabled) > maxOptIns {
		return errTooMany
	}
	ctx, cancel := context.WithTimeout(ctx, settleLimit)
	defer cancel()
	for _, n := range p.optIns() {
		for _, kind := range []string{promoting, expiring} {
			if err := c.gone(ctx, sessionName(kind, n)); err != nil {
				return fmt.Errorf("a deletion from before may still arrive, so nothing new is stored: %w", err)
			}
		}
	}
	return nil
}

var errTooMany = fmt.Errorf("the database has more than %d opt-ins, which is too many to check", maxOptIns)

// gone closes a session, and returns without an error only after the database has said that
// there is none.
func (c *client) gone(ctx context.Context, name string) error {
	old := c.with("session_id", name).with("session_check", "1").with("close_session", "1")
	for range 2 {
		out, err := old.do(ctx, "SELECT 1", nil, nil)
		if e := (*dbError)(nil); errors.As(err, &e) && e.code == "372" {
			return nil
		}
		if err != nil {
			return err
		}
		if string(out) != "1\n" {
			return errors.New("unexpected reply from ClickHouse")
		}
	}
	return errors.New("the database does not close the session")
}

// busy says that another statement with the same query ID or in the same session is running.
// This one has not even started.
func busy(err error) bool {
	var e *dbError
	return errors.As(err, &e) && (e.code == "216" || e.code == "373")
}

// busyLimit is how long a statement may wait for that, in all.
const busyLimit = time.Second

// whenFree sends a statement, and again while another one is in its way. Before every try,
// look must find that it is still right to send it.
func whenFree(ctx context.Context, look, send func() error) error {
	for began := time.Now(); ; {
		if err := look(); err != nil {
			return err
		}
		err := send()
		if !busy(err) || time.Since(began) > busyLimit-50*time.Millisecond {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func nanoseconds(t time.Time) (uint64, bool) {
	ok := t.After(time.Unix(0, 0)) && !t.After(time.Unix(0, math.MaxInt64))
	if !ok {
		return 0, false
	}
	return uint64(t.UnixNano()), true
}

// optInRevision returns a revision that leaves a higher one for the withdrawal.
func optInRevision(current policy, now time.Time) (uint64, error) {
	clock, ok := nanoseconds(now)
	switch {
	case current.rows == 0 || current.tied || current.Enabled:
		return 0, errors.New("the database does not prove that storage is off: run disable first")
	case !ok:
		return 0, errors.New("the clock is wrong")
	case current.Revision >= maxRevision:
		return 0, errors.New("the policy has no revision left for another opt-in")
	}
	return max(clock, current.Revision+1), nil
}

// withdrawalRevision returns the highest of all sensible choices. It is not higher than
// what is there only if nothing higher exists. Then the row still takes the permission
// away, because a tie counts as off, but nobody can confirm that it is the newest.
func withdrawalRevision(current policy, prepared uint64, now time.Time) (revision uint64, higher bool) {
	next := func(r uint64) uint64 { return r + min(1, math.MaxUint64-r) }
	clock, _ := nanoseconds(now)
	revision = max(clock, next(current.Revision))
	if prepared > 0 {
		revision = max(revision, next(prepared))
	}
	return revision, current.rows == 0 || revision > current.Revision
}

const policyRow = `INSERT INTO flowwatch.policy SELECT {new:UInt64}, {enabled:Bool}, fromUnixTimestamp64Milli({since:Int64}, 'UTC'),
	fromUnixTimestamp64Milli({changed:Int64}, 'UTC'), {raw:UInt8}, {hourly:UInt8}, {daily:UInt8}`

func (p policy) params() params {
	return params{"new": p.Revision, "enabled": p.Enabled, "since": p.SinceMilli, "changed": p.Changed, "raw": p.RawHours, "hourly": p.HourlyDays, "daily": p.DailyDays}
}

// turnOn writes a new policy, but only if the table is still as seen. So an opt-in that was
// held back cannot undo a withdrawal. Nor can it write anything unless it starts within 30 s
// from that time of the database: the proof that came before would be too old. The database
// takes the time when the statement starts, so a slow one can still write its row later.
// It reads the policy back before it returns.
func turnOn(ctx context.Context, db *client, seen, p policy, from int64, look func() error) error {
	ps := p.params()
	ps["rows"], ps["seen"], ps["from"], ps["until"] = seen.rows, seen.Revision, from, from+proofTime.Milliseconds()
	err := whenFree(ctx, look, func() error {
		return db.as(policyID).exec(ctx, policyRow+` WHERE (SELECT count() = {rows:UInt64} AND max(revision) = {seen:UInt64} FROM flowwatch.policy)
			AND toUnixTimestamp64Milli(now64(3, 'UTC')) >= {from:Int64} AND toUnixTimestamp64Milli(now64(3, 'UTC')) < {until:Int64}`, ps)
	})
	if err != nil {
		return err
	}
	return confirmPolicy(ctx, db, p)
}

// confirmPolicy reads the policy back and compares all of it.
func confirmPolicy(ctx context.Context, db *client, p policy) error {
	saved, err := loadPolicy(ctx, db)
	if err != nil {
		return err
	}
	if !saved.on() || !saved.same(p) {
		return errOtherPolicy
	}
	return nil
}

var errOtherPolicy = errors.New("the database has another policy than the one that was asked for")

var errRevision = errors.New("the policy has no higher revision left, so the withdrawal cannot be confirmed")

// turnOff adds a row that withdraws the policy. It always adds one.
func turnOff(ctx context.Context, db *client, prepared uint64, now time.Time) error {
	current, err := loadPolicy(ctx, db)
	if err != nil {
		return err
	}
	p := policy{SinceMilli: now.UnixMilli(), Changed: max(now.UnixMilli(), current.Changed)}
	var higher bool
	if p.Revision, higher = withdrawalRevision(current, prepared, now); !higher {
		err = errRevision // and write it anyway
	}
	return errors.Join(err, db.exec(ctx, policyRow, p.params()))
}

// withdraw turns storage off, deletes everything and proves both. Nothing that was sent
// before can arrive later: what has not started finds another policy, and what has started
// holds its query ID. Everything happens twice, because a move of rows that started in
// between can only move what was there before. look must find that the withdrawal still
// stands, or a command that was held back could delete what a later opt-in stored.
func withdraw(ctx context.Context, db *client, prepared uint64, now time.Time, look func() error) error {
	if err := look(); err != nil {
		return err
	}
	off := turnOff(ctx, db, prepared, now)
	if off != nil && !errors.Is(off, errRevision) {
		return off
	}
	quiet := func() error {
		if err := idle(ctx, db); err != nil {
			return err
		}
		// An opt-in could have been running until now.
		p, err := loadPolicy(ctx, db)
		if err != nil || !p.Enabled {
			return err
		}
		if err := look(); err != nil {
			return err
		}
		if err := turnOff(ctx, db, prepared, now); err != nil {
			return err
		}
		return errAgain
	}
	settled := func() error {
		for try := 0; ; try++ {
			if err := quiet(); !errors.Is(err, errAgain) || try == 5 {
				return err
			}
		}
	}
	for range 2 {
		if err := settled(); err != nil {
			return errors.Join(off, err)
		}
		if err := purge(ctx, db, look); err != nil {
			return errors.Join(off, err)
		}
	}
	if err := settled(); err != nil {
		return errors.Join(off, err)
	}
	p, err := loadPolicy(ctx, db)
	if err == nil && (p.Enabled || p.tied) && off == nil {
		err = errors.New("the newest policy is not clearly off")
	}
	left, countErr := storedRows(ctx, db)
	if countErr == nil && left > 0 {
		countErr = errors.New("activity data is still stored after deleting it")
	}
	return errors.Join(off, err, countErr)
}

var errAgain = errors.New("storage was enabled again meanwhile")

// idle waits until no statement with a fixed query ID is running.
func idle(ctx context.Context, db *client) error {
	for _, id := range []string{insertID, maintainID, policyID} {
		for {
			err := db.as(id).exec(ctx, "SELECT 1", nil)
			if err == nil {
				break
			} else if !busy(err) {
				return err
			}
			select {
			case <-ctx.Done():
				return errors.New("a statement from before is still running in the database")
			case <-time.After(20 * time.Millisecond):
			}
		}
	}
	return nil
}

// setGateway records whether an exporter is a verified gateway. Only those get
// hourly and daily totals; see the privacy section of the storage README.
func setGateway(ctx context.Context, db *client, id string, verified bool, now time.Time) error {
	if !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(id) || strings.Trim(id, "0") == "" {
		return errors.New("the exporter ID must be 32 lowercase hex digits and not zero")
	}
	type last struct {
		Revision uint64 `json:"revision"`
	}
	rows, err := query[last](ctx, db, "SELECT max(revision) AS revision FROM flowwatch.gateways", nil)
	if err != nil {
		return err
	}
	// Without rows, the newest revision is 0.
	if len(rows) != 1 {
		return errors.New("unexpected reply from ClickHouse")
	}
	revision, higher := withdrawalRevision(policy{rows: 1, Revision: rows[0].Revision}, 0, now)
	if !higher && verified {
		return errors.New("the list of gateways has no revision left")
	}
	// At the last revision, maintenance still takes this for a removal, but the views may not.
	err = db.exec(ctx, "INSERT INTO flowwatch.gateways SELECT {revision:UInt64}, {id:UUID}, {verified:Bool}",
		params{"revision": revision, "id": uuid(id), "verified": verified})
	if err == nil && !higher {
		err = errors.New("the list of gateways has no revision left, so the removal is not confirmed: run disable")
	}
	return err
}

// storedRows counts what the tables about traffic hold.
func storedRows(ctx context.Context, db *client) (uint64, error) {
	type total struct{ N uint64 }
	rows, err := query[total](ctx, db, "SELECT sum(rows) AS N FROM system.parts WHERE active AND database = 'flowwatch' AND has({tables:Array(String)}, table)",
		params{"tables": "['" + strings.Join(activityTables, "','") + "']"})
	if err != nil {
		return 0, err
	}
	if len(rows) != 1 {
		return 0, errors.New("unexpected reply from ClickHouse")
	}
	return rows[0].N, nil
}

// activityTables are all tables that describe traffic.
var activityTables = []string{"incoming", "checking", "events", "conflicts", "hourly", "daily", "hours"}

const emptyTable = "TRUNCATE TABLE %s"

// purge empties every table. Before each one, look must find that this is still right.
func purge(ctx context.Context, db *client, look func() error) error {
	s, err := db.open(ctx, expiring, activityTables...)
	if err != nil {
		return err
	}
	for _, table := range activityTables {
		err := whenFree(ctx, look, func() error { return s.exec(ctx, table, emptyTable, nil) })
		if err != nil {
			return err
		}
	}
	return nil
}
