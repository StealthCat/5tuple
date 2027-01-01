package savedviews

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"
)

var origin = time.Date(2026, 12, 1, 14, 0, 20, 0, time.UTC)

const definition = `{"version":1,"name":"Daily check","minutes":60,"end_utc":null,"filter":{"address":["192.0.2.1"]},"columns":["src_addr","protocol"]}`
const save = `{"action":"save","view":` + definition + `}`

type fixture struct {
	*Store
	grant Grant
	at    time.Time
}

func setup() *fixture {
	f := &fixture{at: origin, grant: Grant{Owner: "operator-a", ReadDetail: true, Retention: 6 * time.Hour, Until: origin.Add(12 * time.Hour)}}
	f.Store = New(func(*http.Request) Grant { return f.grant }, func(body []byte) error {
		var q struct {
			Range  map[string]time.Time
			Filter map[string][]string
		}
		if json.Unmarshal(body, &q) != nil || !q.Range["from_utc"].Before(q.Range["to_utc"]) || q.Filter["unsupported"] != nil {
			return errors.New("invalid query")
		}
		return nil
	}, func() time.Time { return f.at })
	return f
}

func (f *fixture) call(t *testing.T, body string, code int) string {
	t.Helper()
	r := httptest.NewRequest("POST", "/saved-views", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	f.ServeHTTP(w, r)
	if w.Code != code || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("status %d, want %d with no-store", w.Code, code)
	}
	if code >= 400 && w.Body.Len() != 0 {
		t.Fatal("error disclosed data")
	}
	return w.Body.String()
}

func (f *fixture) save(t *testing.T) string {
	t.Helper()
	var s summary
	b := f.call(t, save, 201)
	if json.Unmarshal([]byte(b), &s) != nil || !regexp.MustCompile("^[a-f0-9]{32}$").MatchString(s.ID) || strings.Contains(b, "192.0") {
		t.Fatal("bad handle")
	}
	return s.ID
}
func cmd(op, id string) string { return `{"action":"` + op + `","id":"` + id + `"}` }

func TestPrivateLifecycle(t *testing.T) {
	f := setup()
	id := f.save(t)
	f.grant.Owner = "operator-b"
	other := f.save(t)
	if other == id {
		t.Fatal("collision")
	}
	for _, op := range []string{"get", "rename", "delete"} {
		f.call(t, cmd(op, id), 404)
	}
	list := f.call(t, `{"action":"list"}`, 200)
	if strings.Contains(list, id) || strings.Contains(list, "192.0") || !strings.Contains(list, other) {
		t.Fatal("cross-account data")
	}
	f.grant.Owner = "operator-a"
	f.call(t, `{"action":"rename","id":"`+id+`","name":"Updated"}`, 200)
	var v Definition
	b := f.call(t, cmd("get", id), 200)
	if json.Unmarshal([]byte(b), &v) != nil || v.Name != "Updated" || v.End != nil || len(v.Columns) != 2 || !strings.Contains(b, "192.0.2.1") {
		t.Fatal("definition lost")
	}
	f.call(t, cmd("delete", id), 204)
	f.call(t, cmd("get", id), 404)
	f.grant.Owner = "operator-b"
	f.call(t, cmd("get", other), 200)
}

func TestDenialAfterWait(t *testing.T) {
	f := setup()
	id := f.save(t)
	for _, body := range []string{cmd("get", id), save} {
		for _, status := range []int{401, 403, 503} {
			calls := 0
			f.authorize = func(*http.Request) Grant {
				calls++
				if calls == 1 {
					return f.grant
				}
				return Grant{Denied: status}
			}
			f.call(t, body, status)
			if calls != 2 || len(f.entries) != 1 || f.entries[id].Name != "Daily check" {
				t.Fatal("denial changed private state")
			}
		}
	}
}

func TestRecheckAndRevoke(t *testing.T) {
	f := setup()
	id := f.save(t)
	f.grant.ReadDetail = false
	f.call(t, "invalid JSON", 403)
	f.call(t, cmd("get", id), 403)
	f.grant.ReadDetail = true
	calls := 0
	f.authorize = func(*http.Request) Grant {
		calls++
		if calls == 2 {
			f.grant.Owner = "operator-b"
		}
		return f.grant
	}
	f.call(t, cmd("get", id), 403)
	f.Revoke("operator-a")
	f.grant.Owner = "operator-a"
	f.call(t, cmd("get", id), 404)
	f.grant.Retention = 0
	f.call(t, save, 403)
}

func TestVersionExpiryAndValidation(t *testing.T) {
	f := setup()
	for _, bad := range []string{
		strings.Replace(save, "version\":1", "version\":2", 1),
		strings.Replace(save, "address", "unsupported", 1),
		strings.Replace(save, "protocol", "src_addr", 1),
		strings.Replace(save, "protocol", "cookie", 1),
		strings.Replace(save, "null", `"2026-12-01T09:00:00Z"`, 1),
		strings.Replace(save, "null", `"2026-12-01T14:01:00Z"`, 1),
		strings.Replace(save, "Daily check", " ", 1),
		strings.Replace(save, `"action"`, `"owner":"operator-b","action"`, 1),
		save + "{}", strings.Repeat(" ", 17000) + save,
	} {
		f.call(t, bad, 400)
	}
	id := f.save(t)
	v := f.entries[id]
	v.Version = 42
	f.entries[id] = v
	f.call(t, cmd("get", id), 409)
	f.call(t, cmd("delete", id), 204)
	fixed := strings.Replace(save, "null", `"2026-12-01T12:00:00Z"`, 1)
	var item summary
	if json.Unmarshal([]byte(f.call(t, fixed, 201)), &item) != nil {
		t.Fatal("fixed view")
	}
	f.at = time.Date(2026, 12, 1, 17, 0, 0, 0, time.UTC)
	f.call(t, cmd("get", item.ID), 404)
	id = f.save(t)
	f.grant.Until = f.at.Add(time.Minute)
	f.call(t, cmd("get", id), 200)
	f.grant.Until = origin.Add(24 * time.Hour)
	f.at = f.at.Add(time.Minute)
	f.Purge()
	f.call(t, cmd("get", id), 404)
}
