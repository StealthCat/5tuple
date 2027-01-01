package recovery

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func must(t *testing.T, e error) {
	t.Helper()
	if e != nil {
		t.Fatal(e)
	}
}
func encode(t *testing.T, x any) []byte { t.Helper(); b, e := json.Marshal(x); must(t, e); return b }
func write(t *testing.T, path string, data []byte) {
	t.Helper()
	must(t, os.WriteFile(path, data, 0600))
}
func load(t *testing.T, path string) []byte {
	t.Helper()
	b, e := os.ReadFile(path)
	must(t, e)
	return b
}

type fixture struct {
	dir, backup, changes, trust string
	now                         time.Time
	data                        []byte
	cp                          Checkpoint
}

func sample(t *testing.T) *fixture {
	dir := t.TempDir()
	now := time.Now().UTC().Truncate(24 * time.Hour).Add(-12 * time.Hour)
	stamp := func(age time.Duration) string { return now.Add(-age).Format(time.RFC3339) }
	id := Identity{1, "source-a", "backup-a", 10}
	m := Manifest{id, stamp(time.Hour), 86400, 30 * 86400, []HourlyLimit{}, []Row{
		{"summary", "a", stamp(5 * time.Hour), 11},
		{"summary", "a", stamp(90 * time.Minute), 12},
		{"summary", "a", stamp(100 * time.Minute), 13},
		{"detail", "a", stamp(3 * time.Hour), 14},
		{"detail", "b", stamp(3 * time.Hour), 15},
		{"detail", "b", stamp(5 * 24 * time.Hour), 16},
	}}
	data := encode(t, m)
	f := &fixture{dir, filepath.Join(dir, "manifest"), filepath.Join(dir, "events"), filepath.Join(t.TempDir(), "CURRENT"), now, data, Checkpoint{id, id.Start, digest(data), digest(nil)}}
	write(t, f.backup, data)
	write(t, f.changes, nil)
	f.publish(t)
	return f
}
func (f *fixture) publish(t *testing.T) { write(t, f.trust, encode(t, f.cp)) }
func (f *fixture) verify(target string) (int, int, error) {
	return reconcile(filepath.Join(f.dir, target), f.backup, f.changes, f.trust, func() time.Time { return f.now })
}
func (f *fixture) denied(t *testing.T, name string) {
	t.Helper()
	if _, _, e := f.verify(name); e == nil {
		t.Fatal("accepted", name)
	}
}
func (f *fixture) event(scope, action, gateway string, seconds, age int) Change {
	return Change{f.cp.Identity, f.cp.Revision + 1, f.now.Add(-time.Duration(age) * time.Minute).Format(time.RFC3339), scope, action, "intent", gateway, seconds}
}
func (f *fixture) add(t *testing.T, c Change) {
	t.Helper()
	next, e := Append(f.changes, f.data, f.cp, c, c.Phase == "complete")
	must(t, e)
	f.cp = next
}
func (f *fixture) pair(t *testing.T, c Change, result string) {
	t.Helper()
	f.add(t, c)
	c.Revision++
	c.Phase = result
	f.add(t, c)
	f.publish(t)
}

func TestTemporaryReductionAndWithdrawal(t *testing.T) {
	f := sample(t)
	f.pair(t, f.event("summary", "retention", "", 3600, 40), "failed")
	f.pair(t, f.event("summary", "retention", "", 86400, 39), "complete")
	f.pair(t, f.event("detail", "retention", "", 3*86400, 35), "complete")
	f.pair(t, f.event("detail", "retention", "", 30*86400, 33), "complete")
	f.pair(t, f.event("detail", "remove_gateway", "a", 0, 30), "failed")
	f.pair(t, f.event("detail", "add_gateway", "a", 0, 29), "complete")
	f.pair(t, f.event("both", "authorize_recovery", "", 0, 20), "complete")
	for _, dest := range []string{"first", "restart"} {
		n, lost, e := f.verify(dest)
		must(t, e)
		var rows []Row
		must(t, json.Unmarshal(load(t, filepath.Join(f.dir, dest, "aggregates.json")), &rows))
		if n != 2 || lost != 4 || rows[0].Count != 12 || rows[1].Count != 15 {
			t.Fatal("wrong control rows")
		}
	}
	f.denied(t, "first")
}

func TestCheckpointInterruptionAndRollback(t *testing.T) {
	f := sample(t)
	_, _, e := f.verify("unchanged")
	must(t, e)
	old := load(t, f.trust)
	c := f.event("both", "disable", "", 0, 30)
	f.add(t, c)
	f.denied(t, "synced-before-publish")
	f.publish(t)
	f.denied(t, "outstanding")
	c.Revision++
	c.Phase = "failed"
	f.add(t, c)
	f.publish(t)
	f.pair(t, f.event("both", "enable", "", 0, 25), "complete")
	log := load(t, f.changes)
	n, _, e := f.verify("after")
	must(t, e)
	if n != 0 {
		t.Fatal("resurrection")
	}
	write(t, filepath.Join(f.dir, "CURRENT"), old)
	write(t, f.changes, nil)
	f.denied(t, "rolled-back-pair")
	write(t, f.changes, log[:len(log)-1])
	f.denied(t, "torn")
	write(t, f.changes, log)
	f.denied(t, "torn")
	_, _, e = f.verify("fresh")
	must(t, e)
	must(t, os.Remove(f.trust))
	f.denied(t, "no-trust")
	f.publish(t)
	must(t, os.Remove(f.changes))
	f.denied(t, "no-log")
}

func TestCompetingAppendsAndGrant(t *testing.T) {
	f := sample(t)
	c := f.event("both", "enable", "", 0, 30)
	var wg sync.WaitGroup
	out := make(chan Checkpoint, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if cp, e := Append(f.changes, f.data, f.cp, c, false); e == nil {
				out <- cp
			}
		}()
	}
	wg.Wait()
	close(out)
	if len(out) != 1 {
		t.Fatal("expected exactly one committed change")
	}
	f.cp = <-out
	c.Revision++
	c.Phase = "complete"
	if _, e := Append(f.changes, f.data, f.cp, c, false); e == nil {
		t.Fatal("unverified grant")
	}
	for _, bad := range []Change{
		f.event("both", "enable", "", 0, 20),
		f.event("summary", "enable", "", 0, 20),
		f.event("both", "enable", "", 0, 31),
	} {
		if bad.Scope != "both" || bad.Effective < c.Effective {
			bad.Phase = "complete"
		}
		if _, e := Append(f.changes, f.data, f.cp, bad, true); e == nil {
			t.Fatal("bad resolution")
		}
	}
	c.Phase = "failed"
	f.add(t, c)
	f.publish(t)
	write(t, f.changes+".lock", nil)
	f.denied(t, "bad-lock-before")
}

func TestInvalidRecordEvenWithMatchingDigest(t *testing.T) {
	f := sample(t)
	f.pair(t, f.event("both", "disable", "", 0, 40), "complete")
	good := load(t, f.changes)
	lines := bytes.SplitAfter(good, []byte{'\n'})
	for name, b := range map[string][]byte{
		"middle": lines[1], "duplicate": bytes.Repeat(lines[0], 2), "order": bytes.Join([][]byte{lines[1], lines[0]}, nil),
		"wrong-source": bytes.ReplaceAll(good, []byte("source-a"), []byte("source-b")),
		"wrong-backup": bytes.ReplaceAll(good, []byte("backup-a"), []byte("backup-b")),
		"unknown":      bytes.ReplaceAll(good, []byte("disable"), []byte("unknown")),
		"partial":      good[:len(good)-1],
	} {
		write(t, f.changes, b)
		f.cp.Changes = digest(b)
		f.publish(t)
		f.denied(t, name)
	}
}

func TestRejectUnlistedInputAndExpiryDuringWrite(t *testing.T) {
	f := sample(t)
	for name, b := range map[string][]byte{
		"account":      append([]byte(`{"accounts":[],`), f.data[1:]...),
		"duplicate":    append([]byte(`{"version":1,`), f.data[1:]...),
		"future":       bytes.Replace(f.data, []byte("T11:00:00Z"), []byte("T13:00:00Z"), 1),
		"partial-hour": bytes.Replace(f.data, []byte("T09:00:00Z"), []byte("T09:01:00Z"), 1),
	} {
		write(t, f.backup, b)
		f.cp.Manifest = digest(b)
		f.publish(t)
		f.denied(t, name)
	}
	f = sample(t)
	now := f.now
	_, _, e := reconcile(filepath.Join(f.dir, "moving"), f.backup, f.changes, f.trust, func() time.Time { v := now; now = now.Add(20 * time.Hour); return v })
	if e == nil {
		t.Fatal("reported expired row")
	}
}

func TestRefuseAbsentOrAdjacentEvidence(t *testing.T) {
	f := sample(t)
	old := f.trust
	f.trust = filepath.Join(f.dir, "CURRENT")
	f.publish(t)
	f.denied(t, "adjacent")
	f.trust = old
	f.cp.Revision++
	f.publish(t)
	f.denied(t, "missing-change")
	f.cp.Revision--
	f.publish(t)
	write(t, f.backup, append(f.data, ' '))
	f.denied(t, "changed-backup")
	write(t, f.backup, f.data)
	f.now = f.now.Add(7 * 24 * time.Hour)
	f.denied(t, "over-age")
}

func TestFailedExtensionCannotRestoreOrExtend(t *testing.T) {
	f := sample(t)
	f.pair(t, f.event("summary", "retention", "", 3600, 40), "complete")
	f.pair(t, f.event("summary", "retention", "", 86400, 39), "failed")
	n, _, e := f.verify("still-short")
	must(t, e)
	if n != 3 {
		t.Fatal("failed grant changed the one hour limit")
	}
}

func TestBackdatedResolutionAndStalePair(t *testing.T) {
	f := sample(t)
	f.pair(t, f.event("detail", "remove_gateway", "a", 0, 40), "complete")
	checkpoint := f.cp
	journal := load(t, f.changes)
	f.pair(t, f.event("summary", "disable", "", 0, 35), "complete")
	write(t, f.changes, journal)
	write(t, filepath.Join(f.dir, "adjacent-checkpoint"), encode(t, checkpoint))
	f.denied(t, "both-files-rolled-back")
	f = sample(t)
	c := f.event("both", "authorize_recovery", "", 0, 20)
	f.add(t, c)
	c.Revision++
	c.Phase = "complete"
	c.Effective = f.now.Add(-30 * time.Minute).Format(time.RFC3339)
	if _, e := Append(f.changes, f.data, f.cp, c, true); e == nil {
		t.Fatal("backdated authorization")
	}
}
