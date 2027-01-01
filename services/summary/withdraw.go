package summary

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"path/filepath"
	"strings"
	"time"
)

// Withdraw marks everything in an existing history that ended at or before until as expired,
// for all sources, and deletes it in the same transaction. It returns the mark that now applies
// and the number of windows deleted, after reading both results back. Otherwise it returns an
// error. Discard the copy then: an interrupted commit may or may not have taken effect.
//
// It is for a history restored from an older copy, before anything else uses it. It cannot tell
// whether path is such a copy. The mark only moves forward, so an earlier until changes
// nothing, but the copy is still checked up to its own mark. The retention stays as it is.
func Withdraw(ctx context.Context, path string, until time.Time) (time.Time, int64, error) {
	s, err := openExisting(path, time.Now)
	if err != nil {
		return time.Time{}, 0, err
	}
	defer s.Close()
	return s.withdraw(ctx, until)
}

// openExisting prepares the same connection as open, but SQLite can never create the file, not
// even if it disappears before the first query. That first query is what reads the file.
func openExisting(path string, now func() time.Time) (*Store, error) {
	s, err := open(path, now) // checks the file; connects only when used
	if err != nil {
		return nil, err
	}
	s.Close()
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	abs = filepath.ToSlash(abs)
	if !strings.HasPrefix(abs, "/") {
		abs = "/" + abs
	}
	s.db, err = sql.Open("sqlite", "file://"+(&url.URL{Path: abs}).EscapedPath()+"?mode=rw&_txlock=immediate"+
		"&_pragma=busy_timeout(5000)&_pragma=journal_mode(TRUNCATE)&_pragma=synchronous(FULL)&_pragma=secure_delete(ON)&_pragma=temp_store(MEMORY)")
	if err != nil {
		return nil, err
	}
	s.db.SetMaxOpenConns(1)
	return s, nil
}

// withdraw needs a store of its own: after a failed commit only closing it ends the transaction.
func (s *Store) withdraw(ctx context.Context, until time.Time) (mark time.Time, deleted int64, err error) {
	if until.After(s.now()) { // before the file is read
		return mark, 0, errors.New("the time must not be in the future")
	}
	if err := s.load(); err != nil {
		return mark, 0, err
	}
	tx, err := s.db.BeginTx(ctx, nil) // waits up to five seconds for another writer
	if err != nil {
		return mark, 0, err
	}
	defer tx.Rollback()
	if err := s.loadPolicy(ctx, tx, s.now()); err != nil {
		return mark, 0, err
	}
	if !until.After(s.floor) {
		if err := s.verify(ctx, tx, s.floor); err != nil {
			return mark, 0, err
		}
		return s.floor, 0, nil
	}
	if _, err := tx.ExecContext(ctx, "UPDATE policy SET floor_ns = ?", until.UnixNano()); err != nil {
		return mark, 0, err
	}
	if deleted, err = purge(ctx, tx, until); err != nil {
		return mark, 0, err
	}
	if err := s.verify(ctx, tx, until); err != nil {
		return mark, 0, err
	}
	if err := tx.Commit(); err != nil {
		return mark, 0, err
	}
	return until.UTC(), deleted, nil
}

// verify reads back what the transaction would leave. A statement that succeeds may still have
// done nothing, and a copy may contradict its own mark.
func (s *Store) verify(ctx context.Context, tx *sql.Tx, mark time.Time) error {
	policy := s.policy
	if err := s.loadPolicy(ctx, tx, s.now()); err != nil {
		return err
	}
	if s.floor.UnixNano() != mark.UnixNano() || s.policy != policy {
		return errors.New("history file: the change did not take effect")
	}
	var left bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM windows WHERE end_ns <= ?1)
		OR EXISTS (SELECT 1 FROM problems WHERE minute_ns <= ?1)`, mark.UnixNano()).Scan(&left); err != nil {
		return err
	}
	if left {
		return errors.New("history file: it still holds data that has expired")
	}
	return nil
}
