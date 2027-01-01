package main

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// socket is a listening Unix socket that only its owner and one group can reach.
type socket struct {
	listener *net.UnixListener
	path     string
	file     os.FileInfo
	lock     *os.File
}

func owned(info os.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == os.Geteuid()
}

// private reports whether the socket is still the one created, with mode 0660, this
// user as its owner and the directory's group.
func private(now, created, dir os.FileInfo) bool {
	return os.SameFile(now, created) && now.Mode() == os.ModeSocket|0o660 && owned(now) &&
		now.Sys().(*syscall.Stat_t).Gid == dir.Sys().(*syscall.Stat_t).Gid
}

// openSocket creates the socket. It replaces a leftover of its own, and nothing else.
// Errors never contain the path.
func openSocket(path string) (_ *socket, err error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return nil, errors.New("-socket must be a plain absolute path")
	}
	dir := filepath.Dir(path)
	if real, err := filepath.EvalSymlinks(dir); err != nil || real != dir {
		return nil, errors.New("the socket's directory must exist, without symbolic links in its path")
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0o750 || !owned(info) {
		return nil, errors.New("the socket's directory must belong to this user and have mode 0750")
	}

	// The lock ends with the process, however that ends. The file stays, because
	// removing it could let two writers hold locks on different files.
	lock, err := os.OpenFile(path+".lock", os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0o600)
	if err != nil {
		return nil, errors.New("cannot open the socket's lock file")
	}
	s := &socket{path: path, lock: lock}
	defer func() {
		if err != nil {
			s.remove()
			lock.Close()
		}
	}()
	if info, err := lock.Stat(); err != nil || !info.Mode().IsRegular() || !owned(info) {
		return nil, errors.New("the socket's lock file is not a file of this user")
	}
	if syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		return nil, errors.New("another writer uses this socket")
	}

	if old, err := os.Lstat(path); err == nil {
		if old.Mode().Type() != os.ModeSocket || !owned(old) {
			return nil, errors.New("the socket's path is taken by something else")
		}
		conn, err := net.DialTimeout("unix", path, time.Second)
		if err == nil {
			conn.Close()
		}
		if !errors.Is(err, syscall.ECONNREFUSED) {
			return nil, errors.New("another program listens on this socket")
		}
		if os.Remove(path) != nil {
			return nil, errors.New("cannot remove the old socket")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, errors.New("cannot check the socket's path")
	}

	// Go's own Listen has no choice of backlog.
	failed := errors.New("cannot create the socket")
	fd, err := syscall.Socket(syscall.AF_UNIX, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC|syscall.SOCK_NONBLOCK, 0)
	if err != nil {
		return nil, failed
	}
	f := os.NewFile(uintptr(fd), "socket")
	defer f.Close()             // FileListener makes its own copy
	old := syscall.Umask(0o117) // so that it starts as 0660
	err = syscall.Bind(fd, &syscall.SockaddrUnix{Name: path})
	syscall.Umask(old)
	if err != nil {
		return nil, failed
	}
	if s.file, err = os.Lstat(path); err != nil {
		return nil, failed
	}
	if os.Lchown(path, -1, int(info.Sys().(*syscall.Stat_t).Gid)) != nil {
		return nil, errors.New("cannot give the socket to its directory's group")
	}
	// An ACL of the directory, for example, could have given others access.
	if now, err := os.Lstat(path); err != nil || !private(now, s.file, info) {
		return nil, errors.New("the socket did not get the expected owner, group and mode")
	}
	if syscall.Listen(fd, backlog) != nil {
		return nil, failed
	}
	l, err := net.FileListener(f)
	if err != nil {
		return nil, failed
	}
	s.listener = l.(*net.UnixListener)
	return s, nil
}

// remove deletes the socket's path if it is still this socket.
func (s *socket) remove() {
	if s.file == nil {
		return
	}
	if now, err := os.Lstat(s.path); err == nil && os.SameFile(now, s.file) {
		_ = os.Remove(s.path)
	}
	s.file = nil
}

func (s *socket) close() {
	s.remove()
	s.listener.Close()
	s.lock.Close()
}

// peerClosed reports whether the other end will send nothing more. Data it sent before
// can still be read. It is also true once this end is closed: reading is over then.
func peerClosed(conn *net.UnixConn) (closed bool) {
	raw, err := conn.SyscallConn()
	if err != nil {
		return true
	}
	err = raw.Control(func(fd uintptr) {
		poll, err := syscall.EpollCreate1(syscall.EPOLL_CLOEXEC)
		if err != nil {
			return
		}
		defer syscall.Close(poll)
		if syscall.EpollCtl(poll, syscall.EPOLL_CTL_ADD, int(fd), &syscall.EpollEvent{Events: syscall.EPOLLRDHUP}) != nil {
			return
		}
		events := make([]syscall.EpollEvent, 1)
		n, _ := syscall.EpollWait(poll, events, 0)
		closed = n == 1 && events[0].Events&(syscall.EPOLLRDHUP|syscall.EPOLLHUP) != 0
	})
	return closed || err != nil
}
