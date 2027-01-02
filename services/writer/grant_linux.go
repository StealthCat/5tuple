package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

const tmpfsMagic = 0x01021994

// sound checks that only this user can change the folder and its record. The live folder
// must be on a temporary file system, so that no grant outlives its holders.
func (d records) sound(live bool) error {
	if !filepath.IsAbs(string(d)) {
		return errors.New("the path must be absolute")
	}
	own := func(path string, dir bool) error {
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		s, ok := info.Sys().(*syscall.Stat_t)
		if !ok || int(s.Uid) != os.Geteuid() || info.Mode().Perm()&0o022 != 0 || info.IsDir() != dir || !dir && !info.Mode().IsRegular() {
			return errors.New("others could change it")
		}
		return nil
	}
	if err := own(string(d), true); err != nil {
		return err
	}
	if err := own(filepath.Join(string(d), recordName), false); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if live {
		var fs syscall.Statfs_t
		if err := syscall.Statfs(string(d), &fs); err != nil {
			return err
		}
		if int64(fs.Type) != tmpfsMagic {
			return errors.New("the live folder must be on a temporary file system")
		}
	}
	return nil
}

// witness answers only for a grant whose whole life it has seen: first the record off and
// the live folder empty, then the preparation, then exactly that grant. Every name of a
// rule in testdata/grant/service-v2.json is one condition here.
type witness struct {
	record, live records
	checkLive    bool // false only in tests on a file system that is not temporary

	mu          sync.Mutex
	clean       bool   // nothing was ever allowed since the last look
	generation  string // of the one grant that it follows
	preparation string
	state       string // "", prepared, enabled or closed
	outstanding int    // API checks that have not ended
	latched     *os.File
	proof       proofState
	// The last look.
	agreed    record // what both folders hold, if it is the same
	withdrawn bool   // some grant is, so nothing is permitted
	ended     bool   // exactly this one is, so its drain can be confirmed
}

const closed = "closed" // this grant has ended, but its drain can still be confirmed

// look reads both folders. Record first: a grant is published there last. Call it with mu.
func (w *witness) look() {
	defer func() {
		if w.state != statePrepared {
			w.proof.end()
		}
	}()
	w.agreed, w.withdrawn, w.ended = record{}, false, false
	rec, recErr := w.record.read()
	recErr = errors.Join(recErr, w.record.sound(false))
	live, liveErr := w.live.read()
	sound := w.live.sound(w.checkLive)
	a, e1 := os.Stat(string(w.record))
	b, e2 := os.Stat(string(w.live))
	if e1 != nil || e2 != nil || os.SameFile(a, b) {
		sound = errors.Join(sound, errors.New("the two folders are one"))
	}
	liveErr = errors.Join(liveErr, sound)
	empty := sound == nil && w.live.empty()
	// The clock last. Read before a pause, it could make something late look early.
	w.proof.now = w.proof.clock()

	if recErr == nil && rec.State == stateOff && empty {
		if w.outstanding == 0 && w.latched == nil {
			w.clean, w.generation, w.preparation, w.state = true, "", "", ""
		}
		return
	}
	if recErr == nil && rec.State == stateWithdrawn || liveErr == nil && live.State == stateWithdrawn {
		w.withdrawn, w.clean = true, false
		names := func(r record, err error) bool {
			return err == nil && r.State == stateWithdrawn && r.Generation == w.generation
		}
		w.ended = w.state != "" && (names(rec, recErr) || names(live, liveErr))
		if w.state != "" {
			w.state = closed
		}
		return
	}
	if recErr != nil {
		rec = record{}
	}
	if liveErr != nil {
		live = record{}
	}
	var seen []record
	for _, r := range []record{rec, live} {
		if r.State == statePrepared || r.State == stateEnabled {
			seen = append(seen, r)
		}
	}
	if w.clean && len(seen) > 0 {
		w.clean = false
		if seen[0].State == statePrepared {
			w.generation, w.preparation, w.state = seen[0].Generation, hashOf(seen[0].line()), statePrepared
			w.proof.begin()
		}
	}
	for _, r := range seen {
		if w.state != "" && (r.generation() != w.generation || r.State == statePrepared && hashOf(r.line()) != w.preparation) {
			w.state = closed
		}
	}
	if len(seen) == 2 && seen[0] == seen[1] {
		w.agreed = seen[0]
	}
	if w.state == statePrepared {
		w.moves(rec, live)
	}
	switch {
	case w.state == statePrepared && w.agreed.State == stateEnabled && w.proof.permits():
		w.state = stateEnabled
	case w.state == stateEnabled && w.agreed.State != stateEnabled:
		w.state = closed // there is no way back, whatever the folders say later
	}
}

func (w *witness) active() bool {
	return w.state == stateEnabled && w.agreed.State == stateEnabled && !w.withdrawn
}

// answers decides every question except the API's.
func (w *witness) answers(question, id string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.look()
	switch question {
	case askPrepared:
		// Without a clock there is no yes, and a start that is already there stays.
		yes := w.follows(id) && w.proof.now >= 0
		if yes && w.proof.began == nil { // the 150 s begin before the first yes is sent
			began := w.proof.now
			w.proof.began = &began
		}
		return yes
	case askActive, askStore, askPromote:
		return w.active() && id == w.generation
	case askDrained:
		return w.ended && id == w.generation && w.outstanding == 0 && w.latched == nil
	}
	return false
}

// A check is one API answer. It counts, and holds the admission lock, before any file is read.
type check struct {
	w       *witness
	lock    *os.File
	allowed record // empty if refused
}

func (w *witness) check() *check {
	w.mu.Lock()
	w.outstanding++
	w.mu.Unlock()
	c := &check{w: w}
	f, err := os.OpenFile(filepath.Join(string(w.live), admission), os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err == nil {
		c.lock, err = f, flock(f, syscall.LOCK_SH)
	}
	if err != nil {
		return c
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.look(); w.active() {
		c.allowed = w.agreed
	}
	return c
}

// end completes the check. An uncertain one keeps its lock until this process exits. The
// count goes first, then the lock, so that whoever gets the lock finds the count right.
func (c *check) end(certain bool) {
	c.w.mu.Lock()
	if !certain && c.w.latched == nil {
		c.w.latched, c.lock = c.lock, nil
	}
	c.w.outstanding--
	c.w.mu.Unlock()
	if c.lock != nil {
		c.lock.Close()
	}
}

func flock(f *os.File, how int) error {
	for {
		if err := syscall.Flock(int(f.Fd()), how|syscall.LOCK_NB); err != syscall.EINTR {
			return err
		}
	}
}

// grantService is the only program that answers. It keeps the lock on the live folder
// itself from before its first look until it exits.
type grantService struct {
	witness
	own    *os.File
	conf   *tls.Config
	trust  map[*role]*x509.Certificate
	places struct {
		sync.Mutex
		unknown int
		role    map[*role]int
	}
	limit     time.Duration // for a handshake and question, and for each write
	hold      time.Duration // for an API answer, from its admission to its completion
	tick      time.Duration // between two looks
	afterRead func()        // test barrier: the files are read, and nothing is answered yet
}

func newGrantService(record, live records, files material) (*grantService, error) {
	s := &grantService{witness: witness{record: record, live: live, checkLive: true}, limit: grantTime, hold: holdTime, tick: 100 * time.Millisecond}
	s.places.role = map[*role]int{}
	s.proof.clock, s.proof.life = bootTime, newAttempt()
	var err error
	if s.conf, s.trust, err = serverTLS(files); err != nil {
		return nil, err
	}
	return s, nil
}

// start takes the one place for this live folder. Only what it sees afterwards counts.
func (s *grantService) start() error {
	f, err := os.Open(string(s.live))
	if err != nil {
		return errors.New("the live folder cannot be opened")
	}
	if err := flock(f, syscall.LOCK_EX); err != nil {
		f.Close()
		return errors.New("another program holds the live folder")
	}
	s.own = f
	s.see()
	return nil
}

func (s *grantService) see() {
	s.mu.Lock()
	s.look()
	s.mu.Unlock()
}

func serveGrants(ctx context.Context, record, live records, addr string, files material) error {
	s, err := newGrantService(record, live, files)
	if err != nil {
		return err
	}
	l, err := net.Listen("tcp", addr)
	if err != nil {
		return errors.New("the grant service cannot listen")
	}
	defer l.Close()
	if err := s.start(); err != nil {
		return err
	}
	return s.serve(ctx, l)
}

// serve answers until ctx ends. The process must exit afterwards: its locks are what
// keeps an uncertain answer from being taken for a completed one.
func (s *grantService) serve(ctx context.Context, l net.Listener) error {
	defer context.AfterFunc(ctx, func() { l.Close() })()
	go func() {
		for s.tick > 0 && ctx.Err() == nil {
			s.see()
			time.Sleep(s.tick)
		}
	}()
	for {
		raw, err := l.Accept()
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			time.Sleep(10 * time.Millisecond) // such as too many open files
			continue
		}
		if !s.enter() {
			raw.Close()
			continue
		}
		go s.handle(raw)
	}
}

func (s *grantService) enter() bool {
	s.places.Lock()
	defer s.places.Unlock()
	if s.places.unknown >= maxUnknown {
		return false
	}
	s.places.unknown++
	return true
}

// become moves a connection to the places of its role, in one step. Nothing waits.
func (s *grantService) become(r *role) bool {
	s.places.Lock()
	defer s.places.Unlock()
	s.places.unknown--
	if r == nil || s.places.role[r] >= r.places {
		return false
	}
	s.places.role[r]++
	return true
}

func (s *grantService) leave(r *role) {
	s.places.Lock()
	s.places.role[r]--
	s.places.Unlock()
}

var (
	question = regexp.MustCompile(`^(5tuple-[a-z]+)( 1 [0-9a-f]{32} ([0-9a-f]{64})\n)$`)
	askAPI   = regexp.MustCompile(`^5tuple-grant 1 ([0-9a-f]{32})\n$`)
)

func (s *grantService) handle(raw net.Conn) {
	defer raw.Close()
	c := tls.Server(strict{raw}, s.conf)
	_ = c.SetDeadline(time.Now().Add(s.limit))
	var r *role
	if c.Handshake() == nil {
		r = identify(s.trust, c.ConnectionState().PeerCertificates)
	}
	if !s.become(r) {
		return
	}
	leave := sync.OnceFunc(func() { s.leave(r) })
	defer leave()
	var q []byte
	for !strings.HasSuffix(string(q), "\n") {
		b := make([]byte, r.longest(q)-len(q)) // never empty: see below
		n, err := c.Read(b)
		q = append(q, b[:n]...)
		if err != nil || len(q) >= r.longest(q) && q[len(q)-1] != '\n' {
			return
		}
	}
	if r == roleAPI {
		if m := askAPI.FindSubmatch(q); m != nil {
			s.answerAPI(raw, c, string(m[1]), leave)
		}
		return
	}
	if line := s.reply(r, q); line != "" {
		if _, err := c.Write([]byte(line)); err == nil {
			_ = c.CloseWrite()
		}
		return
	}
	m := question.FindSubmatch(q)
	if m == nil || r.questions[string(m[1])] == "" || !s.answers(string(m[1]), string(m[3])) {
		_ = c.CloseWrite() // a refusal: the orderly end, and nothing else
		return
	}
	if _, err := c.Write(append([]byte(r.questions[string(m[1])]), m[2]...)); err == nil {
		_ = c.CloseWrite()
	}
}

// answer is the API's. See wire-v1.json.
type answer struct {
	Version    int    `json:"version"`
	Nonce      string `json:"nonce"`
	Revision   uint64 `json:"revision"`
	Generation string `json:"generation"`
}

func (a answer) line() []byte {
	b, _ := json.Marshal(a) // cannot fail
	return append(b, '\n')
}

func (s *grantService) answerAPI(raw net.Conn, c *tls.Conn, nonce string, leave func()) {
	admitted := time.Now()
	// Read from now on, so that a completion that comes before the answer is noticed.
	// Nothing extends this deadline, neither a slow file or write, nor bytes that arrive.
	_ = c.SetReadDeadline(admitted.Add(s.hold))
	var sending atomic.Bool
	type ending struct {
		line  []byte
		early bool
		err   error
	}
	want := "5tuple-done 1 " + nonce + "\n"
	ended := make(chan ending, 1)
	go func() {
		var e ending
		b := make([]byte, 64)
		for e.err == nil && len(e.line) <= len(want) {
			n, err := c.Read(b)
			e.early = e.early || n > 0 && !sending.Load()
			e.line, e.err = append(e.line, b[:n]...), err
		}
		ended <- e
	}()
	k := s.check()
	a := answer{Version: 1, Nonce: nonce}
	if k.allowed.State != "" {
		a.Revision, a.Generation = k.allowed.Revision, k.allowed.generation()
	}
	if s.afterRead != nil {
		s.afterRead()
	}
	_ = c.SetWriteDeadline(time.Now().Add(s.limit))
	if a.Revision == 0 {
		leave()
		k.end(true) // a refusal leaves nothing to drain
		if _, err := c.Write(a.line()); err == nil {
			_ = c.CloseWrite()
		}
		return
	}
	sending.Store(true)
	_, err := c.Write(a.line())
	if err == nil {
		err = c.CloseWrite()
	}
	if err != nil {
		raw.Close() // no completion can help any more
	}
	// The answer may be out from here on. Only its own exact completion ends it.
	e := <-ended
	certain := err == nil && e.err == io.EOF && !e.early && string(e.line) == want && time.Since(admitted) < s.hold
	if certain {
		leave()
	}
	k.end(certain) // whoever gets the place after an uncertain end finds it latched
}

// alone waits until no API answer holds the admission lock. The caller must keep the
// returned lock for as long as that matters. By itself it proves nothing: a service that
// has died holds no lock either.
func (c command) alone(ctx context.Context) (_ *os.File, err error) {
	path := filepath.Join(string(c.live), admission)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o644)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			f.Close()
		}
	}()
	for {
		if err = flock(f, syscall.LOCK_EX); err == nil {
			return f, sameFile(f, path)
		} else if err != syscall.EWOULDBLOCK {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, errors.New("an API answer with detail has not ended")
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func sameFile(f *os.File, path string) error {
	held, e1 := f.Stat()
	named, e2 := os.Lstat(path)
	if err := errors.Join(e1, e2); err != nil {
		return err
	}
	if !os.SameFile(held, named) {
		return errors.New("the admission lock was replaced")
	}
	return nil
}

// drain waits until no API answer holds detail of this grant, and the one service that saw
// the grant from its beginning confirms it. ctx limits all of it together.
func (c command) drain(ctx context.Context, generation string) (_ *os.File, err error) {
	f, err := c.alone(ctx)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			f.Close()
		}
	}()
	if err = c.ask(ctx, askDrained, generation); err != nil {
		return nil, fmt.Errorf("nobody can confirm that detail is no longer in use: %w", err)
	}
	// The answer holds for this folder and this lock only.
	r, err := c.live.read()
	if err == nil && (r.State != stateWithdrawn || r.generation() != "" && r.generation() != generation) {
		err = errChangedMeanwhile
	}
	err = errors.Join(err, sameFile(f, filepath.Join(string(c.live), admission)), ctx.Err())
	return f, err
}
