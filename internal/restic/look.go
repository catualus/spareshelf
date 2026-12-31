package restic

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"slices"
	"strings"
)

// Found is what is at a repository's address.
type Found string

const (
	// FoundNothing is storage that answers and has no repository there.
	FoundNothing Found = "nothing"
	// FoundLocked is a repository the password does not open.
	FoundLocked Found = "locked"
	// FoundOpen is a repository the password opens.
	FoundOpen Found = "open"
)

// retryNotice is restic saying what it was told, and that it is going to ask
// again.
var retryNotice = regexp.MustCompile(`(?m)returned error, retrying after [^:\n]+: (.*)$`)

// lastTold is what storage answered most recently, from what restic prints
// while it goes on asking, or "" if it has answered nothing. When the time given
// to restic is up, that says why, and the time says only that it is.
func lastTold(stderr string) string {
	for _, line := range slices.Backward(strings.Split(stderr, "\n")) {
		if m := retryNotice.FindStringSubmatch(strings.TrimSpace(line)); m != nil {
			return strings.TrimSpace(m[1])
		}
	}
	return ""
}

// errNoAnswer is storage that had said nothing when the time given ran out.
var errNoAnswer = errors.New("it gave no answer in time")

// Look asks what is at the repository's address, and writes nothing there.
//
// An error is storage that could not be asked, with what stood in the way.
// restic goes on trying for a quarter of an hour, which carries a long backup
// over a dropped line, but the person who has just typed an address waits in
// front of it: a mistyped key was "checking" until the time given ran out, and
// was then reported as a time-out. What restic is told twice is the answer.
func (r *Repo) Look(ctx context.Context) (Found, error) {
	found, _, err := r.look(ctx, "--no-lock")
	return found, err
}

// Identify is Look, and with a repository that the password opens its ID.
func (r *Repo) Identify(ctx context.Context) (found Found, id string, err error) {
	return r.look(ctx, "--no-lock")
}

// ID is what tells a repository from every other. It stays the same whatever way
// leads there: a folder on a NAS has an address by name, one by number, and the
// letter of a drive.
func (r *Repo) ID(ctx context.Context) (string, error) {
	found, id, err := r.look(ctx, "--no-lock")
	if err == nil && id == "" {
		err = fmt.Errorf("it does not say which repository it is (%s)", found)
	}
	return id, err
}

// TryWriting says why nothing can be stored in a repository that opens, or nil
// if something can. It takes the lock that a backup takes, which is a file in
// the repository, and gives it back: an account that may only read is found out
// now rather than by the first backup.
func (r *Repo) TryWriting(ctx context.Context) error {
	found, _, err := r.look(ctx)
	switch {
	case IsLocked(err):
		return nil // by someone who can write
	case err == nil && found != FoundOpen:
		return fmt.Errorf("it does not open any more (%s)", found)
	}
	return err
}

// look is lookOnce, asked again for as long as it says that the server hung up
// and not why. That is in ssh's words, and a second try mostly has them.
func (r *Repo) look(ctx context.Context, flags ...string) (found Found, id string, err error) {
	for range 3 {
		if err = onceTheCacheIsMade(ctx, func() (err error) {
			found, id, err = r.lookOnce(ctx, flags...)
			return err
		}); err == nil || !HungUp(err.Error()) {
			break
		}
	}
	return found, id, err
}

// lookOnce reads the repository's own settings, which is the least that restic
// needs the storage, the account and the password for. The ID is in them.
func (r *Repo) lookOnce(ctx context.Context, flags ...string) (found Found, id string, err error) {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	c, err := r.cmd(ctx, append([]string{"cat", "config", "--json"}, flags...)...)
	if err != nil {
		return "", "", err
	}
	var out bytes.Buffer
	c.Stdout = &out
	stderr, err := c.StderrPipe()
	if err != nil {
		return "", "", err
	}
	if err := c.Start(); err != nil {
		return "", "", fmt.Errorf("start restic: %w", err)
	}

	var said, told []string
	sc := bufio.NewScanner(stderr)
	for sc.Scan() {
		m := retryNotice.FindStringSubmatch(sc.Text())
		if m == nil {
			said = append(said, sc.Text())
			continue
		}
		told = append(told, strings.TrimSpace(m[1]))
		if n := len(told); n > 2 || n == 2 && told[0] == told[1] {
			stop()
			break
		}
	}
	if serr := sc.Err(); serr != nil {
		said = append(said, serr.Error())
	}
	err = c.Wait()
	var ee *exec.ExitError
	switch {
	case err == nil:
		var is struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(out.Bytes(), &is) // it opens, whatever it calls itself
		return FoundOpen, is.ID, nil
	case errors.As(err, &ee) && ee.ExitCode() == exitNoRepository:
		return FoundNothing, "", nil
	case errors.As(err, &ee) && ee.ExitCode() == exitWrongPassword:
		return FoundLocked, "", nil
	case len(told) > 0:
		return "", "", errors.New(told[len(told)-1])
	case ctx.Err() != nil:
		return "", "", errNoAnswer
	case IsLocked(err):
		return "", "", err
	}
	if msg := Clean(stderrText(strings.Join(said, "\n"))); msg != "" {
		// Its last words are the reason, after what it was doing at the time.
		if _, why, ok := strings.Cut(msg, "unable to create lock in backend: "); ok {
			msg = why
		}
		return "", "", errors.New(msg)
	}
	return "", "", err
}
