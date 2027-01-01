// Package scene is test support. It plays one synthetic day, here and in api/alerts. It ends at 14:00 UTC, moved by a shift.
package scene

import (
	"fmt"
	"time"

	"github.com/StealthCat/FlowWatch/services/alerts"
)

func At(h, m int) time.Time { return time.Date(2026, 12, 1, h, m, 0, 0, time.UTC) }
func ID(n int) string       { return fmt.Sprintf("%032x", n) }

func Window(end time.Time, invalid uint64) alerts.Window {
	return alerts.Window{End: end, Seconds: 60, Datagrams: 200, Records: 7000, Invalid: invalid}
}

func in(t, from, to time.Time) bool { return t.After(from) && !t.After(to) }

// Windows are one minute long. Source 1 has a gap and a decode burst, 2 goes silent,
// 3 has a spike and 4 is new and then in maintenance.
func Windows(source int, shift time.Duration) (out []alerts.Window) {
	for t := At(14, 0).Add(-24*time.Hour + time.Minute); !t.After(At(14, 0)); t = t.Add(time.Minute) {
		w := Window(t, 1)
		switch source {
		case 1:
			if in(t, At(3, 0), At(3, 30)) {
				continue
			}
			if in(t, At(9, 0), At(9, 8)) {
				w.Invalid = 16
			}
			if in(t, At(13, 30), At(14, 0)) {
				w.Invalid, w.MissingTemplate = 10, 40
			}
		case 2:
			if t.After(At(13, 20)) {
				continue
			}
			if in(t, At(10, 0), At(10, 20)) {
				w.Invalid = 60
			}
		case 3:
			w.Epoch, w.Invalid = 1, 0
			if in(t, At(12, 40), At(12, 50)) {
				w.Records, w.Datagrams = 35000, 1000
			}
		case 4:
			w.Epoch, w.Invalid = 1, 0
			if !in(t, At(12, 30), At(13, 0)) {
				continue
			}
		}
		w.End = w.End.Add(shift)
		out = append(out, w)
	}
	return
}

// History keeps the windows of all sources by ID.
type History map[string][]alerts.Window

func All(shift time.Duration) History {
	h := History{}
	for n := 1; n <= 4; n++ {
		h[ID(n)] = Windows(n, shift)
	}
	return h
}

func (h History) Read(source string, from, to time.Time) (out []alerts.Window) {
	for _, w := range h[source] {
		if w.End.After(from) && !w.End.After(to) {
			out = append(out, w)
		}
	}
	return
}

// Play feeds every minute in order: windows, then the tick, then whatever the test does at that minute.
func (h History) Play(shift time.Duration, set func(time.Time), observe func(string, alerts.Window), tick func(time.Time), then func(minute time.Time)) {
	next := map[int]int{}
	for now := At(14, 0).Add(-24*time.Hour + time.Minute); !now.After(At(14, 0)); now = now.Add(time.Minute) {
		at := now.Add(shift)
		set(at)
		for n := 1; n <= 4; n++ {
			if ws := h[ID(n)]; next[n] < len(ws) && ws[next[n]].End.Equal(at) {
				observe(ID(n), ws[next[n]])
				next[n]++
			}
		}
		tick(at)
		then(now)
	}
	set(At(14, 0).Add(shift + 20*time.Second))
}
