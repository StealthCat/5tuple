//go:build linux

// Command flowwatch-relay connects the collector to the summary history inside the private stack.
// It keeps a slow or frozen history from stopping the collector. See ../README.md.
package main

import (
	"errors"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"
)

var errUsage = errors.New(`usage:
  flowwatch-relay run PIPE PROGRAM [ARG...]    start PROGRAM and pass its output lines to PIPE
  flowwatch-relay read PIPE PROGRAM [ARG...]   become PROGRAM, with PIPE as its input
  flowwatch-relay opted-in PROGRAM [ARG...]    become PROGRAM only if both detail switches are on
  flowwatch-relay check-pipe PIPE [PROGRAM [ARG...]]
                                               fail if nobody reads PIPE, else become PROGRAM
  flowwatch-relay check-socket SOCKET          fail if nothing listens on SOCKET here; never connects
  flowwatch-relay check-udp ADDRESS:PORT       fail if no process of this container has that UDP port
  flowwatch-relay check-running SECONDS        fail if this container's program started more recently`)

func main() {
	code, err := command(os.Args[1:])
	if err != nil {
		fmt.Fprintln(os.Stderr, "relay:", err)
	}
	os.Exit(code)
}

func command(args []string) (int, error) {
	code, err := 1, errUsage
	switch {
	case len(args) >= 3 && args[0] == "run":
		signals := make(chan os.Signal, 1)
		signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
		return run(defaults, args[1], args[2:], signals, log.New(os.Stderr, "", 0))
	case len(args) >= 3 && args[0] == "read":
		err = read(args[1], args[2:])
	case len(args) >= 2 && args[0] == "opted-in":
		for _, name := range []string{"FLOWWATCH_FLOW_OUTPUT", "FLOWWATCH_DETAIL_STORAGE"} {
			if os.Getenv(name) != "on" {
				return 1, errors.New("refused: " + name + " is not on")
			}
		}
		err = become(args[1:])
	case len(args) >= 2 && args[0] == "check-pipe":
		if err = checkPipe(args[1], 2*time.Second); err == nil && len(args) > 2 {
			err = become(args[2:])
		}
	case len(args) == 2 && args[0] == "check-socket":
		err = checkSocket("/proc/net/unix", args[1])
	case len(args) == 2 && args[0] == "check-udp":
		err = checkUDP("/proc/net/udp", "/proc", args[1])
	case len(args) == 2 && args[0] == "check-running":
		err = checkRunning("/proc", args[1])
	}
	if err == nil {
		code = 0
	}
	return code, err
}
