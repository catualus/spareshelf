// Package secrets stores repository passwords on disk wrapped with Windows
// DPAPI, so the plaintext never sits in a file, an environment variable that
// outlives the process, or a config the user might sync somewhere.
//
// DPAPI binds the wrapped blob to this Windows user on this machine. That is
// the security property we want and also its limitation: a dead drive takes the
// key with it. It is a convenience beside the recovery sheet, or a password
// manager, never a replacement for them.
package secrets

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/catualus/spareshelf/internal/home"
)

// entropy is mixed into every blob. It is no secret, since it is in this source
// file, and it protects nothing by itself. What protects the passwords is that
// Windows opens them only for this account: a program that runs as this user can
// open them too.
//
// It has the name that Spareshelf had once, and must keep it: with any other text
// no password stored so far opens.
var entropy = []byte("filesync/v1/repo-password")

// Store is a directory of DPAPI-wrapped secrets.
type Store struct{ Dir string }

// DefaultStore puts secrets under %LOCALAPPDATA%\Spareshelf\secrets.
func DefaultStore() (*Store, error) {
	dir, err := home.Local("secrets")
	if err != nil {
		return nil, fmt.Errorf("locate local app data: %w", err)
	}
	return &Store{Dir: dir}, nil
}

func (s *Store) path(name string) (string, error) {
	if name == "" { // storage that nobody has given a password yet
		return "", fmt.Errorf("%w: it has no name", ErrNotFound)
	}
	// Names become filenames, so refuse anything that could escape the directory.
	if strings.ContainsAny(name, `/\:*?"<>|`) || name == "." || name == ".." {
		return "", fmt.Errorf("invalid secret name %q", name)
	}
	return filepath.Join(s.Dir, name+".dpapi"), nil
}

// Set wraps value and writes it, replacing any existing secret of that name.
func (s *Store) Set(name, value string) error {
	p, err := s.path(name)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return fmt.Errorf("create secret store: %w", err)
	}

	blob, err := protect([]byte(value), entropy)
	if err != nil {
		return err
	}

	// Write to a temp file and rename, so an interrupted write cannot leave a
	// truncated blob where a working password used to be.
	tmp, err := os.CreateTemp(s.Dir, ".tmp-*")
	if err != nil {
		return fmt.Errorf("create temp secret: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName) // no-op once the rename succeeds

	if _, err := tmp.Write(blob); err != nil {
		tmp.Close()
		return fmt.Errorf("write secret: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return fmt.Errorf("sync secret: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close secret: %w", err)
	}
	if err := os.Chmod(tmpName, 0o600); err != nil {
		return fmt.Errorf("chmod secret: %w", err)
	}
	if err := os.Rename(tmpName, p); err != nil {
		return fmt.Errorf("install secret: %w", err)
	}
	return nil
}

// ErrNotFound means no secret of that name is stored.
var ErrNotFound = errors.New("secret not found")

// ErrSealed means that one is, and that Windows does not open it any more: it came over from
// another PC or account, or somebody else reset the Windows password. It is of no use to
// anybody, so another may take its place.
var ErrSealed = errors.New("Windows does not open it any more")

// Get unwraps a stored secret.
func (s *Store) Get(name string) (string, error) {
	p, err := s.path(name)
	if err != nil {
		return "", err
	}
	blob, err := os.ReadFile(p)
	if err != nil {
		if os.IsNotExist(err) {
			return "", fmt.Errorf("%q: %w", name, ErrNotFound)
		}
		return "", fmt.Errorf("read secret: %w", err)
	}
	plain, err := unprotect(blob, entropy)
	if err != nil {
		return "", fmt.Errorf("unwrap %q: %w: %w", name, ErrSealed, err)
	}
	return string(plain), nil
}

// Lacks reports a secret that is not there, or no longer of use to anybody.
func (s *Store) Lacks(name string) bool {
	_, err := s.Get(name)
	return errors.Is(err, ErrNotFound) || errors.Is(err, ErrSealed)
}

// Has reports whether a secret exists, without unwrapping it.
func (s *Store) Has(name string) bool {
	p, err := s.path(name)
	if err != nil {
		return false
	}
	_, err = os.Stat(p)
	return err == nil
}

// Modified is when a secret was last set: Set writes a new file each time.
// It says nothing about the value, so a record of it can be kept anywhere.
func (s *Store) Modified(name string) (time.Time, error) {
	p, err := s.path(name)
	if err != nil {
		return time.Time{}, err
	}
	info, err := os.Stat(p)
	if err != nil {
		if os.IsNotExist(err) {
			return time.Time{}, fmt.Errorf("%q: %w", name, ErrNotFound)
		}
		return time.Time{}, err
	}
	return info.ModTime(), nil
}

// Delete removes a secret. Missing is not an error.
func (s *Store) Delete(name string) error {
	p, err := s.path(name)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("delete secret: %w", err)
	}
	return nil
}
