package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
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

// checkpoint says where the record must end. It is kept apart from the record.
type checkpoint struct {
	Source string
	Seq    uint64
	SHA256 string
}

// manifest describes one archive.
type manifest struct {
	Source        string
	Seq           uint64 // the last change before the backup began
	TakenMilli    int64
	SHA256        string
	Schema        string
	Hourly, Daily string // row counts and digests
}

const archivedTables = "TABLE flowwatch.hourly, TABLE flowwatch.daily"

var errWithdrawn = errors.New("storage was turned off after the backup, so its totals must not come back")

func digestOf(database, table string) string {
	return "SELECT toString((count(), sum(cityHash64(* EXCEPT expires_at, toUnixTimestamp(expires_at))))) FROM " + database + "." + table
}

const describeSchema = "SELECT name, create_table_query FROM system.tables WHERE database = 'flowwatch' ORDER BY name FORMAT JSONEachRow"
const describeGrants = `SELECT user_name, role_name, access_type, table FROM system.grants
	WHERE startsWith(ifNull(role_name, user_name), 'flowwatch') ORDER BY ALL FORMAT JSONEachRow`

func sum(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }

func ask(db *client, sql string, p params) (string, error) {
	out, err := db.do(context.Background(), sql, p, nil)
	return strings.TrimSpace(string(out)), err
}

func schemaOf(db *client) (string, error) {
	tables, err := ask(db, describeSchema, nil)
	if err != nil {
		return "", err
	}
	grants, err := ask(db, describeGrants, nil)
	return sum([]byte(tables + grants)), err
}

// readChanges returns the whole record, or an error if it is not exactly the one that the
// checkpoint and the archive belong to.
func readChanges(record []byte, c checkpoint, m manifest) ([]change, error) {
	if c.Source == "" || c.Source != m.Source {
		return nil, errors.New("the checkpoint belongs to another database")
	}
	if c.Seq < m.Seq || m.Seq == 0 {
		return nil, errors.New("the checkpoint is older than the backup")
	}
	if sum(record) != c.SHA256 {
		return nil, errors.New("the record is not the one of the checkpoint")
	}
	var out []change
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
		if (e.Action != "policy" || e.Policy == nil || e.Gateway != "") && (e.Action != "gateway" || e.Gateway == "" || e.Policy != nil) {
			return nil, errors.New("the record has an unknown change")
		}
		out = append(out, e)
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
	checkpoint checkpoint
	now        time.Time

	changes  []change
	policy   policy
	gateways []string
}

type step struct {
	name string
	run  func() error
}

// reconcile prepares a freshly migrated, offline database. It never opens access: without a
// policy the views show nothing. After any error the database must be thrown away.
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
	// Only what the record still allows, by exact day: the rule of policy.deadline.
	filter := func(t tier) string {
		var days []string
		for d, first := r.now.Truncate(day), r.now.Add(-33*day); d.After(first); d = d.Add(-day) {
			if r.now.Before(r.policy.deadline(t, d).Add(-sealMargin)) {
				days = append(days, fmt.Sprint(d.Unix()))
			}
		}
		return fmt.Sprintf(" WHERE has([%s]::Array(UUID), exporter_id) AND has([%s]::Array(UInt32), toUnixTimestamp(day))",
			strings.Join(r.gateways, ","), strings.Join(days, ","))
	}
	return []step{
		{"read the record", func() (err error) {
			if r.changes, err = readChanges(r.record, r.checkpoint, r.manifest); err != nil {
				return err
			}
			// Otherwise the first accepted hour, see open, could be one of the restored hours.
			if at := r.now.UnixMilli(); at < r.manifest.TakenMilli || at < r.changes[len(r.changes)-1].AtMilli {
				return errors.New("this host's clock is behind the backup or the record")
			}
			r.policy, r.gateways, err = allowed(r.changes, r.manifest.Seq)
			return err
		}},
		{"check the archive", func() error {
			b, err := os.ReadFile(r.archive)
			if err == nil && sum(b) != r.manifest.SHA256 {
				err = errors.New("the archive is not the one of the manifest")
			}
			return err
		}},
		{"check that the database is complete and empty", func() error {
			if schema, err := schemaOf(r.db); err != nil {
				return err
			} else if schema != r.manifest.Schema {
				return errors.New("tables, views or permissions differ from the backed up database")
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

// open is the separate, deliberate last step. Gateways come first and the policies, in one
// insert, last: until then nothing is readable.
//
// Nothing observed before the next full hour is accepted. Maintenance recalculates an hour
// from its events, which are not in the backup, so an event for a restored hour would replace
// its total. This also refuses a replay of events that had expired.
func (r *recovery) open(ctx context.Context) (from time.Time, err error) {
	for _, e := range r.changes {
		if e.Action == "gateway" {
			if err := setGateway(ctx, r.db, e.Gateway, e.Verified, time.UnixMilli(e.AtMilli)); err != nil {
				return from, err
			}
		}
	}
	from = r.now.Truncate(time.Hour).Add(time.Hour)
	last := r.policy
	last.Changed, last.SinceMilli, last.Revision = r.now.UnixMilli(), from.UnixMilli(), last.Revision+1
	var rows []string
	for _, p := range append(slices.Clone(r.policy.history), last) {
		rows = append(rows, fmt.Sprintf("(%d, %t, fromUnixTimestamp64Milli(%d, 'UTC'), fromUnixTimestamp64Milli(%d, 'UTC'), %d, %d, %d)",
			p.Revision, p.Enabled, p.SinceMilli, p.Changed, p.RawHours, p.HourlyDays, p.DailyDays))
	}
	return from, r.db.exec(ctx, "INSERT INTO flowwatch.policy VALUES "+strings.Join(rows, ", "), nil)
}

// operator makes changes in the database and keeps the record of them.
type operator struct {
	*server
	source string
	record []byte
	seq    uint64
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
	o.setPolicy(func(db *client) error { return enable(context.Background(), db, p, time.Now()) })
}

func (o *operator) turnOff() {
	o.t.Helper()
	o.setPolicy(func(db *client) error { return disable(context.Background(), db, time.Now()) })
}

func (o *operator) verify(id string, verified bool) {
	o.t.Helper()
	o.gateway(id, verified)
	o.add(change{AtMilli: time.Now().UnixMilli(), Action: "gateway", Gateway: id, Verified: verified})
}

func (o *operator) checkpoint() checkpoint {
	return checkpoint{o.source, o.seq, sum(o.record)}
}

// seedTotals adds made-up totals of whole past days for two gateways.
func (s *server) seedTotals(days int) {
	s.t.Helper()
	s.exec(fmt.Sprintf(`INSERT INTO flowwatch.hourly SELECT toStartOfDay(now('UTC')) - toIntervalDay(number + 1) AS d, d + toIntervalHour(h), id, 'ingress', 'absent',
		10, 10, 10, toUInt128(9007199254740993) + number, 30, 1, d + toIntervalDay(30)
		FROM numbers(%d) ARRAY JOIN range(24) AS h ARRAY JOIN [toUUID('%s'), toUUID('%s')] AS id`, days, uuid(gatewayID), uuid(otherID)))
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

func TestRestore(t *testing.T) {
	const days = 20
	s := startServer(t)
	s.setUp()
	s.exec("TRUNCATE TABLE flowwatch.gateways") // the operator below verifies and records them
	source := &operator{server: s, source: "synthetic-source"}
	ctx := context.Background()
	now := time.Now().UTC()
	source.setPolicy(func(db *client) error { return enable(ctx, db, keep, now.Add(-23*time.Hour)) })
	source.verify(gatewayID, true)
	source.verify(otherID, true)
	m := s.maintainer(now)
	s.maintain(m)
	s.seedTotals(days)
	const marker = "203.0.113.77"
	s.store(now, flowSpec{sequence: 1, at: now.Add(-time.Second), bytes: `"1000"`, src: marker}.line()+
		flowSpec{sequence: 2, at: now.Add(-time.Second), bytes: `"500"`, src: marker}.line())
	s.maintain(m)
	s.reconcile(m, days)
	backupHour := fmt.Sprintf("SELECT sum(flows), sum(bytes) FROM flowwatch.live_hourly WHERE hour = toDateTime(%d, 'UTC')", now.Add(-time.Second).Truncate(time.Hour).Unix())
	s.expect("test_read_totals", backupHour, "2\t1500")

	// The number of the last change is read before the backup begins.
	backup := manifest{Source: source.source, Seq: source.seq, Hourly: s.value("test_admin", digestOf("flowwatch", "hourly")), Daily: s.value("test_admin", digestOf("flowwatch", "daily"))}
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
	archive := take(archivedTables, "totals.zip")
	backup.TakenMilli = time.Now().UnixMilli()
	backup.SHA256 = sum(archive)
	var err error
	if backup.Schema, err = schemaOf(s.admin); err != nil {
		t.Fatal(err)
	}
	if got := s.value("test_admin", "SELECT count() FROM system.tables WHERE database = 'system' AND name LIKE '%\\_log'"); got != "0" {
		t.Errorf("the backup created %s log tables", got)
	}
	withMigrations := take("TABLE flowwatch.migrations", "migrations.zip") // what must not be done, see below
	atBackup, expected := source.checkpoint(), map[string]string{gatewayID: s.value("test_read_totals", totalsOf(gatewayID)), otherID: s.value("test_read_totals", totalsOf(otherID))}
	recordAtBackup := slices.Clone(source.record)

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
		return &recovery{db: d.admin, archive: d.putArchive("totals.zip", archive), name: "totals.zip", manifest: backup, record: h.record, checkpoint: h.checkpoint, now: time.Now().UTC()}
	}
	const empty = "SELECT (SELECT count() FROM flowwatch.hourly) + (SELECT count() FROM flowwatch.daily) + (SELECT count() FROM flowwatch.policy) + (SELECT count() FROM flowwatch.gateways)"

	// What may come back does, exactly, and nothing else, also after a restart and maintenance.
	for name, want := range map[string]struct {
		first, second string // totals of the two gateways
		maxDays       int
	}{
		"none":                               {expected[gatewayID], expected[otherID], 0},
		"gateway removed":                    {"(0,0,0)\t(0,0,0)", expected[otherID], 0},
		"gateway removed and verified again": {"(0,0,0)\t(0,0,0)", expected[otherID], 0},
		"shortened then extended":            {maxDays: 4},
	} {
		t.Run(name, func(t *testing.T) {
			d := fresh(t)
			r := plan(d, histories[name])
			if err := r.run(); err != nil {
				t.Fatal(err)
			}
			d.closed()
			if _, err := r.open(ctx); err != nil {
				t.Fatal(err)
			}
			check := func() {
				t.Helper()
				if want.maxDays == 0 {
					d.expect("test_read_totals", totalsOf(gatewayID), want.first)
					d.expect("test_read_totals", totalsOf(otherID), want.second)
				} else {
					// Three days of hourly and four of daily totals, counted from the record's own limits.
					d.expect("test_read_totals", `SELECT min(day) > now('UTC') - INTERVAL 3 DAY, count() > 0 FROM (SELECT toStartOfDay(hour) AS day FROM flowwatch.live_hourly)`, "1\t1")
					d.expect("test_read_totals", "SELECT min(day) > now('UTC') - INTERVAL 5 DAY, count() > 0 FROM flowwatch.live_daily", "1\t1")
				}
				d.expect("test_read_flows", "SELECT count() FROM flowwatch.live_flows", "0")
			}
			check()
			d.maintain(d.maintainer(time.Now()))
			check()
			docker(t, "restart", d.container)
			d.connect()
			check()
			d.maintain(d.maintainer(time.Now()))
			check()
			schema, err := schemaOf(d.admin)
			if err != nil || schema != backup.Schema {
				t.Errorf("schema or permissions differ: %v", err)
			}
			d.maintain(d.maintainer(time.Now().Add(32 * day)))
			d.expect("test_admin", "SELECT (SELECT count() FROM flowwatch.hourly) + (SELECT count() FROM flowwatch.daily)", "0")
		})
	}

	t.Run("refused", func(t *testing.T) {
		d := fresh(t)
		good := histories["gateway removed"]
		lines := bytes.SplitAfter(good.record, []byte("\n"))
		lines = lines[:len(lines)-1]
		resign := func(record []byte) history { // whoever keeps the checkpoint made a mistake
			return history{record, checkpoint{good.Source, good.Seq, sum(record)}}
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
			{name: "checkpoint older than the backup", history: histories["none"], edit: func(r *recovery) { r.manifest.Seq++ }},
			{name: "turned off", history: histories["turned off"]},
			{name: "turned off and on again", history: histories["turned off and on again"]},
			{name: "another archive", history: good, edit: func(r *recovery) { r.manifest.SHA256 = sum(nil) }, step: "check the archive"},
			{name: "intact archive with other rows", history: good, edit: func(r *recovery) { r.manifest.Hourly = r.manifest.Daily }, step: "check what was restored"},
			{name: "clock behind the backup", history: histories["none"], edit: func(r *recovery) { r.manifest.TakenMilli = r.now.Add(time.Minute).UnixMilli() }},
			{name: "clock behind the record", history: histories["none"], edit: func(r *recovery) { r.now, r.manifest.TakenMilli = r.now.Add(-time.Hour), 0 }},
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
			if off := strings.HasPrefix(c.name, "turned off"); off != errors.Is(err, errWithdrawn) {
				t.Errorf("%s: %v", c.name, err)
			}
			d.closed()
			d.expect("test_admin", empty, "0")
			d.exec("DROP DATABASE IF EXISTS restored SYNC")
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
			if i == 5 { // copied but not checked
				docker(t, "kill", "-s", "KILL", d.container)
				docker(t, "start", d.container)
				d.connect()
			}
			d.closed()
			d.maintain(d.maintainer(time.Now()))
			d.closed()
			d.exec("DROP DATABASE IF EXISTS restored SYNC")
		}
	})

	// Restoring the record of migrations first hides that tables, views and permissions are missing.
	t.Run("migrations restored first", func(t *testing.T) {
		d := startServer(t)
		d.putArchive("migrations.zip", withMigrations)
		r := plan(d, histories["none"])
		d.exec("CREATE DATABASE flowwatch")
		d.exec("RESTORE TABLE flowwatch.migrations FROM File('migrations.zip')")
		d.exec("RESTORE " + archivedTables + " FROM File('totals.zip')")
		d.exec("TRUNCATE TABLE flowwatch.hourly")
		d.exec("TRUNCATE TABLE flowwatch.daily")
		migrations, err := readMigrations(clickhouse.Migrations)
		if err != nil {
			t.Fatal(err)
		}
		applied, err := migrate(ctx, d.admin, migrations)
		t.Logf("migrate applied %d and reported %v, with %s tables and views", len(applied), err, d.value("test_admin", "SELECT count() FROM system.tables WHERE database = 'flowwatch'"))
		// Safe if migrate refuses or repairs this, or if recovery refuses the result.
		if schema, serr := schemaOf(d.admin); err == nil && (serr != nil || schema != backup.Schema) && r.run() == nil {
			t.Error("restored into an incomplete database")
		}
	})

	// Events for restored hours are refused, so the totals stay. New hours add up.
	t.Run("same hour", func(t *testing.T) {
		d := fresh(t)
		r := plan(d, histories["none"])
		if err := r.run(); err != nil {
			t.Fatal(err)
		}
		from, err := r.open(ctx)
		if err != nil {
			t.Fatal(err)
		}
		d.expect("test_read_totals", backupHour, "2\t1500")
		before := d.value("test_read_totals", hourlyTotals)

		// Late, repeated and new events just before the first full hour.
		early := from.Add(-time.Second)
		d.maintain(d.maintainer(early))
		got := d.store(early, flowSpec{sequence: 1, at: now.Add(-time.Second), bytes: `"1000"`}.line()+flowSpec{sequence: 9, at: early, bytes: `"10"`}.line())
		if got.Written != 0 {
			t.Errorf("stored events for a restored hour: %+v", got)
		}
		d.maintain(d.maintainer(early))
		d.expect("test_read_totals", backupHour, "2\t1500")
		d.expect("test_read_totals", hourlyTotals, before)

		// From then on everything counts again, and the day is the sum of both.
		next := from.Add(10 * time.Minute)
		m := d.maintainer(next)
		d.maintain(m)
		got = d.store(next, flowSpec{sequence: 20, at: from, bytes: `"7"`}.line()+flowSpec{sequence: 21, at: early, bytes: `"10"`}.line())
		if got.Written != 1 {
			t.Errorf("%+v", got)
		}
		d.maintain(m)
		d.expect("test_read_totals", backupHour, "2\t1500")
		d.expect("test_read_totals", fmt.Sprintf("SELECT sum(flows), sum(bytes) FROM flowwatch.live_hourly WHERE hour = toDateTime(%d, 'UTC')", from.Unix()), "1\t7")
		d.reconcile(m, days)
		t.Logf("not counted: everything observed between the backup and %s later", from.Sub(now).Round(time.Minute))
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
				d.expect("test_admin", digestOf("flowwatch", "hourly"), backup.Hourly)
				d.expect("test_admin", digestOf("flowwatch", "daily"), backup.Daily)
				exact++
			} else {
				refused[strings.SplitN(err.Error(), ":", 2)[0]]++
				d.expect("test_admin", empty, "0")
			}
			d.exec("DROP DATABASE IF EXISTS restored SYNC")
			d.exec("TRUNCATE TABLE flowwatch.hourly")
			d.exec("TRUNCATE TABLE flowwatch.daily")
		}
		t.Logf("%d damaged archives: %d restored exactly, refused at %v", places, exact, refused)
	})
}
