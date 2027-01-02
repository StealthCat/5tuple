package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// maintainer enforces expiry and keeps the rollups current. Run exactly one.
//
// Expiry and deletion come first and need nothing but the policy. Everything that adds or
// moves rows is called promotion, and the grant service must permit each statement of it.
type maintainer struct {
	db  *client
	ask authority
	// prove answers the grant service during an opt-in: see answer. boot goes on while the host sleeps.
	prove prover
	boot  func() time.Duration
	quiet bool // no deletion from before can arrive any more, as far as this process can say
	// alone fails while another maintainer runs. Then this one only expires.
	alone func() error
	now   func() time.Time
	// record is asked on every run. Withdrawn data is deleted whatever the database's policy says.
	record func() (record, error)
	// built is the newest block of each events partition in the last rollup.
	// It starts empty, so a restart recalculates every hour that can still change.
	built    map[int64]uint64
	gateways string // the verified gateways of the last run
	since    int64  // when storage was last turned on, as of the last run
	// terms is the policy that this process found first after that, and least has the
	// shortest limits since then. Without an opt-in, limits must not change.
	terms, least policy
	settled      uint64 // the opt-in for which no deletion from before can arrive any more
	// clockSkew is the largest accepted difference from the database's clock.
	clockSkew time.Duration
	sliceRows uint64 // see admit
}

func newMaintainer(db *client, d records, ask authority) *maintainer {
	return &maintainer{db: db, ask: ask, record: d.read, alone: d.single(), now: time.Now, boot: bootTime, built: map[int64]uint64{}, clockSkew: 20 * time.Second, sliceRows: 500000}
}

type maintenanceResult struct {
	Purged         bool   `json:"purged"`
	Record         string `json:"detail_record,omitempty"`      // what keeps detail blocked
	Overdue        bool   `json:"withdrawal_overdue,omitempty"` // something was still stored after 24 hours
	Refused        bool   `json:"promotion_refused,omitempty"`  // the grant service did not permit it, or not to the end
	Admitted       uint64 `json:"events_admitted"`
	Repeated       uint64 `json:"events_repeated"`
	Conflicting    uint64 `json:"events_conflicting"`
	Expired        uint64 `json:"events_expired_before_check"`
	Undecidable    uint64 `json:"events_refused_as_possible_replay"` // of an expired event
	HoursBuilt     int    `json:"hours_built"`
	DaysBuilt      int    `json:"days_built"`
	Dropped        int    `json:"partitions_dropped"`
	RowsNotCounted uint64 `json:"rows_expired_before_rollup"`
	// Discarded are rows that were not due, but shared a table with some that were. This is
	// loss, unless an interrupted promotion had already copied them.
	Discarded uint64 `json:"rows_discarded_before_expiry"`
	// Uncertain are rows whose deletion failed without a clear answer. They may be gone, or
	// be counted again by a later try.
	Uncertain uint64 `json:"rows_with_uncertain_deletion"`
}

type partition struct {
	Start int64  `json:"start"` // Unix time, also the partition ID
	Block uint64 `json:"block"`
	Rows  uint64 `json:"rows"`
}

func (m *maintainer) partitions(ctx context.Context, table string) ([]partition, error) {
	return query[partition](ctx, m.db, `SELECT toInt64(partition_id) AS start, toUInt64(max(max_block_number)) AS block, sum(rows) AS rows
		FROM system.parts WHERE active AND database = 'flowwatch' AND table = {table:String} GROUP BY start ORDER BY start`, params{"table": table})
}

// insert adds rows. Before it is sent, look must agree.
func (m *maintainer) insert(ctx context.Context, look func() error, sql string, p params) (n uint64, err error) {
	err = whenFree(ctx, look, func() error {
		n, err = m.db.as(maintainID).insert(ctx, sql, p)
		return err
	})
	return n, err
}

// change runs anything else that changes a table, which takes the place of %s. See session.
func (m *maintainer) change(ctx context.Context, kind string, look func() error, table, sql string, p params) error {
	s, err := m.db.as(maintainID).open(ctx, kind, table)
	if err != nil {
		return err
	}
	return whenFree(ctx, look, func() error { return s.exec(ctx, table, sql, p) })
}

func always() error { return nil }

const replayKey = "exporter_id, session_id, observation_domain, export_at, sequence, set_index, record_index"

// admit moves what writers inserted to the events table: the first delivery of each
// replay key, and nothing that has expired or may repeat an expired event. If it is
// interrupted, "checking" keeps its rows and the next run finishes the work with the
// same result.
func (m *maintainer) admit(ctx context.Context, p policy, may func() error, r *maintenanceResult) error {
	incoming, err := m.partitions(ctx, "incoming")
	if err != nil {
		return err
	}
	for _, e := range incoming {
		// A partition cannot be a query parameter. This is an integer.
		if err := m.change(ctx, promoting, may, "incoming", fmt.Sprintf("ALTER TABLE %%s MOVE PARTITION ID '%d' TO TABLE flowwatch.checking", e.Start), nil); err != nil {
			return err
		}
	}
	checking, err := m.partitions(ctx, "checking")
	if err != nil || len(checking) == 0 {
		return err
	}

	now := m.now()
	// From here on an hour counts as gone, whether or not it is deleted yet.
	gone := func(start int64) bool {
		return !now.Before(p.deadline(events, time.Unix(start, 0).UTC()).Add(-sealMargin))
	}
	type hour struct{ Start, Until int64 }
	known, err := query[hour](ctx, m.db, `SELECT toInt64(toUnixTimestamp(hour)) AS Start, toInt64(toUnixTimestamp(max(exported_until))) AS Until
		FROM flowwatch.hours GROUP BY hour`, nil)
	if err != nil {
		return err
	}
	var until int64
	for _, h := range known {
		if gone(h.Start) {
			until = max(until, h.Until)
		}
	}
	var open []string
	for _, e := range checking {
		if !gone(e.Start) {
			open = append(open, fmt.Sprint(e.Start))
		}
	}

	const current = `(has({open:Array(UInt32)}, toUnixTimestamp(hour)) AND observed_at >= fromUnixTimestamp64Milli({since:Int64}, 'UTC')
		AND export_at >= toDateTime(fromUnixTimestamp64Milli({since:Int64}, 'UTC')))`
	const decidable = "export_at > toDateTime({until:UInt32}, 'UTC')"
	const limits = " SETTINGS max_threads = 2, max_memory_usage = 1000000000, max_bytes_before_external_sort = 300000000"
	ps := p.bind(params{"open": "[" + strings.Join(open, ",") + "]", "until": until})
	type counts struct{ Total, Expired, Undecidable uint64 }
	n, err := query[counts](ctx, m.db, "SELECT count() AS Total, countIf(NOT "+current+") AS Expired, countIf("+current+" AND NOT "+decidable+`) AS Undecidable
		FROM flowwatch.checking`, ps)
	if err != nil {
		return err
	}
	if len(n) != 1 {
		return errors.New("unexpected reply from ClickHouse")
	}
	const accept = " WHERE " + current + " AND " + decidable + " AND " + unchanged
	// The export times come first, so that they are known even if this stops here and
	// the database deletes the events by itself later.
	if _, err := m.insert(ctx, may, "INSERT INTO flowwatch.hours SELECT hour, max(export_at) FROM flowwatch.checking"+accept+" GROUP BY hour", ps); err != nil {
		return err
	}
	// Work in slices, so that a backlog cannot exceed the memory limit. All deliveries
	// of a replay key are in the same slice.
	var rows, admitted, conflicting uint64
	for _, e := range checking {
		rows += e.Rows
	}
	ps["slices"] = rows/m.sliceRows + 1
	const slice = "cityHash64(" + replayKey + ") % {slices:UInt64} = {slice:UInt64}"
	const stored = " FROM flowwatch.events WHERE (" + replayKey + ") IN (SELECT " + replayKey + " FROM flowwatch.checking WHERE " + slice + ")"
	for i := range rows/m.sliceRows + 1 {
		ps["slice"] = i
		n, err := m.insert(ctx, may, "INSERT INTO flowwatch.events SELECT * FROM flowwatch.checking"+accept+" AND "+slice+
			" AND ("+replayKey+") NOT IN (SELECT "+replayKey+stored+") ORDER BY "+replayKey+", ingest_order LIMIT 1 BY "+replayKey+limits, ps)
		if err != nil {
			return err
		}
		admitted += n
		n, err = m.insert(ctx, may, "INSERT INTO flowwatch.conflicts SELECT "+replayKey+`, c.content_hash, least(c.hour, e.hour), least(c.expires_at, e.expires_at)
			FROM (SELECT * FROM flowwatch.checking`+accept+" AND "+slice+`) AS c
			INNER JOIN (SELECT `+replayKey+", content_hash, hour, expires_at"+stored+") AS e USING ("+replayKey+`)
			WHERE c.content_hash != e.content_hash`+limits, ps)
		if err != nil {
			return err
		}
		conflicting += n
	}
	if err := m.change(ctx, promoting, may, "checking", emptyTable, nil); err != nil {
		return err
	}
	r.Admitted, r.Conflicting, r.Undecidable = admitted, conflicting, n[0].Undecidable
	r.Expired += n[0].Expired // expiry has counted some already
	if accepted := admitted + conflicting + n[0].Expired + n[0].Undecidable; accepted < n[0].Total {
		r.Repeated = n[0].Total - accepted
	}
	return nil
}

func (m *maintainer) buildHour(ctx context.Context, may func() error, hour, dayExpires int64, p policy) error {
	_, err := m.insert(ctx, may, `INSERT INTO flowwatch.hourly
		SELECT toStartOfDay(hour) AS day, hour, exporter_id, direction, sampling, count(), count(bytes_delta), count(packets_delta),
			sum(toUInt128(ifNull(bytes_delta, 0))), sum(toUInt128(ifNull(packets_delta, 0))), {version:UInt64}, toDateTime({expires:UInt32}, 'UTC')
		FROM flowwatch.events FINAL`+countedEvents+` AND `+unchanged+` GROUP BY hour, exporter_id, direction, sampling
		SETTINGS max_threads = 2, max_memory_usage = 1000000000`,
		p.bind(params{"hour": hour, "ids": m.gateways, "version": m.now().UnixNano(), "expires": dayExpires}))
	return err
}

const countedEvents = ` WHERE hour = toDateTime({hour:UInt32}, 'UTC') AND has({ids:Array(UUID)}, exporter_id)
	AND observed_at >= fromUnixTimestamp64Milli({since:Int64}, 'UTC')`

func (m *maintainer) buildDay(ctx context.Context, may func() error, day, expires int64, p policy) error {
	_, err := m.insert(ctx, may, `INSERT INTO flowwatch.daily
		SELECT day, exporter_id, direction, sampling, sum(flows), sum(flows_with_bytes), sum(flows_with_packets), sum(bytes), sum(packets),
			{version:UInt64}, toDateTime({expires:UInt32}, 'UTC')
		FROM flowwatch.hourly FINAL WHERE day = toDateTime({day:UInt32}, 'UTC') AND `+unchanged+`
		GROUP BY day, exporter_id, direction, sampling`,
		p.bind(params{"day": day, "version": m.now().UnixNano(), "expires": expires}))
	return err
}

// verifiedGateways returns an array literal for a query parameter. If an exporter was both
// verified and removed with the same revision, it counts as removed.
func (m *maintainer) verifiedGateways(ctx context.Context) (string, error) {
	type entry struct{ ID string }
	rows, err := query[entry](ctx, m.db, `SELECT toString(exporter_id) AS ID FROM flowwatch.gateways
		GROUP BY exporter_id HAVING argMax(verified, (revision, NOT verified)) ORDER BY ID`, nil)
	ids := make([]string, len(rows))
	for i, r := range rows {
		ids[i] = "'" + r.ID + "'"
	}
	return "[" + strings.Join(ids, ",") + "]", err
}

func (m *maintainer) count(ctx context.Context, sql string, p params) (uint64, error) {
	type total struct{ N uint64 }
	rows, err := query[total](ctx, m.db, sql, p)
	if err != nil {
		return 0, err
	}
	if len(rows) != 1 {
		return 0, errors.New("unexpected reply from ClickHouse")
	}
	return rows[0].N, nil
}

// dropUnverified deletes the totals of exporters that are not verified gateways.
// Views already hide them.
func (m *maintainer) dropUnverified(ctx context.Context, look func() error) error {
	for _, table := range []string{"hourly", "daily"} {
		const where = " WHERE NOT has({ids:Array(UUID)}, exporter_id)"
		n, err := m.count(ctx, "SELECT count() AS N FROM flowwatch."+table+where, params{"ids": m.gateways})
		if err == nil && n > 0 {
			err = m.change(ctx, expiring, look, table, "ALTER TABLE %s DELETE"+where+" SETTINGS mutations_sync = 1", params{"ids": m.gateways})
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// purgeAll deletes everything and checks that nothing is left.
func (m *maintainer) purgeAll(ctx context.Context, look func() error) error {
	m.built = map[int64]uint64{}
	if err := purge(ctx, m.db.as(maintainID), look); err != nil {
		return err
	}
	n, err := storedRows(ctx, m.db)
	if err == nil && n > 0 {
		err = errors.New("activity data is still stored after deleting it")
	}
	return err
}

const day = 24 * time.Hour

// expiryLimit is how long each of the two expiry steps may take, whatever else is slow.
const expiryLimit = time.Minute

func (m *maintainer) run(ctx context.Context) (maintenanceResult, error) {
	var r maintenanceResult
	local, unproven := m.record()
	withdrawn := func() error {
		now, err := m.record()
		if err != nil || now.State != stateWithdrawn && now.State != stateOff {
			return errChangedMeanwhile
		}
		return nil
	}
	if unproven == nil && (local.State == stateWithdrawn || local.State == stateOff) {
		found, err := storedRows(ctx, m.db)
		err = errors.Join(err, m.purgeAll(ctx, withdrawn))
		r.Purged = err == nil
		if local.State == stateWithdrawn {
			r.Record = local.State
			late := m.now().Sub(time.UnixMilli(local.WithdrawnAt)) > withdrawalLimit
			r.Overdue = late && (err != nil || found > 0)
		}
		return r, err
	}
	p, err := loadPolicy(ctx, m.db)
	if err != nil {
		return r, err
	}
	off := func(p policy) bool { return !p.Enabled || p.check() != nil }
	if off(p) {
		// Repeat the purge: an insert may have been under way during withdrawal.
		err := m.purgeAll(ctx, func() error {
			now, err := loadPolicy(ctx, m.db)
			if err == nil && !off(now) {
				err = errChangedMeanwhile
			}
			return err
		})
		r.Purged = err == nil
		return r, err
	}
	// Without proof, detail stays blocked. Nothing says that it was withdrawn either, so
	// it is not deleted early: expiry goes on as the policy says, and nothing else does.
	switch {
	case unproven != nil:
		r.Record = "missing or damaged"
	case local.State != stateEnabled:
		r.Record = local.State
	case p.tied:
		r.Record = "for a policy that is ambiguous"
	case local.Revision != p.Revision || local.SinceMilli != p.SinceMilli:
		r.Record = "for another policy"
	}
	if p.SinceMilli != m.since { // everything was deleted since the last run
		m.built, m.since = map[int64]uint64{}, p.SinceMilli
	}
	if p.Revision != m.terms.Revision || p.SinceMilli != m.terms.SinceMilli {
		m.terms, m.least = p, p
	} else if !p.same(m.terms) || !p.same(m.least) {
		if r.Record == "" {
			r.Record = "for other limits"
		}
		p.RawHours, p.HourlyDays, p.DailyDays = min(p.RawHours, m.least.RawHours), min(p.HourlyDays, m.least.HourlyDays), min(p.DailyDays, m.least.DailyDays)
		m.least = p
	}
	now := m.now()
	if err := m.clocksAgree(ctx, now); err != nil {
		return r, err
	}

	// Another live maintainer may be promoting. Expiry does not care.
	single := m.alone()

	// Expiry first, so that nothing in promotion can delay it. And again afterwards, for
	// hours whose last rows have only now been counted.
	// But if nothing can be promoted, this is the only time.
	if err := m.expire(ctx, p, now, r.Record != "", &r); err != nil {
		return r, err // no promotion, because that could take the time that expiry needs
	}
	if single != nil {
		return r, single
	}
	if r.Record != "" {
		return r, nil // nothing can be permitted, and no run is recorded as complete
	}
	if m.settled != p.Revision { // once for each opt-in, and after every start
		if err := m.db.settle(ctx, p); err != nil {
			return r, err // the writer waits for a complete run
		}
		m.settled = p.Revision
	}
	generation := local.generation()
	may := func() error {
		if m.ask == nil {
			return errNotGranted
		}
		return m.ask(ctx, askPromote, generation)
	}
	err = m.promote(ctx, p, now, may, &r)
	err = errors.Join(err, m.expire(ctx, p, m.now(), true, &r))
	if err == nil {
		var n uint64
		n, err = m.insert(ctx, may, "INSERT INTO flowwatch.maintenance SELECT fromUnixTimestamp64Milli({at:Int64}, 'UTC') WHERE "+unchanged,
			p.bind(params{"at": m.now().UnixMilli()}))
		if err == nil && n != 1 {
			err = errors.New("the policy changed during maintenance")
		}
	}
	// After any failure, no run is recorded as complete, so the writer stops if it persists.
	r.Refused = errors.Is(err, errNotGranted)
	return r, err
}

func (m *maintainer) clocksAgree(ctx context.Context, now time.Time) error {
	type clock struct{ Now int64 }
	db, err := query[clock](ctx, m.db, "SELECT toInt64(toUnixTimestamp(now())) AS Now", nil)
	if err == nil && (len(db) != 1 || now.Sub(time.Unix(db[0].Now, 0)).Abs() > m.clockSkew) {
		err = errors.New("the clocks of this host and the database differ, so expiry cannot be trusted")
	}
	return err
}

// promote makes stored rows visible and counts them. It ends with the first refusal.
func (m *maintainer) promote(ctx context.Context, p policy, now time.Time, may func() error, r *maintenanceResult) error {
	var failed []error
	refused := func(err error) bool {
		failed = append(failed, err)
		return errors.Is(err, errNotGranted)
	}
	if err := m.admit(ctx, p, may, r); err != nil && refused(err) {
		return errors.Join(failed...)
	}
	stored, err := m.partitions(ctx, "events")
	if err != nil {
		return errors.Join(append(failed, err)...)
	}
	// Rebuild hours with new rows, but never in the last minute before expiry. Once
	// rows start to go, recalculating an hour would lose history.
	changed := map[time.Time]bool{}
	for _, e := range stored {
		hour := time.Unix(e.Start, 0).UTC()
		d := hour.Truncate(day)
		if m.built[e.Start] == e.Block || !now.Before(p.deadline(events, hour).Add(-time.Minute)) || !now.Before(p.deadline(hourly, d)) {
			continue
		}
		if err := m.buildHour(ctx, may, e.Start, p.deadline(hourly, d).Unix(), p); err != nil {
			if refused(err) {
				break
			}
			continue
		}
		m.built[e.Start] = e.Block
		changed[d] = true
		r.HoursBuilt++
	}
	for d := range changed {
		if !now.Before(p.deadline(daily, d)) {
			continue
		}
		if err := m.buildDay(ctx, may, d.Unix(), p.deadline(daily, d).Unix(), p); err != nil {
			failed = append(failed, err) // after a refusal, each day is refused and built later
			for hour := range m.built {  // try again next time
				if time.Unix(hour, 0).UTC().Truncate(day).Equal(d) {
					delete(m.built, hour)
				}
			}
			continue
		}
		r.DaysBuilt++
	}
	return errors.Join(failed...)
}

func dropPartition(start int64) string {
	return fmt.Sprintf("ALTER TABLE %%s DROP PARTITION ID '%d'", start)
}

// unclear says that a statement failed, but may have been carried out.
func unclear(err error) bool {
	var refused *dbError
	return !errors.As(err, &refused) && !errors.Is(err, errChangedMeanwhile) && !errors.Is(err, errNotSent)
}

// expire deletes what is due, and checks that it is gone. It needs no grant. Everything goes
// sealMargin before its deadline. Only rows that promotion may still count in this run wait
// for that, until the last minute. After promotion, done says that they have had their chance.
func (m *maintainer) expire(ctx context.Context, p policy, now time.Time, done bool, r *maintenanceResult) error {
	ctx, cancel := context.WithTimeout(ctx, expiryLimit)
	defer cancel()
	var failed []error
	// What is due now was due before the next opt-in as well. But a statement that empties a
	// whole table, and comes after that, would hit its rows.
	same := func() error {
		now, err := loadPolicy(ctx, m.db)
		if err == nil && now.Revision != p.Revision {
			err = errChangedMeanwhile
		}
		return err
	}
	due := func(t tier, start int64, margin time.Duration) bool {
		return !now.Before(p.deadline(t, time.Unix(start, 0).UTC()).Add(-margin))
	}
	chance := time.Minute // nothing is counted later than that: see promote
	if done {
		chance = sealMargin
	}
	stored, err := m.partitions(ctx, "events")
	if err != nil {
		failed = append(failed, err)
	}
	for _, e := range stored {
		complete := m.built[e.Start] == e.Block
		if !due(events, e.Start, sealMargin) || !complete && !due(events, e.Start, chance) {
			continue
		}
		if err := m.change(ctx, expiring, same, "events", dropPartition(e.Start), nil); err != nil {
			failed = append(failed, err)
			continue
		}
		if !complete {
			r.RowsNotCounted += e.Rows
		}
		delete(m.built, e.Start)
		r.Dropped++
	}
	for table, t := range map[string]tier{"incoming": events, "conflicts": events, "hourly": hourly, "daily": daily} {
		parts, err := m.partitions(ctx, table)
		if err != nil {
			failed = append(failed, err)
			continue
		}
		for _, e := range parts {
			if !due(t, e.Start, sealMargin) {
				continue
			}
			if err := m.change(ctx, expiring, same, table, dropPartition(e.Start), nil); err != nil {
				failed = append(failed, err)
				if table == "incoming" && unclear(err) {
					r.Uncertain += e.Rows
				}
				continue
			}
			if table == "incoming" {
				r.Expired += e.Rows
			}
			r.Dropped++
		}
	}
	// Rows stay here only if promotion stopped halfway. The table can only be emptied as a
	// whole, and its first hour decides.
	checking, err := m.partitions(ctx, "checking")
	if err != nil {
		failed = append(failed, err)
	}
	for _, e := range checking {
		if due(events, e.Start, chance) {
			err := m.change(ctx, expiring, same, "checking", emptyTable, nil)
			if err != nil {
				failed = append(failed, err)
			}
			for _, e := range checking {
				switch {
				case err != nil && unclear(err):
					r.Uncertain += e.Rows
				case err != nil:
				case due(events, e.Start, sealMargin):
					r.Expired += e.Rows
				default:
					r.Discarded += e.Rows
				}
			}
			if err != nil {
				break
			}
			r.Dropped += len(checking)
			break
		}
	}
	// The totals of exporters that are not gateways any more go as well.
	gateways, err := m.verifiedGateways(ctx)
	if err == nil {
		if gateways != m.gateways { // rebuild with the new set
			m.built, m.gateways = map[int64]uint64{}, gateways
		}
		err = m.dropUnverified(ctx, same)
	}
	if err != nil {
		failed = append(failed, err)
	}
	for table, t := range map[string]tier{"incoming": events, "checking": events, "events": events, "conflicts": events, "hourly": hourly, "daily": daily} {
		parts, err := m.partitions(ctx, table)
		if err != nil {
			failed = append(failed, err)
			continue
		}
		for _, e := range parts {
			if due(t, e.Start, 0) {
				failed = append(failed, errors.New("expired data is still stored"))
				break
			}
		}
	}
	return errors.Join(failed...)
}

type mismatch struct {
	Tier  string `json:"tier"`
	Start string `json:"start"`
	Lower string `json:"lower"`
	Upper string `json:"upper"`
}

// reconcile compares totals between tiers wherever both still exist: raw events
// against hourly, and hourly against daily. Run it when no writer is active.
func (m *maintainer) reconcile(ctx context.Context) (compared int, bad []mismatch, err error) {
	p, err := loadPolicy(ctx, m.db)
	if err != nil {
		return 0, nil, err
	}
	ids, err := m.verifiedGateways(ctx)
	if err != nil {
		return 0, nil, err
	}
	const totals = "toString(tuple(sum(flows), sum(flows_with_bytes), sum(flows_with_packets), sum(bytes), sum(packets)))"
	compare := func(tier, start, lower, upper string, ps params) error {
		type total struct{ T string }
		a, err := query[total](ctx, m.db, lower, ps)
		if err != nil {
			return err
		}
		b, err := query[total](ctx, m.db, upper, ps)
		if err != nil {
			return err
		}
		if len(a) != 1 || len(b) != 1 {
			return errors.New("unexpected reply from ClickHouse")
		}
		compared++
		if a[0].T != b[0].T {
			bad = append(bad, mismatch{tier, start, a[0].T, b[0].T})
		}
		return nil
	}
	events, err := m.partitions(ctx, "events")
	if err != nil {
		return 0, nil, err
	}
	for _, e := range events {
		err := compare("events-hourly", time.Unix(e.Start, 0).UTC().Format(time.RFC3339),
			`SELECT toString(tuple(count(), count(bytes_delta), count(packets_delta), sum(toUInt128(ifNull(bytes_delta, 0))), sum(toUInt128(ifNull(packets_delta, 0))))) AS T
			FROM flowwatch.events FINAL`+countedEvents,
			"SELECT "+totals+" AS T FROM flowwatch.hourly FINAL WHERE hour = toDateTime({hour:UInt32}, 'UTC')",
			params{"hour": e.Start, "ids": ids, "since": p.SinceMilli})
		if err != nil {
			return compared, bad, err
		}
	}
	days, err := m.partitions(ctx, "hourly")
	if err != nil {
		return compared, bad, err
	}
	daily, err := m.partitions(ctx, "daily")
	if err != nil {
		return compared, bad, err
	}
	present := map[int64]bool{}
	for _, e := range daily {
		present[e.Start] = true
	}
	for _, e := range days {
		if !present[e.Start] {
			continue
		}
		err := compare("hourly-daily", time.Unix(e.Start, 0).UTC().Format(time.RFC3339),
			"SELECT "+totals+" AS T FROM flowwatch.hourly FINAL WHERE day = toDateTime({day:UInt32}, 'UTC')",
			"SELECT "+totals+" AS T FROM flowwatch.daily FINAL WHERE day = toDateTime({day:UInt32}, 'UTC')",
			params{"day": e.Start})
		if err != nil {
			return compared, bad, err
		}
	}
	return compared, bad, nil
}
