//go:build linux

package main

import (
	"bytes"
	"errors"
	"os"
	"strconv"
	"syscall"
	"time"
	"unsafe"
)

var errPipe = errors.New("the pipe is missing, is not a pipe, or cannot be used")

// pipe is a named pipe that is open both ways, so neither side ends when the other restarts.
type pipe struct{ fd int }

func openPipe(path string) (*pipe, error) {
	fd, err := syscall.Open(path, syscall.O_RDWR|syscall.O_NONBLOCK|syscall.O_CLOEXEC|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, errPipe
	}
	var st syscall.Stat_t
	if syscall.Fstat(fd, &st) != nil || st.Mode&syscall.S_IFMT != syscall.S_IFIFO {
		syscall.Close(fd)
		return nil, errPipe
	}
	return &pipe{fd}, nil
}

func (p *pipe) close() { syscall.Close(p.fd) }

func (p *pipe) unread() (int, error) {
	var n int32
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, uintptr(p.fd), syscall.TIOCINQ, uintptr(unsafe.Pointer(&n))); e != 0 {
		return 0, errPipe
	}
	return int(n), nil
}

func (p *pipe) write(b []byte) (int, error) {
	for {
		switch n, err := syscall.Write(p.fd, b); err {
		case nil:
			return n, nil
		case syscall.EINTR:
		case syscall.EAGAIN:
			return 0, nil
		default:
			return 0, errPipe
		}
	}
}

func (p *pipe) drain() ([]byte, error) {
	var all []byte
	buf := make([]byte, 64<<10)
	for {
		n, err := syscall.Read(p.fd, buf)
		switch {
		case err == syscall.EINTR:
		case err == syscall.EAGAIN || err == nil && n == 0:
			return all, nil
		case err != nil:
			return nil, errPipe
		default:
			all = append(all, buf[:n]...)
		}
	}
}

// read makes the pipe if needed and replaces this process with a program that has it as standard input.
func read(path string, args []string) error {
	old := syscall.Umask(0o007)
	err := syscall.Mkfifo(path, 0o660)
	syscall.Umask(old)
	if err != nil && err != syscall.EEXIST {
		return errPipe
	}
	p, err := openPipe(path)
	if err != nil {
		return err
	}
	if syscall.SetNonblock(p.fd, false) != nil || syscall.Dup3(p.fd, 0, 0) != nil {
		return errPipe
	}
	syscall.Umask(0o077)
	return become(args)
}

// become returns only if it fails.
func become(args []string) error {
	syscall.Exec(args[0], args, os.Environ())
	return errors.New("cannot start the program")
}

// checkPipe fails if what is in the pipe is not read for a while.
func checkPipe(path string, patience time.Duration) error {
	p, err := openPipe(path)
	if err != nil {
		return err
	}
	defer p.close()
	for end := time.Now().Add(patience); ; time.Sleep(50 * time.Millisecond) {
		n, err := p.unread()
		if err != nil || n == 0 {
			return err
		}
		if time.Now().After(end) {
			return errors.New("a window is waiting and nobody reads it")
		}
	}
}

// checkSocket looks for a listening socket without connecting to it. A file left by a killed program is not one.
func checkSocket(table, path string) error {
	b, err := os.ReadFile(table)
	if err != nil {
		return errors.New("cannot list sockets")
	}
	const accepts = 0x10000
	for line := range bytes.Lines(b) {
		f := bytes.Fields(line) // Num RefCount Protocol Flags Type St Inode Path
		if len(f) == 8 && string(f[7]) == path {
			if flags, err := strconv.ParseUint(string(f[3]), 16, 32); err == nil && flags&accepts != 0 {
				return nil
			}
		}
	}
	return errors.New("nothing is listening yet")
}
