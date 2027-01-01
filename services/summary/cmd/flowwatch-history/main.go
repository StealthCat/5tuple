// Command flowwatch-history keeps a bounded local history of summary v1 windows.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	summary "github.com/StealthCat/FlowWatch/services/summary"
)

const usage = `usage:
  flowwatch-history ingest -db FILE -source ID -retain DURATION [-max-windows N] < summaries.jsonl
  flowwatch-history report -db FILE -source ID [-last DURATION]
  flowwatch-history expire -db FILE [-lead DURATION]
  flowwatch-history check -db FILE [-margin DURATION]
  flowwatch-history withdraw -db FILE -until TIME

ingest stores windows until its input ends. report prints totals, gaps and freshness as JSON.
expire deletes data that is past its retention, or will be within the lead. ingest does this every minute.
check fails if anything in the file is past its retention, or will be within the margin.
withdraw deletes everything that ended by TIME and keeps it out. Use it only on a fresh restored copy
that nothing else uses. It cannot check that.`

func ingest(ctx context.Context, args []string, in io.Reader) error {
	f := flag.NewFlagSet("ingest", flag.ExitOnError)
	db := f.String("db", "", "history file, created if missing")
	source := f.String("source", "", "opaque alias of the exporter: 32 lowercase hex digits")
	retain := f.Duration("retain", 0, "delete windows this long after they end: 1h to 720h")
	limit := f.Int("max-windows", 50000, "windows to keep per source; the oldest go first")
	f.Parse(args)
	if f.NArg() > 0 || *db == "" {
		return errors.New(usage)
	}
	if err := summary.CheckSource(*source); err != nil {
		return err
	}
	s, err := summary.Create(*db, summary.Policy{Retention: *retain, MaxWindows: *limit})
	if err != nil {
		return err
	}
	defer s.Close()
	rep, err := summary.Ingester{Store: s, Source: *source, Log: log.New(os.Stderr, "", 0)}.Run(ctx, in)
	fmt.Fprintf(os.Stderr, "lines=%d stored=%d", rep.Lines, rep.Added)
	for _, r := range summary.Reasons {
		if n := rep.Problems[r]; n > 0 {
			fmt.Fprintf(os.Stderr, " %s=%d", r, n)
		}
	}
	if rep.Unsaved > 0 {
		fmt.Fprintf(os.Stderr, " unsaved=%d", rep.Unsaved)
	}
	fmt.Fprintln(os.Stderr)
	return err
}

func stamp(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t.UTC().Format(time.RFC3339Nano)
}

func report(ctx context.Context, args []string, out io.Writer) error {
	f := flag.NewFlagSet("report", flag.ExitOnError)
	db := f.String("db", "", "history file")
	source := f.String("source", "", "opaque alias of the exporter")
	last := f.Duration("last", 24*time.Hour, "how far back to look: at most 720h")
	f.Parse(args)
	if f.NArg() > 0 || *db == "" {
		return errors.New(usage)
	}
	s, err := summary.Open(*db)
	if err != nil {
		return err
	}
	defer s.Close()
	to := time.Now().UTC()
	from := to.Add(-*last)
	r, err := s.Read(ctx, *source, from, to)
	if err != nil {
		return err
	}
	st, err := s.Status(ctx, *source)
	if err != nil {
		return err
	}
	type object = map[string]any
	gaps := []object{}
	for _, g := range r.Gaps {
		gaps = append(gaps, object{"start_utc": stamp(g.Start), "end_utc": stamp(g.End), "reason": g.Reason})
	}
	totals := map[string]string{} // text, because a sum can exceed what JSON readers hold exactly
	for k, n := range r.Totals() {
		totals[k] = n.String()
	}
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	return enc.Encode(object{
		"range":           object{"from_utc": stamp(from), "to_utc": stamp(to)},
		"windows":         len(r.Windows),
		"covered_seconds": r.CoveredSeconds(),
		"overlap_seconds": r.Overlap.Seconds(),
		"totals":          totals,
		"gaps":            gaps,
		"status": object{"state": st.State, "stored_windows": st.Windows, "oldest_window_start_utc": stamp(st.Oldest),
			"newest_window_end_utc": stamp(st.Newest), "last_receipt_utc": stamp(st.LastReceipt),
			"lag_seconds": st.Lag.Seconds(), "stale_after_seconds": st.StaleAfter.Seconds(), "problems": st.Problems},
	})
}

func expire(ctx context.Context, args []string) error {
	f := flag.NewFlagSet("expire", flag.ExitOnError)
	db := f.String("db", "", "history file")
	lead := f.Duration("lead", 0, "also delete what expires this soon: at most half the retention")
	f.Parse(args)
	if f.NArg() > 0 || *db == "" {
		return errors.New(usage)
	}
	s, err := summary.Open(*db)
	if err != nil {
		return fmt.Errorf("cleanup failed: %w", err)
	}
	defer s.Close()
	n, err := s.Clean(ctx, *lead)
	if err != nil {
		return fmt.Errorf("cleanup failed: %w", err)
	}
	fmt.Fprintf(os.Stderr, "deleted=%d\n", n)
	return nil
}

func check(ctx context.Context, args []string) error {
	f := flag.NewFlagSet("check", flag.ExitOnError)
	db := f.String("db", "", "history file")
	margin := f.Duration("margin", 0, "time that must be left before the oldest data expires")
	f.Parse(args)
	if f.NArg() > 0 || *db == "" || *margin < 0 {
		return errors.New(usage)
	}
	s, err := summary.Open(*db)
	if err != nil {
		return fmt.Errorf("check failed: %w", err)
	}
	defer s.Close()
	t, err := s.Deadline(ctx)
	switch left := time.Until(t); {
	case err != nil:
		return fmt.Errorf("check failed: %w", err)
	case t.IsZero():
		fmt.Fprintln(os.Stderr, "ok: nothing is stored")
	case left <= 0:
		return fmt.Errorf("retention exceeded: data should have been deleted by %s", stamp(t))
	case left < *margin:
		return fmt.Errorf("cleanup is behind: data must be deleted by %s", stamp(t))
	default:
		fmt.Fprintf(os.Stderr, "ok: the oldest data must be deleted by %s\n", stamp(t))
	}
	return nil
}

func withdraw(ctx context.Context, args []string) error {
	f := flag.NewFlagSet("withdraw", flag.ExitOnError)
	db := f.String("db", "", "history file: a fresh restored copy that nothing else uses, which is not checked")
	until := f.String("until", "", "delete windows that ended at or before this time, such as 2026-12-01T12:00:00Z; not in the future")
	f.Parse(args)
	if f.NArg() > 0 || *db == "" || *until == "" {
		return errors.New(usage)
	}
	t, err := time.Parse(time.RFC3339Nano, *until)
	if err != nil {
		return errors.New("withdraw failed: -until must be a time such as 2026-12-01T12:00:00Z")
	}
	mark, n, err := summary.Withdraw(ctx, *db, t)
	if err != nil {
		return fmt.Errorf("withdraw failed: %w", err)
	}
	fmt.Fprintf(os.Stderr, "deleted=%d expired_until=%s\n", n, stamp(mark))
	return nil
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	err := errors.New(usage)
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "ingest":
			err = ingest(ctx, os.Args[2:], os.Stdin)
		case "report":
			err = report(ctx, os.Args[2:], os.Stdout)
		case "expire":
			err = expire(ctx, os.Args[2:])
		case "check":
			err = check(ctx, os.Args[2:])
		case "withdraw":
			err = withdraw(ctx, os.Args[2:])
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
