package main

import (
	"errors"
	"os"
	"syscall"
	"time"
)

// lockRecord waits for other commands. The lock ends with the process, however it ends.
func lockRecord(path string) (unlock func(), err error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, err
	}
	for began := time.Now(); ; time.Sleep(10 * time.Millisecond) {
		if err = flock(f, syscall.LOCK_EX); err != syscall.EWOULDBLOCK || time.Since(began) > lockLimit {
			break
		}
	}
	if err == syscall.EWOULDBLOCK {
		err = errors.New("another command is changing the detail record")
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return func() { f.Close() }, nil
}

// single returns a function that fails while another maintainer runs on the same record. It
// locks the folder itself, which needs no right to write and which nothing else locks. The
// lock lasts until the process ends. It says nothing about work in the database: see settle.
func (d records) single() func() error {
	var held *os.File
	return func() error {
		if held != nil {
			return nil
		}
		f, err := os.OpenFile(string(d), os.O_RDONLY|syscall.O_DIRECTORY, 0)
		if err == nil {
			if err = flock(f, syscall.LOCK_EX); err != nil {
				f.Close()
			}
		}
		if err == syscall.EWOULDBLOCK {
			err = errors.New("another maintain is running, so this one only deletes")
		}
		if err == nil {
			held = f
		}
		return err
	}
}
