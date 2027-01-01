// Command flowwatch-api serves the private API for an isolated loopback trial.
package main

import (
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net/http"
	"net/netip"
	"os"
	"time"

	"github.com/StealthCat/FlowWatch/api/auth"
	"github.com/StealthCat/FlowWatch/api/read"
	"github.com/StealthCat/FlowWatch/services/summary"
)

func run(args []string, serve func(*http.Server, string, string) error) error {
	flags := flag.NewFlagSet("flowwatch-api", flag.ContinueOnError)
	addr := flags.String("listen", "127.0.0.1:8443", "loopback IP and port")
	cert := flags.String("cert", "", "test TLS certificate")
	key := flags.String("key", "", "test TLS private key")
	accounts := flags.String("accounts", "", "local accounts file")
	history := flags.String("history", "", "existing summary history")
	source := flags.String("source", "", "opaque 32-hex source ID")
	contracts := flags.String("contracts", "../contracts/api", "read contract directory")
	retained := flags.Duration("summary-retention", 0, "configured history retention")
	endpoint := flags.String("detail-url", "", "optional disposable loopback ClickHouse endpoint")
	raw := flags.Duration("detail-retention", 0, "configured whole-hour raw retention")
	timeout := flags.Duration("timeout", 5*time.Second, "query timeout")
	if err := flags.Parse(args); err != nil {
		return err
	}
	a, err := netip.ParseAddrPort(*addr)
	if err != nil || !a.Addr().IsLoopback() || a.Port() == 0 || *cert == "" || *key == "" || *accounts == "" || *history == "" || flags.NArg() != 0 {
		return errors.New("expected loopback listener, TLS files, accounts and history")
	}
	store, err := summary.Open(*history)
	if err != nil {
		return errors.New("cannot open history")
	}
	defer store.Close()
	cfg := read.Config{Contracts: *contracts, History: store, Source: *source, SummaryRetention: *retained, Timeout: *timeout}
	local := auth.Config{Origin: "https://" + a.String(), Accounts: auth.OpenAccounts(*accounts), Log: slog.Default()}
	if *endpoint != "" {
		cfg.Detail, err = read.NewClickHouse(*endpoint, os.Getenv("FLOWWATCH_READ_USER"), os.Getenv("FLOWWATCH_READ_PASSWORD"), *raw)
		if err != nil {
			return errors.New("invalid detail configuration")
		}
		local.Enabled = []auth.Permission{auth.ReadDetail}
	}
	cfg.Auth, err = auth.New(local)
	if err != nil {
		return errors.New("cannot initialize local sign-in")
	}
	handler, err := read.New(cfg)
	if err != nil {
		return errors.New("cannot initialize read service")
	}
	server := http.Server{Addr: a.String(), Handler: handler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second,
		WriteTimeout: 45 * time.Second, IdleTimeout: time.Minute, MaxHeaderBytes: 16 << 10,
		TLSConfig: &tls.Config{MinVersion: tls.VersionTLS12}, ErrorLog: log.New(io.Discard, "", 0)}
	if err := serve(&server, *cert, *key); err != nil {
		return errors.New("loopback TLS server stopped")
	}
	return nil
}

func main() {
	if err := run(os.Args[1:], (*http.Server).ListenAndServeTLS); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
