package main

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/coverage"
	"github.com/catualus/spareshelf/internal/history"
	"github.com/catualus/spareshelf/internal/restic"
)

// item finds what a view says about one name.
func item(t *testing.T, items []SkipItem, name string) SkipItem {
	t.Helper()
	for _, it := range items {
		if it.Name == name {
			return it
		}
	}
	t.Fatalf("%q is not listed", name)
	return SkipItem{}
}

// The dialog is only worth reading if it is right: what it says is left out is
// what restic leaves out, and a folder of someone's own that shares a build
// tool's name is offered, not taken.
func TestWhatADialogSaysIsSkippedIsWhatResticSkips(t *testing.T) {
	root := t.TempDir()
	// Folders of a person's own.
	putFile(t, root, `House\build\plans.pdf`, 100)
	putFile(t, root, `House\build\photos\roof.jpg`, 50)
	putFile(t, root, `Build\caps.txt`, 9) // another case is another name to restic
	putFile(t, root, `letter.txt`, 10)
	// A code project's.
	putFile(t, root, `app\package.json`, 1)
	putFile(t, root, `app\build\main.js`, 7)
	putFile(t, root, `app\build\node_modules\x\index.js`, 20)
	putFile(t, root, `app\node_modules\y\index.js`, 30)
	putFile(t, root, `app\node_modules\y\build\z.js`, 5)
	putFile(t, root, `gems\vendor\bundle\a.rb`, 3)
	putFile(t, root, `gems\vendor\mine\b.rb`, 4)
	putFile(t, root, `scratch.tmp`, 2)
	putFile(t, root, `desktop.ini`, 1)

	v := measureSkips(context.Background(), []string{root}, config.DefaultExcludes())
	if v.Partial || v.Files != 13 || v.Bytes != 242 {
		t.Errorf("measured %d files, %d bytes (partial %v); want 13 and 242", v.Files, v.Bytes, v.Partial)
	}

	build := item(t, v.Items, "build")
	if build.Skipped || !build.Ordinary || !build.Folder {
		t.Errorf("build is taken without asking: %+v", build)
	}
	if build.Folders != 2 || build.Files != 3 || build.Bytes != 157 || build.Projects != 1 {
		t.Errorf("build: %+v; want 2 folders, one in a project, 3 files, 157 bytes", build)
	}
	// The one outside a project first: that is the one that may be theirs.
	if want := []string{`House\build`, `app\build`}; !slices.Equal(build.Where, want) {
		t.Errorf("build is in %q; want %q", build.Where, want)
	}
	if v.Items[0].Name != "build" {
		t.Errorf("the first thing to decide about is %q; want build", v.Items[0].Name)
	}

	// Inside build, node_modules is still left out, so it is not counted as
	// something backing build up would bring in. A build inside node_modules
	// goes with node_modules.
	nm := item(t, v.Items, "node_modules")
	if !nm.Skipped || nm.Ordinary || nm.Folders != 2 || nm.Files != 3 || nm.Bytes != 55 {
		t.Errorf("node_modules: %+v; want skipped, 2 folders, 3 files, 55 bytes", nm)
	}
	if b := item(t, v.Items, "vendor/bundle"); b.Files != 1 || !slices.Equal(b.Where, []string{`gems\vendor\bundle`}) {
		t.Errorf("vendor/bundle: %+v", b)
	}
	if s := item(t, v.Items, "Thumbnails and folder settings"); !s.System || s.Files != 1 {
		t.Errorf("desktop.ini: %+v", s)
	}
	// In force though nothing here has the name, so it can be seen and changed.
	if s := item(t, v.Items, ".venv"); !s.Skipped || s.found() {
		t.Errorf(".venv: %+v", s)
	}
	for _, it := range v.Items {
		if it.Name == "dist" {
			t.Errorf("dist is neither skipped nor there, but is listed: %+v", it)
		}
	}

	// And restic agrees, file for file.
	bin := installedRestic(t)
	tmp := t.TempDir()
	repo := &restic.Repo{Binary: bin, URL: filepath.Join(tmp, "repo"), Backend: "local", Connections: 2,
		CacheDir: filepath.Join(tmp, "cache"), Password: restic.StaticPassword("test")}
	if err := repo.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name string
		skip []string
	}{
		{"by default", nil},
		{"with build ticked", []string{config.FolderPattern("build")}},
	} {
		excl := config.ChangeExcludes(config.DefaultExcludes(), c.skip, nil)
		v := measureSkips(context.Background(), []string{root}, excl)
		kept := v.Files
		for _, it := range v.Items {
			if it.Skipped {
				kept -= it.Files
			}
		}
		sum, err := repo.Backup(context.Background(), []string{root}, restic.BackupOptions{Excludes: excl}, func(restic.Event) {})
		if err != nil {
			t.Fatal(err)
		}
		if got := summaryFiles(sum); got != kept {
			t.Errorf("%s the dialog leaves %d files to back up, and restic stored %d", c.name, kept, got)
		}
	}
}

// The folder that was picked is never itself what is skipped, whatever it is
// called: adding a folder called build is how someone says to back it up.
func TestTheChosenFolderIsNeverSkipped(t *testing.T) {
	for _, name := range []string{"build", "node_modules", "vendor"} {
		root := filepath.Join(t.TempDir(), name)
		putFile(t, root, `a.txt`, 5)
		putFile(t, root, `bundle\b.txt`, 5) // with vendor above it, a pair Spareshelf skips
		v := measureSkips(context.Background(), []string{root}, config.DefaultExcludes())
		for _, it := range v.Items {
			if it.found() {
				t.Errorf("in a chosen folder called %s, %s counts as skippable: %+v", name, it.Name, it)
			}
		}
		// Nor is its own name what kept its files out, when nothing in it was
		// stored.
		src := config.Source{Name: name, Excludes: []string{config.FolderPattern(name), config.FolderPattern("vendor/bundle")}}
		if why := coverage.NothingStored(src, []string{root}, nil, coverage.Missed{}); strings.Contains(why, "because it skips") {
			t.Errorf("a chosen folder called %s: %s", name, why)
		}
	}
}

// Lists are edited by hand too. Part of a group is shown as the part it is,
// and a pattern Spareshelf did not write is shown as it stands.
func TestAListEditedByHandIsShownAsItIs(t *testing.T) {
	root := t.TempDir()
	raw := filepath.Dir(putFile(t, root, `Shoots\raw\a.dng`, 40))
	putFile(t, root, `drafts\x.txt`, 5)
	putFile(t, root, `a.pyc`, 3)
	putFile(t, root, `b.class`, 4)
	excl := []string{"*.pyc", "**/drafts/**", "**/drafts/**", raw, "weird[0-9]*"}

	v := measureSkips(context.Background(), []string{root}, excl)
	if p := item(t, v.Items, "*.pyc"); !p.Skipped || p.Files != 1 {
		t.Errorf("*.pyc: %+v", p)
	}
	if c := item(t, v.Items, "*.class"); c.Skipped || c.Files != 1 {
		t.Errorf("*.class is not in the list, but reads as skipped: %+v", c)
	}
	if d := item(t, v.Items, "drafts"); !d.Skipped || !d.Folder || !d.Custom || d.Files != 1 {
		t.Errorf("drafts: %+v", d)
	}
	if r := item(t, v.Items, raw); !r.Skipped || r.Files != 1 || r.Bytes != 40 {
		t.Errorf("a folder left out by its full path: %+v", r)
	}
	if w := item(t, v.Items, "weird[0-9]*"); !w.Skipped || w.found() {
		t.Errorf("a pattern nothing here can read: %+v", w)
	}
	n := 0
	for _, it := range v.Items {
		if it.Name == "drafts" {
			n++
		}
	}
	if n != 1 {
		t.Errorf("a pattern that is in the list twice is shown %d times", n)
	}
}

// From adding a folder to changing its mind: what was ticked is what is left
// out of the backup, and nothing else is.
func TestAFoldersOwnFilesAreBackedUpUnlessTicked(t *testing.T) {
	a, repo, home := newPC(t, filepath.Join(t.TempDir(), "repo"))
	dir := filepath.Join(home, "Home")
	putFile(t, dir, `House\build\plans.pdf`, 100)
	putFile(t, dir, `Insurance\coverage\policy.pdf`, 100)
	putFile(t, dir, `site\node_modules\x.js`, 100)
	putFile(t, dir, `site\index.html`, 100)

	if msg := a.AddFolder(dir, FolderChoices{Category: "documents", Schedule: "manual"}); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	id := configIDFor(t, a, "Home")
	got := storedFiles(t, repo, id, dir)
	want := []string{"House/build/plans.pdf", "Insurance/coverage/policy.pdf", "site/index.html"}
	if !slices.Equal(got, want) {
		t.Errorf("backed up %q; want %q", got, want)
	}

	// "coverage" is ticked and node_modules unticked, from the folder's menu.
	v := a.SourceSkips(context.Background(), id)
	if v.Error != "" || v.Name != "Home" {
		t.Fatalf("SourceSkips: %+v", v)
	}
	add, remove := item(t, v.Items, "coverage"), item(t, v.Items, "node_modules")
	if add.Skipped || !remove.Skipped {
		t.Errorf("coverage skipped %v, node_modules skipped %v", add.Skipped, remove.Skipped)
	}
	if msg := a.ChangeSkips(id, add.Patterns, remove.Patterns); msg != "" {
		t.Fatal(msg)
	}
	v = a.SourceSkips(context.Background(), id)
	if !item(t, v.Items, "coverage").Skipped || item(t, v.Items, "node_modules").Skipped {
		t.Errorf("the change is not what the menu shows next: %+v", v.Items)
	}
	if msg := a.StartBackup(id); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	got = storedFiles(t, repo, id, dir)
	want = []string{"House/build/plans.pdf", "site/index.html", "site/node_modules/x.js"}
	if !slices.Equal(got, want) {
		t.Errorf("after the change, backed up %q; want %q", got, want)
	}
	if msg := a.ChangeSkips("src-gone", add.Patterns, nil); msg == "" {
		t.Error("changing a folder that is not there said nothing")
	}

	// What ticking left out is named before anything is deleted for good.
	onAnotherDrive(t)
	p := a.PreviewArchive(id)
	if p.ExcludedFiles != 1 || len(p.LeftOut) != 1 || p.LeftOut[0].Name != "coverage" || !p.LeftOut[0].Ordinary {
		t.Errorf("the archive's question would not name the folder it deletes: %+v", p)
	}
}

// restic calls a backup that left out every file a success, and so did the
// row: green, with nothing stored.
func TestABackupThatStoredNothingSaysSo(t *testing.T) {
	a, _, home := newPC(t, filepath.Join(t.TempDir(), "repo"))
	ownFiles(t, a)

	dir := filepath.Join(home, "Packages")
	putFile(t, dir, `node_modules\x.js`, 10)
	putFile(t, dir, `desktop.ini`, 10)
	if msg := a.AddFolder(dir, FolderChoices{Category: "documents", Schedule: "manual"}); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	// It is in storage all the same, with nothing in it. Twenty seconds later that was
	// found there, and written down as a good one.
	listNow(t)
	r := lastRun(t)
	if r.Outcome != history.OutcomeFailed || !strings.Contains(r.ErrorMessage, "“node_modules”") {
		t.Errorf("a backup with nothing in it is %s, %q", r.Outcome, r.ErrorMessage)
	}
	if s := runner.snapshot(); !s.Failed || !strings.HasPrefix(s.Message, "Nothing in Packages was stored") {
		t.Errorf("the job said %q (failed %v)", s.Message, s.Failed)
	}
	for _, s := range a.Sources().Sources {
		if s.Name == "Packages" && (s.LastOK || s.LastSuccess != "never") {
			t.Errorf("a folder with nothing stored counts as backed up: ok %v, last success %q", s.LastOK, s.LastSuccess)
		}
	}
	// Trying again in half an hour would only store another empty snapshot.
	if r.Started.IsZero() || !stateOf(r).LastOK {
		t.Error("it is retried before its next scheduled time")
	}

	// An empty folder has nothing to store and nothing to say, and neither has
	// one with only what Windows leaves in it.
	empty := filepath.Join(home, "Empty")
	putFile(t, empty, `desktop.ini`, 10)
	if err := os.MkdirAll(filepath.Join(empty, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if msg := a.AddFolder(empty, FolderChoices{Category: "documents", Schedule: "manual"}); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	if r := lastRun(t); r.SourceName != "Empty" || r.Outcome != history.OutcomeSuccess || r.ErrorMessage != "" {
		t.Errorf("an empty folder's backup is %s, %q (%s)", r.Outcome, r.ErrorMessage, r.SourceName)
	}
}

// Nor is one a copy of anything where every file was open, or skipped by a
// pattern written by hand that nothing here can read. Both were a success, or a
// partial one, which counts as good all the same; and the copy from the day
// before was then the older of two, where one is kept.
func TestAGoodCopyOutlivesABackupWithNothingInIt(t *testing.T) {
	a, repo, home := newPC(t, filepath.Join(t.TempDir(), "repo"))
	dir := filepath.Join(home, "Virtual PC")
	disk := putFile(t, dir, "disk.vhdx", 4096)
	if msg := a.AddFolder(dir, FolderChoices{Category: "documents", Schedule: "manual", Priority: "bulk"}); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	if r := lastRun(t); r.Outcome != history.OutcomeSuccess || r.Files != 1 {
		t.Fatalf("the first backup: %+v", r)
	}
	id := configIDFor(t, a, "Virtual PC")
	good := lastRun(t).SnapshotID

	again := func(what, message string) {
		t.Helper()
		if msg := a.StartBackup(id); msg != "" {
			t.Fatal(msg)
		}
		idle(t, runner)
		r := lastRun(t)
		if r.Files != 0 || r.Outcome != history.OutcomeFailed || !strings.Contains(r.ErrorMessage, message) {
			t.Errorf("%s: %s with %d file(s), %q; want it failed, saying %q", what, r.Outcome, r.Files, r.ErrorMessage, message)
		}
		if s := runner.snapshot(); !s.Failed || s.Message != r.ErrorMessage {
			t.Errorf("%s: the job said %q (failed %v)", what, s.Message, s.Failed)
		}
		cleanUp(t, a)
		if n := holding(t, repo, id, "disk.vhdx"); n != 1 {
			t.Errorf("%s: %d backups hold the file after a cleanup, want the one made before", what, n)
		}
	}

	putFile(t, dir, "disk.vhdx", 8192) // the PC in it has been used since
	unlock := lockAlone(t, disk)
	again("its only file open in another program", "Nothing in Virtual PC was stored: "+disk+
		" could not be read, because another program has it open. Close it, then back up again.")
	unlock()

	for _, p := range []string{"*", "*.vhdx", "*.vhd?", "**/[a-z]*", "**/disk*"} {
		if msg := a.ChangeSkips(id, []string{p}, nil); msg != "" {
			t.Fatal(msg)
		}
		again("skipping "+p, "Nothing in Virtual PC was stored")
		if msg := a.ChangeSkips(id, nil, []string{p}); msg != "" {
			t.Fatal(msg)
		}
	}

	// The last good copy is still the one the rows and the reports go by.
	log, err := history.Default()
	if err != nil {
		t.Fatal(err)
	}
	if last, err := log.LastGoodBySource(history.ActionBackup); err != nil || last[id].SnapshotID != good {
		t.Errorf("the last good backup is said to be %s, not %s: %v", short(last[id].SnapshotID), short(good), err)
	}
}

// One file of two that is open leaves a backup worth having, but not one to
// give up the last whole one for.
func TestAPartialBackupDoesNotReplaceAWholeOne(t *testing.T) {
	a, repo, home := newPC(t, filepath.Join(t.TempDir(), "repo"))
	dir := filepath.Join(home, "Virtual PC")
	putFile(t, dir, "settings.vbox", 100)
	disk := putFile(t, dir, "disk.vhdx", 4096)
	if msg := a.AddFolder(dir, FolderChoices{Category: "documents", Schedule: "manual", Priority: "bulk"}); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	id := configIDFor(t, a, "Virtual PC")
	putFile(t, dir, "disk.vhdx", 8192)
	unlock := lockAlone(t, disk)
	if msg := a.StartBackup(id); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	// Nobody could find out which file it was that is in no backup.
	open := disk + " could not be read, because another program has it open, so it is NOT in this backup"
	if r := lastRun(t); r.Outcome != history.OutcomePartial || r.Files != 1 || r.ErrorCount != 1 || r.ErrorMessage != open || r.Missing != nil {
		t.Fatalf("with a file open: %+v", r)
	}
	if s := runner.snapshot(); s.Failed || !strings.HasSuffix(s.Message, " stored; "+open) {
		t.Errorf("the job said %q (failed %v)", s.Message, s.Failed)
	}
	if n := cleanUp(t, a); n != 0 || holding(t, repo, id, "disk.vhdx") != 1 {
		t.Errorf("a cleanup took %d backups, and %d hold the file that was open", n, holding(t, repo, id, "disk.vhdx"))
	}

	// The next whole one replaces both that are older and no better.
	unlock()
	if msg := a.StartBackup(id); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	if r := lastRun(t); r.Outcome != history.OutcomeSuccess || r.Files != 2 {
		t.Fatalf("with nothing open: %+v", r)
	}
	if n := cleanUp(t, a); n != 1 || holding(t, repo, id, "disk.vhdx") != 1 {
		t.Errorf("a cleanup then took %d backups, and %d hold the file", n, holding(t, repo, id, "disk.vhdx"))
	}
}

// skippedIn is what "Delete those too" sends back of the question before archiving.
func skippedIn(p ArchivePreview) (patterns []string) {
	for _, l := range p.LeftOut {
		patterns = append(patterns, l.Pattern)
	}
	return patterns
}

// What the question before archiving counts is what archiving does: a key stays
// where it is, whether it is on USB only or lies in a folder that is skipped.
func TestArchivingSaysNothingOfTheKeysItLeaves(t *testing.T) {
	onAnotherDrive(t)
	a, _, home := newPC(t, filepath.Join(t.TempDir(), "repo"))
	dir := filepath.Join(home, "App")
	putFile(t, dir, "main.go", 100)
	usb := putFile(t, dir, "recovery.key", 10)
	signing := putFile(t, dir, `build\signing.key`, 20)
	putFile(t, dir, `build\signing.key.before-restore`, 20)
	putFile(t, dir, `build\out.bin`, 1000)
	putFile(t, dir, "online.key", 30)
	if err := a.updateCfg(func(c *config.Config) error {
		c.Keys = &config.KeyVault{Items: []config.KeyItem{
			{ID: "usb", Name: "Recovery", Path: usb, USBOnly: true},
			{ID: "signing", Name: "Signing", Path: strings.ToUpper(signing)},
			{ID: "online", Name: "Online", Path: filepath.Join(dir, "online.key")},
		}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	setSources(t, a, config.Source{ID: "src-app", Name: "App", Kind: config.KindFolder, Category: "documents",
		Paths: []string{dir}, Excludes: []string{config.FolderPattern("build")}, Enabled: true})

	p := a.PreviewArchive("src-app")
	if p.Error != "" || p.StoredFiles != 2 || p.StoredBytes != 130 || p.ExcludedFiles != 1 || p.ExcludedBytes != 1000 {
		t.Errorf("the question would say %+v; want 2 files of 130 bytes stored, and 1 of 1000 left out", p)
	}
	if len(p.LeftOut) != 1 || p.LeftOut[0] != (LeftOut{Name: "build", Pattern: config.FolderPattern("build"), Files: 1, Bytes: 1000, Ordinary: true}) {
		t.Errorf("what it leaves out is %+v", p.LeftOut)
	}
	if msg := a.StartArchiveSource("src-app", skippedIn(p)); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	if s := runner.snapshot(); s.Failed {
		t.Fatal(s.Message)
	}
	var left []string
	if err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			left = append(left, strings.TrimPrefix(path, dir+`\`))
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if want := []string{`build\signing.key`, `build\signing.key.before-restore`, "recovery.key"}; !slices.Equal(left, want) {
		t.Errorf("archiving left %q; want %q", left, want)
	}
}

// Folders are read several at a time, in whatever order they come, and the
// window has to say the same each time it is opened.
func TestReadingSeveralFoldersAtOnceAddsUp(t *testing.T) {
	root := t.TempDir()
	for i := range 30 {
		dir := fmt.Sprintf("p%02d", i)
		putFile(t, root, filepath.Join(dir, "notes.txt"), 2)
		putFile(t, root, filepath.Join(dir, "build", "out.bin"), 10)
		putFile(t, root, filepath.Join(dir, "build", "node_modules", "x", "i.js"), 100)
		putFile(t, root, filepath.Join(dir, "deep", "er", "build", "out.bin"), 1000)
	}
	for range 20 {
		v := measureSkips(context.Background(), []string{root}, config.DefaultExcludes())
		if v.Partial || v.Files != 120 || v.Bytes != 30*1112 {
			t.Fatalf("measured %d files, %d bytes (partial %v); want 120 and %d", v.Files, v.Bytes, v.Partial, 30*1112)
		}
		build, nm := item(t, v.Items, "build"), item(t, v.Items, "node_modules")
		if build.Folders != 60 || build.Files != 60 || build.Bytes != 30*1010 || nm.Folders != 30 || nm.Files != 30 || nm.Bytes != 3000 {
			t.Fatalf("build %+v, node_modules %+v", build, nm)
		}
		if want := []string{`p00\build`, `p00\deep\er\build`, `p01\build`}; !slices.Equal(build.Where, want) {
			t.Fatalf("build is in %q; want the first three from the top, %q", build.Where, want)
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if v := measureSkips(ctx, []string{root}, nil); !v.Partial {
		t.Errorf("cut short, and it does not say so: %d files", v.Files)
	}
}

// Measured against a real folder, when one is named.
func TestMeasureSkipsOnARealFolder(t *testing.T) {
	dir := os.Getenv("SPARESHELF_MEASURE_DIR")
	if dir == "" {
		t.Skip("set SPARESHELF_MEASURE_DIR to measure a real folder")
	}
	v := measureSkips(context.Background(), []string{dir}, config.DefaultExcludes())
	t.Logf("%s: %d files, %d bytes (partial=%v)", filepath.Base(dir), v.Files, v.Bytes, v.Partial)
	for _, it := range v.Items {
		if it.found() {
			t.Logf("  %-45s skipped %-5v %8d files %12d bytes  %d of %d in a project  %q",
				it.Name, it.Skipped, it.Files, it.Bytes, it.Projects, it.Folders, it.Where)
		}
	}
	if v.Files == 0 {
		t.Fatal("measured nothing")
	}
}
