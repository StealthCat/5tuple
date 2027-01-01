package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// pooled is the client as it was before: Go's default, which keeps connections for reuse.
func pooled(c *client) *client {
	return &client{url: c.url, user: c.user, password: c.password, http: &http.Client{Transport: http.DefaultTransport.(*http.Transport).Clone()}}
}

// A server closes an idle connection just as the next request arrives on it. The sender
// cannot tell whether that request was carried out. The writer must not get into this.
func TestIdleConnection(t *testing.T) {
	var lock sync.Mutex
	requests, connections := 0, map[string]bool{}
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		lock.Lock()
		defer lock.Unlock()
		requests++
		if connections[r.RemoteAddr] {
			panic(http.ErrAbortHandler) // closes without a reply
		}
		connections[r.RemoteAddr] = true
	}))
	defer server.Close()
	db, err := newClient(server.URL, "TEST-ONLY", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name                          string
		db                            *client
		failed, requests, connections int
	}{
		{"reused, as before", pooled(db), 1, 2, 1}, // shows that this server causes the failure
		{"writer", db, 0, 5, 5},
	} {
		lock.Lock()
		requests, connections = 0, map[string]bool{}
		lock.Unlock()
		failed := 0
		for range c.requests {
			if err := c.db.exec(context.Background(), "INSERT", nil); err != nil {
				failed++
			}
		}
		lock.Lock()
		if failed != c.failed || requests != c.requests || len(connections) != c.connections {
			t.Errorf("%s: %d failed, %d requests, %d connections", c.name, failed, requests, len(connections))
		}
		lock.Unlock()
	}
}

// A real failure is still reported, and a request that may have been carried out is not sent again.
func TestNoReplyIsNotRepeated(t *testing.T) {
	var requests atomic.Int32
	lose := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		requests.Add(1)
		panic(http.ErrAbortHandler)
	})
	plain, untrusted := httptest.NewServer(lose), httptest.NewTLSServer(lose)
	defer plain.Close()
	defer untrusted.Close()
	for _, c := range []struct {
		url  string
		want int32
	}{{plain.URL, 1}, {untrusted.URL, 0}} { // an unknown certificate gets no request at all
		db, err := newClient(c.url, "TEST-ONLY", "TEST-ONLY")
		if err != nil {
			t.Fatal(err)
		}
		requests.Store(0)
		err = db.exec(context.Background(), "INSERT", nil)
		if err == nil || errors.Is(err, errNotSent) || surelyNotStored(err, 1) || requests.Load() != c.want {
			t.Errorf("%v after %d requests", err, requests.Load())
		}
	}
}

// The pause between two maintenance runs is as long as ClickHouse keeps an idle connection.
func TestMaintenanceAcrossIdleLimit(t *testing.T) {
	s := startServer(t)
	s.setUp()
	s.expect("test_admin", "SELECT value FROM system.server_settings WHERE name = 'keep_alive_timeout'", "10")
	now := time.Now().UTC()
	s.enable(keep, now.Add(-24*time.Hour))
	m := s.maintainer(now)
	s.maintain(m)
	s.exec("CREATE TABLE flowwatch.test_idle (client String) ENGINE = MergeTree ORDER BY client")

	// ClickHouse closes connections within a few milliseconds of its limit, so many clients
	// write, wait for about that long one after another, and write again.
	const clients = 120
	var all sync.WaitGroup
	var lock sync.Mutex
	failed := map[string]int{}
	start := time.Now()
	for i := range clients {
		for name, db := range map[string]*client{"new": s.client("test_admin"), "old": pooled(s.client("test_admin"))} {
			all.Go(func() {
				time.Sleep(time.Duration(i) * 30 * time.Millisecond)
				for try := range 2 {
					if err := db.exec(context.Background(), fmt.Sprintf("INSERT INTO flowwatch.test_idle VALUES ('%s %d %d')", name, i, try), nil); err != nil {
						lock.Lock()
						failed[name]++
						lock.Unlock()
					}
					if try == 0 {
						time.Sleep(10*time.Second + time.Duration(i%6)*time.Millisecond)
					}
				}
			})
		}
	}
	w := s.writer(now)
	if err := feed(w, flowSpec{sequence: 1, at: now, bytes: `"10"`}.line()); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Until(start.Add(10 * time.Second)))
	if r := s.maintain(m); r.Admitted != 1 {
		t.Errorf("%+v", r)
	}
	all.Wait()
	t.Logf("failed writes of %d: %d with reused connections, %d now", 2*clients, failed["old"], failed["new"])
	if failed["new"] != 0 {
		t.Errorf("%d writes failed", failed["new"])
	}
	s.expect("test_admin", "SELECT count(), uniqExact(client) FROM flowwatch.test_idle WHERE client LIKE 'new %'", fmt.Sprintf("%d\t%d", 2*clients, 2*clients))
	s.expect("test_read_flows", "SELECT count(), sum(bytes_delta) FROM flowwatch.live_flows", "1\t10")
}
