package inbox

import (
	"bytes"
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/StealthCat/FlowWatch/features/alerts/scene"
	"github.com/StealthCat/FlowWatch/services/alerts"
)

const fixtures = "../../dashboard/features/alerts/tests/fixtures.js"

func rules() []Rule {
	rule := func(n, source int, k alerts.Kind, limit float64, hold time.Duration) Rule {
		return Rule{ID: id(n), Source: id(source), Kind: k, Threshold: limit, Hold: hold, Enabled: true, Start: at(14, 0).Add(-24 * time.Hour)}
	}
	out := []Rule{rule(0xa1, 1, alerts.Decode, .2, 10*time.Minute), rule(0xa2, 1, alerts.Volume, 3, 5*time.Minute), rule(0xb1, 2, alerts.Stall, 180, 5*time.Minute),
		rule(0xb2, 2, alerts.Decode, .2, 10*time.Minute), rule(0xc1, 3, alerts.Volume, 3, 5*time.Minute), rule(0xd1, 4, alerts.Stall, 180, 5*time.Minute), rule(0xd2, 4, alerts.Volume, 3, 5*time.Minute)}
	out[2].Severity = "critical"
	out[5].Start, out[6].Start = at(12, 30), at(12, 30) // source 4 is new
	return out
}

func play(t testing.TB) *lab {
	l := setup(t, at(0, 0), rules()...)
	l.windows = scene.All(0)
	l.windows.Play(0, l.set, l.s.Observe, l.s.Tick, func(now time.Time) {
		switch now {
		case at(13, 0):
			rev := l.list().Rules[5].QuietRev
			l.send(l.admin, "POST", "/api/alerts/maintenance", obj{"source_id": id(4), "revision": rev, "until_utc": "2026-12-01T15:00:00Z"}, 200)
		case at(13, 41):
			for _, i := range l.list().Incidents {
				if i.Kind == alerts.Stall {
					l.send(l.admin, "POST", "/api/alerts/actions", ack(i), 200)
				}
			}
		}
	})
	return l
}

// TestFixtures keeps the page's synthetic data equal to what the real routes return.
// Set UPDATE_FIXTURES=1 to write it again.
func TestFixtures(t *testing.T) {
	l := play(t)
	var list, previews = json.RawMessage(l.send(l.admin, "GET", "/api/alerts", nil, 200).Body.Bytes()), map[string]json.RawMessage{}
	limit := map[alerts.Kind][]float64{alerts.Decode: {.05, .1, .2, .5}, alerts.Stall: {180, 300, 600, 1800}, alerts.Volume: {2, 3, 5, 10}}
	for _, r := range l.s.rules {
		for _, v := range limit[r.Kind] {
			for _, hold := range []int{0, 300, 600, 1800} {
				key, _ := json.Marshal([]any{r.ID, v, hold})
				previews[string(key)] = l.send(l.admin, "POST", "/api/alerts/preview", obj{"rule_id": r.ID, "threshold": v, "hold_seconds": hold}, 200).Body.Bytes()
			}
		}
	}
	b, err := json.Marshal(obj{"list": list, "previews": previews})
	must(t, err)
	want := append([]byte("// Recorded from the alert service by features/alerts/page_test.go. Synthetic. Do not edit.\nconst ALERT_FIXTURES = "), b...)
	want = append(want, ";\nif (typeof module !== 'undefined') module.exports = ALERT_FIXTURES;\n"...)
	if os.Getenv("UPDATE_FIXTURES") != "" {
		must(t, os.WriteFile(fixtures, want, 0o644))
	}
	got, err := os.ReadFile(fixtures)
	must(t, err)
	if !bytes.Equal(got, want) {
		t.Fatal("the page fixtures no longer match the service. Run again with UPDATE_FIXTURES=1")
	}
}

// Every reason for which #39 cannot judge must be known here and explained on the page.
func TestReasonsAreExplained(t *testing.T) {
	rules, err := os.ReadFile("../../services/alerts/rules.go")
	must(t, err)
	page, err := os.ReadFile("../../dashboard/features/alerts/model.js")
	must(t, err)
	found := 0
	for _, m := range regexp.MustCompile(`(?:suppress\(|return |Reason: )"([a-z ]+)"`).FindAllSubmatch(rules, -1) {
		reason := string(m[1])
		if reason == "cooldown" {
			continue
		}
		found++
		if !unusable[reason] || !strings.Contains(string(page), "'"+reason+"'") {
			t.Error(reason)
		}
	}
	if found < len(unusable) {
		t.Fatal("found only", found)
	}
}

// Every reason for suspended evaluation must be explained on the page too.
func TestSuspensionsAreExplained(t *testing.T) {
	page, err := os.ReadFile("../../dashboard/features/alerts/model.js")
	must(t, err)
	for _, reason := range []string{StateMissing, StateDamaged, StateIncompatible, StateUnsafe, StateInUse, StateAhead, StateUnwritable, StateReplaced, StateUnconfirmed, HistoryFailed} {
		if !strings.Contains(string(page), reason+": '") {
			t.Error(reason)
		}
	}
}
