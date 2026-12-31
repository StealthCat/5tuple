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
	schemaVersion = 2 // 1 was never released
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
	floor  time.Time // see horizon
	now    func() time.Time
}

// horizon is the end time up to which everything counts as expired. The floor is the latest
// horizon that a policy change or a cleanup has used. It is stored and never moves back, so
// a longer retention cannot bring anything back, neither from the file nor from a replay.
func (s *Store) horizon(now time.Time) time.Time {
	return later(now.Add(-s.policy.Retention), s.floor)
}

// Create opens the history at path for writing, creating it if needed, and applies the policy
// to everything already stored, for all sources. If that fails, the old policy stays.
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
	// write, so it does not keep them either. temp_store avoids other files. synchronous=FULL
	// survives power loss.
	dsn := "file://" + (&url.URL{Path: abs}).EscapedPath() + "?_txlock=immediate" +
		"&_pragma=busy_timeout(5000)&_pragma=journal_mode(TRUNCATE)&_pragma=synchronous(FULL)&_pragma=secure_delete(ON)&_pragma=temp_store(MEMORY)"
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
	if v != 0 && v != schemaVersion || v == 0 && tables > 0 {
		return errors.New("history file: not a supported FlowWatch history")
	}
	if v == 0 {
		// Counts are exact decimals in the order of Fields. SQLite integers stop at 2^63 - 1.
		if _, err := tx.Exec(`
CREATE TABLE policy (id INTEGER PRIMARY KEY CHECK (id = 1), retention_ns INTEGER NOT NULL, max_windows INTEGER NOT NULL,
  floor_ns INTEGER NOT NULL);
CREATE TABLE windows (source TEXT NOT NULL, end_ns INTEGER NOT NULL, start_ns INTEGER NOT NULL, seconds REAL NOT NULL,
  counts TEXT NOT NULL, PRIMARY KEY (source, end_ns)) WITHOUT ROWID;
CREATE INDEX windows_start ON windows (source, start_ns);
CREATE TABLE problems (source TEXT NOT NULL, minute_ns INTEGER NOT NULL, reason TEXT NOT NULL, count INTEGER NOT NULL,
  PRIMARY KEY (source, minute_ns, reason)) WITHOUT ROWID;
PRAGMA user_version = 2;`); err != nil {
			return err
		}
	}
	ctx, now, wanted := context.Background(), s.now(), s.policy
	if v != 0 {
		// Whatever the old policy had expired stays expired.
		if err := s.loadPolicy(ctx, tx, now); err != nil {
			return err
		}
	}
	s.floor = s.horizon(now)
	s.policy = wanted
	s.floor = s.horizon(now)
	if _, err := tx.Exec("INSERT OR REPLACE INTO policy VALUES (1, ?, ?, ?)", int64(wanted.Retention), wanted.MaxWindows, s.floor.UnixNano()); err != nil {
		return err
	}
	if _, err := purge(ctx, tx, s.floor); err != nil {
		return err
	}
	list, err := sources(ctx, tx)
	if err != nil {
		return err
	}
	for _, source := range list {
		n, err := trim(ctx, tx, source, wanted.MaxWindows)
		if err != nil {
			return err
		}
		if err := record(ctx, tx, source, now, Tally{Evicted: n}); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func sources(ctx context.Context, tx *sql.Tx) (list []string, err error) {
	rows, err := tx.QueryContext(ctx, "SELECT DISTINCT source FROM windows")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var source string
		if err := rows.Scan(&source); err != nil {
			return nil, err
		}
		list = append(list, source)
	}
	return list, rows.Err()
}

// purge deletes everything that ended by the horizon, for all sources. It returns the number of windows.
func purge(ctx context.Context, tx *sql.Tx, horizon time.Time) (int64, error) {
	if _, err := tx.ExecContext(ctx, "DELETE FROM problems WHERE minute_ns <= ?", horizon.UnixNano()); err != nil {
		return 0, err
	}
	r, err := tx.ExecContext(ctx, "DELETE FROM windows WHERE end_ns <= ?", horizon.UnixNano())
	if err != nil {
		return 0, err
	}
	return r.RowsAffected()
}

// trim deletes the oldest windows of a source above the limit and returns how many.
func trim(ctx context.Context, tx *sql.Tx, source string, limit int) (int, error) {
	var n int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM windows WHERE source = ?", source).Scan(&n); err != nil {
		return 0, err
	}
	over := max(0, n-limit)
	if over == 0 {
		return 0, nil
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM windows WHERE source = ?1 AND end_ns IN
		(SELECT end_ns FROM windows WHERE source = ?1 ORDER BY end_ns LIMIT ?2)`, source, over)
	return over, err
}

// record adds to the problem counts. Counting per minute bounds the rows and lets the counts
// expire with the shortest retention. A minute expires as a whole, counted from its start.
func record(ctx context.Context, tx *sql.Tx, source string, now time.Time, t Tally) error {
	for reason, n := range t {
		if n == 0 {
			continue
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO problems VALUES (?, ?, ?, ?)
			ON CONFLICT DO UPDATE SET count = count + excluded.count`, source, now.Truncate(time.Minute).UnixNano(), string(reason), n); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) load() error {
	v, err := s.version()
	if err != nil {
		return err
	}
	if v != schemaVersion {
		return errors.New("history file: not a supported FlowWatch history")
	}
	return s.loadPolicy(context.Background(), s.db, s.now())
}

type queryer interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

// loadPolicy runs for every read, because the writer may have shortened the retention since.
func (s *Store) loadPolicy(ctx context.Context, q queryer, now time.Time) error {
	var p Policy
	var floor int64
	if err := q.QueryRowContext(ctx, "SELECT retention_ns, max_windows, floor_ns FROM policy").Scan(&p.Retention, &p.MaxWindows, &floor); err != nil {
		return err
	}
	if err := p.check(); err != nil {
		return fmt.Errorf("history file: %w", err)
	}
	s.policy, s.floor = p, time.Unix(0, floor).UTC()
	if s.floor.After(now) {
		// The clock is wrong now or was wrong then. Guessing could bring expired data back.
		return errors.New("history file: data after the current time has already expired; correct the clock, or delete the file if the clock was ahead before")
	}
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
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, nil, err
	}
	defer tx.Rollback()
	now := s.now() // after any wait for the lock
	if err := s.loadPolicy(ctx, tx, now); err != nil {
		return 0, nil, err
	}
	horizon := s.horizon(now)
	added, tally := 0, Tally{}
	for _, w := range batch {
		switch {
		case !w.End.After(horizon):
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
		n, err := trim(ctx, tx, source, s.policy.MaxWindows)
		if err != nil {
			return 0, nil, err
		}
		if n > 0 {
			tally[Evicted] = n
		}
	}
	for _, t := range []Tally{tally, extra} {
		if err := record(ctx, tx, source, now, t); err != nil {
			return 0, nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, nil, err
	}
	return added, tally, nil
}

// Expire deletes everything past the retention, for all sources.
func (s *Store) Expire(ctx context.Context) (int64, error) { return s.Clean(ctx, 0) }

// Clean deletes everything that expires within the lead, for all sources, and returns the
// number of windows. With a lead, a failed run can be repeated before the retention ends.
// What it deletes counts as expired from then on, so reads agree and a replay cannot restore it.
func (s *Store) Clean(ctx context.Context, lead time.Duration) (int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	now := s.now()
	if err := s.loadPolicy(ctx, tx, now); err != nil {
		return 0, err
	}
	if lead < 0 || lead > s.policy.Retention/2 {
		return 0, errors.New("the lead must be at most half the retention")
	}
	horizon := later(s.floor, now.Add(lead-s.policy.Retention))
	if _, err := tx.ExecContext(ctx, "UPDATE policy SET floor_ns = ?", horizon.UnixNano()); err != nil {
		return 0, err
	}
	n, err := purge(ctx, tx, horizon)
	if err != nil {
		return 0, err
	}
	return n, tx.Commit()
}

// Deadline is when the oldest data in the file must be gone, or zero if the file holds none.
// It looks at what is stored, including rows that reads already hide.
func (s *Store) Deadline(ctx context.Context) (time.Time, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return time.Time{}, err
	}
	defer tx.Rollback()
	if err := s.loadPolicy(ctx, tx, s.now()); err != nil {
		return time.Time{}, err
	}
	var oldest sql.NullInt64
	err = tx.QueryRowContext(ctx, "SELECT min(t) FROM (SELECT min(end_ns) AS t FROM windows UNION ALL SELECT min(minute_ns) FROM problems)").Scan(&oldest)
	if err != nil || !oldest.Valid {
		return time.Time{}, err
	}
	return time.Unix(0, oldest.Int64).UTC().Add(s.policy.Retention), nil
}
