//go:build linux

package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestContainer runs the built image with the limits from compose.yaml, except
// that no container has a network beyond its own loopback. The exporter shares
// the collector's loopback. The receiver has a different user and shares only a
// directory. Both are this test binary, so no other image is needed.
//
//	docker build -t flowwatch-check .
//	sudo env CGO_ENABLED=0 FLOWWATCH_IMAGE=flowwatch-check go test -count=1 -v -run TestContainer ./collector
func TestContainer(t *testing.T) {
	image := os.Getenv("FLOWWATCH_IMAGE")
	if image == "" {
		t.Skip("set FLOWWATCH_IMAGE to a locally built collector image")
	}
	if os.Getuid() != 0 {
		t.Fatal("needs root to give the socket directory to the receiver's user")
	}
	for name, run := range map[string]func(*lab){
		"off": (*lab).off, "delivery": (*lab).delivery, "backpressure": (*lab).backpressure, "receiver crash": (*lab).crash,
		"collector restart": (*lab).restart, "stop": (*lab).stopStalled, "permissions": (*lab).permissions,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			self, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			l := &lab{T: t, image: image, self: self, dir: t.TempDir()}
			l.own(receiverUser, 0o750)
			run(l)
		})
	}
}

const (
	collectorUser = 65532
	receiverUser  = 65533
	perDatagram   = 25
	labSocket     = "/run/flowwatch/sink"
)

type lab struct {
	*testing.T
	image, self, dir string
}

func (l *lab) own(uid int, mode os.FileMode) {
	l.Helper()
	if err := os.Chown(l.dir, uid, collectorUser); err != nil {
		l.Fatal(err)
	}
	if err := os.Chmod(l.dir, mode); err != nil {
		l.Fatal(err)
	}
}

func (l *lab) docker(args ...string) string {
	l.Helper()
	out, err := exec.Command("docker", args...).CombinedOutput()
	if err != nil {
		l.Fatalf("docker %s: %v: %s", args[0], err, out)
	}
	return strings.TrimSpace(string(out))
}

func (l *lab) start(args ...string) string {
	l.Helper()
	id := l.docker(append([]string{"run", "-d"}, args...)...)
	l.Cleanup(func() { exec.Command("docker", "rm", "-f", id).Run() })
	return id
}

var labOn = []string{"FLOWWATCH_FLOW_OUTPUT=on", "FLOWWATCH_DETAIL_STORAGE=on", "FLOWWATCH_DETAIL_RETENTION=1h",
	"FLOWWATCH_FLOW_EXPORTER_ID=" + testExporter, "FLOWWATCH_FLOW_SOCKET=" + labSocket}

func (l *lab) collector(env ...string) string {
	l.Helper()
	args := []string{"--network", "none", "--read-only", "--cap-drop", "ALL", "--security-opt", "no-new-privileges:true",
		"--memory", "256m", "--pids-limit", "64", "-v", l.dir + ":" + filepath.Dir(labSocket) + ":ro"}
	for _, e := range append([]string{"FLOWWATCH_BIND=127.0.0.1", "FLOWWATCH_EXPORTER=127.0.0.2", "FLOWWATCH_INTERVAL=1s"}, env...) {
		args = append(args, "-e", e)
	}
	id := l.start(append(args, l.image)...)
	time.Sleep(500 * time.Millisecond) // it says nothing when ready
	return id
}

func (l *lab) helper(network, role string, env ...string) []string {
	args := []string{"--network", network, "--read-only", "--cap-drop", "ALL", "--security-opt", "no-new-privileges:true",
		"--user", fmt.Sprintf("%d:%d", receiverUser, collectorUser), "-v", l.self + ":/helper:ro", "--entrypoint", "/helper", "-e", "FLOWWATCH_HELPER=" + role}
	for _, e := range env {
		args = append(args, "-e", e)
	}
	return args
}

func (l *lab) receiver(env ...string) string {
	l.Helper()
	args := append(l.helper("none", "receive", env...), "-v", l.dir+":"+filepath.Dir(labSocket))
	id := l.start(append(args, l.image, "-test.run", "TestContainerHelper")...)
	eventually(l.T, "the receiver", func() bool { return strings.Contains(l.logs(id), "listening") })
	return id
}

// send exports records numbered from first, 25 to a datagram.
func (l *lab) send(collector string, first, datagrams int) {
	l.Helper()
	args := l.helper("container:"+collector, "send", fmt.Sprintf("FIRST=%d", first), fmt.Sprintf("COUNT=%d", datagrams))
	l.docker(append(append([]string{"run", "--rm"}, args...), l.image, "-test.run", "TestContainerHelper")...)
}

func (l *lab) logs(id string) string {
	l.Helper()
	return l.docker("logs", id)
}

type received struct {
	rows     map[string]int // by number
	sessions map[string]bool
	capable  int
	conns    int
	cut      int
}

func (l *lab) got(id string) received {
	l.Helper()
	r := received{rows: map[string]int{}, sessions: map[string]bool{}}
	for _, line := range strings.Split(l.logs(id), "\n") {
		f := strings.Fields(line)
		switch {
		case len(f) == 3 && f[0] == "flow":
			r.rows[f[1]]++
			r.sessions[f[2]] = true
		case len(f) == 3 && f[0] == "capabilities":
			r.capable++
		case line == "connection":
			r.conns++
		case line == "cut":
			r.cut++
		}
	}
	return r
}

func (r received) repeated() (n int) {
	for _, times := range r.rows {
		n += times - 1
	}
	return n
}

var labTotal = regexp.MustCompile(`(\w+)=(\d+)`)

// totals returns the last flow output line and the sum of all summaries.
func (l *lab) totals(id string) (map[string]int, summary) {
	l.Helper()
	var stdout, stderr bytes.Buffer
	cmd := exec.Command("docker", "logs", id)
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		l.Fatal(err)
	}
	for _, private := range []string{"192.0.2.", "198.51.100.", "127.0.0.", "flow-v1", testExporter, labSocket} {
		if strings.Contains(stdout.String()+stderr.String(), private) {
			l.Errorf("%q in the collector's logs", private)
		}
	}
	out := &log{}
	out.b = stdout
	n := map[string]int{}
	lines := strings.Split(strings.TrimSpace(stderr.String()), "\n")
	for _, m := range labTotal.FindAllStringSubmatch(lines[len(lines)-1], -1) {
		n[m[1]], _ = strconv.Atoi(m[2])
	}
	return n, total(l.T, out)
}

// settled waits until summaries stop growing and the queue is empty.
func (l *lab) settled(id string, want int) (map[string]int, summary) {
	l.Helper()
	var n map[string]int
	var s summary
	for end := time.Now().Add(40 * time.Second); ; time.Sleep(300 * time.Millisecond) {
		if n, s = l.totals(id); int(s.Records) >= want && n["queued"] == 0 && (len(n) == 0 || n["produced"] >= want) {
			return n, s
		}
		if time.Now().After(end) {
			l.Fatalf("want %d records: %v %+v", want, n, s)
		}
	}
}

func (l *lab) balanced(n map[string]int) {
	l.Helper()
	if n["produced"] != n["sent"]+n["queued"]+n["lost_full"]+n["lost_aged"]+n["lost_shutdown"] {
		l.Errorf("totals do not add up: %v", n)
	}
}

func (l *lab) stop(id string) time.Duration {
	l.Helper()
	start := time.Now()
	l.docker("stop", id)
	took := time.Since(start)
	if code := l.docker("inspect", "-f", "{{.State.ExitCode}}", id); code != "0" {
		l.Errorf("exit code %s", code)
	}
	return took
}

func (l *lab) off() {
	receiver := l.receiver()
	for name, env := range map[string][]string{
		"default": nil, "one switch": append([]string{"FLOWWATCH_DETAIL_STORAGE=off"}, append(labOn[:1:1], labOn[2:]...)...),
		"no retention": append(labOn[:2:2], labOn[3:]...),
	} {
		c := l.collector(env...)
		l.send(c, 0, 40)
		_, s := l.settled(c, 1000)
		text := l.docker("logs", c)
		if name == "default" && strings.Contains(text, "flow output") || name != "default" && !strings.Contains(text, "flow output disabled") {
			l.Errorf("%s: %s", name, text)
		}
		l.stop(c)
		if r := l.got(receiver); r.conns != 0 || s.Records != 1000 {
			l.Errorf("%s: %d connections, %d records", name, r.conns, s.Records)
		}
		l.Logf("%s: 1000 records counted, 0 connections to the receiver", name)
	}
}

func (l *lab) delivery() {
	receiver, c := l.receiver("RAW=1"), l.collector(labOn...)
	l.send(c, 0, 200)
	n, s := l.settled(c, 5000)
	eventually(l.T, "all rows", func() bool { return len(l.got(receiver).rows) == 5000 })
	r := l.got(receiver)
	if s.Records != 5000 || n["sent"] != 5000+r.capable || r.repeated() != 0 || r.cut != 0 || r.conns != 1 {
		l.Fatal(n, s, r.capable, r.repeated(), r.cut, r.conns)
	}
	var raw bytes.Buffer
	for _, line := range strings.SplitAfter(l.logs(receiver), "\n") {
		if strings.HasPrefix(line, "{") {
			raw.WriteString(line)
		}
	}
	if path := os.Getenv("FLOWWATCH_ROWS"); path != "" {
		if err := os.WriteFile(path, raw.Bytes(), 0o600); err != nil {
			l.Fatal(err)
		}
	}
	cmd := exec.Command("go", "run", ".", "-")
	cmd.Dir, cmd.Stdin = filepath.Join("..", "contracts", "flow-v1"), &raw
	if out, err := cmd.CombinedOutput(); err != nil {
		l.Fatalf("%v: %s", err, out)
	}
	// Docker itself creates the two directories to mount the socket's.
	if changed := l.docker("diff", c); changed != "A /run\nA /run/flowwatch" {
		l.Errorf("files written: %s", changed)
	}
	l.Logf("5000 records and %d template rows delivered once and valid, no files written", r.capable)
}

// A receiver that hangs must cost rows, counted, and nothing else.
func (l *lab) backpressure() {
	receiver, c := l.receiver(), l.collector(labOn...)
	l.docker("pause", receiver)
	const datagrams = 4000 // 100,000 records for 65,536 places
	l.send(c, 0, datagrams)
	var n map[string]int
	var s summary
	eventually(l.T, "summaries while the receiver hangs", func() bool {
		n, s = l.totals(c)
		return s.Records == datagrams*perDatagram && n["produced"] > datagrams*perDatagram
	})
	memory := l.docker("stats", "--no-stream", "--format", "{{.MemUsage}}", c)
	if n["lost_full"] == 0 || n["queued"] < flowQueue/2 {
		l.Fatal(n)
	}
	l.balanced(n)
	l.Logf("hung: all %d records counted, %d queued, %d dropped as full, memory %s", s.Records, n["queued"], n["lost_full"], memory)
	l.docker("unpause", receiver)
	n, _ = l.settled(c, datagrams*perDatagram)
	l.balanced(n)
	eventually(l.T, "the queue to arrive", func() bool { r := l.got(receiver); return len(r.rows)+r.capable >= n["sent"] })
	r := l.got(receiver)
	if len(r.rows)+r.capable != n["sent"] || r.repeated() != 0 {
		l.Fatal(len(r.rows), r.capable, r.repeated(), n)
	}
	l.Logf("resumed: %d sent and received, %d aged out, %d repeated, %d connections, %d cut lines",
		n["sent"], n["lost_aged"], r.repeated(), r.conns, r.cut)

	l.docker("pause", receiver)
	l.send(c, datagrams*perDatagram, 400)
	eventually(l.T, "a blocked write", func() bool { n, _ = l.totals(c); return n["queued"] > 0 })
	took := l.stop(c)
	n, _ = l.totals(c)
	l.balanced(n)
	if took > 5*time.Second || n["lost_shutdown"] == 0 || n["queued"] != 0 {
		l.Fatal(took, n)
	}
	l.Logf("stopped while hung: exit in %.1f s, %d rows discarded", took.Seconds(), n["lost_shutdown"])
}

// stopStalled stops the collector as soon as the receiver has stopped reading.
// That must not take the 2 seconds after which a stalled write would fail.
func (l *lab) stopStalled() {
	receiver, c := l.receiver(), l.collector(labOn...)
	l.docker("pause", receiver)
	l.send(c, 0, 60)
	took := l.stop(c)
	n, s := l.totals(c)
	l.balanced(n)
	if took > 1500*time.Millisecond || s.Records != 60*perDatagram || n["produced"] != 60*perDatagram+1 || n["lost_shutdown"] == 0 || n["queued"] != 0 {
		l.Fatal(took, s.Records, n)
	}
	l.docker("unpause", receiver)
	eventually(l.T, "the rows counted as sent", func() bool { r := l.got(receiver); return len(r.rows)+r.capable >= n["sent"] })
	time.Sleep(500 * time.Millisecond)
	if r := l.got(receiver); len(r.rows)+r.capable != n["sent"] || r.repeated() != 0 {
		l.Fatal(len(r.rows), r.capable, r.repeated(), n)
	}
	l.Logf("stopped just after a stall: exit in %.1f s, %d sent and received, %d discarded", took.Seconds(), n["sent"], n["lost_shutdown"])
}

func (l *lab) crash() {
	first, c := l.receiver("DELAY=2ms"), l.collector(labOn...)
	l.send(c, 0, 200)
	eventually(l.T, "some rows", func() bool { return len(l.got(first).rows) > 100 })
	l.docker("kill", "-s", "KILL", first)
	l.send(c, 5000, 40) // nobody listens
	eventually(l.T, "failed connections", func() bool { n, _ := l.totals(c); return n["connect_failures"] > 0 && n["queued"] > 0 })
	second := l.receiver()
	n, s := l.settled(c, 6000)
	a := l.got(first)
	eventually(l.T, "the last row", func() bool { return l.got(second).rows["6000"] == 1 })
	b := l.got(second)
	l.balanced(n)
	repeated := 0
	for row := range b.rows {
		repeated += a.rows[row]
	}
	missing := n["sent"] - len(a.rows) - a.capable - len(b.rows) - b.capable
	if s.Records != 6000 || repeated != 0 || missing < 0 || n["lost_full"]+n["lost_aged"] != 0 || len(a.sessions) != 1 {
		l.Fatal(n, s.Records, repeated, missing)
	}
	for id := range b.sessions {
		if !a.sessions[id] {
			l.Fatal("a receiver restart changed the session")
		}
	}
	l.Logf("6000 records counted: %d read before the crash, %d after, %d repeated, %d sent but never read", len(a.rows), len(b.rows), repeated, missing)
	before := b.capable
	l.send(c, 6000, 1)
	eventually(l.T, "templates to be announced again", func() bool { return l.got(second).capable > before })
}

func (l *lab) restart() {
	receiver, c := l.receiver(), l.collector(labOn...)
	l.send(c, 0, 40)
	eventually(l.T, "first rows", func() bool { return len(l.got(receiver).rows) == 1000 })
	l.docker("kill", "-s", "KILL", receiver)
	l.send(c, 1000, 40)
	eventually(l.T, "queued rows", func() bool { n, _ := l.totals(c); return n["queued"] > 0 })
	took := l.stop(c)
	n, _ := l.totals(c)
	l.balanced(n)
	again := l.receiver()
	l.docker("start", c)
	time.Sleep(500 * time.Millisecond)
	l.send(c, 2000, 40)
	eventually(l.T, "new rows", func() bool { return len(l.got(again).rows) >= 1000 })
	time.Sleep(time.Second)
	a, b := l.got(receiver), l.got(again)
	for i := 1; i <= 2000; i++ {
		if b.rows[strconv.Itoa(i)] != 0 {
			l.Fatal("an old row was replayed")
		}
	}
	for id := range b.sessions {
		if a.sessions[id] {
			l.Fatal("the session survived a restart")
		}
	}
	l.Logf("exit in %.1f s, %d queued rows discarded; after the restart %d new rows, 0 old ones, new session", took.Seconds(), n["lost_shutdown"], len(b.rows))
}

func (l *lab) permissions() {
	receiver, c := l.receiver(), l.collector(labOn...)
	if got := l.docker("inspect", "-f", "{{.Config.User}} {{.HostConfig.ReadonlyRootfs}} {{.HostConfig.CapDrop}} {{.HostConfig.Privileged}}", c); got != "65532:65532 true [ALL] false" {
		l.Fatal(got)
	}
	socket := filepath.Join(l.dir, filepath.Base(labSocket))
	info, err := os.Stat(socket)
	if err != nil {
		l.Fatal(err)
	}
	if st := info.Sys().(*syscall.Stat_t); info.Mode().Perm() != 0o660 || st.Uid != receiverUser || st.Gid != collectorUser {
		l.Fatal(info.Mode(), st.Uid, st.Gid)
	}
	next := 0
	try := func(name string, want bool, change func()) {
		l.Helper()
		l.stop(c)
		change()
		before, conns := len(l.got(receiver).rows), l.got(receiver).conns
		l.docker("start", c)
		time.Sleep(500 * time.Millisecond)
		l.send(c, next, 4)
		next += 4 * perDatagram
		if want {
			eventually(l.T, name, func() bool { return len(l.got(receiver).rows) == before+4*perDatagram })
		} else {
			eventually(l.T, name, func() bool { n, _ := l.totals(c); return n["connect_failures"] > 1 && n["queued"] > 0 })
			if r := l.got(receiver); len(r.rows) != before || r.conns != conns {
				l.Fatalf("%s: the receiver was reached", name)
			}
		}
		l.Logf("%s: connected=%v", name, want)
	}
	mode := func(path string, m os.FileMode) func() {
		return func() {
			if err := os.Chmod(path, m); err != nil {
				l.Fatal(err)
			}
		}
	}
	try("directory 0750, socket 0660, shared group", true, func() {})
	try("socket 0666", false, mode(socket, 0o666))
	try("socket 0600 of another user", false, mode(socket, 0o600))
	try("directory 0777", false, func() { mode(socket, 0o660)(); mode(l.dir, 0o777)() })
	try("directory 0700 of another user", false, mode(l.dir, 0o700))
	try("restored", true, mode(l.dir, 0o750))
}

// TestContainerHelper is the exporter or the receiver inside a container.
func TestContainerHelper(t *testing.T) {
	switch os.Getenv("FLOWWATCH_HELPER") {
	case "send":
		helperSend(t)
	case "receive":
		helperReceive(t)
	default:
		t.Skip("runs only inside TestContainer")
	}
	os.Exit(0)
}

func helperSend(t *testing.T) {
	first, _ := strconv.Atoi(os.Getenv("FIRST"))
	count, _ := strconv.Atoi(os.Getenv("COUNT"))
	conn, err := net.DialUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 2), Port: 40000}, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 2055})
	if err != nil {
		t.Fatal(err)
	}
	now := func() uint32 { return uint32(time.Now().Unix()) }
	conn.Write(message(1, uint32(first), now(), set(2, words(256, 6, 8, 4, 12, 4, 7, 2, 11, 2, 4, 1, 1, 8))))
	for i := range count {
		var body []byte
		for j := range perDatagram {
			body = append(body, bytes.Join([][]byte{ip("192.0.2.66"), ip("198.51.100.66"), be(2, 50000), be(2, 443), be(1, 6), be(8, uint64(first+i*perDatagram+j+1))}, nil)...)
		}
		if _, err := conn.Write(message(1, uint32(first+i*perDatagram), now(), set(256, body))); err != nil {
			t.Fatal(err)
		}
		time.Sleep(500 * time.Microsecond) // stay within the socket buffer
	}
}

// helperReceive follows the rules a real receiver must: create the socket
// without a moment of wider access, and ignore an unfinished last line.
func helperReceive(t *testing.T) {
	delay, _ := time.ParseDuration(os.Getenv("DELAY"))
	os.Remove(labSocket) // left behind by a crash
	syscall.Umask(0o117)
	l, err := net.Listen("unix", labSocket)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Println("listening")
	for {
		conn, err := l.Accept()
		if err != nil {
			t.Fatal(err)
		}
		fmt.Println("connection")
		r := bufio.NewReader(conn)
		for {
			line, err := r.ReadBytes('\n')
			if err != nil {
				if len(line) > 0 {
					fmt.Println("cut")
				}
				if err != io.EOF {
					fmt.Println("read failed")
				}
				break
			}
			var row struct {
				Kind    string
				Session string `json:"session_id"`
				Flow    struct {
					Bytes string `json:"bytes_delta"`
				}
			}
			if err := json.Unmarshal(line, &row); err != nil {
				t.Fatal("invalid row")
			}
			if row.Flow.Bytes == "" {
				row.Flow.Bytes = "-"
			}
			if os.Getenv("RAW") != "" {
				os.Stdout.Write(line)
			}
			fmt.Println(row.Kind, row.Flow.Bytes, row.Session)
			time.Sleep(delay)
		}
		conn.Close()
	}
}
