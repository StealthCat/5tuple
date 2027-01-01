package main

import (
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestInit(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "alerts.json")
	for _, args := range [][]string{nil, {"init"}, {"reset", "-state", path}, {"init", "-state", path, "more"}} {
		if run(args, io.Discard) == nil {
			t.Fatal(args)
		}
	}
	if err := run([]string{"init", "-state", path}, io.Discard); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil || len(before) == 0 {
		t.Fatal(err)
	}
	if run([]string{"init", "-state", path}, io.Discard) == nil {
		t.Fatal("replaced a state")
	}
}
