// Package maintenance opens and closes the window in which a repository can be
// pruned.
//
// A repository can be served by a forced command carrying --append-only, so that a
// client key cannot delete anything — which is the point, and which also means
// `restic forget --prune` fails. Pruning one therefore requires rewriting that one
// forced command, doing the work, and putting it back. Other storage needs none of
// this: see Window.Direct.
//
// What that costs is worth stating plainly rather than burying. The key used
// here is unrestricted, so anything able to run this code can already remove
// --append-only for itself. Append-only is protection against a bug in restic
// or rclone, and against the restricted keys leaking; it is not protection
// against this machine being compromised, and automating the window does not
// change that. What does survive a compromised client is snapshots that the
// storage makes of itself, as a Hetzner Storage Box can, which exist below
// anything a client can address.
//
// Given that, the job here is to make the window narrow and to make failing to
// close it impossible to miss.
package maintenance

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// Window is one repository's forced command on the storage host.
type Window struct {
	// Direct is a repository without one, which this PC can remove from at any
	// time. Nothing is opened for it and nothing has to be closed. It is said
	// outright, so that a window nobody filled in is still refused.
	Direct bool

	// Host is user@host as SSH takes it.
	Host string
	Port int
	// KeyFile is an unrestricted key that may rewrite authorized_keys.
	KeyFile string
	// Comment identifies the authorized_keys line to rewrite. It comes from the
	// restricted key's own .pub file, which is the only identifier that is
	// certain to match what is on the far end.
	Comment string
	// LeaseDir is where this machine records who holds the window open; see
	// lease.go. ForRepo sets it. Empty keeps no lease, which is what a window
	// built by hand in a test wants.
	LeaseDir string

	// remote is how the storage host is reached; nil means ssh and scp. Tests
	// set it, which is how the order of the steps that touch the live file is
	// checked without a storage box.
	remote remote
}

const authorizedKeys = ".ssh/authorized_keys"

// stagedKeys is where a new authorized_keys is written before it replaces the
// live one. See set.
const stagedKeys = authorizedKeys + ".spareshelf-new"

// remote is what the window needs of the storage host: read a file, write a
// file, run one command.
type remote interface {
	cat(ctx context.Context, path string) (string, error)
	put(ctx context.Context, body, path string) error
	run(ctx context.Context, command string) error
}

func (w Window) far() remote {
	if w.remote != nil {
		return w.remote
	}
	return sshRemote{w}
}

// A key's line is `restrict,command="rclone serve restic --stdio --append-only <folder>" ` and
// the key itself. The window is open without the flag. Somebody wrote that line on the far
// end, and it can say more than that: where the key may be used from, until when, and what
// else rclone is to be told.
const (
	served     = "rclone serve restic "
	overStdio  = "--stdio" // which the flag is put after
	appendOnly = "--append-only"
)

func (w Window) ssh(ctx context.Context, args ...string) *exec.Cmd {
	full := []string{
		"-p", fmt.Sprint(w.Port),
		"-i", w.KeyFile,
		"-o", "IdentitiesOnly=yes",
		"-o", "BatchMode=yes",
		"-o", "ConnectTimeout=15",
		w.Host,
	}
	c := exec.CommandContext(ctx, "ssh", append(full, args...)...)
	hideConsole(c)
	return c
}

// Validate reports whether this window has everything it needs.
func (w Window) Validate() error {
	switch {
	case w.Direct:
		return nil
	case w.Host == "":
		return fmt.Errorf("no storage host configured")
	case w.Comment == "":
		return fmt.Errorf("no key comment, so the line to rewrite cannot be identified")
	case w.KeyFile == "":
		return fmt.Errorf("no maintenance key configured — set one in Settings")
	}
	if _, err := os.Stat(w.KeyFile); err != nil {
		return fmt.Errorf("maintenance key %s: %w", w.KeyFile, err)
	}
	return nil
}

func (w Window) read(ctx context.Context) (string, error) {
	return w.far().cat(ctx, authorizedKeys)
}

// sshRemote reaches the storage host with the maintenance key. Each step has
// a deadline of its own; none of them can leave the live authorized_keys
// half-written, because the only step that touches it is a rename.
type sshRemote struct{ w Window }

func (r sshRemote) cat(ctx context.Context, path string) (string, error) {
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	out, err := r.w.ssh(cctx, "cat "+path).Output()
	if err != nil {
		return "", fmt.Errorf("read %s: %w", path, err)
	}
	return string(out), nil
}

func (r sshRemote) run(ctx context.Context, command string) error {
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	c := r.w.ssh(cctx, command)
	var stderr bytes.Buffer
	c.Stderr = &stderr
	if err := c.Run(); err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return fmt.Errorf("%s: %s: %w", command, msg, err)
		}
		return fmt.Errorf("%s: %w", command, err)
	}
	return nil
}

func (r sshRemote) put(ctx context.Context, body, path string) error {
	tmp, err := os.CreateTemp("", "spareshelf-authkeys-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.WriteString(body); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}

	cctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	scp := exec.CommandContext(cctx, "scp",
		"-P", fmt.Sprint(r.w.Port),
		"-i", r.w.KeyFile,
		"-o", "IdentitiesOnly=yes",
		"-o", "BatchMode=yes",
		"-o", "ConnectTimeout=15",
		tmp.Name(), r.w.Host+":"+path)
	hideConsole(scp)
	var stderr bytes.Buffer
	scp.Stderr = &stderr
	if err := scp.Run(); err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return fmt.Errorf("upload %s: %s: %w", path, msg, err)
		}
		return fmt.Errorf("upload %s: %w", path, err)
	}
	return nil
}

// IsOpen reports whether this repository's key currently lacks --append-only.
func (w Window) IsOpen(ctx context.Context) (bool, error) {
	body, err := w.read(ctx)
	if err != nil {
		return false, err
	}
	line, err := w.find(body)
	if err != nil {
		return false, err
	}
	at, err := flagIn(line)
	return err == nil && !at.set, err
}

// find returns the single authorized_keys line for this window's key.
//
// Exactly one match is required. Zero means the key is not installed and
// rewriting would be guesswork; more than one means the comment does not
// identify a line, and picking either could disable the wrong repository.
func (w Window) find(body string) (string, error) {
	var found []string
	for _, line := range strings.Split(body, "\n") {
		if strings.Contains(line, w.Comment) && strings.Contains(strings.ToLower(line), "command=") {
			found = append(found, line)
		}
	}
	switch len(found) {
	case 1:
		return found[0], nil
	case 0:
		return "", fmt.Errorf("no forced-command line for %q in %s", w.Comment, authorizedKeys)
	default:
		return "", fmt.Errorf("%d lines match %q; refusing to guess which to rewrite", len(found), w.Comment)
	}
}

// rewrite produces the new file contents with this window's line set to the
// wanted state, leaving every other byte untouched.
//
// The flag is put into the line as it stands, or taken out of it. The line was
// put together anew from what was thought to be in it, and lost whatever else it
// said: a key that could only be used from one address could then be used from
// anywhere, and for good, since closing the window did not know of it either.
func (w Window) rewrite(body string, open bool) (string, error) {
	line, err := w.find(body)
	if err != nil {
		return "", err
	}
	at, err := flagIn(line)
	if err != nil {
		return "", err
	}
	if at.set != open {
		return body, nil // already in the wanted state
	}
	const word = " " + appendOnly
	next := line[:at.pos] + word + line[at.pos:]
	if open {
		next = line[:at.pos] + line[at.pos+len(word):]
	}
	out := strings.Replace(body, line, next, 1)

	// Refuse to write anything that changed more than that.
	if without := func(s string) string { return strings.ReplaceAll(s, word, "") }; without(out) != without(body) {
		return "", fmt.Errorf("refusing to write: more than %s would change in %s", appendOnly, authorizedKeys)
	}
	return out, nil
}

// set writes the wanted state and verifies it by reading back.
func (w Window) set(ctx context.Context, open bool) error {
	if err := w.Validate(); err != nil {
		return err
	}
	body, err := w.read(ctx)
	if err != nil {
		return err
	}
	next, err := w.rewrite(body, open)
	if err != nil {
		return err
	}
	if next == body {
		return nil // already in the wanted state
	}

	// The new file is written beside the live one and renamed over it, never
	// written in place. scp writing authorized_keys directly truncates it
	// first, so an upload cut off — a timeout, Wi-Fi dropping — left it short
	// or empty, and that locks out every key on the box: the backups' and the
	// maintenance key that would be needed to put it right. A timeout here now
	// costs a stray staged file and nothing else.
	//
	// Not cancelled with the job either: once started, the steps run to an
	// end, so that what the far end holds is known when this returns.
	ctx = context.WithoutCancel(ctx)
	far := w.far()
	if err := far.put(ctx, next, stagedKeys); err != nil {
		return fmt.Errorf("%w; %s was not changed", err, authorizedKeys)
	}
	// What arrived is checked before it replaces anything: the rename is the
	// one step that cannot be taken back, so it is taken only with the whole
	// file in place.
	staged, err := far.cat(ctx, stagedKeys)
	if err != nil {
		return fmt.Errorf("could not check the uploaded %s: %w; %s was not changed", stagedKeys, err, authorizedKeys)
	}
	if staged != next {
		return fmt.Errorf("the uploaded %s is not what was sent (%d bytes of %d); %s was not changed",
			stagedKeys, len(staged), len(next), authorizedKeys)
	}
	// sshd ignores an authorized_keys others can write to, and a file made by
	// scp takes whatever mode the far end's umask gives it.
	if err := far.run(ctx, "chmod 600 "+stagedKeys); err != nil {
		return fmt.Errorf("%w; %s was not changed", err, authorizedKeys)
	}
	mvErr := far.run(ctx, "mv "+stagedKeys+" "+authorizedKeys)

	// Read back rather than trusting the upload. A window that is believed shut
	// and is not is the worst outcome this package can produce, so it is the
	// one thing checked against the far end rather than against intent. The
	// whole file is compared, not only this line: every other key in it is
	// what the backups log in with. Read back after a failed rename too — the
	// command can fail on the way back after it has run.
	vctx, vcancel := context.WithTimeout(ctx, time.Minute)
	defer vcancel()
	got, err := w.read(vctx)
	switch {
	case err != nil && mvErr != nil:
		return fmt.Errorf("replace %s: %v; and it could not be read back to see what it holds: %w",
			authorizedKeys, mvErr, err)
	case err != nil:
		return fmt.Errorf("could not verify %s after writing it: %w", authorizedKeys, err)
	case got == body && mvErr != nil:
		return fmt.Errorf("replace %s: %w; it is unchanged", authorizedKeys, mvErr)
	case got != next:
		return fmt.Errorf("%s on the storage server is neither what was there nor what was written — "+
			"check it there, or in your provider's control panel, before anything else runs (rename: %v)", authorizedKeys, mvErr)
	}
	line, err := w.find(got)
	if err != nil {
		return fmt.Errorf("could not verify %s after writing it: %w", authorizedKeys, err)
	}
	at, err := flagIn(line)
	if err != nil {
		return fmt.Errorf("could not verify %s after writing it: %w", authorizedKeys, err)
	}
	if at.set == open {
		return fmt.Errorf("wrote %s but the far end still reports append-only=%v", authorizedKeys, at.set)
	}
	return nil
}

// Open removes --append-only so the repository can be pruned.
//
// It takes the window's lease first, waiting a while for anyone who has it,
// and holds it until Close. A failed Open keeps it too: the window may be
// open all the same, and the Close that must follow gives it up.
func (w Window) Open(ctx context.Context) error {
	if err := w.Validate(); err != nil {
		return err
	}
	if err := w.acquire(ctx, leaseWait, true); err != nil {
		return err
	}
	return w.set(ctx, true)
}

// OpenByHand is Open for someone working by hand, who closes the window
// themselves: its lease outlives this process, so the window is not taken
// for abandoned once the command that opened it has exited.
func (w Window) OpenByHand(ctx context.Context) error {
	if err := w.Open(ctx); err != nil {
		return err
	}
	return w.markByHand()
}

// Close restores --append-only.
//
// Callers must defer this and must report its error. Closing uses a context of
// its own, because the usual reason a prune ends early is that its context was
// cancelled, and inheriting that would leave the window open.
//
// It never waits for the lease: closing is the safe direction whoever holds
// the window. The lease is given up whether or not the close worked, so that a
// window that would not close is found abandoned and tried again.
func (w Window) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	defer w.release()
	return w.set(ctx, false)
}

// flagAt is where --append-only stands in a line of authorized_keys, the blank before it
// included, or where it goes.
type flagAt struct {
	pos int
	set bool
}

// flagIn finds that place. What comes of it is what the far end will run, and who it lets in,
// so a line in which it is not plain is refused rather than guessed at.
func flagIn(line string) (flagAt, error) {
	from, to, err := forced(line)
	if err != nil {
		return flagAt{}, err
	}
	command := line[from:to]
	if !strings.HasPrefix(command, served) {
		return flagAt{}, fmt.Errorf("unexpected forced command %q; refusing to rewrite it", command)
	}
	stdio, plain := wordIn(command, overStdio)
	flag, sure := wordIn(command, appendOnly)
	switch {
	case !plain || !sure || stdio < 0:
		return flagAt{}, fmt.Errorf("the forced command %q has no single place for %s; refusing to rewrite it", command, appendOnly)
	case flag < 0:
		return flagAt{pos: from + stdio + len(overStdio)}, nil
	}
	return flagAt{pos: from + flag - 1, set: true}, nil
}

// wordIn finds a word of a command, -1 where it has none. It is only sure of one that stands
// there once, between blanks and outside of any quotes.
func wordIn(command, word string) (at int, sure bool) {
	at = strings.Index(command, word)
	if at < 0 {
		return -1, true
	}
	before, after := command[:at], command[at+len(word):]
	quoted := strings.Count(before, `"`)%2 == 1 || strings.Count(before, `'`)%2 == 1
	return at, !quoted && strings.HasSuffix(before, " ") && (after == "" || after[0] == ' ') && !strings.Contains(after, word)
}

// forced finds the command that a key is held to in its line of authorized_keys: what is
// between the quotes of command="...". It reads the line as sshd does. The options come first,
// with commas between them, and end at the first blank that is not in quotes. A \" is a quote
// inside of one, and does not end it.
func forced(line string) (from, to int, err error) {
	const name = `command="`
	begin, quoted := len(line)-len(strings.TrimLeft(line, " \t")), false
	for i := begin; ; i++ {
		end := i == len(line) || !quoted && (line[i] == ' ' || line[i] == '\t')
		if end || !quoted && line[i] == ',' {
			option := line[begin:i]
			if len(option) > len(name) && strings.EqualFold(option[:len(name)], name) {
				if to > 0 || option[len(option)-1] != '"' {
					return 0, 0, fmt.Errorf("the options of the authorized_keys line can't be read")
				}
				from, to = begin+len(name), i-1
			}
			begin = i + 1
		}
		switch {
		case end && quoted:
			return 0, 0, fmt.Errorf("unterminated forced command in the authorized_keys line")
		case end && to == 0:
			return 0, 0, fmt.Errorf("no forced command in the authorized_keys line")
		case end:
			return from, to, nil
		case strings.HasPrefix(line[i:], `\"`):
			i++
		case line[i] == '"':
			quoted = !quoted
		}
	}
}

// KeyComment reads the comment from a public key file, which is how a
// restricted key is matched to its line on the far end.
func KeyComment(privateKeyPath string) (string, error) {
	data, err := os.ReadFile(privateKeyPath + ".pub")
	if err != nil {
		return "", fmt.Errorf("read public key: %w", err)
	}
	fields := strings.Fields(strings.TrimSpace(string(data)))
	if len(fields) < 3 {
		return "", fmt.Errorf("%s has no comment, so its authorized_keys line cannot be identified",
			filepath.Base(privateKeyPath)+".pub")
	}
	return fields[len(fields)-1], nil
}
