package main

import (
	"crypto/rand"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/health"
	"github.com/catualus/spareshelf/internal/history"
	"github.com/catualus/spareshelf/internal/invite"
	"github.com/catualus/spareshelf/internal/report"
	"github.com/catualus/spareshelf/internal/restic"
	"github.com/catualus/spareshelf/internal/secrets"
	"github.com/catualus/spareshelf/internal/storage"
	"github.com/catualus/spareshelf/internal/storage/storagetest"
)

// emptyDesk has a test begin, and leave, with nothing in the middle of being given
// or accepted.
func emptyDesk(t *testing.T) {
	t.Helper()
	clear := func() {
		desk.Lock()
		defer desk.Unlock()
		desk.passed, desk.letter, desk.opened = nil, nil, nil
	}
	clear()
	t.Cleanup(clear)
}

// putNoise is putFile with something that no backup makes any smaller.
func putNoise(t *testing.T, dir, rel string, size int) string {
	t.Helper()
	p := putFile(t, dir, rel, 0)
	data := make([]byte, size)
	rand.Read(data)
	if err := os.WriteFile(p, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// stored is one of this PC's passwords.
func stored(t *testing.T, name string) string {
	t.Helper()
	store, err := secrets.DefaultStore()
	if err != nil {
		t.Fatal(err)
	}
	secret, err := store.Get(name)
	if err != nil {
		t.Fatal(err)
	}
	return secret
}

// pending is every password that is kept of storage that is not in the settings yet.
func pending(t *testing.T) (names []string) {
	t.Helper()
	store, err := secrets.DefaultStore()
	if err != nil {
		t.Fatal(err)
	}
	in, err := os.ReadDir(store.Dir)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	for _, e := range in {
		if strings.HasPrefix(e.Name(), "begun-") {
			names = append(names, e.Name())
		}
	}
	return names
}

// From giving away a part of a storage to the backups of whoever got it, and to
// their next PC. Every PC here has a profile of its own.
func TestASpaceForSomebodyElse(t *testing.T) {
	emptyDesk(t)
	top := t.TempDir()
	if err := os.Mkdir(filepath.Join(top, "theirs"), 0o755); err != nil {
		t.Fatal(err)
	}
	newProfile(t) // before the PC, so that the server is there until that has stopped reading it
	port := storagetest.Serve(t, "s3", "--auth-key", "THEIRS,their-secret", top)

	// ---- whoever has the storage
	a, _ := freshPC(t)
	given(t, a, "Drive", filepath.Join(t.TempDir(), "own"))
	if s := a.SpaceFor(t.Context(), "Drive"); s.Error != "" || s.Kind != storage.KindFolder || s.From != "" || len(s.Given) != 0 {
		t.Errorf("before: %+v", s)
	}
	if s := a.SpaceFor(t.Context(), "Nothing"); !strings.Contains(s.Error, "no storage called “Nothing”") {
		t.Errorf("of storage that is not there: %+v", s)
	}
	g := Gift{Storage: "Drive", Login: storage.Draft{Kind: storage.KindS3, Endpoint: "http://127.0.0.1:" + port,
		Bucket: "theirs", KeyID: "THEIRS"}}
	if got := a.TrySpace(t.Context(), g); got.Error != "" || got.Passed || wrongIn(got.Wrong) != "limit owner secret to" {
		t.Errorf("with nothing filled in: %+v", got)
	}
	g.To, g.From, g.LimitBytes, g.Login.Secret = "  Ann\t B. ", " Cat ", storage.MinSpace, "their-secret"
	if got := a.GiveSpace(g); !strings.Contains(got.Error, "has not been tested yet") || got.Code != "" {
		t.Errorf("without a test: %+v", got)
	}
	if got := a.SaveInvitation(); got.Path != "" || !strings.Contains(got.Error, "no invitation to save") {
		t.Errorf("saving none: %+v", got)
	}
	trial := a.TrySpace(t.Context(), g)
	if trial.Error != "" || !trial.Passed || !strings.Contains(trial.Where, "theirs") || trial.Findings == nil {
		t.Fatalf("the test: %+v", trial)
	}
	for what, change := range map[string]func(*Gift){
		"another size": func(g *Gift) { g.LimitBytes *= 2 }, "another folder": func(g *Gift) { g.Login.Folder = "else" },
	} {
		other := g
		change(&other)
		if got := a.GiveSpace(other); !strings.Contains(got.Error, "Test it first") || got.Code != "" {
			t.Errorf("%s than was tested: %+v", what, got)
		}
	}
	misspelt := g
	misspelt.To = "\n"
	if got := a.GiveSpace(misspelt); wrongIn(got.Wrong) != "to" || got.Code != "" {
		t.Errorf("for nobody: %+v", got)
	}
	misspelt.To = "An B." // which is no other login than was tested
	if got := a.GiveSpace(misspelt); got.Error != "" || got.Code == "" {
		t.Errorf("for a name with a slip in it: %+v", got)
	}
	// For all that anybody here knows, that is somebody else, who has the login too now.
	if got := a.GiveSpace(g); wrongIn(got.Wrong) != "keyId" || got.Code != "" ||
		!strings.Contains(inWrong(got.Wrong), "type An B. as the name, or take An B.'s space off the list under “Spaces you gave” first.") {
		t.Errorf("for the right name after that: %+v", got)
	}
	if msg := a.ForgetSpace(a.Spaces().Spaces[0].ID); msg != "" {
		t.Fatal(msg)
	}
	gave := a.GiveSpace(g)
	if left := time.Until(gave.Until); gave.Error != "" || gave.Code == "" || gave.Tell != "" || left < invite.Lasts-time.Hour || left > invite.Lasts {
		t.Fatalf("giving it: %+v", gave)
	}
	spaces := settings(t, a).Spaces
	if len(spaces) != 1 || spaces[0].To != "Ann B." || spaces[0].From != "Cat" || spaces[0].Repo != "Drive" ||
		spaces[0].LimitBytes != storage.MinSpace || !strings.Contains(spaces[0].URL, "theirs") {
		t.Errorf("written down: %+v", spaces)
	}
	file, _ := config.Path()
	if b, err := os.ReadFile(file); err != nil || strings.Contains(string(b), "their-secret") {
		t.Errorf("their password is in the settings file, or that cannot be read: %v", err)
	}
	if s := a.SpaceFor(t.Context(), "Drive"); s.From != "Cat" || len(s.Given) != 1 {
		t.Errorf("the next time: %+v", s)
	}
	if v := a.Settings().Storage; len(v) != 1 || len(v[0].Given) != 1 || v[0].Given[0].To != "Ann B." {
		t.Errorf("Settings: %+v", v)
	}
	if u := a.StorageUse("Drive"); !strings.Contains(u.Text, "Ann B. keeps the space you gave them") {
		t.Errorf("removing the storage: %+v", u)
	}
	// A second invitation is for the same space, and not one more.
	if a.TrySpace(t.Context(), g); a.GiveSpace(g).Error != "" || len(settings(t, a).Spaces) != 1 {
		t.Errorf("a second time: %+v", settings(t, a).Spaces)
	}
	gave = a.GiveSpace(g)
	if desk.letter == nil || desk.letter.name != "Spareshelf invitation for Ann B..fsinvite" {
		t.Fatalf("the invitation: %+v", desk.letter)
	}
	letter := filepath.Join(t.TempDir(), desk.letter.name)
	if err := os.WriteFile(letter, desk.letter.data, 0o600); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(desk.letter.data), "their-secret") || strings.Contains(string(desk.letter.data), "THEIRS") {
		t.Error("the login can be read in the invitation")
	}
	if got := a.RemoveStorage("Drive"); got != "" || len(settings(t, a).Spaces) != 0 {
		t.Errorf("without the storage: %q, %+v", got, settings(t, a).Spaces)
	}

	// ---- whoever gets a part of it
	emptyDesk(t)
	b, home := freshPC(t, "Photos")
	photos := configIDFor(t, b, "Photos")
	other := putFile(t, t.TempDir(), "letter.txt", 100)
	for _, c := range []struct{ path, code, field string }{
		{"", gave.Code, "file"}, {letter, " ", "code"}, {letter + "x", gave.Code, "file"}, {other, gave.Code, "file"},
		{letter, "aaaa-bbbb-cccc-dddd", "code"},
	} {
		if in := b.OpenInvitation(c.path, c.code); in.Error != "" || in.ID != "" || wrongIn(in.Wrong) != c.field {
			t.Errorf("%s with the code %q: %+v", c.path, c.code, in)
		}
	}
	in := b.OpenInvitation(`"`+letter+`"`, strings.ToUpper(gave.Code)) // as Windows copies a path, and as somebody may type it
	where := []storage.Part{{Label: "Address", Value: "http://127.0.0.1:" + port}, {Label: "Bucket", Value: "theirs"}, {Label: "Folder", Value: "spareshelf"}}
	if in.Error != "" || len(in.Wrong) != 0 || in.From != "Cat" || in.To != "Ann B." || in.LimitBytes != storage.MinSpace ||
		in.Kind != storage.KindS3 || !slices.Equal(in.Parts, where) || in.Name != "Your space from Cat" || !in.Until.Equal(gave.Until.Truncate(time.Second)) {
		t.Fatalf("opening it: %+v", in)
	}
	if got := b.AcceptInvitation("another", in.Name, "", ""); !strings.Contains(got.Error, "Open the invitation again") {
		t.Errorf("one that was not opened: %+v", got)
	}
	if got := b.AcceptInvitation(in.ID, " ", "", ""); wrongIn(got.Wrong) != "name" {
		t.Errorf("without a name: %+v", got)
	}
	// The power went as soon as the repository was there. Its password is kept, so
	// that it is not one that nobody can open.
	login := desk.opened.Login
	r, err := login.Repo()
	if err != nil {
		t.Fatal(err)
	}
	password, err := passwordFor(r)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := login.Make(t.Context(), settings(t, b).ResticBinary, password, nil); err != nil {
		t.Fatal(err)
	}
	if got := b.AcceptInvitation(in.ID, in.Name, "", ""); got.Error != "" || len(got.Wrong) != 0 || got.Found || got.Name != "Your space from Cat" {
		t.Fatalf("accepting it: %+v", got)
	}
	if n := pending(t); len(n) != 0 {
		t.Errorf("left among the passwords: %q", n)
	}
	r, _ = settings(t, b).Repo("Your space from Cat")
	if r.LentBy != "Cat" || r.LimitBytes != storage.MinSpace || !r.NeedsSheet() || stored(t, r.Secret) != password {
		t.Errorf("in the settings: %+v", r)
	}
	if s := b.SpaceFor(t.Context(), r.Name); !strings.Contains(s.Error, "belongs to Cat. Only they can") {
		t.Errorf("giving away what is somebody else's: %+v", s)
	}
	if again := b.OpenInvitation(letter, gave.Code); again.Error != "" || again.Has != r.Name {
		t.Errorf("opening it again: %+v", again)
	} else if got := b.AcceptInvitation(again.ID, "Once more", "", ""); !strings.Contains(got.Error, "set up here already, as “Your space from Cat”") {
		t.Errorf("accepting it again: %+v", got)
	}
	if msg := b.StartBackup(photos); !strings.Contains(msg, "recovery sheet") {
		t.Errorf("before the sheet is kept: %q", msg)
	}
	sheet := b.StorageSheet(r.Name).Text
	if !strings.Contains(sheet, "Belongs to:       Cat, who gave you 1.0 GiB of it") || !strings.Contains(sheet, password) {
		t.Errorf("the sheet:\n%s", sheet)
	}
	if msg := b.StorageSheetKept(r.Name); msg != "" {
		t.Fatal(msg)
	}
	backUp(t, b, "Photos")
	if got := storedFiles(t, opened(t, b, r.Name), photos, filepath.Join(home, "Photos")); !slices.Equal(got, []string{"Photos.txt"}) {
		t.Errorf("the backup holds %v", got)
	}

	// ---- its owner has changed the login, and sends them another invitation
	store, err := secrets.DefaultStore()
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Set(r.AccountSecret(), "the one before"); err != nil {
		t.Fatal(err)
	}
	soon, wrong := time.Now().Add(time.Hour), login
	wrong.Secret = "not-it"
	desk.opened = &openedFile{id: "wrong", Invitation: invite.Invitation{From: "Cat", Until: soon, Login: wrong}}
	if got := b.RenewLogin("wrong"); !strings.HasPrefix(got, "Not stored. ") || stored(t, r.AccountSecret()) != "the one before" {
		t.Errorf("with a login that does not get in: %q", got)
	}
	again := b.OpenInvitation(letter, gave.Code)
	if got := b.RenewLogin(again.ID); again.Has != r.Name || got != "" || stored(t, r.AccountSecret()) != "their-secret" {
		t.Errorf("with the new one: %q, for %+v", got, again)
	}
	if now, _ := settings(t, b).Repo(r.Name); now.SheetAmiss != config.SheetOld {
		t.Errorf("the sheet still has the login from before, and nobody says so: %+v", now)
	}
	if got := b.RenewLogin(again.ID); !strings.Contains(got, "Open the invitation again") {
		t.Errorf("a second time: %q", got)
	}

	// ---- their next PC
	emptyDesk(t)
	c, _ := freshPC(t)
	if in = c.OpenInvitation(letter, gave.Code); in.ID == "" {
		t.Fatalf("on the next PC: %+v", in)
	}
	if got := c.AcceptInvitation(in.ID, in.Name, "", ""); !got.Found || got.Error != "" || len(settings(t, c).Repos) != 0 || len(pending(t)) != 0 {
		t.Fatalf("with backups there: %+v, waiting %q", got, pending(t))
	}
	if got := c.AcceptInvitation(in.ID, in.Name, "not the one", ""); wrongIn(got.Wrong) != "password" {
		t.Errorf("with another password: %+v", got)
	}
	if got := c.AcceptInvitation(in.ID, in.Name, " "+password+"\r\n", ""); got.Error != "" || got.Name != "" || got.Ask == nil ||
		len(got.Ask.PCs) != 1 || !slices.Equal(got.Ask.PCs[0].Folders, []string{"Photos"}) || len(settings(t, c).Repos) != 0 {
		t.Fatalf("with the password from the sheet it asks %+v", got.Ask)
	}
	if got := c.AcceptInvitation(in.ID, in.Name, password, noneOfThem); got.Error != "" || got.Name == "" {
		t.Fatalf("with the password from the sheet, and the answer: %+v", got)
	}
	r, _ = settings(t, c).Repo("Your space from Cat")
	if r.LentBy != "Cat" || r.LimitBytes != storage.MinSpace || r.SheetDue || r.PC == "" || settings(t, c).Mine(r.Name, config.ThisPC()) {
		t.Errorf("in its settings: %+v", r)
	}
	if snaps, err := opened(t, c, r.Name).Snapshots(t.Context()); err != nil || len(snaps) != 1 {
		t.Errorf("%d backups there, %v", len(snaps), err)
	}

	// ---- taken back, and given to them again with another login, before that PC was on again
	listed(t)
	there := filepath.Join(top, "theirs", "spareshelf")
	emptied(t, there)
	saidThere(t, there, storage.Terms{ID: "second"})
	if store, err = secrets.DefaultStore(); err != nil {
		t.Fatal(err)
	}
	if err := store.Set(r.AccountSecret(), "the one before"); err != nil {
		t.Fatal(err)
	}
	if in = c.OpenInvitation(letter, gave.Code); in.Has != r.Name {
		t.Fatalf("the PC does not know of it yet: %+v", in)
	}
	if got := c.RenewLogin(in.ID); got != "Cat has taken back “Your space from Cat”. If they gave you that space again, remove “Your space from Cat” in Settings first." {
		t.Errorf("with a login to a space that was given anew: %q", got)
	}
	if now, _ := settings(t, c).Repo(r.Name); now.TakenBack == nil || stored(t, r.AccountSecret()) != "their-secret" {
		t.Errorf("its settings after that: %+v", now)
	}

	// One that was opened in time and left lying is still over when it is over.
	desk.opened = &openedFile{id: "late", Invitation: invite.Invitation{From: "Cat", Until: time.Now().Add(-time.Minute), Login: login}}
	if got := c.AcceptInvitation("late", "Late", "", ""); !strings.Contains(got.Error, "ran out") {
		t.Errorf("a day late: %+v", got)
	}
}

// A login that was given away without a word about the folder leads to another one by now. It has to
// be the same space when it is given away again, and not a new one that the old one is in the way of.
func TestASpaceThatFileSyncGaveAway(t *testing.T) {
	emptyDesk(t)
	top := t.TempDir()
	if err := os.Mkdir(filepath.Join(top, "theirs"), 0o755); err != nil {
		t.Fatal(err)
	}
	newProfile(t)
	port := storagetest.Serve(t, "s3", "--auth-key", "THEIRS,their-secret", top)
	a, _ := freshPC(t)
	given(t, a, "Drive", filepath.Join(t.TempDir(), "own"))
	g := Gift{Storage: "Drive", To: "Ann", From: "Cat", LimitBytes: storage.MinSpace, Login: storage.Draft{Kind: storage.KindS3,
		Endpoint: "http://127.0.0.1:" + port, Bucket: "theirs", KeyID: "THEIRS", Secret: "their-secret"}}
	for _, folder := range []string{"filesync", ""} {
		g.Login.Folder = folder
		if got := a.TrySpace(t.Context(), g); !got.Passed || !strings.HasPrefix(got.Where, "theirs/filesync at ") {
			t.Fatalf("trying it with the folder %q: %+v", folder, got)
		}
		if got := a.GiveSpace(g); got.Error != "" || got.Code == "" {
			t.Fatalf("giving it with the folder %q: %+v", folder, got)
		}
		if s := settings(t, a).Spaces; len(s) != 1 || !strings.HasSuffix(s[0].URL, "/theirs/filesync") {
			t.Errorf("with the folder %q the spaces are %+v", folder, s)
		}
	}
}

// What a folder on a NAS comes to: nothing that Spareshelf could seal, and a note to
// send instead.
func TestASpaceOnANAS(t *testing.T) {
	emptyDesk(t)
	a, _ := freshPC(t)
	given(t, a, "NAS", filepath.Join(t.TempDir(), "own"))
	folder := t.TempDir()
	g := Gift{Storage: "NAS", To: "Ann", From: "Cat", LimitBytes: 100 << 30, Login: storage.Draft{Kind: storage.KindFolder, Path: folder}}
	if got := a.TrySpace(t.Context(), g); wrongIn(got.Wrong) != "path" {
		t.Errorf("a folder on a drive: %+v", got)
	}
	desk.passed = &g // as if that were a shared folder, which no PC has for certain
	got := a.GiveSpace(g)
	if got.Error != "" || got.Code != "" || !got.Until.IsZero() || desk.letter != nil {
		t.Fatalf("%+v", got)
	}
	for _, want := range []string{"Hi Ann,", "100 GiB", folder, "Remember my credentials", "recovery sheet", "only copy", "\nCat\n"} {
		if !strings.Contains(got.Tell, want) {
			t.Errorf("no word of %q in:\n%s", want, got.Tell)
		}
	}
	if s := settings(t, a).Spaces; len(s) != 1 || !s[0].Until.IsZero() {
		t.Errorf("written down: %+v", s)
	}

	// And whoever types that folder in is told whose it is, and is held to it.
	b, _ := freshPC(t)
	check := b.CheckStorage(t.Context(), g.Login)
	if check.Error != "" || check.Found || len(check.Cautions) < 3 || !strings.Contains(check.Cautions[0], "belongs to Cat. You may use 100 GiB") ||
		!strings.Contains(check.Cautions[1], "only copy") || !strings.Contains(check.Cautions[2], "Keep the password") {
		t.Errorf("before adding it: %+v", check)
	}
	if got := b.AddStorage(g.Login, "Cat's", storagePassword, true, ""); wrongIn(got.Wrong) != "password" || !strings.Contains(got.Wrong["password"], "belongs to Cat") {
		t.Errorf("with a password of one's own: %+v", got)
	}
	if r := givenWith(t, b, "Cat's", folder, b.SuggestPassword()); r.LentBy != "Cat" || r.LimitBytes != 100<<30 || !r.NeedsSheet() {
		t.Errorf("in their settings: %+v", r)
	}
	if v := b.Settings().Storage; len(v) != 1 || v[0].LentBy != "Cat" || v[0].LimitBytes != 100<<30 {
		t.Errorf("Settings: %+v", v)
	}

	// Backups that are there already can be theirs, or a trap.
	next, _ := freshPC(t)
	check = next.CheckStorage(t.Context(), g.Login)
	if !check.Found || len(check.Cautions) < 3 || !strings.Contains(check.Cautions[2], "can read what you add") {
		t.Errorf("where there are backups: %+v", check)
	}
}

// What goes to a friend names the folder as any PC finds it. A drive letter is one
// that only this PC has.
func TestWhatAFriendIsTold(t *testing.T) {
	g := Gift{To: "Ann", From: "Cat", LimitBytes: 100 << 30, Login: storage.Draft{Kind: storage.KindFolder, Path: `Z:\`}}
	for at, want := range map[string]string{
		`\\nas\ann\` + storage.OwnFolder: `type \\nas\ann.`,
		`\\nas\shared\ann`:               `type \\nas\shared\ann.`,
	} {
		says := tellAbout(g, config.Repo{URL: at, Backend: "local"})
		if !strings.Contains(says, want) || strings.Contains(says, "Z:") || strings.Contains(says, storage.OwnFolder) {
			t.Errorf("for %s:\n%s", at, says)
		}
	}
}

// Whoever owns the storage can put backups of their own in the place of somebody's,
// and tell them the password. What they back up after that could be read.
func TestThePasswordOfOtherBackups(t *testing.T) {
	a, _ := freshPC(t)
	r := given(t, a, "Theirs", filepath.Join(t.TempDir(), "space"))
	if msg := a.SetRepoPassword("Theirs", storagePassword); msg != "" {
		t.Errorf("the right one: %q", msg)
	}
	if err := os.RemoveAll(r.Folder()); err != nil {
		t.Fatal(err)
	}
	other := &restic.Repo{Binary: settings(t, a).ResticBinary, URL: r.Folder(), Backend: "local",
		CacheDir: t.TempDir(), Password: restic.StaticPassword("known to its owner")}
	if err := other.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
	if msg := a.SetRepoPassword("Theirs", "known to its owner"); !strings.Contains(msg, "opens other backups") || stored(t, r.Secret) != storagePassword {
		t.Errorf("that of other backups: %q", msg)
	}
}

// Backing up to somebody else's storage: nothing before the recovery sheet is
// kept, then as much as there is room for, and never more.
func TestLivingInSomebodyElsesStorage(t *testing.T) {
	onAnotherDrive(t)
	a, home := freshPC(t, "Photos", "Films")
	top := t.TempDir()
	terms := filepath.Join(top, storage.TermsFile)
	if b, err := json.Marshal(storage.Terms{Version: 1, Owner: "Cat", LimitBytes: storage.MinSpace}); err != nil {
		t.Fatal(err)
	} else if err := os.WriteFile(terms, b, 0o600); err != nil {
		t.Fatal(err)
	}
	r := givenWith(t, a, "Theirs", top, a.SuggestPassword())
	photos, films := configIDFor(t, a, "Photos"), configIDFor(t, a, "Films")

	source := func(id string) (s SourceView) {
		for _, s := range a.Sources().Sources {
			if s.ID == id {
				return s
			}
		}
		t.Fatalf("no folder %s", id)
		return s
	}
	const unsaved = "the recovery sheet for “Theirs” has not been saved yet"
	for what, says := range map[string]string{
		"backing up": a.StartBackup(photos), "archiving": a.StartArchiveSource(photos, nil),
		"backing up what is due": a.RunDueNow(), "the button for archiving": source(photos).Blocker,
	} {
		if !strings.Contains(says, unsaved) {
			t.Errorf("%s: %q", what, says)
		}
	}
	if well, says := trayVerdict(settings(t, a), health.Success, nil); well || !strings.Contains(says, unsaved) {
		t.Errorf("the tray: %v, %q", well, says)
	}
	theirs := []GoesTo{{Repo: "Theirs", LentBy: "Cat"}}
	if p := a.PreviewArchive(photos); !slices.Equal(p.To, theirs) {
		t.Errorf("before archiving: %+v", p)
	}
	for _, c := range a.Sources().Categories {
		if !slices.Equal(c.To, theirs) {
			t.Errorf("adding a folder to %s: %+v", c.Name, c)
		}
	}
	if s := a.Setup(); s == nil || len(s.SheetsDue) != 1 || len(s.Repos) != 1 || s.Repos[0].LentBy != "Cat" {
		t.Errorf("the checklist: %+v", s)
	}
	log, err := history.Default()
	if err != nil {
		t.Fatal(err)
	}
	if runs, err := log.Recent(10); err != nil || len(runs) != 0 {
		t.Errorf("something ran: %+v, %v", runs, err)
	}

	if msg := a.StorageSheetKept("Theirs"); msg != "" {
		t.Fatal(msg)
	}
	backUp(t, a, "Photos")
	if well, says := trayVerdict(settings(t, a), health.Success, nil); !well {
		t.Errorf("the tray, with the sheet kept: %q", says)
	}

	// No space can be made this small, so what says how large it is has gone too,
	// and what was said when it was added counts.
	if err := os.Remove(terms); err != nil {
		t.Fatal(err)
	}
	const limit = 2 << 20
	if err := a.updateCfg(func(c *config.Config) error { c.Repos[0].LimitBytes = limit; return nil }); err != nil {
		t.Fatal(err)
	}
	film := putNoise(t, filepath.Join(home, "Films"), "one.mkv", 5<<20)
	if msg := a.StartBackup(films); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	run := lastRun(t)
	if run.Outcome != history.OutcomeFailed || !run.NoRoom || run.SourceID != films || !strings.Contains(run.ErrorMessage, "2.0 MiB") {
		t.Errorf("more than fits: %+v", run)
	}
	if s := runner.snapshot(); !s.Failed || !strings.HasPrefix(s.Message, "Films does not fit. ") {
		t.Errorf("and the screen: %+v", s)
	}
	if msg := a.StartArchiveSource(films, nil); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	if run = lastRun(t); run.Action != history.ActionOffload || run.Outcome != history.OutcomeFailed || !run.NoRoom {
		t.Errorf("archiving more than fits: %+v", run)
	}
	if s := runner.snapshot(); !s.Failed || !strings.HasPrefix(s.Message, "Films does not fit. ") {
		t.Errorf("and the screen: %+v", s)
	}
	for _, s := range a.Sources().Sources {
		if s.LentBy != "Cat" {
			t.Errorf("%s goes to storage of %q", s.Name, s.LentBy)
		}
	}
	if info, err := os.Stat(film); err != nil || info.Size() != 5<<20 {
		t.Fatalf("the film was not stored, and it is gone: %v", err)
	}
	if s, _ := settings(t, a).Source(films); s.Archived {
		t.Error("it counts as archived")
	}
	if full, err := log.LastFull(); err != nil || full["Theirs"].IsZero() {
		t.Errorf("when it was full: %v, %v", full, err)
	}

	var lies int64
	if err := filepath.WalkDir(r.Folder(), func(_ string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			info, _ := d.Info()
			lies += info.Size()
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	d := report.Build(t.Context(), settings(t, a), report.Options{})
	if u := d.Repos[0]; !u.Reachable || u.LentBy != "Cat" || u.LimitBytes != limit || u.Bytes != lies || lies == 0 || lies > limit {
		t.Errorf("Home: %+v, and %d bytes lie there", u, lies)
	}
}
