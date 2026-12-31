package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

// A testSink accepts connections in memory and confirms rows as told.
type testSink struct {
	mu    sync.Mutex
	rows  []string
	dials int
	serve func(dial int, conn net.Conn, s *testSink)
}

func (s *testSink) dial() (net.Conn, error) {
	s.mu.Lock()
	s.dials++
	n := s.dials
	s.mu.Unlock()
	if s.serve == nil {
		return nil, errors.New("absent")
	}
	a, b := net.Pipe()
	go func() {
		defer b.Close()
		s.serve(n, b, s)
	}()
	return a, nil
}

func (s *testSink) accept(conn net.Conn, limit int) {
	lines := bufio.NewReader(conn)
	for i := 0; limit < 0 || i < limit; i++ {
		line, err := lines.ReadString('\n')
		if err != nil {
			return
		}
		s.mu.Lock()
		s.rows = append(s.rows, line)
		s.mu.Unlock()
		if _, err := conn.Write([]byte{'\n'}); err != nil {
			return
		}
	}
}

func (s *testSink) received() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.rows...)
}

func accepting(_ int, conn net.Conn, s *testSink) { s.accept(conn, -1) }

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); !ok(); time.Sleep(2 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("timed out: ", what)
		}
	}
}

func testRow(n int) *row {
	r := &row{envelope: envelope{Schema: "flow-v1", Kind: "flow", Sequence: uint32(n)}, expires: time.Now().Add(time.Minute)}
	r.Flow = &flowValues{Src: "192.0.2.1"}
	return r
}

func TestDeliveryAndDrain(t *testing.T) {
	s := &testSink{serve: accepting}
	o := newFlowOutput(testExporter, time.Hour, s.dial)
	o.start()
	for i := range 1000 {
		if !o.push(testRow(i)) {
			t.Fatal(i)
		}
	}
	o.close() // delivers what is queued
	rows := s.received()
	if len(rows) != 1000 || o.sent.Load() != 1000 || o.discarded.Load() != 0 || s.dials != 1 {
		t.Fatal(len(rows), o.sent.Load(), o.discarded.Load(), s.dials)
	}
	for i, line := range rows {
		var r struct{ Sequence int }
		if json.Unmarshal([]byte(line), &r) != nil || r.Sequence != i {
			t.Fatal(i, line)
		}
	}
}

func TestRetryResendsOnlyUnconfirmed(t *testing.T) {
	s := &testSink{serve: func(n int, conn net.Conn, s *testSink) {
		switch n {
		case 1:
			s.accept(conn, 3) // then disconnects
		case 2:
			bufio.NewReader(conn).ReadString('\n')
			conn.Write([]byte("no")) // not our protocol
		default:
			s.accept(conn, -1)
		}
	}}
	o := newFlowOutput(testExporter, time.Hour, s.dial)
	for i := range 10 {
		o.push(testRow(i))
	}
	want := []string{}
	for _, r := range o.queue {
		b, _ := json.Marshal(r)
		want = append(want, string(b)+"\n")
	}
	o.start()
	eventually(t, "delivery", func() bool { return o.sent.Load() == 10 })
	o.close()
	if got := s.received(); strings.Join(got, "") != strings.Join(want, "") {
		t.Fatal(got)
	}
}

func TestUnavailableSinkDoesNotDelayCollection(t *testing.T) {
	stall := func(_ int, conn net.Conn, _ *testSink) { time.Sleep(3 * time.Second) }
	for name, serve := range map[string]func(int, net.Conn, *testSink){"absent": nil, "stalled": stall} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := &testSink{serve: serve}
			f := newFlowFeed(t)
			f.now = time.Now()
			f.flows = newFlowOutput(testExporter, time.Hour, s.dial)
			f.flows.start()
			template, data := describe(256, []element{ip(8, "192.0.2.1"), num(1, 4, 5)})
			f.send(1000, message(7, 0, f.exported(), template))
			const n = 3 * maxQueue
			start := time.Now()
			for i := range uint32(n) {
				if s := f.send(1000, message(7, i, f.exported(), data)); s.Records != 1 || s.Octets != 5 {
					t.Fatal(s)
				}
			}
			if took := time.Since(start); took > 2*time.Second {
				t.Fatal("collection stalled for", took)
			}
			o := f.flows
			o.mu.Lock()
			waiting := len(o.queue)
			o.mu.Unlock()
			if waiting > maxQueue || o.queued.Load()+o.queueFull.Load() != n+1 || o.queueFull.Load() == 0 {
				t.Fatal(o.queued.Load(), o.queueFull.Load())
			}
			start = time.Now()
			o.close()
			if took := time.Since(start); took > drainTime+sinkTimeout+time.Second {
				t.Fatal("shutdown took", took)
			}
			if o.queued.Load() != o.sent.Load()+o.expired.Load()+o.discarded.Load() || o.sent.Load() != 0 {
				t.Fatal("rows unaccounted for")
			}
			var log bytes.Buffer
			o.report(&log)
			if strings.Contains(log.String(), "192.0.2") || strings.Contains(log.String(), testExporter) {
				t.Fatal(log.String())
			}
		})
	}
}

func TestQueueExpiry(t *testing.T) {
	f := newFlowFeed(t)
	f.rows(octetTemplate(256))
	f.rows(otherTemplate(256))
	f.send(1000, message(7, 9, f.exported(), octetTemplate(256), value(256, 1)))
	o := f.flows
	if n := len(o.next(f.now.Add(queueLifetime - time.Second))); n != 2 {
		t.Fatal(n)
	}
	if n := len(o.next(f.now.Add(queueLifetime))); n != 0 || len(o.queue) != 0 || o.expired.Load() != 2 {
		t.Fatal(n, len(o.queue), o.expired.Load())
	}
	// The lost snapshot is announced again with the next data.
	f.sequence = 9
	if rows := f.rows(value(256, 1)); len(rows) != 2 || rows[0]["kind"] != "capabilities" {
		t.Fatal(rows)
	}
	// Retention can end sooner than the queue limit.
	template, data := describe(300, []element{num(151, 4, uint64(f.now.Add(-time.Hour+10*time.Second).Unix()))})
	f.send(1000, message(7, 11, f.exported(), template, data))
	if rows := o.next(f.now.Add(11 * time.Second)); len(rows) != 1 || rows[0].Kind != "capabilities" {
		t.Fatal(len(rows))
	}
}

func setFlowEnv(t *testing.T, change map[string]string) {
	env := map[string]string{
		"FLOWWATCH_FLOW_OUTPUT": "on", "FLOWWATCH_DETAIL_STORAGE": "on", "FLOWWATCH_EXPORTER_ID": testExporter,
		"FLOWWATCH_FLOW_RETENTION": "24h", "FLOWWATCH_FLOW_SOCKET": "/run/flowwatch/TEST-ONLY-16.sock",
	}
	for k, v := range change {
		env[k] = v
	}
	for k, v := range env {
		t.Setenv(k, v)
	}
}

func TestFlowConfiguration(t *testing.T) {
	type env = map[string]string
	for name, tc := range map[string]struct {
		change  env
		enabled bool
		fails   bool
	}{
		"both":            {env{}, socketsSupported, !socketsSupported},
		"neither":         {env{"FLOWWATCH_FLOW_OUTPUT": "", "FLOWWATCH_DETAIL_STORAGE": "off"}, false, false},
		"output only":     {env{"FLOWWATCH_DETAIL_STORAGE": ""}, false, true},
		"storage only":    {env{"FLOWWATCH_FLOW_OUTPUT": ""}, false, true},
		"other word":      {env{"FLOWWATCH_FLOW_OUTPUT": "TEST-ONLY-16"}, false, true},
		"no retention":    {env{"FLOWWATCH_FLOW_RETENTION": ""}, false, true},
		"long retention":  {env{"FLOWWATCH_FLOW_RETENTION": "25h"}, false, true},
		"no alias":        {env{"FLOWWATCH_EXPORTER_ID": ""}, false, true},
		"address alias":   {env{"FLOWWATCH_EXPORTER_ID": "192.0.2.1"}, false, true},
		"no socket":       {env{"FLOWWATCH_FLOW_SOCKET": ""}, false, true},
		"relative socket": {env{"FLOWWATCH_FLOW_SOCKET": "TEST-ONLY-16"}, false, true},
	} {
		t.Run(name, func(t *testing.T) {
			setFlowEnv(t, tc.change)
			o, err := flowOutputFromEnv()
			if (o != nil) != tc.enabled || (err != nil) != tc.fails {
				t.Fatal(o != nil, err)
			}
			if err != nil && (strings.Contains(err.Error(), "TEST-ONLY") || strings.Contains(err.Error(), "192.0.2")) {
				t.Fatal(err)
			}
		})
	}
}

// Everything between the UDP socket and the sink, then the same without opt-in.
func TestCollectWithFlowOutput(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		sock, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if err != nil {
			t.Fatal(err)
		}
		defer sock.Close()
		client, err := net.DialUDP("udp4", nil, sock.LocalAddr().(*net.UDPAddr))
		if err != nil {
			t.Fatal(err)
		}
		defer client.Close()
		template, data := describe(256, []element{ip(27, "2001:db8::1"), num(1, 4, 5)})
		client.Write(message(7, 1, uint32(time.Now().Unix()), template, data))
		s := &testSink{serve: accepting}
		var o *flowOutput
		if enabled {
			o = newFlowOutput(testExporter, time.Hour, s.dial)
			o.start()
		}
		ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
		defer cancel()
		var out bytes.Buffer
		if err := collect(ctx, sock, source.Addr(), 50*time.Millisecond, &out, o); err != nil {
			t.Fatal(err)
		}
		if enabled {
			o.close()
		}
		if strings.Contains(out.String(), "2001:db8") || strings.Contains(out.String(), "flow-v1") || !strings.Contains(out.String(), `"octets":5`) {
			t.Fatal(out.String())
		}
		rows := strings.Join(s.received(), "")
		if enabled != strings.Contains(rows, "2001:db8::1") || !enabled && s.dials != 0 {
			t.Fatal(enabled, rows)
		}
	}
}
