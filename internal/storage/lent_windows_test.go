package storage

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/restic"
)

// Windows goes on waiting for a NAS that went away in the middle of something, whatever it
// is told. A pipe that nobody writes to is like that too: it opens, and reading it never
// ends.
func TestANoteThatNeverComes(t *testing.T) {
	was := lenderWait
	t.Cleanup(func() { lenderWait = was })
	dir := fmt.Sprintf(`\\.\pipe\spareshelf-test-%d`, os.Getpid())
	name, err := windows.UTF16PtrFromString(dir + `\` + TermsFile)
	if err != nil {
		t.Fatal(err)
	}
	pipe := func() { // for one question
		t.Helper()
		end, err := windows.CreateNamedPipe(name, windows.PIPE_ACCESS_DUPLEX, windows.PIPE_TYPE_BYTE|windows.PIPE_REJECT_REMOTE_CLIENTS,
			2, termsMost, termsMost, 0, nil)
		if err != nil {
			t.Fatal(err)
		}
		// Which ends the reading, should anyone still wait for it.
		over := time.AfterFunc(20*time.Second, func() { windows.CloseHandle(end) })
		t.Cleanup(func() {
			if over.Stop() {
				windows.CloseHandle(end)
			}
		})
	}
	ask := lender(config.Repo{URL: dir, LentBy: "Cat", LimitBytes: MinSpace}, &restic.Repo{URL: dir, Backend: "local"})

	lenderWait = 200 * time.Millisecond
	pipe()
	if said, err := ask(t.Context()); said != (restic.Word{}) || err == nil || err.Error() != "the storage took too long to answer" {
		t.Errorf("without an answer: %+v, %v", said, err)
	}

	// Nor does whoever stops the backup have to wait for it.
	lenderWait = time.Hour
	pipe()
	enough := errors.New("enough")
	ctx, stop := context.WithCancelCause(t.Context())
	time.AfterFunc(200*time.Millisecond, func() { stop(enough) })
	if said, err := ask(ctx); said != (restic.Word{}) || err != enough {
		t.Errorf("stopped: %+v, %v", said, err)
	}
}
