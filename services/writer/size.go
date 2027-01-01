package main

import (
	"errors"
	"fmt"
	"io"
)

type sizing struct {
	RecordsPerSecond, PeakFactor, RawBytes, RollupBytes float64
	Series                                              int
	policy                                              policy
}

const (
	mergeRoom  = 2    // merges write a new copy before removing the old one
	freeSpace  = 0.10 // the database refuses events below this share of free space
	serverBase = 2e9  // the server's own files, logs and working space
)

func (s sizing) disk() (raw, totals, disk float64) {
	raw = s.RecordsPerSecond * 3600 * float64(s.policy.RawHours) * s.RawBytes
	totals = float64(s.Series) * s.RollupBytes * float64(24*s.policy.HourlyDays+s.policy.DailyDays+1)
	return raw, totals, ((raw+totals)*mergeRoom + serverBase) / (1 - freeSpace)
}

func (s sizing) print(w io.Writer) error {
	if err := s.policy.check(); err != nil {
		return err
	}
	if !(s.RecordsPerSecond > 0 && s.PeakFactor >= 1 && s.RawBytes > 0 && s.RollupBytes > 0 && s.Series > 0) {
		return errors.New("-records-per-second and the other values must be positive, and -peak-factor at least 1")
	}
	raw, totals, disk := s.disk()
	_, err := fmt.Fprintf(w, `Raw events      %14.0f rows  %8.2f GB
Hourly, daily   %14d rows  %8.2f GB
Volume to provide                    %8.2f GB
Peak rate       %14.0f records/s
`, s.RecordsPerSecond*3600*float64(s.policy.RawHours), raw/1e9,
		s.Series*(24*s.policy.HourlyDays+s.policy.DailyDays+1), totals/1e9, disk/1e9, s.RecordsPerSecond*s.PeakFactor)
	return err
}
