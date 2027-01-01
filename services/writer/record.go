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

// read returns the record as it is now. A missing one is an error like any other.
func (d records) read() (record, error) {
	if err := d.check(); err != nil {
		return record{}, err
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

func (r record) check() error {
	bound, withdrawn := r.Revision != 0 && r.SinceMilli > 0, r.WithdrawnAt > 0
	empty := r.Revision == 0 && r.SinceMilli == 0
	if r.Version == 1 && r.Token != "" {
		switch r.State {
		case stateEnabled:
			if bound && !withdrawn {
				return nil
			}
		case stateChanging:
			if (bound || empty) && !withdrawn {
				return nil
			}
		case stateWithdrawn, stateOff:
			if empty && withdrawn {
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
	unlock, err := lockRecord(filepath.Join(string(d), recordName+".lock"))
	if err != nil {
		return record{}, err
	}
	defer unlock()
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
	return r, d.replace(r.line())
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

// remove takes the permission away without writing anything, for example on a full disk.
func (d records) remove() error {
	if err := d.check(); err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(string(d), recordName)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return d.sync()
}

// disable blocks every use first, without the database, and then deletes. If the record
// cannot be written, it is removed, which blocks too. If that fails as well, nothing
// blocks while the database is away, and the error says so.
func (d records) disable(ctx context.Context, connect connector, now time.Time) error {
	r, blocked := d.change(func(old record) (record, error) {
		at := now.UnixMilli()
		if old.State == stateWithdrawn {
			at = old.WithdrawnAt // still the same one
		}
		return record{State: stateWithdrawn, WithdrawnAt: at}, nil
	})
	if blocked != nil {
		if err := d.remove(); err != nil {
			blocked = fmt.Errorf("DETAIL IS NOT BLOCKED by the detail record: stop everything that reads or writes detail, then run disable again: %w", errors.Join(blocked, err))
		} else {
			blocked = fmt.Errorf("the withdrawal could not be recorded. The detail record was removed, which blocks detail. Run disable again: %w", blocked)
		}
	}
	db, err := connect()
	if err == nil {
		err = withdraw(ctx, db, now)
	}
	if err != nil {
		return errors.Join(blocked, fmt.Errorf("deletion is not confirmed, so run disable again: %w", err))
	}
	if blocked != nil {
		return blocked
	}
	_, err = d.change(record{State: stateOff, WithdrawnAt: r.WithdrawnAt}.from(r.Token))
	return err
}

// withdraw turns storage off in the database, and checks that it is.
func withdraw(ctx context.Context, db *client, now time.Time) error {
	if err := disable(ctx, db, now); err != nil {
		return err
	}
	p, err := loadPolicy(ctx, db)
	if err == nil && p.Enabled {
		err = errors.New("storage was enabled again meanwhile")
	}
	return err
}

// enable blocks every use until the database has confirmed the new policy. What is
// stored is kept only if the record proves that it was never withdrawn. Otherwise it is
// deleted first. So an interrupted withdrawal is finished before anything new is stored.
func (d records) enable(ctx context.Context, connect connector, p policy, now time.Time) error {
	if err := p.check(); err != nil {
		return err
	}
	// Nothing is changed for an old record that permits nothing.
	r, err := d.change(func(old record) (record, error) {
		if old.State == stateEnabled {
			old.State = stateChanging
		}
		if old.State == "" {
			old = record{State: stateWithdrawn, WithdrawnAt: now.UnixMilli()}
		}
		return old, nil
	})
	if err != nil {
		return err
	}
	db, err := connect()
	if err != nil {
		return err
	}
	current, err := loadPolicy(ctx, db)
	if err != nil {
		return err
	}
	proven := r.State == stateChanging && current.SinceMilli == r.SinceMilli && current.Revision >= r.Revision
	if current.Enabled && !proven {
		if err := withdraw(ctx, db, now); err != nil {
			return err
		}
	}
	if r.State != stateChanging {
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
