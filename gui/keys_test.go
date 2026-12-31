package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/history"
	"github.com/catualus/spareshelf/internal/restic"
	"github.com/catualus/spareshelf/internal/secrets"
	"github.com/catualus/spareshelf/internal/vault"
)

// The case this exists for: a source covering a folder of keys backed up
// the recovery key before the vault said it was USB-only.
func TestALeakIsWhatASourceBackedUpBeforeTheKeyWentUSBOnly(t *testing.T) {
	dir := t.TempDir()
	keys := filepath.Join(dir, "SigningKeys")
	for _, f := range []string{"ops.key", "recovery.key"} {
		if err := os.MkdirAll(keys, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(keys, f), []byte("DUMMY"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	marked := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	cfg := &config.Config{
		Sources: []config.Source{{ID: "src-keys", Name: "SigningKeys", Kind: config.KindFolder,
			Paths: []string{keys}, Repo: "personal", Enabled: true}},
		Keys: &config.KeyVault{Items: []config.KeyItem{
			{ID: "ops", Name: "ops key", Path: filepath.Join(keys, "ops.key")},
			{ID: "recovery", Name: "recovery key", Path: filepath.Join(keys, "recovery.key"),
				USBOnly: true, USBOnlySince: marked},
		}},
	}
	backup := func(at time.Time, snap string) history.Run {
		return history.Run{Started: at, Action: history.ActionBackup, SourceID: "src-keys",
			Outcome: history.OutcomeSuccess, SnapshotID: snap}
	}

	// Newest first, as the history returns them.
	runs := []history.Run{
		backup(marked.Add(time.Hour), "after"), // made with the guard: no key in it
		{Started: marked.Add(-30 * time.Minute), Action: history.ActionBackup, SourceID: "src-keys",
			Outcome: history.OutcomeSuccess, SnapshotID: "b", Unchanged: true}, // same snapshot again
		backup(marked.Add(-time.Hour), "b"),
		backup(marked.Add(-3*time.Hour), "a"),
	}
	leaks := leaksIn(cfg, runs, nil)
	if len(leaks) != 1 {
		t.Fatalf("leaks = %+v, want one", leaks)
	}
	l := leaks[0]
	if l.ItemID != "recovery" || l.Backups != 2 || !l.OnlyKeys {
		t.Errorf("leak = %+v, want the recovery key in 2 backups of a source holding only keys", l)
	}

	// Something was taken out of one of them since, and it is still one and the same.
	cut := &filesGroup{Key: sourceKey("personal", "src-keys"), Kind: "source", Repo: "personal",
		Snaps: []groupSnap{{ID: "cut", Original: "b", Time: marked.Add(-time.Hour), Paths: []string{keys}}}}
	if leaks := leaksIn(cfg, runs, []*filesGroup{cut}); len(leaks) != 1 || leaks[0].Backups != 2 {
		t.Errorf("with one of them under another name: %+v", leaks)
	}

	// Once those backups are deleted, it is no longer online.
	deleted := append([]history.Run{{Started: marked.Add(2 * time.Hour), Action: history.ActionDelete,
		SourceID: "src-keys", Outcome: history.OutcomeSuccess}}, runs...)
	if leaks := leaksIn(cfg, deleted, nil); len(leaks) != 0 {
		t.Errorf("after deleting the backups: %+v", leaks)
	}

	// The backups it had in other storage are still there.
	elsewhere := append([]history.Run{{Started: marked.Add(2 * time.Hour), Action: history.ActionDelete,
		SourceID: "src-keys", Repo: "nas", Outcome: history.OutcomeSuccess}}, runs...)
	if leaks := leaksIn(cfg, elsewhere, nil); len(leaks) != 1 || leaks[0].Backups != 2 {
		t.Errorf("after deleting the backups in other storage: %+v", leaks)
	}

	// Somebody else's storage goes with everything in it, once they take it back.
	for repo, want := range map[string]int{"nas": 0, "personal": 1} {
		all := []history.Run{{Started: marked.Add(2 * time.Hour), Action: history.ActionDelete,
			SourceID: history.RepoID("nas"), Repo: "nas", Outcome: history.OutcomeSuccess, Emptied: true}}
		for _, r := range runs {
			r.Repo = repo
			all = append(all, r)
		}
		if leaks := leaksIn(cfg, all, nil); len(leaks) != want {
			t.Errorf("with its backups in %q, once all of “nas” is deleted: %+v", repo, leaks)
		}
	}

	// A failed delete deletes nothing.
	failed := append([]history.Run{{Started: marked.Add(2 * time.Hour), Action: history.ActionDelete,
		SourceID: "src-keys", Outcome: history.OutcomeFailed}}, runs...)
	if leaks := leaksIn(cfg, failed, nil); len(leaks) != 1 {
		t.Errorf("after a failed delete: %+v", leaks)
	}

	// A source that also holds other files is not offered for removal.
	if err := os.WriteFile(filepath.Join(keys, "notes.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if leaks := leaksIn(cfg, runs, nil); len(leaks) != 1 || leaks[0].OnlyKeys {
		t.Errorf("a source with more than keys in it: %+v", leaks)
	}
}

// Each storage that holds a key has to be rid of it by itself, so each is told of by its own
// name. It was put down to wherever the folder goes now: with its older backups still in the
// storage it went to before, the button that deletes them asked the wrong one.
func TestAKeyIsLookedForInEachStorage(t *testing.T) {
	keys := filepath.Join(t.TempDir(), "SigningKeys")
	if err := os.MkdirAll(keys, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(keys, "recovery.key"), []byte("DUMMY"), 0o600); err != nil {
		t.Fatal(err)
	}
	marked := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	cfg := &config.Config{
		Repos: []config.Repo{{Name: "Box"}, {Name: "USB"}, {Name: "NAS"}},
		Sources: []config.Source{{ID: "src-keys", Name: "SigningKeys", Kind: config.KindFolder,
			Paths: []string{keys}, Repo: "Box", Also: []string{"USB"}, Enabled: true}},
		Keys: &config.KeyVault{Items: []config.KeyItem{
			{ID: "recovery", Name: "recovery key", Path: filepath.Join(keys, "recovery.key"), USBOnly: true, USBOnlySince: marked},
		}},
	}
	run := func(hours int, repo, snap string, action history.Action, outcome history.Outcome, files int64) history.Run {
		return history.Run{Started: marked.Add(time.Duration(-hours) * time.Hour), Action: action, SourceID: "src-keys",
			Repo: repo, Outcome: outcome, SnapshotID: snap, Files: files}
	}
	runs := []history.Run{
		run(1, "Box", "a", history.ActionBackup, history.OutcomeSuccess, 1),
		// An archive that came to nothing, because the other storage did not take it, or
		// because a file here could not be deleted. It had stored everything by then.
		run(2, "USB", "b", history.ActionOffload, history.OutcomeCancelled, 1),
		run(3, "USB", "c", history.ActionOffload, history.OutcomeFailed, 1),
		run(4, "Box", "d", history.ActionBackup, history.OutcomeSuccess, 1),
		// A backup with nothing in it counts as failed, and one that broke off made none.
		run(5, "NAS", "e", history.ActionBackup, history.OutcomeFailed, 0),
		run(6, "NAS", "", history.ActionBackup, history.OutcomeFailed, 1),
		run(7, "Old", "f", history.ActionBackup, history.OutcomeSuccess, 1),
	}
	found := func(runs []history.Run) (in []string) {
		for _, l := range leaksIn(cfg, runs, nil) {
			said := fmt.Sprintf("%d in %s", l.Backups, l.Repo)
			if l.Forgotten {
				said += ", which is not set up"
			}
			in = append(in, said)
		}
		return in
	}
	if got, want := found(runs), []string{"2 in Box", "2 in USB", "1 in Old, which is not set up"}; !slices.Equal(got, want) {
		t.Errorf("found %q, want %q", got, want)
	}
	if last := leaksIn(cfg, runs, nil)[1].Last; !last.Equal(runs[1].Started) {
		t.Errorf("the last one in USB is from %v", last)
	}
	gone := history.Run{Started: marked.Add(time.Hour), Action: history.ActionDelete, SourceID: "src-keys", Repo: "Box", Outcome: history.OutcomeSuccess}
	if got, want := found(append([]history.Run{gone}, runs...)), []string{"2 in USB", "1 in Old, which is not set up"}; !slices.Equal(got, want) {
		t.Errorf("deleted from Box, found %q, want %q", got, want)
	}
}

// "Stop backing up the source" took the warning with it, and the button that deletes the
// backups that hold the key. The page then said that every key is safe.
func TestAKeyIsFoundInTheBackupsOfAFolderThatIsNotOnTheList(t *testing.T) {
	keys := filepath.Join(t.TempDir(), "SigningKeys")
	recovery := putFile(t, keys, "recovery.key", 5)
	marked := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	cfg := &config.Config{
		Repos: []config.Repo{{Name: "Box"}, {Name: "USB"}},
		Sources: []config.Source{{ID: "src-work", Name: "Work", Kind: config.KindFolder,
			Paths: []string{filepath.Join(filepath.Dir(keys), "Work")}, Repo: "Box", Enabled: true}},
		Keys: &config.KeyVault{Items: []config.KeyItem{
			{ID: "recovery", Name: "recovery key", Path: recovery, USBOnly: true, USBOnlySince: marked},
		}},
	}
	at := func(hours int) time.Time { return marked.Add(time.Duration(hours) * time.Hour) }
	of := func(repo, id, pc, folder string, hours ...int) *filesGroup {
		g := &filesGroup{Key: sourceKey(repo, id), Kind: "source", Repo: repo, Name: "SigningKeys", PC: pc, Read: at(24)}
		if pc != "" {
			g.Key += "@" + pc
		}
		for _, h := range hours {
			g.Snaps = append(g.Snaps, groupSnap{ID: fmt.Sprintf("%s %d", repo, h), Time: at(h), Paths: []string{folder}})
		}
		return g
	}
	box := of("Box", "src-keys", "", keys, 2, -1, -4) // the first one without the key
	run := func(hours int, repo, id, snap string, action history.Action, outcome history.Outcome) history.Run {
		return history.Run{Started: at(hours), Action: action, SourceID: id, Repo: repo, Outcome: outcome, SnapshotID: snap}
	}
	empty := of("Box", "src-keys", "", keys, -1)
	empty.Snaps[0].Empty = true
	untagged := of("Box", "src-keys", "", keys, -1)
	untagged.Kind = "other"
	// What was archived later begins with a backup that is all of those in one, and is none itself.
	rest := of("Box", "src-keys", "", keys, -1, -1)
	rest.Key, rest.Kind, rest.Snaps[0].Parts = restKey("Box", "src-keys"), "rest", []string{rest.Snaps[1].ID}

	for _, x := range []struct {
		name   string
		listed []*filesGroup
		runs   []history.Run
		want   []string
	}{
		{"in one storage", []*filesGroup{box}, nil, []string{"2 in Box"}},
		{"in two", []*filesGroup{box, of("USB", "src-keys", "", filepath.Dir(keys), -9)}, nil, []string{"2 in Box", "1 in USB"}},
		{"in one that is not set up", []*filesGroup{of("Old", "src-keys", "", keys, -9)}, nil, []string{"1 in Old, which is not set up"}},
		{"written in another way", []*filesGroup{of("Box", "src-keys", "", strings.ToUpper(keys), -1)}, nil, []string{"1 in Box"}},
		{"archived later", []*filesGroup{rest}, nil, []string{"1 in Box"}},
		{"and before that", []*filesGroup{rest, box}, nil, []string{"3 in Box"}},
		{"with nothing in it", []*filesGroup{empty}, nil, nil},
		{"of another folder", []*filesGroup{of("Box", "src-keys", "", keys+" of old", -1)}, nil, nil},
		{"of another PC", []*filesGroup{of("Box", "src-keys", "OTHER", keys, -1)}, nil, nil},
		{"made by hand", []*filesGroup{untagged}, nil, nil},
		// It had the key's folder in it once, as well as its own.
		{"of a folder on the list, which is another by now", []*filesGroup{of("Box", "src-work", "", keys, -1)}, nil, []string{"1 in Box"}},

		// The list is read again some seconds after a job.
		{"deleted since it was listed", []*filesGroup{box}, []history.Run{run(25, "Box", "src-keys", "", history.ActionDelete, history.OutcomeSuccess)}, nil},
		{"not deleted after all", []*filesGroup{box}, []history.Run{run(25, "Box", "src-keys", "", history.ActionDelete, history.OutcomeFailed)}, []string{"2 in Box"}},
		{"deleted from the other", []*filesGroup{box}, []history.Run{run(25, "USB", "src-keys", "", history.ActionDelete, history.OutcomeSuccess)}, []string{"2 in Box"}},
		{"another one deleted", []*filesGroup{box}, []history.Run{run(25, "Box", "src-work", "", history.ActionDelete, history.OutcomeSuccess)}, []string{"2 in Box"}},
		{"deleted before, and backed up again", []*filesGroup{box}, []history.Run{run(-7, "Box", "src-keys", "", history.ActionDelete, history.OutcomeSuccess)}, []string{"2 in Box"}},
		{"all of that storage deleted", []*filesGroup{box}, []history.Run{run(25, "Box", history.RepoID("Box"), "", history.ActionDelete, history.OutcomeSuccess)}, nil},
	} {
		var got []string
		for _, l := range leaksIn(cfg, x.runs, x.listed) {
			said := fmt.Sprintf("%d in %s", l.Backups, l.Repo)
			if l.Forgotten {
				said += ", which is not set up"
			}
			if got = append(got, said); l.SourceName != "SigningKeys" || !l.Gone || l.OnlyKeys || l.Plain || l.ItemID != "recovery" {
				t.Errorf("%s: %+v", x.name, l)
			}
		}
		if !slices.Equal(got, x.want) {
			t.Errorf("%s: found %q, want %q", x.name, got, x.want)
		}
	}
	if l := leaksIn(cfg, nil, []*filesGroup{box}); len(l) != 1 || !l[0].Last.Equal(at(-1)) || l[0].SourceID != "src-keys" {
		t.Errorf("the last one that has it: %+v", l)
	}
	if st := vault.Check(cfg.Keys, leaksIn(cfg, nil, []*filesGroup{box})); st.State != vault.StateBad ||
		!strings.Contains(strings.Join(st.Summary, " "), "recovery key is in a backup of") {
		t.Errorf("the page says %q: %q", st.State, st.Summary)
	}

	// For one that is on the list the history knows more, and what has been thinned out since
	// is there no more. The warning about it stayed for good, and its button deleted the
	// backups that were made since.
	cfg.Sources[0] = config.Source{ID: "src-keys", Name: "SigningKeys", Kind: config.KindFolder, Paths: []string{keys}, Repo: "Box", Enabled: true}
	made := func(hours int) history.Run {
		return run(hours, "Box", "src-keys", fmt.Sprintf("Box %d", hours), history.ActionBackup, history.OutcomeSuccess)
	}
	other := of("Box", "src-work", "", `C:\Work`, 1)
	early := *of("Box", "src-keys", "", keys, -4)
	early.Read = at(-2)
	for _, x := range []struct {
		name   string
		listed []*filesGroup
		want   int
	}{
		{"both are there", []*filesGroup{other, box}, 2},
		{"one has been thinned out", []*filesGroup{other, of("Box", "src-keys", "", keys, 2, -1)}, 1},
		{"both have", []*filesGroup{other, of("Box", "src-keys", "", keys, 2)}, 0},
		{"there is nothing of it any more", []*filesGroup{other}, 0},
		{"one was made after the list was read", []*filesGroup{other, &early}, 2},
		{"another storage was read", []*filesGroup{of("USB", "src-keys", "", keys, 2)}, 2},
		{"nothing was read yet", nil, 2},
	} {
		got := 0
		for _, l := range leaksIn(cfg, []history.Run{made(2), made(-1), made(-4)}, x.listed) {
			if got += l.Backups; l.Gone {
				t.Errorf("%s: %+v", x.name, l)
			}
		}
		if got != x.want {
			t.Errorf("%s: %d backups have the key, want %d", x.name, got, x.want)
		}
	}

	// A PC that took another's place knows only the newest of what is stored, and one of them can
	// have been deleted by hand. Somebody took the key out of one.
	newest := made(2)
	newest.Found = at(24)
	some := run(3, "Box", "src-keys", "", history.ActionDelete, history.OutcomeSuccess)
	some.Left = at(2)
	cleared := of("Box", "src-keys", "", keys, 2, -1, -4)
	cleared.Snaps[1].Original = "Box -1"
	cleared.Snaps[1].ID = "without the key"
	newProfile(t)
	rewritten := of("Box", "src-keys", "", keys, 2, -1, -4)
	rewritten.Snaps[1].ID, rewritten.Snaps[1].Original = "with the key", "Box -1"
	if err := writeKeyless(keyless{strings.ToLower(recovery): {"without the key"}}); err != nil {
		t.Fatal(err)
	}
	later := of("Box", "src-keys", "", keys, -2)
	later.Key, later.Kind = "Box/rest:src-keys", "rest"
	if l := leaksIn(cfg, []history.Run{newest}, []*filesGroup{box, later}); len(l) != 1 || l[0].Backups != 3 {
		t.Errorf("with one of what was archived later: %+v", l)
	}
	for _, x := range []struct {
		name string
		runs []history.Run
		of   *filesGroup
		want int
	}{
		{"with the newest found in storage", []history.Run{newest}, box, 2},
		{"with some of them deleted", []history.Run{some, made(2), made(-1), made(-4)}, box, 2},
		{"with the key taken out of one", []history.Run{newest}, cleared, 1},
		{"with that one made here", []history.Run{made(2), made(-1), made(-4)}, cleared, 1},
		{"with something else taken out of one", []history.Run{newest}, rewritten, 2},
		{"with that one made here as well", []history.Run{made(2), made(-1), made(-4)}, rewritten, 2},
	} {
		if l := leaksIn(cfg, x.runs, []*filesGroup{other, x.of}); len(l) != 1 || l[0].Backups != x.want || l[0].Gone {
			t.Errorf("%s: %+v, want %d", x.name, l, x.want)
		}
	}

	// Of storage that has nothing in it any more the list says nothing. That something else
	// than this PC deleted them is on record.
	gone := run(25, "Box", "src-keys", "Box 2", history.ActionDelete, history.OutcomeSuccess)
	gone.Found = gone.Started
	for _, x := range []struct {
		name   string
		all    bool // of them were gone
		listed []*filesGroup
		want   int
	}{
		{"all of them are gone", true, nil, 0},
		{"all of them were, and are there again", true, []*filesGroup{box}, 2},
		{"only the newest is", false, nil, 2},
	} {
		if gone.Emptied, gone.Left = x.all, at(-1); x.all {
			gone.Left = time.Time{}
		}
		got := 0
		for _, l := range leaksIn(cfg, []history.Run{gone, made(2), made(-1), made(-4)}, x.listed) {
			got += l.Backups
		}
		if got != x.want {
			t.Errorf("%s: %d backups have the key, want %d", x.name, got, x.want)
		}
	}
}

// The whole of it: a folder with a key in it is taken off the list, and its backups can
// still be deleted from where the warning is.
func TestAKeyIsDeletedFromTheBackupsOfAFolderThatIsNotOnTheList(t *testing.T) {
	a, home := freshPC(t, "SigningKeys")
	given(t, a, "Here", filepath.Join(t.TempDir(), "here"))
	id := backUp(t, a, "SigningKeys")
	if err := a.updateCfg(func(c *config.Config) error {
		c.Keys = &config.KeyVault{Items: []config.KeyItem{{ID: "recovery", Name: "recovery key",
			Path: filepath.Join(home, "SigningKeys", "SigningKeys.txt"), USBOnly: true, USBOnlySince: time.Now().Add(time.Second)}}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	files.relist()
	if msg := a.RemoveSource(id); msg != "" {
		t.Fatal(msg)
	}
	leaks := a.Keys().Leaks
	if len(leaks) != 1 || !leaks[0].Gone || leaks[0].Backups != 1 || leaks[0].SourceName != "SigningKeys" || leaks[0].Repo != "Here" {
		t.Fatalf("with its folder off the list: %+v", leaks)
	}
	p := asksOf(t, a, leaks[0].SourceID, "Here")
	if p.Count != 1 || p.Name != "SigningKeys" || p.LastCopy || p.Again != "" {
		t.Errorf("the question is %+v", p)
	}
	deleted(t, a, leaks[0].SourceID, "Here")
	if v := a.Keys(); len(v.Leaks) != 0 {
		t.Errorf("with its backups deleted: %+v", v.Leaks)
	}
	if msg := a.PreviewRemoteDelete(t.Context(), "source", "src-never", "Here").Error; msg != "That folder is not on the list any more." {
		t.Errorf("a folder that nobody knows: %q", msg)
	}
}

func TestAKeyIsAddedOnceAndNeverInsideAnother(t *testing.T) {
	dir := t.TempDir()
	key := filepath.Join(dir, "ssh", "id_dummy")
	if err := os.MkdirAll(filepath.Dir(key), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(key, []byte("DUMMY"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{Keys: &config.KeyVault{Items: []config.KeyItem{
		{ID: "ssh", Name: "SSH keys", Path: filepath.Join(dir, "ssh")},
	}}}
	if err := addKey(cfg, key); err == nil {
		t.Error("a key inside a folder already in the vault was added again")
	}
	if err := addKey(cfg, filepath.Join(dir, "missing.key")); err == nil {
		t.Error("a key that does not exist was added")
	}
}

func TestANewVaultPasswordMustBeTypedTwiceAndLongEnough(t *testing.T) {
	if newVaultPassword("correct horse battery", "correct horse batery") == nil {
		t.Error("two different passwords were accepted")
	}
	if newVaultPassword("short", "short") == nil {
		t.Error("a short password was accepted")
	}
	if err := newVaultPassword("correct horse battery", "correct horse battery"); err != nil {
		t.Error(err)
	}
}

// What another PC has left locked on a stick is nobody's once the stick is in this one.
// The online copy can be in use anywhere.
func TestOnlyAStickIsForThisPCAlone(t *testing.T) {
	stick, online := vaultRepo(&config.Config{}, "x", "", false), vaultRepo(&config.Config{}, "x", "", true)
	if !stick.Alone || online.Alone {
		t.Errorf("the stick: %v, the online copy: %v", stick.Alone, online.Alone)
	}
}

// Taking a key off the PC reads the stick for up to ten minutes. Whatever is
// saved meanwhile — here, an archive marking its source archived — survives
// it: the removal used to save the configuration it loaded before the read,
// and the source lost its Archived flag and the snapshot that brings it back.
func TestRemovingAKeyFromThePCKeepsWhatWasSavedMeanwhile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	t.Setenv("APPDATA", filepath.Join(home, "AppData", "Roaming"))
	t.Setenv("LOCALAPPDATA", filepath.Join(home, "AppData", "Local"))
	if p, _ := config.Path(); !strings.HasPrefix(p, home) {
		t.Fatalf("the configuration is still %s; refusing to go on", p)
	}
	cfg := config.Default("restic")
	cfg.Sources = append(cfg.Sources, config.Source{ID: "games", Name: "Games", Kind: config.KindFolder,
		Paths: []string{filepath.Join(home, "Games")}, Enabled: true})
	cfg.Keys = &config.KeyVault{Items: []config.KeyItem{
		{ID: "recovery", Name: "recovery key", Path: filepath.Join(home, "recovery.key"), USBOnly: true},
	}}
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	stick := t.TempDir()
	if err := os.MkdirAll(vault.USBRepo(stick), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(vault.USBRepo(stick), "config"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	checkStick = func(string) error { return nil }
	removeFromPC = func(context.Context, *config.KeyVault, string, *restic.Repo) error {
		// An archive job finishing while the stick is read.
		return config.Update(func(c *config.Config) error {
			for i := range c.Sources {
				if c.Sources[i].ID == "games" {
					c.Sources[i].Archived, c.Sources[i].ArchiveSnapshot = true, "abcd1234"
				}
			}
			return nil
		})
	}
	defer func() { checkStick, removeFromPC = vault.CheckStick, vault.RemoveFromPC }()

	if msg := (&App{}).RemoveKeyFromPC("recovery", stick, "pw"); msg != "" {
		t.Fatal(msg)
	}
	after, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if s, _ := after.Source("games"); !s.Archived || s.ArchiveSnapshot != "abcd1234" {
		t.Errorf("the archive saved meanwhile was undone: %+v", s)
	}
	if it, _ := after.Keys.Item("recovery"); it.RemovedAt.IsZero() {
		t.Error("the removal was not recorded")
	}
}

// A key that is out of its place, and not deleted yet, is not lost: that is written down all the
// same. The next look at the Keys page deletes the rest.
func TestAKeyThatIsNotAllGoneYet(t *testing.T) {
	a, home := freshPC(t)
	key := filepath.Join(home, "recovery.key")
	at := key + ".removing-0123456789ab"
	putFile(t, home, filepath.Base(at), 10)
	if err := a.updateCfg(func(c *config.Config) error {
		c.Keys = &config.KeyVault{Items: []config.KeyItem{{ID: "recovery", Name: "recovery key", Path: key, USBOnly: true}}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	stick := t.TempDir()
	putFile(t, vault.USBRepo(stick), "config", 1)
	checkStick = func(string) error { return nil }
	var fails error
	removeFromPC = func(context.Context, *config.KeyVault, string, *restic.Repo) error { return fails }
	defer func() { checkStick, removeFromPC = vault.CheckStick, vault.RemoveFromPC }()
	removed := func() bool {
		it, _ := settings(t, a).Keys.Item("recovery")
		return !it.RemovedAt.IsZero()
	}

	fails = errors.New("recovery key was not removed, because the stick's copy does not match it")
	if msg := a.RemoveKeyFromPC("recovery", stick, "pw"); msg != fails.Error() || removed() {
		t.Errorf("it is where it was, and it says %q, and removed is %v", msg, removed())
	}
	fails = &vault.StillThereError{Name: "recovery key", At: at, Err: errors.New("in use.")}
	if msg := a.RemoveKeyFromPC("recovery", stick, "pw"); !strings.Contains(msg, "(in use)") || !strings.Contains(msg, at) || !removed() {
		t.Errorf("it is out of its place, and it says %q, and removed is %v", msg, removed())
	}
	a.Keys()
	if fileThere(at) {
		t.Error("the rest of it is still there after a look at the Keys page")
	}
}

// A vault folder on the system disk is not the offline copy that justifies
// deleting the PC's: the removal is refused before the stick is even read,
// and so is a password added to a USB-only key there.
func TestAKeyIsOnlyRemovedForACopyOffTheSystemDisk(t *testing.T) {
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	t.Setenv("APPDATA", filepath.Join(home, "AppData", "Roaming"))
	t.Setenv("LOCALAPPDATA", filepath.Join(home, "AppData", "Local"))
	if p, _ := config.Path(); !strings.HasPrefix(p, home) {
		t.Fatalf("the configuration is still %s; refusing to go on", p)
	}
	cfg := config.Default("restic")
	cfg.Keys = &config.KeyVault{Items: []config.KeyItem{
		{ID: "recovery", Name: "recovery key", Path: filepath.Join(home, "recovery.key"), USBOnly: true, Policy: true},
	}}
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	notAStick := t.TempDir()
	if err := os.MkdirAll(vault.USBRepo(notAStick), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(vault.USBRepo(notAStick), "config"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	checkStick = func(string) error { return errors.New("that drive is on the same disk as Windows") }
	removeFromPC = func(context.Context, *config.KeyVault, string, *restic.Repo) error {
		t.Error("the copy on the system disk was read to justify a removal")
		return nil
	}
	defer func() { checkStick, removeFromPC = vault.CheckStick, vault.RemoveFromPC }()

	a := &App{}
	if msg := a.RemoveKeyFromPC("recovery", notAStick, "pw"); !strings.Contains(msg, "same disk") {
		t.Errorf("a removal against a copy on the system disk: %q", msg)
	}
	if r := a.ProtectUSBKey("recovery", notAStick, "pw", "pw", "pw"); !strings.Contains(r.Error, "same disk") {
		t.Errorf("a password added on the system disk: %+v", r)
	}
}

// A stick whose vault folder was deleted keeps its volume serial, and the
// next copy makes a new repository there. That repository holds only what
// was just written, so the stick's record must say so: it used to carry
// forward the old record's keys and passwords flag, and a USB-only key no
// longer on the PC read as safe on a stick that no longer held it.
func TestANewVaultOnAStickForgetsWhatTheOldOneHeld(t *testing.T) {
	bin := filepath.Join(os.Getenv("LOCALAPPDATA"), "Microsoft", "WinGet", "Links", "restic.exe")
	if _, err := os.Stat(bin); err != nil {
		p, err := exec.LookPath("restic")
		if err != nil {
			t.Skip("restic not installed")
		}
		bin = p
	}
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	t.Setenv("APPDATA", filepath.Join(home, "AppData", "Roaming"))
	t.Setenv("LOCALAPPDATA", filepath.Join(home, "AppData", "Local"))
	if p, _ := config.Path(); !strings.HasPrefix(p, home) {
		t.Fatalf("the configuration is still %s; refusing to go on", p)
	}
	store, err := secrets.DefaultStore()
	if err != nil || !strings.HasPrefix(store.Dir, home) {
		t.Fatalf("the password store is not the throwaway one: %v %v", store, err)
	}
	if err := store.Set("docs-archive", "dummy repository password"); err != nil {
		t.Fatal(err)
	}
	ops := filepath.Join(home, "Keys", "ops.key")
	recovery := filepath.Join(home, "Keys", "recovery.key")
	for _, p := range []string{ops, recovery} {
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("DUMMY "+filepath.Base(p)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cfg := withStorage(bin)
	cfg.Keys = &config.KeyVault{URL: filepath.Join(home, "box", "key-vault"), RepoPasswords: true,
		Items: []config.KeyItem{
			{ID: "ops", Name: "ops key", Path: ops},
			{ID: "recovery", Name: "recovery key", Path: recovery, USBOnly: true, USBOnlySince: time.Now()},
		}}
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	checkStick = func(string) error { return nil }
	defer func() { checkStick = vault.CheckStick }()

	a := &App{}
	const pw = "correct horse battery staple"
	stick := t.TempDir()
	if r := a.CopyKeysToUSB(stick, pw, pw); r.Error != "" {
		t.Fatal(r.Error)
	}
	// The recovery key leaves the PC, and the stick's vault folder is
	// deleted. Then the stick is copied to again, with the passwords off.
	if err := os.Remove(recovery); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(stick, vault.USBFolder)); err != nil {
		t.Fatal(err)
	}
	if msg := a.SetKeysRepoPasswords(false); msg != "" {
		t.Fatal(msg)
	}
	if r := a.CopyKeysToUSB(stick, pw, pw); r.Error != "" {
		t.Fatal(r.Error)
	}

	after, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	usb := after.Keys.USB()
	if len(usb) != 1 {
		t.Fatalf("sticks recorded: %+v", usb)
	}
	if _, held := usb[0].Items["recovery"]; held {
		t.Error("the new repository is recorded as holding the recovery key")
	}
	if usb[0].Passwords {
		t.Error("the new repository is recorded as holding the repository passwords")
	}
	for _, is := range a.Keys().Items {
		if is.ID == "recovery" && (is.State != vault.StateBad || is.USBCurrent != 0) {
			t.Errorf("a key with no copy anywhere reads as %s with %d stick(s): %v",
				is.State, is.USBCurrent, is.Problems)
		}
	}
}

// A repository password set on this PC after the last USB copy is not on any
// stick, and the Keys screen says so until the stick is copied to again. It
// used to go on saying the passwords were on USB.
func TestAPasswordSetAfterTheLastCopyIsNotOnUSB(t *testing.T) {
	bin := filepath.Join(os.Getenv("LOCALAPPDATA"), "Microsoft", "WinGet", "Links", "restic.exe")
	if _, err := os.Stat(bin); err != nil {
		p, err := exec.LookPath("restic")
		if err != nil {
			t.Skip("restic not installed")
		}
		bin = p
	}
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	t.Setenv("APPDATA", filepath.Join(home, "AppData", "Roaming"))
	t.Setenv("LOCALAPPDATA", filepath.Join(home, "AppData", "Local"))
	if p, _ := config.Path(); !strings.HasPrefix(p, home) {
		t.Fatalf("the configuration is still %s; refusing to go on", p)
	}
	store, err := secrets.DefaultStore()
	if err != nil || !strings.HasPrefix(store.Dir, home) {
		t.Fatalf("the password store is not the throwaway one: %v %v", store, err)
	}
	if err := store.Set("docs-archive", "dummy repository password"); err != nil {
		t.Fatal(err)
	}
	ops := filepath.Join(home, "Keys", "ops.key")
	if err := os.MkdirAll(filepath.Dir(ops), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ops, []byte("DUMMY OPS"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := withStorage(bin)
	cfg.Keys = &config.KeyVault{URL: filepath.Join(home, "box", "key-vault"), RepoPasswords: true,
		Items: []config.KeyItem{{ID: "ops", Name: "ops key", Path: ops}}}
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	checkStick = func(string) error { return nil }
	defer func() { checkStick = vault.CheckStick }()

	a := &App{}
	const pw = "correct horse battery staple"
	stick := t.TempDir()
	if r := a.CopyKeysToUSB(stick, pw, pw); r.Error != "" {
		t.Fatal(r.Error)
	}
	if v := a.Keys(); len(v.PasswordsOutdated) > 0 {
		t.Fatalf("straight after the copy: %v", v.Summary)
	}

	// The bulk repository's password is set after the copy.
	if err := store.Set("bulk-archive", "another dummy password"); err != nil {
		t.Fatal(err)
	}
	v := a.Keys()
	if len(v.PasswordsOutdated) != 1 || v.PasswordsOutdated[0] != "bulk" ||
		!strings.Contains(strings.Join(v.Summary, "\n"), "current address and password of bulk") {
		t.Errorf("a password set after the copy: %v", v.Summary)
	}
	if s := a.KeysSummary(); len(s.PasswordsOutdated) != 1 {
		t.Errorf("the dashboard: %v", s.Summary)
	}

	if r := a.CopyKeysToUSB(stick, pw, ""); r.Error != "" {
		t.Fatal(r.Error)
	}
	if v := a.Keys(); len(v.PasswordsOutdated) > 0 {
		t.Errorf("after copying again: %v", v.Summary)
	}
}
