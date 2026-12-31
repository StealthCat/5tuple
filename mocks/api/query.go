package main

import (
	"cmp"
	"math/big"
	"net/netip"
	"slices"
	"strconv"
	"time"

	contract "github.com/StealthCat/FlowWatch/contracts/api"
)

type object = map[string]any

// store is one scenario at one moment. It holds no state, so a cursor only needs to pin the moment.
type store struct {
	scenario string
	now      time.Time // decides what has arrived; pinned by a cursor
	clock    time.Time // decides what has expired; never pinned
}

func (s store) newest() time.Time {
	t := s.now.Truncate(minute)
	if s.scenario == "stale" {
		t = t.Add(-3 * time.Hour)
	}
	return t
}

// why returns "" when the window starting at t is stored, else the reason it is not.
func (s store) why(t time.Time, retained time.Duration) string {
	switch {
	case !t.After(s.clock.Add(-retained)):
		return "expired"
	case s.scenario == "empty":
		return "missing"
	case !t.Before(s.newest()):
		return "not_yet"
	case s.scenario == "gaps" && t.Minute() >= 48 && t.Minute() < 52:
		return "missing"
	}
	return ""
}

// lost reports whether data that this snapshot had in the range has expired since.
func (s store) lost(r span, retained time.Duration) (lost bool) {
	before := store{s.scenario, s.now, s.now}
	r.minutes(func(t time.Time) {
		lost = lost || before.why(t, retained) == "" && s.why(t, retained) != ""
	})
	return lost
}

func (s store) flows(t time.Time) []flow { return flowsIn(t, s.scenario == "large-counters") }

type span struct {
	From time.Time `json:"from_utc"`
	To   time.Time `json:"to_utc"`
}

func (r span) json() object { return object{"from_utc": utc(r.From), "to_utc": utc(r.To)} }

// minutes visits every minute that touches the range.
func (r span) minutes(visit func(time.Time)) {
	for t := r.From.Truncate(minute); t.Before(r.To); t = t.Add(minute) {
		visit(t)
	}
}

func (s store) coverage(r span, retained time.Duration, detail bool) object {
	type gap struct {
		start, end time.Time
		reason     string
	}
	var gaps []gap
	stored := false
	r.minutes(func(t time.Time) {
		reason := s.why(t, retained)
		if reason == "" {
			stored = true
			return
		}
		start, end := t, t.Add(minute)
		if start.Before(r.From) {
			start = r.From
		}
		if end.After(r.To) {
			end = r.To
		}
		if n := len(gaps); n > 0 && gaps[n-1].end.Equal(start) && gaps[n-1].reason == reason {
			gaps[n-1].end = end
		} else {
			gaps = append(gaps, gap{start, end, reason})
		}
	})
	reasons, list := []string{}, []object{}
	for _, g := range gaps {
		if !slices.Contains(reasons, g.reason) {
			reasons = append(reasons, g.reason)
		}
		if len(list) < 1000 {
			list = append(list, object{"source_id": sourceID, "start_utc": utc(g.start), "end_utc": utc(g.end), "reason": g.reason})
		}
	}
	if detail && stored && s.scenario == "gaps" {
		reasons = append(reasons, "detail_loss")
	}
	state := "complete"
	if !stored {
		state = "none"
	} else if len(reasons) > 0 {
		state = "partial"
	}
	return object{"state": state, "reasons": reasons, "gaps": list, "gaps_truncated": len(gaps) > len(list)}
}

func (s store) freshness() object {
	if s.scenario == "empty" {
		return object{"state": "empty", "newest_window_end_utc": nil, "last_receipt_utc": nil, "lag_seconds": nil, "stale_after_seconds": 180}
	}
	end := s.newest()
	receipt := end
	for len(s.flows(receipt.Add(-minute))) == 0 || s.why(receipt.Add(-minute), summaryRetained) != "" {
		receipt = receipt.Add(-minute)
	}
	lag, state := s.now.Sub(end).Seconds(), "fresh"
	if lag > 180 {
		state = "stale"
	}
	return object{"state": state, "newest_window_end_utc": utc(end), "last_receipt_utc": utc(receipt), "lag_seconds": lag, "stale_after_seconds": 180}
}

func (s store) status() object {
	caps := object{}
	set := func(state string, names ...string) {
		for _, n := range names {
			caps[n] = state
		}
	}
	detail := []string{"rankings", "flows", "entities", "identity"}
	set("available", append(detail, "summary_windows")...)
	set("disabled", "export")
	var retained any = int(detailRetained.Seconds())
	switch s.scenario {
	case "aggregate":
		set("disabled", detail...)
		retained = nil
	case "viewer":
		set("not_permitted", append(detail, "export")...)
		retained = nil
	case "error":
		set("unavailable", append(detail, "summary_windows")...)
	}
	return object{"now_utc": utc(s.now), "capabilities": caps, "freshness": s.freshness(),
		"sources":   []object{{"source_id": sourceID, "freshness": s.freshness()}},
		"retention": object{"summary_seconds": int(summaryRetained.Seconds()), "detail_seconds": retained},
		"limits": object{"summary_range_seconds": 2592000, "detail_range_seconds": 86400, "windows_page": 5000,
			"flows_page": 200, "rankings": 100}}
}

type request struct {
	Range    span
	SourceID *string `json:"source_id"`
	Bucket   int     `json:"bucket_seconds"`
	Limit    int
	Cursor   string
	Order    string `json:"order_by"`

	Dimension string
	Filter    filter
	Entity    struct{ Value string }
}

func (s store) windows(q request, offset int) (object, int) {
	type row struct {
		start, end time.Time
		windows    int
		counts     counts
	}
	var rows []*row
	total, windows := newCounts(), 0
	coverage := s.coverage(q.Range, summaryRetained, false)
	if q.SourceID != nil && *q.SourceID != sourceID {
		coverage = store{"empty", s.now, s.clock}.coverage(q.Range, summaryRetained, false)
		coverage["gaps"] = []object{} // nothing is known about this source, not even that it exists
	} else {
		q.Range.minutes(func(t time.Time) {
			// A window belongs to the range that holds its start.
			if t.Before(q.Range.From) || s.why(t, summaryRetained) != "" {
				return
			}
			start, end := t, t.Add(minute)
			if q.Bucket > 0 {
				start = t.Truncate(time.Duration(q.Bucket) * time.Second)
				end = start.Add(time.Duration(q.Bucket) * time.Second)
			}
			if n := len(rows); n == 0 || !rows[n-1].start.Equal(start) {
				rows = append(rows, &row{start: start, end: end, counts: newCounts()})
			}
			flows := s.flows(t)
			last := rows[len(rows)-1]
			last.windows++
			last.counts.summarize(t, flows)
			total.summarize(t, flows)
			windows++
		})
	}
	page, next := paginate(rows, offset, q.Limit)
	list := []object{}
	for _, r := range page {
		list = append(list, object{"source_id": sourceID, "start_utc": utc(r.start), "end_utc": utc(r.end), "windows": r.windows,
			"covered_seconds": 60 * r.windows, "counts": r.counts.json()})
	}
	return object{"range": q.Range.json(), "rows": list, "coverage": coverage, "freshness": s.freshness(),
		"totals": object{"windows": windows, "covered_seconds": 60 * windows, "counts": total.json()}}, next
}

// paginate returns the page and the next offset, or 0 at the end.
func paginate[T any](list []T, offset, limit int) ([]T, int) {
	offset = min(offset, len(list))
	end := min(offset+limit, len(list))
	if end == len(list) {
		return list[offset:], 0
	}
	return list[offset:end], end
}

type filter struct {
	Address   []string
	Src       []string `json:"src_addr"`
	Dst       []string `json:"dst_addr"`
	Family    []int
	Protocol  []uint64
	Port      []uint64
	SrcPort   []uint64 `json:"src_port"`
	DstPort   []uint64 `json:"dst_port"`
	Interface []uint64
	VLAN      []uint64
	Direction []string
}

func (q filter) match(f flow) bool {
	addr := func(want []string, got ...netip.Addr) bool {
		return want == nil || slices.ContainsFunc(want, func(s string) bool {
			p, err := contract.ParsePrefix(s)
			return err == nil && slices.ContainsFunc(got, p.Contains)
		})
	}
	number := func(want []uint64, got ...value) bool {
		return want == nil || slices.ContainsFunc(got, func(v value) bool { return v.state == observed && slices.Contains(want, v.n) })
	}
	family := 4
	if f.src.Is6() {
		family = 6
	}
	return addr(q.Address, f.src, f.dst) && addr(q.Src, f.src) && addr(q.Dst, f.dst) &&
		(q.Family == nil || slices.Contains(q.Family, family)) && number(q.Protocol, is(f.proto)) &&
		number(q.Port, f.sport, f.dport) && number(q.SrcPort, f.sport) && number(q.DstPort, f.dport) &&
		number(q.Interface, f.in, f.out) && number(q.VLAN, f.vin, f.vout) &&
		(q.Direction == nil || slices.Contains(q.Direction, f.direction))
}

func (s store) matching(r span, q filter) (out []flow) {
	r.minutes(func(t time.Time) {
		if s.why(t, detailRetained) != "" {
			return
		}
		for _, f := range s.flows(t) {
			if !f.at.Before(r.From) && f.at.Before(r.To) && q.match(f) {
				out = append(out, f)
			}
		}
	})
	return out
}

// totals sums only what was reported, and says how many records reported it.
type totals struct {
	records, evidence int
	bytes, packets    measure
}

type measure struct {
	sum      big.Int
	reported int
}

func (m *measure) add(v value) {
	if v.state == observed {
		m.reported++
		m.sum.Add(&m.sum, new(big.Int).SetUint64(v.n))
	}
}

func (m *measure) json() object {
	var sum any
	if m.reported > 0 {
		sum = m.sum.String()
	}
	return object{"value": sum, "reported_records": strconv.Itoa(m.reported)}
}

func (t *totals) add(f flow) {
	t.records++
	t.bytes.add(f.bytes)
	t.packets.add(f.pkts)
	if f.sampled {
		t.evidence++
	}
}

func (t *totals) json() object {
	return object{"records": strconv.Itoa(t.records), "bytes": t.bytes.json(), "packets": t.packets.json()}
}

func (t *totals) sampling() object {
	state := "mixed"
	switch {
	case t.records == 0:
		state = "none"
	case t.evidence == 0:
		state = "unresolved"
	case t.evidence == t.records:
		state = "reported"
	}
	return object{"state": state, "records_with_evidence": strconv.Itoa(t.evidence)}
}

func (s store) list(q request, offset int) (object, int) {
	flows := s.matching(q.Range, q.Filter)
	var sum totals
	for _, f := range flows {
		sum.add(f)
	}
	slices.SortFunc(flows, func(a, b flow) int {
		order := 0
		switch q.Order {
		case "bytes":
			order = descending(a.bytes, b.bytes)
		case "packets":
			order = descending(a.pkts, b.pkts)
		default:
			order = b.at.Compare(a.at)
		}
		return cmp.Or(order, cmp.Compare(a.id, b.id))
	})
	page, next := paginate(flows, offset, q.Limit)
	rows := []object{}
	for _, f := range page {
		rows = append(rows, object{"id": f.id, "observed_utc": utc(f.at), "observed_from": f.from, "received_utc": utc(f.received),
			"source_id": sourceID, "flow": f.json()})
	}
	return object{"range": q.Range.json(), "flows": rows, "totals": sum.json(), "sampling": sum.sampling(),
		"coverage": s.coverage(q.Range, detailRetained, true), "freshness": s.freshness()}, next
}

// descending puts missing values last.
func descending(a, b value) int {
	if (a.state == observed) != (b.state == observed) {
		if a.state == observed {
			return -1
		}
		return 1
	}
	return cmp.Compare(b.n, a.n)
}

type key struct {
	addr netip.Addr
	n    uint64
}

func (k key) json() any {
	if k.addr.IsValid() {
		return k.addr.String()
	}
	return k.n
}

type side struct{ key, peer key }

func sides(f flow, dimension string) (out []side) {
	src, dst := key{addr: f.src}, key{addr: f.dst}
	number := func(list ...value) {
		for _, v := range list {
			if s := (side{key: key{n: v.n}}); v.state == observed && !slices.Contains(out, s) {
				out = append(out, s)
			}
		}
	}
	switch dimension {
	case "address":
		out = []side{{src, dst}, {dst, src}}
	case "src_addr":
		out = []side{{src, dst}}
	case "dst_addr":
		out = []side{{dst, src}}
	case "protocol":
		number(is(f.proto))
	case "dst_port":
		number(f.dport)
	case "interface":
		number(f.in, f.out)
	case "vlan":
		number(f.vin, f.vout)
	}
	return out
}

func (s store) rankings(q request) object {
	type item struct {
		key    key
		totals totals
		peers  map[key]bool
		last   time.Time
	}
	items := map[key]*item{}
	var all totals
	without := 0
	for _, f := range s.matching(q.Range, q.Filter) {
		all.add(f)
		list := sides(f, q.Dimension)
		if len(list) == 0 {
			without++
		}
		for _, x := range list {
			it := items[x.key]
			if it == nil {
				it = &item{key: x.key, peers: map[key]bool{}}
				items[x.key] = it
			}
			it.totals.add(f)
			it.peers[x.peer] = true
			if f.at.After(it.last) {
				it.last = f.at
			}
		}
	}
	list := make([]*item, 0, len(items))
	for _, it := range items {
		list = append(list, it)
	}
	big := func(a, b *measure) int {
		if (a.reported > 0) != (b.reported > 0) {
			return cmp.Compare(min(b.reported, 1), min(a.reported, 1))
		}
		return b.sum.Cmp(&a.sum)
	}
	slices.SortFunc(list, func(a, b *item) int {
		order := 0
		switch q.Order {
		case "bytes":
			order = big(&a.totals.bytes, &b.totals.bytes)
		case "packets":
			order = big(&a.totals.packets, &b.totals.packets)
		case "peers":
			order = cmp.Compare(len(b.peers), len(a.peers))
		case "last_seen":
			order = b.last.Compare(a.last)
		default:
			order = cmp.Compare(b.totals.records, a.totals.records)
		}
		return cmp.Or(order, a.key.addr.Compare(b.key.addr), cmp.Compare(a.key.n, b.key.n))
	})
	page, _ := paginate(list, 0, q.Limit)
	rows := []object{}
	for _, it := range page {
		var peers any
		if it.key.addr.IsValid() {
			peers = strconv.Itoa(len(it.peers))
		}
		rows = append(rows, object{"key": it.key.json(), "totals": it.totals.json(), "peers": peers, "last_seen_utc": utc(it.last)})
	}
	return object{"range": q.Range.json(), "dimension": q.Dimension, "items": rows, "total_keys": strconv.Itoa(len(list)),
		"totals": all.json(), "without_key": strconv.Itoa(without), "sampling": all.sampling(),
		"coverage": s.coverage(q.Range, detailRetained, true), "freshness": s.freshness()}
}

func (s store) entity(q request) object {
	addr := netip.MustParseAddr(q.Entity.Value) // the contract check has already parsed it
	size := time.Duration(q.Bucket) * time.Second
	type bucket struct{ source, destination totals }
	buckets := map[time.Time]*bucket{}
	var starts []time.Time
	q.Range.minutes(func(t time.Time) {
		if start := t.Truncate(size); s.why(t, detailRetained) == "" && buckets[start] == nil {
			buckets[start] = &bucket{}
			starts = append(starts, start)
		}
	})
	var all bucket
	var both totals
	var first, last any
	var lastAt, firstAt time.Time
	for _, f := range s.matching(q.Range, filter{Address: []string{addr.String()}}) {
		b := buckets[f.at.Truncate(size)]
		both.add(f)
		if f.src == addr {
			b.source.add(f)
			all.source.add(f)
		}
		if f.dst == addr {
			b.destination.add(f)
			all.destination.add(f)
		}
		if first == nil || f.at.Before(firstAt) {
			firstAt, first = f.at, utc(f.at)
		}
		if last == nil || f.at.After(lastAt) {
			lastAt, last = f.at, utc(f.at)
		}
	}
	series := []object{}
	for _, t := range starts {
		series = append(series, object{"start_utc": utc(t), "end_utc": utc(t.Add(size)),
			"as_source": buckets[t].source.json(), "as_destination": buckets[t].destination.json()})
	}
	family := 4
	if addr.Is6() {
		family = 6
	}
	return object{"range": q.Range.json(), "entity": object{"kind": "address", "value": addr.String(), "family": family},
		"identity": s.identity(addr), "first_seen_utc": first, "last_seen_utc": last,
		"as_source": all.source.json(), "as_destination": all.destination.json(), "series": series, "bucket_seconds": q.Bucket,
		"sampling": both.sampling(), "coverage": s.coverage(q.Range, detailRetained, true), "freshness": s.freshness()}
}

func (s store) identity(a netip.Addr) object {
	day := s.now.Truncate(24 * time.Hour)
	name := func(name, evidence, confidence string) object {
		return object{"name": name, "evidence": evidence, "confidence": confidence, "valid_from_utc": utc(day), "valid_to_utc": nil}
	}
	switch a {
	case hosts4[0]:
		return object{"state": "resolved", "names": []object{name("studio-mac.invalid", "dhcp", "high")}}
	case hosts4[1]:
		return object{"state": "conflict", "names": []object{name("media-server.invalid", "dhcp", "medium"), name("old-printer.invalid", "ptr", "low")}}
	}
	return object{"state": "none", "names": []object{}}
}
