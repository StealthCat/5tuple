package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"time"
)

// The record says whether detail may be used. It is kept outside the database, so that a
// withdrawal holds while the database is away, after every restart, and if an old copy of
// the database returns. Nothing may be read or written without a record that says
// "enabled" and names the revision of the database's policy. The format is described in
// storage/clickhouse/README.md, because the API reads it too.
type record struct {
	Version     int    `json:"version"`
	State       string `json:"state"`
	Revision    uint64 `json:"revision"`         // of the policy, if enabled or changing
	SinceMilli  int64  `json:"enabled_since_ms"` // of the same policy
	WithdrawnAt int64  `json:"withdrawn_at_ms"`  // when the withdrawal was asked for
	Token       string `json:"token"`            // new with every change
}

const (
	stateEnabled   = "enabled"
	stateChanging  = "changing"  // a change of the policy has begun and is not confirmed
	stateWithdrawn = "withdrawn" // the database has not confirmed the deletion
	stateOff       = "off"       // it has
)

const (
	recordEnv  = "FLOWWATCH_DETAIL_RECORD"
	recordName = "detail.json"
	// withdrawalLimit is how long deletion may take after a withdrawal.
	withdrawalLimit = 24 * time.Hour
)

var errChangedMeanwhile = errors.New("the detail record was changed by another command, so detail stays blocked")

// records is the directory that holds the record. It may not be on a temporary file
// system, and not on the database's volume.
type records string

func recordsFromEnv() records { return records(os.Getenv(recordEnv)) }

func (d records) check() error {
	if !filepath.IsAbs(string(d)) {
		return errors.New(recordEnv + " must be the absolute path of the directory with the detail record")
	}
	return nil
}

// read returns the record as it is now. A missing one is an error like any other. A
// marker counts more than the file: see mark.
func (d records) read() (record, error) {
	if err := d.check(); err != nil {
		return record{}, err
	}
	switch marked, err := d.markers(); {
	case err != nil:
		return record{}, err
	case len(marked) > 0:
		return marked[0], nil
	}
	path := filepath.Join(string(d), recordName)
	info, err := os.Lstat(path)
	if err != nil {
		return record{}, err
	}
	if !info.Mode().IsRegular() {
		return record{}, errors.New("the detail record is not a regular file")
	}
	f, err := os.Open(path)
	if err != nil {
		return record{}, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 1025))
	if err != nil {
		return record{}, err
	}
	// It must be exactly what this program writes. So nothing may be missing, unknown,
	// repeated or added.
	var r record
	if len(b) > 1024 || json.Unmarshal(b, &r) != nil || r.check() != nil || !bytes.Equal(b, r.line()) {
		return record{}, errors.New("the detail record is damaged")
	}
	return r, nil
}

func (r record) line() []byte {
	b, _ := json.Marshal(r) // cannot fail
	return append(b, '\n')
}

// lock keeps other commands out until the returned function is called.
func (d records) lock() (func(), error) {
	if err := d.check(); err != nil { // or the lock would appear in the current directory
		return nil, err
	}
	return lockRecord(filepath.Join(string(d), recordName+".lock"))
}

// A marker is a file that only its name describes: a withdrawal, and when it was asked for.
var markerName = regexp.MustCompile(`^withdrawn-([1-9][0-9]{12})$`)

// markers returns the withdrawals that could not be written down, the earliest first.
func (d records) markers() ([]record, error) {
	files, err := os.ReadDir(string(d)) // sorted by name, and all times have 13 digits
	if err != nil {
		return nil, err
	}
	var marked []record
	for _, f := range files {
		if m := markerName.FindStringSubmatch(f.Name()); m != nil {
			at, _ := strconv.ParseInt(m[1], 10, 64)
			marked = append(marked, record{Version: 1, State: stateWithdrawn, WithdrawnAt: at, Token: f.Name()})
		}
	}
	return marked, nil
}

// mark turns the record into a marker. That takes the permission away and keeps the time
// of the withdrawal in one step, and needs no room for data on a full disk.
func (d records) mark(at int64) error {
	if err := d.check(); err != nil {
		return err
	}
	marker := filepath.Join(string(d), fmt.Sprintf("withdrawn-%d", at))
	err := os.Rename(filepath.Join(string(d), recordName), marker)
	if errors.Is(err, os.ErrNotExist) { // nothing to take away, but the time still matters
		var f *os.File
		if f, err = os.OpenFile(marker, os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
			err = f.Close()
		}
	}
	if err != nil {
		return err
	}
	return d.sync()
}

func (r record) check() error {
	bound := r.Revision != 0 && r.SinceMilli > 0
	empty := r.Revision == 0 && r.SinceMilli == 0
	if r.Version == 1 && r.Token != "" {
		switch r.State {
		case stateEnabled:
			if bound && r.WithdrawnAt == 0 {
				return nil
			}
		case stateChanging:
			if (bound || empty) && r.WithdrawnAt == 0 {
				return nil
			}
		case stateWithdrawn, stateOff:
			if empty && r.WithdrawnAt > 0 {
				return nil
			}
		}
	}
	return errors.New("the detail record contradicts itself")
}

// change replaces the record, if decide agrees. decide gets the zero record if there is
// no valid one. Changes happen one at a time, and a reader sees the old or the new record.
func (d records) change(decide func(old record) (record, error)) (record, error) {
	if err := d.check(); err != nil {
		return record{}, err
	}
	unlock, err := d.lock()
	if err != nil {
		return record{}, err
	}
	defer unlock()
	d.clear()
	old, err := d.read()
	if err != nil {
		old = record{}
	}
	r, err := decide(old)
	if err != nil {
		return record{}, err
	}
	r.Version, r.Token = 1, rand.Text()
	if err := r.check(); err != nil {
		return record{}, err
	}
	if err := d.replace(r.line()); err != nil {
		return record{}, err
	}
	// A marker may have come while this was under way: whoever made it could not get the
	// lock. So one is removed only if this record says the same or more. Any other stays,
	// and counts more than this record.
	marked, err := d.markers()
	if err != nil {
		return record{}, err
	}
	for _, m := range marked {
		if r.State != stateWithdrawn || m.WithdrawnAt < r.WithdrawnAt {
			return record{}, errChangedMeanwhile
		}
		if err := os.Remove(filepath.Join(string(d), m.Token)); err != nil {
			return record{}, err
		}
	}
	if len(marked) > 0 {
		return r, d.sync()
	}
	return r, nil
}

// temporaryName is what replace calls its files.
var temporaryName = regexp.MustCompile(`^` + regexp.QuoteMeta(recordName) + `\.new-[0-9]+$`)

// clear removes the temporary files of a program that was killed. Call it with the lock.
// It looks only at the entries of this one directory. Any that stay do no harm.
func (d records) clear() {
	files, err := os.ReadDir(string(d))
	if err != nil {
		return
	}
	for _, f := range files {
		if f.Type().IsRegular() && temporaryName.MatchString(f.Name()) {
			_ = os.Remove(filepath.Join(string(d), f.Name()))
		}
	}
}

// replace returns once the new record would survive a power loss.
func (d records) replace(b []byte) (err error) {
	path := filepath.Join(string(d), recordName)
	f, err := os.CreateTemp(string(d), recordName+".new-")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = os.Remove(f.Name())
		}
	}()
	_, err = f.Write(b)
	// The API reads it as another user. It holds no secrets and no activity.
	err = errors.Join(err, f.Chmod(0o644), f.Sync(), f.Close())
	if err != nil {
		return err
	}
	if err = os.Rename(f.Name(), path); err != nil {
		return err
	}
	return d.sync()
}

func (d records) sync() error {
	dir, err := os.Open(string(d))
	if err != nil {
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}

// from makes a change only if nobody else has changed the record since.
func (r record) from(token string) func(record) (record, error) {
	return func(old record) (record, error) {
		if old.Token != token {
			return record{}, errChangedMeanwhile
		}
		return r, nil
	}
}

// permits says whether detail may be used at all. It needs no database.
func (d records) permits() (record, error) {
	r, err := d.read()
	if err != nil {
		return r, errors.Join(errDisabled, err)
	}
	if r.State != stateEnabled {
		return r, fmt.Errorf("%w: the detail record says %q", errDisabled, r.State)
	}
	return r, nil
}

// authorize says whether detail may be used under this policy of the database.
func (d records) authorize(p policy) error {
	r, err := d.permits()
	if err == nil && (!p.Enabled || p.Revision != r.Revision || p.SinceMilli != r.SinceMilli) {
		return fmt.Errorf("%w: the database has another policy than the detail record", errDisabled)
	}
	return err
}

type connector func() (*client, error)

// remove is the last way to take the permission away. It loses the time.
func (d records) remove() error {
	if err := d.check(); err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(string(d), recordName)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return d.sync()
}

// withdrawal is what disable reports, also if it fails. It holds no activity.
type withdrawal struct {
	RequestedAt string `json:"requested_at"`
	DeleteBy    string `json:"delete_by"` // 24 hours later. The limits of the policy may end earlier
	// BlockedBy is what keeps every reader and writer out: "detail record" also works
	// while the database is away, "database" only as long as this database stays.
	BlockedBy string `json:"blocked_by"`
	Deleted   bool   `json:"deletion_confirmed"`
	Deadline  string `json:"deadline"` // DeleteBy is open, met, missed or unproven
}

const blockedByNothing = "NOTHING"

// disable blocks every use first, without the database, and then deletes. asked is when
// the withdrawal was really asked for, if that was before now. An earlier time that is
// already known always counts.
//
// If the record cannot be written, it becomes a marker, or else it is removed. All of
// that blocks. If nothing works and the database is away, nothing blocks, and the
// report and the error say so.
func (d records) disable(ctx context.Context, connect connector, asked time.Time, clock func() time.Time) (withdrawal, error) {
	now := clock()
	at, unproven := min(asked.UnixMilli(), now.UnixMilli()), false
	before, unreadable := d.read()
	if unreadable == nil && before.State == stateWithdrawn {
		at = min(at, before.WithdrawnAt)
	}
	out := withdrawal{BlockedBy: "detail record", Deadline: "open"}
	r, blocked := d.change(func(old record) (record, error) {
		if old.State == stateWithdrawn {
			at = min(at, old.WithdrawnAt)
		}
		return record{State: stateWithdrawn, WithdrawnAt: at}, nil
	})
	if blocked != nil {
		blocked = fmt.Errorf("the withdrawal could not be written to the detail record: %w", blocked)
		// Look at what is there, not at what was there, and let nobody change it meanwhile.
		// If the lock is what fails, nobody else can get it either.
		unlock, err := d.lock()
		if err != nil {
			unlock = func() {}
		}
		if now, err := d.read(); err != nil || now.State != stateWithdrawn || now.WithdrawnAt > at {
			if err := d.mark(at); err != nil {
				blocked = errors.Join(blocked, err)
				if err := d.remove(); err != nil {
					blocked, out.BlockedBy = errors.Join(blocked, err), blockedByNothing
				}
			}
		}
		unlock()
	}
	out.RequestedAt = time.UnixMilli(at).UTC().Format(time.RFC3339Nano)
	due := time.UnixMilli(at).Add(withdrawalLimit)
	out.DeleteBy = due.UTC().Format(time.RFC3339Nano)

	db, err := connect()
	var found uint64
	counting := clock()
	if err == nil {
		// Without a valid record, an earlier withdrawal may have been lost.
		var p policy
		if p, err = loadPolicy(ctx, db); err == nil {
			found, err = storedRows(ctx, db)
			unproven = unreadable != nil && (p.Enabled || found > 0)
		}
		err = errors.Join(err, withdraw(ctx, db, now)) // whatever could be learned
	}
	// From here on, only the time after the deletion counts. It may have taken long.
	late := clock().After(due)
	if err != nil {
		if late {
			out.Deadline = "missed"
		}
		err = fmt.Errorf("deletion is not confirmed, so run disable again: %w", err)
		if out.BlockedBy == blockedByNothing {
			err = errors.Join(errors.New("DETAIL IS NOT BLOCKED. Stop the API and the writer, and do not start them with detail until disable has confirmed the deletion"), err)
		}
		return out, errors.Join(err, blocked)
	}
	out.Deleted = true
	switch {
	case counting.After(due) && found > 0: // it was still there when it was too late
		out.Deadline = "missed"
	case late || unproven: // it may have been deleted in time, here or by maintenance, or not
		out.Deadline = "unproven"
	default:
		out.Deadline = "met"
	}
	if blocked != nil {
		if out.BlockedBy == blockedByNothing {
			out.BlockedBy = "database"
		}
		return out, fmt.Errorf("deleted, but repair the directory of the detail record and run disable again: %w", blocked)
	}
	_, err = d.change(record{State: stateOff, WithdrawnAt: r.WithdrawnAt}.from(r.Token))
	return out, err
}

// withdraw turns storage off in the database, deletes everything and checks both.
func withdraw(ctx context.Context, db *client, now time.Time) error {
	err := disable(ctx, db, now)
	// A batch may have been under way. The writer sends no other.
	for try := 0; err == nil; try++ {
		var left uint64
		if left, err = storedRows(ctx, db); err != nil || left == 0 {
			break
		}
		if try == 5 {
			err = errors.New("activity data is still stored after deleting it")
			break
		}
		time.Sleep(200 * time.Millisecond)
		err = purge(ctx, db)
	}
	if err != nil {
		return err
	}
	p, err := loadPolicy(ctx, db)
	if err == nil && p.Enabled {
		err = errors.New("storage was enabled again meanwhile")
	}
	return err
}

var errAmbiguous = errors.New("refused, and nothing was deleted: the detail record does not prove what may happen to this database. " +
	"To delete everything in it, run disable, and then enable again")

// enable blocks every use until the database has confirmed the new policy. It changes the
// limits of the policy that the record permits, or starts on a store that is proven to be
// off and empty. It refuses everything else, and only disable decides to delete.
func (d records) enable(ctx context.Context, connect connector, p policy, now time.Time) error {
	if err := p.check(); err != nil {
		return err
	}
	if err := d.check(); err != nil {
		return err
	}
	r, err := d.read()
	if err != nil {
		r = record{} // proves nothing, and stays as it is until the database has answered
	}
	switch r.State {
	case stateWithdrawn:
		return errors.New("a withdrawal is not finished: run disable first")
	case stateEnabled:
		changing := record{State: stateChanging, Revision: r.Revision, SinceMilli: r.SinceMilli}
		if r, err = d.change(changing.from(r.Token)); err != nil {
			return err
		}
	}
	db, err := connect()
	if err != nil {
		return err
	}
	current, err := loadPolicy(ctx, db)
	if err != nil {
		return err
	}
	same := current.Enabled && r.State == stateChanging && r.Revision != 0 && current.SinceMilli == r.SinceMilli && current.Revision >= r.Revision
	if !same {
		rows, err := storedRows(ctx, db)
		if err != nil {
			return err
		}
		if current.Enabled || rows > 0 {
			return errAmbiguous
		}
		if r, err = d.change(record{State: stateChanging}.from(r.Token)); err != nil {
			return err
		}
	}
	if err := enable(ctx, db, p, now); err != nil {
		return err
	}
	saved, err := loadPolicy(ctx, db)
	if err != nil {
		return err
	}
	if !saved.Enabled || saved.RawHours != p.RawHours || saved.HourlyDays != p.HourlyDays || saved.DailyDays != p.DailyDays {
		return errors.New("the database did not confirm the new policy, so detail stays blocked")
	}
	_, err = d.change(record{State: stateEnabled, Revision: saved.Revision, SinceMilli: saved.SinceMilli}.from(r.Token))
	return err
}
