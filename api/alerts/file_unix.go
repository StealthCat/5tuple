//go:build unix

package alerts

import (
	"io/fs"
	"os"
	"syscall"
)

// pins: an open file keeps its number, so a replacement can never pass for it.
const pins = true

// private reports whether only this account, or root, controls the file and none of the forbidden bits are set.
func private(info fs.FileInfo, forbidden fs.FileMode) bool {
	s, ok := info.Sys().(*syscall.Stat_t)
	return ok && (int(s.Uid) == os.Geteuid() || info.IsDir() && s.Uid == 0) && info.Mode().Perm()&forbidden == 0
}

func syncDir(path string) error {
	d, err := os.Open(path)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
