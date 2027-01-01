package recovery

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"time"
)

// Reconcile creates a fresh offline fixture. The caller supplies a frozen,
// independently trusted current checkpoint. It is never taken from the backup.
func Reconcile(target, backup, journal, checkpoint string) (int, int, error) {
	return reconcile(target, backup, journal, checkpoint, time.Now)
}

func reconcile(target, backup, journal, checkpoint string, clock func() time.Time) (int, int, error) {
	if os.Mkdir(target, 0700) != nil {
		return 0, 0, refused
	}
	parent := func(p string) (os.FileInfo, error) {
		return os.Stat(filepath.Dir(p))
	}
	trust, e := parent(checkpoint)
	if e != nil {
		return 0, 0, refused
	}
	for _, path := range []string{backup, journal} {
		dir, e := parent(path)
		if e != nil || os.SameFile(dir, trust) {
			return 0, 0, refused
		}
	}
	unlock, e := lock(journal)
	if e != nil {
		return 0, 0, e
	}
	defer unlock()
	evidence, e := read(checkpoint)
	var cp Checkpoint
	if e != nil || decode(evidence, &cp) != nil {
		return 0, 0, refused
	}
	data, e := read(backup)
	if e != nil {
		return 0, 0, e
	}
	log, e := read(journal)
	if e != nil {
		return 0, 0, e
	}
	now := clock().UTC()
	rows, e := replay(data, log, cp, now, true)
	if e != nil {
		return 0, 0, e
	}
	var manifest Manifest
	if json.Unmarshal(data, &manifest) != nil {
		return 0, 0, refused
	}
	body, e := json.Marshal(rows)
	if e != nil {
		return 0, 0, refused
	}
	path := filepath.Join(target, "pending.json")
	f, e := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if e != nil {
		return 0, 0, refused
	}
	_, e = f.Write(body)
	if e == nil {
		e = f.Sync()
	}
	if f.Close() != nil || e != nil {
		return 0, 0, refused
	}
	actual, e := read(path)
	if e != nil || !bytes.Equal(actual, body) {
		return 0, 0, refused
	}
	current, e := read(checkpoint)
	if e != nil || !bytes.Equal(current, evidence) {
		return 0, 0, refused
	}
	// Do not report success if a row expired while the target was written.
	end := clock().UTC()
	if end.Before(now) {
		return 0, 0, refused
	}
	after, e := replay(data, log, cp, end, true)
	if e != nil || len(after) != len(rows) {
		return 0, 0, refused
	}
	if os.Rename(path, filepath.Join(target, "aggregates.json")) != nil {
		return 0, 0, refused
	}
	return len(rows), len(manifest.Rows) - len(rows), nil
}
