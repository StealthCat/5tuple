package main

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// The record says whether detail may be used. It is kept outside the database, so that a
// withdrawal holds while the database is away, after every restart, and if an old copy of
// the database returns. Nothing may be read or written without a record that says
// "enabled" and names the revision of the database's policy. The live folder holds the
// same bytes, and only the grant service compares the two. The format is described in
// storage/clickhouse/README.md.
type record struct {
	Version     int    `json:"version"`
	State       string `json:"state"`
	Revision    uint64 `json:"revision"`         // of the policy, if prepared or enabled
	SinceMilli  int64  `json:"enabled_since_ms"` // of the same policy
	WithdrawnAt int64  `json:"withdrawn_at_ms"`  // when the withdrawal was asked for
	Token       string `json:"token"`            // new with every change, but a grant keeps that of its preparation
	// Generation is the grant that this prepares or has withdrawn. For an enabled record it
	// is the hash of the record itself, so it is not repeated here.
	Generation string `json:"generation,omitempty"`
}

const (
	stateEnabled   = "enabled"
	statePrepared  = "prepared"  // an opt-in has begun and permits nothing yet
	stateChanging  = "changing"  // from an older version. It does not prove that nothing was allowed
	stateWithdrawn = "withdrawn" // the database has not confirmed the deletion
	stateOff       = "off"       // it has
)

const (
	recordEnv  = "FLOWWATCH_DETAIL_RECORD"
	recordName = "detail.json"
	// withdrawalLimit is how long deletion may take after a withdrawal.
	withdrawalLimit = 24 * time.Hour
)

// lockLimit is how long a command waits for another one. disable must not wait for long,
// because without the lock it can still leave a marker.
const lockLimit = time.Second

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
		first := marked[0]
		first.Generation = d.agreed(marked)
		return first, nil
	}
	return d.file(recordName)
}

// agreed is the generation that all markers and the file beside them name, if they agree.
// A marker that was made from a record still holds it. Without any, nothing is guessed.
func (d records) agreed(marked []record) string {
	found := ""
	for i, name := range append([]string{recordName}, tokens(marked)...) {
		r, err := d.file(name)
		info, statErr := os.Lstat(filepath.Join(string(d), name))
		switch {
		case errors.Is(statErr, os.ErrNotExist) && i == 0, statErr == nil && info.Size() == 0 && i > 0:
			continue // no record beside the marker, or one that was made from nothing
		case err != nil || r.generation() == "" || found != "" && found != r.generation():
			return ""
		}
		found = r.generation()
	}
	return found
}

func tokens(marked []record) (names []string) {
	for _, m := range marked {
		names = append(names, m.Token)
	}
	return names
}

// generation names the grant that a withdrawal has to ask about, or is empty.
func (r record) generation() string {
	if r.State == stateEnabled {
		return hashOf(r.line())
	}
	return r.Generation
}

// grant is what a preparation becomes.
func (r record) grant() record {
	r.State, r.Generation = stateEnabled, ""
	return r
}

// file reads one file of the directory, which must be a whole, valid record.
func (d records) file(name string) (record, error) {
	path := filepath.Join(string(d), name)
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

// empty says that nothing but the admission lock is there.
func (d records) empty() bool {
	files, err := os.ReadDir(string(d))
	if err != nil {
		return false
	}
	for _, f := range files {
		if f.Name() != admission {
			return false
		}
	}
	return true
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
		} else if strings.HasPrefix(f.Name(), "withdrawn-") {
			return nil, errors.New("the detail record has a marker without a valid time")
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
	bound := r.Revision != 0 && r.Revision <= maxRevision && r.SinceMilli > 0
	empty := r.Revision == 0 && r.SinceMilli == 0
	if r.Version == 1 && r.Token != "" {
		switch r.State {
		case stateEnabled:
			if bound && r.WithdrawnAt == 0 && r.Generation == "" {
				return nil
			}
		case statePrepared:
			if bound && r.WithdrawnAt == 0 && r.Generation == r.grant().generation() {
				return nil
			}
		case stateChanging:
			if (bound || empty) && r.WithdrawnAt == 0 && r.Generation == "" {
				return nil
			}
		case stateWithdrawn, stateOff:
			if empty && r.WithdrawnAt > 0 && (r.Generation == "" || r.State == stateWithdrawn && isHash(r.Generation)) {
				return nil
			}
		}
	}
	return errors.New("the detail record contradicts itself")
}

// change replaces the record, if decide agrees. decide gets the zero record if there is
// no valid one, and a new token for the next. Changes happen one at a time, and a reader
// sees the old or the new record.
func (d records) change(decide func(old record, token string) (record, error)) (record, error) {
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
	r, err := decide(old, rand.Text())
	if err != nil {
		return record{}, err
	}
	return r, d.publish(r)
}

// publish writes the record. Call it with the lock.
func (d records) publish(r record) error {
	if err := r.check(); err != nil {
		return err
	}
	if err := d.replace(r.line()); err != nil {
		return err
	}
	// A marker may have come while this was under way: whoever made it could not get the
	// lock. So one is removed only if this record says the same or more. Any other stays,
	// and counts more than this record.
	marked, err := d.markers()
	if err != nil {
		return err
	}
	for _, m := range marked {
		if r.State != stateWithdrawn || m.WithdrawnAt < r.WithdrawnAt {
			return errChangedMeanwhile
		}
		if err := os.Remove(filepath.Join(string(d), m.Token)); err != nil {
			return err
		}
	}
	if len(marked) > 0 {
		return d.sync()
	}
	return nil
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
	if err == nil && (!p.Enabled || p.tied || p.Revision != r.Revision || p.SinceMilli != r.SinceMilli) {
		return fmt.Errorf("%w: the database has another policy than the detail record", errDisabled)
	}
	return err
}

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
