package storage

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/catualus/spareshelf/internal/archive"
	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/remote"
	"github.com/catualus/spareshelf/internal/restic"
	"github.com/catualus/spareshelf/internal/secrets"
	"github.com/catualus/spareshelf/internal/storage/storagetest"
)

// A space that was copied to a drive of this PC is nobody else's any more, whatever the note says
// that came along. And where the making of one's own was cut off at its config, it is made anew
// next to nothing of the first try.
func TestStorageOnADriveOfOnesOwn(t *testing.T) {
	bin := resticHere(t)
	newProfile(t)
	defer func(is func(string) bool) { OwnDrive = is }(OwnDrive)
	OwnDrive = func(string) bool { return true }

	top := t.TempDir()
	d := Draft{Kind: KindFolder, Path: top}
	terms := Terms{Version: termsVersion, ID: "x", Owner: "Ann", LimitBytes: MinSpace, Stopped: true}
	if err := d.Give(t.Context(), terms); err != nil {
		t.Fatal(err)
	}
	if l, err := d.Look(t.Context(), bin); err != nil || l.Terms != nil {
		t.Errorf("looking there: %+v, %v", l.Terms, err)
	}
	first, second := NewPassword(), NewPassword()
	r, err := d.Make(t.Context(), bin, first, nil)
	if err != nil || r.LentBy != "" || r.LentID != "" || r.LimitBytes != 0 || r.Stopped {
		t.Fatalf("made there, it is %+v, %v", r, err)
	}
	if r, _, err := d.Join(t.Context(), bin, first); err != nil || r.LentBy != "" || r.Stopped {
		t.Errorf("added there, it is %+v, %v", r, err)
	}

	if err := os.Remove(filepath.Join(top, "config")); err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(top, "config"), "")
	if in, err := d.Inside(t.Context(), bin, first); in != nil || err != nil {
		t.Errorf("cut off at its config, there is %+v in it, %v", in, err)
	}
	if _, err := d.Make(t.Context(), bin, second, nil); err != nil {
		t.Fatalf("made anew: %v", err)
	}
	if keys, err := os.ReadDir(filepath.Join(top, "keys")); err != nil || len(keys) != 1 {
		t.Errorf("there are %d keys to it, %v", len(keys), err)
	}
}

// useASpace goes through all that happens to a space: the owner tries the login
// and puts the terms there, somebody else moves in, fills it, is given more, and
// comes back on another PC. top is where the space is on this one.
func useASpace(t *testing.T, bin string, d Draft, top string) {
	t.Helper()
	ctx := t.Context()
	got, err := d.Try(ctx, MinSpace, nil)
	if err != nil || !got.Passed() {
		t.Fatalf("the login is no good: %v\n%s", err, told(got))
	}
	terms, err := NewTerms("Ann", MinSpace)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 { // the owner makes another invitation
		if err := d.Give(ctx, terms); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := d.Try(ctx, MinSpace, nil); err != nil || !got.Passed() {
		t.Errorf("with the terms in it: %v\n%s", err, told(got))
	}

	if l, err := d.Look(ctx, bin); err != nil || l.Found != restic.FoundNothing || l.Terms == nil || *l.Terms != terms {
		t.Fatalf("before moving in: %q on %+v, %v", l.Found, l.Terms, err)
	}
	// Its owner has the locked backups, and all the time there is to guess.
	if _, err := d.Make(ctx, bin, "correct horse battery staple", nil); field(err) != "password" || !strings.Contains(err.Error(), "belongs to Ann") {
		t.Errorf("with a password of one's own: %v", err)
	}
	// A try that was cut off got as far as the key.
	put(t, filepath.Join(top, "keys", strings.Repeat("ab", 32)), "from a try before")
	password := NewPassword()
	// As someone does who types the login in and leaves the invitation closed. The
	// limit is on the storage, and holds for them as well.
	r, err := d.Make(ctx, bin, password, nil)
	if err != nil {
		t.Fatal(err)
	}
	if r.LentBy != "Ann" || r.LimitBytes != MinSpace || r.ID == "" {
		t.Errorf("the settings get %+v", r)
	}
	// The same again, with an invitation from before the owner changed the size.
	if again, err := d.Make(ctx, bin, password, &Terms{Owner: "An", LimitBytes: gib * 5}); err != nil ||
		again.LentBy != "Ann" || again.LimitBytes != MinSpace {
		t.Errorf("with an old invitation: %+v, %v", again, err)
	}
	if l, err := d.Look(ctx, bin); err != nil || l.Found != restic.FoundLocked {
		t.Errorf("after: %q, %v", l.Found, err)
	}
	if _, err := d.Make(ctx, bin, "another password", &terms); err != ErrTaken {
		t.Errorf("moved in a second time: %v", err)
	}
	keys, err := os.ReadDir(filepath.Join(top, "keys"))
	if err != nil || len(keys) != 1 {
		t.Fatalf("keys: %v, %v", keys, err)
	}
	key, err := os.ReadFile(filepath.Join(top, "keys", keys[0].Name()))
	if err != nil {
		t.Fatal(err)
	}
	storagetest.NamesNobody(t, key)

	store, err := secrets.DefaultStore()
	if err != nil {
		t.Fatal(err)
	}
	r.Name, r.Secret = "lent", "repo-lent"
	for name, secret := range map[string]string{r.Secret: password, r.AccountSecret(): d.Account(r).Secret} {
		if err := store.Set(name, secret); err != nil {
			t.Fatal(err)
		}
	}
	// So that filling it takes seconds, the owner makes it small.
	size := func(limit int64) {
		t.Helper()
		data, err := json.Marshal(Terms{Version: termsVersion, Owner: "Ann", LimitBytes: limit})
		if err != nil {
			t.Fatal(err)
		}
		put(t, filepath.Join(top, TermsFile), string(data))
	}
	repo := mustOpen(t, bin, r)
	src := filepath.Join(t.TempDir(), "kept")
	add := func(name string, n int) {
		t.Helper()
		data := make([]byte, n)
		rand.Read(data)
		put(t, filepath.Join(src, name), string(data))
	}
	add("a", 6<<20)
	backup := func() error {
		_, err := repo.Backup(ctx, []string{src}, restic.BackupOptions{}, func(restic.Event) {})
		return err
	}
	if err := backup(); err != nil {
		t.Fatalf("back up: %v", err)
	}
	add("b", 6<<20)
	size(MinSpace - 1) // smaller than any, so what the settings say goes
	if err := backup(); err != nil {
		t.Errorf("with terms that make no sense: %v", err)
	}
	held, said, err := Held(ctx, r, repo)
	if err != nil || held < 12<<20 || held > 14<<20 || said.LimitBytes != MinSpace {
		t.Errorf("%d held, on %+v, %v", held, said, err)
	}

	// The next PC, with nothing but the recovery sheet.
	next, _, err := d.Join(ctx, bin, password)
	if err != nil || next.LentBy != "" {
		t.Errorf("without terms that make sense it is lent by %q, %v", next.LentBy, err)
	}
	size(2 * MinSpace)
	next, _, err = d.Join(ctx, bin, password)
	if err != nil || next.LentBy != "Ann" || next.LimitBytes != 2*MinSpace || next.ID != r.ID {
		t.Errorf("on the next PC: %+v, %v", next, err)
	}
	if held, said, err := Held(ctx, r, repo); err != nil || held < 12<<20 || said.LimitBytes != 2*MinSpace {
		t.Errorf("after the owner gave more: %d held, on %+v, %v", held, said, err)
	}
}

func TestASpaceOnAServer(t *testing.T) {
	bin := resticHere(t)
	newProfile(t)
	root := t.TempDir()
	port := storagetest.SSHServer(t, map[string]storagetest.Login{"ann": {Password: "pass word", Root: root, Start: "/"}})
	d := Draft{Kind: KindSFTP, Host: "127.0.0.1", Port: port, User: "ann", Secret: "pass word"}
	useASpace(t, bin, d, filepath.Join(root, "spareshelf"))
}

func TestASpaceInABucket(t *testing.T) {
	bin := resticHere(t)
	newProfile(t)
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "theirs"), 0o755); err != nil {
		t.Fatal(err)
	}
	port := storagetest.Serve(t, "s3", "--auth-key", "KEYID,SECRETKEY", root)
	d := Draft{Kind: KindS3, Endpoint: "http://127.0.0.1:" + port, Bucket: "theirs", KeyID: "KEYID", Secret: "SECRETKEY"}
	useASpace(t, bin, d, filepath.Join(root, "theirs", "spareshelf"))
}

// Moving in can end anywhere, and somebody else can be doing the same. Nothing that
// is there is lost over it, and the next try goes on.
func TestMovingInAgain(t *testing.T) {
	bin := resticHere(t)
	newProfile(t)
	root := t.TempDir()
	port := storagetest.SSHServer(t, map[string]storagetest.Login{"ann": {Password: "x", Root: root, Start: "/"}})
	d := Draft{Kind: KindSFTP, Host: "127.0.0.1", Port: port, User: "ann", Secret: "x", Passed: true}
	terms, err := NewTerms("Ann", MinSpace)
	if err != nil {
		t.Fatal(err)
	}
	password := NewPassword()
	r, err := d.Make(t.Context(), bin, password, &terms)
	if err != nil {
		t.Fatal(err)
	}
	top := filepath.Join(root, "spareshelf")
	config, keys := filepath.Join(top, "config"), filepath.Join(top, "keys")
	keyThere := func() string {
		t.Helper()
		in, err := os.ReadDir(keys)
		if err != nil || len(in) != 1 {
			t.Fatalf("keys: %v, %v", in, err)
		}
		return in[0].Name()
	}
	key := keyThere()

	// Another PC looked when there was nothing yet, and is a moment later.
	if err := begin(t.Context(), d.open(bin, r, NewPassword()), true); err != ErrTaken {
		t.Errorf("over what somebody has just made: %v", err)
	}
	if keyThere() != key {
		t.Error("the key of what was there is gone")
	}

	whole, err := os.ReadFile(config)
	if err != nil {
		t.Fatal(err)
	}
	snapshot := put(t, filepath.Join(top, "snapshots", strings.Repeat("ab", 32)), "a backup")
	put(t, config, "") // damaged, and there are backups
	if _, err := d.Make(t.Context(), bin, password, &terms); err == nil {
		t.Error("it was made anew over backups")
	}
	if err := os.Remove(config); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Make(t.Context(), bin, password, &terms); err != errNoConfigLent {
		t.Errorf("over backups whose config is gone: %v", err)
	}
	if keyThere() != key {
		t.Error("the key of those backups is gone")
	}
	put(t, config, string(whole))
	if err := os.Remove(snapshot); err != nil {
		t.Fatal(err)
	}
	if again, err := d.Make(t.Context(), bin, password, &terms); err != nil || again.ID != r.ID {
		t.Errorf("with everything there: %+v, %v", again, err)
	}

	put(t, config, "") // the line dropped before anything was in it
	if l, err := d.Look(t.Context(), bin); err != nil || l.Found != restic.FoundNothing || l.Unused {
		t.Errorf("what is there after a try that was cut off: %+v, %v", l, err)
	}
	if b, err := os.ReadFile(config); err != nil || len(b) != 0 {
		t.Errorf("looking has changed it: %q, %v", b, err)
	}
	if again, err := d.Make(t.Context(), bin, password, &terms); err != nil || again.ID == r.ID || again.ID == "" {
		t.Errorf("after a try that was cut off: %+v, %v", again, err)
	}
	if keyThere() == key {
		t.Error("the key of the try before is still there")
	}
}

// Whether storage is somebody else's is asked once, when it is added. That there was
// no answer is not a no: nobody would ever ask again.
func TestWhoseStorageItIs(t *testing.T) {
	bin := resticHere(t)
	newProfile(t)
	root := t.TempDir()
	terms, err := NewTerms("Ann", MinSpace)
	if err != nil {
		t.Fatal(err)
	}
	said, err := json.Marshal(terms)
	if err != nil {
		t.Fatal(err)
	}
	for _, bucket := range []string{"slow", "dead"} {
		put(t, filepath.Join(root, bucket, "spareshelf", TermsFile), string(said))
	}
	port := storagetest.Serve(t, "s3", "--auth-key", "KEYID,SECRETKEY", root)
	var fails atomic.Int32 // so many more times
	endpoint := storagetest.InFront(t, port, func(_ *http.Request, bucket, name string) int {
		if name == "spareshelf/"+TermsFile && (bucket == "dead" || fails.Add(-1) >= 0) {
			return http.StatusServiceUnavailable
		}
		return 0
	})
	d := Draft{Kind: KindS3, Endpoint: endpoint, Bucket: "slow", KeyID: "KEYID", Secret: "SECRETKEY"}
	password := NewPassword()
	fails.Store(1)
	if r, err := d.Make(t.Context(), bin, password, nil); err != nil || r.LentBy != "Ann" || r.LimitBytes != MinSpace {
		t.Errorf("asked a second time: %+v, %v", r, err)
	}
	fails.Store(2)
	if _, _, err := d.Join(t.Context(), bin, password); err == nil || !strings.Contains(err.Error(), "Try again") {
		t.Errorf("opened without an answer: %v", err)
	}
	if r, _, err := d.Join(t.Context(), bin, password); err != nil || r.LentBy != "Ann" {
		t.Errorf("a while later: %+v, %v", r, err)
	}
	d.Bucket = "dead"
	if l, err := d.Look(t.Context(), bin); err != nil || l.Terms != nil {
		t.Errorf("only looked at: %+v, %v", l, err)
	}
	if _, err := d.Make(t.Context(), bin, password, &terms); err == nil || !strings.Contains(err.Error(), "Nothing was added") {
		t.Errorf("made without an answer: %v", err)
	}
	if left := everything(t, filepath.Join(root, "dead", "spareshelf")); len(left) != 2 { // the folder and what its owner says
		t.Errorf("something was made there: %q", left)
	}

	for says, silence := range map[string]bool{
		"Connection closed by 127.0.0.1 port 22":                true,
		"kex_exchange_identification: read: Connection reset":   true,
		"Connection to 127.0.0.1 closed by remote host.":        true,
		"Timeout, server 127.0.0.1 not responding.":             true,
		"the server ended the connection":                       true,
		"ssh: exit status 255":                                  true,
		"ann@127.0.0.1: Permission denied (password).":          false,
		"what answers there is not SFTP as Spareshelf knows it": false,
	} {
		if silent(config.Repo{URL: "sftp://ann@127.0.0.1:22/x"}, errors.New(says)) != silence {
			t.Errorf("%q counts as no answer: %v", says, !silence)
		}
	}
	for _, c := range []struct {
		err     error
		silence bool
	}{
		{&remote.S3Error{Status: 503}, true}, {&remote.S3Error{Status: 429}, true}, {errors.New("EOF"), true},
		{&remote.S3Error{Status: 403}, false}, {&remote.S3Error{Status: 400, Code: "NotImplemented"}, false},
	} {
		if silent(config.Repo{URL: "s3:http://127.0.0.1/b/x"}, c.err) != c.silence {
			t.Errorf("%v counts as no answer: %v", c.err, !c.silence)
		}
	}
}

// Somebody may have told ssh to take their keys and their network along to every
// server there is. No backup needs that, and one of somebody else's gets nothing
// of what is set up here at all.
func TestWhatAServerGetsOfThisPC(t *testing.T) {
	bin, err := exec.LookPath("ssh")
	if err != nil {
		t.Skip("no ssh here")
	}
	mine := put(t, filepath.Join(t.TempDir(), "config"), "Host *\n  ForwardAgent yes\n  ForwardX11 yes\n  PermitLocalCommand yes\n"+
		"  RemoteForward 9999 127.0.0.1:445\n  SendEnv SECRET\n")
	d := Draft{Kind: KindSFTP, Host: "127.0.0.1", User: "ann", Secret: "x"}
	settled := func(d Draft, before ...string) string {
		t.Helper()
		r, err := d.Repo()
		if err != nil {
			t.Fatal(err)
		}
		at, err := sshTo(d.open("", r, NobodysPassword))
		if err != nil {
			t.Fatal(err)
		}
		// Which connects to nothing, and says what ssh would do.
		out, err := exec.CommandContext(t.Context(), bin, append(append([]string{"-G"}, before...), at.Args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return strings.ToLower(strings.ReplaceAll(string(out), "\r", ""))
	}
	own := settled(d, "-F", mine)
	for _, want := range []string{"forwardagent no\n", "forwardx11 no\n", "clearallforwardings yes\n", "permitlocalcommand no\n", "sendenv secret\n"} {
		if !strings.Contains(own, want) {
			t.Errorf("no %q for a server of one's own", want)
		}
	}
	d.Passed = true
	// The last file that is named is the one that counts.
	for _, not := range []string{"sendenv", "remoteforward", "forwardagent yes"} {
		if strings.Contains(settled(d, "-F", mine), not) {
			t.Errorf("a server of somebody else's gets %q", not)
		}
	}
}

// What there is room for is asked for by restic.Repo; that a backup which does not
// fit is refused there is tested there. Here it is that the question gets asked.
func TestAFullSpace(t *testing.T) {
	bin := resticHere(t)
	newProfile(t)
	root := t.TempDir()
	port := storagetest.SSHServer(t, map[string]storagetest.Login{"ann": {Password: "x", Root: root, Start: "/"}})
	d := Draft{Kind: KindSFTP, Host: "127.0.0.1", Port: port, User: "ann", Secret: "x"}
	terms, err := NewTerms("Ann", MinSpace)
	if err != nil {
		t.Fatal(err)
	}
	password := NewPassword()
	r, err := d.Make(t.Context(), bin, password, &terms) // with nothing written there, the invitation counts
	if err != nil {
		t.Fatal(err)
	}
	if r.LentBy != "Ann" || r.LimitBytes != MinSpace {
		t.Errorf("the settings get %+v", r)
	}
	store, err := secrets.DefaultStore()
	if err != nil {
		t.Fatal(err)
	}
	r.Name, r.Secret = "lent", "repo-lent"
	for name, secret := range map[string]string{r.Secret: password, r.AccountSecret(): "x"} {
		if err := store.Set(name, secret); err != nil {
			t.Fatal(err)
		}
	}
	// Left there by a backup that was cut off, and in no list of restic's.
	left := filepath.Join(root, "spareshelf", "data", "ab", strings.Repeat("ab", 32))
	if err := os.MkdirAll(filepath.Dir(left), 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(left)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(f.Truncate(MinSpace-1<<20), f.Close()); err != nil {
		t.Fatal(err)
	}
	src := put(t, filepath.Join(t.TempDir(), "kept", "a"), strings.Repeat("something", 1<<17))
	_, err = mustOpen(t, bin, r).Backup(t.Context(), []string{src}, restic.BackupOptions{}, func(restic.Event) {})
	var no *restic.NoRoomError
	if !errors.As(err, &no) || no.Limit != MinSpace {
		t.Errorf("into a full space: %v", err)
	}
}

// The owner takes a space back while the PC that uses it is off, and then gives the same
// place away again, to the same person or to somebody else. The note about these backups is
// gone by then, and another one is there.
func TestAPlaceThatWasGivenAwayAgain(t *testing.T) {
	bin := resticHere(t)
	newProfile(t)
	ctx := t.Context()
	top := filepath.Join(t.TempDir(), "space")
	d := Draft{Kind: KindFolder, Path: top}
	give := func(owner string) Terms {
		t.Helper()
		terms, err := NewTerms(owner, MinSpace)
		if err == nil {
			err = d.Give(ctx, terms)
		}
		if err != nil {
			t.Fatal(err)
		}
		return terms
	}
	empty := func() {
		t.Helper()
		if err := os.RemoveAll(top); err != nil {
			t.Fatal(err)
		}
	}
	first := give("Cat")
	password := NewPassword()
	r, err := d.Make(ctx, bin, password, nil)
	if err != nil {
		t.Fatal(err)
	}
	if r.LentID != first.ID {
		t.Errorf("the settings get %+v", r)
	}
	inUse(t, bin, r, password, "x")
	r.Name, r.Secret = "new", "repo-new"
	src := put(t, filepath.Join(t.TempDir(), "kept", "a"), "something")
	// says is what comes of a backup into it, in the words that this PC gets to read.
	says := func(r config.Repo) (why error, lost bool) {
		repo := mustOpen(t, bin, r)
		_, err := repo.Backup(ctx, []string{src}, restic.BackupOptions{}, func(restic.Event) {})
		return WhyGone(ctx, r, repo, err), Lost(ctx, r, repo)
	}
	if why, lost := says(r); why != nil || lost {
		t.Fatalf("while it is in use: %v, lost: %v", why, lost)
	}
	old := filepath.Join(t.TempDir(), "old")
	if err := os.CopyFS(old, os.DirFS(top)); err != nil {
		t.Fatal(err)
	}

	gone := func(what string) {
		t.Helper()
		why, lost := says(r)
		if closed, ok := errors.AsType[*ClosedError](why); !ok || !closed.TakenBack || closed.Owner != "Cat" || !lost {
			t.Errorf("%s: %v, lost: %v", what, why, lost)
		}
	}
	empty()
	second := give("Dan")
	gone("given away again")
	before := r
	before.LentID = "" // added by a Spareshelf that did not write that down
	if why, lost := says(before); why == nil || errors.As(why, new(*ClosedError)) || lost {
		t.Errorf("without knowing whose it was: %v, lost: %v", why, lost)
	}
	if _, err := d.Make(ctx, bin, NewPassword(), nil); err != nil {
		t.Fatal(err)
	}
	gone("somebody else has moved in")
	second.TakenBack = true
	noted(t, top, second)
	gone("and that one is taken back as well")

	// With their own backups in it, it is their space, whatever it goes by.
	empty()
	if err := os.CopyFS(top, os.DirFS(old)); err != nil {
		t.Fatal(err)
	}
	second.TakenBack = false
	noted(t, top, second)
	if why, lost := says(r); why != nil || lost {
		t.Errorf("with their own backups in it: %v, lost: %v", why, lost)
	}

	// Taking it back can be cut off with the keys gone and the rest still there.
	first.TakenBack = true
	noted(t, top, first)
	if why, lost := says(r); !errors.As(why, new(*ClosedError)) || lost {
		t.Errorf("before anything is deleted: %v, lost: %v", why, lost)
	}
	if err := os.RemoveAll(filepath.Join(top, "keys")); err != nil {
		t.Fatal(err)
	}
	gone("without a key")
}

// The owner can also end it by taking the key away. Then the note reads as if nobody had
// written one, which is no reason to delete the only other copy.
func TestAKeyThatIsGoneAtTheLastMoment(t *testing.T) {
	bin := resticHere(t)
	newProfile(t)
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "theirs"), 0o755); err != nil {
		t.Fatal(err)
	}
	port := storagetest.Serve(t, "s3", "--auth-key", "KEYID,SECRETKEY", root)
	var gone atomic.Bool
	endpoint := storagetest.InFront(t, port, func(*http.Request, string, string) int {
		if gone.Load() {
			return http.StatusForbidden
		}
		return 0
	})
	d := Draft{Kind: KindS3, Endpoint: endpoint, Bucket: "theirs", KeyID: "KEYID", Secret: "SECRETKEY"}
	terms, err := NewTerms("Cat", MinSpace)
	if err == nil {
		err = d.Give(t.Context(), terms)
	}
	if err != nil {
		t.Fatal(err)
	}
	password := NewPassword()
	r, err := d.Make(t.Context(), bin, password, nil)
	if err != nil {
		t.Fatal(err)
	}
	repo := inUse(t, bin, r, password, "SECRETKEY")
	film := put(t, filepath.Join(t.TempDir(), "Films", "one.mkv"), "the only film")

	checked, ask := false, repo.Lent
	repo.Lent = func(ctx context.Context) (restic.Word, error) {
		gone.Store(checked)
		said, err := ask(ctx)
		if said.Closed != nil || err != nil {
			t.Errorf("without the key, the note says %+v, %v", said, err)
		}
		return said, err
	}
	_, err = archive.Run(t.Context(), []archive.Storage{{Repo: repo}}, []string{filepath.Dir(film)}, archive.Options{}, func(e restic.Event) {
		if _, ok := e.(restic.Confirming); ok {
			checked = true
		}
	})
	if said, ok := errors.AsType[*restic.SaidError](err); !ok || said.Says != "nothing was deleted here" {
		t.Errorf("archiving said: %v", err)
	}
	if _, err := os.Stat(film); err != nil || !gone.Load() {
		t.Errorf("the film is out of reach there, and gone here: %v", err)
	}
}

func TestNamesThatAreShown(t *testing.T) {
	for name, fine := range map[string]bool{
		"Ann": true, "Jürgen Müller": true, "Анна": true, "李小龍": true, "Ann & Bob's": true,
		"": false, "Ann\nEverything is fine": false, "Ann\u202eevil": false, strings.Repeat("a", 61): false, "a\xffb": false,
	} {
		if ShownName(name) != fine {
			t.Errorf("%q: %v", name, !fine)
		}
	}
}
