package recovery

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

// Only for private synthetic fixtures. The supplied binaries are trusted,
// local, single-process tools. Neither may leave any workers behind.
type summaryTrial struct {
	inputs             targetInputs
	backup, checkpoint string
	backupDigest       string
	initial            time.Time
	// Independently verify the fixture's exact stored mark, policy, rows
	// and totals. Return the number of windows, excluding problem rows.
	inspect  func(context.Context, string, time.Time) (int, error)
	withdraw func(context.Context, string, time.Time) ([]byte, error)
}

type boundedOutput struct {
	buf   bytes.Buffer
	limit int
}

func (b *boundedOutput) Write(p []byte) (int, error) {
	if len(p) > b.limit-b.buf.Len() {
		return 0, refused
	}
	return b.buf.Write(p)
}

// Run and wait even on cancellation. Do not relay diagnostics, search PATH
// or invoke a shell. A process whose exit cannot be confirmed blocks cleanup.
func runSummaryTool(ctx context.Context, tool string, args ...string) ([]byte, []byte, error) {
	if !filepath.IsAbs(tool) {
		return nil, nil, refused
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, tool, args...)
	cmd.Env = []string{}
	cmd.WaitDelay = time.Second
	out, diag := boundedOutput{limit: 16384}, boundedOutput{limit: 256}
	cmd.Stdout, cmd.Stderr = &out, &diag
	err := cmd.Run()
	if cmd.Process != nil && (cmd.ProcessState == nil || errors.Is(err, exec.ErrWaitDelay)) {
		return nil, nil, adapterActive
	}
	if err != nil || ctx.Err() != nil {
		return nil, nil, refused
	}
	return out.buf.Bytes(), diag.buf.Bytes(), nil
}

func historyWithdrawal(tool string) func(context.Context, string, time.Time) ([]byte, error) {
	return func(ctx context.Context, path string, until time.Time) ([]byte, error) {
		out, diag, err := runSummaryTool(ctx, tool, "withdraw", "-db", path, "-until", until.UTC().Format(time.RFC3339Nano))
		if err != nil {
			return nil, err
		}
		if len(out) != 0 {
			return nil, refused
		}
		return diag, nil
	}
}

// A nonempty journal or WAL makes a standalone main file insufficient
// evidence. Never replay sidecars into a backup to make it pass.
func historyBytes(path string) ([]byte, error) {
	for _, suffix := range []string{"-journal", "-wal", "-shm"} {
		info, err := os.Lstat(path + suffix)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil || !info.Mode().IsRegular() || info.Size() != 0 {
			return nil, refused
		}
	}
	return read(path)
}

// Compare the seal with the reservation captured before running the helper.
// An ambiguous seal never authorizes another pass or automatic cleanup.
func sealedCopy(owner targetAttempt) bool {
	info, e := privateDir(owner.path)
	if e != nil || !os.SameFile(info, owner.dir) {
		return false
	}
	if _, err := os.Lstat(filepath.Join(owner.path, ".owner")); !errors.Is(err, os.ErrNotExist) {
		return false
	}
	seal, se := read(filepath.Join(owner.path, ".verified"))
	receipt, re := read(owner.path + ".spent")
	return se == nil && re == nil && string(seal) == owner.owner && bytes.Equal(receipt, seal)
}

func (s summaryTrial) run(ctx context.Context, parent, name string) (times []time.Duration, err error) {
	if s.inspect == nil || s.withdraw == nil || s.inputs.current == nil || s.inputs.clock == nil || s.initial.IsZero() {
		return nil, refused
	}
	original, e := historyBytes(s.backup)
	if e != nil || digest(original) != s.backupDigest {
		return nil, refused
	}
	evidence, e := read(s.checkpoint)
	var trusted Checkpoint
	if e != nil || decode(evidence, &trusted) != nil {
		return nil, refused
	}
	unchanged := func() bool {
		data, e := historyBytes(s.backup)
		proof, pErr := read(s.checkpoint)
		return e == nil && pErr == nil && bytes.Equal(original, data) && bytes.Equal(evidence, proof)
	}
	// Compare the independent inputs on failures too, including cancellation.
	defer func() {
		if err != nil && !unchanged() {
			err = errors.Join(err, refused)
		}
	}()
	in := s.inputs
	in.current = func() (Checkpoint, error) {
		cp, e := s.inputs.current()
		if e != nil || cp != trusted || !unchanged() {
			return Checkpoint{}, refused
		}
		return cp, nil
	}
	var owner targetAttempt
	var db string
	var copyID os.FileInfo
	verified := original
	// A byte-identical replacement could be a hard link to the backup.
	// Pin the freshly created file before calling out to any other code.
	sameCopy := func() bool {
		info, e := os.Lstat(db)
		return e == nil && info.Mode().IsRegular() && os.SameFile(info, copyID)
	}
	var before int
	var last time.Time
	in.clock = func() time.Time {
		now := s.inputs.clock().UTC()
		if now.Before(last) {
			return time.Time{}
		}
		last = now
		return now
	}
	mark := s.initial
	apply := func(ctx context.Context, dir string, until time.Time) (time.Time, error) {
		if db == "" {
			db = filepath.Join(dir, "history")
			receipt, e := read(dir + ".spent")
			info, statErr := privateDir(dir)
			owner = targetAttempt{path: dir, owner: string(receipt), dir: info}
			if e != nil || statErr != nil || !owner.ownsCopy() || exclusiveRecord(db, string(original)) != nil {
				return time.Time{}, refused
			}
			file, e := os.Open(db)
			if e != nil {
				return time.Time{}, refused
			}
			copyID, e = file.Stat()
			if file.Close() != nil || e != nil {
				return time.Time{}, refused
			}
		}
		if !owner.ownsCopy() || dir != owner.path || !sameCopy() {
			return time.Time{}, discardFailed
		}
		count, e := s.inspect(ctx, db, mark)
		if e != nil {
			return time.Time{}, e
		}
		if len(times) > 0 && count != before {
			return time.Time{}, refused
		}
		if _, e = in.current(); e != nil {
			return time.Time{}, refused
		}
		now := in.clock().UTC()
		if now.IsZero() || mark.After(now) || until.After(now) || ctx.Err() != nil || !owner.ownsCopy() || !sameCopy() {
			return time.Time{}, refused
		}
		data, e := historyBytes(db)
		if e != nil || !bytes.Equal(data, verified) {
			return time.Time{}, refused
		}
		started := time.Now()
		line, e := s.withdraw(ctx, db, until)
		times = append(times, time.Since(started))
		if e != nil {
			return time.Time{}, e
		}
		if until.After(mark) {
			mark = until
		}
		if !owner.ownsCopy() || !sameCopy() {
			return time.Time{}, discardFailed
		}
		verified, e = historyBytes(db)
		if e != nil {
			return time.Time{}, refused
		}
		remaining, e := s.inspect(ctx, db, mark)
		if e != nil {
			return time.Time{}, e
		}
		want := fmt.Sprintf("deleted=%d expired_until=%s\n", count-remaining, mark.UTC().Format(time.RFC3339Nano))
		if remaining < 0 || remaining > count || string(line) != want {
			return time.Time{}, refused
		}
		before = remaining
		return mark, nil
	}
	if err = in.stageSummary(ctx, parent, name, apply); err != nil {
		return times, err
	}

	// A seal is provisional. After the last potentially slow reads, sample
	// time again. Never write to a sealed or ambiguous copy, even to catch up.
	if _, e = in.current(); e != nil || !sealedCopy(owner) || !sameCopy() {
		return times, refused
	}
	count, e := s.inspect(ctx, db, mark)
	if e != nil || count != before {
		return times, refused
	}
	if _, e = in.current(); e != nil {
		return times, refused
	}
	if !sealedCopy(owner) || !sameCopy() {
		return times, refused
	}
	actual, e := historyBytes(db)
	if e != nil || !bytes.Equal(actual, verified) {
		return times, refused
	}
	end := in.clock().UTC()
	floor, e := in.summaryFloor(trusted, end)
	if e != nil || end.IsZero() || mark.Before(floor) || mark.After(end) || ctx.Err() != nil {
		return times, refused
	}
	return times, nil
}
