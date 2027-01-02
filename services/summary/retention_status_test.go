package summary

import (
	"testing"
	"time"
)

func TestStatusEffectivePolicy(t *testing.T) {
	s, c, path := newStore(t, week)
	check := func(retention time.Duration, cutoff time.Time) {
		t.Helper()
		got, err := s.Status(ctx, src)
		if err != nil || got.Windows != 0 || got.Retention != retention || !got.Cutoff.Equal(cutoff) || got.Cutoff.Location() != time.UTC {
			t.Fatal("wrong policy on empty store", err)
		}
	}
	check(week.Retention, noon.Add(-week.Retention))
	short := Policy{Retention: time.Hour, MaxWindows: 100}
	s = reopen(t, s, c, path, short)
	check(time.Hour, noon.Add(-time.Hour))
	if _, err := s.Clean(ctx, 15*time.Minute); err != nil {
		t.Fatal(err)
	}
	s = reopen(t, s, c, path, week)
	check(week.Retention, noon.Add(-45*time.Minute))
}
