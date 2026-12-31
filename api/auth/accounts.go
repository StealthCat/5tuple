package auth

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/alexedwards/argon2id"
	"github.com/gofrs/flock"
)

type Role string

const (
	Viewer Role = "viewer"
	Admin  Role = "admin"
)

func (r Role) valid() bool { return r == Viewer || r == Admin }

var (
	ErrInvalidName    = errors.New("name must be 1 to 64 characters: a-z, 0-9, dot, dash, underscore or @, starting with a letter or digit")
	ErrInvalidRole    = errors.New("role must be viewer or admin")
	ErrPasswordLength = fmt.Errorf("password must be %d to %d characters", minPassword, maxPassword)
	ErrNameTaken      = errors.New("name is already in use")
	ErrNotFound       = errors.New("no such account")
	ErrLastAdmin      = errors.New("at least one enabled admin must remain")
	ErrNotEmpty       = errors.New("accounts already exist, use recover instead")
)

const (
	minPassword = 15
	maxPassword = 128
)

var namePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._@-]{0,63}$`)

// OWASP's argon2id recommendation. One hash uses 19 MiB.
var hashParams = &argon2id.Params{Memory: 19 * 1024, Iterations: 2, Parallelism: 1, SaltLength: 16, KeyLength: 32}

type account struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Role     Role   `json:"role"`
	Disabled bool   `json:"disabled"`
	Verifier string `json:"verifier"`
	// Stamp changes with the password, role or disabled state. A session
	// carries the stamp it was created under and ends when they differ.
	Stamp string `json:"stamp"`
}

type accountFile struct {
	Version  int       `json:"version"`
	Accounts []account `json:"accounts"`
}

// Accounts is a small account file. It is read on every use, so changes made
// by the command-line tool apply to a running service at once.
type Accounts struct{ path string }

func OpenAccounts(path string) *Accounts { return &Accounts{path} }

// Bootstrap creates the first admin. It fails if any account exists.
func (a *Accounts) Bootstrap(name, password string) (id string, err error) {
	return a.put(name, password, func(list []account) error {
		if len(list) > 0 {
			return ErrNotEmpty
		}
		return nil
	})
}

// Recover gives an account a new password, enables it and makes it an admin.
// It creates the account if needed and ends the account's sessions.
func (a *Accounts) Recover(name, password string) (id string, err error) {
	return a.put(name, password, func([]account) error { return nil })
}

func (a *Accounts) put(name, password string, allowed func([]account) error) (string, error) {
	name, err := cleanName(name)
	if err != nil {
		return "", err
	}
	verifier, err := newVerifier(password)
	if err != nil {
		return "", err
	}
	var id string
	err = a.update(func(list []account) ([]account, error) {
		if err := allowed(list); err != nil {
			return nil, err
		}
		i := slices.IndexFunc(list, func(x account) bool { return x.Name == name })
		if i < 0 {
			i = len(list)
			list = append(list, account{ID: rand.Text(), Name: name})
		}
		x := &list[i]
		x.Role, x.Disabled, x.Verifier, x.Stamp = Admin, false, verifier, rand.Text()
		id = x.ID
		return list, nil
	})
	return id, err
}

func (a *Accounts) load() ([]account, error) {
	info, err := os.Stat(a.path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, errors.New("cannot read the accounts file")
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		return nil, errors.New("the accounts file must be accessible by its owner only")
	}
	b, err := os.ReadFile(a.path)
	if err != nil {
		return nil, errors.New("cannot read the accounts file")
	}
	var f accountFile
	if json.Unmarshal(b, &f) != nil || f.Version != 1 {
		return nil, errors.New("the accounts file is damaged or has an unsupported version")
	}
	for i, x := range f.Accounts {
		duplicate := slices.ContainsFunc(f.Accounts[:i], func(y account) bool { return y.ID == x.ID || y.Name == x.Name })
		if x.ID == "" || x.Stamp == "" || !x.Role.valid() || !namePattern.MatchString(x.Name) || duplicate {
			return nil, errors.New("the accounts file has an invalid account")
		}
	}
	return f.Accounts, nil
}

// update applies change under a lock shared with other processes and replaces
// the file in one step.
func (a *Accounts) update(change func([]account) ([]account, error)) error {
	lock := flock.New(a.path+".lock", flock.SetPermissions(0o600))
	if err := lock.Lock(); err != nil {
		return errors.New("cannot lock the accounts file")
	}
	defer lock.Close()
	list, err := a.load()
	if err != nil {
		return err
	}
	had := hasAdmin(list)
	if list, err = change(list); err != nil {
		return err
	}
	if had && !hasAdmin(list) {
		return ErrLastAdmin
	}
	b, err := json.MarshalIndent(accountFile{1, list}, "", "  ")
	if err != nil {
		return err
	}
	if err := replace(a.path, append(b, '\n')); err != nil {
		return errors.New("cannot write the accounts file")
	}
	return nil
}

func replace(path string, b []byte) (err error) {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".accounts-*") // mode 0600
	if err != nil {
		return err
	}
	defer func() {
		tmp.Close()
		if err != nil {
			os.Remove(tmp.Name())
		}
	}()
	if _, err = tmp.Write(b); err != nil {
		return err
	}
	if err = tmp.Sync(); err != nil {
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func hasAdmin(list []account) bool {
	return slices.ContainsFunc(list, func(x account) bool { return x.Role == Admin && !x.Disabled })
}

func cleanName(name string) (string, error) {
	name = strings.ToLower(strings.TrimSpace(name))
	if !namePattern.MatchString(name) {
		return "", ErrInvalidName
	}
	return name, nil
}

func newVerifier(password string) (string, error) {
	if n := utf8.RuneCountInString(password); n < minPassword || n > maxPassword {
		return "", ErrPasswordLength
	}
	return argon2id.CreateHash(password, hashParams)
}
