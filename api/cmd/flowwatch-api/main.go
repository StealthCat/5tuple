// Command flowwatch-api serves the private API for isolated trials.
package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net/http"
	"os"
	"time"

	"github.com/StealthCat/FlowWatch/api/alerts"
	"github.com/StealthCat/FlowWatch/api/auth"
	"github.com/StealthCat/FlowWatch/api/read"
	"github.com/StealthCat/FlowWatch/services/summary"
)

func run(args []string, serve func(*http.Server, string, string) error) error {
	return runWithRevision(args, serve, nil)
}

func runWithRevision(args []string, serve func(*http.Server, string, string) error, revision read.DetailRevision) error {
	flags := flag.NewFlagSet("flowwatch-api", flag.ContinueOnError)
	addr := flags.String("listen", "127.0.0.1:8443", "loopback or private IP and port")
	origin := flags.String("origin", "", "exact browser HTTPS origin for the trusted proxy")
	proxy := flags.String("proxy", "", "one trusted proxy IP")
	cert := flags.String("cert", "", "test TLS certificate")
	key := flags.String("key", "", "test TLS private key")
	accounts := flags.String("accounts", "", "local accounts file")
	history := flags.String("history", "", "existing summary history")
	source := flags.String("source", "", "opaque 32-hex source ID")
	contracts := flags.String("contracts", "../contracts/api", "read contract directory")
	retained := flags.Duration("summary-retention", 0, "configured history retention")
	endpoint := flags.String("detail-url", "", "optional private HTTPS or loopback HTTP ClickHouse endpoint")
	ca := flags.String("detail-ca", "", "trusted PEM CA file for ClickHouse HTTPS")
	raw := flags.Duration("detail-retention", 0, "configured whole-hour raw retention")
	timeout := flags.Duration("timeout", 5*time.Second, "query timeout")
	saved := flags.Bool("saved-views", false, "enable private in-memory saved views with detail reads")
	rules := flags.String("alert-rules", "", "optional alert rules file, together with -alert-state")
	state := flags.String("alert-state", "", "alert state file made by flowwatch-alerts init")
	if err := flags.Parse(args); err != nil {
		return err
	}
	a, browserOrigin, trusted, err := network(*addr, *origin, *proxy)
	if err != nil {
		return err
	}
	if *cert == "" || *key == "" || *accounts == "" || *history == "" || flags.NArg() != 0 {
		return errors.New("expected TLS files, accounts and history")
	}
	if (*rules == "") != (*state == "") {
		return errors.New("alerts need both -alert-rules and -alert-state")
	}
	store, err := summary.Open(*history)
	if err != nil {
		return errors.New("cannot open history")
	}
	defer store.Close()
	cfg := read.Config{Contracts: *contracts, History: store, Source: *source, SummaryRetention: *retained, Timeout: *timeout}
	local := auth.Config{Origin: browserOrigin, Proxy: trusted, Accounts: auth.OpenAccounts(*accounts), Log: slog.Default()}
	cfg.Detail, err = detail(*endpoint, *ca, *raw)
	if err != nil {
		return errDetail
	}
	if cfg.Detail != nil {
		cfg.Detail.Revision = revision
		local.Enabled = []auth.Permission{auth.ReadDetail}
	}
	if *saved {
		if cfg.Detail == nil {
			return errors.New("saved views require detail reads")
		}
		stop, err := registerViews(&cfg, &local, *raw)
		if err != nil {
			return err
		}
		defer stop()
	}
	cfg.Auth, err = auth.New(local)
	if err != nil {
		return errors.New("cannot initialize local sign-in")
	}
	var inbox *alerts.Unit
	if *rules != "" {
		inbox, err = alerts.Open(alerts.Options{Auth: cfg.Auth, History: *history, Source: *source, Retention: *retained, Timeout: *timeout,
			Rules: *rules, State: *state, Log: slog.Default()})
		if err != nil {
			return err // a fixed text
		}
		defer inbox.Close()
		cfg.Routes = append(cfg.Routes, inbox.Register)
	}
	handler, err := read.New(cfg)
	if err != nil {
		return errors.New("cannot initialize read service")
	}
	server := http.Server{Addr: a.String(), Handler: proxyOnly(handler, browserOrigin, trusted), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second,
		WriteTimeout: 45 * time.Second, IdleTimeout: time.Minute, MaxHeaderBytes: 16 << 10,
		TLSConfig: &tls.Config{MinVersion: tls.VersionTLS12}, ErrorLog: log.New(io.Discard, "", 0)}
	if inbox != nil {
		ctx, stop := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { inbox.Run(ctx); close(done) }()
		defer func() { stop(); <-done }() // before the files close
	}
	if err := serve(&server, *cert, *key); err != nil {
		return errors.New("TLS server stopped")
	}
	return nil
}

func main() {
	if err := run(os.Args[1:], (*http.Server).ListenAndServeTLS); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
