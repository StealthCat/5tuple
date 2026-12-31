package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"os/signal"
	"syscall"
	"time"
)

func address(key string) (netip.Addr, error) {
	a, err := netip.ParseAddr(os.Getenv(key))
	if err != nil || !a.Is4() || !(a.IsLoopback() || a.IsPrivate()) {
		return netip.Addr{}, fmt.Errorf("%s must be a private or loopback IPv4 literal", key)
	}
	return a, nil
}

func run(ctx context.Context) error {
	bind, err := address("FLOWWATCH_BIND")
	if err != nil {
		return err
	}
	exporter, err := address("FLOWWATCH_EXPORTER")
	if err != nil {
		return err
	}
	interval, err := time.ParseDuration(os.Getenv("FLOWWATCH_INTERVAL"))
	if err != nil || interval < time.Second || interval > time.Hour {
		return errors.New("FLOWWATCH_INTERVAL must be between 1s and 1h")
	}
	sock, err := net.ListenUDP("udp4", net.UDPAddrFromAddrPort(netip.AddrPortFrom(bind, 2055)))
	if err != nil {
		return errors.New("cannot bind UDP 2055, check local address and port availability")
	}
	defer sock.Close()
	flows, err := flowOutputFromEnv()
	if err != nil {
		// The summary path does not depend on it.
		fmt.Fprintln(os.Stderr, "flow output disabled:", err)
	}
	if flows != nil {
		flows.start()
		defer func() {
			flows.close()
			flows.report(os.Stderr)
		}()
	}
	return collect(ctx, sock, exporter, interval, os.Stdout, flows)
}

func collect(ctx context.Context, sock *net.UDPConn, exporter netip.Addr, interval time.Duration, w io.Writer, flows *flowOutput) error {
	stop := context.AfterFunc(ctx, func() { sock.Close() })
	defer stop()
	enc := json.NewEncoder(w)
	c := collector{exporter: exporter, flows: flows}
	buf := make([]byte, 65535)
	start := time.Now()
	for {
		deadline := start.Add(interval)
		if err := sock.SetReadDeadline(deadline); err != nil && ctx.Err() == nil {
			return errors.New("cannot set UDP deadline")
		}
		for ctx.Err() == nil && time.Now().Before(deadline) {
			n, src, err := sock.ReadFromUDPAddrPort(buf)
			if err != nil {
				if ctx.Err() != nil || errors.Is(err, os.ErrDeadlineExceeded) {
					break
				}
				return errors.New("UDP read failed")
			}
			c.receive(buf[:n], src, time.Now())
		}
		end := time.Now()
		c.templates.expire(end)
		c.window.Schema = 1
		c.window.End = end.UTC()
		c.window.Seconds = end.Sub(start).Seconds()
		if err := enc.Encode(c.window); err != nil {
			return errors.New("summary output failed")
		}
		if ctx.Err() != nil {
			return nil
		}
		if flows != nil {
			flows.report(os.Stderr)
		}
		start = end
		c.window = summary{}
	}
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
