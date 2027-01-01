// This test-only process connects Playwright to the real handler with in-memory
// requests. No listening socket, session service, real records or access tokens.
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"time"

	saved "github.com/StealthCat/FlowWatch/features/saved-views"
)

func main() {
	var message struct {
		User    string
		Command json.RawMessage
	}
	// Only the synthetic fixture query is admissible in this harness.
	check := func(raw []byte) error {
		var q struct{ Filter json.RawMessage }
		if json.Unmarshal(raw, &q) != nil || (len(q.Filter) > 0 && string(q.Filter) != `{"address":["192.0.2.0/24"],"vlan":[0]}`) {
			return errors.New("unexpected synthetic query")
		}
		return nil
	}
	now := func() time.Time { return time.Date(2026, 12, 1, 14, 0, 20, 0, time.UTC) }
	store := saved.New(func(*http.Request) saved.Grant {
		return saved.Grant{Owner: message.User, ReadDetail: message.User == "alpha" || message.User == "beta", Retention: 24 * time.Hour, Until: now().Add(time.Hour)}
	}, check, now)
	in := bufio.NewScanner(os.Stdin)
	out := json.NewEncoder(os.Stdout)
	for in.Scan() {
		if json.Unmarshal(in.Bytes(), &message) != nil {
			return
		}
		r := httptest.NewRequest("POST", "/fixture", bytes.NewReader(message.Command))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		store.ServeHTTP(w, r)
		var data any
		if w.Code < 300 && w.Code != 204 {
			if json.Unmarshal(w.Body.Bytes(), &data) != nil {
				return
			}
		}
		kind := map[int]string{403: "denied", 404: "missing", 409: "incompatible"}[w.Code]
		if out.Encode(map[string]any{"ok": w.Code < 300, "kind": kind, "data": data}) != nil {
			return
		}
	}
}
