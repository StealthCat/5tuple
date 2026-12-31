// Package summary keeps a bounded local history of FlowWatch summary v1 windows.
package summary

import (
	"encoding/json"
	"math"
	"math/big"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Fields are the summary v1 counts, in the order used by Counts.
var Fields = [...]string{"datagrams", "rejected", "invalid", "missing_template", "templates", "options",
	"records", "ipv4", "ipv6", "vlan", "interfaces", "sampling", "octets"}

const (
	datagrams = iota
	rejected
	invalid
	missingTemplate
	templates
	options
	records
	ipv4
	ipv6
	vlan
	interfaces
	sampling
	octets
)

// Counts holds one exact value for each entry in Fields.
type Counts [len(Fields)]uint64

// Window is one collector window. Seconds is exactly what the collector measured.
type Window struct {
	End     time.Time
	Seconds float64
	Counts  Counts
}

// Start is End minus the measured duration.
func (w Window) Start() time.Time { return w.End.Add(-w.duration()) }

func (w Window) duration() time.Duration {
	return time.Duration(math.Round(w.Seconds * float64(time.Second)))
}

// Inconsistent reports counts that contradict their definitions, which points to a producer bug.
func (w Window) Inconsistent() bool {
	c := w.Counts
	for _, i := range []int{ipv4, ipv6, vlan, interfaces} {
		if c[i] > c[records] {
			return true
		}
	}
	sum := func(a, b uint64) *big.Int {
		x := new(big.Int).SetUint64(a)
		return x.Add(x, new(big.Int).SetUint64(b))
	}
	total := new(big.Int).SetUint64(c[datagrams])
	return new(big.Int).SetUint64(c[sampling]).Cmp(sum(c[records], c[options])) > 0 ||
		sum(c[rejected], c[invalid]).Cmp(total) > 0 || sum(c[rejected], c[missingTemplate]).Cmp(total) > 0
}

// Reason is a fixed code for a line or window that was not stored. It never contains input.
type Reason string

func (r Reason) Error() string { return string(r) }

const (
	TooLong       Reason = "too_long"
	NotJSON       Reason = "not_json"
	Truncated     Reason = "truncated"
	NotObject     Reason = "not_an_object"
	WrongSchema   Reason = "unsupported_schema"
	MissingField  Reason = "missing_field"
	BadTime       Reason = "invalid_time"
	BadDuration   Reason = "invalid_duration"
	BadCount      Reason = "invalid_count"
	Expired       Reason = "expired"
	Future        Reason = "future"
	Conflict      Reason = "conflict"
	Duplicate     Reason = "duplicate"
	Evicted       Reason = "evicted"
	Dropped       Reason = "dropped"
	Contradictory Reason = "inconsistent"
)

// Reasons lists every code, for reports. Inconsistent windows are stored; the rest are not.
var Reasons = []Reason{TooLong, NotJSON, Truncated, NotObject, WrongSchema, MissingField, BadTime, BadDuration, BadCount,
	Expired, Future, Conflict, Duplicate, Evicted, Dropped, Contradictory}

// maxWindow is far above the collector's one-hour limit. Longer values are corrupt.
const maxWindow = 24 * time.Hour

var utcTime = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}([.][0-9]+)?(Z|[+-]00:00)$`)

// Parse reads one summary v1 line. The error is always a Reason.
func Parse(line []byte) (Window, error) {
	var w Window
	// A map keeps key matching exact. A struct would also accept "Records".
	var row map[string]json.RawMessage
	if err := json.Unmarshal(line, &row); err != nil {
		if json.Valid(line) {
			return w, NotObject
		}
		return w, NotJSON
	}
	if row == nil {
		return w, NotObject
	}
	schema, ok := row["schema"]
	if !ok {
		return w, MissingField
	}
	if string(schema) != "1" {
		return w, WrongSchema
	}
	for _, k := range append([]string{"end_utc", "seconds"}, Fields[:]...) {
		if _, ok := row[k]; !ok {
			return w, MissingField
		}
	}
	var end string
	if json.Unmarshal(row["end_utc"], &end) != nil {
		return w, BadTime
	}
	end = strings.ToUpper(end)
	if !utcTime.MatchString(end) {
		return w, BadTime
	}
	t, err := time.Parse(time.RFC3339Nano, end)
	if err != nil || t.Year() < 1970 || t.Year() > 2200 {
		return w, BadTime
	}
	w.End = t.UTC()
	w.Seconds, err = strconv.ParseFloat(string(row["seconds"]), 64)
	if err != nil || !(w.Seconds > 0) || w.Seconds > maxWindow.Seconds() {
		return w, BadDuration
	}
	for i, k := range Fields {
		if w.Counts[i], err = strconv.ParseUint(string(row[k]), 10, 64); err != nil {
			return w, BadCount
		}
	}
	return w, nil
}
