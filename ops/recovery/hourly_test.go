package recovery

import (
	"bytes"
	"slices"
	"testing"
)

func hourlyFixture(captured string, ends ...string) Manifest {
	m := Manifest{Identity: Identity{1, "source-a", "backup-a", 10}, Captured: captured, Summary: 86400, Detail: 30 * 86400, History: []HourlyLimit{}}
	for i, end := range ends {
		m.Rows = append(m.Rows, Row{"detail", "a", end, uint64(i + 1)})
	}
	return m
}

func checkHours(t *testing.T, m Manifest, at string, log []byte, want ...Row) {
	t.Helper()
	now, err := utc(at)
	must(t, err)
	data := encode(t, m)
	cp := Checkpoint{m.Identity, m.Start + uint64(bytes.Count(log, []byte{'\n'})), digest(data), digest(log)}
	got, err := replay(data, log, cp, now, true)
	must(t, err)
	if !slices.Equal(got, want) {
		t.Errorf("at %s got %v, want %v", at, got, want)
	}
}

func TestHourlyDayBoundary(t *testing.T) {
	m := hourlyFixture("2026-12-31T00:00:00Z", "2026-12-02T00:00:00Z", "2026-12-02T01:00:00Z", "2026-12-31T00:00:00Z")
	checkHours(t, m, "2026-12-31T01:00:00Z", nil, m.Rows[1:]...)
	m.Captured = "2026-12-30T23:00:00Z"
	m.Rows = m.Rows[:2]
	checkHours(t, m, "2026-12-30T23:59:59Z", nil, m.Rows...)
	checkHours(t, m, "2026-12-31T00:00:00Z", nil, m.Rows[1])
}

func TestHourlyPriorLimits(t *testing.T) {
	m := hourlyFixture("2026-12-28T01:00:00Z", "2026-12-26T01:00:00Z", "2026-12-27T01:00:00Z", "2026-12-28T01:00:00Z")
	short := HourlyLimit{3 * 86400, "2026-12-27T00:00:00Z"}
	longer := HourlyLimit{10 * 86400, "2026-12-28T00:00:00Z"}
	m.History = []HourlyLimit{short, longer}
	// A day starting exactly at replacement is covered, the next day isn't.
	checkHours(t, m, "2026-12-29T23:59:59Z", nil, m.Rows[1:]...)
	checkHours(t, m, "2026-12-30T00:00:00Z", nil, m.Rows[2])
	checkHours(t, m, "2026-12-31T01:00:00Z", nil, m.Rows[2])
	now, err := utc("2026-12-31T01:00:00Z")
	must(t, err)
	for name, history := range map[string][]HourlyLimit{
		"null": nil, "reversed": {longer, short}, "future": {{3 * 86400, "2026-12-28T01:00:01Z"}},
		"invalid limit": {{86400, short.Replaced}}, "invalid timestamp": {{short.Seconds, "bad"}},
		"missing": {},
	} {
		m.History = history
		data := encode(t, m)
		if name == "missing" {
			data = bytes.Replace(data, []byte(`"detail_history":[],`), nil, 1)
		}
		cp := Checkpoint{m.Identity, m.Start, digest(data), digest(nil)}
		if _, err := replay(data, nil, cp, now, true); err == nil {
			t.Errorf("accepted %s history", name)
		}
	}
}

func TestHourlyReductionSurvivesExtension(t *testing.T) {
	m := hourlyFixture("2026-12-26T01:00:00Z", "2026-12-25T01:00:00Z", "2026-12-26T01:00:00Z")
	checkHours(t, m, "2026-12-31T01:00:00Z", nil, m.Rows...)
	for _, result := range []string{"complete", "failed"} {
		t.Run(result, func(t *testing.T) {
			var log []byte
			rev := m.Start
			pair := func(at string, days int, outcome string) {
				for _, phase := range []string{"intent", outcome} {
					rev++
					c := Change{m.Identity, rev, at, "detail", "retention", phase, "", days * 86400}
					log = append(append(log, encode(t, c)...), '\n')
				}
			}
			pair("2026-12-27T01:00:00Z", 3, result)
			pair("2026-12-27T01:01:00Z", 30, "complete")
			checkHours(t, m, "2026-12-31T01:00:00Z", log)
			checkHours(t, m, "2026-12-27T23:59:59Z", log, m.Rows...)
			checkHours(t, m, "2026-12-28T00:00:00Z", log, m.Rows[1])
		})
	}
}
