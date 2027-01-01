package main

import (
	"context"
	"errors"
	"regexp"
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

	history []policy // every policy since storage was last off, this one last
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

func loadPolicy(ctx context.Context, db *client) (policy, error) {
	rows, err := query[policy](ctx, db, `SELECT revision, enabled, toUnixTimestamp64Milli(enabled_since) AS since,
		toUnixTimestamp64Milli(changed_at) AS changed, raw_hours, hourly_days, daily_days FROM flowwatch.policy ORDER BY revision`, nil)
	if err != nil || len(rows) == 0 {
		return policy{}, err
	}
	p := rows[len(rows)-1]
	for _, r := range rows {
		p.history = append(p.history, r)
		if !r.Enabled {
			p.history = nil
		}
	}
	return p, nil
}

func savePolicy(ctx context.Context, db *client, p policy, now time.Time) error {
	current, err := loadPolicy(ctx, db)
	if err != nil {
		return err
	}
	return db.exec(ctx, `INSERT INTO flowwatch.policy SELECT {revision:UInt64}, {enabled:Bool}, fromUnixTimestamp64Milli({since:Int64}, 'UTC'),
		fromUnixTimestamp64Milli({changed:Int64}, 'UTC'), {raw:UInt8}, {hourly:UInt8}, {daily:UInt8}`, params{
		"revision": max(uint64(now.UnixNano()), current.Revision+1), "enabled": p.Enabled, "since": p.SinceMilli,
		"changed": max(now.UnixMilli(), current.Changed),
		"raw":     p.RawHours, "hourly": p.HourlyDays, "daily": p.DailyDays})
}

// enable turns storage on or changes the retention. Turning it on starts empty
// and refuses anything observed earlier, so no old data can be replayed.
func enable(ctx context.Context, db *client, p policy, now time.Time) error {
	if err := p.check(); err != nil {
		return err
	}
	current, err := loadPolicy(ctx, db)
	if err != nil {
		return err
	}
	p.Enabled, p.SinceMilli = true, current.SinceMilli
	if !current.Enabled {
		if err := purge(ctx, db); err != nil {
			return err
		}
		p.SinceMilli = now.UnixMilli()
	}
	return savePolicy(ctx, db, p, now)
}

// disable blocks reads first, then deletes everything.
func disable(ctx context.Context, db *client, now time.Time) error {
	if err := savePolicy(ctx, db, policy{SinceMilli: now.UnixMilli()}, now); err != nil {
		return err
	}
	return purge(ctx, db)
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
	revision := uint64(now.UnixNano())
	if len(rows) == 1 {
		revision = max(revision, rows[0].Revision+1)
	}
	return db.exec(ctx, "INSERT INTO flowwatch.gateways SELECT {revision:UInt64}, {id:UUID}, {verified:Bool}",
		params{"revision": revision, "id": uuid(id), "verified": verified})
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

func purge(ctx context.Context, db *client) error {
	for _, table := range activityTables {
		if err := db.exec(ctx, "TRUNCATE TABLE flowwatch."+table, nil); err != nil {
			return err
		}
	}
	return nil
}
