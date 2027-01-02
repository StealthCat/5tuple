package main

import (
	"bytes"
	"testing"
	"time"
)

// Helpers: a withdrawal is ID + field count 0, four bytes, no scope count.
func withdraw(id uint16) []byte     { return set(2, words(id, 0)) }
func withdrawOpts(id uint16) []byte { return set(3, words(id, 0)) }
func withdrawAll() []byte           { return set(2, words(2, 0)) }
func withdrawAllOpts() []byte       { return set(3, words(3, 0)) }
func withdrawBody(ids ...uint16) []byte {
	var b []byte
	for _, id := range ids {
		b = append(b, words(id, 0)...)
	}
	return b
}

func TestWithdrawalIgnoredOrdinary(t *testing.T) {
	f := newFeed(t)
	f.send(1000, message(1, 0, 0, octetTemplate(256)))
	f.decoded(f.send(1000, message(1, 0, 0, value(256, 7))), 7)
	if s := f.send(1000, message(1, 0, 0, withdraw(256))); s != (summary{Datagrams: 1, Templates: 1}) {
		t.Fatalf("withdrawal alone: %+v", s)
	}
	// Next message and same message (before and after data) still decode.
	f.decoded(f.send(1000, message(1, 0, 0, value(256, 7))), 7)
	if s := f.send(1000, message(1, 0, 0, withdraw(256), value(256, 7))); s.Templates != 1 || s.Records != 1 || s.Octets != 7 || s.Invalid != 0 {
		t.Fatalf("withdrawal before data: %+v", s)
	}
	if s := f.send(1000, message(1, 0, 0, value(256, 7), withdraw(256))); s.Templates != 1 || s.Records != 1 || s.Octets != 7 || s.Invalid != 0 {
		t.Fatalf("withdrawal after data: %+v", s)
	}
	// Several withdrawals, known and unknown, in one set.
	if s := f.send(1000, message(1, 0, 0, set(2, withdrawBody(256, 999, 257)))); s != (summary{Datagrams: 1, Templates: 3}) {
		t.Fatalf("several withdrawals: %+v", s)
	}
	f.decoded(f.send(1000, message(1, 0, 0, value(256, 7))), 7)
}

func TestWithdrawalUnknownAndNoStream(t *testing.T) {
	f := newFeed(t)
	if s := f.send(1000, message(1, 0, 0, withdraw(999), withdrawOpts(998))); s != (summary{Datagrams: 1, Templates: 2}) {
		t.Fatalf("unknown withdrawals: %+v", s)
	}
	if len(f.templates.streams) != 0 {
		t.Fatalf("withdrawal created a stream: %v", f.templates.streams)
	}
	f.missing(f.send(1000, message(1, 0, 0, value(999, 7))))
}

func TestWithdrawalWithdrawAll(t *testing.T) {
	f := newFeed(t)
	f.send(1000, message(1, 0, 0, octetTemplate(256), octetTemplate(257)))
	if s := f.send(1000, message(1, 0, 0, withdrawAll())); s != (summary{Datagrams: 1, Templates: 1}) {
		t.Fatalf("withdraw-all: %+v", s)
	}
	f.decoded(f.send(1000, message(1, 0, 0, value(256, 7))), 7)
	f.decoded(f.send(1000, message(1, 0, 0, value(257, 7))), 7)
	// Options withdraw-all does not retire the options template either.
	f.send(1000, message(1, 0, 0, optionsTemplate(400, 149, 4)))
	if s := f.send(1000, message(1, 0, 0, withdrawAllOpts())); s != (summary{Datagrams: 1, Templates: 1}) {
		t.Fatalf("withdraw-all options: %+v", s)
	}
	if s := f.send(1000, message(1, 0, 0, optionsData(400, be(4, 1), 1, 99))); s.Options != 1 || s.Invalid != 0 || s.Missing != 0 {
		t.Fatalf("options data after withdraw-all: %+v", s)
	}
}

func TestWithdrawalOptions(t *testing.T) {
	f := newFeed(t)
	f.send(1000, message(1, 0, 0, optionsTemplate(400, 149, 4)))
	if s := f.send(1000, message(1, 0, 0, withdrawOpts(400))); s != (summary{Datagrams: 1, Templates: 1}) {
		t.Fatalf("options withdrawal: %+v", s)
	}
	if s := f.send(1000, message(1, 0, 0, optionsData(400, be(4, 1), 1, 99))); s.Options != 1 || s.Invalid != 0 {
		t.Fatalf("options data after withdrawal: %+v", s)
	}
	// Withdrawal before/between/after real options records in one set:
	// the next record's ID must not be read as a scope count.
	opts := words(401, 3, 1, 149, 4, 305, 4, 306, 4)
	body := join(words(400, 0), opts, words(401, 0), words(402, 3, 1, 149, 4, 305, 4, 306, 4))
	if s := f.send(1000, message(1, 0, 0, set(3, body))); s != (summary{Datagrams: 1, Templates: 4}) {
		t.Fatalf("options withdrawals interleaved: %+v", s)
	}
	if s := f.send(1000, message(1, 0, 0, optionsData(401, be(4, 1), 1, 99), optionsData(402, be(4, 1), 2, 88))); s.Options != 2 || s.Invalid != 0 {
		t.Fatalf("options data after interleaved: %+v", s)
	}
	// Options withdrawal with trailing zero padding.
	if s := f.send(1000, message(1, 0, 0, set(3, join(words(400, 0), make([]byte, 9))))); s != (summary{Datagrams: 1, Templates: 1}) {
		t.Fatalf("options withdrawal padded: %+v", s)
	}
}

func TestWithdrawalBetweenRealRecords(t *testing.T) {
	f := newFeed(t)
	f.send(1000, message(1, 0, 0, octetTemplate(256)))
	// Define, withdraw, replace in one set: the real replacement wins.
	body := join(words(256, 1, 1, 4), words(256, 0), words(256, 1, 2, 4))
	if s := f.send(1000, message(1, 0, 0, set(2, body))); s != (summary{Datagrams: 1, Templates: 3}) {
		t.Fatalf("interleaved set: %+v", s)
	}
	f.decoded(f.send(1000, message(1, 0, 0, value(256, 7))), 0)
	// Withdrawal first, then a definition, then data in the same message.
	f.decoded(f.send(1000, message(1, 0, 0, withdraw(256), octetTemplate(256), value(256, 7))), 7)
	// Definition, withdrawal, data in the same message.
	f.decoded(f.send(1000, message(1, 0, 0, otherTemplate(256), withdraw(256), value(256, 7))), 0)
	// Neighbouring sets: withdrawal of one ID does not affect another set.
	if s := f.send(1000, message(1, 0, 0, withdraw(256), octetTemplate(257), value(257, 7))); s.Templates != 2 || s.Records != 1 || s.Octets != 7 || s.Invalid != 0 {
		t.Fatalf("neighbouring sets: %+v", s)
	}
	f.decoded(f.send(1000, message(1, 0, 0, value(256, 7))), 0)
	// Received buffer is not modified.
	p := message(1, 0, 0, set(2, body), value(256, 7))
	want := bytes.Clone(p)
	f.send(1000, p)
	if !bytes.Equal(p, want) {
		t.Fatal("received buffer changed")
	}
	// Ordinary withdrawal with trailing zero padding.
	if s := f.send(1000, message(1, 0, 0, set(2, join(words(256, 0), make([]byte, 7))))); s != (summary{Datagrams: 1, Templates: 1}) {
		t.Fatalf("withdrawal padded: %+v", s)
	}
}

func TestWithdrawalReservedIDsMalformed(t *testing.T) {
	cases := []struct {
		name string
		set  []byte
	}{
		{"set2 id0", set(2, words(0, 0))},
		{"set2 id1", set(2, words(1, 0))},
		{"set2 id3", set(2, words(3, 0))},
		{"set2 id4", set(2, words(4, 0))},
		{"set2 id255", set(2, words(255, 0))},
		{"set2 id2 fields", set(2, words(2, 1, 1, 4))},
		{"set3 id0", set(3, words(0, 0))},
		{"set3 id1", set(3, words(1, 0))},
		{"set3 id2", set(3, words(2, 0))},
		{"set3 id4", set(3, words(4, 0))},
		{"set3 id255", set(3, words(255, 0))},
		{"set3 id3 fields", set(3, words(3, 1, 1, 149, 4))},
		{"set2 after real", set(2, join(words(256, 1, 1, 4), words(4, 0)))},
		{"set3 after real", set(3, join(words(256, 2, 1, 149, 4, 34, 4), words(2, 0)))},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFeed(t)
			f.send(1000, message(1, 0, 0, octetTemplate(256)))
			if s := f.send(1000, message(1, 0, 0, tc.set)); s != (summary{Datagrams: 1, Invalid: 1}) {
				t.Fatalf("got %+v", s)
			}
			f.decoded(f.send(1000, message(1, 0, 0, value(256, 7))), 7)
		})
	}
}

func TestWithdrawalMalformedAfterRollback(t *testing.T) {
	f := newFeed(t)
	f.send(1000, message(1, 0, 0, octetTemplate(256)))
	truncated := set(2, words(258, 2, 1, 4))
	if s := f.send(1000, message(1, 0, 0, set(2, join(words(256, 0), words(258, 2, 1, 4))))); s != (summary{Datagrams: 1, Invalid: 1}) {
		t.Fatalf("withdrawal then truncated: %+v", s)
	}
	if s := f.send(1000, message(1, 0, 0, withdraw(256), otherTemplate(256), truncated)); s != (summary{Datagrams: 1, Invalid: 1}) {
		t.Fatalf("withdrawal then malformed set: %+v", s)
	}
	// Neither the replacement nor any withdrawal was kept; old layout remains.
	f.decoded(f.send(1000, message(1, 0, 0, value(256, 7))), 7)
	// Options: withdrawal then a record whose scope count is nonsense.
	badOpts := set(3, join(words(400, 0), words(400, 2, 0, 149, 4, 34, 4)))
	if s := f.send(1000, message(1, 0, 0, badOpts)); s != (summary{Datagrams: 1, Invalid: 1}) {
		t.Fatalf("options withdrawal then bad scope: %+v", s)
	}
}

func TestWithdrawalDoesNotRefreshExpiry(t *testing.T) {
	f := newFeed(t)
	f.send(1000, message(1, 0, 0, octetTemplate(256)))
	// Data keeps the stream fresh (seen) without refreshing the definition.
	for range 8 {
		f.now = f.now.Add(10 * time.Minute)
		f.decoded(f.send(1000, message(1, 0, 0, value(256, 7))), 7)
	}
	f.send(1000, message(1, 0, 0, withdraw(256)))
	f.now = f.now.Add(11 * time.Minute) // past lifetime from the real definition
	f.missing(f.send(1000, message(1, 0, 0, value(256, 7))))
}

func TestWithdrawalOtherStreams(t *testing.T) {
	f := newFeed(t)
	f.send(1000, message(1, 0, 0, octetTemplate(256)))
	f.send(1001, message(1, 0, 0, octetTemplate(256)))
	f.send(1000, message(2, 0, 0, withdraw(256)))
	f.send(1001, message(1, 0, 0, withdrawAll()))
	f.decoded(f.send(1000, message(1, 0, 0, value(256, 7))), 7)
	f.decoded(f.send(1001, message(1, 0, 0, value(256, 7))), 7)
}

func TestRealRefusalsStillRetire(t *testing.T) {
	wide := []uint16{256, maxFields + 1}
	for i := 0; i <= maxFields; i++ {
		wide = append(wide, 1, 4)
	}
	for name, template := range map[string][]byte{
		"oversized":   set(2, words(wide...)),
		"mostly zero": zeroPadded(256, maxFields),
	} {
		t.Run(name, func(t *testing.T) {
			f := newFeed(t)
			f.send(1000, message(1, 0, 0, octetTemplate(256)))
			f.decoded(f.send(1000, message(1, 0, 0, value(256, 7))), 7)
			f.send(1000, message(1, 0, 0, template))
			f.missing(f.send(1000, message(1, 0, 0, value(256, 7))))
		})
	}
	// A real replacement (fields present) still retires, unlike a withdrawal.
	f := newFeed(t)
	f.send(1000, message(1, 0, 0, octetTemplate(256)))
	f.decoded(f.send(1000, message(1, 0, 0, otherTemplate(256), value(256, 7))), 0)
	f.decoded(f.send(1000, message(1, 0, 0, value(256, 7))), 0)
}

func TestWithdrawalFlowSessionRevisionSampling(t *testing.T) {
	f := newFlowFeed(t)
	rows := f.give(1, 1, 0, octetTemplate(256), optionsTemplate(400, 149, 4), value(256, 1))
	if len(rows) != 3 {
		t.Fatalf("setup rows: %+v", rows)
	}
	session, rev := rows[2].Session, rows[2].Revision
	f.give(1, 1, 1, optionsData(400, be(4, 1), 1, 99))
	rows = f.give(1, 1, 2, value(256, 1))
	if len(rows) != 1 {
		t.Fatalf("sampling setup: %+v", rows)
	}
	if m, _ := rows[0].Flow["sampling"].(map[string]any); m["source"] != "options" || m["packet_space"] != float64(99) {
		t.Fatalf("sampling not learned: %+v", rows[0].Flow)
	}
	// Withdrawals, including the last remaining ordinary template, produce
	// no rows and change neither session, revision nor sampling.
	if rows := f.give(1, 1, 3, withdraw(256), withdrawOpts(400)); len(rows) != 0 {
		t.Fatalf("withdrawals produced rows: %+v", rows)
	}
	if rows := f.give(1, 1, 4, withdrawAll(), withdrawAllOpts()); len(rows) != 0 {
		t.Fatalf("withdraw-all produced rows: %+v", rows)
	}
	rows = f.give(1, 1, 5, value(256, 1))
	if len(rows) != 1 || rows[0].Session != session || rows[0].Revision != rev {
		t.Fatalf("session/revision changed by withdrawal: %+v want %s/%d", rows, session, rev)
	}
	if m, _ := rows[0].Flow["sampling"].(map[string]any); m["source"] != "options" || m["packet_space"] != float64(99) {
		t.Fatalf("sampling reset by withdrawal: %+v", rows[0].Flow)
	}
	// Same message: withdrawal then data keeps the same revision.
	rows = f.give(1, 1, 6, withdraw(256), value(256, 1))
	if len(rows) != 1 || rows[0].Revision != rev || rows[0].Session != session {
		t.Fatalf("same-message withdrawal: %+v", rows)
	}
	// A genuine replacement still advances.
	rows = f.give(1, 1, 7, otherTemplate(256), value(256, 1))
	if len(rows) != 2 || rows[0].Revision != rev+1 || rows[1].Revision != rev+1 {
		t.Fatalf("replacement after withdrawal: %+v", rows)
	}
}
