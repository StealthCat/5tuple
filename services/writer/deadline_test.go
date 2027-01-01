package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// These tests need no database. A stand-in answers the writer's questions about the
// policy and records what it tries to insert.

var receivedField = regexp.MustCompile(`"received_utc":"[^"]*"`)

func receivedAt(lines string, t time.Time) string {
	return receivedField.ReplaceAllString(lines, `"received_utc":"`+t.UTC().Format(time.RFC3339Nano)+`"`)
}

var bytesField = regexp.MustCompile(`"bytes_delta":"[^"]*"`)

type standIn struct {
	mu       sync.Mutex
	now      time.Time     // the host's clock
	passed   time.Duration // the monotonic clock
	since    time.Time     // when storage was enabled
	disabled bool
	lastRun  time.Duration // how long ago maintenance ran
	rawHours int
	inserts  []string // bodies, one per try
	// insert decides the outcome of try n, counted from 1. It may move the clocks.
	insert func(s *standIn, n int) outcome
	db     *client
}

func (s *standIn) clock() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.now
}

func (s *standIn) mono() time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.passed
}

// pass lets time pass on both clocks. Only insert may call it, which holds the lock.
func (s *standIn) pass(d time.Duration) {
	s.now, s.passed = s.now.Add(d), s.passed+d
}

// decoded returns the rows of an insert as JSON Lines.
func decoded(sql string) string {
	_, sql, _ = strings.Cut(sql, "CAST('")
	sql, _, _ = strings.Cut(sql, "' AS Array(Tuple(")
	unescape := strings.NewReplacer(`\\`, `\`, `\'`, `'`)
	rest := unescape.Replace(sql)
	var value func() any
	list := func(end byte) []any {
		out := []any{}
		for rest = rest[1:]; rest[0] != end; {
			if out = append(out, value()); rest[0] == ',' {
				rest = rest[1:]
			}
		}
		rest = rest[1:]
		return out
	}
	value = func() any {
		switch rest[0] {
		case '[':
			return list(']')
		case '(':
			return list(')')
		case '\'':
			i := 1
			for ; rest[i] != '\''; i++ {
				if rest[i] == '\\' {
					i++
				}
			}
			text := unescape.Replace(rest[1:i])
			rest = rest[i+1:]
			return text
		}
		i := strings.IndexAny(rest, ",)")
		number := rest[:i]
		rest = rest[i:]
		if number == "NULL" {
			return nil
		}
		return json.Number(number)
	}
	var b strings.Builder
	for _, row := range value().([]any) {
		named := map[string]any{}
		for i, v := range row.([]any) {
			name, _, _ := strings.Cut(columns[i], " ")
			named[name] = v
		}
		_ = json.NewEncoder(&b).Encode(named)
	}
	return b.String()
}

type outcome int

const (
	stored  outcome = iota
	refused         // a definite error before anything was stored
	lost            // the connection breaks without an answer
	taken           // another statement has the same query ID
)

func startStandIn(t *testing.T) *standIn {
	t.Helper()
	s := &standIn{now: time.Now().UTC().Truncate(time.Hour).Add(30 * time.Minute), rawHours: 24}
	s.since = s.now.Add(-20 * time.Hour)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		sql := string(body)
		s.mu.Lock()
		defer s.mu.Unlock()
		switch {
		case strings.HasPrefix(sql, "INSERT"):
			s.inserts = append(s.inserts, decoded(sql))
			w.Header().Set("X-ClickHouse-Summary", fmt.Sprintf(`{"written_rows":"%d"}`, strings.Count(decoded(sql), "\n")))
			switch s.insert(s, len(s.inserts)) {
			case refused:
				w.Header().Set("X-ClickHouse-Exception-Code", "202")
				w.WriteHeader(http.StatusInternalServerError)
			case taken:
				w.Header().Set("X-ClickHouse-Exception-Code", "216")
				w.WriteHeader(http.StatusInternalServerError)
			case lost:
				panic(http.ErrAbortHandler)
			}
		case strings.Contains(sql, "flowwatch.policy"):
			fmt.Fprintf(w, `{"revision":1,"enabled":%t,"since":%d,"changed":0,"raw_hours":%d,"hourly_days":30,"daily_days":30,"counted":1}`, !s.disabled, s.since.UnixMilli(), s.rawHours)
		case strings.Contains(sql, "flowwatch.maintenance"):
			fmt.Fprintf(w, `{"at":%d}`, s.now.Add(-s.lastRun).UnixMilli())
		default:
			fmt.Fprint(w, `{"until":0}`)
		}
	}))
	t.Cleanup(server.Close)
	var err error
	if s.db, err = newClient(server.URL, "TEST-ONLY", ""); err != nil {
		t.Fatal(err)
	}
	return s
}

func (s *standIn) writer(t *testing.T) *writer {
	t.Helper()
	w, err := newWriter(s.db, anyPolicy{}, granted)
	if err != nil {
		t.Fatal(err)
	}
	w.now, w.mono, w.batchWait, w.backoff = s.clock, s.mono, 50*time.Millisecond, time.Millisecond
	return w
}

// flow has the given age since the collector received it.
func (s *standIn) flow(sequence int, age time.Duration) string {
	at := s.clock().Add(-age)
	return receivedAt(deadlineFlow(sequence, at, at), at)
}

func deadlineFlow(sequence int, ended, exported time.Time) string {
	const layout = "2006-01-02T15:04:05Z"
	return fmt.Sprintf(`{"schema":"flow-v1","kind":"flow","exporter_id":"%032d","session_id":"%032d","observation_domain":1,"template_id":256,"template_revision":1,`+
		`"export_utc":%q,"received_utc":%q,"sequence":%d,"set_index":0,"record_index":0,"flow":{"end_utc":%q,"bytes_delta":"%d"}}`+"\n",
		1, 2, exported.UTC().Format(layout), exported.UTC().Format(layout), sequence, ended.UTC().Format(layout), sequence)
}

// sendAll runs the writer to its end and checks that every event has one outcome.
func sendAll(t *testing.T, w *writer, lines ...string) metrics {
	t.Helper()
	if err := w.read(context.Background(), strings.NewReader(strings.Join(lines, ""))); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := w.run(ctx); err != nil && !errors.Is(err, errDisabled) {
		t.Fatal(err)
	}
	w.settle()
	m := w.metrics()
	checkSum(t, m)
	return m
}

func checkSum(t *testing.T, m metrics) {
	t.Helper()
	if sum := m.Written + m.Unconfirmed + m.Capabilities + m.RejectedInvalid + m.RejectedExpired + m.RejectedFuture + m.RejectedBeforeEnable +
		m.RejectedReceiptFuture + m.RejectedReceiptOld + m.DroppedAtStart + m.DroppedQueueFull + m.DroppedTooOld + m.DroppedRefused + m.DroppedDisabled; sum != m.Received {
		t.Errorf("outcomes add up to %d, not %d: %+v", sum, m.Received, m)
	}
}

func (s *standIn) sequences(try int) string {
	var out []string
	for _, m := range regexp.MustCompile(`"sequence":(\d+)`).FindAllStringSubmatch(s.inserts[try-1], -1) {
		out = append(out, m[1])
	}
	return strings.Join(out, ",")
}

func store(*standIn, int) outcome { return stored }

// T1: the 60 seconds start when the collector receives the record, not when it arrives
// here. A receipt slightly in the future is accepted, but gains nothing.
func TestDeadlineStartsAtReceipt(t *testing.T) {
	for _, c := range []struct {
		age, left time.Duration
		want      metrics
	}{
		{age: 0, left: time.Minute},
		{age: 54 * time.Second, left: 6 * time.Second},
		{age: time.Minute - time.Millisecond, left: time.Millisecond},
		{age: time.Minute, want: metrics{RejectedReceiptOld: 1}},
		{age: time.Hour, want: metrics{RejectedReceiptOld: 1}},
		{age: -time.Second, left: time.Minute},
		{age: -time.Second - time.Millisecond, want: metrics{RejectedReceiptFuture: 1}},
		{age: -4 * time.Minute, want: metrics{RejectedReceiptFuture: 1}},
	} {
		s := startStandIn(t)
		s.passed = 123 * time.Hour // the origin of the monotonic clock means nothing
		w := s.writer(t)
		at := s.clock()
		if err := w.read(context.Background(), strings.NewReader(receivedAt(deadlineFlow(1, at, at), at.Add(-c.age)))); err != nil {
			t.Fatal(err)
		}
		c.want.Received = 1
		if got := w.metrics(); got != c.want {
			t.Errorf("received %s ago: %+v", c.age, got)
		}
		if len(w.queue.items) == 1 != (c.left > 0) || c.left > 0 && w.queue.items[0].deadline-s.passed != c.left {
			t.Errorf("received %s ago: want %s left, queue %+v", c.age, c.left, w.queue.items)
		}
	}
}

// Received before storage was enabled, although the exporter's clock runs ahead and
// makes the flow look newer.
func TestReceiptBeforeEnable(t *testing.T) {
	s := startStandIn(t)
	s.insert = store
	now := s.clock()
	s.since = now.Add(-10 * time.Second)
	got := sendAll(t, s.writer(t), receivedAt(deadlineFlow(1, now, now), now.Add(-40*time.Second)), receivedAt(deadlineFlow(2, now, now), now.Add(-10*time.Second)))
	if len(s.inserts) != 1 || s.sequences(1) != "2" || got.RejectedBeforeEnable != 1 || got.Written != 1 {
		t.Errorf("%q, %+v", s.inserts, got)
	}
}

// Each event has its own deadline during retries, whatever its place in the batch.
func TestDeadlineDuringRetries(t *testing.T) {
	s := startStandIn(t)
	s.insert = func(s *standIn, n int) outcome {
		if n == 3 {
			return stored
		}
		s.pass(2 * time.Second)
		return refused
	}
	got := sendAll(t, s.writer(t), s.flow(1, 0), s.flow(2, 58*time.Second), s.flow(3, 10*time.Second), s.flow(4, 57*time.Second))
	if len(s.inserts) != 3 || s.sequences(1) != "1,2,3,4" || s.sequences(2) != "1,3,4" || s.sequences(3) != "1,3" {
		t.Errorf("tries: %q", s.inserts)
	}
	if got.Written != 2 || got.DroppedTooOld != 2 || got.Retries != 2 {
		t.Errorf("%+v", got)
	}
}

// T6: the host's clock is set back while events wait. Neither limit gets longer.
func TestClockSetBack(t *testing.T) {
	t.Run("memory limit, mixed batch", func(t *testing.T) {
		s := startStandIn(t)
		s.insert = func(s *standIn, n int) outcome {
			if n > 1 {
				return stored
			}
			s.pass(3 * time.Second)
			s.now = s.now.Add(-30 * time.Minute)
			return refused
		}
		got := sendAll(t, s.writer(t), s.flow(1, 58*time.Second), s.flow(2, 10*time.Second), s.flow(3, 57*time.Second), s.flow(4, 0))
		if len(s.inserts) != 2 || s.sequences(2) != "2,4" || got.DroppedTooOld != 2 || got.Written != 2 {
			t.Errorf("%q, %+v", s.inserts, got)
		}
	})
	t.Run("memory limit, full queue", func(t *testing.T) {
		s := startStandIn(t)
		s.insert = store
		w := s.writer(t)
		w.queue.limit, w.block = 3, true
		lines := s.flow(1, 58*time.Second) + s.flow(2, 10*time.Second) + s.flow(3, 57*time.Second) + s.flow(4, 0)
		read := make(chan error, 1)
		go func() { read <- w.read(context.Background(), strings.NewReader(lines)) }()
		waitFor(t, func() bool { return w.metrics().Received == 4 }) // the last one waits for room
		s.mu.Lock()
		s.pass(3 * time.Second)
		s.now = s.now.Add(-30 * time.Minute)
		s.mu.Unlock()
		if err := w.run(context.Background()); err != nil {
			t.Fatal(err)
		}
		if err := <-read; err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(s.allSequences(), ","); got != "2,4" || w.metrics().DroppedTooOld != 2 {
			t.Errorf("stored %s, %+v", got, w.metrics())
		}
	})
	t.Run("retention", func(t *testing.T) {
		s := startStandIn(t)
		s.rawHours = 2
		// One second before the writer stops accepting the hour that began two hours ago.
		s.now = s.now.Truncate(time.Hour).Add(time.Hour - acceptMargin - time.Second)
		s.insert = func(s *standIn, n int) outcome {
			if n > 1 {
				return stored
			}
			s.pass(2 * time.Second)
			s.now = s.now.Add(-30 * time.Minute)
			return refused
		}
		now := s.clock()
		got := sendAll(t, s.writer(t), receivedAt(deadlineFlow(1, now.Truncate(time.Hour).Add(-time.Hour), now), now), s.flow(2, 0))
		if len(s.inserts) != 2 || s.sequences(1) != "1,2" || s.sequences(2) != "2" || got.RejectedExpired != 1 {
			t.Errorf("%q, %+v", s.inserts, got)
		}
	})
}

func (s *standIn) allSequences() (out []string) {
	for i := range s.inserts {
		out = append(out, s.sequences(i+1))
	}
	return out
}

// With -block, an event waits for room only until its own deadline.
func TestBlockedInputEndsAtDeadline(t *testing.T) {
	s := startStandIn(t)
	w := s.writer(t)
	w.queue.limit, w.block = 1, true
	began := time.Now()
	w.mono = func() time.Duration { return time.Since(began) }
	if err := w.read(context.Background(), strings.NewReader(s.flow(1, 0)+s.flow(2, 59500*time.Millisecond))); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(began); w.metrics().DroppedTooOld != 1 || took < 400*time.Millisecond || took > 5*time.Second {
		t.Errorf("took %s, %+v", took, w.metrics())
	}
}

// T2 and T3, on the real clocks: whatever holds an event up, it is given up at its
// deadline, and a younger one in the same batch is stored.
func TestDeadlineAtEveryStage(t *testing.T) {
	for _, stage := range []string{"queue", "batch wait", "policy check", "request", "pause"} {
		t.Run(stage, func(t *testing.T) {
			t.Parallel()
			hang := func(r *http.Request) { <-r.Context().Done() }
			var mu sync.Mutex
			var inserts []string
			held := false
			hold := func(at string) bool { // true once
				mu.Lock()
				defer mu.Unlock()
				first := at == stage && !held
				held = held || first
				return first
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				switch sql := r.URL.Query().Get("query") + string(body); {
				case strings.HasPrefix(sql, "INSERT"):
					if hold("request") {
						hang(r)
					}
					mu.Lock()
					inserts = append(inserts, decoded(string(body)))
					mu.Unlock()
					w.Header().Set("X-ClickHouse-Summary", fmt.Sprintf(`{"written_rows":"%d"}`, strings.Count(decoded(string(body)), "\n")))
					if hold("pause") {
						w.Header().Set("X-ClickHouse-Exception-Code", "202")
						w.WriteHeader(http.StatusInternalServerError)
					}
				case strings.Contains(sql, "flowwatch.policy"):
					if hold("policy check") {
						hang(r)
					}
					fmt.Fprint(w, `{"revision":1,"enabled":true,"since":0,"changed":0,"raw_hours":24,"hourly_days":30,"daily_days":30,"counted":1}`)
				default:
					fmt.Fprintf(w, `{"at":%d}`, time.Now().UnixMilli())
				}
			}))
			defer server.Close()
			db, err := newClient(server.URL, "TEST-ONLY", "")
			if err != nil {
				t.Fatal(err)
			}
			w, err := newWriter(db, anyPolicy{}, granted)
			if err != nil {
				t.Fatal(err)
			}
			w.batchWait, w.backoff = 10*time.Millisecond, 10*time.Millisecond
			if stage == "pause" {
				w.backoff = 4 * time.Second
			}
			if stage == "batch wait" {
				w.batchWait = 2 * time.Second
			}
			input, sender := io.Pipe()
			go func() { _ = w.read(context.Background(), input) }()
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			began := time.Now()
			flow := func(sequence int, age time.Duration) string {
				return receivedAt(deadlineFlow(sequence, began, began), began.Add(-age))
			}
			_, _ = io.WriteString(sender, flow(1, 59*time.Second)+flow(2, 0))
			if stage == "queue" { // nobody takes events out until it is too late
				time.Sleep(1100 * time.Millisecond)
			}
			done := make(chan error, 1)
			go func() { done <- w.run(ctx) }()
			// Never kept longer than the deadline and one sweep of the queue.
			waitFor(t, func() bool { m := w.metrics(); return m.DroppedTooOld+m.Unconfirmed == 1 })
			if took := time.Since(began); took < 900*time.Millisecond || took > 2700*time.Millisecond {
				t.Errorf("given up after %s, want about 1s", took)
			}
			sender.Close()
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			w.settle()
			got := w.metrics()
			checkSum(t, got)
			last := inserts[len(inserts)-1]
			if got.Written != 1 || strings.Contains(last, `"sequence":1,`) || !strings.Contains(last, `"sequence":2,`) {
				t.Errorf("%+v, last insert %s", got, last)
			}
			// Only a request that was under way leaves doubt.
			if wantDoubt := stage == "request"; (got.Unconfirmed == 1) != wantDoubt {
				t.Errorf("%+v", got)
			}
		})
	}
}

// T5: an insert without a definite answer is neither lost nor written, and that is
// remembered however the event ends.
func TestUnconfirmed(t *testing.T) {
	old := 58 * time.Second
	for _, c := range []struct {
		name  string
		tries func(*standIn, int) outcome
		want  metrics
	}{
		{"answer lost, retry confirmed", func(_ *standIn, n int) outcome {
			return []outcome{lost, stored}[n-1]
		}, metrics{Written: 2, Batches: 1, Retries: 1}},
		{"answer lost, one reaches its deadline", func(s *standIn, n int) outcome {
			s.pass(2 * time.Second)
			return []outcome{lost, stored}[n-1]
		}, metrics{Written: 1, Unconfirmed: 1, Batches: 1, Retries: 1}},
		{"answer lost, then refused until the deadline", func(s *standIn, n int) outcome {
			s.pass(20 * time.Second)
			return []outcome{lost, refused, refused}[n-1]
		}, metrics{Unconfirmed: 2, Retries: 3}},
		{"refused until the deadline", func(s *standIn, n int) outcome {
			s.pass(20 * time.Second)
			return refused
		}, metrics{DroppedTooOld: 2, Retries: 3}},
		{"answer lost, then storage disabled", func(s *standIn, n int) outcome {
			s.disabled = true
			return lost
		}, metrics{Unconfirmed: 2, Retries: 1}},
		{"refused, then storage disabled", func(s *standIn, n int) outcome {
			s.disabled = true
			return refused
		}, metrics{DroppedDisabled: 2, Retries: 1}},
		{"answer lost, then a shorter limit", func(s *standIn, n int) outcome {
			s.rawHours = 2
			s.pass(100 * time.Millisecond)
			s.now = s.now.Add(2 * time.Hour) // the hour of both events has passed
			return lost
		}, metrics{Unconfirmed: 2, Retries: 1}},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := startStandIn(t)
			s.insert = c.tries
			got := sendAll(t, s.writer(t), s.flow(1, 0), s.flow(2, old))
			c.want.Received = 2
			if got != c.want {
				t.Errorf("\n got %+v\nwant %+v", got, c.want)
			}
			for _, field := range []string{"content_hash", "ingest_order"} { // the same on every try
				find := regexp.MustCompile(`"` + field + `":\d+`)
				if n := len(s.inserts); n > 1 && find.FindString(s.inserts[0]) != find.FindString(s.inserts[n-1]) {
					t.Errorf("%s changed between tries", field)
				}
			}
		})
	}
	t.Run("answer lost, then stopped with more in the queue", func(t *testing.T) {
		s := startStandIn(t)
		ctx, cancel := context.WithCancel(context.Background())
		s.insert = func(*standIn, int) outcome { cancel(); return lost }
		w := s.writer(t)
		w.batchSize = 1
		if err := w.read(ctx, strings.NewReader(s.flow(1, 0)+s.flow(2, 0)+s.flow(3, 0))); err != nil {
			t.Fatal(err)
		}
		if err := w.run(ctx); err == nil {
			t.Error("want an error")
		}
		w.settle()
		if m := w.metrics(); m.Unconfirmed != 1 || m.DroppedDisabled != 2 {
			t.Errorf("%+v", m)
		}
		checkSum(t, w.metrics())
	})
}

func TestSurelyNotStored(t *testing.T) {
	for _, c := range []struct {
		err   error
		hours int
		want  bool
	}{
		{errNotSent, 3, true}, {errors.New("no reply"), 1, false}, {&dbError{502, ""}, 1, false},
		{&dbError{500, "497"}, 3, true}, {&dbError{500, "159"}, 1, false}, {&dbError{500, "9999"}, 1, false},
		{&dbError{500, "243"}, 1, true}, {&dbError{500, "243"}, 2, false}, // disk full halfway through
	} {
		if got := surelyNotStored(c.err, c.hours); got != c.want {
			t.Errorf("%v, %d hours: %v", c.err, c.hours, got)
		}
	}
	db, err := newClient("http://127.0.0.1:1", "TEST-ONLY", "") // nothing listens here
	if err != nil {
		t.Fatal(err)
	}
	if err := db.exec(context.Background(), "SELECT 1", nil); !errors.Is(err, errNotSent) || !retryable(err) {
		t.Errorf("got %v", err)
	}
}

// Limits belong to an opt-in. If somebody changes them anyway, nothing more is sent, not even
// again, and the writer ends.
func TestLimitsChangedDuringRetries(t *testing.T) {
	s := startStandIn(t)
	s.insert = func(s *standIn, n int) outcome {
		s.rawHours = 2
		return refused
	}
	w := s.writer(t)
	err := feed(w, s.flow(1, 0)+s.flow(2, 0))
	if got := w.metrics(); !errors.Is(err, errDisabled) || len(s.inserts) != 1 || got.Written != 0 || got.DroppedDisabled != 2 {
		t.Fatalf("%v, tries: %q, %+v", err, s.inserts, got)
	}
	checkSum(t, w.metrics())
}
