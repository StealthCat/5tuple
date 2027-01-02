//go:build linux

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func recordDir(t *testing.T) records {
	t.Helper()
	dir := t.TempDir()
	for _, d := range []string{dir, filepath.Dir(dir)} { // so that another user can read it
		if err := os.Chmod(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return records(dir)
}

// recorded returns a record that permits the database's current policy.
func (s *server) recorded(t *testing.T) records {
	t.Helper()
	p, err := loadPolicy(context.Background(), s.client("test_policy"))
	if err != nil {
		t.Fatal(err)
	}
	d := recordDir(t)
	d.put(t, record{State: stateEnabled, Revision: p.Revision, SinceMilli: p.SinceMilli})
	return d
}

func (d records) put(t *testing.T, r record) {
	t.Helper()
	if _, err := d.change(func(record) (record, error) { return r, nil }); err != nil {
		t.Fatal(err)
	}
}

func (d records) state(t *testing.T, want string) record {
	t.Helper()
	r, err := d.read()
	if err != nil || r.State != want {
		t.Errorf("record %+v, %v, want %q", r, err, want)
	}
	return r
}

func (s *server) as(role string) connector {
	return func() (*client, error) { return newClient(s.url, "test_"+role, "TEST-ONLY") }
}

// at is a clock that stands still.
func at(t time.Time) func() time.Time { return func() time.Time { return t } }

func disableAt(d records, connect connector, now time.Time) error {
	_, err := d.disable(context.Background(), connect, now, at(now))
	return err
}

func away() (*client, error) { return nil, errors.New("the database is away") }

// The API runs the same cases. See storage/clickhouse/README.md.
func TestDetailRecordCases(t *testing.T) {
	b, err := os.ReadFile("../../storage/clickhouse/detail-record-cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name, File string
		Permits    bool
	}
	if err := json.Unmarshal(b, &cases); err != nil || len(cases) < 30 {
		t.Fatalf("%d cases, %v", len(cases), err)
	}
	d := recordDir(t)
	permitted := 0
	for _, c := range cases {
		if err := os.WriteFile(filepath.Join(string(d), recordName), []byte(c.File), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := d.permits()
		if (err == nil) != c.Permits {
			t.Errorf("%s: %v", c.Name, err)
		}
		if c.Permits {
			permitted++
		}
	}
	if permitted != 1 {
		t.Errorf("%d cases permit", permitted)
	}
	// The time is exactly 0 while nothing is withdrawn, and above 0 afterwards.
	for _, state := range []string{stateEnabled, stateChanging, stateWithdrawn, stateOff} {
		r := record{Version: 1, State: state, Token: "T"}
		withdrawn := state == stateWithdrawn || state == stateOff
		if !withdrawn {
			r.Revision, r.SinceMilli = 1, 1
		}
		for at, want := range map[int64]bool{-1: false, 0: !withdrawn, 1: withdrawn} {
			if r.WithdrawnAt = at; (r.check() == nil) != want {
				t.Errorf("%s with the time %d: valid %t", state, at, !want)
			}
		}
	}
}

// Only a whole, valid record for exactly this policy permits anything.
func TestDetailRecord(t *testing.T) {
	now := time.Now()
	p := policy{Enabled: true, Revision: 7, SinceMilli: now.UnixMilli()}
	good := record{Version: 1, State: stateEnabled, Revision: 7, SinceMilli: p.SinceMilli, Token: "t"}
	text := func(edit func(*record)) string {
		r := good
		edit(&r)
		b, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		return string(b) + "\n"
	}
	valid := text(func(*record) {})
	d := recordDir(t)
	path := filepath.Join(string(d), recordName)
	for name, c := range map[string]struct {
		text string
		want bool
	}{
		"valid":                {valid, true},
		"repeated field":       {strings.Replace(valid, `{"version":1,`, `{"version":1,"version":1,`, 1), false},
		"repeated state":       {strings.Replace(valid, `"state":`, `"state":"off","state":`, 1), false},
		"other letters":        {strings.Replace(valid, `"state"`, `"State"`, 1), false},
		"missing field":        {strings.Replace(valid, `"withdrawn_at_ms":0,`, "", 1), false},
		"empty":                {"", false},
		"cut short":            {valid[:len(valid)-1], false},
		"followed by more":     {valid + valid, false},
		"stray bracket":        {valid + "]", false},
		"too long":             {valid + strings.Repeat(" ", 1024), false},
		"unknown field":        {`{"x":1,` + valid[1:], false},
		"unknown version":      {text(func(r *record) { r.Version = 2 }), false},
		"unknown state":        {text(func(r *record) { r.State = "on" }), false},
		"no token":             {text(func(r *record) { r.Token = "" }), false},
		"no revision":          {text(func(r *record) { r.Revision = 0 }), false},
		"also withdrawn":       {text(func(r *record) { r.WithdrawnAt = 1 }), false},
		"changing":             {text(func(r *record) { r.State = stateChanging }), false},
		"withdrawn":            {text(func(r *record) { *r = record{1, stateWithdrawn, 0, 0, 1, "t"} }), false},
		"off":                  {text(func(r *record) { *r = record{1, stateOff, 0, 0, 1, "t"} }), false},
		"another revision":     {text(func(r *record) { r.Revision++ }), false},
		"turned on at another": {text(func(r *record) { r.SinceMilli++ }), false},
	} {
		if err := os.WriteFile(path, []byte(c.text), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := d.authorize(p); (err == nil) != c.want || err != nil && !errors.Is(err, errDisabled) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := os.WriteFile(path, []byte(valid), 0o600); err != nil {
		t.Fatal(err)
	}
	off := p
	off.Enabled = false
	if d.authorize(off) == nil {
		t.Error("the database's policy is off")
	}
	for name, prepare := range map[string]func() error{
		"missing":   func() error { return os.Remove(path) },
		"directory": func() error { return os.Mkdir(path, 0o755) },
		"link": func() error {
			other := filepath.Join(string(d), "other")
			return errors.Join(os.Remove(path), os.WriteFile(other, []byte(valid), 0o600), os.Symlink(other, path))
		},
	} {
		if err := errors.Join(os.RemoveAll(path), os.WriteFile(path, []byte(valid), 0o600)); err != nil {
			t.Fatal(err)
		}
		if name == "directory" {
			os.Remove(path)
		}
		if err := prepare(); err != nil {
			t.Fatal(err)
		}
		if d.authorize(p) == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	for _, d := range []records{"", "relative", "/does/not/exist"} {
		if d.authorize(p) == nil {
			t.Errorf("%q: accepted", d)
		}
	}
}

// The database is away throughout.
func TestWithdrawalNeedsNoDatabase(t *testing.T) {
	ctx, began := context.Background(), time.Now()
	d := recordDir(t)
	enabled := record{State: stateEnabled, Revision: 7, SinceMilli: began.UnixMilli()}
	d.put(t, enabled)
	if disableAt(d, away, began) == nil {
		t.Error("an unconfirmed deletion was reported as done")
	}
	// Asking again keeps the time of the first request, and enable cannot undo it.
	if disableAt(d, away, began.Add(time.Hour)) == nil || d.enable(ctx, away, keep, began) == nil {
		t.Error("no error without a database")
	}
	if r := d.state(t, stateWithdrawn); r.WithdrawnAt != began.UnixMilli() {
		t.Errorf("withdrawn at %d", r.WithdrawnAt)
	}
	info, err := os.Stat(filepath.Join(string(d), recordName))
	if err != nil || info.Mode().Perm() != 0o644 {
		t.Errorf("%v %v", info, err)
	}

	// A change of the limits blocks as well, until it is confirmed. A refused one does nothing.
	d.put(t, enabled)
	if d.enable(ctx, away, policy{RawHours: 25, HourlyDays: 3, DailyDays: 3}, began) == nil {
		t.Error("accepted 25 hours")
	}
	d.state(t, stateEnabled)
	if d.enable(ctx, away, keep, began) == nil {
		t.Error("no error without a database")
	}
	d.state(t, stateChanging)

	// Maintenance cannot delete, and says since when.
	m := newMaintainer(nil, d)
	m.db, err = newClient("http://127.0.0.1:1", "u", "p")
	if err != nil {
		t.Fatal(err)
	}
	d.put(t, record{State: stateWithdrawn, WithdrawnAt: began.UnixMilli()})
	for after, overdue := range map[time.Duration]bool{withdrawalLimit: false, withdrawalLimit + time.Millisecond: true} {
		m.now = func() time.Time { return time.UnixMilli(began.UnixMilli()).Add(after) }
		if r, err := m.run(ctx); err == nil || r.Purged || r.Record != stateWithdrawn || r.Overdue != overdue {
			t.Errorf("after %s: %+v, %v", after, r, err)
		}
	}
}

// The record cannot be written. The time of the withdrawal must survive that.
func TestWithdrawalNotWritten(t *testing.T) {
	ctx, began := context.Background(), time.UnixMilli(time.Now().UnixMilli())
	enabled := record{State: stateEnabled, Revision: 7, SinceMilli: began.UnixMilli()}
	d := recordDir(t)
	lock, path := filepath.Join(string(d), recordName+".lock"), filepath.Join(string(d), recordName)
	locked := func(on bool) { // a directory in its place makes every write fail
		t.Helper()
		err := os.RemoveAll(lock)
		if on {
			err = errors.Join(err, os.Mkdir(lock, 0o755))
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	for name, prepare := range map[string]func(){
		"enabled": func() { d.put(t, enabled) },
		"missing": func() {},
		"damaged": func() { _ = os.WriteFile(path, []byte("{"), 0o644) },
	} {
		prepare()
		locked(true)
		out, err := d.disable(ctx, away, began, at(began.Add(time.Minute)))
		if err == nil || out.BlockedBy != "detail record" || out.Deleted || out.Deadline != "open" ||
			out.RequestedAt != began.UTC().Format(time.RFC3339Nano) || out.DeleteBy != began.Add(withdrawalLimit).UTC().Format(time.RFC3339Nano) {
			t.Errorf("%s: %+v, %v", name, out, err)
		}
		// The API looks at the file only. This program also knows since when.
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s: the old record is still there", name)
		}
		if r := d.state(t, stateWithdrawn); r.WithdrawnAt != began.UnixMilli() {
			t.Errorf("%s: withdrawn at %d", name, r.WithdrawnAt)
		}
		// Later tries fail as well, and change nothing about the time.
		if out, _ := d.disable(ctx, away, began.Add(time.Hour), at(began.Add(25*time.Hour))); out.Deadline != "missed" || d.state(t, stateWithdrawn).WithdrawnAt != began.UnixMilli() {
			t.Errorf("%s: %+v", name, out)
		}
		locked(false)
		// A marker counts more than a grant, and enable cannot pass it.
		if err := os.WriteFile(path, record{1, stateEnabled, 7, 1, 0, "t"}.line(), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := d.permits(); !errors.Is(err, errDisabled) {
			t.Errorf("%s: %v", name, err)
		}
		if d.enable(ctx, away, keep, began) == nil {
			t.Errorf("%s: enabled", name)
		}
		// Once it can be written, it is in the record, with the first time.
		_ = disableAt(d, away, began.Add(time.Hour))
		if marked, err := d.markers(); err != nil || len(marked) > 0 || d.state(t, stateWithdrawn).WithdrawnAt != began.UnixMilli() {
			t.Errorf("%s: %v, %v", name, marked, err)
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}

	// An earlier time that only the operator knows, and one that is known already.
	if out, _ := d.disable(ctx, away, began.Add(-time.Hour), at(began)); d.state(t, stateWithdrawn).WithdrawnAt != began.Add(-time.Hour).UnixMilli() || out.Deadline != "open" {
		t.Errorf("%+v", out)
	}
	_ = disableAt(d, away, began)
	if at := d.state(t, stateWithdrawn).WithdrawnAt; at != began.Add(-time.Hour).UnixMilli() {
		t.Errorf("withdrawn at %d", at)
	}

	// Nothing works: no directory, and a read-only one with a grant.
	for _, d := range []records{"/does/not/exist", "", "relative"} {
		if out, err := d.disable(ctx, away, began, at(began)); err == nil || !strings.Contains(err.Error(), "DETAIL IS NOT BLOCKED") || out.BlockedBy != blockedByNothing || out.RequestedAt == "" {
			t.Errorf("%q: %+v, %v", d, out, err)
		}
	}
	if _, err := os.Lstat(recordName + ".lock"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a file appeared in the current directory: %v", err)
	}
	if os.Geteuid() != 0 { // no mode stops root
		d.put(t, enabled)
		if err := os.Chmod(string(d), 0o555); err != nil {
			t.Fatal(err)
		}
		out, err := d.disable(ctx, away, began, at(began))
		if err == nil || !strings.Contains(err.Error(), "DETAIL IS NOT BLOCKED") || out.BlockedBy != blockedByNothing {
			t.Errorf("read-only: %+v, %v", out, err)
		}
		if _, err := d.permits(); err != nil { // this is the danger that the error is about
			t.Errorf("read-only: %v", err)
		}
		if err := os.Chmod(string(d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

// Another command could not get the lock and leaves a marker while this one is under way.
func TestMarkerArrivesDuringChange(t *testing.T) {
	for _, state := range []string{stateEnabled, stateChanging, stateOff, stateWithdrawn} {
		d := recordDir(t)
		d.put(t, record{State: stateChanging})
		const early, late = 1798735490000, 1798735499999
		next := record{State: state, Revision: 1, SinceMilli: 1}
		if state == stateOff || state == stateWithdrawn {
			next = record{State: state, WithdrawnAt: late}
		}
		_, err := d.change(func(record) (record, error) { return next, d.mark(early) })
		if !errors.Is(err, errChangedMeanwhile) {
			t.Errorf("%s: %v", state, err)
		}
		if r := d.state(t, stateWithdrawn); r.WithdrawnAt != early {
			t.Errorf("%s: withdrawn at %d", state, r.WithdrawnAt)
		}
		// The file may say anything. The marker counts, and after a restart too.
		if _, err := d.permits(); !errors.Is(err, errDisabled) {
			t.Errorf("%s: %v", state, err)
		}
		// Only a withdrawal that keeps the time removes it.
		_ = disableAt(d, away, time.UnixMilli(late))
		if marked, err := d.markers(); err != nil || len(marked) > 0 || d.state(t, stateWithdrawn).WithdrawnAt != early {
			t.Errorf("%s: %v, %v", state, marked, err)
		}
	}
	// What is a marker, and what is not.
	for name, want := range map[string]bool{"withdrawn-1798735490000": true, "withdrawn-0798735490000": false, "withdrawn-179873549000": false,
		"withdrawn-17987354900001": false, "withdrawn-1798735490000.tmp": false, "xwithdrawn-1798735490000": false, "withdrawn--798735490000": false} {
		d := recordDir(t)
		d.put(t, record{State: stateEnabled, Revision: 1, SinceMilli: 1})
		if err := os.Mkdir(filepath.Join(string(d), name), 0o755); err != nil { // the type does not matter
			t.Fatal(err)
		}
		if _, err := d.permits(); (err != nil) != want {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// The API reads the file as another user, whatever umask the operator has.
func TestRecordModes(t *testing.T) {
	d := recordDir(t)
	old := syscall.Umask(0o077)
	_, err := d.change(func(record) (record, error) { return record{State: stateOff, WithdrawnAt: 1}, nil })
	syscall.Umask(old)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 { // new, and replaced
		for name, want := range map[string]os.FileMode{recordName: 0o644, recordName + ".lock": 0o600} {
			info, err := os.Stat(filepath.Join(string(d), name))
			if err != nil || name == recordName && info.Mode() != want || info.Mode().Perm()&^want != 0 {
				t.Errorf("%s: %v, %v", name, info, err)
			}
		}
		// What a killed program left is cleared.
		if err := os.WriteFile(filepath.Join(string(d), recordName+".new-1"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		d.put(t, record{State: stateOff, WithdrawnAt: 2})
	}
	files, err := os.ReadDir(string(d))
	if err != nil || len(files) != 2 {
		t.Errorf("%v, %v", files, err)
	}
}

// A change clears what a killed program left, in exactly the configured directory and under
// its lock. The name of the directory is a name, never a pattern.
func TestCleanupStaysInDirectory(t *testing.T) {
	parent := t.TempDir()
	const stale = recordName + ".new-123456789"
	write := func(path string) {
		t.Helper()
		if err := os.WriteFile(path, []byte("synthetic"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	kept := func(path string) {
		t.Helper()
		if b, err := os.ReadFile(path); err != nil || string(b) != "synthetic" {
			t.Errorf("%s was changed: %q, %v", path, b, err)
		}
	}
	for configured, sibling := range map[string]string{"records[1]": "records1", "state*": "state-other", "data?": "data1"} {
		d, other := records(filepath.Join(parent, configured)), filepath.Join(parent, sibling)
		for _, dir := range []string{string(d), other} {
			if err := os.Mkdir(dir, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		left, sentinel := filepath.Join(string(d), stale), filepath.Join(other, stale)
		write(left)
		write(sentinel)

		// Other entries are not the writer's temporary files, whatever they look like.
		var others []string
		for _, name := range []string{"note", recordName + ".new-", recordName + ".new-copy", recordName + ".new-1.bak", "x" + recordName + ".new-1"} {
			others = append(others, filepath.Join(string(d), name))
			write(others[len(others)-1])
		}
		folder, link := filepath.Join(string(d), recordName+".new-2"), filepath.Join(string(d), recordName+".new-3")
		if err := errors.Join(os.Mkdir(folder, 0o755), os.Symlink(sentinel, link)); err != nil {
			t.Fatal(err)
		}
		below := filepath.Join(string(d), "below")
		if err := os.Mkdir(below, 0o755); err != nil {
			t.Fatal(err)
		}
		others = append(others, filepath.Join(below, stale))
		write(others[len(others)-1])

		// Without the lock nothing is cleared: the file may belong to a running command.
		lock := filepath.Join(string(d), recordName+".lock")
		if err := os.Mkdir(lock, 0o755); err != nil {
			t.Fatal(err)
		}
		off := func(record) (record, error) { return record{State: stateOff, WithdrawnAt: 1}, nil }
		if _, err := d.change(off); err == nil {
			t.Errorf("%s: changed without the lock", configured)
		}
		kept(left)
		if err := os.Remove(lock); err != nil {
			t.Fatal(err)
		}

		if _, err := d.change(off); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Lstat(left); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s: the stale file is still there: %v", configured, err)
		}
		for _, path := range append(others, sentinel) {
			kept(path)
		}
		if info, err := os.Lstat(folder); err != nil || !info.IsDir() {
			t.Errorf("%s: the folder is gone: %v", configured, err)
		}
		if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
			t.Errorf("%s: the link is gone: %v", configured, err)
		}
		d.state(t, stateOff)
	}
}

// Readers see a whole record at any time, and no withdrawal is lost among other changes.
func TestRecordChangesTogether(t *testing.T) {
	d := recordDir(t)
	d.put(t, record{State: stateEnabled, Revision: 1, SinceMilli: 1})
	stop := make(chan struct{})
	var changing, reading sync.WaitGroup
	for range 2 {
		reading.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				if _, err := d.read(); err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	for range 4 {
		changing.Go(func() {
			for range 25 {
				r, err := d.change(func(old record) (record, error) { return old, nil })
				if err != nil {
					t.Error(err)
					return
				}
				_, err = d.change(record{State: stateEnabled, Revision: r.Revision + 1, SinceMilli: 1}.from(r.Token))
				if err != nil && !errors.Is(err, errChangedMeanwhile) {
					t.Error(err)
				}
			}
		})
	}
	changing.Go(func() { _ = disableAt(d, away, time.Now()) })
	changing.Wait()
	close(stop)
	reading.Wait()
	r, err := d.change(func(old record) (record, error) { return old, nil })
	if err != nil {
		t.Fatal(err)
	}
	_ = disableAt(d, away, time.Now())
	if _, err := d.change(record{State: stateEnabled, Revision: 1, SinceMilli: 1}.from(r.Token)); !errors.Is(err, errChangedMeanwhile) {
		t.Errorf("an older command ended with %v", err)
	}
	d.state(t, stateWithdrawn)
	files, err := os.ReadDir(string(d))
	if err != nil {
		t.Fatal(err)
	}
	var left []string
	for _, f := range files {
		if f.Name() != recordName && f.Name() != recordName+".lock" {
			left = append(left, f.Name())
		}
	}
	if len(left) > 0 {
		t.Errorf("left behind: %v", left)
	}
}

// during withdraws detail right after the writer's first look at the record.
type during struct {
	records
	withdraw func()
}

func (d during) permits() (record, error) {
	r, err := d.records.permits()
	d.withdraw()
	return r, err
}

func TestWriterObeysRecord(t *testing.T) {
	ctx := context.Background()
	start := func() (*standIn, *writer, records) {
		s := startStandIn(t)
		s.insert = func(*standIn, int) outcome { return stored }
		d, w := recordDir(t), s.writer(t)
		d.put(t, record{State: stateEnabled, Revision: 1, SinceMilli: s.since.UnixMilli()})
		w.record = d
		return s, w, d
	}
	send := func(name string, s *standIn, w *writer, want int) {
		t.Helper()
		err := feedAsIs(w, s.flow(1, time.Second))
		if len(s.inserts) != want || (err == nil) != (want == 1) || err != nil && !errors.Is(err, errDisabled) || w.metrics().DroppedDisabled != uint64(1-want) {
			t.Errorf("%s: %d tries, %v, %+v", name, len(s.inserts), err, w.metrics())
		}
	}
	s, w, _ := start()
	send("permitted", s, w, 1)
	s, w, d := start()
	d.put(t, record{State: stateEnabled, Revision: 2, SinceMilli: s.since.UnixMilli()})
	send("another policy", s, w, 0)
	s, w, d = start()
	w.record = during{d, func() { _ = disableAt(d, away, time.Now()) }}
	send("withdrawn while asking the database", s, w, 0)

	// A running writer ends soon, although it cannot ask the database.
	_, w, d = start()
	var err error
	if w.db, err = newClient("http://127.0.0.1:1", "u", "p"); err != nil {
		t.Fatal(err)
	}
	w.checkEvery = 10 * time.Millisecond
	w.lastRun.Store(int64(w.mono()))
	ended := make(chan error, 1)
	go func() { ended <- w.pump(ctx, func(ctx context.Context) error { <-ctx.Done(); return nil }) }()
	select {
	case err := <-ended:
		t.Fatalf("ended before the withdrawal: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	_ = disableAt(d, away, time.Now())
	select {
	case err := <-ended:
		if !errors.Is(err, errDisabled) {
			t.Errorf("ended with %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("still running after the withdrawal")
	}
}

// A purge counts only if nothing is left.
func TestPurgeIsChecked(t *testing.T) {
	left := 1
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if body, _ := io.ReadAll(r.Body); strings.Contains(r.URL.Query().Get("query")+string(body), "system.parts") {
			fmt.Fprintf(w, `{"N":%d}`, left)
		}
	}))
	t.Cleanup(server.Close)
	db, err := newClient(server.URL, "TEST-ONLY", "")
	if err != nil {
		t.Fatal(err)
	}
	d := recordDir(t)
	d.put(t, record{State: stateWithdrawn, WithdrawnAt: 1})
	for left = range 2 {
		if r, err := newMaintainer(db, d).run(context.Background()); r.Purged != (left == 0) || (err == nil) != (left == 0) {
			t.Errorf("%d rows left: %+v, %v", left, r, err)
		}
	}
}

const (
	readPolicy  = "SELECT toUInt8(enabled), raw_hours, cutoff_utc, revision FROM flowwatch.read_policy"
	liveCount   = "SELECT count() FROM flowwatch.live_flows"
	storedCount = "SELECT count() FROM flowwatch.events"
)

// The program itself: storage goes away, detail is withdrawn, storage and the programs return.
func TestWithdrawalDuringOutage(t *testing.T) {
	s := startServer(t)
	s.setUp()
	d := recordDir(t)
	base := filepath.Dir(string(d))
	program, secret := filepath.Join(base, "flowwatch-store"), filepath.Join(base, "password")
	if out, err := exec.Command("go", "build", "-o", program, ".").CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	if err := os.WriteFile(secret, []byte("TEST-ONLY"), 0o600); err != nil {
		t.Fatal(err)
	}
	run := func(role, input string, args ...string) (string, error) {
		cmd := exec.Command(program, args...)
		cmd.Stdin = strings.NewReader(input)
		cmd.Env = []string{"FLOWWATCH_FLOW_OUTPUT=on", "FLOWWATCH_DETAIL_STORAGE=on", "FLOWWATCH_CLICKHOUSE_URL=" + s.url,
			"FLOWWATCH_CLICKHOUSE_USER=test_" + role, "FLOWWATCH_CLICKHOUSE_PASSWORD_FILE=" + secret, recordEnv + "=" + string(d)}
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	must := func(role, input string, args ...string) string {
		t.Helper()
		out, err := run(role, input, args...)
		if err != nil {
			t.Fatalf("%v: %v %s", args, err, out)
		}
		return out
	}
	event := func(sequence int) string {
		now := time.Now().UTC()
		return flowSpec{sequence: sequence, at: now, exported: now, bytes: `"10"`}.line()
	}
	enableArgs := []string{"enable", "-raw-hours", "24", "-hourly-days", "30", "-daily-days", "30"}
	turnOn := func() {
		t.Helper()
		must("policy", "", enableArgs...)
		must("maintenance", "", "maintain", "-once")
		time.Sleep(1100 * time.Millisecond) // flow times have whole seconds
	}

	// Allowed: an event is stored and can be read.
	turnOn()
	must("writer", event(1), "write")
	must("maintenance", "", "maintain", "-once")
	s.expect("test_read_flows", liveCount, "1")

	docker(t, "stop", "-t", "10", s.container)
	if out, err := run("policy", "", "disable"); err == nil {
		t.Errorf("disable without a database reported success: %s", out)
	}
	docker(t, "start", s.container)
	s.connect()

	// The database still has the old policy and the event. Nothing may use them.
	s.expect("test_admin", storedCount, "1")
	for range 2 { // each run is a restarted program
		out, err := run("writer", event(2), "write")
		if err == nil || !strings.Contains(out, errDisabled.Error()) {
			t.Errorf("the writer after the outage: %v %s", err, out)
		}
	}
	p, err := loadPolicy(context.Background(), s.client("test_policy"))
	if err != nil || !p.Enabled {
		t.Errorf("this test expects the old policy: %+v, %v", p, err)
	}
	if d.authorize(p) == nil {
		t.Error("the record permits reading")
	}
	// Maintenance deletes without the operator, and the withdrawal stays pending.
	if out := must("maintenance", "", "maintain", "-once"); !strings.Contains(out, `"purged":true`) || !strings.Contains(out, `"detail_record":"withdrawn"`) {
		t.Errorf("maintenance: %s", out)
	}
	for _, table := range activityTables {
		s.expect("test_admin", "SELECT count() FROM flowwatch."+table, "0")
	}
	pending := d.state(t, stateWithdrawn)

	// The operator repeats it. That ends the withdrawal and permits nothing.
	must("policy", "", "disable")
	if off := d.state(t, stateOff); off.WithdrawnAt != pending.WithdrawnAt {
		t.Error("the time of the withdrawal changed")
	}
	docker(t, "restart", s.container)
	s.connect()
	if out, err := run("writer", event(3), "write"); err == nil {
		t.Errorf("the writer after a restart: %s", out)
	}

	// Only enable permits again, from empty.
	turnOn()
	s.expect("test_read_flows", liveCount, "0")
	must("writer", event(4), "write")
	must("maintenance", "", "maintain", "-once")
	s.expect("test_read_flows", "SELECT groupArray(sequence) FROM flowwatch.live_flows", "[4]")
}

func TestRecordAndDatabase(t *testing.T) {
	s := startServer(t)
	s.setUp()
	ctx, now := context.Background(), time.Now().UTC()
	d := recordDir(t)
	db := s.client("test_policy")
	current := func() policy {
		t.Helper()
		p, err := loadPolicy(ctx, db)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	on := func(p policy, at time.Time) {
		t.Helper()
		if err := d.enable(ctx, s.as("policy"), p, at); err != nil {
			t.Fatal(err)
		}
		if err := d.authorize(current()); err != nil {
			t.Error(err)
		}
	}
	maintained := func() maintenanceResult {
		t.Helper()
		m := s.maintainer(now)
		m.record = d.read
		return s.maintain(m)
	}
	sequence := 0
	store := func() {
		t.Helper()
		sequence++
		s.store(now, flowSpec{sequence: sequence, at: now.Add(-time.Minute), exported: now, bytes: `"1"`}.line())
		maintained()
	}
	short := policy{RawHours: 2, HourlyDays: 3, DailyDays: 3}

	s.expect("test_read_flows", readPolicy, "")
	on(keep, now.Add(-time.Hour))
	maintained()
	store()
	s.expect("test_read_flows", liveCount, "1")

	// A change keeps the data, also when it is interrupted before or after the database has it.
	on(short, now)
	s.expect("test_read_flows", liveCount, "1")
	for _, step := range []string{"before", "after"} {
		p := current()
		d.put(t, record{State: stateChanging, Revision: p.Revision, SinceMilli: p.SinceMilli})
		if step == "after" {
			if err := enable(ctx, db, keep, now); err != nil {
				t.Fatal(err)
			}
		}
		if d.authorize(current()) == nil {
			t.Errorf("%s: an unfinished change permits", step)
		}
		if r := maintained(); r.Purged || r.Record != stateChanging {
			t.Errorf("%s: %+v", step, r)
		}
		on(keep, now)
		s.expect("test_read_flows", liveCount, "1")
	}

	// Another policy than the recorded one blocks, and is not deleted early.
	if err := enable(ctx, db, short, now); err != nil {
		t.Fatal(err)
	}
	if d.authorize(current()) == nil {
		t.Error("another policy permits")
	}
	if r := maintained(); r.Purged || r.Record != "for another policy" {
		t.Errorf("%+v", r)
	}
	s.expect("test_admin", storedCount, "1")
	on(keep, now)

	// Without proof, enable deletes nothing and starts nothing. Maintenance goes on with expiry only.
	path := filepath.Join(string(d), recordName)
	p := current()
	proof := record{State: stateEnabled, Revision: p.Revision, SinceMilli: p.SinceMilli}
	refused := func(name string) {
		t.Helper()
		before, rows := current(), s.value("test_admin", storedCount)
		if rows == "0" {
			t.Errorf("%s: nothing is stored, so this proves nothing", name)
		}
		for range 2 {
			if err := d.enable(ctx, s.as("policy"), keep, now); !errors.Is(err, errAmbiguous) {
				t.Errorf("%s: enable ended with %v", name, err)
			}
		}
		if after := current(); after.Revision != before.Revision || d.authorize(after) == nil {
			t.Errorf("%s: %+v", name, after)
		}
		s.expect("test_admin", storedCount, rows)
	}
	for name, spoil := range map[string]func() error{
		"missing":   func() error { return nil },
		"damaged":   func() error { return os.WriteFile(path, []byte("{"), 0o644) },
		"directory": func() error { return os.Mkdir(path, 0o755) },
		"unreadable": func() error {
			return errors.Join(os.WriteFile(path, record{1, stateEnabled, p.Revision, p.SinceMilli, -1, "t"}.line(), 0o644), os.Chmod(path, 0))
		},
	} {
		if err := errors.Join(os.Remove(path), spoil()); err != nil {
			t.Fatal(err)
		}
		left, _ := os.Lstat(path)
		refused(name)
		if now, _ := os.Lstat(path); (left == nil) != (now == nil) || left != nil && !os.SameFile(left, now) {
			t.Errorf("%s: the evidence was replaced", name)
		}
		if r := maintained(); r.Purged || r.Record != "missing or damaged" {
			t.Errorf("%s: %+v", name, r)
		}
		s.expect("test_admin", storedCount, "1")
		_ = os.Remove(path)
		d.put(t, proof)
	}
	for name, r := range map[string]record{
		"newer than the database": {State: stateEnabled, Revision: p.Revision + 1, SinceMilli: p.SinceMilli},
		"turned on at another":    {State: stateEnabled, Revision: p.Revision, SinceMilli: p.SinceMilli - 1},
		"first start interrupted": {State: stateChanging},
		"off":                     {State: stateOff, WithdrawnAt: 1},
	} {
		d.put(t, r)
		refused(name)
		d.put(t, proof)
	}
	// The policy is off, but data is left.
	s.exec("INSERT INTO flowwatch.policy SELECT revision + 1, false, enabled_since, changed_at, 0, 0, 0 FROM flowwatch.policy ORDER BY revision DESC LIMIT 1")
	refused("off with data")

	// disable decides to delete, and reports whether that was in time.
	deadline := func(name string, asked time.Time, want string) {
		t.Helper()
		out, err := d.disable(ctx, s.as("policy"), asked, at(now))
		if err != nil || !out.Deleted || out.Deadline != want || out.BlockedBy != "detail record" {
			t.Errorf("%s: %+v, %v, want %s", name, out, err, want)
		}
		s.expect("test_admin", storedCount, "0")
		d.state(t, stateOff)
	}
	long := now.Add(-25 * time.Hour)
	deadline("data is there, but late", long, "missed")
	deadline("nothing is left, but late", long, "unproven")
	deadline("in time", now, "met")
	// Even with nothing left, an unfinished withdrawal is finished by disable only.
	d.put(t, record{State: stateWithdrawn, WithdrawnAt: now.UnixMilli()})
	if d.enable(ctx, s.as("policy"), keep, now) == nil || current().Enabled {
		t.Error("enable passed an unfinished withdrawal")
	}
	d.state(t, stateWithdrawn)
	deadline("finished", now, "met")
	on(keep, now.Add(-time.Hour))
	store()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	deadline("no record of an earlier withdrawal", now, "unproven")

	// The deadline passes while disable is under way. The clock is asked first at the start,
	// then before counting, and last after the deletion.
	for _, c := range []struct {
		name   string
		passes int // the first look at the clock that is too late
		data   bool
		want   string
	}{
		{"while waiting for the database", 2, true, "missed"},
		{"during the deletion", 3, true, "unproven"},
		{"while waiting, with nothing left", 2, false, "unproven"},
		{"not at all", 4, true, "met"},
	} {
		on(keep, now.Add(-time.Hour))
		if c.data {
			store()
		}
		asked := now.Add(time.Second - withdrawalLimit)
		looks := 0
		out, err := d.disable(ctx, s.as("policy"), asked, func() time.Time {
			if looks++; looks >= c.passes {
				return now.Add(2 * time.Second)
			}
			return now
		})
		if err != nil || !out.Deleted || out.Deadline != c.want || looks != 3 {
			t.Errorf("%s: %+v, %v, %d looks, want %s", c.name, out, err, looks, c.want)
		}
		s.expect("test_admin", storedCount, "0")
	}

	// A marker is enough for maintenance: it deletes, and says if that was late.
	on(keep, now.Add(-time.Hour))
	for _, c := range []struct {
		asked time.Time
		late  bool
	}{{now, false}, {long, true}} {
		store()
		if err := d.mark(c.asked.UnixMilli()); err != nil {
			t.Fatal(err)
		}
		if r := maintained(); !r.Purged || r.Record != stateWithdrawn || r.Overdue != c.late {
			t.Errorf("%+v", r)
		}
		s.expect("test_admin", storedCount, "0")
		if r := maintained(); !r.Purged || r.Overdue {
			t.Errorf("nothing was left: %+v", r)
		}
		if err := disableAt(d, s.as("policy"), now); err != nil {
			t.Fatal(err)
		}
		if r := d.state(t, stateOff); r.WithdrawnAt != c.asked.UnixMilli() {
			t.Errorf("withdrawn at %d", r.WithdrawnAt)
		}
		on(keep, now.Add(-time.Hour))
	}

	// A copy of the database from before a withdrawal returns: off in the record, on in the database.
	store()
	s.exec("CREATE TABLE flowwatch.test_policy ENGINE = Memory AS SELECT * FROM flowwatch.policy")
	s.exec("CREATE TABLE flowwatch.test_events ENGINE = Memory AS SELECT * FROM flowwatch.events")
	if err := disableAt(d, s.as("policy"), now); err != nil {
		t.Fatal(err)
	}
	d.state(t, stateOff)
	restore := func() {
		t.Helper()
		s.exec("TRUNCATE TABLE flowwatch.policy")
		s.exec("INSERT INTO flowwatch.policy SELECT * FROM flowwatch.test_policy")
		s.exec("INSERT INTO flowwatch.events SELECT * FROM flowwatch.test_events")
		s.expect("test_read_flows", liveCount, "1")
		if p := current(); !p.Enabled || d.authorize(p) == nil {
			t.Errorf("an old copy permits: %+v", p)
		}
	}
	restore()
	if r := maintained(); !r.Purged {
		t.Errorf("%+v", r)
	}
	s.expect("test_admin", storedCount, "0")
	restore()
	refused("old copy")
	if err := disableAt(d, s.as("policy"), now); err != nil {
		t.Fatal(err)
	}
	on(keep, now.Add(-time.Hour))
	s.expect("test_admin", storedCount, "0")

	// Two commands at once: the withdrawal comes while enable waits for the database.
	err := d.enable(ctx, func() (*client, error) {
		if err := disableAt(d, s.as("policy"), now); err != nil {
			t.Error(err)
		}
		return s.as("policy")()
	}, keep, now)
	if !errors.Is(err, errChangedMeanwhile) {
		t.Errorf("enable ended with %v", err)
	}
	d.state(t, stateOff)
	if d.authorize(current()) == nil {
		t.Error("enable undid a withdrawal")
	}

	// The record cannot be written: the database still deletes, and the command fails.
	if disableAt("/does/not/exist", s.as("policy"), now) == nil {
		t.Error("success without a record")
	}
	if current().Enabled {
		t.Error("the database was not told")
	}
}

// The API tells "off" from "nothing found" with this view.
func TestReadPolicy(t *testing.T) {
	s := startServer(t)
	s.setUp()
	ctx, now := context.Background(), time.Now().UTC()
	db := s.client("test_policy")
	s.expect("test_read_flows", readPolicy, "")
	got := func(enabled, hours string) policy {
		t.Helper()
		p, err := loadPolicy(ctx, db)
		if err != nil {
			t.Fatal(err)
		}
		f := strings.Split(s.value("test_read_flows", readPolicy), "\t")
		cutoff := "4102444800" // 2100: everything has expired
		if p.Enabled {
			cutoff = s.value("test_admin", "SELECT toUnixTimestamp(events) FROM flowwatch.cutoffs")
		}
		if len(f) != 4 || f[0] != enabled || f[1] != hours || f[3] != jsonNumber(p.Revision) {
			t.Errorf("%q, want %s and %s for revision %d", f, enabled, hours, p.Revision)
		} else if a, b := seconds(t, f[2]), seconds(t, cutoff); b-a < 0 || b-a > 5 {
			t.Errorf("cutoff %d, in the views %d", a, b)
		}
		return p
	}
	s.enable(keep, now.Add(-20*time.Hour))
	got("1", "24")
	s.enable(policy{RawHours: 2, HourlyDays: 3, DailyDays: 3}, now.Add(-time.Hour))
	got("1", "2")
	s.enable(keep, now)
	p := got("1", "24")
	// The shorter limit still counts for what began before it was replaced.
	floor := seconds(t, s.value("test_read_flows", "SELECT cutoff_utc FROM flowwatch.read_policy"))
	if want := now.Add(-2 * time.Hour).Unix(); floor < want || floor > want+60 {
		t.Errorf("cutoff %d, want about %d", floor, want)
	}

	// Two newest rows: no answer.
	s.exec("INSERT INTO flowwatch.policy SELECT * FROM flowwatch.policy WHERE revision = " + jsonNumber(p.Revision))
	s.expect("test_read_flows", readPolicy, "")
	if err := disable(ctx, db, now); err != nil {
		t.Fatal(err)
	}
	got("0", "0")

	// To confirm a deletion, the policy role counts rows. It learns nothing else.
	s.exec("CREATE DATABASE test_other")
	s.exec("CREATE TABLE test_other.events ENGINE = MergeTree ORDER BY x AS SELECT 1 AS x")
	s.exec("CREATE TABLE flowwatch.test_other ENGINE = MergeTree ORDER BY x AS SELECT 1 AS x")
	s.exec("INSERT INTO flowwatch.maintenance SELECT now()")
	s.exec("INSERT INTO flowwatch.hours SELECT now(), now()")
	const visible = "SELECT groupUniqArray(database || '.' || table) FROM system.parts WHERE active AND rows > 0 AND "
	const others = "(database = 'test_other' OR table IN ('test_other', 'maintenance'))"
	s.expect("test_admin", "SELECT uniqExact(database, table) FROM system.parts WHERE active AND "+others, "3")
	s.expect("test_policy", visible+others, "[]")
	s.expect("test_policy", visible+"table = 'hours'", "['flowwatch.hours']")
	for _, column := range []string{"*", "partition", "partition_id", "min_time", "path", "bytes_on_disk"} {
		if db.exec(ctx, "SELECT "+column+" FROM system.parts", nil) == nil {
			t.Errorf("the policy role can read %s", column)
		}
	}
	if db.exec(ctx, "SELECT * FROM flowwatch.hours", nil) == nil {
		t.Error("the policy role can read activity")
	}

	for role, allowed := range map[string]bool{"read_flows": true, "read_totals": false, "writer": false, "maintenance": false, "policy": false} {
		if err := s.client("test_"+role).exec(ctx, readPolicy, nil); (err == nil) != allowed {
			t.Errorf("%s: %v", role, err)
		}
	}
	for _, table := range []string{"policy", "cutoffs"} {
		if s.client("test_read_flows").exec(ctx, "SELECT * FROM flowwatch."+table, nil) == nil {
			t.Errorf("the reader can read %s", table)
		}
	}
}

func jsonNumber(n uint64) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func seconds(t *testing.T, text string) (n int64) {
	t.Helper()
	if err := json.Unmarshal([]byte(text), &n); err != nil {
		t.Fatal(err)
	}
	return n
}
