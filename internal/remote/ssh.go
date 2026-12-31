package remote

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"
)

// SSH is a server, and how to sign in to it.
type SSH struct {
	// Args are what ssh is told first: where the server is, who signs in, and
	// the settings for that.
	Args []string
	// Env is what it finds in its environment besides what is there already: how
	// to ask for a password, for one.
	Env []string
}

// goodbye is how long a server has to end a session it was told to end.
const goodbye = 5 * time.Second

// welcome is how long it has to let someone in. ssh itself would wait for good for one
// that takes the connection and says nothing. An address nobody answers at takes half
// a minute of it, and a NAS that was asleep takes its time as well.
//
// Replaceable, so that a test need not wait for it.
var welcome = 2 * time.Minute

// Files opens a session with the server's files. ctx is for all of the session.
func (s SSH) Files(ctx context.Context) (*SFTP, error) {
	c, err := s.command(ctx, "-s", "sftp")
	if err != nil {
		return nil, err
	}
	in, err := c.StdoutPipe()
	if err != nil {
		return nil, err
	}
	out, err := c.StdinPipe()
	if err != nil {
		return nil, err
	}
	said := &tail{}
	c.Stderr = said
	if err := c.Start(); err != nil {
		return nil, fmt.Errorf("start ssh: %w", err)
	}
	hangUp := sync.OnceValue(func() error {
		out.Close()
		late := time.AfterFunc(goodbye, func() { _ = c.Process.Kill() })
		defer late.Stop()
		if err := c.Wait(); err != nil {
			return s.trouble(ctx, said, err)
		}
		return nil
	})
	soon, done := context.WithTimeout(ctx, welcome)
	defer done()
	files, err := openSFTP(soon, in, out, hangUp)
	if err != nil {
		_ = c.Process.Kill()
		_ = hangUp() // or what was started for it stays until ctx is over
		if cutOff.MatchString(err.Error()) {
			err = fmt.Errorf("%w (before the first answer)", err)
		}
		return nil, err
	}
	return files, nil
}

// cutOff is what ssh says when the network goes, and sometimes of a server that hangs up
// on whoever has just signed in. restic.LetGo tells them apart by when it was.
var cutOff = regexp.MustCompile(`client_loop: (send )?disconnect|Read from remote host \S+:`)

// Shell reports whether the server runs programs for whoever signs in like this,
// by having it print a word, which every shell there is can do. A server that
// keeps people to their files says no, or starts what it has for files instead,
// and that prints nothing.
func (s SSH) Shell(ctx context.Context) (bool, error) {
	const word = "spareshelf"
	c, err := s.command(ctx, "-T", "echo "+word)
	if err != nil {
		return false, err
	}
	said, printed := &tail{}, &tail{}
	c.Stdout, c.Stderr = printed, said
	err = c.Run()
	for line := range strings.Lines(printed.String()) {
		if strings.TrimSpace(line) == word {
			return true, nil
		}
	}
	var ended *exec.ExitError
	switch {
	case ctx.Err() != nil:
		return false, context.Cause(ctx)
	case err == nil, strings.Contains(said.String(), "exec request failed"):
		return false, nil
	case errors.As(err, &ended) && ended.ExitCode() != 255: // which is ssh's own trouble, and not the program's
		return false, nil
	}
	return false, s.trouble(ctx, said, err)
}

// Settled is the server, the port and the user that ssh takes from Args and its
// own settings on this PC, where a short name can stand for all of them. It
// connects to nothing.
func (s SSH) Settled(ctx context.Context) (host, port, user string, err error) {
	bin, err := exec.LookPath("ssh")
	if err != nil {
		return "", "", "", err
	}
	c := exec.CommandContext(ctx, bin, append([]string{"-G"}, s.Args...)...)
	c.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 0x08000000} // CREATE_NO_WINDOW
	out, err := c.Output()
	if err != nil {
		return "", "", "", fmt.Errorf("ask ssh for its settings: %w", err)
	}
	for line := range strings.Lines(string(out)) {
		switch name, value, _ := strings.Cut(strings.TrimSpace(line), " "); name {
		case "hostname":
			host = value
		case "port":
			port = value
		case "user":
			user = value
		}
	}
	return host, port, user, nil
}

// Tunnel reports whether the server passes a connection on to an address, as
// seen from the server itself. What is at that address has to say something on
// its own as soon as someone connects, as an SSH server does.
func (s SSH) Tunnel(ctx context.Context, host, port string) (bool, error) {
	c, err := s.command(ctx, "-W", net.JoinHostPort(host, port))
	if err != nil {
		return false, err
	}
	// It hangs up as soon as nothing more can come from here, so this end stays
	// open until there was an answer.
	hold, err := c.StdinPipe()
	if err != nil {
		return false, err
	}
	defer hold.Close()
	in, err := c.StdoutPipe()
	if err != nil {
		return false, err
	}
	said := &tail{}
	c.Stderr = said
	if err := c.Start(); err != nil {
		return false, fmt.Errorf("start ssh: %w", err)
	}
	var first [1]byte
	if _, err := io.ReadFull(in, first[:]); err == nil {
		_ = c.Process.Kill()
		_ = c.Wait()
		return true, nil
	}
	err = c.Wait()
	msg := said.String()
	switch {
	case ctx.Err() != nil:
		return false, context.Cause(ctx)
	case strings.Contains(msg, "open failed: connect failed"):
		return true, nil // it went and tried, and only found nobody there
	case strings.Contains(msg, "open failed"), strings.Contains(msg, "stdio forwarding failed"):
		return false, nil // signed in, and then refused
	}
	return false, s.trouble(ctx, said, cmp.Or(err, errors.New("the server ended the connection")))
}

func (s SSH) command(ctx context.Context, args ...string) (*exec.Cmd, error) {
	bin, err := exec.LookPath("ssh")
	if err != nil {
		return nil, err
	}
	c := exec.CommandContext(ctx, bin, append(append([]string{}, s.Args...), args...)...)
	c.Env = append(os.Environ(), s.Env...)
	c.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 0x08000000} // CREATE_NO_WINDOW
	c.WaitDelay = goodbye                                           // for what it started to ask for the password
	return c, nil
}

// trouble is why ssh ended, in its own words where it said any.
func (s SSH) trouble(ctx context.Context, said *tail, err error) error {
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	var why []string
	for line := range strings.Lines(said.String()) {
		// It says so of every server it meets for the first time, or that it could not write it down.
		if line = brief(line); line != "" && !strings.HasPrefix(line, "Warning: Permanently added") &&
			!strings.HasPrefix(line, "Failed to add the host to the list of known hosts") {
			why = append(why, line)
		}
	}
	if len(why) > 0 {
		const last = 8 // what it is about is said at the end, after the server's welcome
		return errors.New(strings.Join(why[max(0, len(why)-last):], "\n"))
	}
	return fmt.Errorf("ssh: %w", err)
}

// tail keeps the end of what is written to it. A server's welcome can be as long
// as it likes, and what went wrong is said last.
type tail struct {
	mu   sync.Mutex
	kept bytes.Buffer
}

const tailSize = 8 << 10

func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.kept.Write(p)
	if over := t.kept.Len() - tailSize; over > 0 {
		t.kept.Next(over)
	}
	return len(p), nil
}

func (t *tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return strings.TrimSpace(strings.ToValidUTF8(t.kept.String(), ""))
}
