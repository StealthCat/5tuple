package main

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/StealthCat/FlowWatch/services/summary"
)

func TestLoopbackEntry(t *testing.T) {
	t.Setenv("FLOWWATCH_FLOW_OUTPUT", "off")
	t.Setenv("FLOWWATCH_DETAIL_STORAGE", "off")
	dir := t.TempDir()
	path := filepath.Join(dir, "history.db")
	db, err := summary.Create(path, summary.Policy{Retention: time.Hour, MaxWindows: 10})
	if err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	args := []string{"-contracts", "../../../contracts/api", "-history", path, "-summary-retention", "1h",
		"-source", "00000000000000000000000000000001", "-accounts", filepath.Join(dir, "accounts.json"), "-cert", "trial.crt", "-key", "trial.key"}
	calls := 0
	serve := func(s *http.Server, cert, key string) error {
		calls++
		if s.Addr != "127.0.0.1:8443" || s.TLSConfig == nil || cert != "trial.crt" || key != "trial.key" {
			t.Fatal("listener")
		}
		w := httptest.NewRecorder()
		s.Handler.ServeHTTP(w, httptest.NewRequest("GET", "https://"+s.Addr+"/api/v1/status", nil))
		if w.Code != 401 || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("unprotected status")
		}
		return nil
	}
	if err := run(args, serve); err != nil {
		t.Fatal(err)
	}
	if err := run(append(args, "-listen", "0.0.0.0:8443"), serve); err == nil {
		t.Fatal("public bind")
	}
	t.Setenv("FLOWWATCH_FLOW_OUTPUT", "on")
	t.Setenv("FLOWWATCH_DETAIL_STORAGE", "on")
	t.Setenv("FLOWWATCH_READ_USER", "reader")
	t.Setenv("FLOWWATCH_READ_PASSWORD", "fixture")
	unset(t, "FLOWWATCH_READ_PASSWORD_FILE")
	if err := run(append(args, "-detail-url", "http://example.invalid:8123", "-detail-retention", "24h"), serve); err == nil {
		t.Fatal("external storage")
	}
	if calls != 1 {
		t.Fatal("unexpected server startup")
	}
}
