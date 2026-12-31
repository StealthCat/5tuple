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
	// built is the newest block of each events partition in the last rollup.
	// It starts empty, so a restart recalculates every hour that can still change.
	built    map[int64]uint64
	gateways string // the verified gateways of the last run
	since    int64  // when storage was last turned on, as of the last run
	// clockSkew is the largest accepted difference from the database's clock.
	clockSkew time.Duration
}

func newMaintainer(db *client) *maintainer {
	return &maintainer{db: db, now: time.Now, built: map[int64]uint64{}, clockSkew: 20 * time.Second}
}

type maintenanceResult struct {
	Purged         bool   `json:"purged"`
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

// firstDelivery reads each event once: for a replay key, the first row accepted.
// Rows sharing a key share the export time, so only hours that overlap in export
// time need reading. Reading in key order keeps memory use low.
const firstDelivery = `SELECT exporter_id,
		argMin(tuple(hour, direction, sampling, bytes_delta, packets_delta, observed_at), ingest_order) AS f
	FROM flowwatch.events
	WHERE export_at BETWEEN (SELECT min(export_at) FROM flowwatch.events WHERE hour = toDateTime({hour:UInt32}, 'UTC'))
		AND (SELECT max(export_at) FROM flowwatch.events WHERE hour = toDateTime({hour:UInt32}, 'UTC'))
		AND observed_at >= fromUnixTimestamp64Milli({since:Int64}, 'UTC')
	GROUP BY exporter_id, session_id, observation_domain, export_at, sequence, set_index, record_index
	HAVING f.1 = toDateTime({hour:UInt32}, 'UTC')`

func (m *maintainer) buildHour(ctx context.Context, hour, dayExpires int64, p policy) error {
	return m.db.exec(ctx, `INSERT INTO flowwatch.hourly
		SELECT toStartOfDay(f.1) AS day, f.1 AS hour, exporter_id, f.2, f.3, count(), count(f.4), count(f.5),
			sum(toUInt128(ifNull(f.4, 0))), sum(toUInt128(ifNull(f.5, 0))), {version:UInt64}, toDateTime({expires:UInt32}, 'UTC')
		FROM (`+firstDelivery+`) WHERE has({ids:Array(UUID)}, exporter_id) GROUP BY f.1, exporter_id, f.2, f.3
		SETTINGS optimize_aggregation_in_order = 1, max_threads = 2, max_memory_usage = 1000000000`,
		params{"hour": hour, "ids": m.gateways, "since": p.SinceMilli, "version": m.now().UnixNano(), "expires": dayExpires})
}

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

// closeHour prepares an hour for deletion and reports whether it may go. It records
// the latest export time in the hour, waits until every writer has seen that, and
// then deletes what conflicts with the hour from other hours. Otherwise a later
// delivery would count as the first once the real first one is gone.
func (m *maintainer) closeHour(ctx context.Context, hour int64, writersStopped bool) (bool, error) {
	type state struct{ Until, Known, At int64 }
	rows, err := query[state](ctx, m.db, `SELECT
		(SELECT toInt64(toUnixTimestamp(max(export_at))) FROM flowwatch.events WHERE hour = toDateTime({hour:UInt32}, 'UTC')) AS Until,
		toInt64(toUnixTimestamp(max(exported_until))) AS Known, toUnixTimestamp64Milli(max(closed_at)) AS At
		FROM flowwatch.closed WHERE hour = toDateTime({hour:UInt32}, 'UTC')`, params{"hour": hour})
	if err != nil {
		return false, err
	}
	if len(rows) != 1 {
		return false, errors.New("unexpected reply from ClickHouse")
	}
	now := m.now().UnixMilli()
	if r := rows[0]; r.At == 0 || r.Until > r.Known {
		if err := m.db.exec(ctx, `INSERT INTO flowwatch.closed SELECT toDateTime({hour:UInt32}, 'UTC'), toDateTime({until:UInt32}, 'UTC'),
			fromUnixTimestamp64Milli({at:Int64}, 'UTC'), false`, params{"hour": hour, "until": r.Until, "at": now}); err != nil {
			return false, err
		}
		if !writersStopped {
			return false, nil
		}
	} else if !writersStopped && now-r.At < closeWait.Milliseconds() {
		return false, nil
	}
	const key = "exporter_id, session_id, observation_domain, export_at, sequence, set_index, record_index"
	const losers = ` WHERE hour != toDateTime({hour:UInt32}, 'UTC') AND (` + key + `) IN (
		SELECT ` + key + ` FROM flowwatch.events
		WHERE export_at BETWEEN (SELECT min(export_at) FROM flowwatch.events WHERE hour = toDateTime({hour:UInt32}, 'UTC'))
			AND (SELECT max(export_at) FROM flowwatch.events WHERE hour = toDateTime({hour:UInt32}, 'UTC'))
		GROUP BY ` + key + `
		HAVING uniqExact(hour) > 1 AND argMin(hour, ingest_order) = toDateTime({hour:UInt32}, 'UTC'))`
	const limits = " SETTINGS optimize_aggregation_in_order = 1, max_threads = 2, max_memory_usage = 1000000000"
	n, err := m.count(ctx, "SELECT count() AS N FROM flowwatch.events"+losers+limits, params{"hour": hour})
	if err == nil && n > 0 {
		err = m.db.exec(ctx, "ALTER TABLE flowwatch.events DELETE"+losers+" SETTINGS mutations_sync = 1", params{"hour": hour})
	}
	return err == nil, err
}

const day = 24 * time.Hour

func (m *maintainer) run(ctx context.Context) (maintenanceResult, error) {
	var r maintenanceResult
	p, err := loadPolicy(ctx, m.db)
	if err != nil {
		return r, err
	}
	if !p.Enabled || p.check() != nil {
		// Repeat the purge: an insert may have been under way during withdrawal.
		m.built = map[int64]uint64{}
		r.Purged = true
		return r, errors.Join(purge(ctx, m.db))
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
	// Writers stop when maintenance does. Allow a minute for a last try.
	recent, err := m.count(ctx, `SELECT count() AS N FROM flowwatch.maintenance
		WHERE completed_at BETWEEN fromUnixTimestamp64Milli({from:Int64}, 'UTC') AND fromUnixTimestamp64Milli({to:Int64}, 'UTC')`,
		params{"from": m.now().Add(-maintenanceLimit - time.Minute).UnixMilli(), "to": m.now().Add(time.Minute).UnixMilli()})
	if err != nil {
		return r, err
	}

	stored, err := m.partitions(ctx, "events")
	if err != nil {
		return r, err
	}
	type entry struct{ Hour int64 }
	rows, err := query[entry](ctx, m.db, "SELECT DISTINCT toInt64(toUnixTimestamp(hour)) AS Hour FROM flowwatch.closed WHERE deleted", nil)
	if err != nil {
		return r, err
	}
	deleted := map[int64]bool{}
	for _, h := range rows {
		deleted[h.Hour] = true
	}

	// Rebuild hours with new rows, but never in the last minute before expiry. Once
	// rows start to go, recalculating an hour would lose history. A failure here
	// must not stop expiry below.
	changed := map[time.Time]bool{}
	for _, e := range stored {
		hour := time.Unix(e.Start, 0).UTC()
		d := hour.Truncate(day)
		if deleted[e.Start] || m.built[e.Start] == e.Block || !now.Before(p.deadline(events, hour).Add(-time.Minute)) || !now.Before(p.deadline(hourly, d)) {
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
		expires := p.deadline(events, time.Unix(e.Start, 0).UTC())
		if !deleted[e.Start] && now.Before(expires.Add(-closeMargin)) {
			continue
		}
		complete := m.built[e.Start] == e.Block
		if !deleted[e.Start] {
			closed, err := m.closeHour(ctx, e.Start, recent == 0)
			if err != nil {
				failed = append(failed, err)
				closed = !now.Before(expires) // the deadline wins over exact totals
			}
			// Go early once every row is counted. Otherwise keep trying until the
			// deadline, which always wins.
			if !closed || now.Before(expires.Add(-sealMargin)) || !complete && now.Before(expires) {
				continue
			}
			// Mark the hour first. A straggling insert would otherwise bring the
			// partition back and replace the full rollup with a partial one.
			if err := m.db.exec(ctx, `INSERT INTO flowwatch.closed SELECT toDateTime({hour:UInt32}, 'UTC'), max(exported_until), max(closed_at), true
				FROM flowwatch.closed WHERE hour = toDateTime({hour:UInt32}, 'UTC')`, params{"hour": e.Start}); err != nil {
				failed = append(failed, err)
				continue
			}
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
	for table, t := range map[string]tier{"hourly": hourly, "daily": daily} {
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
			`SELECT toString(tuple(count(), count(f.4), count(f.5), sum(toUInt128(ifNull(f.4, 0))), sum(toUInt128(ifNull(f.5, 0))))) AS T FROM (`+firstDelivery+`)
			WHERE has({ids:Array(UUID)}, exporter_id) SETTINGS optimize_aggregation_in_order = 1`,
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
