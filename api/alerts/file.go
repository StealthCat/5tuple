package alerts

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	inbox "github.com/StealthCat/FlowWatch/features/alerts"
	"github.com/gofrs/flock"
)

// file is the saved alert state. One process owns it, from open to close.
type file struct {
	path string
	lock *flock.Flock
}

// claim takes the lock without waiting. The directory must already be safe.
func claim(path string) (*file, error) {
	dir, err := os.Lstat(filepath.Dir(path))
	if err != nil {
		return nil, inbox.StateError(inbox.StateMissing)
	}
	if !dir.IsDir() || !private(dir, 0o022) {
		return nil, inbox.StateError(inbox.StateUnsafe)
	}
	if info, err := os.Lstat(path + ".lock"); err == nil && !info.Mode().IsRegular() {
		return nil, inbox.StateError(inbox.StateUnsafe)
	}
	lock := flock.New(path+".lock", flock.SetPermissions(0o600))
	if ok, err := lock.TryLock(); err != nil {
		return nil, inbox.StateError(inbox.StateUnwritable)
	} else if !ok {
		return nil, inbox.StateError(inbox.StateInUse)
	}
	f := &file{path, lock}
	// A crash can leave a partly written copy behind. It holds evidence, and only the owner of the lock writes them.
	list, _ := os.ReadDir(filepath.Dir(path))
	for _, x := range list {
		if strings.HasPrefix(x.Name(), f.prefix()) && x.Type().IsRegular() {
			os.Remove(filepath.Join(filepath.Dir(path), x.Name()))
		}
	}
	return f, nil
}

func (f *file) prefix() string { return "." + filepath.Base(f.path) + "-tmp-" }

func (f *file) close() { f.lock.Close() }

// read returns what was saved last. It never creates anything.
func (f *file) read() ([]byte, error) {
	before, err := os.Lstat(f.path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, inbox.StateError(inbox.StateMissing)
	}
	if err != nil || !before.Mode().IsRegular() || !private(before, 0o077) {
		return nil, inbox.StateError(inbox.StateUnsafe)
	}
	h, err := os.Open(f.path)
	if err != nil {
		return nil, inbox.StateError(inbox.StateUnsafe)
	}
	defer h.Close()
	if after, err := h.Stat(); err != nil || !os.SameFile(before, after) {
		return nil, inbox.StateError(inbox.StateUnsafe)
	}
	b, err := io.ReadAll(io.LimitReader(h, inbox.MaxState+1))
	if err != nil {
		return nil, inbox.StateError(inbox.StateDamaged)
	}
	return b, nil
}

// temp writes b next to the state file, readable by the owner only, and waits for the disk.
func (f *file) temp(b []byte) (name string, err error) {
	tmp, err := os.CreateTemp(filepath.Dir(f.path), f.prefix()+"*") // mode 0600
	if err != nil {
		return "", err
	}
	_, err = io.Copy(tmp, bytes.NewReader(b))
	if err == nil {
		err = tmp.Sync()
	}
	if e := tmp.Close(); err == nil {
		err = e
	}
	if err != nil {
		os.Remove(tmp.Name())
	}
	return tmp.Name(), err
}

// save replaces the file in one step. After a crash it holds either the old or the new state.
func (f *file) save(b []byte) error {
	name, err := f.temp(b)
	if err != nil {
		return err
	}
	if err := os.Rename(name, f.path); err != nil {
		os.Remove(name)
		return err
	}
	return syncDir(filepath.Dir(f.path))
}

// Create makes an empty state at path. It never replaces anything.
func Create(path string) error {
	f, err := claim(path)
	if err != nil {
		return err
	}
	defer f.close()
	name, err := f.temp(inbox.EmptyState())
	if err != nil {
		return err
	}
	defer os.Remove(name)
	if err := os.Link(name, path); err != nil { // unlike a rename, this fails if the file exists
		return err
	}
	return syncDir(filepath.Dir(path))
}
