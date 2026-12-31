package storage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/remote"
	"github.com/catualus/spareshelf/internal/restic"
	"github.com/catualus/spareshelf/internal/secrets"
	"github.com/catualus/spareshelf/internal/storage/storagetest"
)

func looked(t *testing.T, g Given) Use {
	t.Helper()
	u, err := g.Look(t.Context())
	if err != nil {
		t.Fatalf("look: %v", err)
	}
	return u
}

// takeBack takes a space back, and tells of it only who is in tell.
func takeBack(ctx context.Context, g Given, tell Taking) (Taken, error) {
	if tell.Found == nil {
		tell.Found = func(Use, Terms) error { return nil }
	}
	if tell.Deleting == nil {
		tell.Deleting = func() error { return nil }
	}
	if tell.Gone == nil {
		tell.Gone = func(int64) {}
	}
	if tell.Waits == nil {
		tell.Waits = func() {}
	}
	return g.TakeBack(ctx, tell)
}

func said(t *testing.T, top string) Terms {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(top, TermsFile))
	if err != nil {
		t.Fatal(err)
	}
	var says Terms
	if err := json.Unmarshal(data, &says); err != nil {
		t.Fatalf("%v in %q", err, data)
	}
	return says
}

func noted(t *testing.T, top string, says Terms) {
	t.Helper()
	data, err := json.Marshal(says)
	if err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(top, TermsFile), string(data))
}

// ownASpace goes through all that an owner does with a space that somebody lives in: sees
// what is in it, changes the size, stops it, goes on, takes it back, and gives it to the
// next one. top is where it is on this PC, and beside a folder outside of it that the same
// login opens, or "" where that is a whole drive.
func ownASpace(t *testing.T, bin string, d Draft, top, beside string) {
	t.Helper()
	ctx := t.Context()
	terms, err := NewTerms("Cat", MinSpace)
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Give(ctx, terms); err != nil {
		t.Fatal(err)
	}
	r, err := d.Repo()
	if err != nil {
		t.Fatal(err)
	}
	g := Given{URL: r.URL, Login: d, Terms: terms}
	if r.Folder() != "" {
		g.Login = Draft{}
	}
	if u := looked(t, g); !u.Theirs || u.MovedIn || u.Gone || u.Files != 0 || u.Held != 0 || u.Says == nil || *u.Says != terms || u.Mark != "" {
		t.Errorf("before anyone moves in: %+v", u)
	}

	// Somebody moves in.
	password := NewPassword()
	lent, err := d.Make(ctx, bin, password, nil)
	if err != nil {
		t.Fatal(err)
	}
	store, err := secrets.DefaultStore()
	if err != nil {
		t.Fatal(err)
	}
	lent.Name, lent.Secret = "lent", "repo-lent"
	secrets := map[string]string{lent.Secret: password}
	if lent.Account != "" {
		secrets[lent.AccountSecret()] = d.Account(lent).Secret
	}
	for name, secret := range secrets {
		if err := store.Set(name, secret); err != nil {
			t.Fatal(err)
		}
	}
	repo := mustOpen(t, bin, lent)
	src := filepath.Join(t.TempDir(), "kept")
	letter := put(t, filepath.Join(src, "letter.txt"), "Dear Ann")
	backup := func() (string, error) {
		put(t, filepath.Join(src, fmt.Sprint(time.Now().UnixNano())), strings.Repeat("something new ", 1000))
		sum, err := repo.Backup(ctx, []string{src}, restic.BackupOptions{}, func(restic.Event) {})
		if err != nil {
			return "", err
		}
		return sum.SnapshotID, nil
	}
	var last string
	for range 2 {
		if last, err = backup(); err != nil {
			t.Fatalf("back up: %v", err)
		}
	}
	held, _, err := Held(ctx, lent, repo)
	if err != nil {
		t.Fatal(err)
	}
	note, err := os.Stat(filepath.Join(top, TermsFile))
	if err != nil {
		t.Fatal(err)
	}
	u := looked(t, g)
	if !u.Theirs || !u.MovedIn || u.Backups != 2 || time.Since(u.Newest).Abs() > time.Minute || u.Held != held-note.Size() || u.Files < 6 || u.Mark == "" {
		t.Errorf("after two backups, with %d held: %+v", held, u)
	}
	g.Mark = u.Mark
	if said, err := repo.Lent(ctx); said.Over || said.Closed != nil || said.Limit != g.Terms.LimitBytes || err != nil {
		t.Errorf("while they store something: %+v, %v", said, err)
	}
	if beside != "" {
		if u.Beside != 0 || u.AtLeast {
			t.Errorf("nothing is beside it, and it counts %d", u.Beside)
		}
		put(t, filepath.Join(beside, "photos", "2026", "a.jpg"), strings.Repeat("x", 1000))
		put(t, filepath.Join(beside, "one more"), "12345")
		if u := looked(t, g); u.Beside != 1005 || u.AtLeast || u.Held != held-note.Size() {
			t.Errorf("with 1005 beside it: %+v", u)
		}
	} else if !u.AtLeast {
		t.Errorf("a whole drive is beside it: %+v", u)
	}

	// Another size, and then no more.
	say := func(change func(*Terms)) {
		t.Helper()
		next := g.Terms
		change(&next)
		got, err := g.Say(ctx, next)
		if err != nil || got != next || said(t, top) != next {
			t.Fatalf("it says %+v, %v, want %+v", got, err, next)
		}
		g.Terms = got
	}
	say(func(t *Terms) { t.LimitBytes = 5 * gib })
	if _, terms, err := Held(ctx, lent, repo); err != nil || terms.LimitBytes != 5*gib {
		t.Errorf("they are told of %d, %v", terms.LimitBytes, err)
	}
	if _, err := g.Say(ctx, Terms{Version: termsVersion, ID: terms.ID, Owner: "Cat", LimitBytes: 5}); field(err) != "limit" {
		t.Errorf("a size that is none: %v", err)
	}
	say(func(t *Terms) { t.Stopped = true })
	var closed *ClosedError
	if _, err := backup(); !errors.As(err, &closed) || closed.TakenBack || closed.Owner != "Cat" {
		t.Errorf("backed up into a space that is stopped: %v", err)
	}
	if _, terms, err := Held(ctx, lent, repo); err != nil || !terms.Stopped {
		t.Errorf("they are told %+v, %v", terms, err)
	}
	if said, err := repo.Lent(ctx); said.Over || !errors.As(said.Closed, &closed) || closed.TakenBack || said.Limit != 5*gib || err != nil {
		t.Errorf("while they store something when it is stopped: %+v, %v", said, err)
	}
	if got := dump(t, repo, last, letter); string(got) != "Dear Ann" {
		t.Errorf("restored from it: %q", got)
	}
	if _, err := d.Make(ctx, bin, password, nil); err == nil || !strings.Contains(err.Error(), "Cat has stopped this space") {
		t.Errorf("moved into a space that is stopped: %v", err)
	}
	// They have a new PC, and all they want is what is in there.
	if again, _, err := d.Join(ctx, bin, password); err != nil || again.LentBy != "Cat" {
		t.Errorf("on another PC: %+v, %v", again, err)
	}
	say(func(t *Terms) { t.Stopped = false })
	if _, err := backup(); err != nil {
		t.Errorf("after it goes on: %v", err)
	}

	// They can write there, and so they can change what the note says, or take it away.
	more := g.Terms
	more.LimitBytes = MaxSpace
	noted(t, top, more)
	if u := looked(t, g); !u.Theirs || u.Says == nil || u.Says.LimitBytes != MaxSpace {
		t.Errorf("with a note of theirs: %+v", u)
	}
	stranger := g
	stranger.Mark = ""
	for _, c := range []struct {
		what string
		do   func()
	}{
		{"without a note", func() {
			if err := os.Remove(filepath.Join(top, TermsFile)); err != nil {
				t.Fatal(err)
			}
		}},
		{"with a note of nonsense", func() { put(t, filepath.Join(top, TermsFile), "{") }},
		{"with the note of another space", func() { noted(t, top, Terms{Version: 1, ID: "another", Owner: "Cat", LimitBytes: 5 * gib}) }},
		{"with a note from before there were IDs", func() { noted(t, top, Terms{Version: 1, Owner: "Cat", LimitBytes: 5 * gib}) }},
	} {
		c.do()
		before := filesIn(t, top)
		if u := looked(t, g); !u.Theirs {
			t.Errorf("%s: the same backups are not known again: %+v", c.what, u)
		}
		if u := looked(t, stranger); u.Theirs {
			t.Errorf("%s: anything passes for theirs: %+v", c.what, u)
		}
		if _, err := stranger.Say(ctx, g.Terms); err != ErrOther {
			t.Errorf("%s: something was written there: %v", c.what, err)
		}
		if _, err := stranger.Shut(ctx); err != ErrOther {
			t.Errorf("%s: it was stopped: %v", c.what, err)
		}
		if _, err := takeBack(ctx, stranger, Taking{Found: func(Use, Terms) error { return errors.New("it begins") }}); err != ErrOther {
			t.Errorf("%s: it was about to be deleted: %v", c.what, err)
		}
		if after := filesIn(t, top); !slices.Equal(before, after) {
			t.Errorf("%s: there was %q, and now %q", c.what, before, after)
		}
		if err := os.Remove(filepath.Join(top, TermsFile)); err != nil && c.what != "without a note" {
			t.Fatal(err)
		}
	}
	say(func(*Terms) {}) // as it was

	// It is about to end, and until it does nothing more goes in.
	shut := g.Terms
	shut.Stopped = true
	for range 2 {
		if got, err := g.Shut(ctx); err != nil || got.ID != shut.ID || said(t, top) != shut {
			t.Errorf("before it is taken back it says %+v, %v", said(t, top), err)
		}
	}
	if _, err := backup(); !errors.As(err, &closed) || closed.TakenBack {
		t.Errorf("backed up into a space that is about to be taken back: %v", err)
	}

	// It ends, and their restic is storing something: it has its lock there. What it still
	// sends until it is stopped goes with the rest.
	put(t, filepath.Join(top, "locks", "one"), "a lock")
	defer func(long time.Duration) { theyStop = long }(theyStop)
	theyStop = time.Hour
	const late = "one more pack"
	waited := 0
	waits := func() {
		waited++
		put(t, filepath.Join(top, "late"), late)
		theyStop = 0
	}
	u = looked(t, g)
	before := filesIn(t, top)
	stop := errors.New("not yet")
	for what, tell := range map[string]Taking{
		"at the beginning":           {Found: func(Use, Terms) error { return stop }},
		"before anything is deleted": {Deleting: func() error { return stop }},
	} {
		if got, err := takeBack(ctx, g, tell); err != stop || got != (Taken{}) || !slices.Equal(filesIn(t, top), before) {
			t.Errorf("%s it could not go on: %+v, %v, and there is %q", what, got, err, filesIn(t, top))
		}
	}
	if beside != "" && r.Folder() == "" && config.BackendOf(r.URL) == "sftp" { // a folder in place of the note
		if err := errors.Join(os.Remove(filepath.Join(top, TermsFile)), os.Mkdir(filepath.Join(top, TermsFile), 0o755)); err != nil {
			t.Fatal(err)
		}
	}
	var bytes, told int64
	var files, begun int
	got, err := takeBack(ctx, g, Taking{Waits: waits, Found: func(u Use, _ Terms) error { told = u.Held; return nil },
		Deleting: func() error { begun = files + 1; return nil }, Gone: func(n int64) { bytes += n; files++ }})
	if err != nil || got.Rest || got.Left != 0 || got.Older || !got.Touched || told != u.Held || got.Bytes != told+int64(len(late)) || got.Bytes != bytes ||
		got.Files != u.Files+1 || got.Files != files || waited != 1 || begun != 1 {
		t.Fatalf("%+v, %v, of %+v, after waiting %d times", got, err, u, waited)
	}
	if left := filesIn(t, top); !slices.Equal(left, []string{TermsFile}) || !said(t, top).TakenBack {
		t.Errorf("there is still %q", left)
	}
	if beside != "" {
		if left := filesIn(t, filepath.Join(beside, "photos")); len(left) != 1 {
			t.Errorf("beside it there is %q", left)
		}
	}
	if u := looked(t, g); !u.Theirs || u.MovedIn || !u.Empty() || u.Says == nil || !u.Says.TakenBack {
		t.Errorf("after that: %+v", u)
	}
	// Where it was taken back from another PC, that is not put right by accident.
	if _, err := g.Say(ctx, g.Terms); err != errBackElsewhere || !said(t, top).TakenBack {
		t.Errorf("it says %+v again: %v", said(t, top), err)
	}
	if got, err := g.Shut(ctx); err != nil || got != g.Terms || !said(t, top).TakenBack {
		t.Errorf("stopped after that, it says %+v, %v", said(t, top), err)
	}
	g.Ending, g.Cleared = true, true
	if said, err := repo.Lent(ctx); !said.Over || !errors.As(said.Closed, &closed) || !closed.TakenBack || err != nil {
		t.Errorf("while they store something when it is taken back: %+v, %v", said, err)
	}
	if _, err := backup(); !errors.As(err, &closed) || !closed.TakenBack {
		t.Errorf("backed up into what was taken back: %v", err)
	}
	if _, err := d.Make(ctx, bin, password, nil); err == nil || !strings.Contains(err.Error(), "Cat has taken this space back") {
		t.Errorf("moved into what was taken back: %v", err)
	}
	theyStop = time.Hour
	if got, err := takeBack(ctx, g, Taking{Waits: waits}); err != nil || got != (Taken{}) || waited != 1 {
		t.Errorf("once more: %+v, %v, after waiting %d times", got, err, waited)
	}

	// Somebody else gets it, and the old note in the settings is of nothing that is there.
	next, err := NewTerms("Cat", 2*MinSpace)
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Give(ctx, next); err != nil {
		t.Fatal(err)
	}
	if u := looked(t, g); u.Theirs {
		t.Errorf("the space of the next one passes for the last one's: %+v", u)
	}
	if _, err := takeBack(ctx, g, Taking{}); err != ErrOther || said(t, top) != next {
		t.Errorf("it was taken from the next one: %v", err)
	}
}

func TestOwningASpaceOnAServer(t *testing.T) {
	bin := resticHere(t)
	newProfile(t)
	root := t.TempDir()
	put(t, filepath.Join(root, "home", "ann", ".ssh", "authorized_keys"), "a key")
	put(t, filepath.Join(root, "etc", "passwd"), "not theirs")
	port := storagetest.SSHServer(t, map[string]storagetest.Login{"ann": {Password: "pass word", Root: root, Start: "/home/ann"}})
	d := Draft{Kind: KindSFTP, Host: "127.0.0.1", Port: port, User: "ann", Secret: "pass word", Folder: "deep/er", Passed: true}
	ownASpace(t, bin, d, filepath.Join(root, "home", "ann", "deep", "er"), filepath.Join(root, "home", "ann"))
}

func TestOwningASpaceInABucket(t *testing.T) {
	bin := resticHere(t)
	newProfile(t)
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "theirs"), 0o755); err != nil {
		t.Fatal(err)
	}
	port := storagetest.Serve(t, "s3", "--auth-key", "KEYID,SECRETKEY", root)
	d := Draft{Kind: KindS3, Endpoint: "http://127.0.0.1:" + port, Bucket: "theirs", KeyID: "KEYID", Secret: "SECRETKEY"}
	ownASpace(t, bin, d, filepath.Join(root, "theirs", "spareshelf"), filepath.Join(root, "theirs"))
}

// The owner has rights of their own on a NAS, and what somebody puts into their folder
// must not turn those against them.
func TestOwningASharedFolder(t *testing.T) {
	bin := resticHere(t)
	newProfile(t)
	was := mostBeside
	mostBeside = 3
	t.Cleanup(func() { mostBeside = was })
	here := t.TempDir()
	letter, rest, _ := strings.Cut(here, ":")
	there := `\\localhost\` + letter + `$` + rest
	if _, err := os.Stat(there); err != nil {
		t.Skip("this PC does not share its own drive: ", err)
	}
	top := filepath.Join(here, "space")
	d := Draft{Kind: KindFolder, Path: filepath.Join(there, "space")}
	ownASpace(t, bin, d, top, "")

	mine := put(t, filepath.Join(here, "mine", "photo.jpg"), "mine")
	link := func(at, to string) {
		t.Helper()
		if out, err := exec.Command("cmd", "/c", "mklink", "/J", at, to).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	terms := said(t, top)
	g := Given{URL: d.Path, Terms: terms}
	put(t, filepath.Join(top, "data", "ab", "pack"), "x")
	link(filepath.Join(top, "data", "way out"), filepath.Dir(mine))
	if got, err := takeBack(t.Context(), g, Taking{}); err != nil || got.Files != 2 {
		t.Errorf("%+v, %v", got, err)
	}
	if _, err := os.Stat(mine); err != nil {
		t.Errorf("the owner's own went with it: %v", err)
	}
	// The folder itself is one that leads to the owner's.
	if err := os.RemoveAll(top); err != nil {
		t.Fatal(err)
	}
	if u := looked(t, g); !u.Gone || !u.Theirs {
		t.Errorf("with the folder gone: %+v", u)
	}
	if _, err := g.Say(t.Context(), terms); err != errGoneSpace {
		t.Errorf("written into a folder that is gone: %v", err)
	}
	if got, err := g.Shut(t.Context()); err != nil || got != terms {
		t.Errorf("a folder that is gone could not be taken back: %v", err)
	}
	noted(t, filepath.Dir(mine), terms)
	link(top, filepath.Dir(mine))
	if _, err := takeBack(t.Context(), g, Taking{}); err == nil || len(filesIn(t, filepath.Dir(mine))) != 2 {
		t.Errorf("it led to the owner's own folder: %v", err)
	}
	if _, err := g.Shut(t.Context()); err == nil || said(t, filepath.Dir(mine)).Stopped {
		t.Errorf("and it was written into: %v", err)
	}
}

// What is next to a folder of somebody's, and what is not: the login's own settings, and
// what the storage makes for itself.
func TestWhatIsBesideASpace(t *testing.T) {
	top := t.TempDir()
	const large = 1 << 20
	for name, size := range map[string]int{
		"a/space/config": 1, "a/space/data/x": 1, "a/b": 10, "a/c/d/e": 60, "f": 1000, "a/.profile": 1, ".ssh/authorized_keys": 1,
		"$Recycle.Bin/x": 1, "#recycle/y": 1, "a/lost+found/z": 1, "#snapshot/monday/f": 1, ".zfs/snapshot/monday/f": 1,
		"@Recycle/f": 1, "a/.recycle/f": 1, "a/.films/one": 40, // which nobody has by itself
		".ssh/films/one": 100, ".bashrc": large, ".mailrc/one": 200, ".snapshots": 300, // nor any of these
	} {
		put(t, filepath.Join(top, filepath.FromSlash(name)), strings.Repeat("x", size))
	}
	in := func(at string) remote.Folder { return remote.Here(filepath.Join(top, filepath.FromSlash(at))) }
	// Without a way to theirs, all of a counts, with whatever is hidden in it.
	for way, want := range map[string]int64{"a/space": large + 1710, "a/none": large + 1712, "": large + 1715} {
		var got int64
		bins, err := besides(t.Context(), way, in, func(n int64) { got += n }, func() { t.Error("there is more") })
		if n := len(bins); err != nil || got != want || way != "" && n != 3 || way == "" && n != 2 {
			t.Errorf("beside %q there are %d and %d recycle bins, %v, want %d", way, got, n, err, want)
		}
	}
}

// What was deleted can be there all the same, in a recycle bin that the storage has for all of
// it. Spareshelf takes it for gone, so whoever pays for the room has to hear of it: before they
// give it away, while somebody has it, and when they take it back.
func TestARecycleBin(t *testing.T) {
	newProfile(t)
	terms, err := NewTerms("Cat", MinSpace)
	if err != nil {
		t.Fatal(err)
	}
	pack := strings.Repeat("a pack", 1000)
	fill := func(t *testing.T, top string) {
		t.Helper()
		noted(t, top, terms)
		put(t, filepath.Join(top, "config"), "theirs")
		put(t, filepath.Join(top, "keys", "one"), "a key")
		put(t, filepath.Join(top, "data", "ab", "pack"), pack)
	}
	const says = "What is deleted there goes to a recycle bin, and takes up room until somebody empties it."

	root, own := t.TempDir(), t.TempDir()
	port := storagetest.SSHServer(t, map[string]storagetest.Login{
		"ann": {Password: "x", Root: root, Start: "/", Bin: "/#recycle"},
		"ben": {Password: "x", Root: own, Start: "/spareshelf", Bin: "/spareshelf/.recycle"}, // all that is theirs
	})
	if err := os.MkdirAll(filepath.Join(own, "spareshelf"), 0o755); err != nil {
		t.Fatal(err)
	}
	for user, top := range map[string]string{"ann": filepath.Join(root, "spareshelf"), "ben": filepath.Join(own, "spareshelf")} {
		d := Draft{Kind: KindSFTP, Host: "127.0.0.1", Port: port, User: user, Secret: "x"}
		if user == "ben" {
			d.Folder = "/spareshelf"
		}
		got, err := d.Try(t.Context(), gib, nil)
		if err != nil || !got.Passed() || !strings.Contains(told(got), says) {
			t.Fatalf("%s: %v\n%s", user, err, told(got))
		}
		if again, err := d.Try(t.Context(), gib, nil); err != nil || !again.Passed() { // and by now there is a file of ours in it
			t.Errorf("%s, tried again: %v\n%s", user, err, told(again))
		}
		d.Passed = true
		r, err := d.Repo()
		if err != nil {
			t.Fatal(err)
		}
		fill(t, top)
		g := Given{URL: r.URL, Login: d, Terms: terms}
		size := int64(len("theirs") + len("a key") + len(pack))
		before := looked(t, g)
		if before.Held != size || before.Beside != 0 || before.Binned != 2*64<<10 {
			t.Errorf("%s has %+v", user, before)
		}
		// Whoever takes it back has to hear that this is deleted with it.
		if want := map[string]int64{"ben": before.Binned}[user]; before.BinnedIn != want {
			t.Errorf("%s has %d of that in the space itself, want %d", user, before.BinnedIn, want)
		}
		taken, err := takeBack(t.Context(), g, Taking{})
		if err != nil || taken.Files < 3 || taken.Rest || taken.Older {
			t.Errorf("%s, taken back: %+v, %v", user, taken, err)
		}
		// Where the bin is a part of the space, it goes along.
		if beside := user == "ann"; taken.Binned != beside {
			t.Errorf("%s, taken back, and something is in the bin: %v", user, taken.Binned)
		} else if u := looked(t, g); !u.Empty() || beside && u.Binned < size || !beside && u.Binned != 0 {
			t.Errorf("%s, and then there is %+v", user, u)
		}
	}

	// On a NAS, where Windows deletes. The file of the try is in the bin already.
	defer func(is func() string) { testName = is }(testName)
	testName = func() string { return testFile + "now" }
	for _, c := range []struct{ what, has, want string }{
		{"without a bin", "", ""},
		{"with one that is switched off", "#recycle/" + OwnFolder + "/" + testFile + "before", ""},
		{"with one", "#recycle/" + OwnFolder + "/" + testFile + "now", says},
		{"with one of Samba's, that has had it before", ".recycle/ann/Copy #1 of " + testFile + "now", says},
	} {
		top := t.TempDir()
		if c.has != "" {
			put(t, filepath.Join(top, filepath.FromSlash(c.has)), "x")
		}
		var got Trial
		if err := got.share(t.Context(), sharedAs(top), filepath.Join(top, OwnFolder), nil, nil); err != nil || !got.Passed() ||
			strings.Contains(told(got), "recycle bin") != (c.want != "") || !strings.Contains(told(got), c.want) {
			t.Errorf("%s: %v\n%s", c.what, err, told(got))
		}
	}
	top := t.TempDir()
	shut := filepath.Join(top, "#recycle")
	if err := os.Mkdir(shut, 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("icacls", shut, "/deny", "*S-1-1-0:(RD)").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	t.Cleanup(func() { _ = exec.Command("icacls", shut, "/reset").Run() })
	var got Trial
	if err := got.share(t.Context(), sharedAs(top), filepath.Join(top, OwnFolder), nil, nil); err != nil || !got.Passed() ||
		!strings.Contains(told(got), "There is a recycle bin there that your own login does not open.") {
		t.Errorf("with a bin that is closed: %v\n%s", err, told(got))
	}

	// There it is beside the space, and is not deleted with it.
	here := t.TempDir()
	letter, rest, _ := strings.Cut(here, ":")
	there := `\\localhost\` + letter + `$` + rest
	if _, err := os.Stat(there); err != nil {
		t.Skip("this PC does not share its own drive: ", err)
	}
	for _, binned := range []bool{false, true} {
		fill(t, filepath.Join(here, "space"))
		if binned {
			put(t, filepath.Join(here, "#recycle", "space", "data", "ab", "pack"), pack)
		}
		g := Given{URL: filepath.Join(there, "space"), Terms: terms}
		if taken, err := takeBack(t.Context(), g, Taking{}); err != nil || taken.Files != 3 || taken.Binned != binned {
			t.Errorf("on a NAS, with something in its bin %v: %+v, %v", binned, taken, err)
		}
	}
}

// A login's own folder has a few small files from the start. What somebody puts under such a
// name is theirs like the rest, or a space with nothing else in it would pass for empty, and
// all of that would be deleted without a word.
func TestWhatGoesByTheNameOfASetting(t *testing.T) {
	terms, err := NewTerms("Cat", MinSpace)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name string
		size int
		want Use
	}{
		{".ssh/authorized_keys", 400, Use{}},
		{".profile", 800, Use{}},
		{"@eaDir/one.jpg", 1000, Use{}},
		{".snapshots/monday/films/one", 1000, Use{}},
		{".ssh/films/one", 1000, Use{Files: 1, Held: 1000, setting: 1}},
		{".ssh/authorized_keys", 1 << 20, Use{Files: 1, Held: 1 << 20, setting: 1}},
		{".profile/one", 1000, Use{Files: 1, Held: 1000, setting: 1}},
		{"films/one", 1000, Use{Files: 1, Held: 1000, foreign: true}},
		{"data/ab/pack", 1000, Use{Files: 1, Held: 1000}},
		{".recycle/films/one", 1000, Use{Binned: 1000, BinnedIn: 1000}},
		{"#recycle/data/ab/pack", 1000, Use{Binned: 1000, BinnedIn: 1000}},
	} {
		top := t.TempDir()
		put(t, filepath.Join(top, filepath.FromSlash(c.name)), strings.Repeat("x", c.size))
		g := Given{URL: top, Terms: terms}
		// Nor does it say that somebody else has come to be there, as anything else may.
		c.want.Theirs = c.want.Files == c.want.setting
		if got := looked(t, g); got != c.want || got.Empty() != (c.want.Files == 0) {
			t.Errorf("with %s of %d: %+v, want %+v", c.name, c.size, got, c.want)
		}
	}
}

// The line drops while a space is taken back. Nothing can open those backups any more, and
// what is left of them goes the next time.
func TestTakingBackIsCutOff(t *testing.T) {
	newProfile(t)
	root := t.TempDir()
	var answers atomic.Int64
	answers.Store(1 << 40)
	port := storagetest.SSHServer(t, map[string]storagetest.Login{"ann": {Password: "x", Root: root, Start: "/",
		Cut: func() bool { return answers.Add(-1) < 0 }}})
	d := Draft{Kind: KindSFTP, Host: "127.0.0.1", Port: port, User: "ann", Secret: "x", Passed: true}
	terms, err := NewTerms("Cat", MinSpace)
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Give(t.Context(), terms); err != nil {
		t.Fatal(err)
	}
	top := filepath.Join(root, "spareshelf")
	put(t, filepath.Join(top, "config"), "what tells them apart")
	put(t, filepath.Join(top, "keys", "one"), "a key")
	for i := range 300 {
		put(t, filepath.Join(top, "data", fmt.Sprintf("%02x", i%7), fmt.Sprint(i)), "a pack")
	}
	r, err := d.Repo()
	if err != nil {
		t.Fatal(err)
	}
	g := Given{URL: r.URL, Login: d, Terms: terms}
	g.Mark = looked(t, g).Mark
	// Before the first deletion there is nothing to regret. From then on nobody knows whether
	// one was done that got no answer.
	begin := errors.New("it is about to delete something")
	if got, err := takeBack(t.Context(), g, Taking{Found: func(Use, Terms) error { answers.Store(1); return nil },
		Deleting: func() error { return begin }}); len(Problems(err)) != 1 || got != (Taken{}) {
		t.Errorf("cut off before that: %+v, %v", got, err)
	}
	answers.Store(1 << 40)
	before := filesIn(t, top)
	for n := int64(1); ; n++ {
		got, err := takeBack(t.Context(), g, Taking{Deleting: func() error { answers.Store(n); return nil }})
		answers.Store(1 << 40)
		if len(Problems(err)) != 1 || got.Files != 0 || n > 50 {
			t.Fatalf("cut off after %d answers: %+v, %v", n, got, err)
		}
		if got.Touched {
			break
		}
		if now := filesIn(t, top); !slices.Equal(now, before) {
			t.Fatalf("cut off after %d answers nothing was touched, and there is %q", n, now)
		}
	}
	put(t, filepath.Join(top, "config"), "what tells them apart")
	taken, err := takeBack(t.Context(), g, Taking{Deleting: func() error { answers.Store(150); return nil }})
	if len(Problems(err)) != 1 || taken.Files < 10 || taken.Files > 150 || !taken.Touched {
		t.Fatalf("cut off after %d files: %v", taken.Files, err)
	}
	answers.Store(1 << 40)
	left := filesIn(t, top)
	if slices.Contains(left, "config") || slices.Contains(left, "keys/one") || len(left) < 150 {
		t.Errorf("there is %d left, with %q", len(left), left[:3])
	}
	put(t, filepath.Join(top, TermsFile), "") // it could have been in the middle of this
	if u := looked(t, g); u.Theirs {
		t.Error("anything passes for theirs")
	}
	g.Ending = true
	if u := looked(t, g); u.Theirs {
		t.Error("something that nobody has deleted from passes for what is left")
	}
	g.Cleared = true
	if u := looked(t, g); !u.Theirs {
		t.Error("what is left is not known for theirs any more")
	}
	// The place could be in use for something else by then.
	picture := put(t, filepath.Join(top, "photos", "one.jpg"), "a picture")
	if got, err := takeBack(t.Context(), g, Taking{}); !errors.Is(err, ErrOther) || got.Files != 0 {
		t.Errorf("with a picture among it: %+v, %v", got, err)
	}
	if err := os.RemoveAll(filepath.Dir(picture)); err != nil {
		t.Fatal(err)
	}
	if got, err := takeBack(t.Context(), g, Taking{}); err != nil || got.Files != len(left)-1 {
		t.Errorf("the second time: %+v, %v", got, err)
	}
	if left := filesIn(t, top); !slices.Equal(left, []string{TermsFile}) || !said(t, top).TakenBack {
		t.Errorf("there is still %q", left)
	}
	// Somebody has moved in there since, and it is not known who.
	put(t, filepath.Join(top, "config"), "somebody else's")
	put(t, filepath.Join(top, TermsFile), "")
	if u := looked(t, g); u.Theirs {
		t.Error("a new repository passes for what is left of the old one")
	}
}

// Something is on its way there while a space is taken back. That is waited for once, as long
// as their Spareshelf takes to stop, and only where there is a sign of it.
func TestTakingBackWhileSomethingIsStored(t *testing.T) {
	defer func(long time.Duration) { theyStop = long }(theyStop)
	pack := filepath.Join("data", "ab", strings.Repeat("ab", 32))
	half := pack + "-tmp-123"
	var top string
	open := func(name string) func() {
		f, err := os.Create(filepath.Join(top, name))
		if err != nil {
			t.Fatal(err)
		}
		return func() { f.Close() }
	}
	lock := func(ago time.Duration) {
		at := time.Now().Add(-ago)
		if err := os.Chtimes(put(t, filepath.Join(top, "locks", "one"), "a lock"), at, at); err != nil {
			t.Fatal(err)
		}
	}
	enough := errors.New("enough")
	next := func() {} // is stored as soon as something was deleted, however busy this PC is
	for _, c := range []struct {
		what string
		// before is what there is, and returns what ends it. It ends while it is waited for,
		// or after all of it when late.
		before func() (end func())
		late   bool
		waits  int
		want   string // in the error, or "" for none
	}{
		{"nothing", func() func() { return nil }, false, 0, ""},
		{"a lock from before", func() func() { lock(7 * time.Minute); return nil }, false, 0, ""},
		{"a lock", func() func() { lock(4 * time.Minute); return nil }, false, 1, ""},
		{"a file on its way", func() func() { return open(half) }, false, 1, ""},
		{"a file on its way that stays", func() func() { return open(half) }, true, 1, "still being stored there"},
		{"a file that somebody has open", func() func() { return open(pack) }, true, 0, "used by another process"},
		{"one after another", func() func() {
			n := 0
			next = func() {
				n++
				at := filepath.Join(top, "data", "cd", fmt.Sprint(n))
				if err := errors.Join(os.MkdirAll(filepath.Dir(at), 0o755), os.WriteFile(at, []byte("a pack"), 0o600)); err != nil {
					t.Error(err)
				}
			}
			return func() { next = func() {} }
		}, true, 1, "still being stored there"},
		{"until it is cancelled", func() func() { lock(0); return nil }, false, 1, enough.Error()},
	} {
		t.Run(c.what, func(t *testing.T) {
			ctx, cancel := context.WithCancelCause(t.Context())
			defer cancel(nil)
			top = filepath.Join(t.TempDir(), "space")
			terms, err := NewTerms("Cat", MinSpace)
			if err != nil {
				t.Fatal(err)
			}
			noted(t, top, terms)
			put(t, filepath.Join(top, "config"), "theirs")
			put(t, filepath.Join(top, "data", "ab", "one"), "a pack")
			end := c.before()
			if end == nil {
				end = func() {}
			}
			waited := 0
			theyStop = time.Hour
			g := Given{URL: top, Terms: terms}
			got, err := takeBack(ctx, g, Taking{Gone: func(int64) { next() }, Waits: func() {
				if waited++; c.want == enough.Error() {
					cancel(enough)
					return
				}
				if !c.late {
					end()
				}
				theyStop = 0
			}})
			if waited != c.waits || got.Files < 2 || (err != nil) != (c.want != "") || err != nil && !strings.Contains(err.Error(), c.want) {
				t.Errorf("%+v, %v, after waiting %d times", got, err, waited)
			}
			end()
			theyStop = 0
			g.Ending, g.Cleared = true, true
			if _, err := takeBack(t.Context(), g, Taking{}); err != nil {
				t.Errorf("once that has ended: %v", err)
			}
			if left := filesIn(t, top); !slices.Equal(left, []string{TermsFile}) || !said(t, top).TakenBack {
				t.Errorf("there is still %q", left)
			}
		})
	}
}

// The first spaces had no ID. One is given an ID when it is taken back, and the power can go
// before that is written into it.
func TestTakingBackASpaceFromBeforeIDs(t *testing.T) {
	top := filepath.Join(t.TempDir(), "space")
	was := Terms{Version: 1, Owner: "Cat", LimitBytes: MinSpace}
	noted(t, top, was)
	put(t, filepath.Join(top, "config"), "theirs")
	g := Given{URL: top, Terms: was}
	var note Terms
	stop := errors.New("the power goes")
	if _, err := takeBack(t.Context(), g, Taking{Found: func(_ Use, n Terms) error { note = n; return stop }}); err != stop || note.ID == "" || !note.TakenBack {
		t.Fatalf("%v, and the note is %+v", err, note)
	}
	g.Terms.ID, g.Ending = note.ID, true // which is what the settings have by then
	if got, err := takeBack(t.Context(), g, Taking{}); err != nil || got.Files != 1 || said(t, top) != note {
		t.Errorf("%+v, %v, and it says %+v", got, err, said(t, top))
	}

	// One is given to it as soon as it is about to be taken back.
	noted(t, top, was)
	put(t, filepath.Join(top, "config"), "theirs")
	g = Given{URL: top, Terms: was}
	if got, err := g.Shut(t.Context()); err != nil || got.ID == "" || !got.Stopped || said(t, top) != got {
		t.Errorf("it is stopped as %+v, %v, and says %+v", got, err, said(t, top))
	}
}

// What somebody leaves in their space must neither hide the rest of it nor keep it from being
// taken back.
func TestAnOddSpace(t *testing.T) {
	newProfile(t)
	defer func(long time.Duration) { lookFor = long }(lookFor)
	lookFor = 20 * time.Second
	terms, err := NewTerms("Cat", MinSpace)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	var slow atomic.Bool
	// A server that takes its time once it is told to, and one folder that nobody is let into.
	port := storagetest.SSHServer(t, map[string]storagetest.Login{"ann": {Password: "x", Root: root, Start: "/", Closed: []string{"/spareshelf/mine"},
		Cut: func() bool {
			if slow.Load() {
				time.Sleep(20 * time.Millisecond)
			}
			return false
		}}})
	d := Draft{Kind: KindSFTP, Host: "127.0.0.1", Port: port, User: "ann", Secret: "x", Passed: true}
	r, err := d.Repo()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		where string
		g     Given
		top   string
	}{
		{"on a server", Given{URL: r.URL, Login: d, Terms: terms}, filepath.Join(root, "spareshelf")},
		{"on a NAS", Given{URL: filepath.Join(t.TempDir(), "space"), Terms: terms}, ""},
	} {
		if c.top == "" {
			c.top = c.g.URL
		}
		fill := func() {
			noted(t, c.top, terms)
			put(t, filepath.Join(c.top, "config"), strings.Repeat("x", 64<<10+1)) // which is none of restic's
			put(t, filepath.Join(c.top, "keys", "one"), "a key")
			put(t, filepath.Join(c.top, "data", "ab", "pack"), "a pack")
			// What a disk and a NAS have by themselves is nobody's.
			put(t, filepath.Join(c.top, "lost+found", "x"), "a piece")
			put(t, filepath.Join(c.top, "@eaDir", "x"), "a small picture")
		}
		fill()
		if u := looked(t, c.g); !u.Theirs || !u.MovedIn || u.Mark != "" || u.Part || u.Files != 3 || u.Held != 64<<10+1+5+6 {
			t.Errorf("%s, with a config that is too large: %+v", c.where, u)
		}
		mine := filepath.Join(c.top, "mine")
		put(t, filepath.Join(mine, "in it"), "a secret")
		if c.g.URL == c.top {
			if out, err := exec.Command("icacls", mine, "/deny", "*S-1-1-0:(RD)").CombinedOutput(); err != nil {
				t.Fatalf("%v: %s", err, out)
			}
			t.Cleanup(func() { _ = exec.Command("icacls", mine, "/reset").Run() })
		}
		u := looked(t, c.g)
		if !u.Theirs || !u.Part || u.Files != 3 || u.Empty() {
			t.Errorf("%s, with a folder that is closed: %+v", c.where, u)
		}
		got, err := takeBack(t.Context(), c.g, Taking{})
		if err == nil || got.Files != 5 || !got.Touched || !said(t, c.top).TakenBack {
			t.Errorf("%s, taken back with a folder that is closed: %+v, %v", c.where, got, err)
		}
		for _, name := range []string{"config", "keys/one", "data/ab/pack"} {
			if _, err := os.Stat(filepath.Join(c.top, name)); err == nil {
				t.Errorf("%s: %s is still there", c.where, name)
			}
		}
		if u := looked(t, c.g); !u.Theirs || u.Files != 0 || u.Empty() {
			t.Errorf("%s, and then it is %+v", c.where, u)
		}
		if err := errors.Join(exec.Command("icacls", mine, "/reset").Run(), os.RemoveAll(mine)); err != nil {
			t.Fatal(err)
		}
	}

	// Nobody waits for all of it where that takes too long, and what decides is found out first.
	g, top := Given{URL: r.URL, Login: d, Terms: terms}, filepath.Join(root, "spareshelf")
	noted(t, top, terms)
	for i := range 200 {
		put(t, filepath.Join(top, "a"+fmt.Sprint(i), "x"), "x")
	}
	put(t, filepath.Join(top, "config"), "theirs")
	put(t, filepath.Join(root, "beside", "x"), "12345")
	whole := looked(t, g)
	if whole.Part || whole.Files != 201 || whole.Beside != 5 || whole.AtLeast {
		t.Errorf("all of it: %+v", whole)
	}
	slow.Store(true)
	lookFor = 500 * time.Millisecond
	if u := looked(t, g); !u.Theirs || !u.Part || !u.MovedIn || u.Mark != whole.Mark || u.Files >= 200 {
		t.Errorf("a part of it: %+v", u)
	}
	if err := os.Remove(filepath.Join(top, TermsFile)); err != nil {
		t.Fatal(err)
	}
	g.Mark, g.Cleared = "", true
	if u := looked(t, g); u.Theirs {
		t.Errorf("a part of what may be anybody's passes for theirs: %+v", u)
	}
	slow.Store(false)
}

func TestALoginThatIsGone(t *testing.T) {
	newProfile(t)
	port := storagetest.SSHServer(t, map[string]storagetest.Login{"ann": {Password: "new", Root: t.TempDir(), Start: "/"}})
	bucket := storagetest.Serve(t, "s3", "--auth-key", "KEYID,SECRETKEY", t.TempDir())
	for _, d := range []Draft{
		{Kind: KindSFTP, Host: "127.0.0.1", Port: port, User: "ann", Secret: "old", Passed: true},
		{Kind: KindSFTP, Host: "127.0.0.1", Port: port, User: "deleted", Secret: "new", Passed: true},
		{Kind: KindS3, Endpoint: "http://127.0.0.1:" + bucket, Bucket: "theirs", KeyID: "KEYID", Secret: "OLD", Passed: true},
		{Kind: KindS3, Endpoint: "http://127.0.0.1:" + bucket, Bucket: "theirs", KeyID: "DELETED", Secret: "SECRETKEY", Passed: true},
	} {
		r, err := d.Repo()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := (Given{URL: r.URL, Login: d}).Look(t.Context()); field(err) != "secret" {
			t.Errorf("%s as %s: %v", r.URL, d.KeyID+d.User, err)
		}
		if _, err := (Given{URL: r.URL + "x", Login: d}).Look(t.Context()); err == nil || !strings.Contains(err.Error(), "another place") {
			t.Errorf("a login to somewhere else: %v", err)
		}
	}
}

// Storage that keeps older versions has all of it still.
func TestTakingBackFromABucketWithVersions(t *testing.T) {
	newProfile(t)
	root := t.TempDir()
	put(t, filepath.Join(root, "theirs", "spareshelf", "data", "x"), "a pack")
	to, err := url.Parse("http://127.0.0.1:" + storagetest.Serve(t, "s3", "--auth-key", "KEYID,SECRETKEY", root))
	if err != nil {
		t.Fatal(err)
	}
	pass := &httputil.ReverseProxy{Rewrite: func(r *httputil.ProxyRequest) {
		r.SetURL(to)
		r.Out.Host = r.In.Host // which is signed
	}}
	versions := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Has("versions") {
			fmt.Fprintf(w, "<ListVersionsResult>%s</ListVersionsResult>", versions)
			return
		}
		pass.ServeHTTP(w, r)
	}))
	defer srv.Close()
	d := Draft{Kind: KindS3, Endpoint: srv.URL, Bucket: "theirs", KeyID: "KEYID", Secret: "SECRETKEY", Passed: true}
	terms, err := NewTerms("Cat", MinSpace)
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Give(t.Context(), terms); err != nil {
		t.Fatal(err)
	}
	r, err := d.Repo()
	if err != nil {
		t.Fatal(err)
	}
	g := Given{URL: r.URL, Login: d, Terms: terms}
	const note = "<Version><Key>spareshelf/" + TermsFile + "</Key></Version>"
	for says, older := range map[string]bool{note: false, note + "<Version><Key>spareshelf/data/x</Key></Version>": true} {
		versions = says
		if got, err := takeBack(t.Context(), g, Taking{}); err != nil || got.Older != older {
			t.Errorf("%+v, %v, want older versions: %v", got, err, older)
		}
	}
}

func TestTheLoginOfASpace(t *testing.T) {
	for _, d := range []Draft{
		{Kind: KindHetzner, User: "u123456-sub7", Secret: "x"},
		{Kind: KindHetzner, User: "u123456-sub7", Secret: "x", Folder: "their/s p ä ce"},
		{Kind: KindSFTP, Host: "nas.example", User: "an n", Secret: "x", Folder: "/srv/spareshelf/ann"},
		{Kind: KindSFTP, Host: "::1", Port: "2222", User: "ann", Secret: "x"},
		{Kind: KindSFTP, Host: "u1.your-storagebox.de", Port: "23", User: "u1", Secret: "x"},
		{Kind: KindS3, Endpoint: "s3.example.com", Bucket: "theirs", KeyID: "K", Secret: "x", Folder: "a/b"},
		{Kind: KindS3, Endpoint: "http://127.0.0.1:9000", Bucket: "theirs", KeyID: "K", Secret: "x"},
	} {
		r, err := d.Repo()
		if err != nil {
			t.Fatal(err)
		}
		got, err := LoginFor(r.URL)
		if err != nil || got.Kind != d.Kind || got.User != d.User || got.Secret != "" {
			t.Errorf("%s: %+v, %v", r.URL, got, err)
		}
		got.Secret, got.KeyID = d.Secret, d.KeyID
		if again, err := got.Repo(); err != nil || again.URL != r.URL {
			t.Errorf("%s comes back as %s, %v", r.URL, again.URL, err)
		}
	}
	for _, at := range []string{`\\nas\ann`, `C:\x`, "s3:https://", "rclone:x", "sftp://", ""} {
		if d, err := LoginFor(at); err == nil {
			t.Errorf("%q has the login %+v", at, d)
		}
	}
}
