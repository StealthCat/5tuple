// Package recovery verifies disposable aggregate fixtures. It never connects to a store.
package recovery

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"time"
)

const maxSize = 8 << 20

var refused = errors.New("offline verification refused")
var opaque = regexp.MustCompile("^[a-z][a-z0-9_-]{0,31}$")

type Identity struct {
	Version    int    `json:"version"`
	Source     string `json:"source"`
	Generation string `json:"generation"`
	Start      uint64 `json:"start_revision"`
}
type Checkpoint struct {
	Identity
	Revision uint64 `json:"revision"`
	Manifest string `json:"manifest_sha256"`
	Changes  string `json:"changes_sha256"`
}
type Change struct {
	Identity
	Revision  uint64 `json:"revision"`
	Effective string `json:"effective_utc"`
	Scope     string `json:"scope"`
	Action    string `json:"action"`
	Phase     string `json:"phase"`
	Gateway   string `json:"gateway,omitempty"`
	Seconds   int    `json:"seconds,omitempty"`
}

func digest(data []byte) string { return fmt.Sprintf("%x", sha256.Sum256(data)) }

// Accept ordinary JSON formatting, but reject duplicates, missing fields, null,
// unknown keys and case aliases. The schema has only strings and integers.
func decode(data []byte, dst any) error {
	if len(data) > maxSize || json.Unmarshal(data, dst) != nil {
		return refused
	}
	canonical, err := json.Marshal(dst)
	if err != nil {
		return refused
	}
	normalize := func(b []byte) ([]byte, error) {
		d := json.NewDecoder(bytes.NewReader(b))
		d.UseNumber()
		var v any
		if err := d.Decode(&v); err != nil {
			return nil, refused
		}
		return json.Marshal(v)
	}
	a, err := normalize(data)
	if err != nil {
		return err
	}
	b, err := normalize(canonical)
	if err != nil || !bytes.Equal(a, b) {
		return refused
	}
	// A repeated key would disappear from the decoded object.
	tokens := func(data []byte) int {
		d := json.NewDecoder(bytes.NewReader(data))
		d.UseNumber()
		n := 0
		for {
			_, err := d.Token()
			if err == io.EOF {
				return n
			}
			if err != nil {
				return -1
			}
			n++
		}
	}
	if tokens(data) != tokens(canonical) {
		return refused
	}
	return nil
}

func utc(s string) (time.Time, error) {
	t, e := time.Parse(time.RFC3339, s)
	if e != nil || t.UTC().Format(time.RFC3339) != s || t.Year() < 2000 {
		return time.Time{}, refused
	}
	return t, nil
}

func read(path string) ([]byte, error) {
	info, e := os.Lstat(path)
	if e != nil || !info.Mode().IsRegular() || info.Size() > maxSize {
		return nil, refused
	}
	f, e := os.Open(path)
	if e != nil {
		return nil, refused
	}
	defer f.Close()
	data, e := io.ReadAll(io.LimitReader(f, maxSize+1))
	if e != nil || len(data) > maxSize {
		return nil, refused
	}
	return data, nil
}

func lock(path string) (func(), error) {
	f, e := os.OpenFile(path+".lock", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if e != nil {
		return nil, refused
	}
	if f.Close() != nil {
		return nil, refused
	}
	return func() { os.Remove(path + ".lock") }, nil
}

// Append compares the entire current journal under a single exclusive lock.
// The controller must commit the returned checkpoint independently before
// proceeding. A lost acknowledgement leaves a mismatch, never a silent retry.
// verified is the controller's evidence of successful backend completion.
func Append(path string, manifest []byte, current Checkpoint, change Change, verified bool) (Checkpoint, error) {
	var zero Checkpoint
	unlock, e := lock(path)
	if e != nil {
		return zero, e
	}
	defer unlock()
	log, e := read(path)
	if e != nil {
		return zero, e
	}
	now := time.Now().UTC()
	if _, e = replay(manifest, log, current, now, false); e != nil {
		return zero, e
	}
	if change.Phase == "complete" && !verified {
		return zero, refused
	}
	data, e := json.Marshal(change)
	if e != nil {
		return zero, refused
	}
	data = append(data, '\n')
	next := current
	next.Revision++
	updated := append(log, data...)
	next.Changes = digest(updated)
	if _, e = replay(manifest, updated, next, now, false); e != nil {
		return zero, e
	}
	f, e := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if e != nil {
		return zero, refused
	}
	_, e = f.Write(data)
	if e == nil {
		e = f.Sync()
	}
	if f.Close() != nil || e != nil {
		return zero, refused
	}
	return next, nil
}
