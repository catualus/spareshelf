package main

import (
	"fmt"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/history"
	"github.com/catualus/spareshelf/internal/restic"
	"github.com/catualus/spareshelf/internal/storage"
	"github.com/catualus/spareshelf/internal/storage/storagetest"
)

// moveAway archives a folder into the storages that it goes to.
func moveAway(t *testing.T, a *App, id string) {
	t.Helper()
	if msg := a.StartArchiveSource(id, nil); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	if src, _ := settings(t, a).Source(id); !src.Archived {
		t.Fatalf("%s was not archived: %+v", src.Name, runner.snapshot())
	}
}

// broughtBack brings an archived folder back, and looks for a file of it.
func broughtBack(t *testing.T, a *App, id, file string) {
	t.Helper()
	if _, err := os.Stat(file); err == nil {
		t.Fatalf("%s is here already", file)
	}
	if msg := a.StartRestoreSource(id, "", "newer", 0); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	if _, err := os.Stat(file); err != nil {
		t.Errorf("it did not come back: %v, %+v", err, runner.snapshot())
	}
}

// A folder can go somewhere else than the rest of its category, and to more places than
// that does, and back to going along with it.
func TestChoosingWhereOneFolderGoes(t *testing.T) {
	onAnotherDrive(t)
	a, _ := freshPC(t, "Letters", "Attic")
	given(t, a, "Here", filepath.Join(t.TempDir(), "here"))
	given(t, a, "USB", filepath.Join(t.TempDir(), "usb"))
	letters, attic := configIDFor(t, a, "Letters"), configIDFor(t, a, "Attic")
	goes := func(id string) (in []string, own bool) {
		t.Helper()
		v := sourceView(t, a, id)
		for _, c := range v.Copies {
			in = append(in, c.Repo)
		}
		return in, v.OwnStorage
	}

	if msg := a.SetSourceStorage(letters, []string{"USB", "Here"}); msg != "" {
		t.Fatal(msg)
	}
	if in, own := goes(letters); !slices.Equal(in, []string{"Here", "USB"}) || !own {
		t.Errorf("sent to both, it goes to %q, on its own: %v", in, own)
	}
	if in, own := goes(attic); !slices.Equal(in, []string{"Here"}) || own {
		t.Errorf("the rest of its category goes to %q now, on its own: %v", in, own)
	}
	if msg := a.SetSourceStorage(letters, []string{"Here", "Elsewhere"}); msg != "There is no storage called “Elsewhere” to back up to." {
		t.Errorf("sent to storage there is none of: %q", msg)
	}
	if msg := a.SetSourceStorage(letters, nil); msg != "Choose at least one storage." {
		t.Errorf("sent nowhere: %q", msg)
	}
	if in, _ := goes(letters); len(in) != 2 {
		t.Errorf("a refusal changed it: %q", in)
	}
	// What its category has is not an exception, and goes on not being one.
	if msg := a.SetSourceStorage(letters, []string{"Here"}); msg != "" {
		t.Fatal(msg)
	}
	if in, own := goes(letters); !slices.Equal(in, []string{"Here"}) || own {
		t.Errorf("going along with its category, it goes to %q, on its own: %v", in, own)
	}
	goTo(t, a, "USB")
	if in, own := goes(letters); !slices.Equal(in, []string{"USB"}) || own {
		t.Errorf("with its category somewhere else it goes to %q, on its own: %v", in, own)
	}
	goTo(t, a, "Here")

	moveAway(t, a, attic)
	if msg := a.SetSourceStorage(attic, []string{"USB"}); msg != "Attic is archived, so there is nothing of it here to back up. Bring it back first." {
		t.Errorf("sending an archived one: %q", msg)
	}
}

// Whoever wants a folder back gets the newest there is of it, and where several storages
// have that, from the nearest that is sound. What cannot be asked just now comes last,
// however new.
func TestWhichStorageAFolderComesBackFrom(t *testing.T) {
	a, _, _ := newPC(t, filepath.Join(t.TempDir(), "repo"))
	folder := func(name string) config.Repo {
		return config.Repo{Name: name, URL: filepath.Join(t.TempDir(), name), Backend: "local", Secret: "test-repo"}
	}
	drawer := folder("Drawer")
	drawer.Drive = &config.Volume{Serial: "no such drive", Label: "BACKUP"}
	if err := a.updateCfg(func(c *config.Config) error {
		c.Repos = []config.Repo{
			{Name: "box", URL: "rest:http://localhost:1/", Kept: config.KeptAway, Secret: "test-repo"},
			{Name: "NAS", URL: `\\localhost\nowhere\backups`, Secret: "test-repo"},
			folder("USB"), drawer,
			{Name: "before", URL: "rest:http://localhost:1/before", Kept: config.KeptAway, Secret: "test-repo"},
		}
		c.Categories[0].Repo, c.Categories[0].Also = "box", []string{"NAS", "USB", "Drawer"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	cat := settings(t, a).Categories[0].ID
	cfg := setSources(t, a,
		config.Source{ID: "letters", Name: "Letters", Kind: config.KindFolder, Category: cat, Paths: []string{`C:\Letters`}, Enabled: true},
		config.Source{ID: "work", Name: "Work", Kind: config.KindFolder, Category: cat, Paths: []string{`C:\Work`}, Enabled: true})

	m := ownFiles(t, a)
	const never = -1
	stored := func(repoName, pc, id string, ago time.Duration) []*filesGroup {
		var snaps []restic.Snapshot
		for i := range 3 {
			snaps = append(snaps, restic.Snapshot{ID: fmt.Sprintf("%s-%s-%d", repoName, id, i), Hostname: pc, Tags: []string{"source=" + id},
				Paths: []string{`C:\Letters`}, Time: time.Now().Add(-ago - time.Duration(i)*24*time.Hour)})
		}
		return groupSnapshots(cfg, repoName, snaps)
	}
	for _, x := range []struct {
		what                         string
		box, nas, usb, drawn, before time.Duration
		unread, damaged              string
		want                         string
	}{
		{"one storage", 0, never, never, never, never, "", "", "box"},
		{"all as new", 0, 10 * time.Minute, 50 * time.Minute, never, never, "", "", "USB NAS box"},
		{"the farthest is newer", 0, 2 * time.Hour, 3 * time.Hour, never, never, "", "", "box NAS USB"},
		{"two of three are as new", 30 * time.Minute, 5 * time.Hour, time.Hour, never, never, "", "", "USB box NAS"},
		{"the newest is in a drawer", 9 * time.Hour, never, 48 * time.Hour, 0, never, "", "", "box USB Drawer"},
		{"the newest gives no answer", 0, 8 * time.Hour, 48 * time.Hour, never, never, "box", "", "NAS USB box"},
		{"none of them is there", 3 * time.Hour, never, never, time.Hour, never, "box", "", "Drawer box"},
		{"it went somewhere else before", 0, never, never, never, 10 * time.Minute, "", "", "box before"},
		{"and is still only there", never, never, never, never, 24 * time.Hour, "", "", "before"},
		{"nowhere", never, never, never, never, never, "", "", ""},
		{"the nearest is damaged", 0, 10 * time.Minute, 50 * time.Minute, never, never, "", "USB", "NAS box USB"},
		{"the only new one is damaged", 48 * time.Hour, never, 0, never, never, "", "USB", "USB box"},
		{"the one that is there is damaged", 0, never, never, 0, never, "", "box", "box Drawer"},
	} {
		if x.damaged != "" {
			spoiled(x.damaged)
		}
		// What another PC has there, and another folder, is none of it.
		m.groups = append(stored("USB", "LAPTOP", "letters", 0), stored("USB", cfg.PC, "work", 0)...)
		m.groups = append(m.groups, stored("removed", cfg.PC, "letters", 0)...)
		for _, in := range []struct {
			repo string
			ago  time.Duration
		}{{"before", x.before}, {"box", x.box}, {"Drawer", x.drawn}, {"NAS", x.nas}, {"USB", x.usb}} {
			if in.ago != never {
				m.groups = append(m.groups, stored(in.repo, cfg.PC, "letters", in.ago)...)
			}
		}
		m.listedAt, m.failed = time.Now(), map[string]string{"Drawer": "The drive BACKUP is not plugged in."}
		if x.unread != "" {
			m.failed[x.unread] = "it gave no answer"
		}
		var got []string
		stored := a.FilesStored("letters")
		if stored.Error != "" {
			t.Errorf("%s: %s", x.what, stored.Error)
		}
		for _, in := range stored.In {
			got = append(got, in.Repo)
			if in.Key != in.Repo+"/source:letters" || in.Former != (in.Repo == "before") || (in.Absent != "") != (in.Repo == "Drawer") ||
				in.Unread != (in.Repo == "Drawer" || in.Repo == x.unread) || in.Damaged != (in.Repo == x.damaged) || in.When == "" || in.Ago == "" {
				t.Errorf("%s: %+v", x.what, in)
			}
		}
		if x.damaged != "" {
			mended(x.damaged)
		}
		if s := strings.Join(got, " "); s != x.want {
			t.Errorf("%s: it would come from %q, want %q", x.what, s, x.want)
		}
		// Files says of one that gives no answer that something is wrong, and not of a drive.
		wrong := ""
		if x.unread != "" {
			wrong = "box: it gave no answer"
		}
		if v := a.FilesRoots(); v.Error != wrong || !slices.Equal(v.Unplugged, []string{"Drawer"}) {
			t.Errorf("%s: Files says %q, and that %q are not plugged in", x.what, v.Error, v.Unplugged)
		}
	}
}

// The list of what is stored is read again some seconds after a run. Until then, a folder
// that had been backed up for the first time had nothing stored, or so its page and the
// question about restoring it said. Nor is it nothing where nobody can look.
func TestAFirstBackupIsFoundAtOnce(t *testing.T) {
	asked := network(t, nil, "127.0.0.1")
	a, _ := freshPC(t, "Letters", "Work")
	given(t, a, "Here", filepath.Join(t.TempDir(), "here"))
	listNow(t)
	letters := backUp(t, a, "Letters")
	finds := func(when string, want int, why string, asks int) {
		t.Helper()
		was := len(*asked)
		v := a.FilesStored(letters)
		points := []BackupPoint{}
		if len(v.In) > 0 {
			points = a.FilesBackups(v.In[0].Key)
		}
		if len(points) != want || v.Error != why || len(*asked)-was != asks {
			t.Errorf("%s it finds %d backups, and says %q after asking %d times; want %d, %q, %d",
				when, len(points), v.Error, len(*asked)-was, want, why, asks)
		}
	}
	const closed = "It was backed up to “Here”, which cannot be opened right now: "

	// Each look asks twice where the server is: before it is asked, and as it is.
	speak := silence(t, a, "Here")
	finds("with the storage switched off right after it", 0, closed+"it gives no answer.", 2)
	if v := a.FilesStored(configIDFor(t, a, "Work")); len(v.In) != 0 || v.Error != "" {
		t.Errorf("of a folder that was never backed up it says %+v", v)
	}
	speak()
	plugIn := unplug(t, a, "Here")
	finds("with the drive pulled out right after it", 0, closed+"the drive BACKUP is not plugged in.", 0)
	plugIn()
	finds("right after the first backup", 1, "", 0)
	backUp(t, a, "Letters")
	finds("right after the second", 2, "", 0)

	// What is on the list is not asked for again, nor is what was deleted.
	speak = silence(t, a, "Here")
	finds("with the list up to date", 2, "", 0)
	listed := func(read time.Time, without int) {
		files.mu.Lock()
		defer files.mu.Unlock()
		g := *files.groups[0]
		g.Read, g.Snaps = read, g.Snaps[without:]
		files.groups = []*filesGroup{&g}
	}
	listed(time.Time{}, 0)
	finds("with a list that does not say when it was read", 2, "", 0)
	listed(time.Now(), 1)
	finds("with the newest of them deleted", 1, "", 0)
	speak()
	backUp(t, a, "Letters")
	speak = silence(t, a, "Here")
	finds("with the storage switched off after the third", 1, "", 2)
	speak()
	deleted(t, a, letters, "Here")
	listNow(t)
	silence(t, a, "Here")
	finds("with all of them deleted", 0, "", 0)

	// The page of all backups finds one in Files by its number. It says why it can't.
	at := a.FilesLocate("Here", strings.Repeat("a", 64))
	if at.Key != "" || !strings.HasPrefix(at.Error, "The storage could not be reached.") {
		t.Errorf("a backup in storage that is switched off is %+v", at)
	}
	given(t, a, "USB", filepath.Join(t.TempDir(), "usb"))
	if at := a.FilesLocate("USB", strings.Repeat("a", 64)); at != (Located{}) {
		t.Errorf("one that is not in it is %+v", at)
	}
}

// A reading of everything takes a while, and one that had begun before a folder was archived
// ends after its storage was asked for it. It has the older answer, which would have put the
// folder back to what it had before.
func TestTheNewerAnswerStaysOnTheList(t *testing.T) {
	began := time.Date(2026, 12, 27, 12, 0, 0, 0, time.Local)
	const read, before, after = 2, 1, 3 // minutes after it began: when it asked, and when others did
	letters := func(repo string, at, backups int) *filesGroup {
		return &filesGroup{Key: repo + "/source:letters", Name: "Letters", Kind: "source", Repo: repo,
			Read: began.Add(time.Duration(at) * time.Minute), Snaps: make([]groupSnap, backups)}
	}
	for _, c := range []struct {
		is      string
		reading []*filesGroup // what the storages that could be read have
		failed  map[string]string
		learnt  *filesGroup
		want    string // how many backups there are in which storage
	}{
		{"asked after the reading had", []*filesGroup{letters("NAS", read, 1)}, nil, letters("NAS", after, 2), "NAS 2"},
		{"asked before the reading had", []*filesGroup{letters("NAS", read, 3)}, nil, letters("NAS", before, 2), "NAS 3"},
		{"its first backup, made since the reading asked", nil, nil, letters("NAS", after, 1), "NAS 1"},
		{"what is gone since it was asked", nil, nil, letters("NAS", before, 1), ""},
		{"nothing left of it", []*filesGroup{letters("NAS", read, 3)}, nil, letters("NAS", after, 0), ""},
		{"in one of two storages", []*filesGroup{letters("Box", read, 1), letters("NAS", read, 1)}, nil, letters("NAS", after, 2), "Box 1, NAS 2"},
		{"storage that gives the reading no answer", nil, map[string]string{"NAS": "no answer"}, letters("NAS", after, 2), "NAS 2"},
	} {
		m := newFiles(nil)
		m.listing, m.triedAt, m.groups = true, began, []*filesGroup{letters("NAS", -60, 1)}
		m.learn(c.learnt)
		byRepo := map[string]contents{}
		for _, repo := range []string{"Box", "NAS"} {
			if c.failed[repo] == "" {
				byRepo[repo] = newContents(began.Add(read*time.Minute),
					slices.DeleteFunc(slices.Clone(c.reading), func(g *filesGroup) bool { return g.Repo != repo }))
			}
		}
		got := []string{}
		for _, g := range m.merge(byRepo, c.failed) {
			got = append(got, fmt.Sprintf("%s %d", g.Repo, len(g.Snaps)))
			if g == c.learnt || g.Twin != (len(c.reading) == 2) {
				t.Errorf("%s: the list has %+v", c.is, g)
			}
		}
		if strings.Join(got, ", ") != c.want {
			t.Errorf("%s: the list has %v, want %q", c.is, got, c.want)
		}
	}
}

// Getting something back from a drive in this PC has to be possible without the internet,
// and at once. restic goes on asking for minutes, and the list waits for all of it.
func TestTheListDoesNotWaitForANetworkThatIsNotThere(t *testing.T) {
	a, _, _ := newPC(t, filepath.Join(t.TempDir(), "repo"))
	network(t, nil)
	if err := a.updateCfg(func(c *config.Config) error {
		c.Repos = append(c.Repos, config.Repo{Name: "box", URL: "rest:http://localhost:1/", Secret: "test-repo"})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	m, start := ownFiles(t, a), time.Now()
	m.relist()
	if took := time.Since(start); took > 20*time.Second {
		t.Errorf("reading the list took %s", took)
	}
	if !m.listed["personal"] || m.failed["box"] != "localhost cannot be looked up" || len(m.failed) != 1 {
		t.Errorf("read are %v, and not %v", m.listed, m.failed)
	}
}

// A drive that is in a drawer is not storage that something is wrong with. The list of
// backups had it in red, and went on having it so with the drive back in its place.
func TestADriveInADrawerIsNoFault(t *testing.T) {
	a, _ := freshPC(t, "Letters")
	for _, name := range []string{"Here", "USB", "Locked"} {
		given(t, a, name, filepath.Join(t.TempDir(), "one"))
	}
	var look driveLook
	came := func(when string, want bool) {
		t.Helper()
		if got := look.changed(settings(t, a)); got != want {
			t.Errorf("%s: storage came or went is %v", when, got)
		}
	}
	came("with everything there", false)
	if l := a.loadSnapshots(); len(l.errors) != 0 {
		t.Errorf("with everything there: %+v", l.errors)
	}

	plugIn := unplug(t, a, "USB")
	if err := a.updateCfg(func(c *config.Config) error {
		c.Repos[slices.IndexFunc(c.Repos, func(r config.Repo) bool { return r.Name == "Locked" })].Secret = "repo-never-given"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	came("with the drive gone", true)
	came("asked once more", false)
	var got []string
	for _, e := range a.loadSnapshots().errors {
		got = append(got, fmt.Sprintf("%s unplugged %v kept %v", e.Repo, e.Unplugged, e.Kept))
	}
	if want := []string{"USB unplugged true kept true", "Locked unplugged false kept true"}; !slices.Equal(got, want) {
		t.Errorf("not read are %q, want %q", got, want)
	}

	plugIn()
	came("with the drive back", true)
	if l := a.loadSnapshots(); len(l.errors) != 1 || l.errors[0].Repo != "Locked" {
		t.Errorf("with the drive back: %+v", l.errors)
	}
}

// A stick that is failing can often still be read when nothing can be written to it any more,
// and an account can lose its right to write. What is there comes back all the same: that is
// when it is needed.
func TestStorageThatCanOnlyBeReadGivesItsFilesBack(t *testing.T) {
	onAnotherDrive(t)
	a, home := freshPC(t, "Letters", "Attic")
	dir := filepath.Join(t.TempDir(), "stick")
	given(t, a, "Stick", dir)
	letters, attic := backUp(t, a, "Letters"), configIDFor(t, a, "Attic")
	moveAway(t, a, attic)
	storagetest.OnlyForReading(t, dir)

	broughtBack(t, a, attic, filepath.Join(home, "Attic", "Attic.txt"))
	if src, _ := settings(t, a).Source(attic); src.Archived {
		t.Error("it is back, and still counts as archived")
	}
	if msg := a.StartBackup(letters); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	if s := runner.snapshot(); !s.Failed || !strings.Contains(s.Message, "may read what is in the storage, but not write there") {
		t.Errorf("a backup to it: %+v", s)
	}
}

// Where nothing could be locked, what is not found may only be moving: another PC may clean up
// there. The folder counted as back without it, and nobody was told in which storage it was.
func TestWhatIsNotFoundWithoutALockMayComeLater(t *testing.T) {
	onAnotherDrive(t)
	a, home := freshPC(t, "Attic")
	dir := filepath.Join(t.TempDir(), "stick")
	given(t, a, "Stick", dir)
	attic := backUp(t, a, "Attic")
	putNoise(t, filepath.Join(home, "Attic"), "film.bin", 300<<10)
	moveAway(t, a, attic)
	packs := films(dir)
	if len(packs) != 1 {
		t.Fatalf("the film is in %q", packs)
	}
	if err := os.Remove(packs[0]); err != nil {
		t.Fatal(err)
	}
	storagetest.OnlyForReading(t, dir)

	broughtBack(t, a, attic, filepath.Join(home, "Attic", "Attic.txt"))
	said := runner.snapshot().Message
	for _, want := range []string{"but not film.bin, which was not found in “Stick”", "Restore it once more later. Until then it stays archived."} {
		if !strings.Contains(said, want) {
			t.Errorf("it says %q, without %q", said, want)
		}
	}
	if src, _ := settings(t, a).Source(attic); !src.Archived {
		t.Error("it counts as back")
	}
	if r := lastOf(t, history.ActionRestore); r.ErrorMessage != "Not everything came back: film.bin was not found in “Stick”." {
		t.Errorf("Activity has %q", r.ErrorMessage)
	}
}

// Home and the list of backups say in words why storage doesn't open. They had what restic
// said, with what ssh had said in it and a line of JSON after it, where Files had a sentence
// about the same storage.
func TestWhyStorageDoesNotOpenIsSaidInWords(t *testing.T) {
	a, _, _ := newPC(t, filepath.Join(t.TempDir(), "repo"))
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	gone := l.Addr().String()
	l.Close()
	if err := a.updateCfg(func(c *config.Config) error {
		c.Repos = append(c.Repos,
			config.Repo{Name: "Empty", URL: t.TempDir(), Secret: "test-repo"},
			config.Repo{Name: "Server", URL: "sftp://me@" + gone + "/spareshelf", Backend: "sftp", Secret: "test-repo"},
			config.Repo{Name: "Quota", URL: t.TempDir(), Secret: "repo-never-given"},
			config.Repo{Name: "USB", URL: `Q:\Spareshelf backups`, Drive: &config.Volume{Serial: "none", Label: "Quota"}})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"Empty":  "The backups there could not be opened. The storage may be unreachable, or its address may be wrong.",
		"Server": "The storage could not be reached. This is usually the network, or the other end being down; a scheduled run tries again by itself.",
		// Their names say nothing about how full they are.
		"Quota": "no stored password for Quota — set it on its row in Settings",
		"USB":   "The drive Quota is not plugged in. Plug it in, and unlock it if it is encrypted.",
	}
	home, list := map[string]string{}, map[string]string{}
	for _, e := range a.loadSnapshots().errors {
		list[e.Repo] = e.Error
	}
	if !maps.Equal(list, want) {
		t.Errorf("the list of backups says\n%q\nwant\n%q", list, want)
	}
	for _, u := range a.buildDashboard(false).Repos {
		if u.Error != "" && u.Needs == "" {
			home[u.Name] = u.Error
		}
	}
	delete(want, "Quota") // Home asks for its password
	if !maps.Equal(home, want) {
		t.Errorf("Home says\n%q\nwant\n%q", home, want)
	}
}

// One of two storages can go without a folder being left without a backup, or without its
// archive. What is only in the one that is to go still keeps it.
func TestRemovingOneOfTwoStorages(t *testing.T) {
	onAnotherDrive(t)
	a, home := freshPC(t, "Letters", "Attic", "Loft")
	given(t, a, "Here", filepath.Join(t.TempDir(), "here"))
	given(t, a, "USB", filepath.Join(t.TempDir(), "usb"))
	letters, attic, loft := configIDFor(t, a, "Letters"), configIDFor(t, a, "Attic"), configIDFor(t, a, "Loft")
	moveAway(t, a, loft)
	goTo(t, a, "Here", "USB")
	moveAway(t, a, attic)
	backUp(t, a, "Letters")
	in, _ := settings(t, a).Source(attic)

	u := a.StorageUse("USB")
	for _, want := range []string{" “Letters” is then backed up to “Here” only.", " “Attic” is archived in “Here” as well, and stays archived there."} {
		if u.Blocker != "" || !strings.Contains(u.Text, want) {
			t.Errorf("before removing the second: %+v\nwant%s", u, want)
		}
	}
	if strings.Contains(u.Text, "Loft") || strings.Contains(u.Text, "damaged") {
		t.Errorf("a folder that has nothing to do with it is told of, or damage that nobody found: %s", u.Text)
	}
	// Then what would be given up is the only sound copy.
	const hurt = " Some of what is stored in “Here” is damaged, so not everything may come back from there."
	spoiled("Here")
	if u := a.StorageUse("USB"); u.Blocker != "" || !strings.Contains(u.Text, "stays archived there."+hurt) {
		t.Errorf("with damage in the one that is left: %+v\nwant%s", u, hurt)
	}
	mended("Here")
	spoiled("USB") // which is the one that goes
	if u := a.StorageUse("USB"); strings.Contains(u.Text, "damaged") {
		t.Errorf("with damage in the one that goes: %+v", u)
	}
	mended("USB")
	if u := a.StorageUse("Here"); !strings.Contains(u.Blocker, "“Loft” is archived in it") || strings.Contains(u.Blocker, "Attic") {
		t.Errorf("before removing the one that Loft is in: %+v", u)
	}

	broughtBack(t, a, loft, filepath.Join(home, "Loft", "Loft.txt"))
	if msg := a.RemoveStorage("Here"); msg != "" {
		t.Fatal(msg)
	}
	cfg := settings(t, a)
	for _, s := range cfg.Sources {
		if to := cfg.Resolve(s).Storages(); !slices.Equal(to, []string{"USB"}) {
			t.Errorf("%s goes to %q now", s.Name, to)
		}
	}
	if s, _ := cfg.Source(attic); !s.Archived || s.ArchiveSnapshot != in.ArchiveIn("USB") || len(s.ArchivedAlso) != 0 {
		t.Errorf("Attic: %+v", s)
	}
	if v := sourceView(t, a, letters); v.NeverRun || v.LastError != "" || len(v.Copies) != 1 {
		t.Errorf("Letters: %+v", v)
	}
	broughtBack(t, a, attic, filepath.Join(home, "Attic", "Attic.txt"))
}

// With one of two storages taken back, the other one is all there is. The question before that
// was removed said that the folders are backed up to the one that was taken back from then on,
// and they were backed up nowhere, whatever other storage there was.
func TestRemovingTheOneThatWasNotTakenBack(t *testing.T) {
	a, _ := freshPC(t, "Letters", "Photos")
	given(t, a, "Mine", filepath.Join(t.TempDir(), "mine"))
	given(t, a, "Cat’s", filepath.Join(t.TempDir(), "cats"))
	goTo(t, a, "Mine", "Cat’s")
	photos := configIDFor(t, a, "Photos")
	if msg := a.SetSourceStorage(photos, []string{"Mine"}); msg != "" {
		t.Fatal(msg)
	}
	if err := a.updateCfg(func(c *config.Config) error {
		i := slices.IndexFunc(c.Repos, func(r config.Repo) bool { return r.Name == "Cat’s" })
		c.Repos[i].LentBy, c.Repos[i].TakenBack = "Cat", &config.TakenBack{}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	goes := func(when string, want ...string) {
		t.Helper()
		cfg := settings(t, a)
		for _, s := range cfg.Sources {
			if to := cfg.Resolve(s).Storages(); !slices.Equal(to, want) {
				t.Errorf("%s: %s goes to %q, want %q", when, s.Name, to, want)
			}
		}
	}

	const nowhere = " “Letters” and “Photos” are then backed up nowhere, until you add other storage."
	if u := a.StorageUse("Mine"); u.Blocker != "" || !strings.Contains(u.Text, nowhere) || strings.Contains(u.Text, "Cat’s") {
		t.Errorf("with nothing else: %+v\nwant%s", u, nowhere)
	}
	given(t, a, "USB", filepath.Join(t.TempDir(), "usb"))
	const there = " “Letters” and “Photos” go to “USB” from the next backup on."
	if u := a.StorageUse("Mine"); u.Blocker != "" || !strings.Contains(u.Text, there) || strings.Contains(u.Text, "Cat’s") {
		t.Errorf("with a third: %+v\nwant%s", u, there)
	}
	if msg := a.RemoveStorage("Mine"); msg != "" {
		t.Fatal(msg)
	}
	goes("with the first removed", "USB")
	backUp(t, a, "Letters")
	if run := lastRun(t); run.Repo != "USB" || !run.Worked() {
		t.Errorf("the next backup: %+v", run)
	}
	if u := a.StorageUse("USB"); !strings.Contains(u.Text, nowhere) {
		t.Errorf("before removing the last one: %+v\nwant%s", u, nowhere)
	}
	if msg := a.RemoveStorage("USB"); msg != "" {
		t.Fatal(msg)
	}
	goes("with the last one removed")
}

// Cat takes back what was one of two places. Nothing is lost, and nothing has to be done at
// once: what was archived comes back from the other, and the folders go on to it. All there
// is to say is that there is a copy fewer.
func TestTheirStorageWasNotTheOnlyOne(t *testing.T) {
	a, home, folder := theirs(t, storage.Terms{}, "Photos", "Films", "Clips")
	given(t, a, "Mine", filepath.Join(t.TempDir(), "mine"))
	goTo(t, a, "Theirs", "Mine")
	if err := a.updateCfg(func(c *config.Config) error {
		i := slices.IndexFunc(c.Sources, func(s config.Source) bool { return s.Name == "Clips" })
		c.Sources[i].AgeOut = &config.AgeOut{Days: 7, Extensions: []string{"mkv"}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	old, month := putFile(t, filepath.Join(home, "Clips"), "old.mkv", 1000), time.Now().AddDate(0, -1, 0)
	if err := os.Chtimes(old, month, month); err != nil {
		t.Fatal(err)
	}
	films := configIDFor(t, a, "Films")
	backUp(t, a, "Photos")
	backUp(t, a, "Clips")
	moveAway(t, a, films)
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatalf("the recording was to be moved: %v", err)
	}
	files.relist()

	saidThere(t, folder, storage.Terms{TakenBack: true})
	emptied(t, folder)
	a.buildDashboard(false) // finds out
	v := a.buildDashboard(true)
	if len(v.Lost) != 1 || len(v.Lost[0].Archived) != 0 || v.Lost[0].Waiting || v.Lost[0].Fewer != 3 || v.NoStorage {
		t.Errorf("Home: %+v", v.Lost)
	}
	for _, p := range v.Protection {
		if p.Overdue || !p.Archived && (p.NeverRun || p.LastGood.IsZero()) || p.Repo != "Mine" {
			t.Errorf("Home has %s as %+v", p.Name, p)
		}
	}
	if says := tells(t, a); says != "all is well" {
		t.Errorf("the monitor: %s", says)
	}
	if s, _ := settings(t, a).Source(films); !s.Archived || !slices.Equal(s.ArchivedIn(), []string{"Mine"}) {
		t.Errorf("Films: %+v", s)
	}
	backUp(t, a, "Photos")
	if run := lastRun(t); run.Repo != "Mine" || !run.Worked() {
		t.Errorf("the next backup: %+v", run)
	}
	if s := sourceView(t, a, films); !s.Archived || !s.CanDelete || s.TakenBack {
		t.Errorf("the row of Films: %+v", s)
	}

	// Storage that is added does not take the place of either by itself.
	given(t, a, "New", filepath.Join(t.TempDir(), "new"))
	if c := settings(t, a).Categories[0]; c.Repo != "Theirs" || !slices.Equal(c.Also, []string{"Mine"}) {
		t.Errorf("with storage added, the category goes to %s and %q", c.Repo, c.Also)
	}
	if msg := a.RemoveStorage("Theirs"); msg != "" {
		t.Fatal(msg)
	}
	if c := settings(t, a).Categories[0]; c.Repo != "Mine" || len(c.Also) != 0 {
		t.Errorf("with theirs removed, the category goes to %s and %q", c.Repo, c.Also)
	}
	broughtBack(t, a, films, filepath.Join(home, "Films", "Films.txt"))
}

// With one of two storages taken back, a folder stands by what it has in the other. The
// monitor went by the first alone: with that one gone it had no more to say of the folder,
// however long the other failed. And with the second gone the folder was behind there for
// good, although nothing can be stored there any more.
func TestTheMonitorOnceOneOfTwoStoragesIsTakenBack(t *testing.T) {
	const day = 24 * time.Hour
	for _, c := range []struct {
		name       string
		first      string        // of the two
		mine       time.Duration // since the last good backup in the storage that is left, 0 for none
		fails      bool          // it has failed there since
		want, tray string
	}{
		{name: "all is well in the other", first: "Theirs", mine: time.Hour, want: "all is well"},
		{name: "and the same in the order that they come in otherwise", first: "Mine", mine: time.Hour, want: "all is well"},
		{name: "it fails in the other", first: "Theirs", mine: 9 * day, fails: true,
			want: "Photos failed 2 times in a row, last at"},
		{name: "it is late in the other", first: "Theirs", mine: 9 * day, want: "Photos has not been backed up for 9 days"},
		{name: "it was never in the other, and what it had is deleted", first: "Theirs", want: "Photos has never been backed up"},
		{name: "nor where it goes second", first: "Mine", want: "Photos has never been backed up"},
	} {
		t.Run(c.name, func(t *testing.T) {
			network(t, nil)
			a, home := freshPC(t, "Photos")
			second := "Mine"
			if c.first == "Mine" {
				second = "Theirs"
			}
			if err := a.updateCfg(func(cfg *config.Config) error {
				cfg.Repos = []config.Repo{
					{Name: "Theirs", URL: filepath.Join(home, "theirs"), LentBy: "Cat", TakenBack: &config.TakenBack{At: time.Now().Add(-8 * day)}},
					{Name: "Mine", URL: filepath.Join(home, "mine")}}
				cfg.Categories[0].Repo, cfg.Categories[0].Also = c.first, []string{second}
				cfg.Sources[0].Schedule = "04:00"
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			files.added("Mine", true) // so it is known what is in there
			ran := func(repo string, ago time.Duration, out history.Outcome) {
				recordRun(history.Run{Started: time.Now().Add(-ago), Action: history.ActionBackup, SourceID: configIDFor(t, a, "Photos"),
					Repo: repo, Outcome: out, ErrorMessage: "boom"})
			}
			if c.mine >= day {
				ran("Mine", c.mine, history.OutcomeSuccess)
			}
			ran("Theirs", 8*day+time.Hour, history.OutcomeSuccess)
			if c.fails {
				ran("Mine", 2*time.Hour, history.OutcomeFailed)
				ran("Mine", time.Hour, history.OutcomeFailed)
			}
			if c.mine > 0 && c.mine < day {
				ran("Mine", c.mine, history.OutcomeSuccess)
			}

			was := beat.started
			beat.started = time.Now().Add(-3 * time.Hour) // or else it waits with whatever is late
			defer func() { beat.started = was }()
			if says := tells(t, a); !strings.Contains(says, c.want) || c.want != "all is well" && !strings.HasPrefix(says, "1 of 1 scheduled folder needs attention\n") {
				t.Errorf("the monitor: %s", says)
			}
		})
	}
}

// Recordings are lost with a storage unless each night's are in another one as well. The
// other can have as many files for other reasons: nights of its own, and one that was
// stored twice since the first time it was not deleted here.
func TestRecordingsThatAreLostWithAStorage(t *testing.T) {
	night := func(files, bytes int64) groupSnap {
		return groupSnap{ID: "a night", Files: files, Bytes: bytes}
	}
	of := func(repo string, nights ...groupSnap) *filesGroup {
		all := groupSnap{Parts: []string{"some"}}
		for _, n := range nights {
			all.Files, all.Bytes = all.Files+n.Files, all.Bytes+n.Bytes
		}
		return &filesGroup{Key: repo + "/aged:src-clips", Name: "Clips — archived recordings", Kind: "aged", Repo: repo,
			Snaps: append([]groupSnap{all}, nights...)}
	}
	a, b, c := night(10, 5000), night(5, 700), night(1, 90)
	cfg := &config.Config{Repos: []config.Repo{{Name: "Theirs"}, {Name: "Mine"}, {Name: "Other"},
		{Name: "Gone", TakenBack: &config.TakenBack{}}}}
	was := files
	files = newFiles(nil)
	defer func() { files = was }()
	for what, w := range map[string]struct {
		groups []*filesGroup
		lost   bool
	}{
		"nowhere else":                  {[]*filesGroup{of("Theirs", a, b)}, true},
		"all of it elsewhere":           {[]*filesGroup{of("Theirs", a, b), of("Mine", b, a)}, false},
		"more of it elsewhere":          {[]*filesGroup{of("Theirs", a), of("Mine", b, a, c)}, false},
		"as many files, and others":     {[]*filesGroup{of("Theirs", a, b), of("Mine", b, b, b)}, true},
		"as many files in one night":    {[]*filesGroup{of("Theirs", a), of("Mine", night(10, 4999))}, true},
		"stored twice in the one":       {[]*filesGroup{of("Theirs", a, a), of("Mine", a)}, false},
		"some of it in each of two":     {[]*filesGroup{of("Theirs", a, b), of("Mine", a), of("Other", b)}, false},
		"the rest is gone as well":      {[]*filesGroup{of("Theirs", a), of("Gone", a)}, true},
		"storage that is not set up":    {[]*filesGroup{of("Theirs", a), of("Unknown", a)}, true},
		"restic did not say how many":   {[]*filesGroup{of("Theirs", night(0, 0)), of("Mine", night(0, 0))}, true},
		"of another folder":             {[]*filesGroup{of("Theirs", a), {Key: "Mine/aged:src-films", Kind: "aged", Repo: "Mine", Snaps: of("Mine", a).Snaps}}, true},
		"nothing was archived in there": {[]*filesGroup{of("Mine", a)}, false},
	} {
		files.groups = w.groups
		if got := archivedAway(cfg, "Theirs"); (len(got) > 0) != w.lost {
			t.Errorf("%s: %q", what, got)
		}
	}
}

// What takes up the room in a folder's backups can be asked of any storage that has them.
func TestAFolderIsAnalysedFromTheStorageThatIsThere(t *testing.T) {
	a, home := freshPC(t, "Work")
	putFile(t, filepath.Join(home, "Work", "Renders"), "big.bin", 100_000)
	given(t, a, "Here", filepath.Join(t.TempDir(), "here"))
	given(t, a, "USB", filepath.Join(t.TempDir(), "usb"))
	goTo(t, a, "Here", "USB")
	work := backUp(t, a, "Work")
	for _, c := range []struct{ away, basis string }{{"", "backup"}, {"Here", "backup"}, {"USB", "disk"}} {
		if c.away != "" { // and it stays away
			unplug(t, a, c.away)
		}
		got := a.AnalyseSource(t.Context(), work)
		if got.Error != "" || got.Basis != c.basis || got.Files != 2 || len(got.Folders) != 1 || got.Folders[0].Name != "Renders" {
			t.Errorf("with %q unplugged too: %+v", c.away, got)
		}
	}
}

// Reading what is in a backup takes a moment from a drive and minutes over the internet, so
// the nearest is asked first, whichever of them the folder goes to first.
func TestAFolderIsAnalysedFromTheNearestStorage(t *testing.T) {
	top := t.TempDir()
	if err := os.Mkdir(filepath.Join(top, "mine"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Before the PC, so that it is there until the PC has stopped reading it.
	newProfile(t)
	port := storagetest.Serve(t, "s3", "--auth-key", "OWN,own-secret", "--no-cleanup", top)
	a, home := freshPC(t, "Work")
	far := storage.Draft{Kind: storage.KindS3, Endpoint: "http://127.0.0.1:" + port, Bucket: "mine", KeyID: "OWN", Secret: "own-secret"}
	if got := a.AddStorage(far, "Bucket", storagePassword, true, ""); got.Error != "" {
		t.Fatalf("%+v", got)
	}
	given(t, a, "USB", filepath.Join(t.TempDir(), "usb"))
	work := backUp(t, a, "Work")
	putFile(t, filepath.Join(home, "Work", "Renders"), "big.bin", 100_000)
	goTo(t, a, "USB")
	backUp(t, a, "Work")
	goTo(t, a, "Bucket")
	goTo(t, a, "Bucket", "USB")
	if to := settings(t, a).Resolve(settings(t, a).Sources[0]).Storages(); !slices.Equal(to, []string{"Bucket", "USB"}) {
		t.Fatalf("it goes to %q", to)
	}
	for _, c := range []struct {
		away  string
		files int64
	}{{"", 2}, {"USB", 1}} { // and what is in the one far away is older
		if c.away != "" {
			unplug(t, a, c.away)
		}
		if got := a.AnalyseSource(t.Context(), work); got.Error != "" || got.Basis != "backup" || got.Files != c.files {
			t.Errorf("with %q unplugged: %+v", c.away, got)
		}
	}
}
