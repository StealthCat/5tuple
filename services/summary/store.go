package summary

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

const (
	// MaxRetention is the ceiling in docs/architecture/privacy.md.
	MaxRetention = 30 * 24 * time.Hour
	minRetention = time.Hour
	// maxSkew is how far ahead of this clock a window may end.
	maxSkew       = 5 * time.Minute
	schemaVersion = 1
)

// Policy bounds the history. Both limits are required, because storing without a limit is never allowed.
type Policy struct {
	Retention  time.Duration // counted from the end of each window
	MaxWindows int           // per source
}

func (p Policy) check() error {
	if p.Retention < minRetention || p.Retention > MaxRetention {
		return errors.New("retention must be between 1h and 720h (30 days)")
	}
	if p.MaxWindows < 1 || p.MaxWindows > 5_000_000 {
		return errors.New("the window limit must be between 1 and 5000000")
	}
	return nil
}

var sourceID = regexp.MustCompile(`^[0-9a-f]{32}$`)

// CheckSource accepts an opaque alias of 32 lowercase hex digits, so that a name or address cannot be used.
func CheckSource(id string) error {
	if !sourceID.MatchString(id) {
		return errors.New("source must be 32 lowercase hex digits")
	}
	return nil
}

// Store is the history file. It is safe for concurrent use, and by several processes.
type Store struct {
	db     *sql.DB
	policy Policy
	now    func() time.Time
}

// Create opens the history at path for writing, creating it if needed, and applies the policy.
func Create(path string, p Policy) (*Store, error) { return create(path, p, time.Now) }

func create(path string, p Policy, now func() time.Time) (*Store, error) {
	if err := p.check(); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, plain(err)
	}
	f.Close()
	s, err := open(path, now)
	if err != nil {
		return nil, err
	}
	s.policy = p
	if err := s.migrate(); err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

// Open opens an existing history with the policy it was last created with.
func Open(path string) (*Store, error) { return openAt(path, time.Now) }

func openAt(path string, now func() time.Time) (*Store, error) {
	if _, err := os.Stat(path); err != nil {
		return nil, plain(err)
	}
	s, err := open(path, now)
	if err != nil {
		return nil, err
	}
	if err := s.load(); err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

// plain drops the path, which can hold a user or site name.
func plain(err error) error {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return fmt.Errorf("history file: %w", pe.Err)
	}
	return err
}

func open(path string, now func() time.Time) (*Store, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, plain(err)
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("history file: not a regular file")
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		return nil, errors.New("history file: only its owner may have access (chmod 600)")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	abs = filepath.ToSlash(abs)
	if !strings.HasPrefix(abs, "/") {
		abs = "/" + abs
	}
	// secure_delete overwrites expired rows. The rollback journal is emptied after each
	// write, so it does not keep them either. synchronous=FULL survives power loss.
	dsn := "file://" + (&url.URL{Path: abs}).EscapedPath() + "?_txlock=immediate" +
		"&_pragma=busy_timeout(5000)&_pragma=journal_mode(TRUNCATE)&_pragma=synchronous(FULL)&_pragma=secure_delete(ON)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	return &Store{db: db, now: now}, nil
}

func (s *Store) Close() error { return s.db.Close() }

func (s *Store) version() (v int, err error) {
	err = s.db.QueryRow("PRAGMA user_version").Scan(&v)
	return v, err
}

func (s *Store) migrate() error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var v, tables int
	if err := tx.QueryRow("PRAGMA user_version").Scan(&v); err != nil {
		return err
	}
	if err := tx.QueryRow("SELECT count(*) FROM sqlite_schema").Scan(&tables); err != nil {
		return err
	}
	if v > schemaVersion || v == 0 && tables > 0 {
		return errors.New("history file: not a supported FlowWatch history")
	}
	if v == 0 {
		// Counts are exact decimals in the order of Fields. SQLite integers stop at 2^63 - 1.
		if _, err := tx.Exec(`
CREATE TABLE policy (id INTEGER PRIMARY KEY CHECK (id = 1), retention_ns INTEGER NOT NULL, max_windows INTEGER NOT NULL);
CREATE TABLE windows (source TEXT NOT NULL, end_ns INTEGER NOT NULL, start_ns INTEGER NOT NULL, seconds REAL NOT NULL,
  counts TEXT NOT NULL, PRIMARY KEY (source, end_ns)) WITHOUT ROWID;
CREATE INDEX windows_start ON windows (source, start_ns);
CREATE TABLE problems (source TEXT NOT NULL, day_ns INTEGER NOT NULL, reason TEXT NOT NULL, count INTEGER NOT NULL,
  PRIMARY KEY (source, day_ns, reason)) WITHOUT ROWID;
PRAGMA user_version = 1;`); err != nil {
			return err
		}
	}
	if _, err := tx.Exec("INSERT INTO policy VALUES (1, ?, ?) ON CONFLICT (id) DO UPDATE SET retention_ns = excluded.retention_ns, max_windows = excluded.max_windows",
		int64(s.policy.Retention), s.policy.MaxWindows); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) load() error {
	v, err := s.version()
	if err != nil {
		return err
	}
	if v != schemaVersion {
		return errors.New("history file: not a supported FlowWatch history")
	}
	return s.loadPolicy(context.Background(), s.db)
}

type queryer interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

// loadPolicy runs for every read, because the writer may have shortened the retention since.
func (s *Store) loadPolicy(ctx context.Context, q queryer) error {
	var p Policy
	if err := q.QueryRowContext(ctx, "SELECT retention_ns, max_windows FROM policy").Scan(&p.Retention, &p.MaxWindows); err != nil {
		return err
	}
	if err := p.check(); err != nil {
		return fmt.Errorf("history file: %w", err)
	}
	s.policy = p
	return nil
}

func (c Counts) text() string {
	var b strings.Builder
	for i, n := range c {
		if i > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(strconv.FormatUint(n, 10))
	}
	return b.String()
}

func parseCounts(s string) (c Counts, err error) {
	parts := strings.Split(s, " ")
	if len(parts) != len(c) {
		return c, errors.New("history file: damaged row")
	}
	for i, p := range parts {
		if c[i], err = strconv.ParseUint(p, 10, 64); err != nil {
			return c, errors.New("history file: damaged row")
		}
	}
	return c, nil
}

// Tally counts what happened to the lines of a batch, by reason.
type Tally map[Reason]int

// Add stores a batch in one transaction: either all of it is saved or none. It returns how
// many windows are new and why others are not. extra holds problems found before storing.
// The same window can be added any number of times and is kept once.
func (s *Store) Add(ctx context.Context, source string, batch []Window, extra Tally) (int, Tally, error) {
	if err := CheckSource(source); err != nil {
		return 0, nil, err
	}
	now := s.now()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, nil, err
	}
	defer tx.Rollback()
	if err := s.loadPolicy(ctx, tx); err != nil {
		return 0, nil, err
	}
	added, tally := 0, Tally{}
	for _, w := range batch {
		switch {
		case !w.End.After(now.Add(-s.policy.Retention)):
			tally[Expired]++
			continue
		case w.End.After(now.Add(maxSkew)):
			tally[Future]++
			continue
		}
		end, start, counts := w.End.UnixNano(), w.Start().UnixNano(), w.Counts.text()
		r, err := tx.ExecContext(ctx, "INSERT INTO windows VALUES (?, ?, ?, ?, ?) ON CONFLICT DO NOTHING", source, end, start, w.Seconds, counts)
		if err != nil {
			return 0, nil, err
		}
		if n, _ := r.RowsAffected(); n == 1 {
			added++
			if w.Inconsistent() {
				tally[Contradictory]++
			}
			continue
		}
		var seconds float64
		var old string
		if err := tx.QueryRowContext(ctx, "SELECT seconds, counts FROM windows WHERE source = ? AND end_ns = ?", source, end).Scan(&seconds, &old); err != nil {
			return 0, nil, err
		}
		if seconds == w.Seconds && old == counts {
			tally[Duplicate]++
		} else {
			tally[Conflict]++ // the first one stays
		}
	}
	if added > 0 {
		var n int
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM windows WHERE source = ?", source).Scan(&n); err != nil {
			return 0, nil, err
		}
		if over := n - s.policy.MaxWindows; over > 0 {
			if _, err := tx.ExecContext(ctx, `DELETE FROM windows WHERE source = ?1 AND end_ns IN
				(SELECT end_ns FROM windows WHERE source = ?1 ORDER BY end_ns LIMIT ?2)`, source, over); err != nil {
				return 0, nil, err
			}
			tally[Evicted] += over
		}
	}
	day := now.UTC().Truncate(24 * time.Hour).UnixNano()
	for _, t := range []Tally{tally, extra} {
		for reason, n := range t {
			if n == 0 {
				continue
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO problems VALUES (?, ?, ?, ?)
				ON CONFLICT DO UPDATE SET count = count + excluded.count`, source, day, string(reason), n); err != nil {
				return 0, nil, err
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, nil, err
	}
	return added, tally, nil
}

// Expire deletes everything past the retention, for all sources.
func (s *Store) Expire(ctx context.Context) (int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if err := s.loadPolicy(ctx, tx); err != nil {
		return 0, err
	}
	horizon := s.now().Add(-s.policy.Retention).UnixNano()
	r, err := tx.ExecContext(ctx, "DELETE FROM windows WHERE end_ns <= ?", horizon)
	if err != nil {
		return 0, err
	}
	n, err := r.RowsAffected()
	if err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM problems WHERE day_ns <= ?", horizon); err != nil {
		return 0, err
	}
	return n, tx.Commit()
}
