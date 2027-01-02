package read

import (
	"context"
	"io"
	"strconv"
	"strings"
	"time"
)

// The definer view exposes limits only. LIMIT 2 makes duplicate policy
// answers distinguishable from the required singleton.
const selectPolicy = "SELECT toUInt8(enabled), raw_hours, cutoff_utc, revision FROM flowwatch.read_policy LIMIT 2 FORMAT TabSeparated"

// DetailRevision must read the independent durable authorization on every
// invocation. Return zero or an error on withdrawal or unverifiable state.
type DetailRevision func(context.Context) (uint64, error)

func (c *ClickHouse) verified(ctx context.Context, expected uint64) bool {
	if c.Revision == nil {
		return false
	}
	rev, err := c.Revision(ctx)
	return err == nil && ctx.Err() == nil && rev != 0 && (expected == 0 || rev == expected)
}

type detailPolicy struct {
	revision  uint64
	enabled   bool
	retention time.Duration
	floor     time.Time // first UTC hour that may still be read
}

func (c *ClickHouse) policy(ctx context.Context) (detailPolicy, error) {
	res, err := c.post(ctx, selectPolicy, nil, 0)
	if err != nil {
		return detailPolicy{}, err
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, 128))
	if err != nil || len(b) == 128 || len(b) == 0 || b[len(b)-1] != '\n' {
		return detailPolicy{}, unavailable
	}
	p, err := parsePolicy(string(b[:len(b)-1]), c.retention, time.Now().UTC())
	if err == nil && p.enabled && !c.verified(ctx, p.revision) {
		return detailPolicy{}, unavailable
	}
	return p, err
}

func parsePolicy(line string, configured time.Duration, now time.Time) (detailPolicy, error) {
	fields := strings.Split(line, "\t")
	if len(fields) != 4 {
		return detailPolicy{}, unavailable
	}
	hours, e := strconv.ParseUint(fields[1], 10, 8)
	seconds, f := strconv.ParseUint(fields[2], 10, 32)
	revision, g := strconv.ParseUint(fields[3], 10, 64)
	if e != nil || f != nil || g != nil || revision == 0 {
		return detailPolicy{}, unavailable
	}
	if fields[0] == "0" {
		return detailPolicy{}, nil
	}
	if fields[0] != "1" || hours < 2 || hours > 24 {
		return detailPolicy{}, unavailable
	}
	stored := time.Duration(hours) * time.Hour
	cutoff := time.Unix(int64(seconds), 0).UTC()
	// A stale or implausible policy must not advertise available detail.
	if cutoff.Before(now.Add(-stored-30*time.Second)) || cutoff.After(now.Add(30*time.Second)) {
		return detailPolicy{}, unavailable
	}
	retention := min(configured, stored)
	if local := now.Add(-retention); local.After(cutoff) {
		cutoff = local
	}
	return detailPolicy{revision, true, retention, cutoff.Truncate(time.Hour).Add(time.Hour)}, nil
}
