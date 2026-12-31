package storage

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/restic"
	"github.com/catualus/spareshelf/internal/secrets"
	"github.com/catualus/spareshelf/internal/storage/storagetest"
)

// addAndUse adds storage the way the page for it does, then backs a file up to
// it and gets it back, with nothing but what the settings and the secret store
// hold.
func addAndUse(t *testing.T, bin string, d Draft) (config.Repo, restic.Account) {
	t.Helper()
	ctx := t.Context()
	password := NewPassword()

	l, err := d.Look(ctx, bin)
	if err != nil || l.Found != restic.FoundNothing {
		t.Fatalf("before: %q, %v", l.Found, err)
	}
	if _, _, err := d.Join(ctx, bin, password); err == nil {
		t.Error("backups that are not there were opened")
	}
	r, err := d.Make(ctx, bin, password, nil)
	if err != nil || r.LentBy != "" {
		t.Fatalf("make: %v, lent by %q", err, r.LentBy)
	}
	if l, err := d.Look(ctx, bin); err != nil || l.Found != restic.FoundLocked || !Same(l.Repo, r) {
		t.Errorf("after: %q at %s, %v", l.Found, l.Repo.URL, err)
	}
	if _, err := d.Make(ctx, bin, "another password", nil); err != ErrTaken {
		t.Errorf("made over one that is there: %v", err)
	}
	// The settings could not be saved, say, and the same button is pressed
	// again.
	if again, err := d.Make(ctx, bin, password, nil); err != nil || !Same(again, r) {
		t.Errorf("made once more with its own password: %s, %v", again.URL, err)
	}
	if _, _, err := d.Join(ctx, bin, "another password"); err == nil || field(err) != "password" {
		t.Errorf("with another password: %v", err)
	}
	if joined, in, err := d.Join(ctx, bin, password); err != nil || !Same(joined, r) || r.ID == "" || joined.ID != r.ID || len(in) != 0 {
		t.Errorf("with its password: %s, %q, made as %q, with %d backups in it, %v", joined.URL, joined.ID, r.ID, len(in), err)
	}

	store, err := secrets.DefaultStore()
	if err != nil {
		t.Fatal(err)
	}
	r.Name, r.Secret = "new", "repo-new"
	if err := store.Set(r.Secret, password); err != nil {
		t.Fatal(err)
	}
	account := d.Account(r)
	if r.Account != "" {
		if _, err := mustOpen(t, bin, r).Snapshots(ctx); err == nil || !strings.Contains(err.Error(), SecretWords(r)) {
			t.Errorf("without its %s: %v", SecretWords(r), err)
		}
		if err := store.Set(r.AccountSecret(), account.Secret); err != nil {
			t.Fatal(err)
		}
	}
	repo := mustOpen(t, bin, r)
	f, err := filesOf(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	keys, err := f.List(ctx, "keys")
	if err != nil || len(keys) != 1 {
		t.Fatalf("keys: %v, %v", keys, err)
	}
	key, err := f.Read(ctx, "keys/"+keys[0].Name, 1<<16)
	if err != nil {
		t.Fatal(err)
	}
	storagetest.NamesNobody(t, key)
	src, body := filepath.Join(t.TempDir(), "kept"), bytes.Repeat([]byte("something to keep\n"), 1<<16)
	put(t, filepath.Join(src, "file.txt"), string(body))
	sum, err := repo.Backup(ctx, []string{src}, restic.BackupOptions{}, func(restic.Event) {})
	if err != nil {
		t.Fatalf("back up: %v", err)
	}
	if got := dump(t, repo, sum.SnapshotID, filepath.Join(src, "file.txt")); !bytes.Equal(got, body) {
		t.Errorf("%d bytes came back, of %d", len(got), len(body))
	}
	if _, in, err := d.Join(ctx, bin, password); err != nil || len(in) != 1 || in[0].ID != sum.SnapshotID {
		t.Errorf("whoever opens it is told of %+v, %v", in, err)
	}
	return r, account
}

// Where the line drops while storage is being made, there may be something there by now, which
// only the password opens that it was given. Whoever has that goes on with it.
func TestStorageThatIsCutOffInTheMaking(t *testing.T) {
	bin := resticHere(t)
	newProfile(t)
	ctx, root := t.Context(), t.TempDir()
	const whole, noAnswer, onceItIsBegun, onceItIsThere = 0, 1, 2, 3
	var line atomic.Int32
	port := storagetest.SSHServer(t, map[string]storagetest.Login{"ann": {Password: "x", Root: root, Start: "/", Cut: func() bool {
		at := line.Load()
		if at == whole || at == noAnswer {
			return at == noAnswer
		}
		config, err := os.Stat(filepath.Join(root, "spareshelf", "config"))
		return err == nil && (at == onceItIsBegun || config.Size() > 0)
	}}})
	d := Draft{Kind: KindSFTP, Host: "127.0.0.1", Port: port, User: "ann", Secret: "x"}
	password := NewPassword()
	unfinished := func(err error) bool { return errors.As(err, new(*UnfinishedError)) }

	line.Store(noAnswer)
	if _, err := d.Make(ctx, bin, password, nil); err == nil || unfinished(err) {
		t.Errorf("before anything was begun: %v", err)
	}
	// Its config has nothing in it then, and whoever tries again gets another repository.
	line.Store(onceItIsBegun)
	if _, err := d.Make(ctx, bin, password, nil); !unfinished(err) || len(Problems(err)) != 1 {
		t.Errorf("cut off before the end: %v", err)
	}
	line.Store(whole)
	if l, err := d.Look(ctx, bin); err != nil || l.Found != restic.FoundNothing {
		t.Errorf("what is there of that: %+v, %v", l, err)
	}
	if in, err := d.Inside(ctx, bin, password); in != nil || err != nil {
		t.Errorf("its password opens %+v of that, %v", in, err)
	}
	line.Store(onceItIsThere)
	if _, err := d.Make(ctx, bin, password, nil); !unfinished(err) || len(Problems(err)) != 1 {
		t.Errorf("cut off at the end: %v", err)
	}
	if _, err := d.Inside(ctx, bin, password); err == nil {
		t.Error("it says what is in there without having been asked")
	}

	line.Store(whole)
	if l, err := d.Look(ctx, bin); err != nil || l.Found != restic.FoundLocked || !l.Unused {
		t.Errorf("what is there then: %+v, %v", l, err)
	}
	if in, err := d.Inside(ctx, bin, "another password"); in != nil || err != nil {
		t.Errorf("another password opens %+v, %v", in, err)
	}
	in, err := d.Inside(ctx, bin, password)
	if err != nil || in == nil || in.ID == "" || len(in.Stored) != 0 {
		t.Fatalf("its own opens %+v, %v", in, err)
	}
	r, err := d.Make(ctx, bin, password, nil)
	if err != nil || r.ID != in.ID {
		t.Fatalf("and goes on with it: %+v, %v", r, err)
	}

	// A first backup is under way there, which nobody can see from what is stored.
	lock := put(t, filepath.Join(root, "spareshelf", "locks", strings.Repeat("ab", 32)), "")
	if l, err := d.Look(ctx, bin); err != nil || l.Unused {
		t.Errorf("while something is being stored: %+v, %v", l, err)
	}
	if err := os.Remove(lock); err != nil {
		t.Fatal(err)
	}
	src := put(t, filepath.Join(t.TempDir(), "file.txt"), "something to keep")
	if _, err := d.open(bin, r, password).Backup(ctx, []string{src}, restic.BackupOptions{}, func(restic.Event) {}); err != nil {
		t.Fatal(err)
	}
	if l, err := d.Look(ctx, bin); err != nil || l.Unused {
		t.Errorf("with a backup in it: %+v, %v", l, err)
	}
	if in, err := d.Inside(ctx, bin, password); err != nil || len(in.Stored) != 1 {
		t.Errorf("with a backup in it there is %+v, %v", in, err)
	}
}

// A drive is the same place whatever letter it has.
func TestWhereaboutsOfADrive(t *testing.T) {
	stick := &config.Volume{Serial: "1a2b-3c4d", Label: "BACKUP"}
	at := func(url string, drive *config.Volume) string { return Whereabouts(config.Repo{URL: url, Drive: drive}) }
	if one, other := at(`E:\Spareshelf`, stick), at(`g:\spareshelf\`, stick); one != other {
		t.Errorf("%q and %q", one, other)
	}
	for _, other := range []string{at(`E:\Spareshelf`, nil), at(`E:\Spareshelf\more`, stick), at(`E:\Spareshelf`, &config.Volume{Serial: "5e6f-7081"}),
		at("sftp:ann@127.0.0.1:/Spareshelf", nil), at("sftp:ann@127.0.0.1:/spareshelf", nil)} {
		if other == at(`E:\Spareshelf`, stick) {
			t.Errorf("%q is two places", other)
		}
	}
	if at("sftp:ann@127.0.0.1:/Spareshelf", nil) == at("sftp:ann@127.0.0.1:/spareshelf", nil) {
		t.Error("two folders on a server that tells capitals apart are one place")
	}
}

func mustOpen(t *testing.T, bin string, r config.Repo) *restic.Repo {
	t.Helper()
	repo, err := Open(&config.Config{ResticBinary: bin, PC: "TEST-PC"}, r)
	if err != nil {
		t.Fatal(err)
	}
	return repo
}

func dump(t *testing.T, repo *restic.Repo, id, file string) []byte {
	t.Helper()
	dest := t.TempDir()
	// What is said of the folders above the file is no matter here, so what counts is that it got to the end.
	if done, err := repo.Restore(t.Context(), id, dest, restic.RestoreOptions{}, func(restic.Event) {}); done == nil {
		t.Fatalf("restore: %v", err)
	}
	// What restic gives the folders above, taken from the disk, may keep the
	// test from deleting them.
	defer func() { _ = exec.Command("icacls", dest, "/reset", "/T", "/C", "/Q").Run() }()
	got, err := os.ReadFile(filepath.Join(dest, filepath.FromSlash(restic.SnapshotPath(file))))
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestAddingAFolder(t *testing.T) {
	bin := resticHere(t)
	newProfile(t)
	drive := t.TempDir()
	put(t, filepath.Join(drive, "holiday.jpg"), "a picture")
	d := Draft{Kind: KindFolder, Path: drive}
	r, _ := addAndUse(t, bin, d)
	if want := filepath.Join(drive, OwnFolder); r.URL != want {
		t.Errorf("it went to %s, want %s", r.URL, want)
	}
	if l, err := d.Look(t.Context(), bin); err != nil || l.Free <= 0 || l.Total < l.Free {
		t.Errorf("%d free of %d, %v", l.Free, l.Total, err)
	}
	sheetWorks(t, bin, r, restic.Account{})
}

// The folder that backups go to may have things of its owner's in it already, under the names
// that restic gives its own. A key is only a try's that was cut off where nothing was stored.
func TestAFolderWithThingsInIt(t *testing.T) {
	bin := resticHere(t)
	newProfile(t)
	key, password := filepath.Join("keys", strings.Repeat("ab", 32)), NewPassword()
	for name, c := range map[string]struct {
		has  []string
		goes string
		says error
	}{
		"keys of a house":  {has: []string{filepath.Join("keys", "house.txt"), filepath.Join("data", "sums.txt")}},
		"a try before":     {has: []string{key, filepath.Join("keys", "house.txt")}, goes: key},
		"a key and data":   {has: []string{key, filepath.Join("data", "ab", strings.Repeat("ab", 32))}, says: errNoConfig},
		"backups":          {has: []string{key, filepath.Join("snapshots", strings.Repeat("ab", 32))}, says: errNoConfig},
		"a camera's":       {has: []string{filepath.Join("snapshots", "2026", "door.jpg"), filepath.Join("index", "index.html")}},
		"half of a config": {has: []string{key, "config"}, says: ErrTaken},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			for _, f := range c.has {
				put(t, filepath.Join(dir, f), "from before")
			}
			repo := &restic.Repo{Binary: bin, URL: dir, Backend: "local", Password: restic.StaticPassword(password)}
			if err := begin(t.Context(), repo, false); err != c.says {
				t.Fatalf("%v, want %v", err, c.says)
			}
			for _, f := range c.has {
				got, err := os.ReadFile(filepath.Join(dir, f))
				if f == c.goes {
					if !errors.Is(err, fs.ErrNotExist) {
						t.Errorf("%s is still there: %v", f, err)
					}
				} else if string(got) != "from before" {
					t.Errorf("%s holds %q now, %v", f, got, err)
				}
			}
			switch _, err := repo.Snapshots(t.Context()); {
			case c.says == nil && err != nil:
				t.Errorf("it does not open: %v", err)
			case c.says != nil:
				if _, err := os.Stat(filepath.Join(dir, "locks")); err == nil {
					t.Error("something was made there")
				}
			}
		})
	}
}

// A server may have accounts of other people. What restic makes there is closed to them, and
// it goes on as the config is: one that a group may read has the group write all the rest.
// In a space of somebody else's, that somebody has to see how much there is.
func TestWhoElseMayReadNewStorage(t *testing.T) {
	bin := resticHere(t)
	newProfile(t)
	for _, owner := range []string{"", "Ann"} {
		var mu sync.Mutex
		got := map[string]uint32{}
		port := storagetest.SSHServer(t, map[string]storagetest.Login{"ben": {Password: "x", Root: t.TempDir(), Start: "/",
			Allows: func(name string, mode uint32) {
				mu.Lock()
				defer mu.Unlock()
				got[name] = mode
			}}})
		d := Draft{Kind: KindSFTP, Host: "127.0.0.1", Port: port, User: "ben", Secret: "x", Folder: "all/pc"}
		var terms *Terms
		if owner != "" {
			made, err := NewTerms(owner, MinSpace)
			if err != nil {
				t.Fatal(err)
			}
			terms = &made
		}
		if _, err := d.Make(t.Context(), bin, NewPassword(), terms); err != nil {
			t.Fatal(err)
		}
		want := map[string]uint32{}
		if owner == "" {
			want = map[string]uint32{"/all": 0o700, "/all/pc": 0o700, "/all/pc/data": 0o700, "/all/pc/index": 0o700, "/all/pc/keys": 0o700,
				"/all/pc/locks": 0o700, "/all/pc/snapshots": 0o700, "/all/pc/keys/*": 0o600, "/all/pc/config": 0o600}
		}
		mu.Lock()
		for name, mode := range got {
			if dir, _ := path.Split(name); dir == "/all/pc/keys/" {
				delete(got, name)
				got[dir+"*"] = mode
			}
		}
		if !maps.Equal(got, want) {
			t.Errorf("storage of %q: %v, want %v", owner, got, want)
		}
		mu.Unlock()
	}
}

// There is S3 storage that restic gets along with and Spareshelf does not. It can be one's own all
// the same, as it was before Spareshelf wrote anything there itself.
func TestABucketThatOnlyResticCanUse(t *testing.T) {
	bin := resticHere(t)
	newProfile(t)
	top := t.TempDir()
	if err := os.Mkdir(filepath.Join(top, "mine"), 0o755); err != nil {
		t.Fatal(err)
	}
	port := storagetest.Serve(t, "s3", "--auth-key", "KEYID,SECRETKEY", "--no-cleanup", top)
	for i, no := range []string{"", "keys/", "config"} { // from the first look on, or at that file
		at := storagetest.InFront(t, port, func(r *http.Request, _, name string) int {
			if strings.HasPrefix(r.UserAgent(), "Go-http-client") && (no == "" || r.Method == http.MethodPut && strings.Contains(name, no)) {
				return http.StatusBadRequest
			}
			return 0
		})
		d := Draft{Kind: KindS3, Endpoint: at, Bucket: "mine", KeyID: "KEYID", Secret: "SECRETKEY", Folder: fmt.Sprint("pc", i)}
		if r, err := d.Make(t.Context(), bin, NewPassword(), nil); err != nil || r.ID == "" {
			t.Errorf("one that says no at %q: %+v, %v", no, r, err)
		}
	}
	d := Draft{Kind: KindS3, Endpoint: "http://127.0.0.1:" + port, Bucket: "misspelt", KeyID: "KEYID", Secret: "SECRETKEY", Region: "us-east-1"}
	if _, err := d.Make(t.Context(), bin, NewPassword(), nil); err == nil || !strings.Contains(err.Error(), "no bucket by that name") {
		t.Errorf("a bucket that is not there: %v", err)
	}
	if _, err := os.Stat(filepath.Join(top, "misspelt")); err == nil {
		t.Error("it was made")
	}
}

// The folders that Windows shares of its own accord stand in for a NAS.
func TestAddingASharedFolder(t *testing.T) {
	bin := resticHere(t)
	newProfile(t)
	letter, rest, _ := strings.Cut(os.TempDir(), ":")
	shared, err := os.MkdirTemp(`\\localhost\`+letter+`$`+rest, "spareshelf-test-")
	if err != nil {
		t.Skip("this PC does not share its own drive: ", err)
	}
	t.Cleanup(func() { os.RemoveAll(shared) })
	put(t, filepath.Join(shared, "someone else's.txt"), "not a backup")

	r, _ := addAndUse(t, bin, Draft{Kind: KindFolder, Path: filepath.ToSlash(shared) + "/"})
	if want := filepath.Join(shared, OwnFolder); r.URL != want {
		t.Errorf("it went to %s, want %s", r.URL, want)
	}
	if r.Drive != nil {
		t.Errorf("a shared folder is on no drive of this PC, but it names %+v", r.Drive)
	}
	if page := string(Sheet(r, "x", restic.Account{}, "TEST-PC", time.Now())); !strings.Contains(page, "NAS or shared folder") {
		t.Errorf("the sheet calls it something else:\n%s", page)
	}

	for path, says := range map[string]string{
		`\\localhost\no-such-share\x`: "localhost shares no folder called no-such-share.",
		`\\localhost\`:                `such as \\localhost\backups.`,
	} {
		_, err := Draft{Kind: KindFolder, Path: path}.Look(t.Context(), bin)
		if err == nil || field(err) != "path" || !strings.Contains(err.Error(), says) {
			t.Errorf("%s: %v (field %q)", path, err, field(err))
		}
	}
}

// A stick that is failing, a folder that is shared for reading, a login that may only look:
// Spareshelf cannot take any of them for its own, and whoever tries wants what is in there.
func TestStorageThatCanOnlyBeRead(t *testing.T) {
	bin := resticHere(t)
	newProfile(t)
	top, password := t.TempDir(), NewPassword()
	port := storagetest.SSHServer(t, map[string]storagetest.Login{
		"ann": {Password: "x", Root: top, Start: "/"}, "ben": {Password: "x", Root: top, Start: "/", ReadOnly: true},
	})
	server := Draft{Kind: KindSFTP, Host: "127.0.0.1", Port: port, User: "ann", Secret: "x", Folder: "one"}
	if _, err := server.Make(t.Context(), bin, password, nil); err != nil {
		t.Fatal(err)
	}
	server.User = "ben"
	if l, err := server.Look(t.Context(), bin); err != nil || l.Found != restic.FoundLocked {
		t.Fatalf("the login that may only look sees %q, %v", l.Found, err)
	}
	_, _, err := server.Join(t.Context(), bin, password)
	if err == nil || !strings.Contains(err.Error(), "may only read there") || !strings.Contains(err.Error(), "recovery sheet") {
		t.Errorf("a login that may only look: %v", err)
	}
	if _, _, err = server.Join(t.Context(), bin, "another password"); err == nil || field(err) != "password" {
		t.Errorf("with another password: %v", err)
	}

	folder := filepath.Join(top, "one")
	storagetest.OnlyForReading(t, folder)
	_, err = Draft{Kind: KindFolder, Path: folder}.Look(t.Context(), bin)
	if err == nil || field(err) != "path" || !strings.Contains(err.Error(), "copy the folder "+folder+" with everything in it") {
		t.Errorf("a folder for reading: %v (field %q)", err, field(err))
	}
	// In one without backups there is nothing to copy.
	empty := filepath.Join(t.TempDir(), "empty")
	if err := os.Mkdir(empty, 0o755); err != nil {
		t.Fatal(err)
	}
	storagetest.OnlyForReading(t, empty)
	_, err = Draft{Kind: KindFolder, Path: empty}.Look(t.Context(), bin)
	if err == nil || field(err) != "path" || strings.Contains(err.Error(), "copy") {
		t.Errorf("an empty folder for reading: %v (field %q)", err, field(err))
	}
}

func TestAddingAServerWithAPassword(t *testing.T) {
	bin := resticHere(t)
	newProfile(t)
	// Whatever is on the list of characters a shell would take for its own, and
	// some that are more than one byte.
	const password = `p@ss&wörd %PATH% "1€" ^ $x`
	d := Draft{Kind: KindSFTP, Host: "127.0.0.1", User: "ann", Secret: password, Folder: "my backups/pc",
		Port: storagetest.Serve(t, "sftp", "--user", "ann", "--pass", password, t.TempDir())}
	r, account := addAndUse(t, bin, d)
	if account != (restic.Account{Name: "ann", Secret: password}) {
		t.Errorf("signs in as %+v", account)
	}
	d.Secret = "something else"
	if _, err := d.Look(t.Context(), bin); err == nil || !strings.Contains(err.Error(), "refused the sign-in") {
		t.Errorf("with another password: %v", err)
	}
	if page := string(Sheet(r, "the password", account, "TEST-PC", time.Now())); !strings.Contains(page, password) ||
		!strings.Contains(page, "my backups/pc") || !strings.Contains(page, d.Port) {
		t.Errorf("the sheet leaves something out:\n%s", page)
	}
}

func TestSigningInWithAPassword(t *testing.T) {
	bin := resticHere(t)
	newProfile(t)
	d := Draft{Kind: KindSFTP, Host: "127.0.0.1", User: "ann", Secret: "a password",
		Port: storagetest.Serve(t, "sftp", "--user", "ann", "--pass", "a password", t.TempDir())}
	if l, err := d.Look(t.Context(), bin); err != nil || l.Found != restic.FoundNothing {
		t.Errorf("%q, %v", l.Found, err)
	}
}

// A server's name can stand for two addresses, and people get in by only one of them.
// "localhost" is such a name here: the test's server is on the one, and Windows tries
// the other first.
func TestAServerWithTwoAddresses(t *testing.T) {
	bin := resticHere(t)
	newProfile(t)
	port := storagetest.SSHServer(t, map[string]storagetest.Login{"ann": {Password: "x", Root: t.TempDir(), Start: "/"}})
	d := Draft{Kind: KindSFTP, Host: "localhost", Port: port, User: "ann", Secret: "x"}
	if l, err := d.Look(t.Context(), bin); err != nil || l.Found != restic.FoundNothing {
		t.Errorf("%q, %v", l.Found, err)
	}
	r, err := d.Repo()
	if err != nil {
		t.Fatal(err)
	}
	f, err := filesOf(t.Context(), d.open(bin, r, NobodysPassword))
	if err != nil {
		t.Fatalf("without restic: %v", err)
	}
	f.Close()
}

// ssh asks this program for the password, and this program is in a folder with
// the user's name in it.
func TestSigningInFromAFolderWithAnyName(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	program, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	there := put(t, filepath.Join(t.TempDir(), "Łukasz Müller", filepath.Base(self)), string(program))
	out, err := exec.CommandContext(t.Context(), there, "-test.v", "-test.run", "^TestSigningInWithAPassword$").CombinedOutput()
	switch {
	case strings.Contains(string(out), "--- SKIP"):
		t.Skip("what it takes is not installed")
	case err != nil:
		t.Errorf("%v\n%s", err, out)
	}
}

func TestAddingAServerWithAKey(t *testing.T) {
	bin := resticHere(t)
	home := newProfile(t)
	k, err := MakeKey(t.Context(), "TEST-PC")
	if err != nil {
		t.Skip(err)
	}
	let := put(t, filepath.Join(home, "authorized_keys"), k.Public+"\n")
	port := storagetest.Serve(t, "sftp", "--authorized-keys", let, t.TempDir())
	addAndUse(t, bin, Draft{Kind: KindSFTP, Host: "127.0.0.1", Port: port, User: "ann", ByKey: true, KeyFile: k.Path})

	// A server that has not been given the key.
	other := filepath.Join(home, "other key")
	if _, err := keygen(t.Context(), "-q", "-t", "ed25519", "-N", "", "-f", other); err != nil {
		t.Fatal(err)
	}
	_, err = Draft{Kind: KindSFTP, Host: "127.0.0.1", Port: port, User: "ann", ByKey: true, KeyFile: other}.Look(t.Context(), bin)
	if err == nil || !strings.Contains(err.Error(), "refused the sign-in") {
		t.Errorf("with a key the server does not have: %v", err)
	}

	// Its own, once everybody here may read it. ssh leaves it alone then, and the server says
	// the same as to a stranger.
	if out, err := exec.CommandContext(t.Context(), "icacls", k.Path, "/grant", "*S-1-1-0:(R)").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	_, err = Draft{Kind: KindSFTP, Host: "127.0.0.1", Port: port, User: "ann", ByKey: true, KeyFile: k.Path}.Look(t.Context(), bin)
	if err == nil || field(err) != "keyFile" || !strings.Contains(err.Error(), "can read the key file") {
		t.Errorf("with a key that others can read: %v, at %q", err, field(err))
	}
}

func TestAddingABucket(t *testing.T) {
	bin := resticHere(t)
	newProfile(t)
	top := t.TempDir()
	if err := os.Mkdir(filepath.Join(top, "mine"), 0o755); err != nil {
		t.Fatal(err)
	}
	port := storagetest.Serve(t, "s3", "--auth-key", "KEYID,SECRETKEY", "--no-cleanup", top)
	d := Draft{Kind: KindS3, Endpoint: "http://127.0.0.1:" + port, Bucket: "mine", KeyID: "KEYID", Secret: " SECRETKEY\r\n"}
	r, account := addAndUse(t, bin, d)
	if account != (restic.Account{Name: "KEYID", Secret: "SECRETKEY"}) {
		t.Errorf("signs in as %+v", account)
	}
	sheetWorks(t, bin, r, account)

	for name, c := range map[string]struct {
		change func(*Draft)
		says   string
	}{
		"another secret":  {func(d *Draft) { d.Secret = "WRONG" }, "refused the secret access key"},
		"another key":     {func(d *Draft) { d.KeyID = "NOBODY" }, "does not know that access key ID"},
		"with encryption": {func(d *Draft) { d.Endpoint = strings.Replace(d.Endpoint, "http:", "https:", 1) }, "without encryption"},
		"nobody there":    {func(d *Draft) { d.Endpoint = "http://127.0.0.1:1" }, "no answer from 127.0.0.1:1"},
	} {
		wrong := d
		c.change(&wrong)
		if _, err := wrong.Look(t.Context(), bin); err == nil || !strings.Contains(err.Error(), c.says) {
			t.Errorf("%s: %v, want it to say %q", name, err, c.says)
		}
	}
}

// ssh waits for whoever answers to say something. What answers may be a web
// page, on a port that was mistyped.
func TestSomethingElseAnswers(t *testing.T) {
	bin := resticHere(t)
	newProfile(t)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				_, _ = c.Read(make([]byte, 64))
				_, _ = io.WriteString(c, "HTTP/1.1 400 Bad Request\r\nContent-Length: 0\r\n\r\n")
			}()
		}
	}()
	_, port, _ := net.SplitHostPort(l.Addr().String())
	_, err = Draft{Kind: KindSFTP, Host: "127.0.0.1", Port: port, User: "ann", Secret: "x"}.Look(t.Context(), bin)
	if err == nil || !strings.Contains(err.Error(), "other than an SSH server") {
		t.Errorf("got %v", err)
	}
}

func TestAServerThatIsNotThere(t *testing.T) {
	bin := resticHere(t)
	newProfile(t)
	_, err := Draft{Kind: KindSFTP, Host: "127.0.0.1", Port: "1", User: "ann", Secret: "x"}.Look(t.Context(), bin)
	if err == nil || !strings.Contains(err.Error(), "no answer from 127.0.0.1") {
		t.Errorf("a server that is off: %v", err)
	}
	// A name that nobody has, in ssh's own words. Looking one up here would ask
	// around in whatever network the tests are run in.
	err = Draft{Kind: KindSFTP}.explain(config.Repo{URL: "sftp://ann@nas.example:22/spareshelf"},
		errors.New("subprocess ssh: ssh: Could not resolve hostname nas.example: No such host is known."))
	if !strings.Contains(err.Error(), "no answer from nas.example") {
		t.Errorf("a name nobody has: %v", err)
	}
}

// Windows' own SSH is a part that can be taken off.
func TestAWindowsWithoutSSH(t *testing.T) {
	bin := resticHere(t)
	newProfile(t)
	t.Setenv("PATH", t.TempDir())
	_, err := Draft{Kind: KindSFTP, Host: "127.0.0.1", User: "ann", Secret: "x"}.Look(t.Context(), bin)
	if err == nil || err.Error() != noSSH {
		t.Errorf("got %v", err)
	}
}

// The ssh of a Windows 10 without its updates never asks for the password, and the server then
// refuses the sign-in.
func TestAnSSHThatAsksNobody(t *testing.T) {
	for said, want := range map[string]bool{
		"OpenSSH_for_Windows_7.7p1, LibreSSL 2.6.5":     true,
		"OpenSSH_for_Windows_8.1p1, LibreSSL 3.0.2":     true,
		"OpenSSH_for_Windows_8.6p1, LibreSSL 3.4.3":     false,
		"OpenSSH_8.4p1, OpenSSL 1.1.1 11 Sep 2018":      false,
		"OpenSSH_10.6p2, OpenSSL 4.1.0 23 Oct 2026\r\n": false,
		"another one 1.0": false,
		"":                false,
	} {
		if got := tooOld(said); got != want {
			t.Errorf("%q is too old: %v", said, got)
		}
	}
}

// sheetWorks types the commands on a recovery sheet into the PowerShell that
// every Windows has, on what stands in for a PC without Spareshelf.
func sheetWorks(t *testing.T, bin string, r config.Repo, account restic.Account) {
	t.Helper()
	store, err := secrets.DefaultStore()
	if err != nil {
		t.Fatal(err)
	}
	password, err := store.Get(r.Secret)
	if err != nil {
		t.Fatal(err)
	}
	page := string(Sheet(r, password, account, "TEST-PC", time.Now()))
	for _, line := range strings.Split(strings.TrimSuffix(page, "\r\n"), "\r\n") {
		if strings.ContainsAny(line, "\r\n") {
			t.Errorf("a line of the sheet ends in the middle: %q", line)
		}
	}
	var script []string
	for _, line := range strings.Split(page, "\r\n") {
		if cmd, ok := strings.CutPrefix(line, "    "); ok {
			script = append(script, cmd)
		}
	}
	if len(script) < 3 {
		t.Fatalf("no commands on the sheet:\n%s", page)
	}
	restored := t.TempDir()
	text := strings.ReplaceAll(strings.Join(script, "\n"), `C:\Restored`, restored)
	c := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-Command", "-")
	c.Stdin = strings.NewReader(text + "\nexit\n")
	c.Env = append(os.Environ(), "PATH="+filepath.Dir(bin)+";"+os.Getenv("PATH"))
	out, _ := c.CombinedOutput()
	found := false
	_ = filepath.WalkDir(restored, func(p string, e os.DirEntry, err error) error {
		found = found || err == nil && e.Name() == "file.txt"
		return nil
	})
	if !found || !strings.Contains(string(out), "1 snapshots") {
		t.Errorf("typing what the sheet says gave\n%s\n\nfrom\n%s", out, text)
	}
	// On the way down to the file is a copy of C:\Users, with its permissions,
	// and nobody but an administrator can delete that.
	if err := os.RemoveAll(restored); err != nil {
		t.Errorf("what it brought back is not theirs to delete: %v", err)
		_ = exec.Command("icacls", restored, "/reset", "/T", "/C", "/Q").Run()
	}
}

func TestTheSheetForStorageWrittenByHand(t *testing.T) {
	r := config.Repo{Name: "box", URL: "rclone:", Backend: "rclone",
		Options: []string{`rclone.program=ssh -p23 -i "C:/Users/Ann Smith/.ssh/key" ann@box.example`}}
	page := string(Sheet(r, "it's a password", restic.Account{}, "TEST-PC", time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)))
	for _, want := range []string{"Spareshelf recovery sheet: box", "26 December 2026", "TEST-PC", "Address:", "rclone:",
		"Backup password:  it's a password", "$env:RESTIC_PASSWORD = 'it''s a password'", "rclone.program=ssh -p23"} {
		if !strings.Contains(page, want) {
			t.Errorf("the sheet does not say %q:\n%s", want, page)
		}
	}
	// The page for adding storage has no field for that address.
	if strings.Contains(page, "choose Add storage") || !strings.Contains(page, "A USB stick made under Keys") {
		t.Errorf("the sheet says to type it in:\n%s", page)
	}
}

// The sheet has to name the kind of storage whose fields take what is on it.
func TestTheSheetNamesTheRightKind(t *testing.T) {
	const box = "sftp://u123456@u123456.your-storagebox.de"
	for _, c := range []struct {
		repo config.Repo
		want string
	}{
		{config.Repo{URL: `E:\Spareshelf backups`, Backend: "local"}, "Drive or folder"},
		{config.Repo{URL: `\\nas\backups\Spareshelf backups`, Backend: "local"}, "NAS or shared folder"},
		{config.Repo{URL: box + "/spareshelf", Backend: "sftp", Account: "u123456"}, "Hetzner Storage Box"},
		// The page asks for a box's password and nothing else.
		{config.Repo{URL: box + "/spareshelf", Backend: "sftp"}, "Server (SFTP)"},
		{config.Repo{URL: box + ":23/spareshelf", Backend: "sftp", Account: "u123456"}, "Server (SFTP)"},
		{config.Repo{URL: "sftp://ann@nas.local/spareshelf", Backend: "sftp", Account: "ann"}, "Server (SFTP)"},
		{config.Repo{URL: "s3:https://s3.example/mine/spareshelf", Backend: "s3", Account: "KEYID"}, "S3 storage"},
	} {
		page := string(Sheet(c.repo, "x", restic.Account{}, "TEST-PC", time.Now()))
		if want := "Choose “" + c.want + "” and type in"; !strings.Contains(page, want) {
			t.Errorf("%s: the sheet does not say %q:\n%s", c.repo.URL, want, page)
		}
	}
}

// Storage that was added with a region does not open without it.
func TestTheSheetNamesTheRegion(t *testing.T) {
	r := config.Repo{URL: "s3:https://s3.example/mine/spareshelf", Backend: "s3", Account: "KEYID"}
	if page := string(Sheet(r, "x", restic.Account{}, "TEST-PC", time.Now())); strings.Contains(page, "Region:") {
		t.Errorf("a region that nobody gave:\n%s", page)
	}
	r.Options = []string{"s3.region=eu-west-9"}
	page := string(Sheet(r, "x", restic.Account{}, "TEST-PC", time.Now()))
	if !strings.Contains(page, "Region:           eu-west-9\r\n") || !strings.Contains(page, "-o 's3.region=eu-west-9'") {
		t.Errorf("the sheet does not give the region both ways:\n%s", page)
	}
}

// Nobody reading the sheet sees a space at the end of a password, and the server
// refuses the sign-in without it.
func TestTheSheetSpellsOutSpaces(t *testing.T) {
	r := config.Repo{URL: "sftp://ann@nas.local:22/spareshelf", Backend: "sftp", Account: "ann"}
	for secret, want := range map[string]string{
		"two words": "two words\r\n",
		"word ":     "word   (it ends with a space)\r\n",
		" word ":    " word   (it begins and ends with a space)\r\n",
	} {
		if page := string(Sheet(r, "x", restic.Account{Name: "ann", Secret: secret}, "TEST-PC", time.Now())); !strings.Contains(page, "Sign-in password: "+want) {
			t.Errorf("%q:\n%s", secret, page)
		}
	}
}

func TestNewPasswordsAreEasyToCopyAndHardToGuess(t *testing.T) {
	looks := regexp.MustCompile(`^([abcdefghjkmnpqrstuvwxyz23456789]{4}-){5}[abcdefghjkmnpqrstuvwxyz23456789]{4}$`)
	seen := map[string]bool{}
	counts := map[rune]int{}
	for range 2000 {
		p := NewPassword()
		if !looks.MatchString(p) || seen[p] {
			t.Fatalf("made %q", p)
		}
		seen[p] = true
		for _, c := range strings.ReplaceAll(p, "-", "") {
			counts[c]++
		}
	}
	// 48,000 letters over 31: 1548 of each, give or take 39.
	for _, c := range PasswordLetters {
		if counts[c] < 1300 || counts[c] > 1800 {
			t.Errorf("%c came up %d times", c, counts[c])
		}
	}
}
