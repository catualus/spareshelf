package coverage

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/online/onlinetest"
	"github.com/catualus/spareshelf/internal/restic"
)

// OneDrive takes files off a PC by itself. One that a backup has must not go from the next one
// because of that, and one that no backup has is not to be downloaded for it.
func TestWhatIsOnlyOnlineIsLeftOutUnlessABackupHasIt(t *testing.T) {
	dir := t.TempDir()
	onlinetest.Folder(t, dir)
	at := func(rel string) string { return filepath.Join(dir, rel) }
	for _, sub := range []string{"Films [1]", "mixed", "node_modules", "over"} {
		onlinetest.FolderIn(t, at(sub))
	}
	for _, f := range []string{`Films [1]\a.mkv`, `Films [1]\b.mkv`, `mixed\new.txt`, `node_modules\x.js`, `over\left.txt`} {
		onlinetest.File(t, at(f), 1000)
	}
	for _, f := range []string{`mixed\here.txt`, `mixed\kept.txt`, `mixed\changed.txt`, `over\there.txt`} {
		if err := os.WriteFile(at(f), []byte("as it was"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	size, changed := map[string]int64{}, map[string]time.Time{}
	for _, f := range []string{`mixed\kept.txt`, `mixed\changed.txt`, `over\there.txt`} {
		info, err := os.Stat(at(f))
		if err != nil {
			t.Fatal(err)
		}
		size[f], changed[f] = info.Size(), info.ModTime()
		onlinetest.TakeOff(t, at(f))
	}
	src := config.Source{Name: "Cloud", Paths: []string{dir}, Excludes: []string{"**/node_modules/**"}, SkipOnline: true}
	now := time.Now()
	// The last one that is whole counts. An archive has nothing in it that is only online.
	whole := &restic.SnapshotSummary{TotalFiles: 9}
	snaps := []restic.Snapshot{
		{ID: "archive", Time: now.Add(5 * time.Hour), Paths: []string{dir}, Summary: whole, Tags: []string{"source=cloud", restic.ArchiveTag}},
		{ID: "empty", Time: now.Add(4 * time.Hour), Paths: []string{dir}, Summary: &restic.SnapshotSummary{}},
		{ID: "partly", Time: now.Add(3 * time.Hour), Paths: []string{dir}, Summary: whole, Tags: []string{restic.PartlyTag}},
		{ID: "elsewhere", Time: now.Add(2 * time.Hour), Paths: []string{dir + " 2"}, Summary: whole},
		{ID: "new", Time: now, Paths: []string{dir}, Summary: whole},
		{ID: "old", Time: now.Add(-time.Hour), Paths: []string{dir}, Summary: whole},
	}
	backups := func() ([]restic.Snapshot, error) { return snaps, nil }
	off, asked := 60*time.Second, []string{}
	has := map[string][]string{"partly": {`mixed\kept.txt`}} // the others have all of them
	stored := func(_ context.Context, id string, of []OnlineFile, do func(OnlineFile)) error {
		asked = append(asked, id)
		if !slices.ContainsFunc(of, func(f OnlineFile) bool {
			return f.Path == restic.TreePath(at(`mixed\kept.txt`)) && f.Size > 0 && !f.Changed.IsZero()
		}) {
			t.Errorf("it was asked about %+v", of)
		}
		for f := range size {
			if some := has[id]; some != nil && !slices.Contains(some, f) {
				continue
			}
			when := changed[f]
			if f == `mixed\changed.txt` {
				when = when.Add(-off)
			}
			do(OnlineFile{Path: restic.TreePath(at(f)), Size: size[f], Changed: when})
		}
		do(OnlineFile{Path: "/C/something/else", Size: 1, Changed: now})
		return nil
	}

	got, err := OnlyOnline(t.Context(), src, src.Paths, backups, stored)
	if err != nil {
		t.Fatal(err)
	}
	var how restic.BackupOptions
	got.Apply(&how)
	want := []string{at(`Films [[]1]\*`), at(`mixed\changed.txt`), at(`mixed\new.txt`), at(`over\left.txt`)}
	slices.Sort(want)
	if !slices.Equal(how.Without, want) || how.NotOnline || how.Parent != "new" {
		t.Errorf("the backup is made with %+v, want without %q", how, want)
	}
	if got.Kept != 2 || got.Files != 5 || got.Dropped != 1 || got.Bytes != 4*1000+int64(len("as it was")) {
		t.Errorf("left out are %+v", got)
	}
	if want := []string{"partly", "new"}; !slices.Equal(asked, want) {
		t.Errorf("asked for were %q, want %q", asked, want)
	}

	// The last backup counts where it has as many, and what only the other one has is said to go.
	has["partly"] = []string{`mixed\kept.txt`, `over\there.txt`}
	if got, err := OnlyOnline(t.Context(), src, src.Paths, backups, stored); err != nil || got.parent != "partly" || got.Kept != 2 || got.Dropped != 1 {
		t.Errorf("with as many in either: %+v, %v", got, err)
	}
	has["partly"], has["new"] = []string{`over\there.txt`, `mixed\changed.txt`}, []string{`mixed\kept.txt`}
	if got, err := OnlyOnline(t.Context(), src, src.Paths, backups, stored); err != nil || got.parent != "partly" || got.Kept != 1 || got.Dropped != 2 {
		t.Errorf("with another one in each: %+v, %v", got, err)
	}
	// For restic a name with other capitals is another one, and it would download the file.
	for what, as := range map[string]func(OnlineFile) OnlineFile{
		"with other capitals": func(f OnlineFile) OnlineFile {
			f.Path = strings.Replace(f.Path, "/mixed/", "/Mixed/", 1)
			return f
		},
		"by its name only": func(f OnlineFile) OnlineFile { return OnlineFile{Path: f.Path, Loosely: true} },
	} {
		got, err := OnlyOnline(t.Context(), src, src.Paths, backups, func(ctx context.Context, id string, of []OnlineFile, do func(OnlineFile)) error {
			for _, f := range of {
				if f.Path == restic.TreePath(at(`mixed\kept.txt`)) {
					do(as(f))
				}
			}
			return nil
		})
		if err != nil || got.Kept != 0 || got.parent != "" || got.Dropped != 1 || got.Files != 7 {
			t.Errorf("one that a backup has %s: %+v, %v", what, got, err)
		}
	}
	has = map[string][]string{"partly": {}}

	// restic goes by all of the time and not only by the second, and would download it.
	off = 100 * time.Nanosecond
	if again, err := OnlyOnline(t.Context(), src, src.Paths, backups, stored); err != nil || !slices.Equal(again.left, want) || again.Kept != 2 {
		t.Errorf("with one that is not of the same time to the last digit: %+v, %v", again, err)
	}
	// With no whole one of all of it there is only the last one, and one that has nothing in it or
	// is an archive counts only where there is no other.
	all := snaps
	for _, x := range []struct {
		from, parent string
		snaps        []restic.Snapshot
	}{{"elsewhere", "elsewhere", all[3:4]}, {"partly", "", all[:3]}, {"archive", "archive", all[:2]}, {"new", "new", all[4:]}, {"elsewhere new", "elsewhere", all[3:]}} {
		asked, snaps = nil, x.snaps
		if got, err := OnlyOnline(t.Context(), src, src.Paths, backups, stored); err != nil || got.parent != x.parent || strings.Join(asked, " ") != x.from {
			t.Errorf("of %d backups: %+v, %v, asked for %q", len(x.snaps), got, err, asked)
		}
	}
	asked, snaps = nil, append(slices.Clone(all), restic.Snapshot{ID: "files", Time: now.Add(-time.Minute), Paths: []string{at(`Films [1]\a.mkv`), at("mixed")}, Summary: whole})

	// A file that is a path of its own is left out alone, and not with what is beside it.
	alone, err := OnlyOnline(t.Context(), src, []string{at(`Films [1]\a.mkv`), at("mixed")}, backups, stored)
	if err != nil || !slices.Contains(alone.left, at(`Films [[]1]\a.mkv`)) || slices.Contains(alone.left, at(`Films [[]1]\*`)) {
		t.Errorf("one file by itself is left out with %q, %v", alone.left, err)
	}

	// There is nothing to keep while there is no backup, and restic knows them by itself.
	snaps = nil
	first, err := OnlyOnline(t.Context(), src, src.Paths, backups, stored)
	how = restic.BackupOptions{}
	first.Apply(&how)
	if err != nil || !how.NotOnline || len(how.Without) != 0 || how.Parent != "" || first.Files != 7 {
		t.Errorf("the first backup is made with %+v, %+v, %v", how, first, err)
	}

	// Whether a backup has them is not known: then there is no new one without them.
	cut := errors.New("cut off")
	if _, err := OnlyOnline(t.Context(), src, src.Paths, func() ([]restic.Snapshot, error) { return nil, cut }, stored); !errors.Is(err, cut) {
		t.Errorf("without an answer from the storage: %v", err)
	}

	none := func() ([]restic.Snapshot, error) { t.Error("the storage was asked"); return nil, nil }
	src.SkipOnline = false
	if got, err := OnlyOnline(t.Context(), src, src.Paths, none, stored); err != nil || got.Files != 0 {
		t.Errorf("a folder that leaves out nothing: %+v, %v", got, err)
	}
	src.SkipOnline = true
	plain := t.TempDir()
	write(t, filepath.Join(plain, "here.txt"))
	if got, err := OnlyOnline(t.Context(), src, []string{plain}, none, stored); err != nil || got.Files != 0 {
		t.Errorf("a folder with nothing of the kind in it: %+v, %v", got, err)
	}
}

func TestAFolderThatIsOnlyOnline(t *testing.T) {
	dir := t.TempDir()
	onlinetest.Folder(t, dir)
	onlinetest.File(t, filepath.Join(dir, "film.mkv"), 1000)
	src := config.Source{Name: "Films", Paths: []string{dir}, Excludes: config.DefaultExcludes(), SkipOnline: true}
	if got := NothingStored(src, src.Paths, nil, Missed{}); !strings.Contains(got, "everything in it is only online") {
		t.Errorf("nothing was stored: %q", got)
	}
	if HasMore(t.Context(), src.Paths, src.LeftOut()) || !HasMore(t.Context(), src.Paths, src.Excludes) {
		t.Error("whether there is more in it does not go by what it leaves out")
	}
	write(t, filepath.Join(dir, "here.txt"))
	if got := NothingStored(src, src.Paths, nil, Missed{}); got == "" || strings.Contains(got, "online") {
		t.Errorf("with a file that is here: %q", got)
	}
	if !HasMore(t.Context(), src.Paths, src.LeftOut()) {
		t.Error("the file that is here is not seen")
	}
}
