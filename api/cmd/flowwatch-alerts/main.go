// Command flowwatch-alerts creates the alert state file. Run it once, as the user that runs the API.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/StealthCat/FlowWatch/api/alerts"
)

const usage = `usage: flowwatch-alerts init -state PATH

init  create an empty alert state. It never replaces a file

If a state was lost, a new one starts without the old alerts, snoozes and limits.
`

func main() {
	if err := run(os.Args[1:], os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string, out io.Writer) error {
	if len(args) == 0 || args[0] != "init" {
		return errors.New(usage)
	}
	flags := flag.NewFlagSet("init", flag.ContinueOnError)
	flags.SetOutput(out)
	state := flags.String("state", "", "alert state file")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if *state == "" || flags.NArg() > 0 {
		return errors.New(usage)
	}
	if err := alerts.Create(*state); err != nil {
		return fmt.Errorf("cannot create the alert state: %w", err)
	}
	fmt.Fprintln(out, "done")
	return nil
}
