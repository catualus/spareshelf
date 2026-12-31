package storage

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// checkKey says why a key file cannot be what backups sign in with, or nil.
func checkKey(path string) error {
	switch {
	case path == "":
		return wrong("keyFile", "Pick the key to sign in with, or have Spareshelf make one.")
	case strings.EqualFold(filepath.Ext(path), ".pub"):
		return wrong("keyFile", "That is the half of the key that goes on the server. Pick the file beside it, without .pub.")
	}
	data, err := os.ReadFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return wrong("keyFile", "There is no file %s.", path)
	case err != nil:
		return wrong("keyFile", "The key could not be read: %s.", plainly(err))
	}
	block, _ := pem.Decode(data)
	switch {
	case block == nil || !strings.HasSuffix(block.Type, "PRIVATE KEY"):
		return wrong("keyFile", "That is not an SSH private key as ssh reads it. One of PuTTY's own (.ppk) has to be "+
			"exported as an OpenSSH key first.")
	case hasPassphrase(block):
		return wrong("keyFile", "That key has a password of its own, and nobody is there to type it when a backup "+
			"runs. Use a key without one, or have Spareshelf make one.")
	}
	return nil
}

// hasPassphrase reports whether a private key opens only with a password, in
// any of the three forms ssh-keygen has written one in.
func hasPassphrase(key *pem.Block) bool {
	if key.Type == "ENCRYPTED PRIVATE KEY" || strings.Contains(key.Headers["Proc-Type"], "ENCRYPTED") {
		return true
	}
	// The name of the cipher comes first, "none" for a key as it is.
	rest, ok := bytes.CutPrefix(key.Bytes, []byte("openssh-key-v1\x00"))
	if !ok || len(rest) < 4 {
		return false
	}
	n := uint64(binary.BigEndian.Uint32(rest))
	rest = rest[4:]
	return n <= uint64(len(rest)) && string(rest[:n]) != "none"
}

// Key is an SSH key of Spareshelf's own.
type Key struct {
	// Path is the key itself, which stays on this PC.
	Path string `json:"path"`
	// Public is the line that goes on the server.
	Public string `json:"public"`
}

// ownKey is its name in the .ssh folder.
const ownKey = "spareshelf_ed25519"

// keyBefore is what it is called on a PC that had it before Spareshelf had its name. Servers know
// that one, so there is no second.
const keyBefore = "filesync_ed25519"

// MakeKey is the key this PC signs in to servers with, made the first time it
// is asked for. One does for every server: it says which PC it is, and a server
// that no longer wants it takes the line out.
//
// It has no password, like any key that has to work with nobody there. Windows
// lets nobody but its owner read it, which ssh-keygen sees to, and ssh refuses a
// key that others can read.
func MakeKey(ctx context.Context, pc string) (Key, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return Key{}, err
	}
	k := Key{Path: filepath.Join(home, ".ssh", keyBefore)}
	if _, err := os.Stat(k.Path); errors.Is(err, fs.ErrNotExist) {
		k.Path = filepath.Join(home, ".ssh", ownKey)
	}
	if _, err := os.Stat(k.Path); errors.Is(err, fs.ErrNotExist) {
		if err := os.MkdirAll(filepath.Dir(k.Path), 0o700); err != nil {
			return Key{}, err
		}
		if _, err := keygen(ctx, "-q", "-t", "ed25519", "-N", "", "-C", "Spareshelf on "+pc, "-f", k.Path); err != nil {
			return Key{}, err
		}
	}
	if err := checkKey(k.Path); err != nil {
		return Key{}, err
	}
	// Read out of the key and not from the file beside it, which can be gone.
	k.Public, err = keygen(ctx, "-y", "-f", k.Path)
	return k, err
}

// keygen runs ssh-keygen, which comes with Windows.
func keygen(ctx context.Context, args ...string) (string, error) {
	c := exec.CommandContext(ctx, "ssh-keygen", args...)
	c.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 0x08000000} // CREATE_NO_WINDOW
	var said bytes.Buffer
	c.Stderr = &said
	out, err := c.Output()
	switch {
	case errors.Is(err, exec.ErrNotFound):
		return "", errors.New(noSSH)
	case err != nil:
		if s := strings.TrimSpace(said.String()); s != "" {
			err = errors.New(s)
		}
		return "", fmt.Errorf("the key could not be made: %w", err)
	}
	return strings.TrimSpace(string(out)), nil
}

// noSSH is a Windows whose SSH programs someone has taken off.
const noSSH = "This Windows has no SSH. Search for “Optional features” in Windows' settings and add “OpenSSH Client” " +
	"there. That takes an administrator."

// oldSSH is one that takes a password from nobody but a person at a console.
const oldSSH = "The SSH on this Windows is too old to sign in with a password that Spareshelf gives it. Install the " +
	"updates for Windows and try again, or use a key in place of the password."

// asksNobody reports whether the ssh on this PC is older than 8.4, the first that can be told to
// ask a program for the password (SSH_ASKPASS_REQUIRE). A Windows 10 without its updates has 8.1.
func asksNobody() bool {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c := exec.CommandContext(ctx, "ssh", "-V")
	c.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 0x08000000} // CREATE_NO_WINDOW
	said, err := c.CombinedOutput()
	return err == nil && tooOld(string(said))
}

// tooOld goes by what ssh says of itself: "OpenSSH_for_Windows_8.1p1, LibreSSL 3.0.2".
func tooOld(said string) bool {
	v := sshVersion.FindStringSubmatch(said)
	if v == nil {
		return false
	}
	major, _ := strconv.Atoi(v[1])
	minor, _ := strconv.Atoi(v[2])
	return major < 8 || major == 8 && minor < 4
}

var sshVersion = regexp.MustCompile(`^OpenSSH(?:_for_Windows)?_(\d+)\.(\d+)`)
