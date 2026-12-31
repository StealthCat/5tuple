// Command flowwatch-accounts creates the first admin and recovers access. Run
// it on the host as the user that owns the accounts file.
package main

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/StealthCat/FlowWatch/api/auth"
	"golang.org/x/term"
)

const usage = `usage: flowwatch-accounts bootstrap|recover -file PATH -name NAME

bootstrap  create the first admin, only if there are no accounts
recover    set a new password, enable the account and make it an admin

The password is asked for, or read from the first line of standard input.
`

func main() {
	if err := run(os.Args[1:], os.Stdin, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string, in *os.File, out io.Writer) error {
	if len(args) == 0 {
		return errors.New(usage)
	}
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	flags.SetOutput(out)
	file := flags.String("file", "", "accounts file")
	name := flags.String("name", "", "account name")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	accounts := auth.OpenAccounts(*file)
	action := accounts.Bootstrap
	switch args[0] {
	case "bootstrap":
	case "recover":
		action = accounts.Recover
	default:
		return errors.New(usage)
	}
	if *file == "" || *name == "" || flags.NArg() > 0 {
		return errors.New(usage)
	}
	password, err := readPassword(in, out)
	if err != nil {
		return err
	}
	if _, err := action(*name, password); err != nil {
		return err
	}
	fmt.Fprintln(out, "done")
	return nil
}

func readPassword(in *os.File, out io.Writer) (string, error) {
	if !term.IsTerminal(int(in.Fd())) {
		line, err := bufio.NewReader(io.LimitReader(in, 4096)).ReadString('\n')
		if err != nil && err != io.EOF {
			return "", errors.New("cannot read the password")
		}
		return strings.TrimRight(line, "\r\n"), nil
	}
	var typed [2]string
	for i, prompt := range []string{"New password: ", "Again: "} {
		fmt.Fprint(out, prompt)
		b, err := term.ReadPassword(int(in.Fd()))
		fmt.Fprintln(out)
		if err != nil {
			return "", errors.New("cannot read the password")
		}
		typed[i] = string(b)
	}
	if typed[0] != typed[1] {
		return "", errors.New("the passwords differ")
	}
	return typed[0], nil
}
