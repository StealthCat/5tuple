package main

import (
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestRun(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "accounts.json")
	try := func(input string, args ...string) error {
		t.Helper()
		in := filepath.Join(dir, "input")
		if err := os.WriteFile(in, []byte(input), 0o600); err != nil {
			t.Fatal(err)
		}
		f, err := os.Open(in)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		return run(args, f, io.Discard)
	}
	const password = "TEST-ONLY-admin-password\n"
	for _, args := range [][]string{{}, {"reset"}, {"bootstrap"}, {"bootstrap", "-file", file}, {"bootstrap", "-file", file, "-name", "root", "extra"}} {
		if try(password, args...) == nil {
			t.Fatal(args)
		}
	}
	if try("", "bootstrap", "-file", file, "-name", "root") == nil {
		t.Fatal("accepted an empty password")
	}
	if _, err := os.Stat(file); err == nil {
		t.Fatal("a failed run wrote accounts")
	}
	if err := try(password, "bootstrap", "-file", file, "-name", "root"); err != nil {
		t.Fatal(err)
	}
	if try(password, "bootstrap", "-file", file, "-name", "second") == nil {
		t.Fatal("second bootstrap succeeded")
	}
	if err := try(password, "recover", "-file", file, "-name", "root"); err != nil {
		t.Fatal(err)
	}
}
