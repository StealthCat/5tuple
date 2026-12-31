package main

import (
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSinkSocket(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "TEST-ONLY-16.sock")
	refused := func(why string) {
		t.Helper()
		conn, err := dialSink(path)
		if err == nil {
			conn.Close()
			t.Fatal("connected: ", why)
		}
		if err != errSink {
			t.Fatal(err) // must not contain the path
		}
	}
	refused("absent")
	os.WriteFile(path, nil, 0o600)
	refused("regular file")
	os.Remove(path)
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	os.Chmod(path, 0o666)
	refused("open to others")
	os.Chmod(path, 0o660)
	os.Chmod(dir, 0o777)
	refused("replaceable by others")
	os.Chmod(dir, 0o700)
	if os.Getuid() == 0 {
		os.Chown(path, 65531, 65531)
		refused("answered by another user")
		os.Chown(path, 0, 0)
	}

	s := &testSink{}
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			s.accept(conn, -1) // the refused connection comes first
		}
	}()
	o := newFlowOutput(testExporter, time.Hour, func() (net.Conn, error) { return dialSink(path) })
	o.start()
	for i := range 2000 {
		o.push(testRow(i))
	}
	o.close()
	if n := len(s.received()); n != 2000 || o.sent.Load() != 2000 {
		t.Fatal(n, o.sent.Load())
	}
}
