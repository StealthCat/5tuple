package main

import (
	"math/big"
	"net/netip"
	"strconv"
	"time"
)

const (
	minute          = time.Minute
	summaryRetained = 30 * 24 * time.Hour
	detailRetained  = 24 * time.Hour
	sourceID        = "00000000000000000000000000000001"
)

// value keeps the four flow v1 cases apart: absent, observed, unknown and unsupported.
type value struct {
	state uint8
	n     uint64
}

const (
	absent uint8 = iota
	observed
	unknown
	unsupported
)

func is(n uint64) value { return value{observed, n} }

type flow struct {
	id           string
	at, received time.Time
	from         string
	src, dst     netip.Addr
	proto        uint64
	sport, dport value
	in, out      value
	vin, vout    value
	bytes, pkts  value
	direction    string
	sampled      bool
}

// Documentation addresses only.
var (
	hosts4 = addrs("192.0.2.14", "192.0.2.32", "192.0.2.61", "192.0.2.98")
	hosts6 = addrs("2001:db8::8", "2001:db8::14")
	peers4 = addrs("198.51.100.42", "198.51.100.72", "203.0.113.19", "203.0.113.65")
	peers6 = addrs("2001:db8:1::3", "2001:db8:1::9")
)

func addrs(list ...string) (out []netip.Addr) {
	for _, s := range list {
		out = append(out, netip.MustParseAddr(s))
	}
	return out
}

// random is splitmix64, so the data never depends on the Go release.
type random uint64

func (r *random) next(n int) int {
	*r += 0x9e3779b97f4a7c15
	z := uint64(*r)
	z = (z ^ z>>30) * 0xbf58476d1ce4e5b9
	z = (z ^ z>>27) * 0x94d049bb133111eb
	return int((z ^ z>>31) % uint64(n))
}

// flowsIn invents the flows of the minute that starts at t. The same minute always gives the same flows.
func flowsIn(t time.Time, large bool) []flow {
	r := random(t.Unix())
	n := 3 + r.next(6)
	switch m := t.Minute(); {
	case t.Hour() == 3 && m < 20:
		return nil // measured idle
	case m >= 40 && m < 45:
		n = []int{18, 24, 36, 28, 20}[m-40] // a spike each hour
	}
	out := make([]flow, n)
	for i := range out {
		f := &out[i]
		f.id = "f" + strconv.FormatInt(t.Unix(), 36) + "-" + strconv.FormatInt(int64(i+100), 36)
		f.at = t.Add(time.Duration(r.next(60000)) * time.Millisecond)
		f.received = f.at.Add(time.Duration(200+r.next(1500)) * time.Millisecond)
		f.from = []string{"end", "end", "end", "start", "export"}[r.next(5)]
		if f.from == "export" {
			f.at = f.at.Truncate(time.Second)
		}
		hosts, peers := hosts4, peers4
		if r.next(4) == 0 {
			hosts, peers = hosts6, peers6
		}
		// The first host is busiest, most of all in the spike.
		h := r.next(len(hosts))
		if r.next(3) == 0 || n > 10 && r.next(2) == 0 {
			h = 0
		}
		f.src, f.dst, f.direction = hosts[h], peers[r.next(len(peers))], "egress"
		f.in, f.out = is(1), is(22)
		f.vin, f.vout = is([]uint64{0, 10, 40}[r.next(3)]), value{}
		if r.next(3) == 0 {
			f.src, f.dst, f.direction = f.dst, f.src, "ingress"
			f.in, f.out, f.vin, f.vout = f.out, f.in, f.vout, f.vin
		}
		switch p := r.next(20); {
		case p < 12:
			f.proto, f.sport, f.dport = 6, is(uint64(49152+r.next(1000))), is(443)
		case p < 18:
			f.proto, f.sport, f.dport = 17, is(uint64(49152+r.next(1000))), is([]uint64{53, 443}[r.next(2)])
		case p < 19:
			f.proto, f.sport, f.dport = 17, value{state: unknown}, value{state: unsupported}
		default:
			f.proto = 1 // ICMP has no ports
		}
		f.pkts = is(uint64(1 + r.next(90)))
		if r.next(12) > 0 {
			f.bytes = is(f.pkts.n * uint64(60+r.next(1200)))
		}
		if large && i == 0 {
			f.bytes, f.pkts = is(1<<53+1), is(1<<64-1)
		}
		f.sampled = r.next(5) == 0
	}
	return out
}

func (f flow) json() map[string]any {
	family := 4
	if f.src.Is6() {
		family = 6
	}
	m := map[string]any{"family": family, "src_addr": f.src.String(), "dst_addr": f.dst.String(), "protocol": f.proto, "direction": f.direction}
	put := func(key string, v value, text bool) {
		switch {
		case v.state == unknown:
			m[key] = "unknown"
		case v.state == unsupported:
			m[key] = "unsupported"
		case v.state == observed && text:
			m[key] = strconv.FormatUint(v.n, 10)
		case v.state == observed:
			m[key] = v.n
		}
	}
	put("src_port", f.sport, false)
	put("dst_port", f.dport, false)
	put("ingress_interface", f.in, false)
	put("egress_interface", f.out, false)
	put("ingress_vlan", f.vin, false)
	put("egress_vlan", f.vout, false)
	put("bytes_delta", f.bytes, true)
	put("packets_delta", f.pkts, true)
	if f.from != "export" {
		m[f.from+"_utc"] = utc(f.at)
	}
	if f.sampled {
		m["sampling"] = map[string]any{"source": "record", "selector_algorithm": 1, "packet_interval": 1, "packet_space": 99}
	}
	return m
}

func utc(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.999Z") }

// counts are the summary v1 fields in their documented order.
var countNames = []string{"datagrams", "rejected", "invalid", "missing_template", "templates", "options",
	"records", "ipv4", "ipv6", "vlan", "interfaces", "sampling", "octets"}

type counts map[string]*big.Int

func newCounts() counts {
	c := counts{}
	for _, k := range countNames {
		c[k] = new(big.Int)
	}
	return c
}

func (c counts) add(k string, n uint64) { c[k].Add(c[k], new(big.Int).SetUint64(n)) }

func (c counts) json() map[string]string {
	m := map[string]string{}
	for k, v := range c {
		m[k] = v.String()
	}
	return m
}

// summarize adds one collector window, counted from its own flows so that both views agree.
func (c counts) summarize(t time.Time, flows []flow) {
	if len(flows) == 0 {
		return
	}
	c.add("datagrams", uint64(len(flows)+3)/4)
	if t.Minute()%10 == 0 {
		c.add("datagrams", 1)
		c.add("templates", 3)
		c.add("options", 1)
		c.add("sampling", 1)
	}
	if t.Minute() == 30 {
		c.add("datagrams", 3)
		c.add("rejected", 1)
		c.add("invalid", 1)
		c.add("missing_template", 1)
	}
	for _, f := range flows {
		c.add("records", 1)
		if f.src.Is4() {
			c.add("ipv4", 1)
		} else {
			c.add("ipv6", 1)
		}
		if f.vin.n > 0 || f.vout.n > 0 {
			c.add("vlan", 1)
		}
		c.add("interfaces", 1)
		if f.sampled {
			c.add("sampling", 1)
		}
		c.add("octets", f.bytes.n)
	}
}
