package main

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"syscall"
)

const socketsSupported = true

var errSink = errors.New("flow sink unavailable or not private")

// dialSink connects to the sink's Unix socket. Other users must not be able to
// reach or replace it, and the process answering must run as its owner.
func dialSink(path string) (net.Conn, error) {
	dir, err := os.Stat(filepath.Dir(path))
	if err != nil || dir.Mode().Perm()&0o002 != 0 {
		return nil, errSink
	}
	info, err := os.Lstat(path)
	if err != nil || info.Mode().Type() != os.ModeSocket || info.Mode().Perm()&0o007 != 0 {
		return nil, errSink
	}
	owner, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return nil, errSink
	}
	conn, err := net.DialTimeout("unix", path, sinkTimeout)
	if err != nil {
		return nil, errSink
	}
	raw, err := conn.(*net.UnixConn).SyscallConn()
	if err == nil {
		var peer *syscall.Ucred
		var optErr error
		err = raw.Control(func(fd uintptr) {
			peer, optErr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
		})
		if err == nil && optErr == nil && peer.Uid == owner.Uid {
			return conn, nil
		}
	}
	conn.Close()
	return nil, errSink
}
