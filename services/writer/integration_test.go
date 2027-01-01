package main

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"math/big"
	"math/rand"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/StealthCat/FlowWatch/storage/clickhouse"
)

// These tests start disposable ClickHouse containers on loopback. They run only
// with FLOWWATCH_INTEGRATION=1 and then fail, rather than skip, without Docker.
const image = "clickhouse/clickhouse-server:25.8@sha256:0152dd511befe6a2c2ef53e930726179669b08116da78500b37c51c96ff5ee77"

type server struct {
	t         *testing.T
	container string
	url       string
	admin     *client
}

func docker(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("docker", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("docker %s: %v\n%s", args[0], err, out)
	}
	return strings.TrimSpace(string(out))
}

func startServer(t *testing.T, extra ...string) *server {
	t.Helper()
	t.Parallel()
	if os.Getenv("FLOWWATCH_INTEGRATION") != "1" {
		t.Skip("set FLOWWATCH_INTEGRATION=1 to run against a disposable ClickHouse")
	}
	config, err := filepath.Abs("../../storage/clickhouse/server/flowwatch.xml")
	if err != nil {
		t.Fatal(err)
	}
	s := &server{t: t, container: fmt.Sprintf("flowwatch-store-test-%d-%d", os.Getpid(), rand.Int31())}
	args := append([]string{"run", "-d", "--name", s.container, "--memory", "2g", "-p", fmt.Sprintf("127.0.0.1:%d:8123", freePort(t)),
		"-e", "CLICKHOUSE_USER=test_admin", "-e", "CLICKHOUSE_PASSWORD=TEST-ONLY", "-e", "CLICKHOUSE_DEFAULT_ACCESS_MANAGEMENT=1",
		"-v", config + ":/etc/clickhouse-server/config.d/flowwatch.xml:ro"}, extra...)
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", "-v", s.container).Run() })
	docker(t, append(args, image)...)
	s.connect()
	return s
}

// freePort picks a port. Letting Docker choose would change it on a restart.
func freePort(t *testing.T) int {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

func (s *server) connect() {
	s.t.Helper()
	s.url = "http://" + docker(s.t, "port", s.container, "8123/tcp")
	s.admin = s.client("test_admin")
	for deadline := time.Now().Add(60 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		if err := s.admin.exec(context.Background(), "SELECT 1", nil); err == nil {
			return
		}
		if time.Now().After(deadline) {
			s.t.Fatal("ClickHouse did not start")
		}
	}
}

func (s *server) client(user string) *client {
	c, err := newClient(s.url, user, "TEST-ONLY")
	if err != nil {
		s.t.Fatal(err)
	}
	return c
}

var roles = []string{"writer", "maintenance", "policy", "read_totals", "read_flows"}

// setUp migrates and creates one user per role, as the README describes.
func (s *server) setUp() {
	s.t.Helper()
	migrations, err := readMigrations(clickhouse.Migrations)
	if err != nil {
		s.t.Fatal(err)
	}
	if _, err := migrate(context.Background(), s.admin, migrations); err != nil {
		s.t.Fatal(err)
	}
	for _, role := range roles {
		s.exec("CREATE USER test_" + role + " IDENTIFIED BY 'TEST-ONLY' DEFAULT ROLE flowwatch_" + role)
		s.exec("GRANT flowwatch_" + role + " TO test_" + role)
	}
	s.gateway(gatewayID, true)
}

const gatewayID = "00000000000000000000000000000001" // also the exporter of the contract fixtures
const otherID = "00000000000000000000000000000009"

func (s *server) gateway(id string, verified bool) {
	s.t.Helper()
	if err := setGateway(context.Background(), s.client("test_policy"), id, verified, time.Now()); err != nil {
		s.t.Fatal(err)
	}
}

func (s *server) exec(sql string) {
	s.t.Helper()
	if err := s.admin.exec(context.Background(), sql, nil); err != nil {
		s.t.Fatalf("%v: %s", err, sql)
	}
}

// value returns a single value as text.
func (s *server) value(user, sql string) string {
	s.t.Helper()
	out, err := s.client(user).do(context.Background(), sql, nil, nil)
	if err != nil {
		s.t.Fatalf("%v: %s", err, sql)
	}
	return strings.TrimSpace(string(out))
}

func (s *server) expect(user, sql, want string) {
	s.t.Helper()
	if got := s.value(user, sql); got != want {
		s.t.Errorf("%s\n got %q\nwant %q", sql, got, want)
	}
}

func (s *server) enable(p policy, since time.Time) {
	s.t.Helper()
	if err := enable(context.Background(), s.client("test_policy"), p, since); err != nil {
		s.t.Fatal(err)
	}
}

// granted is a grant service that permits everything.
func granted(context.Context, string, string) error { return nil }

// enable, disable and savePolicy change only the database, also in ways that the commands
// refuse, such as new limits while storage is on. Databases with such a history exist.
func enable(ctx context.Context, db *client, p policy, now time.Time) error {
	if err := p.check(); err != nil {
		return err
	}
	current, err := loadPolicy(ctx, db)
	if err != nil {
		return err
	}
	p.Enabled, p.SinceMilli = true, current.SinceMilli
	if !current.Enabled {
		if err := purge(ctx, db, always); err != nil {
			return err
		}
		if err := db.settle(ctx, current); err != nil {
			return err
		}
		p.SinceMilli = now.UnixMilli()
	}
	return savePolicy(ctx, db, p, now)
}

func disable(ctx context.Context, db *client, now time.Time) error {
	return withdraw(ctx, db, 0, now, always)
}

func savePolicy(ctx context.Context, db *client, p policy, now time.Time) error {
	current, err := loadPolicy(ctx, db)
	if err != nil {
		return err
	}
	p.Revision, p.Changed = max(uint64(now.UnixNano()), current.Revision+1), max(now.UnixMilli(), current.Changed)
	return db.exec(ctx, policyRow, p.params())
}

// agreeing is a record that always permits the newest policy of the database.
func agreeing(db *client) func() (record, error) {
	return func() (record, error) {
		p, err := loadPolicy(context.Background(), db)
		if err != nil || !p.Enabled {
			return record{}, errors.Join(err, errors.New("there is nothing to agree with"))
		}
		return record{1, stateEnabled, p.Revision, p.SinceMilli, 0, "T", ""}, nil
	}
}

func (s *server) maintainer(now time.Time) *maintainer {
	m := newMaintainer(s.client("test_maintenance"), "", nil)
	m.alone = always
	m.record = agreeing(m.db)
	// Like the real service, this permits only the grant that is active now.
	db := m.db
	m.ask = func(_ context.Context, _, id string) error {
		if r, err := agreeing(db)(); err != nil || r.generation() != id {
			return errNotGranted
		}
		return nil
	}
	m.now, m.clockSkew = func() time.Time { return now }, 100*day // tests move this clock
	return m
}

func (s *server) maintain(m *maintainer) maintenanceResult {
	s.t.Helper()
	r, err := m.run(context.Background())
	if err != nil {
		s.t.Fatal(err)
	}
	return r
}

// anyPolicy stands for a record that never blocks. record_test.go has the tests of the real one.
type anyPolicy struct{}

func (anyPolicy) permits() (record, error) { return record{}, nil }
func (anyPolicy) authorize(policy) error   { return nil }

var writers atomic.Int64

func (s *server) writer(now time.Time) *writer {
	w, err := newWriter(s.client("test_writer"), anyPolicy{}, granted)
	if err != nil {
		s.t.Fatal(err)
	}
	// Each writer starts a little later than the last, as restarts do.
	now = now.Add(time.Duration(writers.Add(1)) * time.Millisecond)
	w.now, w.block, w.batchSize = func() time.Time { return now }, true, 500
	return w
}

// feed sends lines that the collector received just now.
func feed(w *writer, input string) error {
	return feedAsIs(w, receivedAt(input, w.now()))
}

func feedAsIs(w *writer, input string) error {
	go func() { _ = w.read(context.Background(), strings.NewReader(input)) }()
	err := w.run(context.Background())
	w.settle()
	return err
}

func waitFor(t testing.TB, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); !done(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("timed out")
		}
	}
}

func (s *server) store(now time.Time, input string) metrics {
	s.t.Helper()
	w := s.writer(now)
	if err := feed(w, input); err != nil {
		s.t.Fatal(err)
	}
	return w.metrics()
}

func (s *server) reconcile(m *maintainer, atLeast int) {
	s.t.Helper()
	compared, bad, err := m.reconcile(context.Background())
	if err != nil || len(bad) > 0 || compared < atLeast {
		s.t.Errorf("compared %d, mismatches %v, error %v", compared, bad, err)
	}
}

var keep = policy{RawHours: 24, HourlyDays: 30, DailyDays: 30}

type flowSpec struct {
	sequence  int
	at        time.Time
	bytes     string // JSON value, empty for absent
	direction string
	sampling  string // JSON value, empty for absent
	src       string
	exporter  string
	exported  time.Time // default: a minute after the flow ended
}

func (f flowSpec) line() string {
	flow := map[string]any{"end_utc": f.at.UTC().Format("2006-01-02T15:04:05Z"), "family": 4, "src_addr": "192.0.2.1", "dst_addr": "198.51.100.2",
		"src_port": 49152, "dst_port": 443, "protocol": 6, "packets_delta": "3"}
	if f.src != "" {
		flow["src_addr"] = f.src
	}
	if f.bytes != "" {
		flow["bytes_delta"] = json.RawMessage(f.bytes)
	}
	if f.direction != "" {
		flow["direction"] = f.direction
	}
	if f.sampling != "" {
		flow["sampling"] = json.RawMessage(f.sampling)
	}
	// By default hours overlap in export time.
	if f.exported.IsZero() {
		f.exported = f.at.Add(time.Minute)
	}
	if f.exporter == "" {
		f.exporter = gatewayID
	}
	at := f.exported.UTC().Format("2006-01-02T15:04:05Z")
	b, err := json.Marshal(map[string]any{"schema": "flow-v1", "kind": "flow", "exporter_id": f.exporter,
		"session_id": strings.Repeat("0", 31) + "2", "observation_domain": 42, "template_id": 256, "template_revision": 1,
		"export_utc": at, "received_utc": at, "sequence": f.sequence, "set_index": 0, "record_index": 0, "flow": flow})
	if err != nil {
		panic(err)
	}
	return string(b) + "\n"
}

const hourlyTotals = "SELECT sum(flows), sum(flows_with_bytes), sum(bytes) FROM flowwatch.live_hourly"
const dailyTotals = "SELECT sum(flows), sum(flows_with_bytes), sum(bytes) FROM flowwatch.live_daily"

func TestMigrationRecovery(t *testing.T) {
	s := startServer(t)
	migrations, err := readMigrations(clickhouse.Migrations)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	describe := func() string {
		return s.value("test_admin", "SELECT name, create_table_query FROM system.tables WHERE database = 'flowwatch' ORDER BY name FORMAT JSONEachRow") +
			s.value("test_admin", "SELECT user_name, role_name, access_type, table FROM system.grants WHERE startsWith(ifNull(role_name, user_name), 'flowwatch') ORDER BY ALL FORMAT JSONEachRow")
	}
	apply := func(want int) {
		t.Helper()
		applied, err := migrate(ctx, s.admin, migrations)
		if err != nil || len(applied) != want {
			t.Fatalf("applied %v, %v", applied, err)
		}
	}
	apply(len(migrations))
	fresh := describe()
	apply(0)

	// Stop after every statement in turn, then run the program again.
	stops := 0
	for i, m := range migrations {
		for n := 1; n <= len(m.statements); n++ {
			s.exec("DROP DATABASE flowwatch SYNC")
			s.exec("DROP ROLE IF EXISTS flowwatch_writer, flowwatch_maintenance, flowwatch_policy, flowwatch_read_totals, flowwatch_read_flows")
			// ClickHouse 25.8 refuses to drop a view owner even after its views are gone.
			s.exec("REVOKE ALL ON *.* FROM flowwatch_view_owner")
			if _, err := migrate(ctx, s.admin, migrations[:i]); err != nil {
				t.Fatal(err)
			}
			for _, sql := range m.statements[:n] {
				s.exec(sql)
			}
			apply(len(migrations) - i)
			if describe() != fresh {
				t.Fatalf("schema differs after stopping at %s, statement %d", m.name, n)
			}
			stops++
		}
	}
	t.Logf("recovered from %d interruptions", stops)

	s.exec("INSERT INTO flowwatch.migrations (name, checksum) VALUES ('9999_future.sql', 'x')")
	if _, err := migrate(ctx, s.admin, migrations); err == nil {
		t.Error("accepted a database newer than the program")
	}
	s.exec("ALTER TABLE flowwatch.migrations DELETE WHERE name = '9999_future.sql' SETTINGS mutations_sync = 1")
	changed := append([]migration{}, migrations...)
	changed[0].checksum = "edited"
	if _, err := migrate(ctx, s.admin, changed); err == nil {
		t.Error("accepted an edited migration")
	}
}

func TestStore(t *testing.T) {
	s := startServer(t)
	s.setUp()
	ctx := context.Background()
	now := time.Now().UTC()
	hour := now.Truncate(time.Hour)

	t.Run("off by default", func(t *testing.T) {
		s := &server{t, s.container, s.url, s.admin}
		w := s.writer(now)
		if err := feed(w, flowSpec{sequence: 1, at: now, bytes: `"1"`}.line()); err == nil {
			t.Error("wrote without a policy")
		}
		if m := w.metrics(); m.Written != 0 || m.DroppedDisabled != 1 {
			t.Errorf("%+v", m)
		}
		s.expect("test_admin", "SELECT count() FROM flowwatch.events", "0")
		for _, p := range []policy{{}, {RawHours: 25, HourlyDays: 30, DailyDays: 30}, {RawHours: 24, HourlyDays: 31, DailyDays: 30}, {RawHours: 24, HourlyDays: 30}} {
			if err := enable(ctx, s.client("test_policy"), p, now); err == nil {
				t.Errorf("accepted %+v", p)
			}
		}
		// The database enforces the ceiling as well.
		if err := s.admin.exec(ctx, "INSERT INTO flowwatch.policy VALUES (1, true, now(), now(), 48, 30, 30)", nil); err == nil {
			t.Error("the database accepted 48 hours")
		}
	})

	t.Run("least privilege", func(t *testing.T) {
		s := &server{t, s.container, s.url, s.admin}
		for user, statements := range map[string][]string{
			"test_writer": {"SELECT count() FROM flowwatch.events", "SELECT count() FROM flowwatch.incoming", "INSERT INTO flowwatch.events (sequence) VALUES (1)", "SELECT count() FROM flowwatch.live_flows", "TRUNCATE TABLE flowwatch.events",
				"INSERT INTO flowwatch.hourly SELECT * FROM flowwatch.hourly", "INSERT INTO flowwatch.policy VALUES (1, true, now(), now(), 24, 30, 30)",
				"INSERT INTO flowwatch.gateways VALUES (1, generateUUIDv4(), true)", "TRUNCATE TABLE flowwatch.hours"},
			"test_maintenance": {"INSERT INTO flowwatch.policy VALUES (1, true, now(), now(), 24, 30, 30)", "DROP TABLE flowwatch.events", "INSERT INTO flowwatch.incoming (sequence) VALUES (1)",
				"INSERT INTO flowwatch.gateways VALUES (1, generateUUIDv4(), true)"},
			"test_policy":      {"SELECT count() FROM flowwatch.events", "SELECT count() FROM flowwatch.hourly"},
			"test_read_totals": {"SELECT count() FROM flowwatch.live_flows", "SELECT count() FROM flowwatch.live_conflicts", "SELECT count() FROM flowwatch.live_unverified_hourly", "SELECT count() FROM flowwatch.hourly", "SELECT count() FROM flowwatch.events"},
			"test_read_flows":  {"SELECT count() FROM flowwatch.events", "TRUNCATE TABLE flowwatch.events", "SELECT count() FROM flowwatch.policy"},
		} {
			for _, sql := range statements {
				var e *dbError
				if err := s.client(user).exec(ctx, sql, nil); err == nil {
					t.Errorf("%s may run %s", user, sql)
				} else if e, _ = err.(*dbError); e == nil || e.code != "497" {
					t.Errorf("%s: want access denied, got %v for %s", user, err, sql)
				}
			}
		}
		s.value("test_read_totals", "SELECT count() FROM flowwatch.live_daily")
		s.value("test_read_flows", "SELECT count() FROM flowwatch.live_flows")
		if s.client("flowwatch_view_owner").exec(ctx, "SELECT 1", nil) == nil {
			t.Error("the view owner can sign in")
		}
	})

	fresh := func(t *testing.T) *server {
		t.Helper()
		s := &server{t, s.container, s.url, s.admin}
		if err := disable(ctx, s.client("test_policy"), now); err != nil {
			t.Fatal(err)
		}
		s.exec("TRUNCATE TABLE flowwatch.maintenance") // other tests ran it in the future
		s.enable(keep, now.Add(-24*time.Hour))
		s.maintain(s.maintainer(now)) // the writer needs a recent run
		return s
	}

	t.Run("stale maintenance stops the writer", func(t *testing.T) {
		s := fresh(t)
		for _, future := range []bool{false, true} { // a wrong clock may have left a run in the future
			if future {
				s.exec("INSERT INTO flowwatch.maintenance SELECT now() + INTERVAL 1 HOUR")
			}
			w := s.writer(now.Add(6 * time.Minute))
			if err := feed(w, flowSpec{sequence: 1, at: now, bytes: `"1"`}.line()); err == nil || w.metrics().Written != 0 {
				t.Errorf("%v, %+v", err, w.metrics())
			}
		}
	})

	t.Run("contract fixtures", func(t *testing.T) {
		s := fresh(t)
		// Move the fixtures from January 2026 to an hour ago. Only the hour changes.
		lines := string(readFile(t, contract+"valid.jsonl"))
		at := hour.Add(-time.Hour)
		lines = strings.ReplaceAll(lines, "2026-01-01T00:", at.Format("2006-01-02T15:"))
		clock := at.Add(10 * time.Second) // just after the last receipt
		s.exec("ALTER TABLE flowwatch.policy UPDATE changed_at = enabled_since WHERE enabled SETTINGS mutations_sync = 1")
		s.maintain(s.maintainer(clock))
		w := s.writer(clock)
		if err := feedAsIs(w, lines); err != nil {
			t.Fatal(err)
		}
		if got, want := w.metrics(), (metrics{Received: 11, Written: 7, Capabilities: 4, Batches: 1}); got != want {
			t.Errorf("%+v", got)
		}
		m := s.maintainer(now)
		s.maintain(m)
		s.expect("test_read_flows", "SELECT count() FROM flowwatch.live_flows", "6") // the README's six unique flows
		s.expect("test_read_flows", "SELECT count() FROM flowwatch.live_conflicts", "0")
		// 9007199254740993 + 0 + 1 + 42 from the four flows with a delta. Totals are never added.
		s.expect("test_read_totals", hourlyTotals, "6\t4\t9007199254741036")
		s.expect("test_read_totals", dailyTotals, "6\t4\t9007199254741036")
		s.expect("test_read_flows", "SELECT template_revision, received_at FROM flowwatch.live_flows WHERE src_port = 49152",
			"1\t"+at.Format("2006-01-02 15:")+"00:04.123456789") // the first delivery is kept
		s.expect("test_read_flows", "SELECT bytes_total, family, toString(src_addr) FROM flowwatch.live_flows WHERE family = 6",
			"18446744073709551615\t6\t2001:db8::1")
		s.expect("test_read_totals", "SELECT sampling, sum(flows) FROM flowwatch.live_hourly GROUP BY sampling ORDER BY sampling FORMAT CSV",
			"\"absent\",2\n\"record\",1\n\"options\",1\n\"unknown\",2")
		s.reconcile(m, 2)
	})

	t.Run("replay, conflicts, late arrivals and restarts", func(t *testing.T) {
		s := fresh(t)
		old := hour.Add(-5 * time.Hour)
		var input strings.Builder
		for i := range 2000 {
			input.WriteString(flowSpec{sequence: i, at: old.Add(time.Duration(i) * 5 * time.Second), bytes: `"100"`}.line()) // spans three hours
		}
		m := s.maintainer(now)
		s.store(now, input.String())
		s.maintain(m)
		want := "2000\t2000\t200000"
		s.expect("test_read_totals", hourlyTotals, want)

		// The whole file again, with a new maintainer that remembers nothing.
		s.store(now, input.String())
		m = s.maintainer(now)
		if r := s.maintain(m); r.Repeated != 2000 || r.Admitted != 0 {
			t.Errorf("%+v", r)
		}
		s.expect("test_read_totals", hourlyTotals, want)
		s.expect("test_read_totals", dailyTotals, want)
		if r := s.maintain(m); r.HoursBuilt != 0 {
			t.Errorf("rebuilt %d unchanged hours", r.HoursBuilt)
		}

		// Same replay key, other content: one in the same hour, one that moves to
		// another hour. The first delivery stands and both conflicts are flagged.
		s.store(now, flowSpec{sequence: 0, at: old, bytes: `"999"`}.line()+
			strings.Replace(flowSpec{sequence: 719, at: old.Add(719 * 5 * time.Second), bytes: `"999"`}.line(),
				`"end_utc":"`+old.Add(719*5*time.Second).Format("2006-01-02T15:04:05Z"), `"end_utc":"`+old.Add(65*time.Minute).Format("2006-01-02T15:04:05Z"), 1))
		s.maintain(m)
		s.expect("test_read_totals", hourlyTotals, want)
		s.expect("test_read_flows", "SELECT count() FROM flowwatch.live_conflicts", "2")
		s.expect("test_read_flows", "SELECT count(), sum(bytes_delta) FROM flowwatch.live_flows", "2000\t200000")

		// A late event updates its original hour once.
		s.store(now, flowSpec{sequence: 9999, at: old.Add(time.Minute), bytes: `"7"`}.line())
		s.maintain(m)
		s.expect("test_read_totals", hourlyTotals, "2001\t2001\t200007")
		s.expect("test_read_totals", dailyTotals, "2001\t2001\t200007")
		s.exec("OPTIMIZE TABLE flowwatch.events FINAL") // merging copies must not change anything
		s.exec("OPTIMIZE TABLE flowwatch.hourly FINAL")
		s.maintain(s.maintainer(now))
		s.expect("test_read_totals", hourlyTotals, "2001\t2001\t200007")
		s.expect("test_admin", "SELECT count() FROM flowwatch.events FINAL", "2001")
		s.reconcile(m, 4)

		// Prove that reconcile can fail.
		s.exec("INSERT INTO flowwatch.daily SELECT * REPLACE (flows + 1 AS flows, version + 1 AS version) FROM flowwatch.daily FINAL LIMIT 1")
		if _, bad, err := m.reconcile(ctx); err != nil || len(bad) != 1 {
			t.Errorf("a wrong total went unnoticed: %v, %v", bad, err)
		}
	})

	t.Run("random totals match an independent sum", func(t *testing.T) {
		s := fresh(t)
		r := rand.New(rand.NewSource(1))
		sum, withBytes, bySampling := new(big.Int), 0, map[string]int{}
		var input strings.Builder
		const n = 20000
		samplings := map[string]string{"absent": "", "unknown": `"unknown"`, "unsupported": `"unsupported"`,
			"record": `{"source":"record","packet_interval":1,"packet_space":99}`, "options": `{"source":"options","legacy_interval":100}`}
		names := []string{"absent", "unknown", "unsupported", "record", "options"}
		for i := range n {
			f := flowSpec{sequence: i, at: now.Add(-time.Duration(r.Intn(22*3600)) * time.Second), direction: []string{"", "ingress", "egress", "unknown"}[r.Intn(4)]}
			name := names[r.Intn(len(names))]
			f.sampling = samplings[name]
			bySampling[name]++
			switch r.Intn(10) {
			case 0: // absent
			case 1:
				f.bytes = `"unknown"`
			default:
				v := r.Uint64() // large enough to overflow 64 bits when added
				f.bytes = fmt.Sprintf(`"%d"`, v)
				sum.Add(sum, new(big.Int).SetUint64(v))
				withBytes++
			}
			input.WriteString(f.line())
			if r.Intn(20) == 0 {
				input.WriteString(f.line())
			}
		}
		s.store(now, input.String())
		m := s.maintainer(now)
		s.maintain(m)
		want := fmt.Sprintf("%d\t%d\t%s", n, withBytes, sum)
		s.expect("test_read_totals", hourlyTotals, want)
		s.expect("test_read_totals", dailyTotals, want)
		for name, count := range bySampling {
			s.expect("test_read_totals", "SELECT sum(flows) FROM flowwatch.live_daily WHERE sampling = '"+name+"'", fmt.Sprint(count))
		}
		s.reconcile(m, 23)
	})

	t.Run("expiry", func(t *testing.T) {
		s := fresh(t)
		first := hour.Add(-3 * time.Hour)
		event := flowSpec{sequence: 1, at: first.Add(time.Minute), bytes: `"10"`}
		s.store(now, event.line()+flowSpec{sequence: 2, at: hour, bytes: `"20"`}.line())
		s.maintain(s.maintainer(now))
		rows := "SELECT count() FROM flowwatch.events"

		// Six minutes before its hour expires the event is there. Four minutes before, it is gone.
		s.maintain(s.maintainer(first.Add(24*time.Hour - 6*time.Minute)))
		s.expect("test_admin", rows, "2")
		if r := s.maintain(s.maintainer(first.Add(24*time.Hour - 4*time.Minute))); r.Dropped != 1 || r.RowsNotCounted != 0 {
			t.Errorf("%+v", r)
		}
		s.expect("test_admin", rows, "1")
		s.expect("test_read_flows", "SELECT count() FROM flowwatch.live_flows", "1")
		s.expect("test_read_totals", hourlyTotals, "2\t2\t30") // totals outlive the event

		// Neither a repeat nor a straggler for the deleted hour gets back in.
		s.store(now, event.line()+flowSpec{sequence: 3, at: first.Add(2 * time.Minute), exported: now, bytes: `"40"`}.line())
		if r := s.maintain(s.maintainer(first.Add(24*time.Hour - 3*time.Minute))); r.Expired != 2 || r.Admitted != 0 {
			t.Errorf("%+v", r)
		}
		s.expect("test_admin", rows, "1")
		s.expect("test_read_totals", hourlyTotals, "2\t2\t30")

		// Replaying after expiry is refused by the writer.
		later := first.Add(24 * time.Hour)
		s.maintain(s.maintainer(later))
		if got := s.store(later, event.line()); got.RejectedExpired != 1 || got.Written != 0 {
			t.Errorf("%+v", got)
		}

		// Hourly totals go 30 days after the start of the day, daily ones after its end.
		firstDay := first.Truncate(day)
		s.maintain(s.maintainer(firstDay.Add(30 * day)))
		s.expect("test_admin", "SELECT count() FROM flowwatch.hourly WHERE hour = toDateTime('"+dateTime(first)+"', 'UTC')", "0")
		if s.value("test_admin", "SELECT count() FROM flowwatch.daily") == "0" {
			t.Error("daily totals went too early")
		}
		s.maintain(s.maintainer(firstDay.Add(32 * day)))
		for _, table := range []string{"events", "hourly", "daily"} {
			s.expect("test_admin", "SELECT count() FROM flowwatch."+table, "0")
		}
	})

	t.Run("changing retention", func(t *testing.T) {
		s := fresh(t)
		at := hour.Add(-3 * time.Hour)
		old := now.Truncate(day).Add(-10 * day)
		s.store(now, flowSpec{sequence: 1, at: at, bytes: `"10"`}.line()+flowSpec{sequence: 2, at: hour, bytes: `"20"`}.line())
		s.maintain(s.maintainer(now))
		// Totals from ten days ago, which the shorter limits below must remove too.
		s.exec("INSERT INTO flowwatch.hourly SELECT toDateTime('" + dateTime(old) + "', 'UTC') AS day, day, exporter_id, direction, sampling, 100, 0, 0, 0, 0, 1, day + INTERVAL 30 DAY FROM flowwatch.hourly LIMIT 1")
		s.exec("INSERT INTO flowwatch.daily SELECT toDateTime('" + dateTime(old) + "', 'UTC') AS day, exporter_id, direction, sampling, 100, 0, 0, 0, 0, 1, day + INTERVAL 31 DAY FROM flowwatch.daily LIMIT 1")
		flows := "SELECT groupArray(sequence) FROM (SELECT sequence FROM flowwatch.live_flows ORDER BY sequence)"
		s.expect("test_read_flows", flows, "[1,2]")
		s.expect("test_read_totals", hourlyTotals, "102\t2\t30")
		s.expect("test_read_totals", dailyTotals, "102\t2\t30")

		// No maintenance runs from here on. The shorter limits hide data at once, and
		// the longer ones do not bring it back.
		for _, p := range []policy{{RawHours: 2, HourlyDays: 3, DailyDays: 3}, keep} {
			s.enable(p, time.Now())
			s.expect("test_read_flows", flows, "[2]")
			s.expect("test_read_totals", hourlyTotals, "2\t2\t30")
			s.expect("test_read_totals", dailyTotals, "2\t2\t30")
		}
		s.expect("test_admin", "SELECT count() FROM flowwatch.events", "2") // hidden, not yet deleted

		// Nor does the writer accept anything for the expired hour.
		now := time.Now().UTC()
		s.maintain(s.maintainer(now))
		if got := s.store(now, flowSpec{sequence: 3, at: at, exported: now, bytes: `"5"`}.line()); got.RejectedExpired != 1 || got.Written != 0 {
			t.Errorf("%+v", got)
		}

		s.maintain(s.maintainer(now))
		s.expect("test_admin", "SELECT count() FROM flowwatch.hourly WHERE flows = 100", "0")
		s.expect("test_admin", "SELECT count() FROM flowwatch.daily WHERE flows = 100", "0")
		s.expect("test_admin", "SELECT groupArray(sequence) FROM flowwatch.events", "[2]")
		s.expect("test_read_totals", hourlyTotals, "2\t2\t30")
	})

	t.Run("program and database agree on deadlines", func(t *testing.T) {
		s := fresh(t)
		r := rand.New(rand.NewSource(2))
		for range 10 {
			s.exec("TRUNCATE TABLE flowwatch.policy")
			since := time.Now().Add(-60 * day)
			changed := since
			for i := range 1 + r.Intn(5) {
				p := policy{Enabled: true, SinceMilli: since.UnixMilli(), RawHours: 2 + r.Intn(23), HourlyDays: 3 + r.Intn(28), DailyDays: 3 + r.Intn(28)}
				if err := savePolicy(ctx, s.client("test_policy"), p, changed); err != nil {
					t.Fatal(err)
				}
				// Changes hours or days apart, up to the present.
				changed = changed.Add(time.Duration(r.Int63n(int64(time.Since(changed)))))
				if i%2 == 0 {
					changed = changed.Truncate(time.Hour) // exactly at the start of an hour
				}
			}
			p, err := loadPolicy(ctx, s.client("test_policy"))
			if err != nil {
				t.Fatal(err)
			}
			for name, tier := range map[string]tier{"events": events, "hourly": hourly, "daily": daily} {
				step, n := day, 70
				if tier == events {
					step, n = time.Hour, 60*24
				}
				cutoff, err := time.Parse("2006-01-02 15:04:05", s.value("test_admin", "SELECT "+name+" FROM flowwatch.cutoffs"))
				if err != nil {
					t.Fatal(err)
				}
				db := time.Now()
				for i := range n {
					start := db.UTC().Truncate(step).Add(-time.Duration(i) * step)
					if live := start.After(cutoff); live != p.deadline(tier, start).After(db) {
						t.Fatalf("%s starting %s: database says live=%v, program says %s, policies %+v", name, start, live, p.deadline(tier, start), p.history)
					}
				}
			}
		}
		s.exec("TRUNCATE TABLE flowwatch.policy") // off again for the next test
	})

	t.Run("conflict across hours when the first hour goes", func(t *testing.T) {
		s := fresh(t)
		h := hour.Add(-3 * time.Hour)
		exported := h.Add(61 * time.Minute)
		first := flowSpec{sequence: 1, at: h.Add(59 * time.Minute), exported: exported, bytes: `"10"`}
		second := flowSpec{sequence: 1, at: h.Add(60 * time.Minute), exported: exported, bytes: `"999"`} // same key, next hour
		winner := flowSpec{sequence: 2, at: h.Add(60 * time.Minute), exported: exported, bytes: `"20"`}
		loser := flowSpec{sequence: 2, at: h.Add(59 * time.Minute), exported: exported, bytes: `"888"`} // the reverse: the later hour was first
		s.store(now, first.line()+second.line()+winner.line()+loser.line())
		want := "2\t2\t30"
		s.maintain(s.maintainer(now))
		s.expect("test_read_totals", hourlyTotals, want)
		s.expect("test_read_flows", "SELECT count() FROM flowwatch.live_conflicts", "2")
		s.expect("test_read_flows", "SELECT groupArray(bytes_delta) FROM (SELECT bytes_delta FROM flowwatch.live_flows ORDER BY sequence)", "[10,20]")

		// Run as in production, every few seconds, through the hour's last minutes.
		// Every run is a restart that recalculates all it can.
		gone := h.Add(24 * time.Hour)
		at := gone.Add(-9 * time.Minute)
		s.maintain(s.maintainer(at))
		for ; at.Before(gone.Add(-4 * time.Minute)); at = at.Add(20 * time.Second) {
			s.maintain(s.maintainer(at))
			s.expect("test_read_totals", hourlyTotals, want)
			s.expect("test_read_totals", dailyTotals, want)
			s.expect("test_read_flows", "SELECT countIf(bytes_delta > 20) FROM flowwatch.live_flows", "0")
		}
		s.expect("test_admin", "SELECT groupArray((sequence, bytes_delta)) FROM flowwatch.events", "[(2,20)]")

		// The second delivery arrives, or arrives again, after the first is gone.
		got := s.store(at, second.line()+
			flowSpec{sequence: 3, at: exported, exported: exported.Add(time.Second), bytes: `"5"`}.line()) // unrelated and newer: accepted
		if got.Written != 2 { // only maintenance can tell
			t.Errorf("%+v", got)
		}
		if r := s.maintain(s.maintainer(at)); r.Undecidable != 1 || r.Admitted != 1 {
			t.Errorf("%+v", r)
		}
		s.expect("test_read_totals", hourlyTotals, "3\t3\t35")
		s.expect("test_read_totals", dailyTotals, "3\t3\t35")
	})

	t.Run("check interrupted at every step", func(t *testing.T) {
		h := hour.Add(-time.Hour)
		exported := h.Add(time.Hour)
		first := flowSpec{sequence: 1, at: h, exported: exported, bytes: `"10"`}.line()
		second := flowSpec{sequence: 1, at: h.Add(time.Hour), exported: exported, bytes: `"999"`}.line()
		other := flowSpec{sequence: 2, at: h, exported: exported, bytes: `"20"`}.line()
		// What the program does, one statement at a time. The insert is cut in half.
		steps := []string{
			fmt.Sprintf("ALTER TABLE flowwatch.incoming MOVE PARTITION ID '%d' TO TABLE flowwatch.checking", h.Unix()),
			fmt.Sprintf("ALTER TABLE flowwatch.incoming MOVE PARTITION ID '%d' TO TABLE flowwatch.checking", h.Add(time.Hour).Unix()),
			"INSERT INTO flowwatch.hours SELECT hour, max(export_at) FROM flowwatch.checking GROUP BY hour",
			"INSERT INTO flowwatch.events SELECT * FROM flowwatch.checking WHERE bytes_delta = 10",
			"INSERT INTO flowwatch.events SELECT * FROM flowwatch.checking WHERE bytes_delta = 20",
			"INSERT INTO flowwatch.conflicts SELECT exporter_id, session_id, observation_domain, export_at, sequence, set_index, record_index, content_hash, hour, expires_at FROM flowwatch.checking WHERE bytes_delta = 999",
		}
		for n := range len(steps) + 1 {
			s := fresh(t)
			s.store(now, first+second+other)
			for _, sql := range steps[:n] {
				s.exec(sql)
			}
			s.store(now, first+second) // more arrives before the next run
			m := s.maintainer(now)
			m.sliceRows = uint64(1 + n) // also with several slices
			s.maintain(m)
			s.expect("test_read_totals", hourlyTotals, "2\t2\t30")
			s.expect("test_read_flows", "SELECT count(), sum(bytes_delta) FROM flowwatch.live_flows", "2\t30")
			s.expect("test_read_flows", "SELECT count(), max(versions) FROM flowwatch.live_conflicts", "1\t2")
			s.expect("test_admin", "SELECT count() FROM flowwatch.checking", "0")
			s.reconcile(m, 2)
		}
	})

	t.Run("a hidden first delivery is not replaced", func(t *testing.T) {
		s := fresh(t)
		h := hour.Add(-2 * time.Hour)
		for _, minute := range []int{59, 60} {
			s.store(now, flowSpec{sequence: 1, at: h.Add(time.Duration(minute) * time.Minute), exported: h.Add(time.Hour), bytes: `"10"`}.line())
		}
		s.maintain(s.maintainer(now))
		s.enable(policy{RawHours: 2, HourlyDays: 30, DailyDays: 30}, now) // hides only the first
		s.expect("test_read_flows", "SELECT count() FROM flowwatch.live_flows", "0")
	})

	t.Run("unverified exporters", func(t *testing.T) {
		s := fresh(t)
		h := hour.Add(-3 * time.Hour)
		s.store(now, flowSpec{sequence: 1, at: h, bytes: `"10"`}.line()+
			flowSpec{sequence: 1, at: h, bytes: `"7"`, exporter: otherID}.line()+flowSpec{sequence: 2, at: h, exporter: otherID}.line())
		s.maintain(s.maintainer(now))
		other := "SELECT sum(flows), sum(flows_with_bytes), sum(bytes) FROM flowwatch.live_unverified_hourly"
		storedOther := "SELECT (SELECT count() FROM flowwatch.hourly WHERE exporter_id = '" + uuid(otherID) + "') + (SELECT count() FROM flowwatch.daily WHERE exporter_id = '" + uuid(otherID) + "')"
		s.expect("test_read_totals", hourlyTotals, "1\t1\t10")
		s.expect("test_read_totals", dailyTotals, "1\t1\t10")
		s.expect("test_read_flows", other, "2\t1\t7")
		s.expect("test_admin", storedOther, "0")
		s.reconcile(s.maintainer(now), 2)

		// Verified: totals appear in the long tiers and leave the short one.
		s.gateway(otherID, true)
		m := s.maintainer(now)
		s.maintain(m)
		s.expect("test_read_totals", hourlyTotals, "3\t2\t17")
		s.expect("test_read_flows", other, "0\t0\t0")
		s.reconcile(m, 2)

		// Taken back: hidden at once, then deleted by the same running process.
		s.gateway(otherID, false)
		s.expect("test_read_totals", hourlyTotals, "1\t1\t10")
		s.expect("test_read_totals", dailyTotals, "1\t1\t10")
		s.expect("test_read_flows", other, "2\t1\t7")
		s.maintain(m)
		s.expect("test_admin", storedOther, "0")
		s.reconcile(m, 2)

		// After 24 hours nothing about it is left. The gateway's totals are.
		s.maintain(s.maintainer(h.Add(24 * time.Hour)))
		s.expect("test_admin", "SELECT count() FROM flowwatch.events", "0")
		s.expect("test_admin", storedOther, "0")
		s.expect("test_read_flows", other, "0\t0\t0")
		s.expect("test_read_totals", hourlyTotals, "1\t1\t10")
	})

	t.Run("no exporter is a gateway by default", func(t *testing.T) {
		s := fresh(t)
		s.gateway(gatewayID, false)
		defer s.gateway(gatewayID, true)
		s.store(now, flowSpec{sequence: 1, at: now, bytes: `"10"`}.line())
		s.maintain(s.maintainer(now))
		s.expect("test_admin", "SELECT (SELECT count() FROM flowwatch.hourly) + (SELECT count() FROM flowwatch.daily)", "0")
		s.expect("test_read_totals", hourlyTotals, "0\t0\t0")
	})

	t.Run("database expiry works alone", func(t *testing.T) {
		s := fresh(t)
		s.store(now, flowSpec{sequence: 1, at: now, bytes: `"10"`}.line())
		s.maintain(s.maintainer(now))
		// Copy the row with an expiry two seconds away, as if its time had come.
		s.exec("INSERT INTO flowwatch.events SELECT * REPLACE (now() + 2 AS expires_at, 77 AS sequence) FROM flowwatch.events")
		time.Sleep(3 * time.Second)
		s.exec("OPTIMIZE TABLE flowwatch.events")
		s.expect("test_admin", "SELECT groupArray(sequence) FROM flowwatch.events", "[1]")
	})

	t.Run("withdrawal", func(t *testing.T) {
		s := fresh(t)
		line := flowSpec{sequence: 1, at: now.Add(-time.Minute), bytes: `"10"`}.line()
		s.store(now, line)
		s.maintain(s.maintainer(now))
		// A slow insert that lands after the purge.
		s.exec("CREATE TABLE flowwatch.test_copy ENGINE = Memory AS SELECT * FROM flowwatch.events")
		if err := disable(ctx, s.client("test_policy"), now); err != nil {
			t.Fatal(err)
		}
		s.exec("INSERT INTO flowwatch.incoming SELECT * FROM flowwatch.test_copy")
		s.exec("DROP TABLE flowwatch.test_copy SYNC")
		s.expect("test_read_flows", "SELECT count() FROM flowwatch.live_flows", "0")
		w := s.writer(now)
		if err := feed(w, line); err == nil || w.metrics().DroppedDisabled != 1 {
			t.Errorf("%v, %+v", err, w.metrics())
		}
		if r := s.maintain(s.maintainer(now)); !r.Purged {
			t.Error("maintenance did not repeat the purge")
		}
		s.expect("test_admin", "SELECT count() FROM flowwatch.incoming", "0")
		s.expect("test_admin", "SELECT count() FROM flowwatch.events", "0")

		// Turning it on again must not accept the old event.
		s.enable(keep, now)
		s.maintain(s.maintainer(now))
		if got := s.store(now, line); got.RejectedBeforeEnable != 1 || got.Written != 0 {
			t.Errorf("%+v", got)
		}
	})

	t.Run("deleted files leave the disk", func(t *testing.T) {
		s := fresh(t)
		s.store(now, flowSpec{sequence: 1, at: now, bytes: `"10"`}.line())
		s.maintain(s.maintainer(now))
		if err := disable(ctx, s.client("test_policy"), now); err != nil {
			t.Fatal(err)
		}
		count := func() string {
			return s.value("test_admin", "SELECT count() FROM system.parts WHERE database = 'flowwatch' AND table IN ('incoming', 'checking', 'events', 'conflicts', 'hourly', 'daily') AND rows > 0")
		}
		began := time.Now()
		for count() != "0" {
			if time.Since(began) > 3*time.Minute {
				t.Fatalf("%s parts still on disk", count())
			}
			time.Sleep(time.Second)
		}
		t.Logf("files removed after %s", time.Since(began).Round(time.Second))
	})

	t.Run("nothing private is logged", func(t *testing.T) {
		s := fresh(t)
		const marker = "192.0.2.123"
		s.store(now, flowSpec{sequence: 1, at: now, bytes: `"1"`, src: marker}.line())
		s.maintain(s.maintainer(now))
		s.expect("test_read_flows", "SELECT count() FROM flowwatch.live_flows WHERE src_addr = toIPv6('"+marker+"')", "1")
		// A failing query is what a server is most likely to log.
		if s.client("test_read_flows").exec(ctx, "SELECT nonsense('"+marker+"')", nil) == nil {
			t.Fatal("expected an error")
		}
		s.exec("SYSTEM FLUSH LOGS")
		// The server creates these tables a moment after the flush, so look for longer than
		// its flush interval of 2 s. Its effective settings show a log that is still on.
		for until := time.Now().Add(3 * time.Second); time.Now().Before(until) && !t.Failed(); time.Sleep(50 * time.Millisecond) {
			s.expect("test_admin", "SELECT count() FROM system.tables WHERE database = 'system' AND name LIKE '%\\_log'", "0")
		}
		// The output stays out of the test's, and so does any error about it.
		settings, err := exec.Command("docker", "exec", s.container, "cat", "/var/lib/clickhouse/preprocessed_configs/config.xml").Output()
		if err != nil {
			t.Error("cannot read the effective settings")
		} else if on, ok := logsOn(settings); !ok || on != 0 {
			t.Errorf("effective settings: usable %t, system logs on: %d", ok, on)
		}
		out, err := exec.Command("docker", "logs", s.container).CombinedOutput()
		if err != nil || bytes.Contains(out, []byte(marker)) {
			t.Errorf("marker in the container log, or no log: %v", err)
		}
		if files := docker(t, "exec", s.container, "sh", "-c", "grep -rl '"+marker+"' /var/log /var/lib/clickhouse /tmp || true"); files != "" {
			t.Errorf("marker in %s", files)
		}
	})
}

// logsOn counts the system logs in a server's effective settings, with the one whose name
// doesn't end in _log: it keeps messages that could not be read. The settings are usable only as
// a whole document that holds a value from our flowwatch.xml.
func logsOn(settings []byte) (on int, usable bool) {
	var doc struct {
		XMLName xml.Name                     `xml:"clickhouse"`
		Memory  string                       `xml:"max_server_memory_usage"`
		Other   []struct{ XMLName xml.Name } `xml:",any"`
	}
	if xml.Unmarshal(settings, &doc) != nil || doc.Memory != "1500000000" {
		return 0, false
	}
	for _, section := range doc.Other {
		if name := section.XMLName.Local; strings.HasSuffix(name, "_log") || name == "dead_letter_queue" {
			on++
		}
	}
	return on, true
}

func TestLogsOn(t *testing.T) {
	const ours = "<max_server_memory_usage>1500000000</max_server_memory_usage>"
	for _, c := range []struct {
		name, settings string
		on             int
		usable         bool
	}{
		{"none", "<clickhouse>\n    " + ours + "\n</clickhouse>\n", 0, true},
		{"commented out", "<!-- made by the server -->\n<clickhouse>" + ours + "<!--\n    <query_log><table>query_log</table></query_log>\n--></clickhouse>", 0, true},
		{"not at the top", "<clickhouse>" + ours + "<a><b_log/></a></clickhouse>", 0, true},
		{"spaces", "<clickhouse>\n    " + ours + "\n    <query_log>\n        <table>query_log</table>\n    </query_log>\n</clickhouse>", 1, true},
		{"tabs", "<clickhouse>\n\t" + ours + "\n\t<query_log\n\t>\n\t</query_log>\n</clickhouse>", 1, true},
		{"inline", "<clickhouse>" + ours + "<iceberg_metadata_log/><query_log a=\"1\"/></clickhouse>", 2, true},
		{"another name", "<clickhouse>" + ours + "<dead_letter_queue/></clickhouse>", 1, true},
		{"empty", "", 0, false},
		{"only a comment", "<!-- " + ours + " -->", 0, false},
		{"truncated", "<clickhouse>" + ours + "<query_log>", 0, false},
		{"truncated between sections", "<clickhouse>" + ours, 0, false},
		{"not XML", "max_server_memory_usage: 1500000000", 0, false},
		{"another document", "<users>" + ours + "</users>", 0, false},
		{"without our settings", "<clickhouse><mark_cache_size>1</mark_cache_size></clickhouse>", 0, false},
		{"another value", "<clickhouse><max_server_memory_usage>0</max_server_memory_usage></clickhouse>", 0, false},
	} {
		if on, usable := logsOn([]byte(c.settings)); on != c.on || usable != c.usable {
			t.Errorf("%s: %d on, usable %t", c.name, on, usable)
		}
	}
}

func TestDatabaseCrash(t *testing.T) {
	s := startServer(t)
	s.setUp()
	now := time.Now().UTC()
	s.enable(keep, now.Add(-24*time.Hour))
	s.maintain(s.maintainer(now))
	const n = 20000
	var input strings.Builder
	for i := range n {
		input.WriteString(flowSpec{sequence: i, at: now.Add(-time.Duration(i) * time.Second), bytes: `"5"`}.line())
	}
	w := s.writer(now)
	w.batchSize, w.queueAge, w.timeout, w.now = 200, 2*time.Minute, 5*time.Second, time.Now
	done := make(chan error, 1)
	go func() { done <- feed(w, input.String()) }()
	waitFor(t, func() bool { return w.metrics().Written >= n/10 })
	docker(t, "kill", "-s", "KILL", s.container)
	written := w.metrics().Written
	if written >= n {
		t.Fatal("finished before the crash")
	}
	time.Sleep(time.Second)
	docker(t, "start", s.container)
	s.connect()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	got := w.metrics()
	if got.Written != n || got.Retries == 0 {
		t.Errorf("%+v", got)
	}
	m := s.maintainer(now)
	s.maintain(m)
	s.expect("test_read_totals", hourlyTotals, fmt.Sprintf("%d\t%d\t%d", n, n, 5*n))
	s.reconcile(m, 2)
	t.Logf("killed after %d of %d events, %d retries", written, n, got.Retries)
}

func TestDiskPressure(t *testing.T) {
	s := startServer(t, "--tmpfs", "/var/lib/clickhouse:size=400m")
	s.setUp()
	now := time.Now().UTC()
	s.enable(keep, now.Add(-24*time.Hour))
	s.maintain(s.maintainer(now))
	s.store(now, flowSpec{sequence: 1, at: now, bytes: `"5"`}.line())
	docker(t, "exec", s.container, "sh", "-c", "chmod 777 /var/lib/clickhouse; head -c 100G /dev/zero > /var/lib/clickhouse/filler 2>/dev/null; truncate -s -20M /var/lib/clickhouse/filler")

	// With under 10% free the database refuses inserts. Old events are dropped and counted.
	w := s.writer(now)
	w.now, w.queueAge = time.Now, 3*time.Second
	if err := feed(w, flowSpec{sequence: 2, at: now, bytes: `"5"`}.line()); err != nil {
		t.Error(err)
	}
	if got := w.metrics(); got.DroppedTooOld != 1 || got.Retries == 0 || got.Written != 0 {
		t.Errorf("%+v", got)
	}
	// Rollups and expiry keep working in the space that is left.
	m := s.maintainer(now)
	s.maintain(m)
	s.expect("test_read_totals", hourlyTotals, "1\t1\t5")
	if r := s.maintain(s.maintainer(now.Truncate(time.Hour).Add(24 * time.Hour))); r.Dropped != 1 {
		t.Errorf("%+v", r)
	}

	// An event still waiting when space returns is stored.
	s.enable(keep, now)
	s.maintain(m)
	w = s.writer(now)
	w.now, w.queueAge = time.Now, time.Minute
	done := make(chan error, 1)
	go func() {
		done <- feed(w, flowSpec{sequence: 3, at: now.Add(-2 * time.Hour), exported: now.Add(2 * time.Minute), bytes: `"5"`}.line())
	}()
	waitFor(t, func() bool { return w.metrics().Retries >= 2 })
	docker(t, "exec", s.container, "rm", "/var/lib/clickhouse/filler")
	if err := <-done; err != nil || w.metrics().Written != 1 {
		t.Errorf("%v, %+v", err, w.metrics())
	}
}
