package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/StealthCat/FlowWatch/storage/clickhouse"
)

// These tests restore totals into a fresh database without bringing back anything that was
// withdrawn after the backup. The procedure lives here only to be tested: there is no recovery
// command yet. Events, policies, gateways and the record of migrations are never in the archive.

// change is one line of the record of policy and gateway changes. An operator keeps the record
// outside the database and its backups.
type change struct {
	Version  int     `json:"v"`
	Source   string  `json:"source"`
	Seq      uint64  `json:"seq"` // 1, 2, 3 and so on
	AtMilli  int64   `json:"at"`
	Action   string  `json:"action"` // "policy" or "gateway"
	Policy   *policy `json:"policy,omitempty"`
	Gateway  string  `json:"gateway,omitempty"`
	Verified bool    `json:"verified,omitempty"`
}

// checkpoint says where the record must end. One copy comes with the record. Another, the
// current one, comes from a place that nothing restored or rolled back can replace.
type checkpoint struct {
	Source string
	Backup string // the archive that this recovery is for
	Seq    uint64
	SHA256 string
}

// manifest describes one archive.
type manifest struct {
	Source        string
	Backup        string
	Seq           uint64 // the last change before the backup began
	StartedMilli  int64
	SHA256        string
	Schema        map[string]string
	Hourly, Daily string // row counts and digests
}

// omissions says what a successful recovery leaves out. Nothing between IncompleteFrom and
// AcceptFrom can be recovered.
type omissions struct {
	IncompleteFrom time.Time // the hour of the backup: this and later hours are left out
	OmittedDay     time.Time // the day of the backup: this and later days have no daily total
	LateFrom       time.Time // totals of hours since then may lack flows that arrived after the backup
	AcceptFrom     time.Time // the next UTC day: nothing observed earlier may be stored
}

// omissionsOf uses the longest time that the writer ever accepts a late flow, not the limit at
// the backup or now. This is conservative: changes of the limit cannot make the gap look smaller.
func omissionsOf(started, now time.Time) omissions {
	const longestRaw = 24 * time.Hour
	return omissions{
		IncompleteFrom: started.UTC().Truncate(time.Hour),
		OmittedDay:     started.UTC().Truncate(day),
		LateFrom:       started.UTC().Add(-longestRaw).Truncate(time.Hour),
		AcceptFrom:     now.UTC().Truncate(day).Add(day),
	}
}

const archivedTables = "TABLE flowwatch.hourly, TABLE flowwatch.daily"

var errWithdrawn = errors.New("storage was turned off after the backup, so its totals must not come back")

func digestOf(database, table string) string {
	return "SELECT toString((count(), sum(cityHash64(* EXCEPT expires_at, toUnixTimestamp(expires_at))))) FROM " + database + "." + table
}

func schemaOf(db *client) (map[string]string, error) {
	type object struct {
		Name string `json:"name"`
		SQL  string `json:"sql"`
	}
	objects, err := query[object](context.Background(), db, "SELECT name, create_table_query AS sql FROM system.tables WHERE database = 'flowwatch'", nil)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, o := range objects {
		out[o.Name] = sum([]byte(o.SQL))
	}
	grants, err := ask(db, `SELECT user_name, role_name, access_type, table FROM system.grants
		WHERE startsWith(ifNull(role_name, user_name), 'flowwatch') ORDER BY ALL FORMAT JSONEachRow`, nil)
	out["permissions"] = sum([]byte(grants))
	return out, err
}

// schemaProblems names every object that is missing, different or not expected.
func schemaProblems(got, want map[string]string) []string {
	var out []string
	for name, digest := range want {
		if other, ok := got[name]; !ok {
			out = append(out, name+" is missing")
		} else if other != digest {
			out = append(out, name+" differs")
		}
	}
	for name := range got {
		if _, ok := want[name]; !ok {
			out = append(out, name+" is not expected")
		}
	}
	slices.Sort(out)
	return out
}

func sum(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }

func ask(db *client, sql string, p params) (string, error) {
	out, err := db.do(context.Background(), sql, p, nil)
	return strings.TrimSpace(string(out)), err
}

var errOld = errors.New("the record's checkpoint is not the current one")

// readChanges returns the whole record, or an error if it is not exactly the one that the
// current checkpoint and the archive belong to.
func readChanges(record []byte, c, current checkpoint, m manifest) ([]change, error) {
	if current.Seq == 0 || current.SHA256 == "" {
		return nil, errors.New("there is no evidence that the record is current")
	}
	if c != current {
		return nil, errOld
	}
	if c.Source == "" || c.Source != m.Source || c.Backup != m.Backup {
		return nil, errors.New("the checkpoint belongs to another database or backup")
	}
	if c.Seq < m.Seq || m.Seq == 0 {
		return nil, errors.New("the checkpoint is older than the backup")
	}
	if sum(record) != c.SHA256 {
		return nil, errors.New("the record is not the one of the checkpoint")
	}
	var out []change
	var last policy
	decoder := json.NewDecoder(bytes.NewReader(record))
	decoder.DisallowUnknownFields()
	for decoder.More() {
		var e change
		if err := decoder.Decode(&e); err != nil {
			return nil, errors.New("the record cannot be read")
		}
		if e.Version != 1 || e.Source != c.Source || e.Seq != uint64(len(out)+1) || len(out) > 0 && e.AtMilli < out[len(out)-1].AtMilli {
			return nil, errors.New("the record has a gap or is out of order")
		}
		if (e.Action != "policy" || e.Policy == nil || e.Gateway != "") && (e.Action != "gateway" || len(strings.Trim(e.Gateway, "0123456789abcdef")) != 0 || len(e.Gateway) != 32 || e.Policy != nil) {
			return nil, errors.New("the record has an unknown change")
		}
		if p := e.Policy; p != nil {
			// The policy's own time sets the deadlines, so it must be the time of the change.
			if p.Changed != e.AtMilli || p.SinceMilli > p.Changed || p.Revision <= last.Revision || p.Enabled && p.check() != nil {
				return nil, errors.New("the record has a policy that contradicts it")
			}
			last = *p
		}
		out = append(out, e)
	}
	// More also stops at a stray closing bracket.
	if _, err := decoder.Token(); err != io.EOF {
		return nil, errors.New("the record has something after its last change")
	}
	if uint64(len(out)) != c.Seq {
		return nil, errors.New("the record does not end at the checkpoint")
	}
	return out, nil
}

// allowed replays the record. It returns the policies since storage was last off, and the
// gateways that were verified at the backup and ever since.
func allowed(changes []change, backup uint64) (policy, []string, error) {
	var p policy
	gateways := map[string]bool{}
	for _, e := range changes {
		switch {
		case e.Action == "policy" && e.Policy.Enabled:
			p.history = append(p.history, *e.Policy)
		case e.Action == "policy":
			p.history = nil
			if e.Seq > backup {
				return policy{}, nil, errWithdrawn
			}
		case e.Seq <= backup:
			gateways[e.Gateway] = e.Verified
		case !e.Verified: // verifying it again later does not bring its old totals back
			gateways[e.Gateway] = false
		}
		if e.Seq == backup && len(p.history) == 0 {
			return policy{}, nil, errWithdrawn
		}
	}
	latest := p.history[len(p.history)-1]
	latest.history = p.history
	var ids []string
	for id, ok := range gateways {
		if ok {
			ids = append(ids, "'"+uuid(id)+"'")
		}
	}
	slices.Sort(ids)
	return latest, ids, latest.check()
}

type recovery struct {
	db         *client
	archive    string // path on this host
	name       string // the same archive in the database's backup folder
	manifest   manifest
	record     []byte
	checkpoint checkpoint // that came with the record
	current    checkpoint // from elsewhere
	now        time.Time

	report   omissions
	changes  []change
	policy   policy
	gateways []string
}

type step struct {
	name string
	run  func() error
}

// days returns the days that the record still allows, by the rule of policy.deadline.
func (r *recovery) days(t tier) []time.Time {
	var out []time.Time
	for d, first := r.now.Truncate(day), r.now.Add(-33*day); d.After(first); d = d.Add(-day) {
		if r.now.Before(r.policy.deadline(t, d).Add(-sealMargin)) {
			out = append(out, d)
		}
	}
	return out
}

// attempted marks a database that a recovery has been tried on, even if that stopped at once.
// Every attempt needs a fresh one.
const attempted = "recovery_attempted"

// reconcile prepares a freshly migrated, offline database. It never opens access and writes
// no policy or gateway: without them the views show nothing.
func (r *recovery) reconcile() []step {
	ctx := context.Background()
	exec := func(statements ...string) error {
		for _, sql := range statements {
			if err := r.db.exec(ctx, sql, nil); err != nil {
				return err
			}
		}
		return nil
	}
	same := func(sql, want string) error {
		got, err := ask(r.db, sql, nil)
		if err == nil && got != want {
			err = errors.New("the rows differ from the backup")
		}
		return err
	}
	filter := func(t tier) string {
		var days []string
		for _, d := range r.days(t) {
			days = append(days, fmt.Sprint(d.Unix()))
		}
		// The hour of the backup is incomplete, and so is its day. Nothing in the tables
		// could say so, so neither comes back.
		complete := fmt.Sprintf("hour < toDateTime(%d, 'UTC')", r.report.IncompleteFrom.Unix())
		if t == daily {
			complete = fmt.Sprintf("day < toDateTime(%d, 'UTC')", r.report.OmittedDay.Unix())
		}
		return fmt.Sprintf(" WHERE has([%s]::Array(UUID), exporter_id) AND has([%s]::Array(UInt32), toUnixTimestamp(day)) AND %s",
			strings.Join(r.gateways, ","), strings.Join(days, ","), complete)
	}
	return []step{
		{"mark the attempt", func() error { return exec("CREATE DATABASE " + attempted) }}, // fails if it exists
		{"read the record", func() (err error) {
			if r.changes, err = readChanges(r.record, r.checkpoint, r.current, r.manifest); err != nil {
				return err
			}
			// Otherwise the first accepted day, see omissions, could be one of the restored days.
			if at := r.now.UnixMilli(); at < r.manifest.StartedMilli || at < r.changes[len(r.changes)-1].AtMilli {
				return errors.New("this host's clock is behind the backup or the record")
			}
			if r.policy, r.gateways, err = allowed(r.changes, r.manifest.Seq); err != nil {
				return err
			}
			r.report = omissionsOf(time.UnixMilli(r.manifest.StartedMilli), r.now)
			return nil
		}},
		{"check the archive", func() error {
			b, err := os.ReadFile(r.archive)
			if err == nil && sum(b) != r.manifest.SHA256 {
				err = errors.New("the archive is not the one of the manifest")
			}
			return err
		}},
		{"check that the database is complete and empty", func() error {
			// Even if migrate reported success.
			schema, err := schemaOf(r.db)
			if err != nil {
				return err
			}
			if problems := schemaProblems(schema, r.manifest.Schema); len(problems) > 0 {
				return errors.New(strings.Join(problems, ", "))
			}
			rows, err := ask(r.db, `SELECT sum(rows) FROM system.parts WHERE active AND database = 'flowwatch' AND table != 'migrations'`, nil)
			if err == nil && rows != "0" {
				err = errors.New("the database is not empty")
			}
			return err
		}},
		{"restore beside the real tables", func() error {
			return exec("CREATE DATABASE restored", "RESTORE TABLE flowwatch.hourly AS restored.hourly, TABLE flowwatch.daily AS restored.daily FROM File('"+r.name+"')")
		}},
		{"check what was restored", func() error {
			for table, want := range map[string]string{"hourly": r.manifest.Hourly, "daily": r.manifest.Daily} {
				if ok, err := ask(r.db, "CHECK TABLE restored."+table+" SETTINGS check_query_single_value_result = 1", nil); err != nil || ok != "1" {
					return errors.Join(err, errors.New("CHECK TABLE found damage"))
				}
				// An intact archive can still be the wrong one. This also reads every column.
				if err := same(digestOf("restored", table), want); err != nil {
					return err
				}
			}
			return nil
		}},
		{"copy what may come back", func() error {
			return exec("INSERT INTO flowwatch.hourly SELECT * FROM restored.hourly"+filter(hourly),
				"INSERT INTO flowwatch.daily SELECT * FROM restored.daily"+filter(daily))
		}},
		{"check the copy", func() error {
			for table, t := range map[string]tier{"hourly": hourly, "daily": daily} {
				want, err := ask(r.db, digestOf("restored", table)+filter(t), nil)
				if err != nil {
					return err
				}
				if err := same(digestOf("flowwatch", table), want); err != nil {
					return err
				}
			}
			return nil
		}},
		{"delete the rest", func() error { return exec("DROP DATABASE restored SYNC") }},
	}
}

func (r *recovery) run() error {
	for _, s := range r.reconcile() {
		if err := s.run(); err != nil {
			return fmt.Errorf("%s: %w", s.name, err)
		}
	}
	return nil
}

// open stands for whatever later opens access. It is no part of reconcile, and the tests use it
// only on a disposable database, to see what readers would get. Gateways come first and the
// policies, in one insert, last: until then nothing is readable.
//
// Nothing observed before the next UTC day is accepted. Maintenance recalculates an hour and its
// day from what is stored, so an earlier event could replace a restored total or bring back an
// incomplete day. This also refuses a replay of events that had expired.
func (r *recovery) open(ctx context.Context) error {
	for _, e := range r.changes {
		if e.Action == "gateway" {
			if err := setGateway(ctx, r.db, e.Gateway, e.Verified, time.UnixMilli(e.AtMilli)); err != nil {
				return err
			}
		}
	}
	last := r.policy
	last.Changed, last.SinceMilli, last.Revision = r.now.UnixMilli(), r.report.AcceptFrom.UnixMilli(), last.Revision+1
	var rows []string
	for _, p := range append(slices.Clone(r.policy.history), last) {
		rows = append(rows, fmt.Sprintf("(%d, %t, fromUnixTimestamp64Milli(%d, 'UTC'), fromUnixTimestamp64Milli(%d, 'UTC'), %d, %d, %d)",
			p.Revision, p.Enabled, p.SinceMilli, p.Changed, p.RawHours, p.HourlyDays, p.DailyDays))
	}
	return r.db.exec(ctx, "INSERT INTO flowwatch.policy VALUES "+strings.Join(rows, ", "), nil)
}

// operator makes changes in the database and keeps the record of them.
type operator struct {
	*server
	source string
	record []byte
	seq    uint64
	now    func() time.Time
}

func (o *operator) add(e change) {
	o.t.Helper()
	o.seq++
	e.Version, e.Source, e.Seq = 1, o.source, o.seq
	b, err := json.Marshal(e)
	if err != nil {
		o.t.Fatal(err)
	}
	o.record = append(append(o.record, b...), '\n')
}

func (o *operator) setPolicy(change_ func(*client) error) {
	o.t.Helper()
	db := o.client("test_policy")
	if err := change_(db); err != nil {
		o.t.Fatal(err)
	}
	p, err := loadPolicy(context.Background(), db)
	if err != nil {
		o.t.Fatal(err)
	}
	o.add(change{AtMilli: p.Changed, Action: "policy", Policy: &p})
}

func (o *operator) keepFor(p policy) {
	o.t.Helper()
	o.setPolicy(func(db *client) error { return enable(context.Background(), db, p, o.now()) })
}

func (o *operator) turnOff() {
	o.t.Helper()
	o.setPolicy(func(db *client) error { return disable(context.Background(), db, o.now()) })
}

func (o *operator) verify(id string, verified bool) {
	o.t.Helper()
	o.gateway(id, verified)
	o.add(change{AtMilli: o.now().UnixMilli(), Action: "gateway", Gateway: id, Verified: verified})
}

func (o *operator) checkpoint() checkpoint {
	return checkpoint{o.source, "backup-1", o.seq, sum(o.record)}
}

// seedTotals adds made-up totals for two gateways: of whole days, all before the day of the given
// time. Pass the earliest event of the test. A day with both would have totals that match no events.
func (s *server) seedTotals(days int, before time.Time) {
	s.t.Helper()
	s.exec(fmt.Sprintf(`INSERT INTO flowwatch.hourly SELECT toDateTime(%d, 'UTC') - toIntervalDay(number + 1) AS d, d + toIntervalHour(h), id, 'ingress', 'absent',
		10, 10, 10, toUInt128(9007199254740993) + number, 30, 1, d + toIntervalDay(30)
		FROM numbers(%d) ARRAY JOIN range(24) AS h ARRAY JOIN [toUUID('%s'), toUUID('%s')] AS id`, before.UTC().Truncate(day).Unix(), days, uuid(gatewayID), uuid(otherID)))
	s.exec(`INSERT INTO flowwatch.daily SELECT day, exporter_id, direction, sampling, sum(flows), sum(flows_with_bytes), sum(flows_with_packets), sum(bytes), sum(packets), 1, day + toIntervalDay(31)
		FROM flowwatch.hourly WHERE version = 1 GROUP BY day, exporter_id, direction, sampling`)
}

// createUsers adds one user per role, without any gateway.
func (s *server) createUsers() {
	s.t.Helper()
	for _, role := range roles {
		s.exec("CREATE USER OR REPLACE test_" + role + " IDENTIFIED BY 'TEST-ONLY'")
		s.exec("GRANT flowwatch_" + role + " TO test_" + role)
	}
}

func (s *server) migrateAll() {
	s.t.Helper()
	migrations, err := readMigrations(clickhouse.Migrations)
	if err != nil {
		s.t.Fatal(err)
	}
	if _, err := migrate(context.Background(), s.admin, migrations); err != nil {
		s.t.Fatal(err)
	}
}

// putArchive places an archive in the server's backup folder.
func (s *server) putArchive(name string, archive []byte) (path string) {
	s.t.Helper()
	path = filepath.Join(s.t.TempDir(), name)
	if err := os.WriteFile(path, archive, 0o644); err != nil {
		s.t.Fatal(err)
	}
	docker(s.t, "exec", s.container, "mkdir", "-p", "/var/lib/clickhouse/backups")
	docker(s.t, "cp", path, s.container+":/var/lib/clickhouse/backups/"+name)
	docker(s.t, "exec", s.container, "chown", "-R", "clickhouse:clickhouse", "/var/lib/clickhouse/backups")
	return path
}

// closed fails the test if any reader can see anything.
func (s *server) closed() {
	s.t.Helper()
	for view, user := range map[string]string{"live_hourly": "read_totals", "live_daily": "read_totals",
		"live_flows": "read_flows", "live_unverified_hourly": "read_flows", "live_conflicts": "read_flows"} {
		s.expect("test_"+user, "SELECT count() FROM flowwatch."+view, "0")
	}
}

func totalsOf(id string) string {
	return fmt.Sprintf(`SELECT (SELECT (uniqExact(hour), sum(flows), sum(bytes)) FROM flowwatch.live_hourly WHERE exporter_id = '%[1]s'),
		(SELECT (uniqExact(day), sum(flows), sum(bytes)) FROM flowwatch.live_daily WHERE exporter_id = '%[1]s')`, uuid(id))
}

// restoreTimes are the times of day at which the tests back up and recover, whenever they run.
var restoreTimes = []struct {
	name   string
	backup time.Duration // from a midnight UTC
	pause  time.Duration // until the recovery
}{
	{"first hour", 30 * time.Minute, 0}, // the hour before belongs to the day before
	{"midnight", -time.Minute, time.Minute},
	{"midday", 12 * time.Hour, 0},
}

// testMidnight is ahead of the database's own clock, by which nothing in these tests may expire.
func testMidnight() time.Time { return time.Now().UTC().Truncate(day).Add(2 * day) }

func TestRestore(t *testing.T) {
	for _, c := range restoreTimes {
		t.Run(c.name, func(t *testing.T) { testRestore(t, testMidnight().Add(c.backup), c.pause) })
	}
	t.Run("seeds", testSeeds)
}

// testSeeds shows that the made-up totals agree with the events at each of these times, that a
// wrong total is still found, and what happens if a day has both made-up totals and events.
func testSeeds(t *testing.T) {
	const days = 20
	s := startServer(t)
	s.setUp()
	midnight := testMidnight()
	for _, c := range restoreTimes {
		now := midnight.Add(c.backup)
		previous := now.Add(-time.Hour)
		// at stores two flows, one of them an hour earlier. It returns the hours whose totals are
		// wrong and the number of rows that newer ones have replaced.
		at := func(before time.Time) (*maintainer, string, string) {
			t.Helper()
			db := s.client("test_policy")
			if err := errors.Join(disable(context.Background(), db, now.Add(-23*time.Hour)), enable(context.Background(), db, keep, now.Add(-23*time.Hour))); err != nil {
				t.Fatal(err)
			}
			for _, table := range []string{"hours", "maintenance"} {
				s.exec("TRUNCATE TABLE flowwatch." + table)
			}
			m := s.maintainer(now)
			s.maintain(m)
			s.seedTotals(days, before)
			s.store(now, flowSpec{sequence: 1, at: now, bytes: `"1000"`}.line()+flowSpec{sequence: 2, at: previous, bytes: `"40"`}.line())
			s.maintain(m)
			return m, wrongHours(t, m, days), s.value("test_admin", `SELECT (SELECT count() FROM flowwatch.hourly) - (SELECT count() FROM flowwatch.hourly FINAL),
				(SELECT count() FROM flowwatch.daily) - (SELECT count() FROM flowwatch.daily FINAL)`)
		}
		hour := "events-hourly " + previous.Truncate(time.Hour).Format(time.RFC3339)

		m, wrong, replaced := at(previous)
		if wrong != "" || replaced != "0\t0" {
			t.Errorf("%s: wrong totals %q, replaced rows %q", c.name, wrong, replaced)
		}
		s.exec(fmt.Sprintf(`INSERT INTO flowwatch.hourly SELECT * REPLACE (flows + 1 AS flows, version + 1 AS version) FROM flowwatch.hourly FINAL
			WHERE direction = 'absent' AND hour = toDateTime(%d, 'UTC')`, previous.Truncate(time.Hour).Unix()))
		if got := wrongHours(t, m, days); !strings.Contains(got, hour) {
			t.Errorf("%s: did not find a wrong total: %q", c.name, got)
		}

		// Before #243 the days were counted back from the day in which the database was asked,
		// here the recovery's.
		_, wrong, replaced = at(now.Add(c.pause))
		overlap := !now.Add(c.pause).Truncate(day).Equal(previous.Truncate(day))
		if overlap != strings.Contains(wrong, hour) || !overlap && wrong != "" {
			t.Errorf("%s, old totals: wrong totals %q", c.name, wrong)
		}
		t.Logf("%s, old totals: wrong totals %q, %q replaced hourly and daily rows not yet merged", c.name, wrong, replaced)
	}
}

func wrongHours(t *testing.T, m *maintainer, atLeast int) string {
	t.Helper()
	compared, bad, err := m.reconcile(context.Background())
	if err != nil || compared < atLeast {
		t.Fatalf("compared %d, error %v", compared, err)
	}
	var out []string
	for _, b := range bad {
		out = append(out, b.Tier+" "+b.Start)
	}
	return strings.Join(out, ", ")
}

// testRestore takes its times from now. Recoveries begin after the pause.
func testRestore(t *testing.T, now time.Time, pause time.Duration) {
	const days = 20
	s := startServer(t)
	s.setUp()
	s.exec("TRUNCATE TABLE flowwatch.gateways") // the operator below verifies and records them
	began := time.Now()
	clock := func() time.Time { return now.Add(time.Since(began)) }
	recovering := func() time.Time { return clock().Add(pause) }
	source := &operator{server: s, source: "synthetic-source", now: clock}
	ctx := context.Background()
	source.setPolicy(func(db *client) error { return enable(ctx, db, keep, now.Add(-23*time.Hour)) })
	source.verify(gatewayID, true)
	source.verify(otherID, true)
	m := s.maintainer(now)
	s.maintain(m)
	const marker = "203.0.113.77"
	previous := now.Add(-time.Hour)
	s.seedTotals(days, previous)
	s.store(now, flowSpec{sequence: 1, at: now, bytes: `"1000"`, src: marker}.line()+
		flowSpec{sequence: 2, at: now, bytes: `"500"`, src: marker}.line()+
		flowSpec{sequence: 3, at: previous, bytes: `"40"`, src: marker}.line())
	s.maintain(m)
	s.reconcile(m, days)
	hourOf := func(at time.Time) string {
		return fmt.Sprintf("SELECT sum(flows), sum(bytes) FROM flowwatch.live_hourly WHERE direction = 'absent' AND hour = toDateTime(%d, 'UTC')", at.Truncate(time.Hour).Unix())
	}
	s.expect("test_read_totals", hourOf(now), "2\t1500")
	s.expect("test_read_totals", hourOf(previous), "1\t40")
	complete := func(id string) string { // totals of complete hours and days only
		return fmt.Sprintf(`SELECT (SELECT (uniqExact(hour), sum(flows), sum(bytes)) FROM flowwatch.live_hourly WHERE exporter_id = '%[1]s' AND hour < toDateTime(%[2]d, 'UTC')),
			(SELECT (uniqExact(day), sum(flows), sum(bytes)) FROM flowwatch.live_daily WHERE exporter_id = '%[1]s' AND day < toDateTime(%[3]d, 'UTC'))`,
			uuid(id), now.Truncate(time.Hour).Unix(), now.Truncate(day).Unix())
	}

	// The number of the last change is read before the backup begins.
	backup := manifest{Source: source.source, Backup: "backup-1", Seq: source.seq, StartedMilli: now.UnixMilli(), Hourly: s.value("test_admin", digestOf("flowwatch", "hourly")), Daily: s.value("test_admin", digestOf("flowwatch", "daily"))}
	take := func(tables, name string) []byte {
		t.Helper()
		s.exec("BACKUP " + tables + " TO File('" + name + "')")
		path := filepath.Join(t.TempDir(), name)
		docker(t, "cp", s.container+":/var/lib/clickhouse/backups/"+name, path)
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	completeHourly := s.value("test_admin", digestOf("flowwatch", "hourly")+fmt.Sprintf(" WHERE hour < toDateTime(%d, 'UTC')", now.Truncate(time.Hour).Unix()))
	completeDaily := s.value("test_admin", digestOf("flowwatch", "daily")+fmt.Sprintf(" WHERE day < toDateTime(%d, 'UTC')", now.Truncate(day).Unix()))
	archive := take(archivedTables, "totals.zip")
	backup.SHA256 = sum(archive)
	var err error
	if backup.Schema, err = schemaOf(s.admin); err != nil {
		t.Fatal(err)
	}
	if got := s.value("test_admin", "SELECT count() FROM system.tables WHERE database = 'system' AND name LIKE '%\\_log'"); got != "0" {
		t.Errorf("the backup created %s log tables", got)
	}
	atBackup, expected := source.checkpoint(), map[string]string{gatewayID: s.value("test_read_totals", complete(gatewayID)), otherID: s.value("test_read_totals", complete(otherID))}
	recordAtBackup := slices.Clone(source.record)
	// What each gateway keeps if the first day that may come back is that many days before the backup's.
	since := func(id, view, column string, n int) string {
		return s.value("test_read_totals", fmt.Sprintf(`SELECT (uniqExact(%[1]s), sum(flows), sum(bytes)) FROM flowwatch.%[2]s
			WHERE exporter_id = '%[3]s' AND %[1]s >= toDateTime(%[4]d, 'UTC') AND %[1]s < toDateTime(%[5]d, 'UTC')`,
			column, view, uuid(id), now.Truncate(day).Add(time.Duration(-n)*day).Unix(), now.Truncate(map[string]time.Duration{"hour": time.Hour, "day": day}[column]).Unix()))
	}
	type kept struct{ hourly, daily [7]string }
	partly := map[string]*kept{gatewayID: {}, otherID: {}}
	for id, k := range partly {
		for n := range k.hourly {
			k.hourly[n], k.daily[n] = since(id, "live_hourly", "hour", n), since(id, "live_daily", "day", n)
		}
	}

	// A flow for a complete hour arrives after the backup, so the backup does not have it.
	s.store(now, flowSpec{sequence: 4, at: previous, bytes: `"60"`}.line())
	s.maintain(m)
	s.expect("test_read_totals", hourOf(previous), "2\t100")

	// later returns the record after further changes, which are made in the source.
	later := func(changes func(*operator)) ([]byte, checkpoint) {
		o := *source
		o.record = slices.Clone(recordAtBackup)
		o.seq = atBackup.Seq
		changes(&o)
		return o.record, o.checkpoint()
	}
	type history struct {
		record []byte
		checkpoint
	}
	histories := map[string]history{"none": {recordAtBackup, atBackup}}
	for _, h := range []struct {
		name    string
		changes func(*operator)
	}{
		{"shortened then extended", func(o *operator) {
			o.keepFor(policy{RawHours: 2, HourlyDays: 3, DailyDays: 4})
			time.Sleep(1100 * time.Millisecond) // the rule has a resolution of a second
			o.keepFor(keep)
		}},
		{"shortened", func(o *operator) { o.keepFor(policy{RawHours: 2, HourlyDays: 3, DailyDays: 4}) }},
		{"gateway removed", func(o *operator) { o.verify(gatewayID, false) }},
		{"gateway removed and verified again", func(o *operator) { o.verify(gatewayID, false); o.verify(gatewayID, true) }},
		{"turned off", func(o *operator) { o.turnOff() }},
		{"turned off and on again", func(o *operator) { o.turnOff(); o.keepFor(keep) }},
	} {
		r, c := later(h.changes)
		histories[h.name] = history{r, c}
	}
	fresh := func(t *testing.T) *server {
		t.Helper()
		d := startServer(t)
		d.migrateAll()
		d.createUsers()
		return d
	}
	plan := func(d *server, h history) *recovery {
		d.t.Helper()
		return &recovery{db: d.admin, archive: d.putArchive("totals.zip", archive), name: "totals.zip", manifest: backup, record: h.record, checkpoint: h.checkpoint, current: h.checkpoint, now: recovering()}
	}
	// again makes a used database look fresh. A real recovery starts with a new one.
	again := func(d *server) {
		d.t.Helper()
		for _, name := range []string{"restored", attempted} {
			d.exec("DROP DATABASE IF EXISTS " + name + " SYNC")
		}
		d.exec("TRUNCATE TABLE flowwatch.hourly")
		d.exec("TRUNCATE TABLE flowwatch.daily")
	}
	const unopened = "SELECT (SELECT count() FROM flowwatch.policy) + (SELECT count() FROM flowwatch.gateways)"
	const empty = "SELECT (SELECT count() FROM flowwatch.hourly) + (SELECT count() FROM flowwatch.daily) + (SELECT count() FROM flowwatch.policy) + (SELECT count() FROM flowwatch.gateways)"

	// What may come back does, exactly, and nothing else, also after a restart and maintenance.
	for name, want := range map[string]struct {
		first, second string // totals of the two gateways, or as calculated below
	}{
		"none":                               {expected[gatewayID], expected[otherID]},
		"gateway removed":                    {"(0,0,0)\t(0,0,0)", expected[otherID]},
		"gateway removed and verified again": {"(0,0,0)\t(0,0,0)", expected[otherID]},
		"shortened then extended":            {},
		"shortened":                          {},
	} {
		t.Run(name, func(t *testing.T) {
			d := fresh(t)
			r := plan(d, histories[name])
			if err := r.run(); err != nil {
				t.Fatal(err)
			}
			if want := now.Add(-24 * time.Hour).Truncate(time.Hour); !r.report.LateFrom.Equal(want) {
				t.Errorf("late flows possible since %s, reported %s", want, r.report.LateFrom)
			}
			d.closed()
			d.expect("test_admin", unopened, "0")
			if err := plan(d, histories[name]).run(); err == nil {
				t.Error("used the same database twice")
			}
			if err := r.open(ctx); err != nil {
				t.Fatal(err)
			}
			if want.first == "" {
				// The short limits: 3 days of hourly and 4+1 of daily totals, from the start of each day,
				// less the margin in which maintenance deletes. Worked out apart from policy.deadline.
				reach := func(limit time.Duration) int {
					n := 0
					for r.now.Before(now.Truncate(day).Add(time.Duration(-n-1)*day + limit - 5*time.Minute)) {
						n++
					}
					return n
				}
				h, days := reach(3*day), reach(5*day)
				want.first = partly[gatewayID].hourly[h] + "\t" + partly[gatewayID].daily[days]
				want.second = partly[otherID].hourly[h] + "\t" + partly[otherID].daily[days]
				if want.first == expected[gatewayID] || partly[otherID].hourly[h] == partly[otherID].hourly[h+1] || partly[otherID].daily[days] == partly[otherID].daily[days+1] {
					t.Error("the limits make no difference here")
				}
				t.Logf("kept %d past days of hourly and %d of daily totals", h, days)
			}
			check := func() {
				t.Helper()
				d.expect("test_read_totals", totalsOf(gatewayID), want.first)
				d.expect("test_read_totals", totalsOf(otherID), want.second)
				d.expect("test_read_flows", "SELECT count() FROM flowwatch.live_flows", "0")
			}
			check()
			d.maintain(d.maintainer(recovering()))
			check()
			docker(t, "restart", d.container)
			d.connect()
			check()
			d.maintain(d.maintainer(recovering()))
			check()
			schema, err := schemaOf(d.admin)
			if problems := schemaProblems(schema, backup.Schema); err != nil || len(problems) > 0 {
				t.Errorf("%v, %v", problems, err)
			}
			d.maintain(d.maintainer(recovering().Add(32 * day)))
			d.expect("test_admin", "SELECT (SELECT count() FROM flowwatch.hourly) + (SELECT count() FROM flowwatch.daily)", "0")
		})
	}

	t.Run("refused", func(t *testing.T) {
		d := fresh(t)
		good := histories["gateway removed"]
		lines := bytes.SplitAfter(good.record, []byte("\n"))
		lines = lines[:len(lines)-1]
		resign := func(record []byte) history { // whoever keeps the checkpoint made a mistake
			return history{record, checkpoint{good.Source, good.Backup, good.Seq, sum(record)}}
		}
		n := len(lines)
		swapped := slices.Clone(lines)
		swapped[n-1], swapped[n-2] = swapped[n-2], swapped[n-1]
		for _, c := range []struct {
			name string
			history
			edit func(*recovery)
			step string // that refuses, if it is not the first
		}{
			{name: "no record", history: history{nil, good.checkpoint}},
			{name: "no checkpoint", history: history{good.record, checkpoint{}}},
			{name: "record ends early", history: history{bytes.Join(lines[:n-1], nil), good.checkpoint}},
			{name: "record ends early, digest matches", history: resign(bytes.Join(lines[:n-1], nil))},
			{name: "record goes on", history: history{append(slices.Clone(good.record), lines[n-1]...), good.checkpoint}},
			{name: "another limit", history: history{bytes.Replace(good.record, []byte(`"hourly_days":30`), []byte(`"hourly_days":29`), 1), good.checkpoint}},
			{name: "changed", history: history{bytes.Replace(good.record, []byte("gateway"), []byte("Gateway"), 1), good.checkpoint}},
			{name: "unknown change", history: resign(bytes.Replace(good.record, []byte(`"action":"gateway"`), []byte(`"action":"other"`), 1))},
			{name: "gap", history: resign(append(bytes.Join(lines[:n-2], nil), lines[n-1]...))},
			{name: "repeated", history: resign(append(bytes.Join(lines[:n-2], nil), append(slices.Clone(lines[n-1]), lines[n-1]...)...))},
			{name: "out of order", history: resign(bytes.Join(swapped, nil))},
			{name: "another database", history: good, edit: func(r *recovery) { r.manifest.Source = "another" }},
			{name: "another backup", history: good, edit: func(r *recovery) { r.manifest.Backup = "backup-2" }},
			{name: "old record and its checkpoint", history: histories["none"], edit: func(r *recovery) { r.current = good.checkpoint }},
			{name: "nothing shows that the record is current", history: good, edit: func(r *recovery) { r.current = checkpoint{} }},
			{name: "checkpoint older than the backup", history: histories["none"], edit: func(r *recovery) { r.manifest.Seq++ }},
			{name: "turned off", history: histories["turned off"]},
			{name: "turned off and on again", history: histories["turned off and on again"]},
			{name: "another archive", history: good, edit: func(r *recovery) { r.manifest.SHA256 = sum(nil) }, step: "check the archive"},
			{name: "intact archive with other rows", history: good, edit: func(r *recovery) { r.manifest.Hourly = r.manifest.Daily }, step: "check what was restored"},
			{name: "clock behind the backup", history: histories["none"], edit: func(r *recovery) { r.manifest.StartedMilli = r.now.Add(time.Minute).UnixMilli() }},
			{name: "clock behind the record", history: histories["none"], edit: func(r *recovery) { r.now, r.manifest.StartedMilli = r.now.Add(-time.Hour), 0 }},
		} {
			r := plan(d, c.history)
			if c.edit != nil {
				c.edit(r)
			}
			err := r.run()
			if err == nil {
				t.Errorf("%s: accepted", c.name)
			}
			if c.step == "" {
				c.step = "read the record"
			}
			if err != nil && !strings.HasPrefix(err.Error(), c.step+": ") {
				t.Errorf("%s: refused for another reason: %v", c.name, err)
			}
			if c.name == "old record and its checkpoint" && !errors.Is(err, errOld) {
				t.Errorf("%s: %v", c.name, err)
			}
			if off := strings.HasPrefix(c.name, "turned off"); off != errors.Is(err, errWithdrawn) {
				t.Errorf("%s: %v", c.name, err)
			}
			d.closed()
			d.expect("test_admin", empty, "0")
			again(d)
		}
	})

	// Stop after every step. Nothing may be readable, whatever runs next.
	t.Run("interrupted", func(t *testing.T) {
		d := fresh(t)
		for i := range plan(d, histories["none"]).reconcile() {
			r := plan(d, histories["none"])
			for _, s := range r.reconcile()[:i+1] {
				if err := s.run(); err != nil {
					t.Fatal(err)
				}
			}
			if r.reconcile()[i].name == "copy what may come back" {
				docker(t, "kill", "-s", "KILL", d.container)
				docker(t, "start", d.container)
				d.connect()
			}
			d.closed()
			d.maintain(d.maintainer(recovering()))
			d.closed()
			d.expect("test_admin", unopened, "0")
			if err := plan(d, histories["none"]).run(); err == nil || !strings.HasPrefix(err.Error(), "mark the attempt: ") {
				t.Errorf("another attempt on the same database: %v", err)
			}
			again(d)
		}
	})

	// The hour and day of the backup stay out, whatever arrives later. Complete hours stay as they
	// were at the backup, and the next day counts again.
	t.Run("backup hour", func(t *testing.T) {
		d := fresh(t)
		r := plan(d, histories["none"])
		if err := r.run(); err != nil {
			t.Fatal(err)
		}
		if want := (omissions{now.Truncate(time.Hour), now.Truncate(day), now.Add(-24 * time.Hour).Truncate(time.Hour), r.now.Truncate(day).Add(day)}); r.report != want {
			t.Errorf("reported %+v, want %+v", r.report, want)
		}
		if err := r.open(ctx); err != nil {
			t.Fatal(err)
		}
		from := r.report.AcceptFrom
		gap := fmt.Sprintf(`SELECT (SELECT count() FROM flowwatch.live_hourly WHERE hour >= toDateTime(%d, 'UTC') AND hour < toDateTime(%[2]d, 'UTC')),
			(SELECT count() FROM flowwatch.live_daily WHERE day >= toDateTime(%d, 'UTC') AND day < toDateTime(%[2]d, 'UTC'))`, r.report.IncompleteFrom.Unix(), from.Unix(), r.report.OmittedDay.Unix())
		check := func() {
			t.Helper()
			d.expect("test_read_totals", gap, "0\t0")
			d.expect("test_read_totals", hourOf(previous), "1\t40")
			d.expect("test_read_totals", complete(gatewayID), expected[gatewayID])
		}
		check()

		// Late, repeated and new events before the next day.
		early := from.Add(-time.Second)
		d.maintain(d.maintainer(early))
		got := d.store(early, flowSpec{sequence: 1, at: now, bytes: `"1000"`}.line()+flowSpec{sequence: 4, at: previous, bytes: `"60"`}.line()+
			flowSpec{sequence: 9, at: early, bytes: `"10"`}.line())
		if got.Written != 0 {
			t.Errorf("stored events from before the next day: %+v", got)
		}
		d.maintain(d.maintainer(early))
		check()

		next := from.Add(10 * time.Minute)
		m := d.maintainer(next)
		d.maintain(m)
		got = d.store(next, flowSpec{sequence: 20, at: from, bytes: `"7"`}.line()+flowSpec{sequence: 21, at: early, bytes: `"10"`}.line())
		if got.Written != 1 {
			t.Errorf("%+v", got)
		}
		d.maintain(m)
		check()
		d.expect("test_read_totals", hourOf(from), "1\t7")
		d.reconcile(m, days)
		docker(t, "restart", d.container)
		d.connect()
		d.maintain(d.maintainer(next)) // starts afresh and recalculates what it can
		check()
		d.expect("test_read_totals", hourOf(from), "1\t7")
		t.Logf("lost: 2 flows and 1500 bytes of the backup hour, and 1 flow of 60 bytes that arrived late for the hour before; %s without data", from.Sub(r.report.IncompleteFrom))
	})

	// Whoever wrote the archive also wrote its digest, so only the later checks are left.
	t.Run("damaged archive", func(t *testing.T) {
		d := fresh(t)
		const places = 8
		refused := map[string]int{}
		exact := 0
		for i := 1; i <= places; i++ {
			damaged := slices.Clone(archive)
			copy(damaged[len(damaged)*i/(places+1):], []byte{0xff, 0, 0xff, 0})
			name := fmt.Sprintf("damaged%d.zip", i)
			r := plan(d, histories["none"])
			r.archive, r.name, r.manifest.SHA256 = d.putArchive(name, damaged), name, sum(damaged)
			err := r.run()
			d.closed()
			if err == nil {
				d.expect("test_admin", digestOf("flowwatch", "hourly"), completeHourly)
				d.expect("test_admin", digestOf("flowwatch", "daily"), completeDaily)
				exact++
			} else {
				refused[strings.SplitN(err.Error(), ":", 2)[0]]++
				d.expect("test_admin", empty, "0")
			}
			again(d)
		}
		t.Logf("%d damaged archives: %d restored exactly, refused at %v", places, exact, refused)
	})
}

// These cases need no database. Each record has a matching digest and checkpoint.
func TestRestoreRecord(t *testing.T) {
	at := time.Date(2026, 12, 17, 1, 0, 0, 0, time.UTC)
	short, long := policy{RawHours: 24, HourlyDays: 3, DailyDays: 3}, keep
	entry := func(seq uint64, at time.Time, p policy) change {
		p.Enabled, p.SinceMilli, p.Changed, p.Revision = true, at.UnixMilli(), at.UnixMilli(), seq
		return change{Version: 1, Source: "s", Seq: seq, AtMilli: at.UnixMilli(), Action: "policy", Policy: &p}
	}
	read := func(edit func(first, second *change), tail string) ([]change, error) {
		changes := []change{entry(1, at, short), entry(2, at.Add(time.Hour), long)}
		if edit != nil {
			edit(&changes[0], &changes[1])
		}
		var record []byte
		for _, c := range changes {
			b, err := json.Marshal(c)
			if err != nil {
				t.Fatal(err)
			}
			record = append(append(record, b...), '\n')
		}
		record = append(record, tail...)
		c := checkpoint{"s", "b", 2, sum(record)}
		return readChanges(record, c, c, manifest{Source: "s", Backup: "b", Seq: 1})
	}

	// A valid extension: the day that began under the short limit keeps it, to the second.
	changes, err := read(nil, "")
	if err != nil {
		t.Fatal(err)
	}
	p, _, err := allowed(changes, 1)
	if err != nil {
		t.Fatal(err)
	}
	start := at.Truncate(day)
	deadline := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	if got := p.deadline(hourly, start); !got.Equal(deadline) {
		t.Errorf("deadline %s", got)
	}
	for late, want := range map[time.Duration]bool{-time.Second: true, 0: false, time.Second: false} {
		r := recovery{policy: p, now: deadline.Add(-sealMargin + late)}
		if got := slices.Contains(r.days(hourly), start); got != want {
			t.Errorf("%s from the cutoff: kept %t", late, got)
		}
		if !slices.Contains(r.days(hourly), start.Add(day)) {
			t.Error("the next day is gone as well")
		}
	}

	// Either side of midnight, for the backup and for the recovery.
	midnight := start.Add(day)
	for _, c := range []struct {
		started, now time.Time
		want         omissions
	}{
		{midnight.Add(-time.Second), midnight.Add(-time.Second), omissions{midnight.Add(-time.Hour), start, midnight.Add(-25 * time.Hour), midnight}},
		{midnight.Add(-time.Second), midnight, omissions{midnight.Add(-time.Hour), start, midnight.Add(-25 * time.Hour), midnight.Add(day)}},
		{midnight, midnight, omissions{midnight, midnight, start, midnight.Add(day)}},
		{midnight, midnight.Add(3*day - time.Second), omissions{midnight, midnight, start, midnight.Add(3 * day)}},
	} {
		if got := omissionsOf(c.started, c.now); got != c.want {
			t.Errorf("backup %s, recovery %s: %+v, want %+v", c.started, c.now, got, c.want)
		}
	}

	// A flow that the writer still accepts after the backup is in the reported gap, although the
	// limit is cut before the recovery.
	started := time.Date(2026, 12, 17, 12, 30, 0, 0, time.UTC)
	hour, received := time.Date(2026, 12, 17, 2, 0, 0, 0, time.UTC), started.Add(time.Minute)
	if !received.Before(keep.deadline(events, hour).Add(-sealMargin)) {
		t.Error("the writer would refuse this flow")
	}
	before := entry(1, started.Add(-day), keep)
	shorter := entry(2, started.Add(time.Hour), policy{RawHours: 2, HourlyDays: 3, DailyDays: 3})
	now := started.Add(90 * time.Minute)
	if p, _, err = allowed([]change{before, shorter}, 1); err != nil || !slices.Contains((&recovery{policy: p, now: now}).days(hourly), hour.Truncate(day)) {
		t.Errorf("the hour does not come back: %v", err)
	}
	if late := omissionsOf(started, now).LateFrom; late.After(hour) {
		t.Errorf("the gap is reported only from %s", late)
	}

	for name, c := range map[string]struct {
		edit func(first, second *change)
		tail string
	}{
		"policy from another time":      {edit: func(_, c *change) { c.Policy.Changed = start.Add(-time.Second).UnixMilli() }},
		"policy from a later time":      {edit: func(_, c *change) { c.Policy.Changed++ }},
		"policy for the future":         {edit: func(_, c *change) { c.Policy.SinceMilli = c.AtMilli + 1 }},
		"repeated revision":             {edit: func(_, c *change) { c.Policy.Revision = 1 }},
		"no revision":                   {edit: func(c, _ *change) { c.Policy.Revision = 0 }},
		"limit above the ceiling":       {edit: func(_, c *change) { c.Policy.HourlyDays = 31 }},
		"gateway that is no identifier": {edit: func(_, c *change) { c.Action, c.Policy, c.Gateway = "gateway", nil, "x" }},
		"closing bracket":               {tail: "]\n"},
		"closing brace":                 {tail: "}\n"},
		"text":                          {tail: "x"},
		"another value":                 {tail: "null\n"},
	} {
		if _, err := read(c.edit, c.tail); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// Restoring the record of migrations first hides that tables, views and permissions are missing.
func TestRestoreMigrationsFirst(t *testing.T) {
	s := startServer(t)
	s.migrateAll()
	want, err := schemaOf(s.admin)
	if err != nil {
		t.Fatal(err)
	}
	s.exec("BACKUP TABLE flowwatch.migrations, " + archivedTables + " TO File('wrong.zip')")
	s.exec("DROP DATABASE flowwatch SYNC")
	s.exec("DROP ROLE flowwatch_writer, flowwatch_maintenance, flowwatch_policy, flowwatch_read_totals, flowwatch_read_flows")
	s.exec("REVOKE ALL ON *.* FROM flowwatch_view_owner") // ClickHouse 25.8 refuses to drop it
	s.exec("CREATE DATABASE flowwatch")
	s.exec("RESTORE TABLE flowwatch.migrations, " + archivedTables + " FROM File('wrong.zip')")

	migrations, err := readMigrations(clickhouse.Migrations)
	if err != nil {
		t.Fatal(err)
	}
	applied, err := migrate(context.Background(), s.admin, migrations)
	if err != nil {
		t.Logf("migrate refuses this: %v", err)
		return
	}
	got, err := schemaOf(s.admin)
	if err != nil {
		t.Fatal(err)
	}
	problems := schemaProblems(got, want)
	t.Logf("migrate succeeded and applied %d; %d problems: %s", len(applied), len(problems), strings.Join(problems, ", "))
	if len(problems) == 0 {
		return // migrate has repaired it
	}
	var expected []string
	for name := range want {
		if !slices.Contains([]string{"migrations", "hourly", "daily", "permissions"}, name) {
			expected = append(expected, name+" is missing")
		}
	}
	expected = append(expected, "permissions differs")
	slices.Sort(expected)
	if !slices.Equal(problems, expected) {
		t.Errorf("got %v\nwant %v", problems, expected)
	}
	r := recovery{db: s.admin, manifest: manifest{Schema: want}}
	for _, step := range r.reconcile() {
		if step.name == "check that the database is complete and empty" && step.run() == nil {
			t.Error("recovery accepted an incomplete database")
		}
	}
}
