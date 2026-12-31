package main

import (
	"context"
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
	now      time.Time
	rawHours int
	inserts  []string // bodies, one per try
	// insert decides the outcome of try n, counted from 1. It may move the clock.
	insert func(s *standIn, n int) (status int)
	db     *client
}

func (s *standIn) clock() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.now
}

func (s *standIn) advance(d time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.now = s.now.Add(d)
}

func startStandIn(t *testing.T) *standIn {
	t.Helper()
	s := &standIn{now: time.Now().UTC().Truncate(time.Hour).Add(30 * time.Minute), rawHours: 24}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		sql := r.URL.Query().Get("query") + string(body)
		s.mu.Lock()
		defer s.mu.Unlock()
		switch {
		case strings.HasPrefix(sql, "INSERT"):
			s.inserts = append(s.inserts, string(body))
			if status := s.insert(s, len(s.inserts)); status != http.StatusOK {
				w.WriteHeader(status)
			}
		case strings.Contains(sql, "flowwatch.policy"):
			fmt.Fprintf(w, `{"revision":1,"enabled":true,"since":%d,"changed":0,"raw_hours":%d,"hourly_days":30,"daily_days":30}`, s.now.Add(-20*time.Hour).UnixMilli(), s.rawHours)
		case strings.Contains(sql, "flowwatch.maintenance"):
			fmt.Fprintf(w, `{"at":%d}`, s.now.UnixMilli())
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
	w, err := newWriter(s.db)
	if err != nil {
		t.Fatal(err)
	}
	w.now, w.batchWait, w.backoff = s.clock, 50*time.Millisecond, time.Millisecond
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

func sendAll(t *testing.T, w *writer, lines ...string) metrics {
	t.Helper()
	if err := w.read(context.Background(), strings.NewReader(strings.Join(lines, ""))); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := w.run(ctx); err != nil {
		t.Fatal(err)
	}
	w.settle()
	return w.metrics()
}

func (s *standIn) sequences(try int) string {
	var out []string
	for _, m := range regexp.MustCompile(`"sequence":(\d+)`).FindAllStringSubmatch(s.inserts[try-1], -1) {
		out = append(out, m[1])
	}
	return strings.Join(out, ",")
}

func ok(*standIn, int) int { return http.StatusOK }

// The 60 seconds start when the collector receives the record, not when it arrives here.
func TestDeadlineStartsAtReceipt(t *testing.T) {
	s := startStandIn(t)
	s.insert = ok
	got := sendAll(t, s.writer(t), s.flow(1, 59*time.Second), s.flow(2, time.Minute), s.flow(3, 61*time.Second), s.flow(4, 0))
	if len(s.inserts) != 1 || s.sequences(1) != "1,4" || got.Written != 2 || got.DroppedTooOld != 2 {
		t.Errorf("%d tries, %+v", len(s.inserts), got)
	}
}

// A receipt time in the future must not buy more time.
func TestFutureReceiptGainsNothing(t *testing.T) {
	s := startStandIn(t)
	s.insert = func(s *standIn, n int) int {
		s.now = s.now.Add(time.Minute)
		return http.StatusServiceUnavailable
	}
	got := sendAll(t, s.writer(t), s.flow(1, -4*time.Minute))
	if len(s.inserts) != 1 || got.DroppedTooOld != 1 {
		t.Errorf("%d tries, %+v", len(s.inserts), got)
	}
}

// Each event has its own deadline during retries, whatever its place in the batch.
func TestDeadlineDuringRetries(t *testing.T) {
	s := startStandIn(t)
	s.insert = func(s *standIn, n int) int {
		if n == 3 {
			return http.StatusOK
		}
		s.now = s.now.Add(2 * time.Second)
		return http.StatusServiceUnavailable
	}
	got := sendAll(t, s.writer(t), s.flow(1, 0), s.flow(2, 58*time.Second), s.flow(3, 10*time.Second), s.flow(4, 57*time.Second))
	if len(s.inserts) != 3 || s.sequences(1) != "1,2,3,4" || s.sequences(2) != "1,3,4" || s.sequences(3) != "1,3" {
		t.Errorf("tries: %q", s.inserts)
	}
	if got.Written != 2 || got.DroppedTooOld != 2 || got.Retries != 2 {
		t.Errorf("%+v", got)
	}
}

// Real clock: a request to a database that hangs ends at the deadline, and so does the
// wait of an event that is queued behind it.
func TestDeadlineEndsStalledRequest(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		switch sql := r.URL.Query().Get("query") + string(body); {
		case strings.HasPrefix(sql, "INSERT"):
			<-release
		case strings.Contains(sql, "flowwatch.policy"):
			fmt.Fprintf(w, `{"revision":1,"enabled":true,"since":0,"changed":0,"raw_hours":24,"hourly_days":30,"daily_days":30}`)
		case strings.Contains(sql, "flowwatch.maintenance"):
			fmt.Fprintf(w, `{"at":%d}`, time.Now().UnixMilli())
		default:
			fmt.Fprint(w, `{"until":0}`)
		}
	}))
	defer server.Close()
	defer close(release)
	db, err := newClient(server.URL, "TEST-ONLY", "")
	if err != nil {
		t.Fatal(err)
	}
	w, err := newWriter(db)
	if err != nil {
		t.Fatal(err)
	}
	w.batchSize = 1
	now := time.Now()
	began := time.Now()
	got := sendAll(t, w, receivedAt(deadlineFlow(1, now, now), now.Add(-59*time.Second)), receivedAt(deadlineFlow(2, now, now), now.Add(-59*time.Second)))
	if took := time.Since(began); got.DroppedTooOld != 2 || took > 4*time.Second {
		t.Errorf("took %s, %+v", took, got)
	}
}

// A shorter limit applies to what is already queued: expired events are not sent
// again, and the others get the shorter expiry.
func TestPolicyTightenedDuringRetries(t *testing.T) {
	s := startStandIn(t)
	s.insert = func(s *standIn, n int) int {
		if n == 1 {
			s.rawHours = 2
			return http.StatusServiceUnavailable
		}
		return http.StatusOK
	}
	now := s.clock()
	got := sendAll(t, s.writer(t), receivedAt(deadlineFlow(1, now.Add(-3*time.Hour), now), now), s.flow(2, 0))
	if len(s.inserts) != 2 || s.sequences(1) != "1,2" || s.sequences(2) != "2" || got.RejectedExpired != 1 || got.Written != 1 {
		t.Fatalf("tries: %q, %+v", s.inserts, got)
	}
	for try, hours := range []time.Duration{24, 2} {
		want := `"expires_at":"` + dateTime(now.Truncate(time.Hour).Add(hours*time.Hour)) + `"`
		if !strings.Contains(s.inserts[try], want) {
			t.Errorf("try %d lacks %s: %s", try+1, want, s.inserts[try])
		}
	}
}
