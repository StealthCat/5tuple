package recovery

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"time"
)

// Offline fixtures only. The caller owns a stable private parent, freezes
// the input bytes and supplies CURRENT independently of those bytes.
// No successful return authorizes a reader or activates a store.
type targetInputs struct {
	manifest, journal []byte
	current           func() (Checkpoint, error)
	clock             func() time.Time
}

// The simulated adapter must report the verified stored mark, including
// any later mark already present. A process exit code cannot attest it.
type summaryAdapter func(context.Context, string, time.Time) (time.Time, error)

// Validate the entire stream, including detail-only records and the final
// resolution, before projecting it onto the single summary withdrawal mark.
func (in targetInputs) summaryFloor(cp Checkpoint, now time.Time) (time.Time, error) {
	if _, err := replay(in.manifest, in.journal, cp, now, true); err != nil {
		return time.Time{}, refused
	}
	var m Manifest
	if json.Unmarshal(in.manifest, &m) != nil {
		return time.Time{}, refused
	}
	p := policy{limit: m.Summary}
	for log := in.journal; len(log) > 0; {
		line, rest, ok := bytes.Cut(log, []byte{'\n'})
		var c Change
		if !ok || json.Unmarshal(line, &c) != nil {
			return time.Time{}, refused
		}
		log = rest
		if c.Scope == "detail" {
			continue
		}
		// A store-wide mark cannot enforce a per-gateway withdrawal.
		if c.Action == "remove_gateway" {
			return time.Time{}, refused
		}
		at, err := utc(c.Effective)
		if err != nil {
			return time.Time{}, refused
		}
		p.apply(c, at)
	}
	// Summary ends and effective timestamps are whole seconds.
	p.advance(now.Truncate(time.Second))
	return p.floor, nil
}

var discardFailed = errors.New("offline copy requires isolated cleanup")

// The spent record outlives the copy. Only the creator can start work.
// An existing path (including a symlink) is never adopted as a new copy.
type targetAttempt struct {
	path  string
	owner string
	dir   os.FileInfo
}

func privateDir(path string) (os.FileInfo, error) {
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() || runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0 {
		return nil, refused
	}
	return info, nil
}

func attemptPath(parent, name string) (string, error) {
	if !filepath.IsAbs(parent) || !opaque.MatchString(name) {
		return "", refused
	}
	if _, err := privateDir(parent); err != nil {
		return "", refused
	}
	return filepath.Join(parent, name), nil
}

func exclusiveRecord(path, value string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return refused
	}
	_, err = f.WriteString(value)
	if err == nil {
		err = f.Sync()
	}
	if f.Close() != nil || err != nil {
		return refused
	}
	return nil
}

func reserveTarget(parent, name string) (targetAttempt, error) {
	path, err := attemptPath(parent, name)
	if err != nil {
		return targetAttempt{}, refused
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		return targetAttempt{}, refused
	}
	var nonce [16]byte
	if _, err = rand.Read(nonce[:]); err != nil {
		return targetAttempt{}, refused
	}
	a := targetAttempt{path: path, owner: name + "-" + hex.EncodeToString(nonce[:])}
	if exclusiveRecord(path+".spent", a.owner) != nil {
		return targetAttempt{}, refused
	}
	return a, nil
}

func (a *targetAttempt) create() error {
	if os.Mkdir(a.path, 0700) != nil {
		return refused
	}
	var err error
	a.dir, err = privateDir(a.path)
	if err != nil || exclusiveRecord(filepath.Join(a.path, ".owner"), a.owner) != nil {
		// No adapter has run. Never recursively remove an unmarked directory.
		return discardFailed
	}
	return nil
}

func (a targetAttempt) ownsCopy() bool {
	dir, err := privateDir(a.path)
	if err != nil || a.dir != nil && !os.SameFile(a.dir, dir) {
		return false
	}
	data, err := read(filepath.Join(a.path, ".owner"))
	return err == nil && string(data) == a.owner
}

func (a targetAttempt) discard() error {
	if !a.ownsCopy() || os.RemoveAll(a.path) != nil {
		return discardFailed
	}
	return nil
}

// After a process interruption only the offline supervisor, once it knows
// the adapter has stopped, may discard that attempt. Never run on a retry.
// The private parent and spent records must survive the restart.
func discardInterrupted(parent, name string) error {
	path, err := attemptPath(parent, name)
	if err != nil {
		return refused
	}
	receipt, err := read(path + ".spent")
	if err != nil || len(receipt) != len(name)+33 || !bytes.HasPrefix(receipt, []byte(name+"-")) {
		return refused
	}
	if _, err := hex.DecodeString(string(receipt[len(name)+1:])); err != nil {
		return refused
	}
	return targetAttempt{path: path, owner: string(receipt)}.discard()
}

func (in targetInputs) stageSummary(ctx context.Context, parent, name string, apply summaryAdapter) (err error) {
	a, err := reserveTarget(parent, name)
	if err != nil {
		return err
	}
	if ctx.Err() != nil || apply == nil || in.current == nil || in.clock == nil {
		return refused
	}
	cp, err := in.current()
	if err != nil {
		return refused
	}
	start := in.clock().UTC()
	until, err := in.summaryFloor(cp, start)
	if err != nil || ctx.Err() != nil {
		return refused
	}
	if err = a.create(); err != nil {
		return err
	}
	accepted := false
	defer func() {
		if !accepted && a.discard() != nil {
			err = discardFailed
		}
	}()
	if ctx.Err() != nil {
		return refused
	}
	stored, err := apply(ctx, a.path, until)
	if err != nil || stored.Before(until) || ctx.Err() != nil {
		return refused
	}
	current, err := in.current()
	if err != nil || current != cp {
		return refused
	}
	end := in.clock().UTC()
	if end.Before(start) || stored.After(end) {
		return refused
	}
	floor, err := in.summaryFloor(current, end)
	if err != nil || stored.Before(floor) || ctx.Err() != nil || !a.ownsCopy() {
		return refused
	}
	receipt, err := read(a.path + ".spent")
	if err != nil || string(receipt) != a.owner {
		return refused
	}
	// Only an unfinished copy has an ownership marker eligible for discard.
	// A sealed fixture is still offline and cannot be attempted again.
	if os.Rename(filepath.Join(a.path, ".owner"), filepath.Join(a.path, ".verified")) != nil {
		return refused
	}
	accepted = true
	return nil
}
