package read

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const recordToken = "synthetic-local-token"

const grantFixture = `{"version":1,"state":"enabled","revision":1798735491000000001,"enabled_since_ms":1700000000000,"withdrawn_at_ms":0,"token":"` + recordToken + `"}` + "\n"

func TestGrantFields(t *testing.T) {
	replace := func(old, new string) string { return strings.Replace(grantFixture, old, new, 1) }
	const key = "1798735491000000001"
	for _, tc := range []struct{ name, data string }{
		{"empty", ""}, {"truncated", grantFixture[:len(grantFixture)-1]},
		{"noncanonical", replace(`"state":`, `"state": `)},
		{"negative withdrawal", replace(`"withdrawn_at_ms":0`, `"withdrawn_at_ms":-1`)},
		{"trailing", grantFixture + " null"}, {"multiple", grantFixture + grantFixture},
		{"unknown", replace(`"version"`, `"ignored":0,"version"`)},
		{"wrong case", replace("version", "Version")},
		{"duplicate", replace(`"state"`, `"state":"off","state"`)},
		{"escaped duplicate", replace(`"state"`, `"st\u0061te":"off","state"`)},
		{"missing zero", replace(`"withdrawn_at_ms":0,`, "")},
		{"null", replace(`"withdrawn_at_ms":0`, `"withdrawn_at_ms":null`)},
		{"invalid version", replace(`"version":1`, `"version":2`)},
		{"invalid state", replace("enabled", "ENABLED")},
		{"zero", replace(key, "0")}, {"negative", replace(key, "-1")},
		{"quoted", replace(key, `"1"`)}, {"float", replace(key, "1.0")}, {"exponent", replace(key, "1e1")},
		{"overflow", replace(key, "18446744073709551616")},
		{"missing time", replace("1700000000000", "0")},
		{"withdrawn", replace(`"withdrawn_at_ms":0`, `"withdrawn_at_ms":1700000000001`)},
		{"empty token", replace(recordToken, "")}, {"damaged token", replace(recordToken, "\xff")},
	} {
		if rev, err := grantRevision([]byte(tc.data)); err != unavailable || rev != 0 {
			t.Error(tc.name)
		}
	}
	if rev, err := grantRevision([]byte(replace(key, "18446744073709551615"))); err != nil || rev != ^uint64(0) {
		t.Fatal("unsigned revision lost precision")
	}
}

func TestGrantReplacement(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "detail.json")
	check := RecordRevision(dir)
	denied := func(check DetailRevision) {
		t.Helper()
		if rev, err := check(t.Context()); err != unavailable || rev != 0 {
			t.Fatal("unverified grant")
		}
	}
	denied(RecordRevision(""))
	denied(RecordRevision("."))
	denied(check)
	write := func(data string) {
		t.Helper()
		next := filepath.Join(dir, "next")
		must(t, os.WriteFile(next, []byte(data), 0600))
		must(t, os.Rename(next, path))
	}
	for _, state := range []string{"changing", "withdrawn", "off"} {
		write(grantFixture)
		if rev, err := check(t.Context()); err != nil || rev != 1798735491000000001 {
			t.Fatal("lost revision")
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if rev, err := check(ctx); err == nil || rev != 0 {
			t.Fatal("cancelled check")
		}
		write(strings.Replace(grantFixture, "enabled", state, 1))
		denied(check)
		denied(RecordRevision(dir))
	}
	limit := strings.Replace(grantFixture, recordToken, strings.Repeat("x", 1024-len(grantFixture)+len(recordToken)), 1)
	write(limit)
	if _, err := check(t.Context()); err != nil {
		t.Fatal("valid 1024-byte record refused")
	}
	write(strings.Replace(limit, "xxx", "xxxx", 1))
	denied(check)
	must(t, os.Remove(path))
	denied(check)
	if runtime.GOOS != "windows" {
		target := filepath.Join(dir, "target")
		must(t, os.WriteFile(target, []byte(grantFixture), 0600))
		must(t, os.Symlink(target, path))
		denied(check)
		must(t, os.Remove(path))
	}
	must(t, os.Mkdir(path, 0700))
	denied(check)
}
