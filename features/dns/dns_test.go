package dns

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"net/netip"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/StealthCat/FlowWatch/integrations/blockinator"
)

var (
	start  = time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC)
	laptop = netip.MustParseAddr("192.0.2.10")
	web    = netip.MustParseAddr("203.0.113.5")
	all    = Access{true, true, true, true}
)

type source struct {
	page blockinator.Page
	err  error
	asks []blockinator.Query
	hook func()
}

func (s *source) Lookups(_ context.Context, q blockinator.Query) (blockinator.Page, error) {
	s.asks = append(s.asks, q)
	if s.hook != nil {
		s.hook()
	}
	return s.page, s.err
}

// look builds a lookup this long before the flow. An answer is "address/seconds",
// "-" is a recorded empty answer, and no answer means none was recorded.
func look(before time.Duration, name string, answers ...string) blockinator.Lookup {
	l := blockinator.Lookup{Time: start.Add(-before), Server: "resolver-a", Client: laptop, Name: name, Type: "A", Decision: blockinator.Allowed, Reason: "not_listed", Recorded: len(answers) > 0}
	for _, a := range answers {
		if a == "-" {
			continue
		}
		ip, ttl, _ := strings.Cut(a, "/")
		d, _ := time.ParseDuration(ttl + "s")
		l.Answers = append(l.Answers, blockinator.Answer{Address: netip.MustParseAddr(ip), TTL: d})
		if strings.Contains(ip, ":") {
			l.Type = "AAAA"
		}
	}
	return l
}

func blocked(l blockinator.Lookup) blockinator.Lookup {
	l.Decision, l.Reason = blockinator.Blocked, "blocklist_match"
	return l
}

func service(p blockinator.Page) (*Service, *source) {
	for i := range p.Lookups {
		p.Lookups[i].ID = uint64(i + 1)
	}
	src := &source{page: p}
	return &Service{Source: src, Single: []netip.Addr{laptop}, Authorize: func(context.Context) (Access, error) { return all, nil }, Now: func() time.Time { return start.Add(time.Hour) },
		Holder: func(context.Context, netip.Addr, time.Time, time.Time) Holder { return OneDevice }}, src
}

func TestLink(t *testing.T) {
	v6 := netip.MustParseAddr("2001:db8::5")
	m := time.Minute
	for _, c := range []struct {
		name   string
		want   Link
		names  string
		rows   []blockinator.Lookup
		change func(*Service, *source, *Request)
	}{
		{"one name holds the address", Consistent, "a.test", []blockinator.Lookup{look(m, "a.test", "203.0.113.5/300"), look(m, "b.test", "203.0.113.6/300")}, nil},
		{"the same name twice", Consistent, "a.test", []blockinator.Lookup{look(2*m, "a.test", "203.0.113.5/300"), look(m, "a.test", "203.0.113.5/300")}, nil},
		{"two names on one address", Ambiguous, "a.test b.test", []blockinator.Lookup{look(m, "b.test", "203.0.113.5/300"), look(m, "a.test", "203.0.113.5/300")}, nil},
		{"Blockinator today, no answers", NoAnswers, "", []blockinator.Lookup{look(time.Second, "a.test")}, nil},
		{"a second lookup without an answer", Incomplete, "", []blockinator.Lookup{look(m, "a.test", "203.0.113.5/300"), look(m, "b.test")}, nil},
		{"a holder without a name", Incomplete, "", []blockinator.Lookup{look(m, "a.test", "203.0.113.5/300"), look(m, "", "203.0.113.5/300")}, nil},
		{"empty answer", Unmatched, "", []blockinator.Lookup{look(m, "a.test", "-")}, nil},
		{"another address", Unmatched, "", []blockinator.Lookup{look(m, "a.test", "203.0.113.6/300")}, nil},
		{"expired answer", Unmatched, "", []blockinator.Lookup{look(10*m, "a.test", "203.0.113.5/60")}, nil},
		{"lifetime just reaches", Consistent, "a.test", []blockinator.Lookup{look(62*time.Second, "a.test", "203.0.113.5/60")}, nil},
		{"lifetime just misses", Unmatched, "", []blockinator.Lookup{look(62*time.Second+1, "a.test", "203.0.113.5/60")}, nil},
		{"lookup within clock skew after start", Consistent, "a.test", []blockinator.Lookup{look(-time.Second, "a.test", "203.0.113.5/60")}, nil},
		{"blocked only", BlockedOnly, "", []blockinator.Lookup{blocked(look(m, "a.test", "203.0.113.5/300"))}, nil},
		{"blocked beside allowed", Consistent, "b.test", []blockinator.Lookup{blocked(look(m, "a.test", "203.0.113.5/300")), look(m, "b.test", "203.0.113.5/300")}, nil},
		{"no lookup, such as a device cache hit", None, "", nil, nil},
		{"IPv6", Consistent, "six.test", []blockinator.Lookup{look(m, "four.test", "203.0.113.5/300"), look(m, "six.test", "2001:db8::5/300")}, func(_ *Service, _ *source, r *Request) { r.Flow.Remote = v6 }},
		{"an unanswered lookup beside no match", Incomplete, "", []blockinator.Lookup{look(m, "a.test", "203.0.113.6/300"), look(m, "b.test")}, nil},
		{"history starts inside the window", Incomplete, "", []blockinator.Lookup{look(m, "a.test", "203.0.113.5/300")}, func(_ *Service, s *source, _ *Request) { s.page.Gap = true }},
		{"nothing seen in a short history", Incomplete, "", nil, func(_ *Service, s *source, _ *Request) { s.page.Gap = true }},
		{"only blocked in a cut-off list", Incomplete, "", []blockinator.Lookup{blocked(look(m, "a.test"))}, func(_ *Service, s *source, _ *Request) { s.page.Truncated = true }},
		{"shared resolver or any address not listed", AnyDevice, "", []blockinator.Lookup{look(m, "a.test", "203.0.113.5/300")}, func(s *Service, _ *source, _ *Request) { s.Single = nil }},
		{"another address is listed", AnyDevice, "", []blockinator.Lookup{look(m, "a.test", "203.0.113.5/300")}, func(s *Service, _ *source, _ *Request) { s.Single = []netip.Addr{web} }},
		{"listed, but the holder is not known", AnyDevice, "", []blockinator.Lookup{look(m, "a.test", "203.0.113.5/300")}, func(s *Service, _ *source, _ *Request) {
			s.Holder = func(context.Context, netip.Addr, time.Time, time.Time) Holder { return Unknown }
		}},
		{"no identity service", AnyDevice, "", []blockinator.Lookup{look(m, "a.test", "203.0.113.5/300")}, func(s *Service, _ *source, _ *Request) { s.Holder = nil }},
		{"address reuse", Reassigned, "", []blockinator.Lookup{look(m, "a.test", "203.0.113.5/300")}, func(s *Service, _ *source, _ *Request) {
			s.Holder = func(context.Context, netip.Addr, time.Time, time.Time) Holder { return Changed }
		}},
		{"more rows at the source", Incomplete, "", []blockinator.Lookup{look(m, "a.test", "203.0.113.5/300")}, func(_ *Service, s *source, _ *Request) { s.page.Truncated = true }},
		{"no start reported", TimeUnknown, "", []blockinator.Lookup{look(m, "a.test", "203.0.113.5/300")}, func(_ *Service, _ *source, r *Request) { r.Flow.Start = time.Time{} }},
	} {
		s, src := service(blockinator.Page{Lookups: c.rows})
		r := Request{Client: laptop, Flow: &Flow{web, start}}
		if c.change != nil {
			c.change(s, src, &r)
		}
		out, err := s.Timeline(context.Background(), r)
		if err != nil || out.Link != c.want || strings.Join(out.Names, " ") != c.names {
			t.Errorf("%s: %s %v %v", c.name, out.Link, out.Names, err)
		}
		if c.want == TimeUnknown && len(src.asks) != 0 {
			t.Error("read history without a time")
		}
		if c.want != TimeUnknown && (src.asks[0].From != start.Add(-Lookback) || src.asks[0].To != start.Add(Skew)) {
			t.Error("window", src.asks[0])
		}
	}
}

func TestAccess(t *testing.T) {
	req := Request{Client: laptop, Flow: &Flow{web, start}}
	rows := blockinator.Page{Lookups: []blockinator.Lookup{look(time.Minute, "a.test", "203.0.113.5/300")}}
	empty := func(r Result) bool { return len(r.Events) == 0 && r.Names == nil && r.Link == "" }
	for _, a := range []Access{{false, true, true, true}, {true, false, true, true}, {true, true, false, true}, {true, true, true, false}} {
		s, src := service(rows)
		s.Authorize = func(context.Context) (Access, error) { return a, nil }
		out, err := s.Timeline(context.Background(), req)
		if len(src.asks) != 0 || !empty(out) || a.Admin && (err != nil || out.State != Disabled) || !a.Admin && err != ErrForbidden {
			t.Errorf("%+v: %+v %v", a, out, err)
		}
	}
	// Withdrawn while the source is answering.
	for _, later := range []struct {
		a   Access
		err error
	}{{Access{true, true, true, false}, nil}, {Access{true, true, false, true}, nil}, {all, errors.New("ended")}} {
		s, src := service(rows)
		now, fail := all, error(nil)
		s.Authorize = func(context.Context) (Access, error) { return now, fail }
		src.hook = func() { now, fail = later.a, later.err }
		if out, _ := s.Timeline(context.Background(), req); !empty(out) || len(src.asks) != 1 {
			t.Errorf("delivered after %+v", later)
		}
	}
	s, src := service(rows)
	ctx, stop := context.WithCancel(context.Background())
	src.hook = stop
	if out, err := s.Timeline(ctx, req); err == nil || !empty(out) {
		t.Error("delivered after cancellation")
	}
	s, _ = service(rows)
	s.Source = nil
	if out, err := s.Timeline(context.Background(), req); err != nil || out.State != NoSource || !empty(out) {
		t.Error("no source", out, err)
	}
	s, src = service(rows)
	src.err = errors.New("192.0.2.10 secret")
	if out, err := s.Timeline(context.Background(), req); err != nil || out.State != Unavailable || !empty(out) {
		t.Error("failure", out, err)
	}
	s, src = service(rows)
	for range 2 {
		s.Timeline(context.Background(), req)
	}
	if len(src.asks) != 2 {
		t.Error("kept a result")
	}
}

func TestRequests(t *testing.T) {
	s, src := service(blockinator.Page{})
	a := func(x string) netip.Addr { return netip.MustParseAddr(x) }
	for i, r := range []Request{{}, {Client: laptop}, {Client: laptop, From: start, To: start}, {Client: laptop, From: start.Add(-time.Hour), To: start.Add(1)}, {Client: laptop, From: start.Add(-23*time.Hour - 1), To: start.Add(-23*time.Hour + 1)}, {Client: laptop, From: start.Add(time.Hour), To: start.Add(61 * time.Minute)},
		{Client: a("0.0.0.0"), From: start, To: start.Add(1)}, {Client: a("::ffff:192.0.2.1"), From: start, To: start.Add(1)}, {Client: a("ff02::1"), From: start, To: start.Add(1)}, {Client: laptop, Flow: &Flow{}}, {Client: laptop, Flow: &Flow{web, start.Add(2 * time.Hour)}}} {
		if _, err := s.Timeline(context.Background(), r); err != ErrInvalid || len(src.asks) != 0 {
			t.Errorf("request %d: %v", i, err)
		}
	}
}

// The window read for a flow obeys the same limits as one that was asked for.
func TestFlowWindow(t *testing.T) {
	now := start.Add(time.Hour)
	for _, c := range []struct {
		name string
		ago  time.Duration
		ok   bool
	}{
		{"inside", time.Hour, true},
		{"oldest edge", Oldest - Lookback, true},
		{"looks back too far", Oldest - Lookback + 1, false},
		{"reads 24h10m back", Oldest - 5*time.Minute, false},
		{"newest edge", Skew, true},
		{"looks ahead of the clock", Skew - 1, false},
		{"starts now", 0, false},
	} {
		s, src := service(blockinator.Page{})
		held, clocks := 0, 0
		s.Holder = func(context.Context, netip.Addr, time.Time, time.Time) Holder { held++; return OneDevice }
		s.Now = func() time.Time { clocks++; return now }
		at := now.Add(-c.ago)
		_, err := s.Timeline(context.Background(), Request{Client: laptop, Flow: &Flow{web, at}})
		if c.ok && (err != nil || len(src.asks) != 1 || held != 1 || src.asks[0].From != at.Add(-Lookback) || src.asks[0].To != at.Add(Skew)) || !c.ok && (err != ErrInvalid || len(src.asks) != 0 || held != 0) {
			t.Errorf("%s: %v, %d reads, %d holders", c.name, err, len(src.asks), held)
		}
		if clocks != 1 {
			t.Errorf("%s: read the clock %d times", c.name, clocks)
		}
	}
}

// The rows that Blockinator itself would store never give a name, whatever the
// flow and however well the client is known.
func TestBlockinatorNeverNames(t *testing.T) {
	b, err := os.ReadFile("../../integrations/blockinator/testdata/rows.json")
	if err != nil {
		t.Fatal(err)
	}
	m, err := blockinator.NewMock(b)
	if err != nil {
		t.Fatal(err)
	}
	s, _ := service(blockinator.Page{})
	s.Source = m
	for _, remote := range []string{"203.0.113.5", "2001:db8::5"} {
		out, err := s.Timeline(context.Background(), Request{Client: laptop, Flow: &Flow{netip.MustParseAddr(remote), start.Add(time.Minute)}})
		if err != nil || out.State != Ready || out.Link != NoAnswers || out.Names != nil || len(out.Events) != 4 || !out.Gap {
			t.Errorf("%+v %v", out, err)
		}
		for _, e := range out.Events {
			if e.Answer != "not_recorded" {
				t.Error("invented an answer", e)
			}
		}
	}
}

var update = flag.Bool("update", false, "write the answers used by the page")

// The page's tests and preview use these answers, so both sides share one shape.
func TestFixtures(t *testing.T) {
	m := time.Minute
	no := look(6*m, "ads.example.test", "-")
	base := []blockinator.Lookup{look(9*m, "updates.example.test", "203.0.113.5/60"), blocked(no), look(3*m, "media.example.test", "2001:db8::9/60"), look(20*time.Second, "www.example.test", "203.0.113.5/300")}
	two := append(slices.Clone(base), look(10*time.Second, "cdn.example.test", "203.0.113.5/300"))
	today := []blockinator.Lookup{look(9*m, "updates.example.test"), blocked(look(6*m, "ads.example.test")), look(20*time.Second, "www.example.test")}
	out := map[string]Result{}
	for name, rows := range map[string][]blockinator.Lookup{"consistent": base, "ambiguous": two, "no_answers": today, "none": nil, "blocked_only": {blocked(look(m, "ads.example.test"))}, "unmatched": base[:3], "incomplete": base, "client_unknown": base, "reassigned": base, "time_unknown": base, "unavailable": nil, "disabled": nil, "no_source": nil, "timeline": today, "timeline_cut": today, "timeline_empty": nil} {
		s, src := service(blockinator.Page{Lookups: slices.Clone(rows), Truncated: name == "incomplete" || name == "timeline_cut", Gap: name == "timeline_cut"})
		r := Request{Client: laptop, Flow: &Flow{web, start}}
		want := Link(name)
		switch name {
		case "client_unknown":
			s.Single = nil
		case "reassigned":
			s.Holder = func(context.Context, netip.Addr, time.Time, time.Time) Holder { return Changed }
		case "time_unknown":
			r.Flow.Start = time.Time{}
		case "unavailable":
			src.err, want = blockinator.ErrUnavailable, ""
		case "disabled":
			s.Authorize, want = func(context.Context) (Access, error) { return Access{Admin: true}, nil }, ""
		case "no_source":
			s.Source, want = nil, ""
		case "timeline", "timeline_cut", "timeline_empty":
			s.Single, want = nil, ""
			r.Flow, r.From, r.To = nil, start.Add(-time.Hour), start
		}
		got, err := s.Timeline(context.Background(), r)
		if err != nil || got.Link != want {
			t.Fatal(name, got.Link, err)
		}
		out[name] = got
	}
	b, _ := json.MarshalIndent(out, "", " ")
	b = append(append([]byte("// Written by features/dns/dns_test.go -update. Made-up data.\nglobalThis.ANSWERS = "), b...), ";\n"...)
	const file = "../../dashboard/features/dns/tests/answers.js"
	if *update {
		if err := os.WriteFile(file, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if have, err := os.ReadFile(file); err != nil || string(have) != string(b) {
		t.Error("the page's answers are out of date; run with -update")
	}
}
