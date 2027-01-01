package read

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

// Hold both window requests at the body boundary so scheduler timing cannot
// hide a rejected fifth request or make the history reader look responsible.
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
	arrived := make(chan string, 5)
	release := make(chan struct{})
	var unblock sync.Once
	open := func() { unblock.Do(func() { close(release) }) }
	c := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		arrived <- "ranking"
		<-release
	})
	l := setup(t, c)
	defer open()
	l.add(-1, 17)
	l.add(0, 29)
	l.query(l.admin, "getStatus", nil, 200)
	type result struct {
		name, op string
		w        *httptest.ResponseRecorder
	}
	results := make(chan result, 5)
	// dashboard/pages/overview/overview.js starts these three rankings, then
	// the previous and current windows, without awaiting any of the five.
	launch := func(name, op string, body object) {
		r := req(l.admin, "POST", l.api[op].Path, body)
		if op == "queryWindows" {
			r.Body = &heldBody{ReadCloser: r.Body, arrived: arrived, name: name, release: release}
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
	for _, d := range []string{"dst_port", "protocol", "address"} {
		launch(d, "queryRankings", object{"dimension": d, "range": current, "limit": 5})
	}
	prior := span{l.start.Add(-time.Hour), l.start}
	launch("previous", "queryWindows", object{"range": prior, "source_id": source, "limit": 5000})
	launch("current", "queryWindows", object{"range": current, "source_id": source, "limit": 5000})
	overflow := l.send(l.admin, "POST", l.api["queryWindows"].Path, l.body(), 429)
	if overflow.Header().Get("Retry-After") != "1" {
		t.Fatal("missing retry delay")
	}
	must(t, l.api["queryWindows"].CheckResponse(429, overflow.Header(), overflow.Body.Bytes()))
	open()
	for range 5 {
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
