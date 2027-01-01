package read

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"math/big"
	"net/netip"
	"slices"
	"strconv"
	"time"

	"github.com/StealthCat/FlowWatch/services/summary"
)

type value struct {
	known bool
	n     uint64
}

func utc(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

// A raw event proves presence in its observed minute. Without a separate
// writer heartbeat we cannot infer a quiet minute from an empty result.
func (s *service) visibility(r span, rows []flow) (object, []time.Time) {
	seen := map[time.Time]bool{}
	for _, f := range rows {
		seen[f.at.Truncate(time.Minute)] = true
	}
	floor := time.Now().UTC().Add(-s.Detail.retention).Truncate(time.Hour).Add(time.Hour)
	var gaps []summary.Gap
	var minutes []time.Time
	for t := r.From.Truncate(time.Minute); t.Before(r.To); t = t.Add(time.Minute) {
		if seen[t] {
			minutes = append(minutes, t)
			continue
		}
		reason := summary.GapMissing
		if t.Before(floor) {
			reason = summary.GapExpired
		}
		from, to := t, t.Add(time.Minute)
		if from.Before(r.From) {
			from = r.From
		}
		if to.After(r.To) {
			to = r.To
		}
		if n := len(gaps); n > 0 && gaps[n-1].Reason == reason && gaps[n-1].End.Equal(from) {
			gaps[n-1].End = to
		} else {
			gaps = append(gaps, summary.Gap{Start: from, End: to, Reason: reason})
		}
	}
	return coverage(s.Source, gaps, len(rows) > 0), minutes
}

func (s *service) detail(ctx context.Context, op string, q request, rows []flow, p *page, fresh object) (object, error) {
	cover, minutes := s.visibility(q.Range, rows)
	matched := rows[:0]
	for _, f := range rows {
		if f.selected {
			matched = append(matched, f)
		}
	}
	var out object
	switch op {
	case "queryRankings":
		out = rankings(q, matched)
	case "queryEntity":
		out = entity(q, matched, minutes)
	case "queryFlows":
		if p.snap != nil || len(matched) > q.Limit {
			var err error
			matched, cover, err = pin(ctx, p, matched, cover, func(f flow) digest {
				b, _ := json.Marshal([]any{f.id, f.at, f.received, f.from, f.fields})
				return sha256.Sum256(b)
			})
			if err != nil {
				return nil, err
			}
		}
		out = s.list(q, matched, p)
	}
	out["coverage"], out["freshness"] = cover, fresh
	return out, nil
}

// The measures and ranking rules follow mocks/api/query.go, including null
// for an unreported counter and exact unscaled sums across the entire range.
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
	if v.known {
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

func (s *service) list(q request, flows []flow, p *page) object {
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
	end := min(len(flows), p.offset+q.Limit)
	page := flows[p.offset:end]
	rows := []object{}
	for _, f := range page {
		rows = append(rows, object{"id": f.id, "observed_utc": utc(f.at), "observed_from": f.from, "received_utc": utc(f.received),
			"source_id": s.Source, "flow": f.fields})
	}
	return object{"range": q.Range, "flows": rows, "totals": sum.json(), "sampling": sum.sampling(),
		"next_cursor": p.next(end, len(flows))}
}

// descending puts missing values last.
func descending(a, b value) int {
	if a.known != b.known {
		if a.known {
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
	addr := func(a, b netip.Addr) {
		if a.IsValid() {
			out = append(out, side{key{addr: a}, key{addr: b}})
		}
	}
	number := func(names ...string) {
		for _, name := range names {
			if n, ok := f.fields[name].(float64); ok {
				x := side{key: key{n: uint64(n)}}
				if !slices.Contains(out, x) {
					out = append(out, x)
				}
			}
		}
	}
	switch dimension {
	case "address":
		addr(f.src, f.dst)
		if f.src != f.dst {
			addr(f.dst, f.src)
		}
	case "src_addr":
		addr(f.src, f.dst)
	case "dst_addr":
		addr(f.dst, f.src)
	case "protocol", "dst_port":
		number(dimension)
	case "interface":
		number("ingress_interface", "egress_interface")
	case "vlan":
		number("ingress_vlan", "egress_vlan")
	}
	return out
}

func rankings(q request, flows []flow) object {
	type item struct {
		key    key
		totals totals
		peers  map[key]bool
		last   time.Time
	}
	items := map[key]*item{}
	var all totals
	without := 0
	for _, f := range flows {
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
			if x.peer.addr.IsValid() {
				it.peers[x.peer] = true
			}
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
	page := list[:min(len(list), q.Limit)]
	rows := []object{}
	for _, it := range page {
		var peers any
		if it.key.addr.IsValid() {
			peers = strconv.Itoa(len(it.peers))
		}
		rows = append(rows, object{"key": it.key.json(), "totals": it.totals.json(), "peers": peers, "last_seen_utc": utc(it.last)})
	}
	return object{"range": q.Range, "dimension": q.Dimension, "items": rows, "total_keys": strconv.Itoa(len(list)),
		"totals": all.json(), "without_key": strconv.Itoa(without), "sampling": all.sampling()}
}

func entity(q request, flows []flow, minutes []time.Time) object {
	addr := netip.MustParseAddr(q.Entity.Value) // the contract check has already parsed it
	size := time.Duration(q.Bucket) * time.Second
	type bucket struct{ source, destination totals }
	buckets := map[time.Time]*bucket{}
	var starts []time.Time
	for _, t := range minutes {
		if start := t.Truncate(size); buckets[start] == nil {
			buckets[start] = &bucket{}
			starts = append(starts, start)
		}
	}
	var all bucket
	var both totals
	var first, last any
	var lastAt, firstAt time.Time
	for _, f := range flows {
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
	return object{"range": q.Range, "entity": object{"kind": "address", "value": addr.String(), "family": family},
		"identity": object{"state": "disabled", "names": []object{}}, "first_seen_utc": first, "last_seen_utc": last,
		"as_source": all.source.json(), "as_destination": all.destination.json(), "series": series, "bucket_seconds": q.Bucket,
		"sampling": both.sampling()}
}
