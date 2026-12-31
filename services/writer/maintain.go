package main

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// maintainer enforces expiry and keeps the rollups current. Run exactly one.
type maintainer struct {
	db  *client
	now func() time.Time
	// built is the newest block of each events partition in the last rollup.
	// It starts empty, so a restart recalculates every hour that can still change.
	built map[int64]uint64
	since int64 // when storage was last turned on, as of the last run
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

func (m *maintainer) expiries(ctx context.Context, tier string) (map[int64]int64, error) {
	type entry struct{ Start, At int64 }
	rows, err := query[entry](ctx, m.db, `SELECT toInt64(toUnixTimestamp(start)) AS Start, toInt64(toUnixTimestamp(min(expires_at))) AS At
		FROM flowwatch.expiry WHERE tier = {tier:String} GROUP BY start`, params{"tier": tier})
	out := make(map[int64]int64, len(rows))
	for _, r := range rows {
		out[r.Start] = r.At
	}
	return out, err
}

// schedule records when each partition expires and returns the earliest time ever
// recorded. A shorter policy takes effect at once and a longer one only for new
// partitions.
func (m *maintainer) schedule(ctx context.Context, tier string, starts []int64, keep time.Duration) (map[int64]int64, error) {
	known, err := m.expiries(ctx, tier)
	if err != nil {
		return nil, err
	}
	for _, start := range starts {
		at := start + int64(keep/time.Second)
		if old, ok := known[start]; ok && old <= at {
			continue
		}
		if err := m.db.exec(ctx, "INSERT INTO flowwatch.expiry SELECT {tier:String}, toDateTime({start:UInt32}, 'UTC'), toDateTime({at:UInt32}, 'UTC')",
			params{"tier": tier, "start": start, "at": at}); err != nil {
			return nil, err
		}
		known[start] = at
	}
	return known, nil
}

func (m *maintainer) drop(ctx context.Context, table string, start int64) error {
	// A partition cannot be a query parameter. This is an integer.
	return m.db.exec(ctx, fmt.Sprintf("ALTER TABLE flowwatch.%s DROP PARTITION ID '%d'", table, start), nil)
}

func starts(ps []partition) (out []int64) {
	for _, p := range ps {
		out = append(out, p.Start)
	}
	return out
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
		FROM (`+firstDelivery+`) GROUP BY f.1, exporter_id, f.2, f.3
		SETTINGS optimize_aggregation_in_order = 1, max_threads = 2, max_memory_usage = 1000000000`,
		params{"hour": hour, "since": p.SinceMilli, "version": m.now().UnixNano(), "expires": dayExpires})
}

func (m *maintainer) buildDay(ctx context.Context, day, expires int64) error {
	return m.db.exec(ctx, `INSERT INTO flowwatch.daily
		SELECT day, exporter_id, direction, sampling, sum(flows), sum(flows_with_bytes), sum(flows_with_packets), sum(bytes), sum(packets),
			{version:UInt64}, toDateTime({expires:UInt32}, 'UTC')
		FROM flowwatch.hourly FINAL WHERE day = toDateTime({day:UInt32}, 'UTC')
		GROUP BY day, exporter_id, direction, sampling`,
		params{"day": day, "version": m.now().UnixNano(), "expires": expires})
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
	now := m.now().Unix()
	type clock struct{ Now int64 }
	if db, err := query[clock](ctx, m.db, "SELECT toInt64(toUnixTimestamp(now())) AS Now", nil); err != nil {
		return r, err
	} else if len(db) != 1 || time.Duration(max(now-db[0].Now, db[0].Now-now))*time.Second > m.clockSkew {
		return r, errors.New("the clocks of this host and the database differ, so expiry cannot be trusted")
	}

	events, err := m.partitions(ctx, "events")
	if err != nil {
		return r, err
	}
	rawExpiry, err := m.schedule(ctx, "events", starts(events), time.Duration(p.RawHours)*time.Hour)
	if err != nil {
		return r, err
	}
	// Hours of a day expire together, counted from the start of the day, so that
	// the first hour also stays within its limit.
	var days []int64
	for _, e := range events {
		if d := e.Start - e.Start%int64(day/time.Second); len(days) == 0 || days[len(days)-1] != d {
			days = append(days, d)
		}
	}
	hourly, err := m.partitions(ctx, "hourly")
	if err != nil {
		return r, err
	}
	hourlyExpiry, err := m.schedule(ctx, "hourly", append(starts(hourly), days...), time.Duration(p.HourlyDays)*day)
	if err != nil {
		return r, err
	}
	daily, err := m.partitions(ctx, "daily")
	if err != nil {
		return r, err
	}
	dailyExpiry, err := m.schedule(ctx, "daily", append(starts(daily), days...), time.Duration(p.DailyDays+1)*day)
	if err != nil {
		return r, err
	}

	// Rebuild hours with new rows, but never in the last minute before expiry. Once
	// rows start to go, recalculating an hour would lose history. A failure here
	// must not stop expiry below.
	var failed []error
	changed := map[int64]bool{}
	for _, e := range events {
		if now >= rawExpiry[e.Start]-60 || m.built[e.Start] == e.Block {
			continue
		}
		d := e.Start - e.Start%int64(day/time.Second)
		if now >= hourlyExpiry[d] {
			continue
		}
		if err := m.buildHour(ctx, e.Start, hourlyExpiry[d], p); err != nil {
			failed = append(failed, err)
			continue
		}
		m.built[e.Start] = e.Block
		changed[d] = true
		r.HoursBuilt++
	}
	for d := range changed {
		if now >= dailyExpiry[d] {
			continue
		}
		if err := m.buildDay(ctx, d, dailyExpiry[d]); err != nil {
			failed = append(failed, err)
			for hour := range m.built { // try again next time
				if hour-hour%int64(day/time.Second) == d {
					delete(m.built, hour)
				}
			}
			continue
		}
		r.DaysBuilt++
	}

	for _, e := range events {
		expires := rawExpiry[e.Start]
		complete := m.built[e.Start] == e.Block
		// Drop early once every row is counted. Otherwise keep trying until the
		// deadline, which always wins.
		if complete && now >= expires-int64(sealMargin/time.Second) || now >= expires {
			// Close the hour first. A straggling insert would otherwise bring the
			// partition back and replace the full rollup with a partial one.
			if _, err := m.schedule(ctx, "events", []int64{e.Start}, time.Duration(now-e.Start)*time.Second); err != nil {
				failed = append(failed, err)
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
	}
	for _, tier := range []struct {
		table  string
		parts  []partition
		expiry map[int64]int64
	}{{"hourly", hourly, hourlyExpiry}, {"daily", daily, dailyExpiry}} {
		for _, e := range tier.parts {
			if now >= tier.expiry[e.Start]-int64(sealMargin/time.Second) {
				if err := m.drop(ctx, tier.table, e.Start); err != nil {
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
			SETTINGS optimize_aggregation_in_order = 1`,
			"SELECT "+totals+" AS T FROM flowwatch.hourly FINAL WHERE hour = toDateTime({hour:UInt32}, 'UTC')",
			params{"hour": e.Start, "since": p.SinceMilli})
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
