package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const src = "00000000000000000000000000000001"

func TestMain(m *testing.M) {
	if os.Getenv("FLOWWATCH_TEST_MAIN") == "1" {
		main()
		return
	}
	os.Exit(m.Run())
}

func command(args ...string) *exec.Cmd {
	c := exec.Command(os.Args[0], args...)
	c.Env = append(os.Environ(), "FLOWWATCH_TEST_MAIN=1")
	return c
}

func rows(from, to int, end time.Time) string {
	var b strings.Builder
	for n := from; n < to; n++ {
		fmt.Fprintf(&b, `{"schema":1,"end_utc":"%s","seconds":60,"datagrams":2,"rejected":0,"invalid":0,"missing_template":0,"templates":0,"options":0,"records":%d,"ipv4":0,"ipv6":0,"vlan":0,"interfaces":0,"sampling":0,"octets":9007199254740993}`+"\n",
			end.Add(time.Duration(n-to)*time.Minute).Format(time.RFC3339), n)
	}
	return b.String()
}

type result struct {
	Windows int
	Totals  map[string]string
	Gaps    []any
	Status  struct{ State string }
}

func stored(t *testing.T, db string) (r result) {
	t.Helper()
	out, err := command("report", "-db", db, "-source", src, "-last", "700h").Output()
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(out, &r); err != nil {
		t.Fatal(err)
	}
	return r
}

// Kills the process while it writes, then replays the same input.
func TestKilledWhileWriting(t *testing.T) {
	db := filepath.Join(t.TempDir(), "history.db")
	args := []string{"ingest", "-db", db, "-source", src, "-retain", "720h"}
	const total = 20000
	input := rows(0, total, time.Now().UTC().Truncate(time.Minute))
	partial := 0
	for i := 0; i < 8; i++ {
		c := command(args...)
		c.Stdin = strings.NewReader(input)
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Duration(60+40*i) * time.Millisecond)
		c.Process.Kill()
		c.Wait()
		if _, err := os.Stat(db); err != nil {
			continue
		}
		if out, err := command("expire", "-db", db).CombinedOutput(); err != nil {
			if strings.Contains(string(out), "not a supported") {
				continue // killed before the file was set up
			}
			t.Fatalf("cannot recover: %s", out)
		}
		if n := stored(t, db).Windows; n > 0 && n < total {
			partial++
		}
	}
	if partial == 0 {
		t.Log("no kill landed in the middle of the import")
	}
	c := command(args...)
	c.Stdin = strings.NewReader(input)
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("%s", out)
	}
	r := stored(t, db)
	if r.Windows != total || r.Totals["records"] != fmt.Sprint(total*(total-1)/2) || r.Totals["octets"] != "180143985094819860000" {
		t.Errorf("after recovery: %d windows, %v", r.Windows, r.Totals)
	}
}

// Runs the commands from the example units, with ingest stopped.
func TestCleanupExample(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	db := filepath.Join(home, "flowwatch", "history.db")
	if err := os.Mkdir(filepath.Dir(db), 0o700); err != nil {
		t.Fatal(err)
	}
	unit := func(name string) (string, error) {
		t.Helper()
		b, err := os.ReadFile("../../examples/cleanup/flowwatch-history-" + name + ".service")
		if err != nil {
			t.Fatal(err)
		}
		_, line, _ := strings.Cut(strings.ReplaceAll(string(b), "\r", ""), "\nExecStart=%h/flowwatch/flowwatch-history ")
		line, _, ok := strings.Cut(line, "\n")
		if !ok || !strings.Contains(string(b), "OnFailure=flowwatch-history-alert@%n.service") {
			t.Fatalf("%s: unexpected unit", name)
		}
		args := strings.Fields(line)
		for i := range args {
			args[i] = strings.ReplaceAll(args[i], "%h/flowwatch/history.db", db)
		}
		out, err := command(args...).CombinedOutput()
		return string(out), err
	}
	expect := func(name, want string, fails bool) {
		t.Helper()
		if out, err := unit(name); (err != nil) != fails || !strings.Contains(out, want) {
			t.Errorf("%s: %v %q, want %q", name, err, out, want)
		}
	}
	expect("cleanup", "cleanup failed", true) // nothing there, so the job should not be on
	expect("check", "check failed", true)

	// The oldest window has a bit more than two of its 168 hours left.
	c := command("ingest", "-db", db, "-source", src, "-retain", "168h")
	c.Stdin = strings.NewReader(rows(0, 300, time.Now().UTC().Add(-161*time.Hour)))
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("%s", out)
	}
	expect("check", "cleanup is behind", true)

	lock, err := sql.Open("sqlite", "file:"+filepath.ToSlash(db))
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	lock.SetMaxOpenConns(1)
	if _, err := lock.Exec("BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	expect("cleanup", "cleanup failed", true)
	lock.Exec("ROLLBACK")
	expect("cleanup", "deleted=2", false)
	expect("check", "ok: ", false)
	if out, err := command("check", "-db", db, "-margin", "160h").CombinedOutput(); err == nil {
		t.Errorf("margin ignored: %s", out)
	}
}

func TestNothingRunsWithoutLimits(t *testing.T) {
	db := filepath.Join(t.TempDir(), "history.db")
	for _, args := range [][]string{{}, {"ingest"}, {"ingest", "-db", db, "-source", src}, {"ingest", "-db", db, "-retain", "24h"},
		{"ingest", "-db", db, "-source", src, "-retain", "721h"}, {"report", "-db", db, "-source", src}, {"expire", "-db", db}, {"check", "-db", db}, {"check"}} {
		c := command(args...)
		var out bytes.Buffer
		c.Stderr = &out
		if c.Run() == nil || out.Len() == 0 {
			t.Errorf("%v ran", args)
		}
	}
	if _, err := os.Stat(db); err == nil {
		t.Error("a refused command created a file")
	}
}
