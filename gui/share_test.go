package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/restore"
	"github.com/catualus/spareshelf/internal/storage"
)

// overShare is dir by the name of a share of this PC, on which no other has to be asked.
func overShare(t *testing.T, dir string) string {
	t.Helper()
	letter, rest, _ := strings.Cut(dir, ":")
	p := `\\localhost\` + letter + `$` + rest
	if _, err := os.Stat(p); err != nil {
		t.Skip("this PC does not share its own drive: ", err)
	}
	return p
}

// A folder can be added by the name of a network share. It was backed up, and the app could
// neither show what was in the backups nor bring any of it back.
func TestAFolderOnANetworkShare(t *testing.T) {
	onAnotherDrive(t)
	a, home := freshPC(t, "Photos")
	hill := putFile(t, home, "Photos/hill.jpg", 10)
	putFile(t, home, "Photos/2025/sea.jpg", 20)
	putFile(t, home, "Photos/2025/a [1].jpg", 30)
	letter := putFile(t, home, "Letters/to all.txt", 40)
	photos, letters := overShare(t, filepath.Join(home, "Photos")), filepath.Join(home, "Letters")
	here := filepath.Join(t.TempDir(), "here")
	given(t, a, "Here", here)
	id := configIDFor(t, a, "Photos")
	if err := a.updateCfg(func(cfg *config.Config) error {
		cfg.Sources[0].Paths = []string{photos, letters}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	backUp(t, a, "Photos")
	if n := lastRun(t).Files; n != 5 { // with the one that is in it from the start
		t.Fatalf("%d files were backed up", n)
	}
	listNow(t)
	key := sourceKey("Here", id)
	g := files.group(key)
	if g == nil || len(g.Snaps) != 1 {
		t.Fatalf("stored of it is %+v", g)
	}

	// What is in it, first as restic lists it and then by the list that is made of that.
	names := func(rel string) (got []string, mode string) {
		t.Helper()
		v := a.FilesList(key, "", rel)
		if v.Error != "" {
			t.Errorf("%q: %s", rel, v.Error)
		}
		for _, r := range v.Rows {
			got = append(got, r.Name)
		}
		return got, v.Mode
	}
	inIt := map[string][]string{"": {"Letters", "Photos"}, "Photos": {"2025", "Photos.txt", "hill.jpg"},
		"Photos/2025": {"a [1].jpg", "sea.jpg"}, "Letters": {"to all.txt"}}
	var modes []string
	for range 2 {
		for rel, want := range inIt {
			got, mode := names(rel)
			if slices.Sort(got); !slices.Equal(got, want) {
				t.Errorf("in %q there is %q (%s), want %q", rel, got, mode, want)
			}
			if !slices.Contains(modes, mode) {
				modes = append(modes, mode)
			}
		}
		for files.index(g.Snaps[0].ID) == nil {
			files.request(g, g.Snaps[0], false)
			files.run(files.next())
		}
	}
	if len(modes) != 2 {
		t.Errorf("it was only listed in one way: %q", modes)
	}
	if v := a.FileVersions(t.Context(), key, "", "Photos/2025/a [1].jpg"); v.Error != "" || len(v.Versions) != 1 || v.OnDisk != "matches" {
		t.Errorf("of a photo there is %+v", v)
	}

	// Nothing has changed since, so there is nothing for restic to do.
	src := settings(t, a).Resolve(settings(t, a).Sources[0])
	if since, why := a.unchanged(src, time.Now()); since == "" {
		t.Errorf("it is not found unchanged: %s", why)
	}

	run := func(what string, start func() string) JobState {
		t.Helper()
		if msg := start(); msg != "" {
			t.Fatalf("%s: %s", what, msg)
		}
		idle(t, runner)
		s := runner.snapshot()
		if s.Failed {
			t.Errorf("%s: %s", what, s.Message)
		}
		return s
	}
	size := func(p string) int64 {
		if info, err := os.Stat(p); err == nil {
			return info.Size()
		}
		return -1
	}

	dest := t.TempDir()
	run("saved elsewhere", func() string {
		return a.filesRestore(key, "", []string{"Photos/2025", "Photos/hill.jpg", "Letters/to all.txt"}, dest, restore.Skip, time.Now())
	})
	for p, want := range map[string]int64{"2025/sea.jpg": 20, "2025/a [1].jpg": 30, "hill.jpg": 10, "to all.txt": 40} {
		if got := size(filepath.Join(dest, p)); got != want {
			t.Errorf("%s was saved with %d bytes, want %d", p, got, want)
		}
	}
	dest = t.TempDir()
	run("all of a share saved elsewhere", func() string { return a.filesRestore(key, "", []string{"Photos"}, dest, restore.Skip, time.Now()) })
	if got := size(filepath.Join(dest, "Photos", "2025", "sea.jpg")); got != 20 {
		t.Errorf("of the folder there are %d bytes of a photo", got)
	}

	if err := os.Remove(hill); err != nil {
		t.Fatal(err)
	}
	putFile(t, home, "Letters/to all.txt", 1)
	run("put back", func() string { return a.FilesPutBack(key, "", []string{""}, "replace", 0) })
	if size(hill) != 10 || size(letter) != 40 {
		t.Errorf("put back, one has %d bytes and the other %d", size(hill), size(letter))
	}

	repo := opened(t, a, "Here")
	snaps, err := repo.Snapshots(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	whole := filepath.Join(t.TempDir(), "whole")
	run("a whole backup into a folder", func() string { return a.restoreInto(settings(t, a), repo, "Here", &snaps[0], whole, "") })
	for _, p := range []string{strings.TrimLeft(photos, `\`) + `\2025\sea.jpg`, strings.Replace(letters, ":", "", 1) + `\to all.txt`} {
		if size(filepath.Join(whole, p)) < 0 {
			t.Errorf("the whole backup came back without %s", p)
		}
	}

	// It is only deleted here once it is known to be stored, and comes back from there.
	moveAway(t, a, id)
	if fileThere(hill) || fileThere(letter) {
		t.Error("its space was not freed")
	}
	if p := a.PreviewRemoteDelete(context.Background(), "source", id, "Here"); p.Error != "" || !p.LastCopy {
		t.Errorf("before all of it is deleted from storage: %+v", p)
	}
	broughtBack(t, a, id, hill)
	if size(letter) != 40 || size(filepath.Join(home, "Photos", "2025", "a [1].jpg")) != 30 {
		t.Error("not all of it came back")
	}
}

// Storage beside the folder frees nothing and is no other copy, also if both are only on the
// same computer in the network. No computer is asked for any of it.
func TestAFolderBesideItsStorage(t *testing.T) {
	was := sharedAs
	t.Cleanup(func() { sharedAs = was })
	sharedAs = func(letter string) string { return map[string]string{"Z:": `\\nas\photos`}[letter] }
	windows := os.Getenv("SystemDrive") + `\`
	for _, c := range []struct {
		folder, storage string
		beside          bool
		on              string
	}{
		{windows + `Users\ann\Photos`, windows + `Backups`, true, "drive"},
		{windows + `Users\ann\Photos`, `\\nas\backup`, false, "drive"},
		{`\\nas\photos\2025`, `\\nas\photos\backup`, true, "computer"},
		{`\\nas\photos\2025`, `\\NAS\backup`, true, "computer"},
		{`\\nas\photos\2025`, `\\other\backup`, false, "computer"},
		{`\\nas\photos\2025`, windows + `Backups`, false, "computer"},
		{`\\nas\photos\2025`, "sftp:ann@nas:/backup", true, "computer"},
		{`\\nas\photos\2025`, "sftp:ann@box.example:/backup", false, "computer"},
		{`Z:\2025`, `\\nas\backup`, true, "computer"},
		{`Z:\2025`, windows + `Backups`, false, "computer"},
	} {
		cfg := &config.Config{Repos: []config.Repo{{Name: "NAS", URL: c.storage, Backend: config.BackendOf(c.storage)}},
			Sources: []config.Source{{ID: "photos", Name: "Photos", Paths: []string{c.folder}}}}
		if got := sameDrive(cfg, config.Source{Repo: "NAS", Paths: []string{c.folder}}); got != c.beside {
			t.Errorf("%s and %s are in the same place: %v", c.folder, c.storage, got)
		}
		if got := kindOf(c.folder); got != c.on {
			t.Errorf("%s is on a %s", c.folder, got)
		}
		if cfg.Repos[0].Folder() == "" || strings.HasPrefix(c.storage, windows) { // which the look has a word for
			continue
		}
		want := "“Photos” is on the same computer. If it breaks or gets lost, the files and their backups go together."
		if got := besides(cfg, storage.Look{Repo: cfg.Repos[0]}); slices.Contains(got, want) != c.beside {
			t.Errorf("of storage in %s for %s it says %q", c.storage, c.folder, got)
		}
	}
}

// A copy of a key can be made from a share, and not read back, so there is none that way.
func TestAKeyOnANetworkShare(t *testing.T) {
	_, home := freshPC(t)
	p := overShare(t, filepath.Dir(putFile(t, home, "keys/id", 10)))
	err := checkKeyPath(p)
	if err == nil || !strings.Contains(err.Error(), "drive letter") {
		t.Errorf("it says %v", err)
	}
	if err := checkKeyPath(filepath.Join(home, "keys")); err != nil {
		t.Errorf("by its drive: %v", err)
	}
}
