package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// openSocket changes the umask of the whole process for a moment. The program does that
// once, but of two tests at a time, one could keep the other's 0117. Every later build in
// a test would then fail for an ordinary user.
var oneOpens sync.Mutex

// TestMain fails if the tests leave another umask behind.
func TestMain(m *testing.M) {
	umask := func() int {
		mask := syscall.Umask(0o077)
		syscall.Umask(mask)
		return mask
	}
	before, code := umask(), m.Run()
	if umask() != before {
		fmt.Println("FAIL: the tests changed the umask")
		code = 1
	}
	os.Exit(code)
}

// socketDir returns a directory that passes the checks, and a path in it.
func socketDir(t *testing.T) string {
	t.Helper()
	base, err := os.MkdirTemp("", "fw") // t.TempDir is too long for a socket
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(base) })
	dir := filepath.Join(base, "run")
	if err := errors.Join(os.Chmod(base, 0o755), os.Mkdir(dir, 0o750), os.Chmod(dir, 0o750)); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(dir, "s")
}

// listening is a writer whose socket exists. Nothing is read before start.
type listening struct {
	*testing.T
	w    *writer
	path string
	sock *socket
	stop context.CancelFunc
	done chan error
}

func listen(t *testing.T, w *writer) *listening {
	t.Helper()
	l := &listening{T: t, w: w, path: socketDir(t), done: make(chan error, 1)}
	var err error
	oneOpens.Lock()
	l.sock, err = openSocket(l.path)
	oneOpens.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func (l *listening) start() *listening {
	var ctx context.Context
	ctx, l.stop = context.WithCancel(context.Background())
	l.Cleanup(l.stop)
	go func() { l.done <- l.w.pump(ctx, func(ctx context.Context) error { return l.w.serve(ctx, l.sock) }) }()
	return l
}

func (l *listening) dial() *net.UnixConn {
	l.Helper()
	c, err := net.Dial("unix", l.path)
	if err != nil {
		l.Fatal(err)
	}
	l.Cleanup(func() { c.Close() })
	return c.(*net.UnixConn)
}

// send makes a connection, writes to it and closes it.
func (l *listening) send(text string) {
	l.Helper()
	c := l.dial()
	if _, err := io.WriteString(c, text); err != nil {
		l.Fatal(err)
	}
	c.Close()
}

// end waits for the writer to return, and checks the counts and the socket.
func (l *listening) end() (metrics, error) {
	l.Helper()
	select {
	case err := <-l.done:
		l.w.settle()
		if _, missing := os.Lstat(l.path); !errors.Is(missing, os.ErrNotExist) {
			l.Error("the socket is still there")
		}
		checkSum(l.T, l.w.metrics())
		return l.w.metrics(), err
	case <-time.After(15 * time.Second):
		l.Fatal("still running")
		return metrics{}, nil
	}
}

type broken struct{}

func (broken) RoundTrip(*http.Request) (*http.Response, error) { return nil, errors.New("TEST-ONLY") }

// gate passes requests on once it is closed.
type gate chan struct{}

func (g gate) RoundTrip(r *http.Request) (*http.Response, error) {
	<-g
	return http.DefaultTransport.RoundTrip(r)
}

type hanging struct{}

func (hanging) RoundTrip(r *http.Request) (*http.Response, error) {
	<-r.Context().Done()
	return nil, r.Context().Err()
}

func (s *standIn) set(change func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	change()
}

func (s *standIn) storedSequences() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.Split(strings.Join(s.allSequences(), ","), ",")
}

func numbers(from, to int) (out []string) {
	for i := from; i <= to; i++ {
		out = append(out, strconv.Itoa(i))
	}
	return out
}

func (s *standIn) flows(from, to int) string {
	var b strings.Builder
	for i := from; i <= to; i++ {
		b.WriteString(deadlineFlow(i, s.now, s.now)) // the clock is at a full second
	}
	return b.String()
}

// R1 and R4: the sender reconnects and sends what was cut again. The next connection may
// wait while the last one is still being read.
func TestReconnect(t *testing.T) {
	s := startStandIn(t)
	s.insert = store
	w := s.writer(t)
	w.liveWait = time.Minute // not tested here
	l := listen(t, w).start()
	const n, each = 5000, 1000
	for from := 1; from <= n; from += each {
		next := ""
		if from+each <= n {
			next = s.flow(from+each, 0)
		}
		l.send(s.flows(from, from+each-1) + next[:len(next)/2])
	}
	waitFor(t, func() bool { return l.w.metrics().Received == n })

	first, second := l.dial(), l.dial()
	_, _ = io.WriteString(first, s.flow(n+1, 0))
	waitFor(t, func() bool { return l.w.metrics().Received == n+1 })
	_, _ = io.WriteString(second, s.flow(n+3, 0))
	time.Sleep(3 * acceptTick)
	_, _ = io.WriteString(first, s.flow(n+2, 0))
	first.Close()
	waitFor(t, func() bool { return l.w.metrics().Received == n+3 })
	second.Close()
	l.stop()
	got, err := l.end()
	if want := uint64(n/each + 2); err != nil || got.Written != n+3 || got.Connections != want || got.Unfinished != n/each-1 || got.Refused != 0 {
		t.Errorf("%v, %+v", err, got)
	}
	if !slices.Equal(s.storedSequences(), numbers(1, n+3)) {
		t.Error("rows are missing, repeated or out of order")
	}
}

// R5: one more open connection waits for a while, and others not at all. The one being
// read is never disturbed.
func TestSecondOpenConnection(t *testing.T) {
	s := startStandIn(t)
	s.insert = store
	w := s.writer(t)
	w.liveWait = time.Second
	l := listen(t, w).start()
	first := l.dial()
	_, _ = io.WriteString(first, s.flow(1, 0))
	waitFor(t, func() bool { return w.metrics().Received == 1 })
	second := l.dial()
	_, _ = io.WriteString(second, s.flow(100, 0))
	time.Sleep(2 * acceptTick)
	refused := func(c net.Conn, least, most time.Duration) {
		t.Helper()
		began := time.Now()
		_ = c.SetReadDeadline(began.Add(10 * time.Second))
		_, err := c.Read(make([]byte, 1))
		if took := time.Since(began); errors.Is(err, os.ErrDeadlineExceeded) || took < least || took > most {
			t.Errorf("closed after %s: %v", took, err)
		}
	}
	for i := range 20 { // churn of open connections
		c := l.dial()
		_, _ = io.WriteString(c, s.flow(200+i, 0))
		refused(c, 0, 500*time.Millisecond)
	}
	refused(second, 0, 1500*time.Millisecond)
	if got := w.metrics().Refused; got != 21 {
		t.Errorf("%d refused", got)
	}
	_, _ = io.WriteString(first, s.flow(2, 0))
	first.Close()
	l.send(s.flow(3, 0)) // and a new one is served as usual
	waitFor(t, func() bool { return w.metrics().Received == 3 })
	l.stop()
	if got, err := l.end(); err != nil || got.Written != 3 || got.Connections != 2 || !slices.Equal(s.storedSequences(), numbers(1, 3)) {
		t.Errorf("%v, %+v, %v", err, got, s.storedSequences())
	}
}

// S1 to S3: nothing is read for a while, and the sender gives up and reconnects again
// and again. Everything that fits is read in turn afterwards, and nothing is refused.
func TestPausedWriter(t *testing.T) {
	open := func() int {
		files, err := os.ReadDir("/proc/self/fd")
		if err != nil {
			t.Fatal(err)
		}
		return len(files)
	}
	s := startStandIn(t)
	s.insert = store
	l := listen(t, s.writer(t))
	before, sent := open(), 0
	for range 200 {
		c, err := net.Dial("unix", l.path)
		if err != nil {
			if !errors.Is(err, syscall.EAGAIN) {
				t.Fatal(err)
			}
			continue
		}
		sent++
		_, _ = io.WriteString(c, s.flow(sent, 0))
		c.Close()
	}
	if sent != backlog+1 {
		t.Errorf("%d connections fit", sent)
	}
	l.start()
	var last net.Conn
	waitFor(t, func() (ok bool) { // until there is room
		c, err := net.Dial("unix", l.path)
		last = c
		return err == nil
	})
	defer last.Close()
	_, _ = io.WriteString(last, s.flow(sent+1, 0))
	most := 0
	waitFor(t, func() bool { most = max(most, open()); return l.w.metrics().Received == uint64(sent+1) })
	if most > before+maxWaiting+20 { // the rest is for the database
		t.Errorf("%d files open, %d before", most, before)
	}
	last.Close()
	l.stop()
	if got, err := l.end(); err != nil || got.Refused != 0 || got.Written != uint64(sent+1) || !slices.Equal(s.storedSequences(), numbers(1, sent+1)) {
		t.Errorf("%v, %+v, %v", err, got, s.storedSequences())
	}
}

// S3: while one connection is read and silent, a bounded number waits behind it. Others
// cannot connect, so their sender knows that nothing was taken.
func TestWaitingConnectionsAreBounded(t *testing.T) {
	s := startStandIn(t)
	s.insert = store
	l := listen(t, s.writer(t)).start()
	first := l.dial()
	_, _ = io.WriteString(first, s.flow(1, 0))
	waitFor(t, func() bool { return l.w.metrics().Received == 1 })
	sent := 1
	for failed := 0; failed < 20 && sent < 500; { // until it has been full for a while
		c, err := net.Dial("unix", l.path)
		if err != nil {
			failed++
			time.Sleep(acceptTick / 5)
			continue
		}
		sent++
		_, _ = io.WriteString(c, s.flow(sent, 0))
		c.Close()
	}
	if want := 1 + maxWaiting + backlog + 1; sent != want {
		t.Errorf("%d connections fit, want %d", sent, want)
	}
	first.Close()
	waitFor(t, func() bool { return l.w.metrics().Received == uint64(sent) })
	l.stop()
	if got, err := l.end(); err != nil || got.Refused != 0 || !slices.Equal(s.storedSequences(), numbers(1, sent)) {
		t.Errorf("%v, %+v", err, got)
	}
}

// An unfinished row ends its connection after rowWait, and the next one is served. An
// idle connection between two rows stays open.
func TestSilentConnection(t *testing.T) {
	s := startStandIn(t)
	s.insert = store
	w := s.writer(t)
	w.rowWait = 500 * time.Millisecond
	l := listen(t, w).start()
	idle := l.dial()
	_, _ = io.WriteString(idle, s.flow(1, 0))
	time.Sleep(2 * w.rowWait)
	_, _ = io.WriteString(idle, s.flow(2, 0)+"{")
	l.send(s.flow(3, 0))
	waitFor(t, func() bool { return w.metrics().Received == 3 })
	l.stop()
	if got, err := l.end(); err != nil || got.Unfinished != 1 || got.Connections != 2 || got.Written != 3 {
		t.Errorf("%v, %+v", err, got)
	}
}

// O2 and O4: an idle writer notices that storage has ended, with the real intervals.
func TestIdleListenerStops(t *testing.T) {
	for _, c := range []struct {
		name string
		end  func(*standIn, *writer)
		want string
	}{
		{"disabled", func(s *standIn, _ *writer) { s.set(func() { s.disabled = true }) }, "disabled"},
		{"maintenance stale", func(s *standIn, _ *writer) { s.set(func() { s.lastRun = maintenanceLimit + time.Second }) }, "maintenance"},
		{"database gone and maintenance overdue", func(s *standIn, w *writer) {
			s.set(func() { s.passed += maintenanceLimit + time.Second })
			w.db.http.Transport = broken{}
		}, "not confirmed"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := startStandIn(t)
			w := s.writer(t)
			w.db = &client{url: s.db.url, user: s.db.user, http: &http.Client{}}
			if _, err := w.permitted(context.Background()); err != nil {
				t.Fatal(err)
			}
			l := listen(t, w)
			c.end(s, w)
			l.start()
			connected := l.dial() // stays open and silent
			began := time.Now()
			_, err := l.end()
			if took := time.Since(began); took > 10*time.Second || !errors.Is(err, errDisabled) || !strings.Contains(err.Error(), c.want) {
				t.Errorf("after %s: %v", took, err)
			}
			_ = connected.SetReadDeadline(time.Now().Add(time.Second))
			if _, err := connected.Read(make([]byte, 1)); err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
				t.Errorf("the connection is still open: %v", err)
			}
		})
	}
}

// O3: storage ends under load, with rows queued, in flight and in waiting connections.
// None is stored by the next writer, even if sent again.
func TestListenerStopsUnderLoad(t *testing.T) {
	s := startStandIn(t)
	s.insert = store
	w := s.writer(t)
	w.checkEvery = 300 * time.Millisecond
	l := listen(t, w).start()
	c := l.dial()
	go func() { // until the connection is closed
		for i := 1; ; i++ {
			if _, err := io.WriteString(c, s.flow(i, 0)); err != nil {
				return
			}
		}
	}()
	waitFor(t, func() bool { return w.metrics().Written > 100 })
	waiting := l.dial()
	_, _ = io.WriteString(waiting, s.flow(1<<20, 0))
	old := s.flow(1<<21, 0) // received before storage is enabled again
	s.set(func() { s.disabled = true })
	_, err := l.end()
	if !errors.Is(err, errDisabled) {
		t.Error(err)
	}
	s.mu.Lock()
	tries := len(s.inserts)
	s.disabled, s.now = false, s.now.Add(10*time.Second)
	s.since = s.now.Add(-time.Second)
	s.mu.Unlock()
	next := listen(t, s.writer(t)).start()
	next.send(old + s.flow(1<<22, 0))
	waitFor(t, func() bool { return next.w.metrics().Received == 2 })
	next.stop()
	got, err := next.end()
	if err != nil || got.RejectedBeforeEnable != 1 || got.Written != 1 || !slices.Equal(s.storedSequences()[len(strings.Split(strings.Join(s.allSequences()[:tries], ","), ",")):], []string{strconv.Itoa(1 << 22)}) {
		t.Errorf("%v, %+v", err, got)
	}
}

// A normal stop reads what the sender has closed, and cuts what is still open.
func TestListenerNormalStop(t *testing.T) {
	s := startStandIn(t)
	s.insert = store
	w := s.writer(t)
	w.drainWait = time.Minute
	l := listen(t, w)
	l.send(s.flows(1, 200))
	l.send(s.flows(201, 400))
	l.start()
	l.stop() // perhaps before anything was accepted
	if got, err := l.end(); err != nil || got.Received != 400 || got.Written != 400 {
		t.Errorf("%v, %+v", err, got)
	}

	// A connection that stays open does not hold up the stop.
	w = s.writer(t)
	w.drainWait = time.Minute
	l = listen(t, w).start()
	_, _ = io.WriteString(l.dial(), s.flow(401, 0))
	waitFor(t, func() bool { return l.w.metrics().Received == 1 })
	began := time.Now()
	l.stop()
	if got, err := l.end(); err != nil || got.Written != 1 || time.Since(began) > 10*time.Second {
		t.Errorf("after %s: %v, %+v", time.Since(began), err, got)
	}

	// The database never answers.
	w = s.writer(t)
	w.db = &client{url: s.db.url, http: &http.Client{}}
	w.db.http.Transport = hanging{}
	l = listen(t, w).start()
	open := l.dial()
	_, _ = io.WriteString(open, s.flows(1, 10)+"{")
	waitFor(t, func() bool { return w.metrics().Received == 10 })
	began = time.Now()
	l.stop()
	got, err := l.end()
	if took := time.Since(began); err != nil || took > 10*time.Second || got.DroppedDisabled != 10 || got.Unfinished != 1 {
		t.Errorf("after %s: %v, %+v", took, err, got)
	}
}

// B1: while the database hangs, rows are still read and counted, and the queue stays bounded.
func TestListenerBackpressure(t *testing.T) {
	s := startStandIn(t)
	s.insert = store
	release := make(chan struct{})
	w := s.writer(t)
	w.db = &client{url: s.db.url, user: s.db.user, http: &http.Client{Transport: gate(release)}}
	w.queue.limit, w.batchSize, w.checkEvery = 100, 50, time.Hour
	l := listen(t, w).start()
	text := s.flows(1, 1000)
	l.send(text)
	// The queue holds 100, and the batch that is on its way at most 50. Rows are counted
	// as received before they are queued, so wait for the drops as well.
	waitFor(t, func() bool { m := w.metrics(); return m.Received == 1000 && m.DroppedQueueFull >= 850 })
	close(release)
	l.stop()
	if got, err := l.end(); err != nil || got.DroppedQueueFull < 850 || got.DroppedQueueFull > 900 || got.Written != 1000-got.DroppedQueueFull {
		t.Errorf("%v, %+v", err, got)
	}
}

// No socket appears before the policy allows it, and a refused socket leaves stdin alone.
func TestNoSocketWithoutPolicy(t *testing.T) {
	for name, spoil := range map[string]func(*standIn){
		"disabled": func(s *standIn) { s.disabled = true },
	} {
		s := startStandIn(t)
		s.now = time.Now().UTC()
		spoil(s)
		path := socketDir(t)
		if err := write(context.Background(), s.db, anyPolicy{}, granted, false, path); !errors.Is(err, errDisabled) {
			t.Errorf("%s: %v", name, err)
		}
		if files, _ := os.ReadDir(filepath.Dir(path)); len(files) != 0 {
			t.Errorf("%s: %v", name, files)
		}
	}
	s := startStandIn(t)
	s.now = time.Now().UTC()
	if err := write(context.Background(), s.db, anyPolicy{}, granted, false, "/nonexistent/TEST-ONLY"); err == nil || strings.Contains(err.Error(), "TEST-ONLY") {
		t.Errorf("got %v", err)
	}
}

// P1, P2 and P4.
func TestSocketPath(t *testing.T) {
	refuse := func(t *testing.T, path, want string) {
		t.Helper()
		s, err := openSocket(path)
		if err == nil {
			s.close()
		}
		if err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), filepath.Dir(path)) {
			t.Errorf("got %v, want %q", err, want)
		}
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	root := os.Geteuid() == 0
	t.Run("directory", func(t *testing.T) {
		path := socketDir(t)
		dir := filepath.Dir(path)
		for _, mode := range []os.FileMode{0o755, 0o770, 0o777, 0o700, 0o751} {
			must(os.Chmod(dir, mode))
			refuse(t, path, "0750")
		}
		must(os.Chmod(dir, 0o750))
		must(os.Symlink(dir, dir+"2"))
		refuse(t, dir+"2/s", "symbolic")
		refuse(t, dir+"3/s", "must exist")
		refuse(t, "s", "absolute")
		refuse(t, dir+"/../run/s", "absolute")
		if root {
			must(os.Chown(dir, 12345, 0))
			refuse(t, path, "belong")
		}
	})
	t.Run("taken path", func(t *testing.T) {
		path := socketDir(t)
		must(os.WriteFile(path, []byte("keep"), 0o600))
		refuse(t, path, "taken")
		if b, err := os.ReadFile(path); err != nil || string(b) != "keep" {
			t.Error("the file was touched")
		}
		must(os.Rename(path, path+"2"))
		must(os.Symlink(path+"2", path))
		refuse(t, path, "taken")
		must(os.Remove(path))

		live, err := net.Listen("unix", path)
		must(err)
		refuse(t, path, "another program")
		if c, err := net.Dial("unix", path); err != nil {
			t.Error("the live socket was removed")
		} else {
			c.Close()
		}
		live.(*net.UnixListener).SetUnlinkOnClose(false)
		live.Close() // as after a crash
		if root {
			must(os.Chown(path, 12345, 0))
			refuse(t, path, "taken")
			must(os.Chown(path, 0, 0))
		}
		s, err := openSocket(path)
		must(err)
		defer s.close()
		refuse(t, path, "another writer")
		if c, err := net.Dial("unix", path); err != nil {
			t.Error("the first writer's socket is gone")
		} else {
			c.Close()
		}
	})
	t.Run("verified before serving", func(t *testing.T) {
		path := socketDir(t)
		s, err := openSocket(path)
		must(err)
		defer s.close()
		look := func(path string) os.FileInfo {
			info, err := os.Lstat(path)
			must(err)
			return info
		}
		dir := look(filepath.Dir(path))
		if !private(look(path), s.file, dir) {
			t.Error("the real one is refused")
		}
		for _, mode := range []os.FileMode{0o666, 0o664, 0o600, 0o770} {
			must(os.Chmod(path, mode))
			if private(look(path), s.file, dir) {
				t.Errorf("mode %o", mode)
			}
		}
		must(os.Chmod(path, 0o660))
		if root {
			must(os.Chown(path, 0, 12345))
			if private(look(path), s.file, dir) {
				t.Error("another group")
			}
			must(os.Chown(path, 12345, 0))
			if private(look(path), s.file, dir) {
				t.Error("another owner")
			}
		}
		if private(dir, s.file, dir) {
			t.Error("another file")
		}
	})
	t.Run("lock file", func(t *testing.T) {
		path := socketDir(t)
		must(os.Symlink("/dev/null", path+".lock"))
		refuse(t, path, "lock file")
	})
	t.Run("only its own socket is removed", func(t *testing.T) {
		path := socketDir(t)
		s, err := openSocket(path)
		must(err)
		must(os.Remove(path))
		must(os.WriteFile(path, nil, 0o600))
		s.close()
		if _, err := os.Lstat(path); err != nil {
			t.Error(err)
		}
	})
	t.Run("started together", func(t *testing.T) {
		path := socketDir(t)
		opened := make(chan *socket, 20)
		for range cap(opened) {
			go func() { s, _ := openSocket(path); opened <- s }()
		}
		var winners []*socket
		for range cap(opened) {
			if s := <-opened; s != nil {
				winners = append(winners, s)
			}
		}
		if len(winners) != 1 {
			t.Fatalf("%d writers listen", len(winners))
		}
		winners[0].close()
	})
}

// P3: who can connect, as the kernel sees it. The others are users of a container.
func TestSocketUsers(t *testing.T) {
	if path := os.Getenv("FLOWWATCH_TEST_DIAL"); path != "" {
		c, err := net.Dial("unix", path)
		if err == nil {
			c.Close()
		}
		fmt.Printf("dial:%v remove:%v\n", err == nil, os.Remove(path) == nil)
		return
	}
	if os.Getenv("FLOWWATCH_INTEGRATION") != "1" {
		t.Skip("set FLOWWATCH_INTEGRATION=1 to act as other users in containers")
	}
	path := socketDir(t)
	dir := filepath.Dir(path)
	group := os.Getegid()
	if os.Geteuid() == 0 { // not the group a new socket would have anyway
		group = 23456
		if err := os.Chown(dir, 0, group); err != nil {
			t.Fatal(err)
		}
	}
	s, err := openSocket(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.close()
	info, err := os.Lstat(path)
	if err != nil || info.Mode().Perm() != 0o660 || int(info.Sys().(*syscall.Stat_t).Gid) != group {
		t.Fatalf("%v, %v", info, err)
	}
	t.Parallel() // only now, so that the socket was opened while no other test ran
	build := exec.Command("go", "test", "-c", "-o", filepath.Join(filepath.Dir(dir), "helper"), ".")
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	for _, c := range []struct {
		user, want string
	}{{fmt.Sprintf("65532:%d", group), "dial:true remove:false"}, {"65532:65531", "dial:false remove:false"}} {
		if out := docker(t, "run", "--rm", "--network", "none", "--user", c.user, "-v", filepath.Dir(dir)+":/test", "-e", "FLOWWATCH_TEST_DIAL=/test/run/s",
			"--entrypoint", "/test/helper", image, "-test.run=^TestSocketUsers$"); !strings.Contains(out, c.want) {
			t.Errorf("user %s: %s", c.user, out)
		}
	}
}

// sender does what the collector does: it gives up on a connection after two seconds
// without progress, and sends again from the first row that was not handed over.
func sender(t *testing.T, path string, rows []string) (connections int) {
	t.Helper()
	for deadline := time.Now().Add(time.Minute); len(rows) > 0; {
		c, err := net.Dial("unix", path)
		if err != nil {
			if time.Now().After(deadline) {
				t.Fatal(err)
			}
			time.Sleep(100 * time.Millisecond)
			continue
		}
		connections++
		for len(rows) > 0 && err == nil {
			_ = c.SetWriteDeadline(time.Now().Add(2 * time.Second))
			batch := strings.Join(rows[:min(256, len(rows))], "")
			var n int
			n, err = io.WriteString(c, batch)
			rows = rows[strings.Count(batch[:n], "\n"):]
		}
		c.Close()
	}
	return connections
}

// buildQuick builds the same program, except that it does not discard its first minute, and
// looks more often. TestWithdrawalDuringOutage has the real times.
func buildQuick(t *testing.T, program string) {
	t.Helper()
	base := filepath.Dir(program)
	source, err := os.ReadFile("writer.go")
	if err != nil {
		t.Fatal(err)
	}
	const minute, check = "quietStart = time.Minute", "checkEvery: 3 * time.Second"
	here, overlay, changed := "", filepath.Join(base, "overlay.json"), filepath.Join(base, "writer.go")
	if here, err = os.Getwd(); err != nil || strings.Count(string(source), minute) != 1 || strings.Count(string(source), check) != 1 {
		t.Fatal("the constant has changed")
	}
	replaced, _ := json.Marshal(map[string]map[string]string{"Replace": {filepath.Join(here, "writer.go"): changed}})
	if err := errors.Join(os.WriteFile(changed, []byte(strings.NewReplacer(minute, "quietStart = time.Nanosecond", check, "checkEvery: 400 * time.Millisecond").Replace(string(source))), 0o600), os.WriteFile(overlay, replaced, 0o600)); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("go", "build", "-overlay", overlay, "-o", program, ".").CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
}

// The program itself against ClickHouse: paused, stopped, killed, restarted and disabled.
func TestListenerProcess(t *testing.T) {
	s := startServer(t)
	s.setUp()
	s.enable(keep, time.Now().UTC().Add(-24*time.Hour))
	s.maintain(s.maintainer(time.Now().UTC()))
	path := socketDir(t)
	base := filepath.Dir(filepath.Dir(path))
	program, secret := filepath.Join(base, "flowwatch-store"), filepath.Join(base, "password")
	buildQuick(t, program)
	if err := os.WriteFile(secret, []byte("TEST-ONLY"), 0o644); err != nil {
		t.Fatal(err)
	}
	credential := (*syscall.SysProcAttr)(nil)
	if os.Geteuid() == 0 { // an ordinary user, in the collector's group
		credential = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: 65533, Gid: 65532}}
		if err := os.Chown(filepath.Dir(path), 65533, 65532); err != nil {
			t.Fatal(err)
		}
	}
	p, err := loadPolicy(context.Background(), s.client("test_policy"))
	if err != nil {
		t.Fatal(err)
	}
	permission := newSite(t, nil)
	permission.active(record{1, stateEnabled, p.Revision, p.SinceMilli, 0, "T", ""})
	records, keys := permission.record, saveKeys(t, permission.lab.clients["writer"])
	var logs []*strings.Builder
	start := func() *exec.Cmd {
		t.Helper()
		log := &strings.Builder{}
		logs = append(logs, log)
		cmd := exec.Command(program, "write", "-socket", path)
		cmd.Dir, cmd.Stderr, cmd.Stdout, cmd.SysProcAttr = "/", log, log, credential
		cmd.Env = []string{"FLOWWATCH_FLOW_OUTPUT=on", "FLOWWATCH_DETAIL_STORAGE=on", "FLOWWATCH_CLICKHOUSE_URL=" + s.url,
			"FLOWWATCH_CLICKHOUSE_USER=test_writer", "FLOWWATCH_CLICKHOUSE_PASSWORD_FILE=" + secret, recordEnv + "=" + string(records),
			grantEnv + "=" + permission.addr, grantKeysEnv + "=" + keys}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = cmd.Process.Kill() })
		waitFor(t, func() bool {
			c, err := net.Dial("unix", path)
			if err == nil {
				c.Close()
			}
			return err == nil
		})
		// Rows are accepted after a run of maintenance that is newer than this start.
		time.Sleep(time.Second)
		s.maintain(s.maintainer(time.Now().UTC()))
		time.Sleep(time.Second)
		return cmd
	}
	// final returns the last counts, once the process has ended.
	final := func(cmd *exec.Cmd, wantErr bool) (m metrics) {
		t.Helper()
		if err := cmd.Wait(); (err != nil) != wantErr {
			t.Errorf("ended with %v", err)
		}
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Error("the socket is still there")
		}
		found := false
		for _, line := range strings.Split(logs[len(logs)-1].String(), "\n") {
			var out struct {
				Writer *metrics `json:"writer"`
			}
			if json.Unmarshal([]byte(line), &out) == nil && out.Writer != nil {
				m, found = *out.Writer, true
			}
		}
		if !found {
			t.Error("no final counts")
		}
		checkSum(t, m)
		return m
	}
	const marker = "192.0.2.123"
	rows := func(from, to int) (out []string) {
		now := time.Now().UTC()
		for i := from; i <= to; i++ {
			out = append(out, receivedAt(flowSpec{sequence: i, at: now, exported: now, bytes: `"1"`, src: marker}.line(), now))
		}
		return out
	}
	stored := func(from, to int) string {
		s.maintain(s.maintainer(time.Now().UTC()))
		return s.value("test_read_flows", fmt.Sprintf("SELECT count(), uniqExact(sequence) FROM flowwatch.live_flows WHERE sequence BETWEEN %d AND %d", from, to))
	}

	// R1 and S1: paused for longer than an unfinished row may take. Nothing is lost.
	const n = 20000
	cmd := start()
	all := rows(1, n)
	sender(t, path, all[:1000])
	if err := cmd.Process.Signal(syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(7*time.Second, func() { _ = cmd.Process.Signal(syscall.SIGCONT) })
	connections := sender(t, path, all[1000:])
	_ = cmd.Process.Signal(syscall.SIGTERM)
	got := final(cmd, false)
	if connections < 3 || got.Received != n || got.Written != n || got.Refused != 0 || got.Unfinished == 0 || got.Unfinished >= uint64(connections) {
		t.Errorf("%d connections, %+v", connections, got)
	}
	if got, want := stored(1, n), fmt.Sprintf("%d\t%d", n, n); got != want {
		t.Errorf("stored %q, want %q", got, want)
	}

	// R2: killed while reading. What is missing is unknown to both sides, but nothing is
	// there twice, and the next writer replaces the dead socket.
	cmd = start()
	sender(t, path, rows(n+1, n+5000))
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	if _, err := os.Lstat(path); err != nil {
		t.Error("want a dead socket")
	}
	cmd = start()
	sender(t, path, rows(n+5001, n+6000))
	_ = cmd.Process.Signal(syscall.SIGTERM)
	if got := final(cmd, false); got.Received != 1000 || got.Written != 1000 {
		t.Errorf("after the crash: %+v", got)
	}
	if got := stored(n+5001, n+6000); got != "1000\t1000" {
		t.Errorf("after the crash: %q", got)
	}
	if got := strings.Split(stored(n+1, n+5000), "\t"); got[0] != got[1] {
		t.Errorf("repeated: %v", got)
	}

	// O2 with the real policy.
	cmd = start()
	began := time.Now()
	if err := disable(context.Background(), s.client("test_policy"), began); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { _, err := os.Lstat(path); return err != nil })
	if took := time.Since(began); took > 10*time.Second {
		t.Errorf("the socket was there for %s", took)
	}
	final(cmd, true)

	for _, log := range logs {
		for _, private := range []string{marker, path, gatewayID, "TEST-ONLY"} {
			if strings.Contains(log.String(), private) {
				t.Errorf("the log contains %s", private)
			}
		}
	}
}

// Of the open connections, one has its turn and is never refused, even if nothing or an
// already closed one is being read. One more may wait.
func TestOneTurnAndOneWaits(t *testing.T) {
	s := startStandIn(t)
	for _, reading := range []string{"nothing", "a closed one", "one just closed here", "an open one"} {
		w := s.writer(t)
		l := listen(t, w)
		in := &intake{w: w, changed: make(chan struct{}, 1)}
		add := func() (*net.UnixConn, *peer) {
			c := l.dial()
			conn, err := l.sock.listener.AcceptUnix()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { conn.Close() })
			in.add(conn)
			return c, in.waiting[len(in.waiting)-1]
		}
		keep := 2
		if reading != "nothing" {
			c, p := add()
			if in.next() != p {
				t.Fatal("wrong connection")
			}
			switch reading {
			case "a closed one":
				c.Close()
			case "one just closed here": // read to its end, but the next has not been taken yet
				p.conn.Close()
			default:
				keep = 1
			}
		}
		var want []*peer
		for i := range 4 {
			if _, p := add(); i < keep {
				want = append(want, p)
			}
		}
		in.review()
		if !slices.Equal(in.waiting, want) || w.metrics().Refused != uint64(4-keep) {
			t.Errorf("reading %s: %d wait, %+v", reading, len(in.waiting), w.metrics())
		}
		w.liveWait = 0 // the time is up
		in.review()
		if !slices.Equal(in.waiting, want[:keep-1]) {
			t.Errorf("reading %s: %d wait after the time is up", reading, len(in.waiting))
		}
		l.sock.close()
	}
}

// A process is paused in the middle of a row, for longer than an unfinished row may take.
// By then the rest has arrived, with more rows behind it, and is read.
func TestPausedInsideRow(t *testing.T) {
	const rowWait, rounds = 200 * time.Millisecond, 12
	if os.Getenv("FLOWWATCH_TEST_PAUSE") != "" {
		w, err := newWriter(nil, anyPolicy{}, granted)
		if err != nil {
			t.Fatal(err)
		}
		w.rowWait = rowWait
		conn, err := net.FileConn(os.NewFile(3, "conn"))
		if err != nil {
			t.Fatal(err)
		}
		_ = w.readRows(context.Background(), conn, conn)
		fmt.Printf("received:%d unfinished:%d\n", w.metrics().Received, w.metrics().Unfinished)
		return
	}
	pair, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	ours, theirs := os.NewFile(uintptr(pair[0]), "ours"), os.NewFile(uintptr(pair[1]), "theirs")
	defer ours.Close()
	var out strings.Builder
	cmd := exec.Command(os.Args[0], "-test.run=^TestPausedInsideRow$")
	cmd.Env, cmd.ExtraFiles, cmd.Stdout = append(os.Environ(), "FLOWWATCH_TEST_PAUSE=1", "GOMAXPROCS=1"), []*os.File{theirs}, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	theirs.Close()
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	row := deadlineFlow(1, time.Now(), time.Now())
	_, _ = io.WriteString(ours, row)
	time.Sleep(time.Second) // until it reads
	for range rounds {
		_, _ = io.WriteString(ours, row[:100])
		time.Sleep(50 * time.Millisecond)
		_ = cmd.Process.Signal(syscall.SIGSTOP)
		_, _ = io.WriteString(ours, row[100:]+row)
		time.Sleep(rowWait + 50*time.Millisecond)
		_ = cmd.Process.Signal(syscall.SIGCONT)
		time.Sleep(50 * time.Millisecond)
	}
	ours.Close()
	if err := cmd.Wait(); err != nil || !strings.Contains(out.String(), fmt.Sprintf("received:%d unfinished:0", 1+2*rounds)) {
		t.Errorf("%v %s", err, out.String())
	}
}
