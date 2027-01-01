package read

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

// Signal after admission, before executing the query. The channel may
// already be closed when the request should go straight to its active slot.
type heldBody struct {
	io.ReadCloser
	arrived chan<- string
	name    string
	release <-chan struct{}
	once    sync.Once
}

func (b *heldBody) Read(buf []byte) (int, error) {
	b.once.Do(func() { b.arrived <- b.name; <-b.release })
	return b.ReadCloser.Read(buf)
}

func TestOverviewComparison(t *testing.T) {
	arrived := make(chan string, 10)
	release := make(chan struct{})
	var unblock sync.Once
	open := func() { unblock.Do(func() { close(release) }) }
	c := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		arrived <- "ranking"
		<-release
	})
	l := setup(t, c)
	defer open()
	pass := rand.Text()
	l.send(l.admin, "POST", "/api/accounts", object{"name": "comparison", "role": "admin", "password": pass}, 201)
	second := l.login("comparison", pass)
	l.add(-1, 17)
	l.add(0, 29)
	l.query(l.admin, "getStatus", nil, 200)
	l.query(second, "getStatus", nil, 200)
	type result struct {
		name, op string
		w        *httptest.ResponseRecorder
	}
	results := make(chan result, 10)
	ready := make(chan struct{})
	close(ready)
	// dashboard/pages/overview/overview.js starts these three rankings, then
	// the previous and current windows, without awaiting any of the five.
	launch := func(cookie *http.Cookie, name, op string, body object) {
		r := req(cookie, "POST", l.api[op].Path, body)
		if op == "queryWindows" {
			r.Body = &heldBody{ReadCloser: r.Body, arrived: arrived, name: name, release: release}
		} else if cookie == second {
			r.Body = &heldBody{ReadCloser: r.Body, arrived: arrived, name: name, release: ready}
		}
		go func() {
			w := httptest.NewRecorder()
			l.handler.ServeHTTP(w, r)
			results <- result{name, op, w}
		}()
		select {
		case <-arrived:
		case got := <-results:
			t.Fatalf("%s completed before release: %d %s", got.name, got.w.Code, got.w.Body.String())
		case <-time.After(4 * time.Second):
			t.Fatal("request stalled", name)
		}
	}
	current := span{l.start, l.start.Add(time.Hour)}
	prior := span{l.start.Add(-time.Hour), l.start}
	// Freeze three database reads. A canceled waiter must return its
	// admission before the second admin fills the remaining three places.
	rank := func(d string) object { return object{"dimension": d, "range": current, "limit": 5} }
	for _, d := range []string{"dst_port", "protocol", "address"} {
		launch(l.admin, d, "queryRankings", rank(d))
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r := req(second, "POST", l.api["queryRankings"].Path, rank("address")).WithContext(ctx)
	r.Body = &heldBody{ReadCloser: r.Body, arrived: arrived, name: "cancel", release: ready}
	done := make(chan int, 1)
	go func() { w := httptest.NewRecorder(); l.handler.ServeHTTP(w, r); done <- w.Code }()
	select {
	case <-arrived:
		cancel()
	case <-time.After(3 * time.Second):
		t.Fatal("waiter not admitted")
	}
	select {
	case code := <-done:
		if code != 504 {
			t.Fatal("canceled waiter", code)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("waiter did not cancel")
	}
	for _, d := range []string{"dst_port", "protocol", "address"} {
		launch(second, d, "queryRankings", rank(d))
	}
	// All six detail admissions are occupied. No backend response has
	// been released, but a third session can still read both summaries.
	l.query(l.viewer, "getStatus", nil, 200)
	l.query(l.viewer, "queryWindows", l.body(), 200)
	for _, cookie := range []*http.Cookie{l.admin, second} {
		launch(cookie, "previous", "queryWindows", object{"range": prior, "source_id": source, "limit": 5000})
		launch(cookie, "current", "queryWindows", object{"range": current, "source_id": source, "limit": 5000})
	}
	for _, op := range []string{"queryWindows", "queryRankings"} {
		overflow := l.send(l.admin, "POST", l.api[op].Path, l.body(), 429)
		if overflow.Header().Get("Retry-After") != "1" {
			t.Fatal("missing retry delay")
		}
		must(t, l.api[op].CheckResponse(429, overflow.Header(), overflow.Body.Bytes()))
	}
	open()
	for range 10 {
		got := <-results
		if got.w.Code != 200 {
			t.Fatal(got.name, got.w.Code)
		}
		must(t, l.api[got.op].CheckResponse(200, got.w.Header(), got.w.Body.Bytes()))
		if got.op == "queryWindows" {
			var data object
			must(t, json.Unmarshal(got.w.Body.Bytes(), &data))
			if data["totals"].(object)["counts"].(object)["octets"] != map[string]string{"previous": "17", "current": "29"}[got.name] {
				t.Fatal("incorrect comparison", got.name)
			}
		}
	}
}
