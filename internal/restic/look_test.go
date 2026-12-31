package restic

import (
	"context"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func localRepo(t *testing.T, folder, password string) *Repo {
	t.Helper()
	return &Repo{Binary: resticHere(t), URL: folder, Backend: "local",
		CacheDir: filepath.Join(t.TempDir(), "cache"), Password: StaticPassword(password)}
}

func filesUnder(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(dir, func(p string, _ fs.DirEntry, err error) error {
		out = append(out, p)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// Whoever uses restic by hand may have these set for all programs, and restic goes by them before it
// looks at the password that it is given.
func TestAPasswordSetForAnotherResticIsNotUsed(t *testing.T) {
	theirs := filepath.Join(t.TempDir(), "password")
	if err := os.WriteFile(theirs, []byte("theirs"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "storage")
	mine := localRepo(t, dir, "mine")
	for name, value := range map[string]string{
		"RESTIC_PASSWORD_FILE":    theirs,
		"RESTIC_PASSWORD_COMMAND": "cmd /c echo theirs",
		"restic_repository_file":  theirs, // Windows doesn't tell capitals apart
		"RESTIC_KEY_HINT":         "0123",
		"RESTIC_COMPRESSION":      "no such thing",
	} {
		t.Setenv(name, value)
	}
	if err := mine.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
	if found, err := mine.Look(t.Context()); err != nil {
		t.Errorf("with one's own password: %q, %v", found, err)
	}
	if found, _ := localRepo(t, dir, "wrong").Look(t.Context()); found != FoundLocked {
		t.Errorf("a wrong password finds %q", found)
	}
}

func TestLookTellsWhatIsThere(t *testing.T) {
	ctx := t.Context()
	dir := filepath.Join(t.TempDir(), "with a space")
	mine := localRepo(t, dir, "right")
	if found, err := mine.Look(ctx); found != FoundNothing || err != nil {
		t.Errorf("no folder: %q, %v", found, err)
	}
	if _, err := os.Stat(dir); err == nil {
		t.Error("looking made the folder")
	}
	if err := mine.Init(ctx); err != nil {
		t.Fatal(err)
	}
	before := filesUnder(t, dir)
	if found, err := mine.Look(ctx); found != FoundOpen || err != nil {
		t.Errorf("the right password: %q, %v", found, err)
	}
	if found, err := localRepo(t, dir, "wrong").Look(ctx); found != FoundLocked || err != nil {
		t.Errorf("another password: %q, %v", found, err)
	}
	if id, err := mine.ID(ctx); err != nil || len(id) != 64 {
		t.Errorf("it is called %q, %v", id, err)
	}
	if id, err := localRepo(t, dir, "wrong").ID(ctx); err == nil {
		t.Errorf("without its password it is called %q", id)
	}
	if err := mine.TryWriting(ctx); err != nil {
		t.Errorf("a repository of one's own cannot be written to: %v", err)
	}
	if after := filesUnder(t, dir); !slices.Equal(before, after) {
		t.Errorf("looking left something behind: %d files, then %d", len(before), len(after))
	}
}

// An account that may read and not write opens the repository, and every
// backup then fails.
func TestARepositoryNothingCanBeAddedTo(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	repo := localRepo(t, dir, "right")
	if err := repo.Init(ctx); err != nil {
		t.Fatal(err)
	}
	// A file in place of the folder that restic keeps its locks in stands in
	// for not being allowed to write there.
	locks := filepath.Join(dir, "locks")
	if err := os.Remove(locks); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(locks, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if found, err := repo.Look(ctx); found != FoundOpen || err != nil {
		t.Fatalf("it still opens: %q, %v", found, err)
	}
	if err := repo.TryWriting(ctx); err == nil {
		t.Error("nothing can be written, and it was not noticed")
	} else if msg := err.Error(); !strings.HasPrefix(msg, "open "+locks) || strings.ContainsAny(msg, `{}"`) {
		t.Errorf("it is put as %s", msg)
	}
}

// restic asks storage that refuses it again and again, for a quarter of an
// hour. Whoever has just typed a key wrong is not to wait for that.
func TestARefusalIsReportedAtOnce(t *testing.T) {
	asked := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked++
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(http.StatusForbidden)
		if r.Method != http.MethodHead { // the answer to that one has no room for a reason
			fmt.Fprint(w, `<?xml version="1.0"?><Error><Code>SignatureDoesNotMatch</Code><Message>The request signature `+
				`we calculated does not match the signature you provided. Check your key and signing method.</Message></Error>`)
		}
	}))
	defer srv.Close()
	for _, c := range []struct {
		options []string
		want    string
	}{
		{nil, "refused the secret access key"},
		{[]string{"s3.region=us-east-1"}, "refused the key"}, // one question fewer, and that is the one with an answer
	} {
		repo := &Repo{Binary: resticHere(t), URL: "s3:" + srv.URL + "/bucket/spareshelf", Backend: "s3",
			CacheDir: filepath.Join(t.TempDir(), "cache"), Password: StaticPassword("x"), Options: c.options,
			Account: func() (Account, error) { return Account{Name: "id", Secret: "no such secret"}, nil }}
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		began := time.Now()
		asked = 0
		found, err := repo.Look(ctx)
		if err == nil {
			t.Fatalf("storage that refuses the key was taken for %q", found)
		}
		if took := time.Since(began); took > 20*time.Second {
			t.Errorf("it took %s", took)
		}
		if asked == 0 {
			t.Error("the storage was never asked")
		}
		if got := Explain(err.Error()); !strings.Contains(got, c.want) {
			t.Errorf("%q does not say %q (from %v)", got, c.want, err)
		}

		// Whatever else asks it goes on until its own time is up, and then
		// says the same rather than that the time was.
		ctx, cancel = context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		if _, err := repo.Snapshots(ctx); err == nil || !strings.Contains(Explain(err.Error()), c.want) {
			t.Errorf("listing it: %v", err)
		}
	}
}

// Storage that says nothing at all is given up on when the time is up, and that
// is what is said rather than that something was cancelled.
func TestStorageThatNeverAnswers(t *testing.T) {
	silent := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-silent:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	defer close(silent)
	repo := &Repo{Binary: resticHere(t), URL: "s3:" + srv.URL + "/bucket/spareshelf", Backend: "s3",
		CacheDir: filepath.Join(t.TempDir(), "cache"), Password: StaticPassword("x"),
		Options: []string{"s3.region=us-east-1"},
		Account: func() (Account, error) { return Account{Name: "id", Secret: "secret"}, nil }}
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	if _, err := repo.Look(ctx); err == nil || !Unanswered(err.Error()) {
		t.Errorf("got %v", err)
	}

	// Killing restic for it is the end of it. An unlock was run after that,
	// which this storage did not answer either, and then another after that.
	for what, ask := range map[string]func(context.Context) error{
		"listing":   func(ctx context.Context) error { _, err := repo.Snapshots(ctx); return err },
		"unlocking": func(ctx context.Context) error { return repo.Unlock(ctx, false) },
	} {
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		began := time.Now()
		err := ask(ctx)
		if took := time.Since(began); err == nil || took > 20*time.Second {
			t.Errorf("%s: %v, after %s", what, err, took)
		} else if got := Explain(err.Error()); !strings.Contains(got, "took too long") {
			t.Errorf("%s: %q", what, got)
		}
	}
}

func TestSSHIsToldOnlyThePasswordItAsksFor(t *testing.T) {
	for question, want := range map[string]string{
		"me@nas.example's password: ":                       "secret\n",
		"(me@nas.example) Password:":                        "secret\n",
		"Enter passphrase for key 'C:/Users/me/.ssh/key': ": "",
		"The authenticity of host 'nas' can't be established.\nAre you sure you want to continue connecting (yes/no/[fingerprint])? ": "",
		"me@nas.example's old password expired. Enter new password: ":                                                                 "",
	} {
		var said strings.Builder
		answerSSH(&said, question, "secret")
		if said.String() != want {
			t.Errorf("%q was answered with %q", question, said.String())
		}
	}
}

func TestAnAccountGoesInTheEnvironmentAndNowhereElse(t *testing.T) {
	for backend, secretIn := range map[string]string{"s3": "AWS_SECRET_ACCESS_KEY", "sftp": askedBySSH} {
		repo := &Repo{Binary: "restic", URL: backend + ":somewhere", Backend: backend, Password: StaticPassword("opens it"),
			Account: func() (Account, error) { return Account{Name: "me", Secret: "hush"}, nil }}
		c, err := repo.cmd(t.Context(), "snapshots")
		if err != nil {
			t.Fatal(err)
		}
		if line := strings.Join(c.Args, " "); strings.Contains(line, "hush") || strings.Contains(line, "opens it") {
			t.Errorf("%s: a secret is on the command line: %s", backend, line)
		}
		if !slices.Contains(c.Env, secretIn+"=hush") {
			t.Errorf("%s: restic is not told the secret", backend)
		}
	}
	repo := &Repo{Binary: "restic", URL: "b2:bucket", Backend: "b2", Password: StaticPassword("x"),
		Account: func() (Account, error) { return Account{Name: "me", Secret: "hush"}, nil }}
	if _, err := repo.cmd(t.Context(), "snapshots"); err == nil {
		t.Error("a sign-in Spareshelf does not know how to make was left out without a word")
	}
}
