//go:build !unix

package alerts

import "io/fs"

const pins = false // an open file could not be replaced

// Access rights are not checked here, like those of the accounts file. Use this for tests only.
func private(fs.FileInfo, fs.FileMode) bool { return true }

func syncDir(string) error { return nil }
