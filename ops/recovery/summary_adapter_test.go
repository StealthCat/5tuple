package recovery

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Hand-selected oracle from #219. Keep octets as decimal text: even a
// single input exceeds MaxInt64 and the sum exceeds MaxUint64.
type historyImage struct {
	Policy            []int64
	Windows, Problems [][]string
	Totals            []string
}

func imageAt(c, mark time.Time) (historyImage, error) {
	a, b := strings.Repeat("a", 32), strings.Repeat("b", 32)
	ns := func(sec int) string { return strconv.FormatInt(c.Add(time.Duration(sec)*time.Second).UnixNano(), 10) }
	img := historyImage{Policy: []int64{1, int64(24 * time.Hour), 100, mark.UnixNano()}, Windows: [][]string{}, Problems: [][]string{}}
	for _, r := range []struct {
		source                    string
		offset, duration, records int
		octets                    string
	}{
		{a, -12060, 1, 11, "1100"}, {a, -60, 1, 13, "1300"}, {b, 0, 1, 17, "1700"},
		{a, 1, 2, 19, "9223372036854775809"}, {b, 2, 1, 23, "9223372036854775811"},
		{a, 540, 1, 12, "1200"}, {b, 540, 1, 0, "0"},
	} {
		if c.Add(time.Duration(r.offset) * time.Second).After(mark) {
			counts := fmt.Sprintf("%[1]d 0 0 0 0 0 %[1]d %[1]d 0 0 0 0 %[2]s", r.records, r.octets)
			img.Windows = append(img.Windows, []string{r.source, ns(r.offset), ns(r.offset - r.duration), fmt.Sprintf("%d.0", r.duration), counts})
		}
	}
	for _, r := range []struct {
		source        string
		offset        int
		reason, count string
	}{
		{a, -60, "duplicate", "2"}, {b, 0, "invalid_count", "3"}, {a, 60, "conflict", "5"}, {b, 120, "expired", "7"},
	} {
		if c.Add(time.Duration(r.offset) * time.Second).After(mark) {
			img.Problems = append(img.Problems, []string{r.source, ns(r.offset), r.reason, r.count})
		}
	}
	switch mark.Sub(c) {
	case -25*time.Hour + 99*time.Minute:
		img.Totals = []string{"95", "18446744073709556920", "17"}
	case 0:
		img.Totals = []string{"54", "18446744073709552820", "12"}
	case time.Second:
		img.Totals = []string{"35", "9223372036854777011", "12"}
	case 2 * time.Second:
		img.Totals = []string{"12", "1200", "12"}
	case time.Minute:
		img.Totals = []string{"12", "1200", "7"}
	case 9 * time.Minute:
		img.Totals = []string{"0", "0", "0"}
	default:
		return historyImage{}, refused
	}
	return img, nil
}

// Creation is separate from the read-only evidence probe. Only the fixture
// generator receives a new path under t.TempDir, never a user database.
const createHistory = `
import json,sys,sqlite3,pathlib
p=pathlib.Path(sys.argv[1])
p.touch(mode=0o600,exist_ok=False)
db=sqlite3.connect(p)
x=json.loads(sys.argv[2])
db.executescript("""
CREATE TABLE policy(id INTEGER PRIMARY KEY CHECK(id=1),retention_ns INTEGER NOT NULL,max_windows INTEGER NOT NULL,floor_ns INTEGER NOT NULL);
CREATE TABLE windows(source TEXT NOT NULL,end_ns INTEGER NOT NULL,start_ns INTEGER NOT NULL,seconds REAL NOT NULL,counts TEXT NOT NULL,PRIMARY KEY(source,end_ns)) WITHOUT ROWID;
CREATE INDEX windows_start ON windows(source,start_ns);
CREATE TABLE problems(source TEXT NOT NULL,minute_ns INTEGER NOT NULL,reason TEXT NOT NULL,count INTEGER NOT NULL,PRIMARY KEY(source,minute_ns,reason)) WITHOUT ROWID;
PRAGMA user_version=2;
""")
db.execute("INSERT INTO policy VALUES(?,?,?,?)",x["Policy"])
db.executemany("INSERT INTO windows VALUES(?,?,?,?,?)",x["Windows"])
db.executemany("INSERT INTO problems VALUES(?,?,?,?)",x["Problems"])
db.commit()
db.close()
`

const inspectHistory = `
import sys,json,sqlite3,pathlib
db=sqlite3.connect(pathlib.Path(sys.argv[1]).as_uri()+"?mode=ro&immutable=1",uri=True)
db.execute("PRAGMA query_only=ON")
db.execute("PRAGMA trusted_schema=OFF")
if db.execute("PRAGMA user_version").fetchone()!=(2,):sys.exit(1)
p,=db.execute("SELECT id,retention_ns,max_windows,floor_ns FROM policy")
w=list(db.execute("SELECT source,end_ns,start_ns,seconds,counts FROM windows ORDER BY end_ns,source LIMIT 8"))
q=list(db.execute("SELECT source,minute_ns,reason,count FROM problems ORDER BY minute_ns,source,reason LIMIT 5"))
db.close()
totals=[sum(int(row[4].split()[i]) for row in w) for i in [6,12]]
totals.append(sum(row[3] for row in q))
def rows(rs):return [list(map(str,r)) for r in rs]
sys.stdout.buffer.write(json.dumps(dict(Policy=p,Windows=rows(w),Problems=rows(q),Totals=list(map(str,totals))),separators=(",",":")).encode()+b"\n")
`

func verifyImage(raw []byte, c, mark time.Time) (int, error) {
	expected, e := imageAt(c, mark)
	if e != nil {
		return 0, refused
	}
	want, e := json.Marshal(expected)
	if e != nil || !bytes.Equal(raw, append(want, '\n')) {
		return 0, refused
	}
	return len(expected.Windows), nil
}

func inspectWith(python string, c time.Time) func(context.Context, string, time.Time) (int, error) {
	return func(ctx context.Context, path string, mark time.Time) (int, error) {
		if _, err := historyBytes(path); err != nil {
			return 0, refused
		}
		out, diag, err := runSummaryTool(ctx, python, "-I", "-c", inspectHistory, path)
		if err != nil {
			return 0, err
		}
		if len(diag) != 0 {
			return 0, refused
		}
		return verifyImage(out, c, mark)
	}
}

func TestSummaryEvidence(t *testing.T) {
	var output = boundedOutput{limit: 2}
	if _, err := io.Copy(&output, strings.NewReader("overflow")); err == nil || output.buf.Len() != 0 {
		t.Fatal("accepted oversized evidence")
	}
	c := time.Unix(1800000000, 0).UTC()
	for _, d := range []time.Duration{0, time.Second, 2 * time.Second, time.Minute, 9 * time.Minute} {
		mark := c.Add(d)
		img, e := imageAt(c, mark)
		must(t, e)
		if _, err := verifyImage(append(encode(t, img), '\n'), c, mark); err != nil {
			t.Fatal(err)
		}
	}
	for _, fault := range []string{"missing", "policy", "cap", "floor", "zero", "start", "source", "counts", "retained", "problem", "sum"} {
		t.Run(fault, func(t *testing.T) {
			x, _ := imageAt(c, c)
			switch fault {
			case "missing":
				x.Windows = nil
			case "policy":
				x.Policy[1]++
			case "cap":
				x.Policy[2]++
			case "floor":
				x.Policy[3]--
			case "zero":
				x.Windows = x.Windows[:3]
			case "start":
				x.Windows[0][2] = x.Windows[0][1]
			case "source":
				x.Windows[0][0] = x.Windows[1][0]
			case "counts":
				x.Windows[0][4] = x.Windows[1][4]
			case "retained":
				x.Windows = append(x.Windows, x.Windows[0])
			case "problem":
				x.Problems = x.Problems[:1]
			case "sum":
				x.Totals[1] = "0"
			}
			if _, err := verifyImage(append(encode(t, x), '\n'), c, c); err == nil {
				t.Fatal("accepted altered evidence")
			}
		})
	}
}

// Hold a transaction only on the synthetic working copy. A reader permits
// writes to start but prevents the helper from committing its journal.
func holdHistory(t *testing.T, python, path, mode string) func() {
	t.Helper()
	const hold = `
import sys,sqlite3,pathlib
db=sqlite3.connect(pathlib.Path(sys.argv[1]).as_uri()+"?mode=rw",uri=True)
db.execute("BEGIN IMMEDIATE" if sys.argv[2]=="writer" else "BEGIN")
db.execute("SELECT * FROM policy").fetchall()
sys.stdout.buffer.write(b"R")
sys.stdout.flush()
sys.stdin.buffer.read(1)
db.rollback()
db.close()
`
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	cmd := exec.CommandContext(ctx, python, "-I", "-c", hold, path, mode)
	cmd.Env = []string{}
	input, err := cmd.StdinPipe()
	must(t, err)
	output, err := cmd.StdoutPipe()
	must(t, err)
	if err = cmd.Start(); err != nil {
		cancel()
		t.Fatal(err)
	}
	stop := func() {
		input.Close()
		err := cmd.Wait()
		cancel()
		must(t, err)
	}
	var b [1]byte
	if _, err = io.ReadFull(output, b[:]); err != nil || b[0] != 'R' {
		stop()
		t.Fatal("fixture lock not acquired")
	}
	return stop
}

// Required acceptance explicitly supplies both absolute paths. The root
// package suite never discovers, builds or downloads another module.
func TestSummaryAdapterAcceptance(t *testing.T) {
	helper, python := os.Getenv("FLOWWATCH_HISTORY_TEST_BIN"), os.Getenv("FLOWWATCH_PYTHON_TEST_BIN")
	if os.Getenv("FLOWWATCH_SUMMARY_ACCEPTANCE") == "" && helper == "" && python == "" {
		t.Skip("explicit synthetic summary acceptance not requested")
	}
	for _, tool := range []string{helper, python} {
		if !filepath.IsAbs(tool) {
			t.Fatal("both explicit local tools are required")
		}
	}
	f := sample(t)
	f.now = f.now.Add(-24 * time.Hour)
	c := f.now.Add(-99 * time.Minute)
	originalMark := f.now.Add(-25 * time.Hour)
	initial, e := imageAt(c, originalMark)
	must(t, e)
	m := Manifest{f.cp.Identity, f.now.Add(-time.Hour).Format(time.RFC3339), 86400, 30 * 86400, []HourlyLimit{}, []Row{}}
	for _, w := range initial.Windows {
		end, err := strconv.ParseInt(w[1], 10, 64)
		must(t, err)
		records, err := strconv.ParseUint(strings.Fields(w[4])[6], 10, 64)
		must(t, err)
		m.Rows = append(m.Rows, Row{"summary", w[0], time.Unix(0, end).UTC().Format(time.RFC3339), records})
	}
	f.data = encode(t, m)
	f.cp.Manifest = digest(f.data)
	write(t, f.backup, f.data)
	f.pair(t, f.event("summary", "retention", "", 3600, 40), "failed")
	f.pair(t, f.event("summary", "retention", "", 86400, 39), "complete")
	checkpoint := load(t, f.trust)
	for _, name := range []string{
		"exact", "later", "catch-up", "late-current", "late-evidence", "drift", "bad-policy",
		"cancel", "journal", "false-success", "overdelete", "missing", "duplicate", "future",
		"bad-count", "wrong-mark", "changed-current", "replaced", "unconfirmed",
		"writer", "interrupted", "stale-seal", "changed-copy", "late-cancel", "ambiguous", "bad-retention", "alias",
	} {
		t.Run(name, func(t *testing.T) {
			root, in := targetLab(t, f)
			dir := filepath.Join(root, "history")
			neighbor := dir + "-backup"
			write(t, neighbor, []byte("neighbor"))
			backup := filepath.Join(t.TempDir(), "synthetic #1.sqlite")
			mark := originalMark
			if name == "later" {
				mark = c.Add(2 * time.Second)
			}
			img, e := imageAt(c, mark)
			must(t, e)
			if name == "bad-policy" {
				img.Policy[2]++
			}
			if name == "bad-retention" {
				img.Policy[1] = int64(time.Hour)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			_, _, e = runSummaryTool(ctx, python, "-I", "-c", createHistory, backup, string(encode(t, img)))
			must(t, e)
			source := load(t, backup)
			t.Cleanup(func() {
				if !bytes.Equal(load(t, backup), source) || !bytes.Equal(load(t, f.trust), checkpoint) || string(load(t, neighbor)) != "neighbor" {
					t.Error("source, CURRENT or neighbor changed")
				}
			})
			now := f.now
			if name == "catch-up" || name == "late-current" || name == "late-evidence" || name == "drift" {
				now = c.Add(24*time.Hour + 900*time.Millisecond)
			}
			in.clock = func() time.Time { return now }
			invocations := 0
			sealed := func() bool { _, err := os.Lstat(filepath.Join(dir, ".verified")); return err == nil }
			cur := in.current
			in.current = func() (Checkpoint, error) {
				cp, err := cur()
				if name == "late-current" && sealed() {
					now = c.Add(24*time.Hour + 1100*time.Millisecond)
				}
				if name == "changed-current" && invocations > 0 {
					cp.Revision++
				}
				if name == "stale-seal" && sealed() {
					cp.Revision++
				}
				return cp, err
			}
			probe := inspectWith(python, c)
			inspect := func(ctx context.Context, path string, floor time.Time) (int, error) {
				n, err := probe(ctx, path, floor)
				if name == "alias" && invocations == 0 {
					must(t, os.Remove(path))
					must(t, os.Link(backup, path))
				}
				if sealed() {
					switch name {
					case "changed-copy":
						write(t, path, []byte("changed after inspection"))
					case "late-cancel":
						cancel()
					case "ambiguous":
						write(t, filepath.Join(dir, ".owner"), []byte("uncertain"))
					}
				}
				if name == "late-evidence" && sealed() {
					now = c.Add(24*time.Hour + 1100*time.Millisecond)
				}
				return n, err
			}
			real := historyWithdrawal(helper)
			withdraw := func(ctx context.Context, path string, until time.Time) ([]byte, error) {
				invocations++
				// The oracle fixes the request independently of replay. A later
				// existing mark changes the result, never the requested cutoff.
				want := c.Add(time.Duration(invocations-1) * time.Second)
				if !until.Equal(want) {
					t.Fatalf("requested %v, want %v", until, want)
				}
				switch name {
				case "writer":
					defer holdHistory(t, python, path, "writer")()
					line, err := real(ctx, path, until)
					if err == nil {
						t.Fatal("helper ignored held writer")
					}
					return line, err
				case "interrupted":
					defer holdHistory(t, python, path, "reader")()
					done := make(chan error, 1)
					go func() { _, err := real(ctx, path, until); done <- err }()
					for {
						if st, e := os.Stat(path + "-journal"); e == nil && st.Size() > 0 {
							break
						}
						select {
						case <-done:
							t.Fatal("helper exited before journal appeared")
						case <-time.After(5 * time.Millisecond):
						}
					}
					cancel()
					if err := <-done; err == nil {
						t.Fatal("cancelled helper succeeded")
					}
					if st, e := os.Stat(path + "-journal"); e != nil || st.Size() == 0 {
						t.Fatal("missing interrupted journal")
					}
					return nil, refused
				case "false-success":
					return []byte("deleted=3 expired_until=" + until.Format(time.RFC3339Nano) + "\n"), nil
				case "overdelete":
					until = until.Add(2 * time.Second)
				case "unconfirmed":
					return nil, adapterActive
				case "cancel":
					cancel()
				}
				line, err := real(ctx, path, until)
				if err != nil {
					return nil, err
				}
				switch name {
				case "catch-up", "drift":
					if invocations == 1 {
						now = now.Add(200 * time.Millisecond)
					} else if name == "drift" {
						now = now.Add(time.Second)
					}
				case "journal":
					write(t, path+"-journal", []byte("interrupted"))
				case "missing":
					return nil, nil
				case "duplicate":
					return append(line, line...), nil
				case "future":
					return []byte("deleted=3 expired_until=" + now.Add(time.Hour).Format(time.RFC3339) + "\n"), nil
				case "bad-count":
					return bytes.Replace(line, []byte("deleted=3"), []byte("deleted=2"), 1), nil
				case "wrong-mark":
					return bytes.Replace(line, []byte("expired_until="), []byte("expired_until=bad"), 1), nil
				case "replaced":
					must(t, os.Rename(dir, dir+".aside"))
					must(t, os.Mkdir(dir, 0700))
					write(t, path, []byte("foreign"))
				}
				return line, nil
			}
			trial := summaryTrial{in, backup, f.trust, digest(source), mark, inspect, withdraw}
			times, err := trial.run(ctx, root, "history")
			t.Logf("helper boundary timings %v", times)
			calls := 1
			if name == "bad-policy" || name == "bad-retention" || name == "alias" {
				calls = 0
			}
			if name == "catch-up" || name == "drift" {
				calls = 2
			}
			if len(times) != calls || invocations != calls {
				t.Fatalf("expected %d passes, got %d (%v)", calls, invocations, err)
			}
			if _, e := reserveTarget(root, "history"); e == nil {
				t.Fatal("attempt not spent")
			}
			switch name {
			case "exact", "later", "catch-up":
				must(t, err)
				if !sealed() {
					t.Fatal("no provisional seal")
				}
				expected := map[string]time.Time{"exact": c, "later": c.Add(2 * time.Second), "catch-up": c.Add(time.Second)}[name]
				n, e := probe(ctx, filepath.Join(dir, "history"), expected)
				must(t, e)
				if n != map[string]int{"exact": 4, "later": 2, "catch-up": 3}[name] {
					t.Fatal("wrong retained window count")
				}
			case "late-current", "late-evidence", "stale-seal", "changed-copy", "late-cancel", "ambiguous":
				if err == nil || !sealed() {
					t.Fatal("expected stale seal to be isolated")
				}
			case "replaced":
				if !errors.Is(err, discardFailed) || string(load(t, filepath.Join(dir, "history"))) != "foreign" {
					t.Fatal("foreign target changed")
				}
			case "unconfirmed":
				if !errors.Is(err, discardFailed) {
					t.Fatal("expected isolation")
				}
				load(t, filepath.Join(dir, "history"))
				must(t, discardInterrupted(root, "history"))
			default:
				if err == nil {
					t.Fatal("accepted planted failure")
				}
				noCopy(t, dir)
				must(t, discardInterrupted(root, "history"))
				must(t, discardInterrupted(root, "history"))
			}
		})
	}
}
