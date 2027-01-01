//go:build linux

package main

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The test binary also plays the program that the relay starts.
func TestMain(m *testing.M) {
	if mode := os.Getenv("RELAY_TEST_PROGRAM"); mode != "" {
		program(mode)
		return
	}
	os.Exit(m.Run())
}

func program(mode string) {
	n, _ := strconv.Atoi(os.Getenv("RELAY_TEST_LINES"))
	stop := make(chan os.Signal, 1)
	if mode == "deaf" || mode == "final" {
		signal.Notify(stop, syscall.SIGTERM)
	}
	for i := range n {
		os.Stdout.Write(row(i, time.Now(), 0))
	}
	switch mode {
	case "exit":
		os.Exit(7)
	case "crash":
		syscall.Kill(os.Getpid(), syscall.SIGKILL)
	case "deaf":
		time.Sleep(time.Minute)
	case "final": // like the collector: one more window after SIGTERM
		<-stop
		os.Stdout.Write(row(n, time.Now(), 0))
	case "cat":
		io.Copy(os.Stdout, os.Stdin)
	}
}

func row(i int, end time.Time, pad int) []byte {
	return fmt.Appendf(nil, `{"schema":1,"end_utc":%q,"records":%d%s}`+"\n", end.UTC().Format(time.RFC3339Nano), i, strings.Repeat(" ", pad))
}

func testPipe(t *testing.T) (string, *pipe) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "pipe")
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := openPipe(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.close)
	return path, p
}

func (r *relay) balanced(t *testing.T) {
	t.Helper()
	n, _ := r.held()
	sum := r.delivered + n
	for _, d := range r.dropped {
		sum += d
	}
	if sum != r.received {
		t.Errorf("received windows are not all accounted for: %s", r)
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// A frozen reader: the newest windows are kept, at most one is in the pipe, and nothing waits.
func TestFrozenReaderDropsOldest(t *testing.T) {
	_, p := testPipe(t)
	r, now := &relay{limits: defaults, pipe: p}, time.Now()
	for i := range 1000 {
		r.admit(row(i, now, 0), now)
		must(t, r.step(now))
	}
	n, _ := r.held()
	if n != 64 || r.dropped[full] != 936 || r.delivered != 0 {
		t.Fatal(r)
	}
	if b, _ := p.unread(); b != len(row(0, now, 0)) {
		t.Fatalf("%d bytes in the pipe, want exactly one window", b)
	}
	r.balanced(t)
	// The reader returns. The one in the pipe and the newest 63 arrive in order.
	var got []byte
	for range 64 {
		b, err := p.drain()
		must(t, err)
		got = append(got, b...)
		must(t, r.step(now))
	}
	ids := regexp.MustCompile(`"records":(\d+)`).FindAllStringSubmatch(string(got), -1)
	if len(ids) != 64 || ids[0][1] != "0" || ids[1][1] != "937" || ids[63][1] != "999" {
		t.Fatalf("%d windows, %v", len(ids), ids)
	}
	if r.delivered != 64 {
		t.Fatal(r)
	}
	r.balanced(t)
}

func TestByteLimit(t *testing.T) {
	_, p := testPipe(t)
	r, now := &relay{limits: defaults, pipe: p}, time.Now()
	for i := range 20 {
		r.admit(row(i, now, 60<<10), now)
	}
	if n, size := r.held(); size > 256<<10 || n != 4 || r.dropped[full] != 16 {
		t.Fatal(r)
	}
	r.balanced(t)
}

// Windows expire without new input, also the one that is already in the pipe.
func TestAge(t *testing.T) {
	_, p := testPipe(t)
	r, now := &relay{limits: defaults, pipe: p}, time.Now()
	r.admit(row(0, now.Add(-10*time.Minute), 0), now)
	if r.dropped[aged] != 1 {
		t.Fatal(r)
	}
	r.admit(row(1, now.Add(-9*time.Minute), 0), now)
	r.admit(row(2, now, 0), now)
	must(t, r.step(now))
	must(t, r.step(now.Add(59*time.Second)))
	if r.dropped[aged] != 1 {
		t.Fatal("too early:", r)
	}
	must(t, r.step(now.Add(61*time.Second)))
	if r.dropped[aged] != 2 {
		t.Fatal(r)
	}
	if got, _ := p.drain(); !bytes.Contains(got, []byte(`"records":2}`)) || bytes.Contains(got, []byte(`"records":1}`)) {
		t.Fatalf("pipe holds %q", got)
	}
	r.admit(row(3, now, 0), now)
	r.out = nil // the one above was read
	r.delivered++
	must(t, r.step(now.Add(11*time.Minute)))
	if n, _ := r.held(); n != 0 || r.dropped[aged] != 3 {
		t.Fatal(r)
	}
	// A window from the future gets no extra time.
	r.admit(row(4, now.Add(time.Hour), 0), now)
	must(t, r.step(now.Add(10*time.Minute)))
	if n, _ := r.held(); n != 0 || r.dropped[aged] != 4 {
		t.Fatal(r)
	}
	r.balanced(t)
}

func TestPartlyReadWindow(t *testing.T) {
	_, p := testPipe(t)
	r, now := &relay{limits: defaults, pipe: p}, time.Now()
	r.admit(row(1, now, 0), now)
	must(t, r.step(now))
	buf := make([]byte, 10)
	if n, err := syscall.Read(p.fd, buf); n != 10 || err != nil {
		t.Fatal(n, err)
	}
	must(t, r.step(now.Add(10*time.Minute)))
	later := now.Add(10 * time.Minute)
	r.admit(row(2, later, 0), later)
	got, _ := p.drain()
	if string(got) != "\n" || r.dropped[aged] != 1 {
		t.Fatalf("%q %s", got, r)
	}
	must(t, r.step(later))
	if got, _ = p.drain(); !bytes.Equal(got, row(2, later, 0)) {
		t.Fatalf("%q", got)
	}
	r.balanced(t)
}

func TestLines(t *testing.T) {
	now := time.Now()
	in := bytes.Join([][]byte{row(1, now, 0), bytes.Repeat([]byte("x"), 200<<10), []byte("\n"), row(2, now, 64<<10-len(row(2, now, 0))), row(3, now, 64<<10+1-len(row(3, now, 0))),
		[]byte("not json\n"), []byte("{}\n"), []byte("\n"), row(4, now, 0), row(5, now, 0)[:30]}, nil)
	ch := make(chan []byte)
	go lines(bytes.NewReader(in), defaults.line, ch)
	_, p := testPipe(t)
	r := &relay{limits: defaults, pipe: p}
	for line := range ch {
		if len(line) > defaults.line+1 {
			t.Fatal("too much kept of a long line")
		}
		r.admit(line, now)
	}
	n, _ := r.held()
	if n != 3 || r.dropped[long] != 2 || r.dropped[invalid] != 4 || r.received != 9 {
		t.Fatal(r)
	}
	r.balanced(t)
}

type result struct {
	code int
	log  string
}

// waitFor returns once the program has written something, and has had time for the rest.
func waitFor(t *testing.T, p *pipe) {
	t.Helper()
	for range 500 {
		if n, _ := p.unread(); n > 0 {
			time.Sleep(100 * time.Millisecond)
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the program wrote nothing")
}

// reader empties the pipe all the time. The function it returns stops it and gives what was read.
func reader(p *pipe) func() []byte {
	quit, total := make(chan struct{}), make(chan []byte)
	go func() {
		var all []byte
		for {
			b, _ := p.drain()
			all = append(all, b...)
			select {
			case <-quit:
				b, _ = p.drain()
				total <- append(all, b...)
				return
			case <-time.After(time.Millisecond):
			}
		}
	}()
	return func() []byte { close(quit); return <-total }
}

// start runs the relay with this test binary as its program. Signals can be sent on the channel.
func start(t *testing.T, l limits, path, mode string, n int) (chan<- os.Signal, <-chan result) {
	t.Helper()
	t.Setenv("RELAY_TEST_PROGRAM", mode)
	t.Setenv("RELAY_TEST_LINES", strconv.Itoa(n))
	signals, done := make(chan os.Signal, 1), make(chan result, 1)
	go func() {
		var b bytes.Buffer
		code, err := run(l, path, []string{os.Args[0]}, signals, log.New(&b, "", 0))
		if err != nil {
			fmt.Fprintln(&b, err)
		}
		done <- result{code, b.String()}
	}()
	return signals, done
}

func count(t *testing.T, log, name string) int {
	t.Helper()
	m := regexp.MustCompile(`.*\b` + name + `=(\d+)`).FindStringSubmatch(log)
	if m == nil {
		t.Fatalf("no %s in %q", name, log)
	}
	n, _ := strconv.Atoi(m[1])
	return n
}

func TestRunDeliversAndPassesOnTheExitCode(t *testing.T) {
	for mode, code := range map[string]int{"exit": 7, "crash": 137, "quiet": 0} {
		path, p := testPipe(t)
		stop := reader(p)
		_, done := start(t, defaults, path, mode, 500)
		r := <-done
		if got, d := bytes.Count(stop(), []byte("\n")), count(t, r.log, "delivered"); got != d {
			t.Errorf("%s: read %d, counted %d", mode, got, d)
		}
		if r.code != code {
			t.Errorf("%s: exit %d, want %d", mode, r.code, code)
		}
		// A fast program can fill the queue before the reader gets a turn. Then it is counted, never silent.
		if d, f := count(t, r.log, "delivered"), count(t, r.log, "dropped_full"); d+f != 500 || d < 64 {
			t.Errorf("%s: %s", mode, r.log)
		}
	}
}

func TestStopWithFrozenReader(t *testing.T) {
	for _, mode := range []string{"final", "deaf"} {
		path, p := testPipe(t)
		signals, done := start(t, defaults, path, mode, 10)
		waitFor(t, p)
		at := time.Now()
		signals <- syscall.SIGTERM
		r := <-done
		if took := time.Since(at); took > 2300*time.Millisecond {
			t.Errorf("%s: stopping took %s", mode, took)
		}
		want := map[string]int{"final": 11, "deaf": 10}[mode]
		if count(t, r.log, "received") != want || count(t, r.log, "dropped_stop") != want {
			t.Errorf("%s: %s", mode, r.log)
		}
		if n, _ := p.unread(); n != 0 {
			t.Errorf("%s: %d bytes left for a later reader", mode, n)
		}
	}
}

func TestStopWithReader(t *testing.T) {
	path, p := testPipe(t)
	signals, done := start(t, defaults, path, "final", 3)
	waitFor(t, p)
	stop := reader(p)
	at := time.Now()
	signals <- syscall.SIGTERM
	r := <-done
	// Programs built with the race detector take a second to exit.
	if got := bytes.Count(stop(), []byte("\n")); got != 4 || r.code != 0 || time.Since(at) > 1800*time.Millisecond || count(t, r.log, "delivered") != 4 {
		t.Errorf("%d windows, %+v", got, r)
	}
}

// What a killed relay left in the pipe is delivered if it is recent and dropped if it is not.
func TestLeftover(t *testing.T) {
	for age, want := range map[time.Duration]string{time.Minute: "delivered", time.Hour: "dropped_age"} {
		path, p := testPipe(t)
		_, err := p.write(row(1, time.Now().Add(-age), 0))
		must(t, err)
		_, done := start(t, defaults, path, "quiet", 0)
		deadline := time.After(3 * time.Second)
		for alive := true; alive; {
			select {
			case r := <-done:
				if count(t, r.log, want) != 1 {
					t.Errorf("%s: %s", age, r.log)
				}
				alive = false
			case <-deadline:
				t.Fatal("still running")
			case <-time.After(100 * time.Millisecond):
				p.drain()
			}
		}
	}
}

func TestPipeMustBeAPipe(t *testing.T) {
	dir := t.TempDir()
	path, _ := testPipe(t)
	must(t, os.WriteFile(dir+"/file", nil, 0o600))
	must(t, os.Symlink(path, dir+"/link"))
	for _, name := range []string{"missing", "file", "link"} {
		if code, err := run(defaults, dir+"/"+name, []string{"/bin/true"}, nil, log.New(io.Discard, "", 0)); err == nil || code != 1 {
			t.Errorf("%s was accepted", name)
		}
	}
	if code, err := run(defaults, path, []string{dir + "/none"}, nil, log.New(io.Discard, "", 0)); err == nil || code != 1 {
		t.Error("a program that cannot start was not reported")
	}
}

func TestChecks(t *testing.T) {
	path, p := testPipe(t)
	must(t, checkPipe(path, time.Second))
	p.write([]byte("x\n"))
	if checkPipe(path, 100*time.Millisecond) == nil {
		t.Error("an unread window passed")
	}
	go func() { time.Sleep(50 * time.Millisecond); p.drain() }()
	must(t, checkPipe(path, 2*time.Second))

	// A socket file whose program was killed is not a listener.
	dir := t.TempDir()
	sock := dir + "/s"
	fd, err := syscall.Socket(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	must(t, err)
	must(t, syscall.Bind(fd, &syscall.SockaddrUnix{Name: sock}))
	if checkSocket("/proc/net/unix", sock) == nil {
		t.Error("a socket that is not listening passed")
	}
	must(t, syscall.Listen(fd, 1))
	must(t, checkSocket("/proc/net/unix", sock))
	syscall.Close(fd)
	if _, err := os.Stat(sock); err != nil || checkSocket("/proc/net/unix", sock) == nil {
		t.Error("a leftover socket file passed")
	}
}

func TestOptedIn(t *testing.T) {
	for _, v := range [][2]string{{"", ""}, {"on", ""}, {"", "on"}, {"on", "off"}, {"off", "on"}, {"on", "On"}, {"on", "on "}} {
		t.Setenv("FLOWWATCH_FLOW_OUTPUT", v[0])
		t.Setenv("FLOWWATCH_DETAIL_STORAGE", v[1])
		if code, err := command([]string{"opted-in", "/none"}); code != 1 || err == nil || !strings.Contains(err.Error(), "is not on") {
			t.Errorf("%q: %d %v", v, code, err)
		}
	}
	t.Setenv("FLOWWATCH_FLOW_OUTPUT", "on")
	t.Setenv("FLOWWATCH_DETAIL_STORAGE", "on")
	if _, err := command([]string{"opted-in", "/none"}); err == nil || strings.Contains(err.Error(), "is not on") {
		t.Error("with both on, the program was not started:", err)
	}
}

func TestCheckUDP(t *testing.T) {
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	must(t, err)
	own := c.LocalAddr().String()
	must(t, checkUDP("/proc/net/udp", "/proc", own))
	if checkUDP("/proc/net/udp", t.TempDir(), own) == nil {
		t.Error("the socket of a program outside the container passed")
	}
	if checkUDP("/proc/net/udp", "/proc", strings.Replace(own, "127.0.0.1", "127.0.0.9", 1)) == nil {
		t.Error("another address passed")
	}
	c.Close()
	if checkUDP("/proc/net/udp", "/proc", own) == nil {
		t.Error("a closed socket passed")
	}
}

func TestCheckRunning(t *testing.T) {
	dir := t.TempDir()
	must(t, os.Mkdir(dir+"/1", 0o700))
	must(t, os.WriteFile(dir+"/uptime", []byte("1005.50 90.00\n"), 0o600))
	for started, old := range map[string]bool{"100000": true, "100400": false} {
		must(t, os.WriteFile(dir+"/1/stat", []byte("1 (a b) c) S"+strings.Repeat(" 0", 18)+" "+started+" 0 0\n"), 0o600))
		if err := checkRunning(dir, "3"); (err == nil) != old {
			t.Errorf("started at %s: %v", started, err)
		}
	}
	if checkRunning(dir+"/none", "3") == nil || checkRunning(dir, "x") == nil {
		t.Error("a check that cannot work passed")
	}
	must(t, checkRunning("/proc", "0"))
}

// read: the program gets the pipe as input, stays alive without a writer, and the pipe is made for the group only.
func TestRead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "new")
	self := filepath.Join(t.TempDir(), "relay")
	if out, err := exec.Command("go", "build", "-o", self, ".").CombinedOutput(); err != nil {
		t.Fatalf("%s", out)
	}
	cmd := exec.Command(self, "read", path, os.Args[0])
	cmd.Env = append(os.Environ(), "RELAY_TEST_PROGRAM=cat")
	out, err := cmd.StdoutPipe()
	must(t, err)
	must(t, cmd.Start())
	defer func() { cmd.Process.Kill(); cmd.Wait() }()
	s := bufio.NewReader(out)
	for i := range 2 {
		var p *pipe
		for range 100 {
			if p, err = openPipe(path); err == nil {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		must(t, err)
		p.write(row(i, time.Now(), 0))
		p.close() // the writer goes away in between
		if line, err := s.ReadString('\n'); err != nil || !strings.Contains(line, fmt.Sprintf(`"records":%d}`, i)) {
			t.Fatal(line, err)
		}
	}
	st, err := os.Stat(path)
	must(t, err)
	if st.Mode().Perm() != 0o660 {
		t.Error(st.Mode())
	}
}
