package recovery

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"
)

func targetLab(t *testing.T, f *fixture) (string, targetInputs) {
	t.Helper()
	root := t.TempDir()
	must(t, os.Chmod(root, 0700))
	return root, targetInputs{f.data, load(t, f.changes), func() (Checkpoint, error) {
		raw, err := read(f.trust)
		if err != nil {
			return Checkpoint{}, err
		}
		var cp Checkpoint
		err = decode(raw, &cp)
		return cp, err
	}, func() time.Time { return f.now }}
}

func noCopy(t *testing.T, dir string) {
	t.Helper()
	if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("working copy remains")
	}
}

func noAdapter(t *testing.T) summaryAdapter {
	return func(context.Context, string, time.Time) (time.Time, error) {
		t.Error("unexpected adapter call")
		return time.Time{}, refused
	}
}

func fakeCopy(t *testing.T, dir string) {
	t.Helper()
	for _, name := range []string{"history", "history-journal", "history-wal", "history-shm"} {
		write(t, filepath.Join(dir, name), []byte("synthetic"))
	}
}

func TestTargetPreflight(t *testing.T) {
	for _, name := range []string{"summary", "both", "incomplete", "bad-scope", "stale", "truncated", "expired", "missing-history"} {
		t.Run(name, func(t *testing.T) {
			f := sample(t)
			f.pair(t, f.event("summary", "retention", "", 3600, 40), "complete")
			older := f.cp
			if name == "summary" || name == "both" {
				f.pair(t, f.event(name, "remove_gateway", "a", 0, 30), "failed")
				f.pair(t, f.event(name, "add_gateway", "a", 0, 20), "complete")
			} else if name == "incomplete" {
				f.add(t, f.event("detail", "disable", "", 0, 30))
			} else {
				f.pair(t, f.event("detail", "disable", "", 0, 30), "complete")
			}
			root, in := targetLab(t, f)
			switch name {
			case "bad-scope":
				in.journal = bytes.ReplaceAll(in.journal, []byte(`"detail"`), []byte(`"unknown"`))
				f.cp.Changes = digest(in.journal)
			case "stale":
				f.cp = older
			case "truncated":
				in.journal = in.journal[:len(in.journal)-1]
				f.cp.Changes = digest(in.journal)
			case "expired":
				f.now = f.now.Add(7 * 24 * time.Hour)
			case "missing-history":
				in.manifest = bytes.Replace(in.manifest, []byte(`"detail_history":[],`), nil, 1)
				f.cp.Manifest = digest(in.manifest)
			}
			f.publish(t)
			if in.stageSummary(context.Background(), root, "bad", noAdapter(t)) != refused {
				t.Fatal("invalid preflight accepted")
			}
			noCopy(t, filepath.Join(root, "bad"))
			if _, err := reserveTarget(root, "bad"); err == nil {
				t.Fatal("preflight failure not spent")
			}
		})
	}
}

func TestTargetFloor(t *testing.T) {
	for _, name := range []string{"equal", "later", "earlier", "no-report", "future", "disabled", "failure", "cancel", "checkpoint", "clock-back", "expired"} {
		t.Run(name, func(t *testing.T) {
			f := sample(t)
			f.pair(t, f.event("summary", "retention", "", 3600, 40), "failed")
			f.pair(t, f.event("summary", "retention", "", 86400, 39), "complete")
			f.pair(t, f.event("detail", "remove_gateway", "a", 0, 30), "complete")
			want := f.now.Add(-99 * time.Minute)
			if name == "disabled" {
				f.pair(t, f.event("both", "disable", "", 0, 20), "failed")
				f.pair(t, f.event("both", "enable", "", 0, 15), "complete")
				want = f.now.Add(-20 * time.Minute)
			}
			root, in := targetLab(t, f)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			called := 0
			err := in.stageSummary(ctx, root, "trial", func(_ context.Context, dir string, until time.Time) (time.Time, error) {
				called++
				if !until.Equal(want) {
					t.Fatalf("floor %v, want %v", until, want)
				}
				info, err := os.Lstat(dir)
				must(t, err)
				if !info.IsDir() || runtime.GOOS != "windows" && info.Mode().Perm() != 0700 {
					t.Fatal("working directory not private")
				}
				fakeCopy(t, dir)
				switch name {
				case "later":
					return until.Add(time.Minute), nil
				case "earlier":
					return until.Add(-time.Second), nil
				case "no-report":
					return time.Time{}, nil
				case "future":
					return f.now.Add(time.Second), nil
				case "failure":
					return until, errors.New("uncertain commit")
				case "cancel":
					cancel()
				case "checkpoint":
					f.cp.Revision++
					f.publish(t)
				case "clock-back":
					f.now = f.now.Add(-time.Second)
				case "expired":
					f.now = f.now.Add(7 * 24 * time.Hour)
				}
				return until, nil
			})
			if called != 1 {
				t.Fatal("expected exactly one adapter call")
			}
			dir := filepath.Join(root, "trial")
			switch name {
			case "equal", "later", "disabled":
				must(t, err)
				load(t, filepath.Join(dir, "history"))
			default:
				if err != refused {
					t.Fatalf("expected refusal with successful cleanup, got %v", err)
				}
				noCopy(t, dir)
			}
			if in.stageSummary(context.Background(), root, "trial", noAdapter(t)) != refused {
				t.Fatal("reused attempt")
			}
		})
	}
}

func TestTargetCatchUp(t *testing.T) {
	for _, tc := range []struct {
		name  string
		delay time.Duration
		calls int
		ok    bool
	}{
		{"cross-second", 500 * time.Millisecond, 2, true},
		{"slow", 5 * time.Second, 2, true},
		{"already-later", 5 * time.Second, 1, true},
		{"moving", 5 * time.Second, 2, false},
		{"short-first", 5 * time.Second, 1, false},
		{"short-second", 5 * time.Second, 2, false},
		{"uncertain-first", 5 * time.Second, 1, false},
		{"uncertain-second", 5 * time.Second, 2, false},
		{"checkpoint", 5 * time.Second, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := sample(t)
			root, in := targetLab(t, f)
			f.now = f.now.Add(750 * time.Millisecond)
			calls := 0
			dir := filepath.Join(root, "trial")
			err := in.stageSummary(context.Background(), root, "trial", func(_ context.Context, path string, until time.Time) (time.Time, error) {
				calls++
				if calls > 2 || path != dir || !until.Equal(f.now.Truncate(time.Second).Add(-24*time.Hour)) {
					t.Fatal("extra pass, different copy or speculative cutoff")
				}
				if calls == 1 {
					fakeCopy(t, path)
					f.now = f.now.Add(tc.delay)
					switch tc.name {
					case "already-later":
						return until.Add(tc.delay), nil
					case "short-first":
						return until.Add(-time.Nanosecond), nil
					case "uncertain-first":
						return until, refused
					case "checkpoint":
						f.cp.Revision++
						f.publish(t)
					}
				} else {
					load(t, filepath.Join(path, "history"))
					switch tc.name {
					case "moving":
						f.now = f.now.Add(time.Second)
					case "short-second":
						return until.Add(-time.Nanosecond), nil
					case "uncertain-second":
						return until, refused
					}
				}
				return until, nil
			})
			if calls != tc.calls || (err == nil) != tc.ok {
				t.Fatalf("calls=%d err=%v", calls, err)
			}
			if tc.ok {
				load(t, filepath.Join(dir, ".verified"))
			} else {
				noCopy(t, dir)
			}
			if _, err := reserveTarget(root, "trial"); err == nil {
				t.Fatal("attempt reusable")
			}
		})
	}
}

func TestTargetExclusive(t *testing.T) {
	f := sample(t)
	root, in := targetLab(t, f)
	ctx := context.Background()
	entered, release := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- in.stageSummary(ctx, root, "busy", func(_ context.Context, dir string, until time.Time) (time.Time, error) {
			close(entered)
			<-release
			return until, nil
		})
	}()
	select {
	case <-entered:
	case err := <-done:
		t.Fatalf("did not enter adapter: %v", err)
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if in.stageSummary(ctx, root, "busy", noAdapter(t)) != refused {
				t.Error("competing attempt accepted")
			}
		}()
	}
	wg.Wait()
	close(release)
	must(t, <-done)
	if _, err := reserveTarget(root, "busy"); err == nil {
		t.Fatal("reused successful attempt")
	}
}

func TestTargetRestart(t *testing.T) {
	// Terminate a child inside the adapter so even deferred cleanup is lost.
	if root := os.Getenv("FLOWWATCH_TEST_TARGET_EXIT"); root != "" {
		cwd, err := os.Getwd()
		must(t, err)
		if cwd != root || string(load(t, filepath.Join(root, ".fixture"))) != "interruption test" {
			t.Fatal("missing isolated child fixture")
		}
		now := time.Now().UTC().Truncate(time.Second)
		m := Manifest{Identity: Identity{1, "source-a", "backup-a", 0}, Captured: now.Format(time.RFC3339), Summary: 86400, Detail: 30 * 86400, History: []HourlyLimit{}, Rows: []Row{}}
		raw := encode(t, m)
		cp := Checkpoint{m.Identity, 0, digest(raw), digest(nil)}
		in := targetInputs{raw, nil, func() (Checkpoint, error) { return cp, nil }, func() time.Time { return now }}
		err = in.stageSummary(context.Background(), root, "lost", func(_ context.Context, dir string, until time.Time) (time.Time, error) {
			fakeCopy(t, dir)
			os.Exit(17)
			return until, nil
		})
		t.Fatalf("unexpected return from crash fixture: %v", err)
	}
	f := sample(t)
	root, in := targetLab(t, f)
	exe, err := os.Executable()
	must(t, err)
	write(t, filepath.Join(root, ".fixture"), []byte("interruption test"))
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "-test.run=^TestTargetRestart$")
	cmd.Dir = root
	cmd.Env = []string{"FLOWWATCH_TEST_TARGET_EXIT=" + root}
	var exit *exec.ExitError
	if !errors.As(cmd.Run(), &exit) || exit.ExitCode() != 17 {
		t.Fatal("child did not exit inside the adapter")
	}
	attempt, err := reserveTarget(root, "neighbor")
	must(t, err)
	must(t, attempt.create())
	fakeCopy(t, attempt.path)
	lost, neighbor := filepath.Join(root, "lost"), filepath.Join(root, "neighbor")
	if in.stageSummary(context.Background(), root, "lost", noAdapter(t)) != refused {
		t.Fatal("resumed uncertain copy")
	}
	// Neither a retry nor a swapped working directory authorizes cleanup.
	load(t, filepath.Join(lost, "history-journal"))
	must(t, os.Rename(lost, lost+".aside"))
	must(t, os.Rename(neighbor, lost))
	if discardInterrupted(root, "lost") != discardFailed {
		t.Fatal("accepted another attempt's copy")
	}
	load(t, filepath.Join(lost, "history"))
	must(t, os.Rename(lost, neighbor))
	must(t, os.Rename(lost+".aside", lost))
	must(t, discardInterrupted(root, "lost"))
	noCopy(t, lost)
	must(t, discardInterrupted(root, "lost"))
	load(t, filepath.Join(neighbor, "history-journal"))
	if _, err := reserveTarget(root, "lost"); err == nil {
		t.Fatal("discard cleared spent state")
	}
	must(t, in.stageSummary(context.Background(), root, "fresh", func(_ context.Context, dir string, until time.Time) (time.Time, error) {
		fakeCopy(t, dir)
		return until, nil
	}))
	if discardInterrupted(root, "fresh") == nil {
		t.Fatal("discarded verified copy")
	}
	load(t, filepath.Join(root, "fresh", "history"))
}

func TestTargetPartialDiscard(t *testing.T) {
	root, _ := targetLab(t, sample(t))
	a, err := reserveTarget(root, "partial")
	must(t, err)
	must(t, a.create())
	fakeCopy(t, a.path)
	neighbor := filepath.Join(root, "neighbor")
	must(t, os.Mkdir(neighbor, 0700))
	fakeCopy(t, neighbor)
	if runtime.GOOS != "windows" {
		must(t, os.Symlink(neighbor, filepath.Join(a.path, "link")))
	}
	// Simulate interruption immediately after removing the first payload.
	err = a.discard(func(path string) error {
		must(t, os.RemoveAll(path))
		return errors.New("interrupted")
	})
	if err != discardFailed {
		t.Fatal("partial cleanup reported success")
	}
	noCopy(t, filepath.Join(a.path, "history"))
	load(t, filepath.Join(a.path, "history-journal"))
	if !a.ownsCopy() {
		t.Fatal("lost marker before journal cleanup")
	}
	must(t, discardInterrupted(root, "partial"))
	must(t, discardInterrupted(root, "partial"))
	noCopy(t, a.path)
	load(t, filepath.Join(neighbor, "history-journal"))
	if string(load(t, a.path+".spent")) != a.owner {
		t.Fatal("spent receipt changed")
	}
	if _, err := reserveTarget(root, "partial"); err == nil {
		t.Fatal("discarded name reused")
	}
}

func TestTargetDiscardRechecksOwnership(t *testing.T) {
	root, _ := targetLab(t, sample(t))
	a, err := reserveTarget(root, "partial")
	must(t, err)
	must(t, a.create())
	write(t, filepath.Join(a.path, "history"), []byte("synthetic"))
	err = a.discard(func(path string) error {
		must(t, os.Remove(path))
		write(t, filepath.Join(a.path, ".owner"), []byte("foreign"))
		return nil
	})
	if err != discardFailed || string(load(t, filepath.Join(a.path, ".owner"))) != "foreign" {
		t.Fatal("removed foreign marker")
	}
}

func TestTargetDiscardSwappedDirectory(t *testing.T) {
	root, _ := targetLab(t, sample(t))
	a, err := reserveTarget(root, "partial")
	must(t, err)
	must(t, a.create())
	fakeCopy(t, a.path)
	moves := 0
	err = a.discard(func(path string) error {
		moves++
		must(t, os.Remove(path))
		if moves == 1 {
			must(t, os.Rename(a.path, a.path+".aside"))
			must(t, os.Mkdir(a.path, 0700))
			fakeCopy(t, a.path)
		}
		return nil
	})
	if err != discardFailed || moves != 1 {
		t.Fatal("continued deletion in foreign directory")
	}
	load(t, filepath.Join(a.path, "history-journal"))
	load(t, filepath.Join(a.path+".aside", "history-journal"))
}

func TestTargetFinalChecks(t *testing.T) {
	for _, name := range []string{"cancel", "receipt", "directory", "active", "ambiguous"} {
		t.Run(name, func(t *testing.T) {
			f := sample(t)
			root, in := targetLab(t, f)
			dir := filepath.Join(root, "trial")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			current := in.current
			calls := 0
			in.current = func() (Checkpoint, error) {
				cp, err := current()
				if calls == 1 {
					switch name {
					case "cancel":
						cancel()
					case "receipt":
						write(t, dir+".spent", []byte("changed"))
					case "directory":
						// Matching marker text alone cannot identify the original directory.
						owner := load(t, filepath.Join(dir, ".owner"))
						must(t, os.Rename(dir, dir+".aside"))
						must(t, os.Mkdir(dir, 0700))
						write(t, filepath.Join(dir, ".owner"), owner)
						fakeCopy(t, dir)
					case "ambiguous":
						write(t, filepath.Join(dir, ".verified"), []byte("uncertain"))
					}
				}
				return cp, err
			}
			err := in.stageSummary(ctx, root, "trial", func(_ context.Context, path string, until time.Time) (time.Time, error) {
				calls++
				fakeCopy(t, path)
				if name == "active" {
					return until, adapterActive
				}
				return until, nil
			})
			if calls != 1 || err == nil {
				t.Fatal("sealed or repeated uncertain pass")
			}
			if name == "cancel" {
				if err != refused {
					t.Fatal("cancelled copy not discarded")
				}
				noCopy(t, dir)
			} else {
				if err != discardFailed {
					t.Fatal("ambiguity not isolated")
				}
				load(t, filepath.Join(dir, "history-journal"))
				load(t, filepath.Join(dir, ".owner"))
				if name == "active" {
					// The supervisor has now joined the simulated writer.
					must(t, discardInterrupted(root, "trial"))
					noCopy(t, dir)
				}
			}
			if _, err := reserveTarget(root, "trial"); err == nil {
				t.Fatal("attempt reused")
			}
		})
	}
}

func TestTargetRefusesExisting(t *testing.T) {
	root, in := targetLab(t, sample(t))
	existing := filepath.Join(root, "existing")
	must(t, os.Mkdir(existing, 0700))
	fakeCopy(t, existing)
	for _, name := range []string{"existing", "../existing", "."} {
		if in.stageSummary(context.Background(), root, name, noAdapter(t)) != refused {
			t.Fatal("accepted existing or invalid target")
		}
	}
	load(t, filepath.Join(existing, "history"))
	if runtime.GOOS != "windows" {
		must(t, os.Symlink(existing, filepath.Join(root, "alias")))
		if in.stageSummary(context.Background(), root, "alias", noAdapter(t)) != refused {
			t.Fatal("accepted symlink")
		}
		load(t, filepath.Join(existing, "history"))
		must(t, os.Chmod(root, 0755))
		if in.stageSummary(context.Background(), root, "open", noAdapter(t)) != refused {
			t.Fatal("accepted public parent")
		}
	}
}
