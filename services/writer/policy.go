package main

import (
	"context"
	"errors"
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
	rows, err := query[policy](ctx, db, `SELECT revision, enabled, toUnixTimestamp64Milli(enabled_since) AS since, raw_hours, hourly_days, daily_days
		FROM flowwatch.policy ORDER BY revision DESC LIMIT 1`, nil)
	if err != nil || len(rows) == 0 {
		return policy{}, err
	}
	return rows[0], nil
}

func savePolicy(ctx context.Context, db *client, p policy, now time.Time) error {
	current, err := loadPolicy(ctx, db)
	if err != nil {
		return err
	}
	return db.exec(ctx, `INSERT INTO flowwatch.policy SELECT {revision:UInt64}, {enabled:Bool}, fromUnixTimestamp64Milli({since:Int64}, 'UTC'),
		{raw:UInt8}, {hourly:UInt8}, {daily:UInt8}`, params{
		"revision": max(uint64(now.UnixNano()), current.Revision+1), "enabled": p.Enabled, "since": p.SinceMilli,
		"raw": p.RawHours, "hourly": p.HourlyDays, "daily": p.DailyDays})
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

func purge(ctx context.Context, db *client) error {
	for _, table := range []string{"events", "hourly", "daily", "expiry"} {
		if err := db.exec(ctx, "TRUNCATE TABLE flowwatch."+table, nil); err != nil {
			return err
		}
	}
	return nil
}
