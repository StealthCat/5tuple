package main

import (
	"testing"
	"time"
)

// expireByDatabase lets the database's own TTL delete an hour, on its real clock. The
// rows are put back with an expiry two seconds away, as if their time had come.
func (s *server) expireByDatabase(hour time.Time) {
	s.t.Helper()
	where := " WHERE hour = toDateTime('" + dateTime(hour) + "', 'UTC')"
	s.exec("CREATE OR REPLACE TABLE flowwatch.test_copy ENGINE = Memory AS SELECT * FROM flowwatch.events" + where)
	s.exec("ALTER TABLE flowwatch.events DROP PARTITION ID '" + s.value("test_admin", "SELECT toUnixTimestamp('"+dateTime(hour)+"', 'UTC')") + "'")
	s.exec("INSERT INTO flowwatch.events SELECT * REPLACE (now() + 2 AS expires_at) FROM flowwatch.test_copy")
	s.exec("DROP TABLE flowwatch.test_copy SYNC")
	s.expect("test_admin", "SELECT count() > 0 FROM flowwatch.events"+where, "1")
	time.Sleep(3 * time.Second)
	s.exec("OPTIMIZE TABLE flowwatch.events")
	s.expect("test_admin", "SELECT count() FROM flowwatch.events"+where, "0")
}

// Maintenance is down while an hour expires, and the database deletes it alone. A
// conflicting delivery from another hour must not take the place of the first one: not
// while maintenance is down, and not when it returns and recalculates everything.
func TestOutageThroughExpiry(t *testing.T) {
	const flows = "SELECT count(), sum(bytes_delta) FROM flowwatch.live_flows"
	for _, c := range []struct {
		name     string
		lateLast bool // the conflicting delivery comes after maintenance has stopped
	}{{"conflict known before the outage", false}, {"conflict arrives during the outage", true}} {
		t.Run(c.name, func(t *testing.T) {
			s := startServer(t)
			s.setUp()
			now := time.Now().UTC()
			hour := now.Truncate(time.Hour)
			first, second := hour.Add(-3*time.Hour), hour.Add(-time.Hour)
			s.enable(keep, now.Add(-24*time.Hour))
			s.maintain(s.maintainer(now))

			// The same replay key in two observation hours, and an unrelated event.
			winner, loser, other := deadlineFlow(100, first, second), deadlineFlow(100, second, second), deadlineFlow(1, second, second)
			loser = replaceBytes(loser, "999")
			s.store(now, winner)
			s.store(now, other)
			if !c.lateLast {
				s.store(now, loser)
			}
			s.maintain(s.maintainer(now))
			s.expect("test_read_flows", flows, "2\t101")
			s.expect("test_read_totals", hourlyTotals, "2\t2\t101")
			s.expect("test_read_totals", dailyTotals, "2\t2\t101")

			// Maintenance stops here. The writer goes on for up to five minutes.
			if c.lateLast {
				s.store(now, loser)
			}
			s.expireByDatabase(first)
			s.expect("test_read_flows", flows, "1\t1")
			s.expect("test_read_totals", hourlyTotals, "2\t2\t101")

			// It returns after the deadline, as a new process, more than once.
			back := first.Add(24*time.Hour + 10*time.Minute)
			for range 3 {
				s.maintain(s.maintainer(back))
				s.expect("test_admin", "SELECT count(), sum(bytes_delta) FROM flowwatch.events FINAL", "1\t1")
				s.expect("test_read_flows", flows, "1\t1")
				s.expect("test_read_totals", hourlyTotals, "2\t2\t101")
				s.expect("test_read_totals", dailyTotals, "2\t2\t101")
				s.store(back, loser) // and the sender tries again
			}
		})
	}
}

func replaceBytes(line, bytes string) string {
	return bytesField.ReplaceAllString(line, `"bytes_delta":"`+bytes+`"`)
}
