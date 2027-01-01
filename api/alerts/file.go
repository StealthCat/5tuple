package alerts

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	inbox "github.com/StealthCat/FlowWatch/features/alerts"
	"github.com/gofrs/flock"
)

// file is the saved alert state. One process owns it, from open to close.
// The names PATH.lock and PATH.staging are reserved for it. No other file is ever touched.
type file struct {
	path string
	lock *flock.Flock

	// What the state file must still be: the one that was read or written last, unchanged.
	held    *os.File // keeps its identity from being used again
	info    os.FileInfo
	size    int64
	changed time.Time

	// Replaced in tests.
	create  func(name string) (*os.File, error)
	syncDir func(string) error
}

// claim takes the lock without waiting. The directory must already be safe.
func claim(path string) (*file, error) {
	if err := checkDir(path); err != nil {
		return nil, err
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
	f := &file{path: path, lock: lock, create: create, syncDir: syncDir}
	if err := f.clean(); err != nil {
		f.close()
		return nil, err
	}
	return f, nil
}

func create(name string) (*os.File, error) {
	return os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
}

func checkDir(path string) error {
	dir, err := os.Lstat(filepath.Dir(path))
	if err != nil {
		return inbox.StateError(inbox.StateMissing)
	}
	if !dir.IsDir() || !private(dir, 0o022) {
		return inbox.StateError(inbox.StateUnsafe)
	}
	return nil
}

func (f *file) staging() string { return f.path + ".staging" }

// clean removes the partly written copy that a crash can leave behind. Only the owner of the lock writes it.
func (f *file) clean() error {
	info, err := os.Lstat(f.staging())
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil || !info.Mode().IsRegular() || !private(info, 0o077) {
		return inbox.StateError(inbox.StateUnsafe) // not ours, so it stays
	}
	if os.Remove(f.staging()) != nil {
		return inbox.StateError(inbox.StateUnwritable)
	}
	return nil
}

func (f *file) close() {
	f.release()
	f.lock.Close()
}

func (f *file) release() {
	if f.held != nil {
		f.held.Close()
		f.held = nil
	}
}

// expect remembers which file is the state from now on.
func (f *file) expect(h *os.File) error {
	info, err := h.Stat()
	if err != nil {
		h.Close()
		return err
	}
	f.release()
	f.info, f.size, f.changed = info, info.Size(), info.ModTime()
	if pins {
		f.held = h
		return nil
	}
	return h.Close()
}

// check reports a state file that is no longer the expected one. Nothing may then be written over it.
func (f *file) check() error {
	if err := checkDir(f.path); err != nil {
		return err
	}
	info, err := os.Lstat(f.path)
	if errors.Is(err, fs.ErrNotExist) {
		return inbox.StateError(inbox.StateMissing)
	}
	if err != nil || !info.Mode().IsRegular() || !private(info, 0o077) {
		return inbox.StateError(inbox.StateUnsafe)
	}
	if f.info == nil || !os.SameFile(f.info, info) || info.Size() != f.size || !info.ModTime().Equal(f.changed) {
		return inbox.StateError(inbox.StateReplaced)
	}
	return nil
}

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
	if after, err := h.Stat(); err != nil || !os.SameFile(before, after) {
		h.Close()
		return nil, inbox.StateError(inbox.StateUnsafe)
	}
	b, err := io.ReadAll(io.LimitReader(h, inbox.MaxState+1))
	if err != nil {
		h.Close()
		return nil, inbox.StateError(inbox.StateDamaged)
	}
	if f.expect(h) != nil {
		return nil, inbox.StateError(inbox.StateDamaged)
	}
	return b, nil
}

// stage writes b to the reserved place, readable by the owner only, and waits for the disk.
// It closes the file again, because Windows does not rename an open one.
func (f *file) stage(b []byte) (os.FileInfo, error) {
	if err := f.clean(); err != nil {
		return nil, err
	}
	h, err := f.create(f.staging())
	if err != nil {
		return nil, err
	}
	if _, err = h.Write(b); err == nil {
		err = h.Sync()
	}
	info, e := h.Stat()
	if e = errors.Join(e, h.Close()); err == nil {
		err = e
	}
	if err != nil {
		os.Remove(f.staging())
		return nil, err
	}
	return info, nil
}

// save replaces the expected file in one step. After a crash the path holds either the old or the new state.
// A StateError means that no later save may be tried. Any other error means that nothing changed.
func (f *file) save(b []byte) error {
	if err := f.check(); err != nil {
		return err
	}
	staged, err := f.stage(b)
	if err != nil {
		return err
	}
	return f.replace(staged)
}

// replace puts the staged copy in place. Writing it can take a while, so this looks at the old file again.
func (f *file) replace(staged os.FileInfo) error {
	err := f.check()
	if err == nil {
		err = os.Rename(f.staging(), f.path)
	}
	if err != nil {
		os.Remove(f.staging())
		return err
	}
	// From here on the path holds the new state.
	h, err := os.Open(f.path)
	if err != nil || f.expect(h) != nil {
		return inbox.StateError(inbox.StateUnconfirmed)
	}
	if !os.SameFile(staged, f.info) || f.size != staged.Size() || !f.changed.Equal(staged.ModTime()) {
		return inbox.StateError(inbox.StateReplaced) // someone else was faster
	}
	if f.syncDir(filepath.Dir(f.path)) != nil {
		return inbox.StateError(inbox.StateUnconfirmed)
	}
	return nil
}

// Create makes an empty state at path. It never replaces anything.
func Create(path string) error {
	f, err := claim(path)
	if err != nil {
		return err
	}
	defer f.close()
	if _, err := f.stage(inbox.EmptyState()); err != nil {
		return err
	}
	defer os.Remove(f.staging())
	if err := os.Link(f.staging(), path); errors.Is(err, fs.ErrExist) { // unlike a rename, this fails if the file exists
		return errors.New("the file exists already")
	} else if err != nil {
		return err
	}
	if f.syncDir(filepath.Dir(path)) != nil {
		return errors.New("the file was created, but the disk did not confirm it")
	}
	return nil
}
