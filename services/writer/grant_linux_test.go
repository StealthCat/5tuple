package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/big"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// All identities are made here and live only in memory, except where a test says otherwise.

type maker struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
	pem  []byte
}

func block(kind string, b []byte) []byte { return pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: b}) }

func sign(t testing.TB, c *x509.Certificate, by *maker) *maker {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	m := &maker{key: key}
	c.SerialNumber, _ = rand.Int(rand.Reader, big.NewInt(1<<62))
	c.Subject = pkix.Name{CommonName: "TEST-ONLY"}
	if c.NotBefore.IsZero() {
		c.NotBefore, c.NotAfter = time.Now().Add(-time.Hour), time.Now().Add(time.Hour)
	}
	if by == nil {
		by = &maker{cert: c, key: key}
	}
	b, err := x509.CreateCertificate(rand.Reader, c, by.cert, &key.PublicKey, by.key)
	if err != nil {
		t.Fatal(err)
	}
	if m.cert, err = x509.ParseCertificate(b); err != nil {
		t.Fatal(err)
	}
	m.pem = block("CERTIFICATE", b)
	return m
}

func newIssuer(t testing.TB, by *maker) *maker {
	return sign(t, &x509.Certificate{IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}, by)
}

func (m *maker) files(t testing.TB, extra map[string][]byte) files {
	t.Helper()
	key, err := x509.MarshalPKCS8PrivateKey(m.key)
	if err != nil {
		t.Fatal(err)
	}
	f := files{"cert": m.pem, "key": block("PRIVATE KEY", key)}
	maps.Copy(f, extra)
	return f
}

type files map[string][]byte

func (f files) get(name string) ([]byte, error) {
	if b, ok := f[name]; ok {
		return bytes.Clone(b), nil
	}
	return nil, os.ErrNotExist
}

var roleNames = map[string]*role{"api": roleAPI, "disable": roleDisable, "enable": roleEnable, "writer": roleWriter, "maintain": roleMaintain}

// lab has one issuer per role and one for the service.
type lab struct {
	issuers map[string]*maker // "service" and the names of the roles
	server  files
	clients map[string]files
}

func newLab(t testing.TB) *lab {
	l := &lab{issuers: map[string]*maker{"service": newIssuer(t, nil)}, clients: map[string]files{}}
	trust := map[string][]byte{}
	for name, r := range roleNames {
		l.issuers[name] = newIssuer(t, nil)
		trust[r.trust] = l.issuers[name].pem
		u, _ := url.Parse(r.name)
		c := sign(t, &x509.Certificate{URIs: []*url.URL{u}, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}, l.issuers[name])
		l.clients[name] = c.files(t, map[string][]byte{"server_ca": l.issuers["service"].pem})
	}
	l.server = sign(t, &x509.Certificate{DNSNames: []string{grantName}, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}, l.issuers["service"]).files(t, trust)
	return l
}

func liveDir(t testing.TB) records {
	t.Helper()
	dir, err := os.MkdirTemp("/dev/shm", "5tuple-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	if err := errors.Join(os.Chmod(dir, 0o755), os.WriteFile(filepath.Join(dir, admission), nil, 0o644)); err != nil {
		t.Fatal(err)
	}
	return records(dir)
}

func (d records) write(t testing.TB, line string) {
	t.Helper()
	tmp := filepath.Join(string(d), "..", fmt.Sprintf("%s-%d", filepath.Base(string(d)), time.Now().UnixNano()))
	if err := errors.Join(os.WriteFile(tmp, []byte(line), 0o644), os.Chmod(tmp, 0o644), os.Rename(tmp, filepath.Join(string(d), recordName))); err != nil {
		t.Fatal(err)
	}
}

func fixture(t testing.TB, name string, into any) {
	t.Helper()
	b, err := os.ReadFile("testdata/grant/" + name)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, into); err != nil {
		t.Fatal(name, err)
	}
}

// running is a service that a test can end as a killed process would.
type running struct {
	*grantService
	addr string
	stop context.CancelFunc
	dead bool
	hook atomic.Pointer[func()] // runs when an API question has been decided, and not answered yet
}

func startGrants(t testing.TB, record, live records, server files, edit ...func(*grantService)) (*running, error) {
	t.Helper()
	s, err := newGrantService(record, live, server.get)
	if err != nil {
		return nil, err
	}
	r := &running{grantService: s}
	s.tick, s.limit = 0, 10*time.Second
	s.afterRead = func() {
		if f := r.hook.Load(); f != nil {
			(*f)()
		}
	}
	for _, f := range edit {
		f(s)
	}
	if err := s.start(); err != nil {
		return nil, err
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	r.addr, r.stop = l.Addr().String(), stop
	go func() { _ = s.serve(ctx, l) }()
	t.Cleanup(r.kill)
	return r, nil
}

// kill releases every lock. Connections must have been closed before.
func (r *running) kill() {
	if r == nil || r.dead {
		return
	}
	r.dead = true
	r.stop()
	r.own.Close()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.latched != nil {
		r.latched.Close()
	}
}

func (r *running) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.outstanding
}

// apiAnswer is an answer that the API holds.
type apiAnswer struct {
	c     *tls.Conn
	nonce string
	answer
}

var allowLine = regexp.MustCompile(`^\{"version":1,"nonce":"([0-9a-f]{32})","revision":([1-9][0-9]{0,19}),"generation":"([0-9a-f]{64})"\}\n$`)

func askAllow(addr string, id files) (*apiAnswer, error) {
	conf, err := clientTLS(id.get)
	if err != nil {
		return nil, err
	}
	raw, err := net.DialTimeout("tcp", addr, time.Second)
	if err != nil {
		return nil, err
	}
	_ = raw.SetDeadline(time.Now().Add(5 * time.Second))
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	a := &apiAnswer{c: tls.Client(strict{raw}, conf), nonce: hex.EncodeToString(b)}
	if _, err := a.c.Write([]byte(askGrant + " 1 " + a.nonce + "\n")); err != nil {
		raw.Close()
		return nil, err
	}
	out, err := io.ReadAll(io.LimitReader(a.c, 257))
	if m := allowLine.FindSubmatch(out); err == nil && m != nil && string(m[1]) == a.nonce && json.Unmarshal(out, &a.answer) == nil {
		return a, nil
	}
	raw.Close()
	if err == nil && string(out) == string(answer{Version: 1, Nonce: a.nonce}.line()) {
		return nil, errDisabled // a clear refusal
	}
	return nil, fmt.Errorf("no valid answer: %q, %v", out, err)
}

func (a *apiAnswer) done(line string) {
	_, _ = a.c.Write([]byte(line))
	a.c.Close()
}
func (a *apiAnswer) complete() { a.done("5tuple-done 1 " + a.nonce + "\n") }
func (a *apiAnswer) lose()     { a.c.NetConn().Close() }

func TestGrantRecordCases(t *testing.T) {
	var f struct {
		Generations map[string]string
		Records     []struct {
			Name, Line       string
			Valid            bool
			Drain_generation *string
		}
		Markers []struct {
			Name             string
			Markers          [][2]any
			File             *string
			Withdrawn_at_ms  float64
			Drain_generation *string
		}
	}
	fixture(t, "record-v2.json", &f)
	same := func(name, got string, want *string) {
		if want == nil && got != "" || want != nil && got != *want {
			t.Errorf("%s: asks about %q", name, got)
		}
	}
	for _, c := range f.Records {
		d := recordDir(t)
		d.write(t, c.Line)
		r, err := d.read()
		if (err == nil) != c.Valid {
			t.Errorf("%s: %v", c.Name, err)
		}
		same(c.Name, r.generation(), c.Drain_generation)
		if _, err := d.permits(); (err == nil) != (c.Valid && r.State == stateEnabled) {
			t.Errorf("%s: permits: %v", c.Name, err)
		}
	}
	for _, c := range f.Markers {
		d := recordDir(t)
		for _, m := range c.Markers {
			if err := os.WriteFile(filepath.Join(string(d), fmt.Sprintf("withdrawn-%.0f", m[0])), []byte(m[1].(string)), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if c.File != nil {
			d.write(t, *c.File)
		}
		r, err := d.read()
		if err != nil || r.State != stateWithdrawn || float64(r.WithdrawnAt) != c.Withdrawn_at_ms {
			t.Errorf("%s: %+v, %v", c.Name, r, err)
		}
		same(c.Name, r.generation(), c.Drain_generation)
	}
	if len(f.Records) < 24 || len(f.Markers) < 9 {
		t.Error("cases are missing")
	}
}

// grants are the lines of the fixtures' grants, by name.
func grants(t testing.TB) map[string]record {
	var f struct{ Generations map[string]string }
	fixture(t, "record-v2.json", &f)
	g := map[string]record{
		"A":              {1, stateEnabled, 7, 1798735490000, 0, "SYNTHETICTOKEN0000000000001", ""},
		"B":              {1, stateEnabled, 9, 1798735550000, 0, "SYNTHETICTOKEN0000000000003", ""},
		"A, other token": {1, stateEnabled, 7, 1798735490000, 0, "SYNTHETICTOKEN0000000000002", ""},
	}
	for name, r := range g {
		if r.generation() != f.Generations[name] {
			t.Fatalf("%s is not the grant of the fixtures", name)
		}
	}
	return g
}

func (r record) preparation() record {
	r.Generation, r.State = r.generation(), statePrepared
	return r
}

// The whole contract of the service, step by step, over real connections and locks.
func TestGrantServiceCases(t *testing.T) {
	var f struct {
		Scenarios []struct {
			Name               string
			Steps              [][]any
			False_confirmation bool
		}
	}
	fixture(t, "service-v2.json", &f)
	if len(f.Scenarios) < 45 {
		t.Fatalf("%d cases", len(f.Scenarios))
	}
	l, known := newLab(t), grants(t)
	for _, c := range f.Scenarios {
		t.Run(c.Name, func(t *testing.T) { playGrants(t, l, known, c.Steps) })
	}
	// The same as for a lost answer, while one is still out.
	t.Run("a new opt-in while an answer is held", func(t *testing.T) {
		playGrants(t, l, known, [][]any{{"start", "s1"}, {"record", "prepared A"}, {"live", "prepared A"}, {"ready", "s1", "A", true}, {"live", "grant A"}, {"record", "grant A"},
			{"allow", "s1", "x", true}, {"live", "marker"}, {"record", "withdrawn A"}, {"live", "empty"}, {"record", "off"}, {"record", "prepared B"}, {"live", "prepared B"},
			{"ready", "s1", "B", false}, {"complete", "x"}, {"ready", "s1", "B", false}})
	})
}

type place struct{ record, live records }

func playGrants(t *testing.T, l *lab, known map[string]record, steps [][]any) {
	rdir := recordDir(t)
	rdir.write(t, string(record{1, stateOff, 0, 0, 1798735400000, "T", ""}.line()))
	envs := []*place{{rdir, liveDir(t)}}
	services, homes, asleep := map[string]*running{}, map[string]*place{}, map[string]bool{}
	held, from := map[string]*apiAnswer{}, map[string]*running{}
	slow := map[string]func() *apiAnswer{}
	var lock *os.File
	t.Cleanup(func() {
		for _, a := range held {
			a.lose()
		}
		if lock != nil {
			lock.Close()
		}
	})
	start := func(name string) {
		s, err := startGrants(t, homes[name].record, homes[name].live, l.server)
		if err == nil {
			services[name] = s
		}
	}
	look := func() {
		for name, s := range services {
			if !asleep[name] {
				s.see()
			}
		}
	}
	line := func(what string) string {
		state, name, _ := strings.Cut(what, " ")
		switch g := known[name]; state {
		case "prepared":
			return string(g.preparation().line())
		case "grant":
			return string(g.line())
		case "withdrawn":
			return string(record{1, stateWithdrawn, 0, 0, 1798735500000, "T", g.generation()}.line())
		case "off":
			return string(record{1, stateOff, 0, 0, 1798735500000, "U", ""}.line())
		case "changing":
			return string(record{1, stateChanging, 7, 1798735490000, 0, "T", ""}.line())
		case "damaged":
			return "{"
		}
		t.Fatalf("unknown line %q", what)
		return ""
	}
	ended := func(name string, before int) {
		waitFor(t, func() bool { return from[name].count() == before-1 })
		delete(held, name)
	}
	ask := func(step []any) bool {
		s := services[step[1].(string)]
		if s == nil || s.dead {
			return false
		}
		g, ok := known[step[2].(string)]
		if !ok {
			t.Fatalf("unknown grant in %v", step)
		}
		q := map[string][2]string{"ready": {"enable", askPrepared}, "serving": {"enable", askActive}, "store": {"writer", askStore}, "promote": {"maintain", askPromote}, "drained": {"disable", askDrained}}[step[0].(string)]
		id := g.generation()
		if q[1] == askPrepared {
			id = hashOf(g.preparation().line())
		}
		return asking(roleNames[q[0]], s.addr, l.clients[q[0]].get)(context.Background(), q[1], id) == nil
	}
	for i, step := range steps {
		arg := func(n int) string { return step[n].(string) }
		got := true
		switch arg(0) {
		case "start":
			homes[arg(1)] = envs[0]
			start(arg(1))
		case "copy":
			c := &place{recordDir(t), liveDir(t)}
			b, err := os.ReadFile(filepath.Join(string(envs[0].record), recordName))
			if err != nil {
				t.Fatal(err)
			}
			c.record.write(t, string(b))
			envs = append(envs, c)
			homes[arg(1)] = c
			start(arg(1))
		case "split": // everyone else gets a new live folder with the same content
			old, fresh := envs[0].live, liveDir(t)
			b, err := os.ReadFile(filepath.Join(string(old), recordName))
			if err != nil {
				t.Fatal(err)
			}
			fresh.write(t, string(b))
			envs[0] = &place{envs[0].record, fresh}
		case "see":
			if s := services[arg(1)]; s == nil {
				start(arg(1))
			} else {
				s.see()
			}
		case "asleep":
			asleep[arg(1)] = true
		case "foreign-owner":
			f, err := os.Open(string(envs[0].live))
			if err != nil || flock(f, syscall.LOCK_EX) != nil {
				t.Fatal(err)
			}
			defer f.Close()
		case "kill":
			s := services[arg(1)]
			for name, a := range held {
				if from[name] == s {
					n := s.count()
					a.lose()
					ended(name, n)
				}
			}
			s.kill()
		case "record", "live":
			to := envs
			if len(step) == 3 {
				to = envs[1:]
			}
			for _, e := range to {
				switch {
				case arg(1) == "marker":
					if err := e.live.mark(1798735500000); err != nil {
						t.Fatal(err)
					}
				case arg(1) == "empty":
					names, _ := os.ReadDir(string(e.live))
					for _, f := range names {
						if f.Name() != admission {
							os.Remove(filepath.Join(string(e.live), f.Name()))
						}
					}
				case arg(0) == "record":
					e.record.write(t, line(arg(1)))
				case strings.HasPrefix(arg(1), "beside "):
					e.live.write(t, line("grant "+arg(1)[7:]))
				default:
					// An opt-in has both proofs before it publishes its grant.
					if name, ok := strings.CutPrefix(arg(1), "grant "); ok && arg(0) == "live" {
						for _, s := range services {
							proveAll(&s.witness, known[name])
						}
					}
					marked, _ := e.live.markers()
					e.live.write(t, line(arg(1)))
					for _, m := range marked {
						os.Remove(filepath.Join(string(e.live), m.Token))
					}
				}
			}
			look()
		case "lock":
			if lock == nil {
				var err error
				if lock, err = os.OpenFile(filepath.Join(string(envs[0].live), admission), os.O_RDWR, 0); err != nil {
					t.Fatal(err)
				}
			}
			got = flock(lock, syscall.LOCK_EX) == nil
		case "unlock":
			lock.Close()
			lock = nil
		case "allow", "allow-slow":
			s := services[arg(1)]
			if got = s != nil && !s.dead; !got {
				break
			}
			if arg(0) == "allow" {
				a, err := askAllow(s.addr, l.clients["api"])
				if got = err == nil; got {
					held[arg(2)], from[arg(2)] = a, s
				}
				break
			}
			read, goOn, out := make(chan bool), make(chan bool), make(chan *apiAnswer)
			hold := func() { read <- true; <-goOn }
			s.hook.Store(&hold)
			go func() { a, _ := askAllow(s.addr, l.clients["api"]); out <- a }()
			<-read
			from[arg(2)] = s
			slow[arg(2)] = func() *apiAnswer { s.hook.Store(nil); goOn <- true; return <-out }
		case "answer":
			if held[arg(1)] = slow[arg(1)](); held[arg(1)] == nil {
				t.Fatal("no answer")
			}
		case "complete", "lose", "complete-wrong":
			a, n := held[arg(1)], from[arg(1)].count()
			switch arg(0) {
			case "complete":
				a.complete()
			case "lose":
				a.lose()
			default:
				a.done("5tuple-done 1 " + strings.Repeat("0", 32) + "\n")
			}
			ended(arg(1), n)
		default:
			got = ask(step)
		}
		if want, ok := step[len(step)-1].(bool); ok && got != want {
			t.Errorf("step %d, %v: %t", i, step, got)
		}
	}
}

// activeLab is a service in the middle of an opt-in of grant A.
func activeLab(t *testing.T, l *lab, edit ...func(*grantService)) (*running, *place) {
	t.Helper()
	g := grants(t)["A"]
	e := &place{recordDir(t), liveDir(t)}
	e.record.write(t, string(record{1, stateOff, 0, 0, 1, "T", ""}.line()))
	s, err := startGrants(t, e.record, e.live, l.server, edit...)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range []record{g.preparation(), g} {
		e.live.write(t, string(r.line()))
		s.see()
		e.record.write(t, string(r.line()))
		s.see()
		if r != g {
			proveAll(&s.witness, g)
		}
	}
	return s, e
}

// The pairs of folders of the older contract. Each is prepared in the service's sight, so
// only the folders decide.
func TestGrantFolderCases(t *testing.T) {
	type side struct {
		Line, Kind, File_mode, Folder_mode, File_owner, Folder_owner, Folder, Filesystem, Admission_lock *string
		Extra                                                                                            []string
	}
	var f struct {
		Lines map[string]string
		Cases []struct {
			Name         string
			Record, Live side
			Same_folder  bool
			Permits      bool
		}
	}
	fixture(t, "folders-v1.json", &f)
	l, permitted := newLab(t), 0
	for _, c := range f.Cases {
		t.Run(c.Name, func(t *testing.T) {
			if (c.Record.File_owner != nil || c.Record.Folder_owner != nil || c.Live.File_owner != nil || c.Live.Folder_owner != nil) && os.Geteuid() != 0 {
				t.Skip("needs root to give a file away")
			}
			e := &place{recordDir(t), liveDir(t)}
			if c.Live.Filesystem != nil {
				e.live = recordDir(t)
				if err := os.WriteFile(filepath.Join(string(e.live), admission), nil, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			e.record.write(t, string(record{1, stateOff, 0, 0, 1, "T", ""}.line()))
			live := e.live
			if c.Same_folder {
				live = e.record
				if err := os.WriteFile(filepath.Join(string(live), admission), nil, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			s, err := startGrants(t, e.record, live, l.server)
			if err != nil {
				t.Fatal(err)
			}
			if c.Record.Line != nil {
				var r record
				if json.Unmarshal([]byte(f.Lines[*c.Record.Line]), &r) == nil && r.State == stateEnabled {
					e.record.write(t, string(r.preparation().line()))
					e.live.write(t, string(r.preparation().line()))
					s.see()
					proveAll(&s.witness, r)
				}
			}
			for dir, x := range map[records]side{e.record: c.Record, e.live: c.Live} {
				path := filepath.Join(string(dir), recordName)
				_ = os.Remove(path)
				if x.Line != nil {
					dir.write(t, f.Lines[*x.Line])
				}
				var err error
				switch {
				case x.Kind != nil && *x.Kind == "link":
					err = errors.Join(os.Rename(path, string(dir)+"-other"), os.Symlink(string(dir)+"-other", path))
					t.Cleanup(func() { os.Remove(string(dir) + "-other") })
				case x.Kind != nil:
					err = errors.Join(os.Remove(path), os.Mkdir(path, 0o755))
				case x.File_mode != nil:
					err = os.Chmod(path, 0o666)
				case x.Folder_mode != nil:
					err = os.Chmod(string(dir), 0o777)
				case x.File_owner != nil:
					err = os.Chown(path, 12345, -1)
				case x.Folder_owner != nil:
					err = os.Chown(string(dir), 12345, -1)
				case x.Folder != nil:
					err = os.RemoveAll(string(dir))
				case x.Admission_lock != nil && *x.Admission_lock == "missing":
					err = os.Remove(filepath.Join(string(dir), admission))
				case x.Admission_lock != nil:
					h, e := os.OpenFile(filepath.Join(string(dir), admission), os.O_RDWR, 0)
					if err = e; e == nil {
						t.Cleanup(func() { h.Close() })
						err = flock(h, syscall.LOCK_EX)
					}
				}
				for _, name := range x.Extra {
					err = errors.Join(err, os.WriteFile(filepath.Join(string(dir), name), nil, 0o644))
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			if c.Same_folder {
				s.live = e.record
			}
			a, err := askAllow(s.addr, l.clients["api"])
			if (err == nil) != c.Permits || err != nil && !errors.Is(err, errDisabled) {
				t.Errorf("permits %t: %v", err == nil, err)
			}
			if err == nil {
				permitted++
				if a.answer.Generation != hashOf([]byte(f.Lines[*c.Record.Line])) {
					t.Errorf("answered for %+v", a.answer)
				}
				a.complete()
			}
		})
	}
	if permitted < 4 {
		t.Errorf("only %d cases permitted", permitted)
	}
}

// exchange sends bytes as one role and returns everything that comes back.
func exchange(addr string, id files, sent string) (string, error) {
	conf, err := clientTLS(id.get)
	if err != nil {
		return "", err
	}
	raw, err := net.Dial("tcp", addr)
	if err != nil {
		return "", err
	}
	defer raw.Close()
	_ = raw.SetDeadline(time.Now().Add(3 * time.Second))
	c := tls.Client(strict{raw}, conf)
	if _, err := c.Write([]byte(sent)); err != nil {
		return "", err
	}
	if !strings.HasSuffix(sent, "\n") {
		_ = c.CloseWrite()
	}
	b, err := io.ReadAll(c)
	return string(b), err
}

func TestGrantWireCases(t *testing.T) {
	var v1 struct {
		Challenge             string
		Requests, Completions []struct {
			Name, Bytes string
			Valid       bool
			Drained     bool
		}
	}
	fixture(t, "wire-v1.json", &v1)
	var f struct {
		Attempt   string
		Questions []struct {
			Name, Bytes string
			Answered    bool
		}
		Answers []struct {
			Name, Question, Bytes, Then string
			Accepted                    bool
		}
		Frames []struct{ Question, Answer, Names string }
		Roles  []struct {
			Role, Name, Directory, Trust_file string
			Places                            int
			Questions                         []string
		}
		Places struct{ All, Unidentified int }
	}
	fixture(t, "wire-v2.json", &f)
	l, g := newLab(t), grants(t)["A"]
	s, _ := activeLab(t, l)

	// The table of roles in the program is the one of the contract.
	sum := f.Places.Unidentified
	for _, c := range f.Roles {
		r := roleNames[c.Role]
		if r.name != c.Name || r.dir != c.Directory || r.trust != c.Trust_file || r.places != c.Places || len(r.questions) != len(c.Questions) {
			t.Errorf("%+v is not %+v", r, c)
		}
		sum += r.places
	}
	if sum != f.Places.All || sum != maxPlaces || f.Places.Unidentified != maxUnknown || len(f.Roles) != len(grantRoles) {
		t.Errorf("%d places", sum)
	}

	for _, c := range f.Questions {
		out, err := exchange(s.addr, l.clients["writer"], c.Bytes)
		want := ""
		if c.Answered {
			want = strings.Replace(c.Bytes, askStore, "5tuple-storing", 1)
		}
		if out != want || c.Answered && err != nil {
			t.Errorf("question %q: %q, %v", c.Name, out, err)
		}
	}
	for _, c := range v1.Requests {
		out, err := exchange(s.addr, l.clients["api"], c.Bytes)
		if (out != "") != c.Valid {
			t.Errorf("API question %q: %q, %v", c.Name, out, err)
		}
	}
	// Every role with every question, its own and all others.
	asked := 0
	for name := range roleNames {
		for _, fr := range append(f.Frames, struct{ Question, Answer, Names string }{askGrant, "{", ""}) {
			sent := fr.Question + " 1 " + f.Attempt + " " + g.generation() + "\n"
			if fr.Question == askGrant {
				sent = askGrant + " 1 " + f.Attempt + "\n"
			}
			out, _ := exchange(s.addr, l.clients[name], sent)
			_, own := roleNames[name].questions[fr.Question]
			own = own && fr.Question != askDrained && fr.Question != askPrepared // not now: it is active
			if strings.HasPrefix(out, fr.Answer) != own || !own && out != "" {
				t.Errorf("%s asks %s: %q", name, fr.Question, out)
			}
			asked++
		}
	}
	if asked != 30 {
		t.Errorf("%d combinations", asked)
	}

	// What the client accepts from a service.
	conf, _, err := serverTLS(l.server.get)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range f.Answers {
		addr := fakeGrant(t, conf, func(c2 *tls.Conn, sent string) {
			out := c.Bytes // with the attempt of this question
			if parts := strings.Fields(sent); len(parts) == 4 {
				out = strings.ReplaceAll(out, f.Attempt, parts[2])
			}
			_, _ = c2.Write([]byte(out))
			switch c.Then {
			case "end":
				_ = c2.CloseWrite()
				_, _ = io.ReadAll(c2)
			case "reset":
				_ = c2.NetConn().(*net.TCPConn).SetLinger(0)
			default:
				time.Sleep(1200 * time.Millisecond)
			}
		})
		began := time.Now()
		err := asking(roleWriter, addr, l.clients["writer"].get)(context.Background(), askStore, g.generation())
		if (err == nil) != c.Accepted || time.Since(began) > 1500*time.Millisecond {
			t.Errorf("answer %q: %v after %s", c.Name, err, time.Since(began))
		}
	}

	// Completions. Each case needs a service of its own, because an uncertain end stays.
	for _, c := range v1.Completions {
		s, e := activeLab(t, l)
		a, err := askAllow(s.addr, l.clients["api"])
		if err != nil {
			t.Fatal(err)
		}
		a.done(strings.ReplaceAll(c.Bytes, v1.Challenge, a.nonce))
		waitFor(t, func() bool { return s.count() == 0 })
		if err := e.live.mark(1798735500000); err != nil {
			t.Fatal(err)
		}
		err = asking(roleDisable, s.addr, l.clients["disable"].get)(context.Background(), askDrained, g.generation())
		if (err == nil) != c.Drained {
			t.Errorf("completion %q: %v", c.Name, err)
		}
		f, _ := os.OpenFile(filepath.Join(string(e.live), admission), os.O_RDWR, 0)
		if (flock(f, syscall.LOCK_EX) == nil) != c.Drained {
			t.Errorf("completion %q: the lock does not say the same", c.Name)
		}
		f.Close()
	}
}

func fakeGrant(t *testing.T, conf *tls.Config, answer func(c *tls.Conn, sent string)) string {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			raw, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer raw.Close()
				c := tls.Server(raw, conf)
				b := make([]byte, 200)
				if n, err := c.Read(b); err == nil {
					answer(c, string(b[:n]))
				}
			}()
		}
	}()
	return l.Addr().String()
}

func TestGrantIdentities(t *testing.T) {
	var f struct {
		Identities []struct {
			Name, Issuer, Validity   string
			Uris, Dns, Ips, Purposes []string
			Ca                       bool
			Accepted_as              *string
		}
		Server_identities []struct {
			Name, Issuer, Validity   string
			Uris, Dns, Ips, Purposes []string
			Ca, Accepted             bool
		}
		Server_connections []struct{ Name string }
		Start              []struct {
			Name                          string
			Same_issuer, Missing, Damaged []string
			Two_issuers_in                string
			Starts                        bool
			Refused_roles                 []string
		}
	}
	fixture(t, "wire-v2.json", &f)
	l, g := newLab(t), grants(t)["A"]
	s, _ := activeLab(t, l)
	try := func(addr string, id files) (accepted []string) {
		for name, r := range roleNames {
			for q := range r.questions {
				sent := q + " 1 " + strings.Repeat("0", 32) + " " + g.generation() + "\n"
				if q == askGrant {
					sent = askGrant + " 1 " + strings.Repeat("0", 32) + "\n"
				}
				// The end of the stream without bytes is a refusal by role or state. A failed
				// handshake is an error.
				if _, err := exchange(addr, id, sent); err == nil && !slices.Contains(accepted, name) {
					accepted = append(accepted, name)
				}
			}
		}
		return accepted
	}
	purposes := map[string]x509.ExtKeyUsage{"client": x509.ExtKeyUsageClientAuth, "server": x509.ExtKeyUsageServerAuth}
	make := func(t *testing.T, issuer, validity string, uris, dns, ips, use []string, ca bool) files {
		c := &x509.Certificate{DNSNames: dns, IsCA: ca, BasicConstraintsValid: true}
		for _, u := range uris {
			c.URIs = append(c.URIs, &url.URL{Scheme: strings.SplitN(u, ":", 2)[0], Opaque: strings.SplitN(u, ":", 2)[1]})
		}
		for _, ip := range ips {
			c.IPAddresses = append(c.IPAddresses, net.ParseIP(ip))
		}
		for _, p := range use {
			c.ExtKeyUsage = append(c.ExtKeyUsage, purposes[p])
		}
		switch validity {
		case "expired":
			c.NotBefore, c.NotAfter = time.Now().Add(-2*time.Hour), time.Now().Add(-time.Hour)
		case "future":
			c.NotBefore, c.NotAfter = time.Now().Add(time.Hour), time.Now().Add(2*time.Hour)
		}
		by := l.issuers[issuer]
		switch issuer {
		case "unknown":
			by = newIssuer(t, nil)
		case "itself":
			by = nil
		case "intermediate of writer":
			by = newIssuer(t, l.issuers["writer"])
		case "intermediate of service":
			by = newIssuer(t, l.issuers["service"])
		}
		m := sign(t, c, by)
		if strings.HasPrefix(issuer, "intermediate") {
			m.pem = append(m.pem, by.pem...)
		}
		return m.files(t, map[string][]byte{"server_ca": l.issuers["service"].pem})
	}
	for _, c := range f.Identities {
		got := try(s.addr, make(t, c.Issuer, c.Validity, c.Uris, c.Dns, c.Ips, c.Purposes, c.Ca))
		if c.Accepted_as == nil && len(got) > 0 || c.Accepted_as != nil && len(got) == 0 {
			t.Errorf("%s: %v", c.Name, got)
		}
		if c.Accepted_as != nil {
			r := identify(s.trust, parseCert(t, make(t, c.Issuer, c.Validity, c.Uris, c.Dns, c.Ips, c.Purposes, c.Ca)["cert"]))
			if r != roleNames[*c.Accepted_as] {
				t.Errorf("%s: taken for %+v", c.Name, r)
			}
		}
	}

	// Without a certificate, with an older version, in plain text, and with a saved session.
	pool := x509.NewCertPool()
	pool.AddCert(l.issuers["service"].cert)
	base := tls.Config{RootCAs: pool, ServerName: grantName}
	own, err := identity(l.clients["writer"].get)
	if err != nil {
		t.Fatal(err)
	}
	for name, edit := range map[string]func(*tls.Config){
		"no certificate": func(*tls.Config) {},
		"TLS 1.2":        func(c *tls.Config) { c.Certificates, c.MaxVersion = []tls.Certificate{own}, tls.VersionTLS12 },
	} {
		conf := base.Clone()
		edit(conf)
		c, err := tls.Dial("tcp", s.addr, conf)
		if err == nil {
			_ = c.SetDeadline(time.Now().Add(2 * time.Second))
			_, err = c.Read([]byte{0}[:])
			c.Close()
		}
		if err == nil || errors.Is(err, io.EOF) {
			t.Errorf("%s: %v", name, err)
		}
	}
	conf := base.Clone()
	conf.Certificates, conf.ClientSessionCache = []tls.Certificate{own}, tls.NewLRUClientSessionCache(8)
	for range 3 {
		c, err := tls.Dial("tcp", s.addr, conf)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = c.Write([]byte("x\n"))
		_, _ = io.ReadAll(c)
		if c.ConnectionState().DidResume {
			t.Error("a session was resumed")
		}
		c.Close()
	}
	raw, err := net.Dial("tcp", s.addr)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = raw.Write([]byte(askStore + " 1 " + strings.Repeat("0", 32) + " " + g.generation() + "\n"))
	_ = raw.SetDeadline(time.Now().Add(2 * time.Second))
	if b, _ := io.ReadAll(raw); bytes.Contains(b, []byte("5tuple")) {
		t.Error("answered in plain text")
	}
	raw.Close()

	// What every role refuses from a service.
	believe := func(addr string, id files) error {
		conf, err := clientTLS(id.get)
		if err != nil {
			return err
		}
		raw, err := net.Dial("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		defer raw.Close()
		_ = raw.SetDeadline(time.Now().Add(time.Second))
		return tls.Client(strict{raw}, conf).Handshake()
	}
	echo := func(c *tls.Conn, sent string) {
		_, _ = c.Write([]byte(strings.Replace(sent, askStore, "5tuple-storing", 1)))
		_ = c.CloseWrite()
		_, _ = io.ReadAll(c)
	}
	if len(f.Server_identities) != 18 {
		t.Error("cases are missing")
	}
	for _, c := range f.Server_identities {
		id := maps.Clone(l.server)
		maps.Copy(id, make(t, c.Issuer, c.Validity, c.Uris, c.Dns, c.Ips, c.Purposes, c.Ca))
		conf, _, err := serverTLS(id.get)
		if err != nil {
			t.Fatal(err)
		}
		addr := fakeGrant(t, conf, echo)
		for name := range roleNames {
			if err := believe(addr, l.clients[name]); (err == nil) != c.Accepted {
				t.Errorf("%s, service with %s: %v", name, c.Name, err)
			}
		}
		if err := asking(roleWriter, addr, l.clients["writer"].get)(context.Background(), askStore, g.generation()); (err == nil) != c.Accepted {
			t.Errorf("service with %s: %v", c.Name, err)
		}
	}
	for _, c := range f.Server_connections {
		conf, _, err := serverTLS(l.server.get)
		if err != nil {
			t.Fatal(err)
		}
		more := newIssuer(t, nil).pem
		for name := range roleNames {
			id := maps.Clone(l.clients[name])
			addr := ""
			switch c.Name {
			case "no TLS":
				plain, err := net.Listen("tcp", "127.0.0.1:0")
				if err != nil {
					t.Fatal(err)
				}
				defer plain.Close()
				go func() {
					if c, err := plain.Accept(); err == nil {
						_, _ = io.Copy(c, c)
						c.Close()
					}
				}()
				addr = plain.Addr().String()
			case "TLS 1.2":
				old := conf.Clone()
				old.MinVersion, old.MaxVersion = tls.VersionTLS12, tls.VersionTLS12
				addr = fakeGrant(t, old, echo)
			case "client has no server_ca":
				delete(id, "server_ca")
				addr = s.addr
			case "client's server_ca holds two issuers":
				id["server_ca"] = append(bytes.Clone(id["server_ca"]), more...)
				addr = s.addr
			default:
				t.Fatalf("unknown case %q", c.Name)
			}
			if believe(addr, id) == nil {
				t.Errorf("%s, %s: accepted", name, c.Name)
			}
		}
	}

	for _, c := range f.Start {
		id := maps.Clone(l.server)
		for _, name := range c.Missing {
			delete(id, name)
		}
		for _, name := range c.Damaged {
			id[name] = []byte("x")
		}
		if len(c.Same_issuer) == 2 {
			id[c.Same_issuer[1]] = id[c.Same_issuer[0]]
		}
		if c.Two_issuers_in != "" {
			id[c.Two_issuers_in] = append(bytes.Clone(id[c.Two_issuers_in]), newIssuer(t, nil).pem...)
		}
		_, trust, err := serverTLS(id.get)
		if (err == nil) != c.Starts {
			t.Errorf("%s: %v", c.Name, err)
		}
		for name, r := range roleNames {
			if err == nil && (trust[r] == nil) != slices.Contains(c.Refused_roles, name) {
				t.Errorf("%s: %s", c.Name, name)
			}
		}
	}
}

func parseCert(t *testing.T, b []byte) []*x509.Certificate {
	p, _ := pem.Decode(b)
	c, err := x509.ParseCertificate(p.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	return []*x509.Certificate{c}
}

func TestGrantPlaces(t *testing.T) {
	var f struct {
		Place_cases []struct {
			Name  string
			Steps [][3]any
		}
	}
	fixture(t, "wire-v2.json", &f)
	if len(f.Place_cases) < 8 {
		t.Fatal("cases are missing")
	}
	l, g := newLab(t), grants(t)["A"]
	for _, c := range f.Place_cases {
		t.Run(c.Name, func(t *testing.T) {
			s, _ := activeLab(t, l, func(s *grantService) { s.limit = time.Minute }) // so that nothing ends by itself
			used := func() (n int) {
				s.places.Lock()
				defer s.places.Unlock()
				for _, k := range s.places.role {
					n += k
				}
				return n + s.places.unknown
			}
			var held []*apiAnswer
			for i, step := range c.Steps {
				before, got := used(), false
				switch step[0] {
				case "silent":
					raw, err := net.Dial("tcp", s.addr)
					if err != nil {
						t.Fatal(err)
					}
					defer raw.Close()
					_ = raw.SetReadDeadline(time.Now().Add(150 * time.Millisecond))
					_, err = raw.Read(make([]byte, 1))
					got = errors.Is(err, os.ErrDeadlineExceeded)
				case "identified":
					conf, err := clientTLS(l.clients[step[1].(string)].get)
					if err != nil {
						t.Fatal(err)
					}
					raw, err := net.Dial("tcp", s.addr)
					if err != nil {
						t.Fatal(err)
					}
					defer raw.Close()
					got = tls.Client(strict{raw}, conf).Handshake() == nil
					waitFor(t, func() bool { return used() == before+1 })
				case "hold":
					a, err := askAllow(s.addr, l.clients["api"])
					if got = err == nil; got {
						defer a.lose()
						held = append(held, a)
					}
				case "ask":
					r := roleNames[step[1].(string)]
					q, answers := "", ""
					for q, answers = range r.questions {
						break
					}
					// A refusal by the state still shows that there was a place.
					out, err := exchange(s.addr, l.clients[step[1].(string)], q+" 1 "+strings.Repeat("0", 32)+" "+g.generation()+"\n")
					got = err == nil && (out == "" || strings.HasPrefix(out, answers))
					waitFor(t, func() bool { return used() == before })
				case "complete", "lose":
					a := held[int(step[1].(float64))]
					if step[0] == "complete" {
						a.complete()
					} else {
						a.lose()
					}
					waitFor(t, func() bool { return used() == before-1 })
					got = true
				}
				if got != step[2].(bool) {
					t.Errorf("step %d, %v: %t", i, step, got)
				}
				if n := used(); n > maxPlaces {
					t.Errorf("step %d: %d places", i, n)
				}
			}
		})
	}
	// Nobody keeps an unidentified place for longer than the limit.
	s, _ := activeLab(t, l, func(s *grantService) { s.limit = 200 * time.Millisecond })
	for range maxUnknown {
		raw, err := net.Dial("tcp", s.addr)
		if err != nil {
			t.Fatal(err)
		}
		defer raw.Close()
	}
	time.Sleep(50 * time.Millisecond)
	ask := func() error {
		return asking(roleWriter, s.addr, l.clients["writer"].get)(context.Background(), askStore, g.generation())
	}
	if ask() == nil {
		t.Error("a 17th place")
	}
	time.Sleep(400 * time.Millisecond)
	if err := ask(); err != nil {
		t.Errorf("places stay taken: %v", err)
	}
}

// Missing or unreadable keys, no service, no name: always a quick no.
func TestGrantUnavailable(t *testing.T) {
	l, g := newLab(t), grants(t)["A"]
	s, _ := activeLab(t, l)
	silent, err := net.Listen("tcp", "127.0.0.1:0") // accepts in the kernel and says nothing
	if err != nil {
		t.Fatal(err)
	}
	defer silent.Close()
	without := func(name string) material {
		id := maps.Clone(l.clients["writer"])
		delete(id, name)
		return id.get
	}
	for name, ask := range map[string]authority{
		"no certificate": asking(roleWriter, s.addr, without("cert")), "no key": asking(roleWriter, s.addr, without("key")), "no issuer": asking(roleWriter, s.addr, without("server_ca")),
		"no folder": asking(roleWriter, s.addr, folder("/does/not/exist")), "nobody listens": asking(roleWriter, "127.0.0.1:1", l.clients["writer"].get),
		"silence": asking(roleWriter, silent.Addr().String(), l.clients["writer"].get), "no such name": asking(roleWriter, "grant.invalid:9443", l.clients["writer"].get),
	} {
		began := time.Now()
		if err := ask(context.Background(), askStore, g.generation()); !errors.Is(err, errNotGranted) || time.Since(began) > 1300*time.Millisecond {
			t.Errorf("%s: %v after %s", name, err, time.Since(began))
		}
	}
	good := asking(roleWriter, s.addr, l.clients["writer"].get)
	if err := good(context.Background(), askStore, g.generation()); err != nil {
		t.Errorf("control: %v", err)
	}
	for _, q := range []string{askPromote, askDrained, askGrant, ""} { // not even sent
		if good(context.Background(), q, g.generation()) == nil {
			t.Errorf("the writer asked %q", q)
		}
	}
	if good(context.Background(), askStore, "") == nil {
		t.Error("asked without a generation")
	}
}

func allStacks() string {
	b := make([]byte, 1<<22)
	return string(b[:runtime.Stack(b, true)])
}

// Each role but the API has one place, which the service frees after its answer and before
// it closes the connection. So the client waits for that, but the answer counts anyway.
func TestQuestionsInARow(t *testing.T) {
	l, g := newLab(t), grants(t)["A"].generation()
	conf, _, err := serverTLS(l.server.get)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		closes, least, most time.Duration
		cancel, limit       time.Duration // during the wait, after the answer
	}{{closes: 40, least: 40, most: 90}, {closes: 1000, least: 90, most: 400}, {closes: 1000, cancel: 40, most: 90}, {closes: 1000, limit: 60, most: 100}, {closes: 40, least: 40, limit: 500, most: 300}} {
		in := must(net.Listen("tcp", "127.0.0.1:0"))
		ctx, stop := context.WithCancel(context.Background())
		if c.limit > 0 {
			ctx, stop = context.WithTimeout(ctx, c.limit*time.Millisecond)
		}
		go func() {
			raw, err := in.Accept()
			if err != nil {
				return
			}
			defer raw.Close()
			s := tls.Server(raw, conf)
			q, _ := bufio.NewReader(s).ReadString('\n')
			_, _ = s.Write([]byte(strings.Replace(q, askStore, "5tuple-storing", 1)))
			_ = s.CloseWrite()
			if c.cancel > 0 {
				time.AfterFunc(c.cancel*time.Millisecond, stop)
			}
			time.Sleep(c.closes * time.Millisecond)
		}()
		began := time.Now()
		err := asking(roleWriter, in.Addr().String(), l.clients["writer"].get)(ctx, askStore, g)
		ended := c.cancel > 0 || c.limit > 0 && c.limit < c.closes
		if took := time.Since(began); (err != nil) != ended || took < c.least*time.Millisecond || c.closes > 100 && took > c.most*time.Millisecond {
			t.Errorf("%+v: %v after %s", c, err, took)
		}
		stop()
		in.Close()
	}
	// The real service, one question right after the other.
	s, _ := activeLab(t, l)
	for i := range 300 {
		if err := asking(roleWriter, s.addr, l.clients["writer"].get)(context.Background(), askStore, g); err != nil {
			t.Fatalf("question %d: %v", i, err)
		}
	}
}
