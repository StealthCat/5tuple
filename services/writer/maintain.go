package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// maintainer enforces expiry and keeps the rollups current. Run exactly one.
type maintainer struct {
	db  *client
	now func() time.Time
	// record is asked on every run. Withdrawn data is deleted whatever the database's policy says.
	record func() (record, error)
	// built is the newest block of each events partition in the last rollup.
	// It starts empty, so a restart recalculates every hour that can still change.
	built    map[int64]uint64
	gateways string // the verified gateways of the last run
	since    int64  // when storage was last turned on, as of the last run
	// clockSkew is the largest accepted difference from the database's clock.
	clockSkew time.Duration
	sliceRows uint64 // see admit
}

func newMaintainer(db *client, d records) *maintainer {
	return &maintainer{db: db, record: d.read, now: time.Now, built: map[int64]uint64{}, clockSkew: 20 * time.Second, sliceRows: 500000}
}

type maintenanceResult struct {
	Purged         bool   `json:"purged"`
	Record         string `json:"detail_record,omitempty"`      // what keeps detail blocked
	Overdue        bool   `json:"withdrawal_overdue,omitempty"` // not deleted in 24 hours
	Admitted       uint64 `json:"events_admitted"`
	Repeated       uint64 `json:"events_repeated"`
	Conflicting    uint64 `json:"events_conflicting"`
	Expired        uint64 `json:"events_expired_before_check"`
	Undecidable    uint64 `json:"events_refused_as_possible_replay"` // of an expired event
	HoursBuilt     int    `json:"hours_built"`
	DaysBuilt      int    `json:"days_built"`
	Dropped        int    `json:"partitions_dropped"`
	RowsNotCounted uint64 `json:"rows_expired_before_rollup"`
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

func (m *maintainer) drop(ctx context.Context, table string, start int64) error {
	// A partition cannot be a query parameter. This is an integer.
	return m.db.exec(ctx, fmt.Sprintf("ALTER TABLE flowwatch.%s DROP PARTITION ID '%d'", table, start), nil)
}

const replayKey = "exporter_id, session_id, observation_domain, export_at, sequence, set_index, record_index"

// admit moves what writers inserted to the events table: the first delivery of each
// replay key, and nothing that has expired or may repeat an expired event. If it is
// interrupted, "checking" keeps its rows and the next run finishes the work with the
// same result.
func (m *maintainer) admit(ctx context.Context, p policy, r *maintenanceResult) error {
	incoming, err := m.partitions(ctx, "incoming")
	if err != nil {
		return err
	}
	for _, e := range incoming {
		if err := m.db.exec(ctx, fmt.Sprintf("ALTER TABLE flowwatch.incoming MOVE PARTITION ID '%d' TO TABLE flowwatch.checking", e.Start), nil); err != nil {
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
	ps := params{"open": "[" + strings.Join(open, ",") + "]", "since": p.SinceMilli, "until": until}
	type counts struct{ Total, Expired, Undecidable uint64 }
	n, err := query[counts](ctx, m.db, "SELECT count() AS Total, countIf(NOT "+current+") AS Expired, countIf("+current+" AND NOT "+decidable+`) AS Undecidable
		FROM flowwatch.checking`, ps)
	if err != nil {
		return err
	}
	if len(n) != 1 {
		return errors.New("unexpected reply from ClickHouse")
	}
	const accept = " WHERE " + current + " AND " + decidable
	// The export times come first, so that they are known even if this stops here and
	// the database deletes the events by itself later.
	if err := m.db.exec(ctx, "INSERT INTO flowwatch.hours SELECT hour, max(export_at) FROM flowwatch.checking"+accept+" GROUP BY hour", ps); err != nil {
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
		n, err := m.db.insert(ctx, "INSERT INTO flowwatch.events SELECT * FROM flowwatch.checking"+accept+" AND "+slice+
			" AND ("+replayKey+") NOT IN (SELECT "+replayKey+stored+") ORDER BY "+replayKey+", ingest_order LIMIT 1 BY "+replayKey+limits, ps)
		if err != nil {
			return err
		}
		admitted += n
		n, err = m.db.insert(ctx, "INSERT INTO flowwatch.conflicts SELECT "+replayKey+`, c.content_hash, least(c.hour, e.hour), least(c.expires_at, e.expires_at)
			FROM (SELECT * FROM flowwatch.checking`+accept+" AND "+slice+`) AS c
			INNER JOIN (SELECT `+replayKey+", content_hash, hour, expires_at"+stored+") AS e USING ("+replayKey+`)
			WHERE c.content_hash != e.content_hash`+limits, ps)
		if err != nil {
			return err
		}
		conflicting += n
	}
	if err := m.db.exec(ctx, "TRUNCATE TABLE flowwatch.checking", nil); err != nil {
		return err
	}
	r.Admitted, r.Conflicting, r.Expired, r.Undecidable = admitted, conflicting, n[0].Expired, n[0].Undecidable
	if accepted := admitted + conflicting + n[0].Expired + n[0].Undecidable; accepted < n[0].Total {
		r.Repeated = n[0].Total - accepted
	}
	return nil
}

func (m *maintainer) buildHour(ctx context.Context, hour, dayExpires int64, p policy) error {
	return m.db.exec(ctx, `INSERT INTO flowwatch.hourly
		SELECT toStartOfDay(hour) AS day, hour, exporter_id, direction, sampling, count(), count(bytes_delta), count(packets_delta),
			sum(toUInt128(ifNull(bytes_delta, 0))), sum(toUInt128(ifNull(packets_delta, 0))), {version:UInt64}, toDateTime({expires:UInt32}, 'UTC')
		FROM flowwatch.events FINAL`+countedEvents+` GROUP BY hour, exporter_id, direction, sampling
		SETTINGS max_threads = 2, max_memory_usage = 1000000000`,
		params{"hour": hour, "ids": m.gateways, "since": p.SinceMilli, "version": m.now().UnixNano(), "expires": dayExpires})
}

const countedEvents = ` WHERE hour = toDateTime({hour:UInt32}, 'UTC') AND has({ids:Array(UUID)}, exporter_id)
	AND observed_at >= fromUnixTimestamp64Milli({since:Int64}, 'UTC')`

func (m *maintainer) buildDay(ctx context.Context, day, expires int64) error {
	return m.db.exec(ctx, `INSERT INTO flowwatch.daily
		SELECT day, exporter_id, direction, sampling, sum(flows), sum(flows_with_bytes), sum(flows_with_packets), sum(bytes), sum(packets),
			{version:UInt64}, toDateTime({expires:UInt32}, 'UTC')
		FROM flowwatch.hourly FINAL WHERE day = toDateTime({day:UInt32}, 'UTC')
		GROUP BY day, exporter_id, direction, sampling`,
		params{"day": day, "version": m.now().UnixNano(), "expires": expires})
}

// verifiedGateways returns an array literal for a query parameter.
func (m *maintainer) verifiedGateways(ctx context.Context) (string, error) {
	type entry struct{ ID string }
	rows, err := query[entry](ctx, m.db, `SELECT toString(exporter_id) AS ID FROM flowwatch.gateways
		GROUP BY exporter_id HAVING argMax(verified, revision) ORDER BY ID`, nil)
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
func (m *maintainer) dropUnverified(ctx context.Context) error {
	for _, table := range []string{"hourly", "daily"} {
		const where = " WHERE NOT has({ids:Array(UUID)}, exporter_id)"
		n, err := m.count(ctx, "SELECT count() AS N FROM flowwatch."+table+where, params{"ids": m.gateways})
		if err == nil && n > 0 {
			err = m.db.exec(ctx, "ALTER TABLE flowwatch."+table+" DELETE"+where+" SETTINGS mutations_sync = 1", params{"ids": m.gateways})
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// purgeAll deletes everything and checks that nothing is left.
func (m *maintainer) purgeAll(ctx context.Context) error {
	m.built = map[int64]uint64{}
	if err := purge(ctx, m.db); err != nil {
		return err
	}
	n, err := m.count(ctx, "SELECT sum(rows) AS N FROM system.parts WHERE active AND database = 'flowwatch' AND has({tables:Array(String)}, table)",
		params{"tables": "['" + strings.Join(activityTables, "','") + "']"})
	if err == nil && n > 0 {
		err = errors.New("activity data is still stored after deleting it")
	}
	return err
}

const day = 24 * time.Hour

func (m *maintainer) run(ctx context.Context) (maintenanceResult, error) {
	var r maintenanceResult
	local, unproven := m.record()
	if unproven == nil && (local.State == stateWithdrawn || local.State == stateOff) {
		err := m.purgeAll(ctx)
		r.Purged = err == nil
		if local.State == stateWithdrawn {
			r.Record = local.State
			r.Overdue = err != nil && m.now().Sub(time.UnixMilli(local.WithdrawnAt)) > withdrawalLimit
		}
		return r, err
	}
	p, err := loadPolicy(ctx, m.db)
	if err != nil {
		return r, err
	}
	if !p.Enabled || p.check() != nil {
		// Repeat the purge: an insert may have been under way during withdrawal.
		err := m.purgeAll(ctx)
		r.Purged = err == nil
		return r, err
	}
	// Without proof, detail stays blocked. Nothing says that it was withdrawn either, so
	// it is not deleted early: expiry goes on as the policy says.
	switch {
	case unproven != nil:
		r.Record = "missing or damaged"
	case local.State == stateChanging:
		r.Record = local.State
	case local.Revision != p.Revision || local.SinceMilli != p.SinceMilli:
		r.Record = "for another policy"
	}
	if p.SinceMilli != m.since { // everything was deleted since the last run
		m.built, m.since = map[int64]uint64{}, p.SinceMilli
	}
	now := m.now()
	type clock struct{ Now int64 }
	if db, err := query[clock](ctx, m.db, "SELECT toInt64(toUnixTimestamp(now())) AS Now", nil); err != nil {
		return r, err
	} else if len(db) != 1 || now.Sub(time.Unix(db[0].Now, 0)).Abs() > m.clockSkew {
		return r, errors.New("the clocks of this host and the database differ, so expiry cannot be trusted")
	}

	gateways, err := m.verifiedGateways(ctx)
	if err != nil {
		return r, err
	}
	if gateways != m.gateways { // rebuild with the new set
		m.built, m.gateways = map[int64]uint64{}, gateways
	}
	var failed []error
	if err := m.dropUnverified(ctx); err != nil {
		failed = append(failed, err)
	}
	// A failure here must not stop expiry below.
	if err := m.admit(ctx, p, &r); err != nil {
		failed = append(failed, err)
	}

	stored, err := m.partitions(ctx, "events")
	if err != nil {
		return r, err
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
		if err := m.buildHour(ctx, e.Start, p.deadline(hourly, d).Unix(), p); err != nil {
			failed = append(failed, err)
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
		if err := m.buildDay(ctx, d.Unix(), p.deadline(daily, d).Unix()); err != nil {
			failed = append(failed, err)
			for hour := range m.built { // try again next time
				if time.Unix(hour, 0).UTC().Truncate(day).Equal(d) {
					delete(m.built, hour)
				}
			}
			continue
		}
		r.DaysBuilt++
	}

	for _, e := range stored {
		// Go early once every row is counted. Otherwise keep trying until the deadline,
		// which always wins.
		expires := p.deadline(events, time.Unix(e.Start, 0).UTC())
		complete := m.built[e.Start] == e.Block
		if now.Before(expires.Add(-sealMargin)) || !complete && now.Before(expires) {
			continue
		}
		if err := m.drop(ctx, "events", e.Start); err != nil {
			failed = append(failed, err)
			continue
		}
		if !complete {
			r.RowsNotCounted += e.Rows
		}
		delete(m.built, e.Start)
		r.Dropped++
	}
	for table, t := range map[string]tier{"conflicts": events, "hourly": hourly, "daily": daily} {
		parts, err := m.partitions(ctx, table)
		if err != nil {
			failed = append(failed, err)
			continue
		}
		for _, e := range parts {
			if !now.Before(p.deadline(t, time.Unix(e.Start, 0).UTC()).Add(-sealMargin)) {
				if err := m.drop(ctx, table, e.Start); err != nil {
					failed = append(failed, err)
					continue
				}
				r.Dropped++
			}
		}
	}
	if len(failed) > 0 {
		// No completion is recorded, so the writer stops if this persists.
		return r, errors.Join(failed...)
	}
	return r, m.db.exec(ctx, "INSERT INTO flowwatch.maintenance SELECT fromUnixTimestamp64Milli({at:Int64}, 'UTC')", params{"at": m.now().UnixMilli()})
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
