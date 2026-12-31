package storage

import (
	"crypto/rand"
	"errors"
	"io"
	"math"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/restic"
	"github.com/catualus/spareshelf/internal/secrets"
	"github.com/catualus/spareshelf/internal/storage/storagetest"
)

// A Storage Box takes the login of somebody who may not come in from outside, and hangs
// up then. A server of one's own does where the folder they are locked into is not
// root's. All that ssh says is that it was hung up on, and sometimes only what it says of
// a network that went, too.
func TestALoginThatIsHungUpOn(t *testing.T) {
	port := storagetest.SSHServer(t, map[string]storagetest.Login{
		"ann": {Password: "x", HangsUp: true}, "bob": {Password: "x", HangsUp: true, Abruptly: true},
	})
	for _, user := range []string{"ann", "bob"} {
		t.Run(user, func(t *testing.T) { signInOnly(t, port, user) })
	}
}

func signInOnly(t *testing.T, port, user string) {
	bin := resticHere(t)
	newProfile(t)
	ctx := t.Context()
	d := Draft{Kind: KindSFTP, Host: "127.0.0.1", Port: port, User: user, Secret: "x"}
	const hungUpOn = "takes this login and then hangs up"

	if _, err := d.Look(ctx, bin); err == nil || !strings.Contains(err.Error(), hungUpOn) {
		t.Errorf("looking: %v", err)
	}
	if _, err := d.Make(ctx, bin, NewPassword(), nil); err == nil || !strings.Contains(err.Error(), hungUpOn) {
		t.Errorf("making backups: %v", err)
	}
	if _, err := d.Try(ctx, 1<<30, nil); err == nil || !strings.Contains(err.Error(), hungUpOn) {
		t.Errorf("trying it for somebody: %v", err)
	}
	if err := d.Give(ctx, Terms{Version: termsVersion, Owner: "Bo", LimitBytes: 1 << 30}); err == nil || !strings.Contains(err.Error(), hungUpOn) {
		t.Errorf("giving it to somebody: %v", err)
	}

	r, err := d.Repo()
	if err != nil {
		t.Fatal(err)
	}
	box := Draft{Kind: KindHetzner}.explain(r, errors.New("Connection to 127.0.0.1 closed by remote host."))
	if !strings.Contains(box.Error(), "“External reachability”") {
		t.Errorf("a Storage Box: %v", box)
	}

	// The same of a backup that runs by itself, and of the storage's upkeep.
	repo := d.open(bin, r, "a password")
	for what, do := range map[string]func() error{
		"backing up": func() error {
			_, err := repo.Backup(ctx, []string{put(t, filepath.Join(t.TempDir(), "file"), "x")}, restic.BackupOptions{}, func(restic.Event) {})
			return err
		},
		"checking":  func() error { return repo.Check(ctx, "", func(restic.Event) {}) },
		"unlocking": func() error { return repo.Unlock(ctx, false) },
	} {
		// restic does not always wait for what ssh has to say about it.
		if err := do(); err == nil || restic.Damaged(err.Error()) || !strings.Contains(restic.Explain(err.Error()), "hung up") {
			t.Errorf("%s: %v", what, err)
		}
	}
}

// restic is sometimes gone before it has passed on why ssh ended. With a wrong password
// that came out as something other than an SSH server answering on that port.
func TestWhySSHEndedIsAskedOfItself(t *testing.T) {
	bin := resticHere(t)
	newProfile(t)
	port := storagetest.SSHServer(t, map[string]storagetest.Login{"ann": {Password: "x", Root: t.TempDir(), Start: "/"}})
	silent := errors.New("Fatal: unable to open repository at sftp://ann@127.0.0.1/fs: unable to start the sftp session, " +
		"error: error receiving version packet from server: server unexpectedly closed connection: unexpected EOF")
	for secret, want := range map[string]string{"not x": "refused the sign-in", "x": "other than an SSH server"} {
		d := Draft{Kind: KindSFTP, Host: "127.0.0.1", Port: port, User: "ann", Secret: secret}
		r, err := d.Repo()
		if err != nil {
			t.Fatal(err)
		}
		if why := d.explain(r, asked(t.Context(), d.open(bin, r, NobodysPassword), silent)); !strings.Contains(why.Error(), want) {
			t.Errorf("with %q for a password: %v", secret, why)
		}
	}
}

// A connection that breaks off under a check says nothing about what is stored. What the
// check leaves behind locks the storage, and once kept every backup out for a day.
func TestAConnectionThatBreaksOff(t *testing.T) {
	bin := resticHere(t)
	newProfile(t)
	ctx := t.Context()
	root := t.TempDir()
	var left atomic.Int64 // answers until it does
	whole := func() { left.Store(math.MaxInt64) }
	whole()
	port := storagetest.SSHServer(t, map[string]storagetest.Login{
		"ann": {Password: "x", Root: root, Start: "/", Cut: func() bool { return left.Add(-1) == 0 }},
	})
	d := Draft{Kind: KindSFTP, Host: "127.0.0.1", Port: port, User: "ann", Secret: "x", Folder: "fs"}
	password := NewPassword()
	r, err := d.Make(ctx, bin, password, nil)
	if err != nil {
		t.Fatal(err)
	}
	repo := inUse(t, bin, r, password, "x")

	src := t.TempDir()
	backUp := func(name string, size int) error {
		data := make([]byte, size)
		_, _ = rand.Read(data)
		put(t, filepath.Join(src, name), string(data))
		_, err := repo.Backup(ctx, []string{src}, restic.BackupOptions{Tags: []string{"t"}}, func(restic.Event) {})
		return err
	}
	brokeOff := func(what string, err error) {
		t.Helper()
		if n := left.Load(); n > 0 {
			t.Errorf("%s was over before the connection broke off, with %d answers to go", what, n)
		} else if err == nil || restic.Damaged(err.Error()) || restic.IsLocked(err) || !strings.Contains(restic.Explain(err.Error()), "broke off") {
			t.Errorf("%s: %v", what, err)
		}
	}
	if err := backUp("first", 24<<20); err != nil {
		t.Fatal(err)
	}
	locks := func() int { all, _ := filepath.Glob(filepath.Join(root, "fs", "locks", "*")); return len(all) }

	// While it lists what is there, and in the middle of the data.
	for _, answers := range []int64{70, 300} {
		left.Store(answers)
		brokeOff("a check", repo.Check(ctx, "1/1", func(restic.Event) {}))
		whole()
		if locks() == 0 {
			t.Errorf("a check cut off after %d answers left no lock, so there is nothing to get past", answers)
		}
		if err := repo.DumpTar(ctx, "latest", func(r io.Reader) error { _, err := io.Copy(io.Discard, r); return err }); err != nil {
			t.Errorf("reading what is stored after a check that was cut off: %v", err)
		}
		if err := backUp("more", 1000+int(answers)); err != nil {
			t.Errorf("a backup after a check that was cut off: %v", err)
		}
	}
	// It takes some 55 to 65 answers, by how many pieces the random data came apart into.
	left.Store(40)
	brokeOff("making sure that all of it is there", repo.AllThere(ctx, []string{"t"}, func(restic.Event) {}))

	left.Store(200)
	err = backUp("second", 24<<20)
	brokeOff("a backup", err)
	var cut *restic.UnfinishedError
	if !errors.As(err, &cut) {
		t.Errorf("a backup that was cut off does not say so: %v", err)
	}
	whole()
	if err := backUp("last", 1000); err != nil {
		t.Errorf("the backup after it: %v", err)
	}

	// What really is damaged still comes out, over the same connection.
	if err := repo.Check(ctx, "1/1", func(restic.Event) {}); err != nil {
		t.Errorf("a whole check: %v", err)
	}
	packs, _ := filepath.Glob(filepath.Join(root, "fs", "data", "*", "*"))
	for i, at := range packs {
		if i%2 == 0 {
			put(t, at, "not what was stored")
		}
	}
	if err := repo.Check(ctx, "1/1", func(restic.Event) {}); err == nil || !restic.Damaged(err.Error()) {
		t.Errorf("a check of damaged backups: %v", err)
	}
}

// inUse is a repository as the settings open it, with its password and the login's in the
// secret store.
func inUse(t *testing.T, bin string, r config.Repo, password, login string) *restic.Repo {
	t.Helper()
	store, err := secrets.DefaultStore()
	if err != nil {
		t.Fatal(err)
	}
	r.Name, r.Secret = "new", "repo-new"
	for name, secret := range map[string]string{r.Secret: password, r.AccountSecret(): login} {
		if err := store.Set(name, secret); err != nil {
			t.Fatal(err)
		}
	}
	return mustOpen(t, bin, r)
}
