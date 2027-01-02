// Command flowwatch-store keeps optional detailed history in ClickHouse. It is off
// until two switches and a retention policy are set. See README.md.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/StealthCat/FlowWatch/storage/clickhouse"
)

const usage = `usage: flowwatch-store COMMAND
  migrate     create or update the schema
  enable      turn storage on, if it is off and empty: -raw-hours N -hourly-days N -daily-days N
  gateway     confirm that an exporter is a shared gateway: -verify ID, or take that back: -remove ID
  disable     block all use and delete all stored data; after a failure, -requested-at TIME keeps the original time
  disable-durable
              the same without the live folder and keys; it can never confirm that detail is no longer in use
  grant-service
              answer whether detail may be used, for disposable labs only
  write       store flow v1 JSON Lines from standard input, or from a private socket: -socket PATH
  maintain    enforce expiry and update rollups until stopped, or once with -once
  reconcile   compare totals between tiers
  size        estimate disk space: -records-per-second N, and the retention flags of enable`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func report(kind string, v any) {
	b, _ := json.Marshal(map[string]any{"time": time.Now().UTC().Format(time.RFC3339), kind: v})
	fmt.Fprintln(os.Stderr, string(b))
}

func run(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errors.New(usage)
	}
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	var p policy
	var once, block, fresh bool
	var s sizing
	var verify, remove, path string
	var asked time.Time
	switch args[0] {
	case "size":
		flags.Float64Var(&s.RecordsPerSecond, "records-per-second", 0, "average observed flow records per second (required)")
		flags.Float64Var(&s.PeakFactor, "peak-factor", 3, "peak rate divided by average rate")
		flags.Float64Var(&s.RawBytes, "raw-bytes", 60, "bytes per stored event")
		flags.Float64Var(&s.RollupBytes, "rollup-bytes", 200, "bytes per stored total")
		flags.IntVar(&s.Series, "series", 25, "exporters x directions x sampling states with traffic")
		fallthrough
	case "enable":
		flags.IntVar(&p.RawHours, "raw-hours", 0, "keep raw events for 2 to 24 hours (required)")
		flags.IntVar(&p.HourlyDays, "hourly-days", 0, "keep hourly totals for 3 to 30 days (required)")
		flags.IntVar(&p.DailyDays, "daily-days", 0, "keep daily totals for 3 to 30 days (required)")
	case "gateway":
		flags.StringVar(&verify, "verify", "", "exporter ID that serves a whole site and gets hourly and daily totals")
		flags.StringVar(&remove, "remove", "", "exporter ID whose hourly and daily totals must go")
	case "maintain":
		flags.BoolVar(&once, "once", false, "run once and exit")
	case "write":
		flags.BoolVar(&block, "block", false, "when the queue is full, slow the input down until an event reaches its deadline, instead of dropping it at once")
		flags.StringVar(&path, "socket", "", "absolute path of a Unix socket to create and read, instead of standard input")
	case "disable", "disable-durable":
		if args[0] == "disable" {
			flags.BoolVar(&fresh, "fresh-lab", false, "only for a test harness that has just made every folder and the database itself: nothing was ever stored or shown")
		}
		flags.Func("requested-at", "when the withdrawal was asked for, if earlier than now and not recorded, such as 2027-01-31T12:00:00Z", func(text string) (err error) {
			asked, err = time.Parse(time.RFC3339Nano, text)
			if err == nil && asked.Year() < 2002 { // markers need 13 digits
				err = errors.New("too early")
			}
			return err
		})
	case "migrate", "reconcile", "grant-service":
	default:
		return errors.New(usage)
	}
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() > 0 {
		return errors.New(usage)
	}
	if args[0] == "gateway" && (verify == "") == (remove == "") {
		return errors.New("give either -verify or -remove")
	}
	if block && path != "" {
		return errors.New("-block and -socket exclude each other: rows would age in the socket")
	}
	if args[0] == "write" {
		// Checked before anything touches the database.
		for _, name := range []string{"FLOWWATCH_FLOW_OUTPUT", "FLOWWATCH_DETAIL_STORAGE"} {
			if os.Getenv(name) != "on" {
				return fmt.Errorf("detailed storage is off: %s is not \"on\"", name)
			}
		}
	}
	if args[0] == "size" {
		s.policy = p
		return s.print(os.Stdout)
	}
	d := recordsFromEnv()
	live := records(os.Getenv(liveEnv))
	switch args[0] { // these block detail before they need the database
	case "enable":
		return command{record: d, live: live, connect: clientFromEnv, ask: grantFromEnv(roleEnable), prove: proofsFromEnv(roleEnable), clock: time.Now, boot: bootTime}.enable(ctx, p)
	case "disable", "disable-durable":
		if asked.After(time.Now()) {
			return errors.New("-requested-at is in the future")
		}
		c := command{record: d, live: live, connect: clientFromEnv, ask: grantFromEnv(roleDisable), clock: time.Now}
		if args[0] == "disable-durable" {
			c.live = ""
		} else if live == "" {
			c.live = "missing" // the record comes first, and then this fails
		}
		out, err := c.disable(ctx, disableOptions{asked: asked, fresh: fresh})
		report("withdrawal", out)
		return err
	case "grant-service":
		addr := os.Getenv(grantEnv)
		if addr == "" {
			addr = ":9443"
		}
		return serveGrants(ctx, d, live, addr, grantFolder("/run/grant-server"))
	case "write":
		if _, err := d.permits(); err != nil {
			return err
		}
	}
	db, err := clientFromEnv()
	if err != nil {
		return err
	}
	switch args[0] {
	case "migrate":
		migrations, err := readMigrations(clickhouse.Migrations)
		if err != nil {
			return err
		}
		applied, err := migrate(ctx, db, migrations)
		report("migrated", applied)
		return err
	case "gateway":
		return setGateway(ctx, db, verify+remove, verify != "", time.Now())
	case "reconcile":
		compared, bad, err := newMaintainer(db, d, nil).reconcile(ctx)
		if err != nil {
			return err
		}
		report("reconciled", map[string]any{"compared": compared, "mismatches": bad})
		if len(bad) > 0 {
			return errors.New("totals differ between tiers")
		}
		return nil
	case "maintain":
		m := newMaintainer(db, d, grantFromEnv(roleMaintain))
		m.prove = proofsFromEnv(roleMaintain)
		return maintainLoop(ctx, m, once)
	}
	return write(ctx, db, d, grantFromEnv(roleWriter), block, path)
}

func maintainLoop(ctx context.Context, m *maintainer, once bool) error {
	for {
		attempt, cancel := context.WithTimeout(ctx, 5*time.Minute)
		r, err := m.run(attempt)
		cancel()
		if once || err != nil || r != (maintenanceResult{}) && (!r.Purged || r.Record != "") {
			report("maintenance", r)
		}
		if once {
			return err
		}
		if err != nil && ctx.Err() == nil {
			fmt.Fprintln(os.Stderr, err)
		}
		if err != nil {
			m.quiet = false
		}
		if !m.between(ctx, 10*time.Second, err == nil) {
			return nil
		}
	}
}

// between waits for the next ordinary run, and returns false if ctx ends. Every second it
// looks at the local record, whether an opt-in needs a proof. ready says that the last ordinary
// run has deleted everything that it should, or nothing may be proved.
func (m *maintainer) between(ctx context.Context, wait time.Duration, ready bool) bool {
	next := time.After(wait)
	last := ""
	for {
		select {
		case <-ctx.Done():
			return false
		case <-next:
			return true
		case <-time.After(time.Second):
		}
		if !ready {
			continue
		}
		var r maintenanceResult
		_, err := m.answer(ctx, &r)
		if r != (maintenanceResult{}) { // a proof deleted something
			report("maintenance", r)
		}
		if err != nil && ctx.Err() == nil && err.Error() != last {
			last = err.Error()
			fmt.Fprintln(os.Stderr, last)
		}
	}
}

// write stores rows from standard input, or from the socket if path is set.
func write(ctx context.Context, db *client, d detailRecord, ask authority, block bool, path string) error {
	w, err := newWriter(db, d, ask)
	if err != nil {
		return err
	}
	w.block, w.quiet = block, quietStart
	if err := w.begin(ctx); errors.Is(err, errDisabled) || err != nil && !errors.Is(err, errNotGranted) && !errors.Is(err, errNoRun) {
		return err // without the service or a new run, watch goes on asking, and rows are discarded until then
	}
	source := func(ctx context.Context) error {
		read := make(chan error, 1)
		go func() { read <- w.read(ctx, os.Stdin) }()
		select {
		case err := <-read:
			return err
		case <-ctx.Done(): // the read may never return
			return nil
		}
	}
	if path != "" {
		s, err := openSocket(path)
		if err != nil {
			return err
		}
		source = func(ctx context.Context) error { return w.serve(ctx, s) }
	}
	err = w.pump(ctx, source)
	w.settle()
	report("writer", w.metrics())
	return err
}
