package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// T5 against ClickHouse: the insert is stored, but the answer never arrives. A proxy in
// between waits for the database's answer and then breaks the connection.
func TestLostReply(t *testing.T) {
	s := startServer(t)
	s.setUp()
	now := time.Now().UTC()
	s.enable(keep, now.Add(-24*time.Hour))
	s.maintain(s.maintainer(now))

	for i, c := range []struct {
		name string
		want metrics // of the writer
	}{
		{"retry confirmed", metrics{Received: 1, Written: 1, Batches: 1, Retries: 1}},
		{"deadline passes", metrics{Received: 1, Unconfirmed: 1, Retries: 1}},
	} {
		var passed atomic.Int64
		var inserts int
		proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			req, _ := http.NewRequest(http.MethodPost, s.url+"/?"+r.URL.RawQuery, strings.NewReader(string(body)))
			req.Header = r.Header
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Error(err)
				return
			}
			defer res.Body.Close()
			out, _ := io.ReadAll(res.Body)
			if strings.HasPrefix(string(body), "INSERT") {
				if inserts++; res.StatusCode != http.StatusOK {
					t.Errorf("insert refused: %s", out)
				}
				if inserts == 1 {
					if c.want.Unconfirmed == 1 {
						passed.Store(int64(time.Minute))
					}
					panic(http.ErrAbortHandler)
				}
			}
			w.Header().Set("X-ClickHouse-Summary", res.Header.Get("X-ClickHouse-Summary"))
			w.WriteHeader(res.StatusCode)
			_, _ = w.Write(out)
		}))
		w := s.writer(now)
		var err error
		if w.db, err = newClient(proxy.URL, "test_writer", "TEST-ONLY"); err != nil {
			t.Fatal(err)
		}
		w.mono = func() time.Duration { return time.Duration(passed.Load()) }
		if err := feed(w, flowSpec{sequence: i, at: now, bytes: `"10"`}.line()); err != nil {
			t.Fatal(err)
		}
		proxy.Close()
		if got := w.metrics(); got != c.want {
			t.Errorf("%s: %+v", c.name, got)
		}
		if r := s.maintain(s.maintainer(now)); r.Admitted != 1 {
			t.Errorf("%s: %+v", c.name, r)
		}
		s.expect("test_admin", "SELECT count() FROM flowwatch.events FINAL WHERE sequence = "+string(rune('0'+i)), "1")
	}
	s.expect("test_read_flows", "SELECT count(), sum(bytes_delta) FROM flowwatch.live_flows", "2\t20")
	s.expect("test_read_totals", hourlyTotals, "2\t2\t20")
	s.expect("test_read_totals", dailyTotals, "2\t2\t20")
}
