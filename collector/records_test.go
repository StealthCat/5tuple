package main

import (
	"bytes"
	"math/rand"
	"testing"

	nf "github.com/netsampler/goflow2/v2/decoders/netflow"
)

func join(sets ...[]byte) []byte { return bytes.Join(sets, nil) }

var (
	nameOctets = set(2, words(256, 2, 82, 0xffff, 1, 4)) // interfaceName, then octets
	octetsName = set(2, words(256, 2, 1, 4, 82, 0xffff))
	// Scope observationDomainId and interfaceName, option samplingInterval.
	scopedName = set(3, words(256, 3, 2, 149, 4, 82, 0xffff, 34, 4))
	long       = join([]byte{255, 1, 44}, bytes.Repeat([]byte{'x'}, 300), []byte{0, 0, 0, 7})
	scoped     = []byte{0, 0, 0, 1, 2, 'a', 'b', 0, 0, 0, 9}
)

func TestRecordBoundaries(t *testing.T) {
	type counts struct{ templates, options, records, octets uint64 }
	for name, tc := range map[string]struct {
		template, body []byte
		want           counts // zero means the message is invalid
	}{
		"short form":              {nameOctets, []byte{2, 'a', 'b', 0, 0, 0, 7}, counts{1, 0, 1, 7}},
		"empty field":             {nameOctets, []byte{0, 0, 0, 0, 7}, counts{1, 0, 1, 7}},
		"extended form":           {nameOctets, long, counts{1, 0, 1, 7}},
		"extended form, short":    {nameOctets, []byte{255, 0, 1, 'a', 0, 0, 0, 7}, counts{1, 0, 1, 7}},
		"several records":         {nameOctets, join(long, []byte{0, 0, 0, 0, 2}, long), counts{1, 0, 3, 16}},
		"padding before octets":   {nameOctets, []byte{1, 'a', 0, 0, 0, 7, 0, 0, 0, 0}, counts{1, 0, 1, 7}},
		"padding before a length": {octetsName, []byte{0, 0, 0, 7, 1, 'a', 0, 0, 0, 0}, counts{1, 0, 1, 7}},
		"fixed with padding":      {octetTemplate(256), []byte{0, 0, 0, 7, 0, 0, 0}, counts{1, 0, 1, 7}},
		"options":                 {scopedName, scoped, counts{1, 1, 0, 0}},
		"options with padding":    {scopedName, join(scoped, make([]byte, 5)), counts{1, 1, 0, 0}},

		"name past the end":       {nameOctets, []byte{9, 'a', 'b', 0, 0}, counts{}},
		"long name past the end":  {nameOctets, long[:200], counts{}},
		"length cut short":        {octetsName, []byte{0, 0, 0, 7, 255, 1}, counts{}},
		"octets cut short":        {nameOctets, []byte{2, 'a', 'b', 0, 7}, counts{}},
		"second record cut short": {nameOctets, []byte{0, 0, 0, 0, 7, 1, 'a', 0, 0, 0}, counts{}},
		"fixed cut short":         {octetTemplate(256), []byte{0, 0, 0, 7, 0, 0, 9}, counts{}},
		"nothing but padding":     {octetTemplate(256), []byte{0, 0, 0}, counts{}},
		"scope past the end":      {scopedName, []byte{0, 0, 0, 1, 200, 'a', 'b', 0, 0, 0, 9}, counts{}},
		"scope cut short":         {scopedName, join(scoped, []byte{0, 0, 1}), counts{}},
		"option cut short":        {scopedName, scoped[:10], counts{}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFeed(t)
			f.send(1000, message(1, 0, 0, otherTemplate(300)))
			// Everything before the bad set is discarded with it.
			got := f.send(1000, message(1, 0, 0, tc.template, octetTemplate(300), set(256, tc.body)))
			want := summary{Datagrams: 1, Invalid: 1}
			if tc.want != (counts{}) {
				want = summary{Datagrams: 1, Templates: tc.want.templates + 1, Options: tc.want.options,
					Records: tc.want.records, Octets: tc.want.octets, Sampling: tc.want.options}
			}
			if got != want {
				t.Fatalf("got %+v\nwant %+v", got, want)
			}
			octets := uint64(5)
			if want.Invalid > 0 {
				octets = 0 // still the layout from before
			}
			f.decoded(f.send(1000, message(1, 0, 0, value(300, 5))), octets)
		})
	}
}

// IE 304 (selectorAlgorithm) is sampling metadata, per record, like the
// other IDs in summary.observe. Full-summary equality keeps every other
// counter, including octets, as without 304.
func TestSelectorAlgorithmSampling(t *testing.T) {
	for name, tc := range map[string]struct {
		template, body []byte
		want           summary
	}{
		"ordinary alone": {set(2, words(256, 1, 304, 2)), words(1),
			summary{Datagrams: 1, Records: 1, Sampling: 1}},
		"options alone": {set(3, words(256, 2, 1, 149, 4, 304, 2)), join(words(0, 1), words(1)),
			summary{Datagrams: 1, Options: 1, Sampling: 1}},
		"with another sampling field": {set(2, words(256, 2, 304, 2, 305, 4)), words(1, 0, 1),
			summary{Datagrams: 1, Records: 1, Sampling: 1}},
		"with octets": {set(2, words(256, 2, 1, 4, 304, 2)), words(0, 7, 1),
			summary{Datagrams: 1, Records: 1, Sampling: 1, Octets: 7}},
		"two records": {set(2, words(256, 1, 304, 2)), join(words(1), words(1)),
			summary{Datagrams: 1, Records: 2, Sampling: 2}},
		// Enterprise fields keep their PEN, so ID 304 under one is not standard.
		"enterprise 304": {set(2, words(256, 1, 0x8130, 2, 0, 29305)), words(1),
			summary{Datagrams: 1, Records: 1}},
		"empty value": {set(2, words(256, 1, 304, variableLength)), []byte{0},
			summary{Datagrams: 1, Records: 1}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFeed(t)
			f.send(1000, message(1, 0, 0, tc.template))
			if got := f.send(1000, message(1, 0, 0, set(256, tc.body))); got != tc.want {
				t.Fatalf("got %+v\nwant %+v", got, tc.want)
			}
		})
	}
}

func TestTemplateBoundaries(t *testing.T) {
	plain, options := words(256, 1, 1, 4), words(256, 2, 1, 149, 4, 34, 4)
	pad := func(b []byte, n int) []byte { return join(b, make([]byte, n)) }
	for name, tc := range map[string]struct {
		set       []byte
		templates uint64 // zero means invalid
	}{
		"plain":                    {octetTemplate(256), 1},
		"two":                      {set(2, words(256, 1, 1, 4, 257, 1, 1, 4)), 2},
		"enterprise field":         {set(2, words(256, 1, 0x8001, 4, 0, 29305)), 1},
		"padded":                   {set(2, words(256, 1, 1, 4, 0, 0)), 1},
		"options":                  {set(3, options), 1},
		"most padding":             {set(2, pad(plain, 7)), 1},
		"options, most padding":    {set(3, pad(options, 9)), 1},
		"only scopes":              {set(3, words(256, 1, 1, 149, 4)), 1},
		"field missing":            {set(2, words(256, 2, 1, 4)), 0},
		"enterprise cut short":     {set(2, words(256, 1, 0x8001, 4, 0)), 0},
		"trailing bytes":           {set(2, append(words(256, 1, 1, 4), 0, 9)), 0},
		"options, field missing":   {set(3, words(256, 3, 1, 149, 4, 34, 4)), 0},
		"options, scope too large": {set(3, words(256, 1, 2, 149, 4)), 0},
		"options, no scope":        {set(3, words(256, 2, 0, 149, 4, 34, 4)), 0},
		"options, withdrawal":      {set(3, words(256, 0, 0)), 1},
		"too much padding":         {set(2, pad(plain, 8)), 0},
		"far too much padding":     {set(2, pad(plain, 40)), 0},
		"options, too much":        {set(3, pad(options, 10)), 0},
		"options, 12 zeros":        {set(3, pad(options, 12)), 0},
		"only padding":             {set(2, words(0)), 0},
		"eight zeros":              {set(2, make([]byte, 8)), 0},
		"options, twelve zeros":    {set(3, make([]byte, 12)), 0},
		"reserved ID":              {octetTemplate(255), 0},
		"options, reserved ID":     {set(3, words(255, 1, 1, 149, 4)), 0},
	} {
		t.Run(name, func(t *testing.T) {
			want := summary{Datagrams: 1, Templates: tc.templates}
			if tc.templates == 0 {
				want.Invalid = 1
			}
			f := newFeed(t)
			if got := f.send(1000, message(1, 0, 0, tc.set)); got != want {
				t.Fatalf("got %+v\nwant %+v", got, want)
			}
			// Alone or after a valid change, a bad set replaces nothing.
			if tc.templates == 0 {
				f.send(1000, message(1, 0, 0, otherTemplate(256), otherTemplate(300)))
				for _, sets := range [][]byte{tc.set, join(octetTemplate(256), octetTemplate(300), octetTemplate(301), tc.set)} {
					if got := f.send(1000, message(1, 0, 0, sets)); got != want {
						t.Fatalf("got %+v\nwant %+v", got, want)
					}
					f.decoded(f.send(1000, message(1, 0, 0, value(256, 5))), 0)
					f.decoded(f.send(1000, message(1, 0, 0, value(300, 5))), 0)
					f.missing(f.send(1000, message(1, 0, 0, value(301, 5))))
				}
			}
		})
	}
}

// Unknown data cannot be checked. It stays missing, unless a set that can be
// checked shows that the message is malformed.
func TestUnknownIsNotInvalid(t *testing.T) {
	f := newFeed(t)
	f.send(1000, message(1, 0, 0, nameOctets))
	f.missing(f.send(1000, message(1, 0, 0, set(999, []byte{9, 'a'}))))
	bad := set(256, []byte{9, 'a', 0, 0, 7})
	if s := f.send(1000, message(1, 0, 0, value(999, 1), bad)); s != (summary{Datagrams: 1, Invalid: 1}) {
		t.Fatalf("%+v", s)
	}
}

// randomMessage encodes whole records for a random layout. It returns the
// template set, the unpadded data body and the shortest possible record.
func randomMessage(r *rand.Rand) (template, body []byte, records, shortest int) {
	lengths := make([]int, 1+r.Intn(6))
	for i := range lengths {
		lengths[i] = []int{1, 2, 4, 8, 16, variableLength}[r.Intn(6)]
	}
	scopes := 0
	if len(lengths) > 1 && r.Intn(3) == 0 {
		scopes = 1 + r.Intn(len(lengths)-1)
	}
	w := words(256, uint16(len(lengths)))
	if scopes > 0 {
		w = append(w, words(uint16(scopes))...)
	}
	for _, n := range lengths {
		w = append(w, words(uint16([]int{1, 8, 12, 34, 58, 82}[r.Intn(6)]), uint16(n))...)
		if n == variableLength {
			n = 1
		}
		shortest += n
	}
	template = set(2, w)
	if scopes > 0 {
		template = set(3, w)
	}
	records = 1 + r.Intn(5)
	for range records {
		for _, n := range lengths {
			if n == variableLength {
				n = []int{0, 1, 7, 254, 255, 300}[r.Intn(6)]
				if n >= 255 || r.Intn(4) == 0 {
					body = append(append(body, 255), words(uint16(n))...)
				} else {
					body = append(body, byte(n))
				}
			}
			v := make([]byte, n)
			r.Read(v)
			body = append(body, v...)
		}
	}
	return
}

// Whole records must count exactly as GoFlow2 alone counts them, padding must
// not change that, and a cut must never yield more than the whole records.
func TestAgreesWithDecoder(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	cut := 0
	for range 5000 {
		template, body, records, shortest := randomMessage(r)
		store := nf.CreateTemplateSystem()
		var pkt nf.IPFIXPacket
		if err := nf.DecodeMessageIPFIX(bytes.NewBuffer(message(1, 0, 0, template, set(256, body))[2:]), store, &pkt); err != nil {
			t.Fatal(err)
		}
		want := summary{Datagrams: 1}
		for _, s := range pkt.FlowSets {
			want.count(s)
		}
		if int(want.Records+want.Options) != records {
			t.Fatalf("decoder read %d of %d records", want.Records+want.Options, records)
		}
		f := newFeed(t)
		padded := append(bytes.Clone(body), make([]byte, r.Intn(shortest))...)
		if got := f.send(1000, message(1, 0, 0, template, set(256, padded))); got != want {
			t.Fatalf("template %x\nbody %x\ngot %+v\nwant %+v", template, padded, got, want)
		}
		if len(body) < 2 {
			continue
		}
		got := f.send(1000, message(1, 0, 0, set(256, body[:1+r.Intn(len(body)-1)])))
		if got.Invalid == 1 {
			cut++
		} else if n := int(got.Records + got.Options); n == 0 || n >= records {
			t.Fatalf("%d records from a cut body of %d", n, records)
		}
	}
	if cut < 3000 {
		t.Fatalf("only %d cut bodies were refused", cut)
	}
}

func BenchmarkReceive(b *testing.B) {
	v4 := set(2, words(256, 7, 8, 4, 12, 4, 7, 2, 11, 2, 4, 1, 2, 8, 1, 8))
	mixed := set(2, words(256, 5, 8, 4, 12, 4, 82, 0xffff, 2, 8, 1, 8))
	fixedRecord := make([]byte, 29)
	mixedRecord := append(append(make([]byte, 8), 8), make([]byte, 24)...)
	for name, tc := range map[string][2][]byte{
		"fixed":    {v4, bytes.Repeat(fixedRecord, 45)},
		"variable": {mixed, bytes.Repeat(mixedRecord, 40)},
	} {
		b.Run(name, func(b *testing.B) {
			c := collector{exporter: source.Addr()}
			c.receive(message(1, 0, 0, tc[0]), source, epoch)
			p := message(1, 0, 0, set(256, tc[1]))
			b.SetBytes(int64(len(p)))
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				c.receive(p, source, epoch)
			}
			if c.window.Invalid+c.window.Missing > 0 || c.window.Records == 0 {
				b.Fatal(c.window)
			}
		})
	}
}
