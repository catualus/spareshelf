package maintenance

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/history"
	"github.com/catualus/spareshelf/internal/restic"
)

// testRepo is an empty repository on this disk, under real restic.
func testRepo(t *testing.T) *restic.Repo {
	t.Helper()
	bin := filepath.Join(os.Getenv("LOCALAPPDATA"), "Microsoft", "WinGet", "Links", "restic.exe")
	if _, err := os.Stat(bin); err != nil {
		t.Skip("restic not installed")
	}
	tmp := t.TempDir()
	repo := &restic.Repo{Binary: bin, URL: filepath.Join(tmp, "repo"), Backend: "local", Connections: 2,
		CacheDir: filepath.Join(tmp, "cache"), Password: restic.StaticPassword("test")}
	if err := repo.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	return repo
}

// made is one backup to make, dated as if it had been made then.
type made struct {
	pc, at, folder string
	tags           []string
}

// goneWell is a record of this PC having made every one of these, whole.
func goneWell(snaps []restic.Snapshot) map[string]history.Outcome {
	out := map[string]history.Outcome{}
	for _, s := range snaps {
		out[s.ID] = history.OutcomeSuccess
	}
	return out
}

// store makes backups in the repository, several at a time, of folders in the
// one it returns.
func store(t *testing.T, repo *restic.Repo, backups []made) string {
	t.Helper()
	root := t.TempDir()
	for _, b := range backups {
		dir := filepath.Join(root, b.folder)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "file.txt"), []byte(b.folder), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var wg sync.WaitGroup
	lanes := make(chan struct{}, 6)
	for _, b := range backups {
		wg.Go(func() {
			lanes <- struct{}{}
			defer func() { <-lanes }()
			args := []string{"backup", "-q", "--no-cache", "--host", b.pc, "--time", b.at}
			for _, tag := range b.tags {
				args = append(args, "--tag", tag)
			}
			cmd := exec.Command(repo.Binary, append(args, filepath.Join(root, b.folder))...)
			cmd.Env = append(os.Environ(), "RESTIC_REPOSITORY="+repo.URL, "RESTIC_PASSWORD=test")
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Errorf("%+v: %v: %s", b, err, out)
			}
		})
	}
	wg.Wait()
	if t.Failed() {
		t.FailNow()
	}
	return root
}

// Two PCs with a folder of the same ID in one repository, a folder that keeps
// a week, one that keeps a copy, one that is archived and one that was
// removed. A cleanup used to give all of it the deepest history any of them
// asked for, the other PC's backups included.
func TestACleanupKeepsWhatEachFolderSays(t *testing.T) {
	t.Parallel()
	repo := testRepo(t)
	var backups []made
	twiceADay := func(pc, folder string, days int, tags ...string) {
		for d := range days {
			for _, hour := range []string{"09", "17"} {
				backups = append(backups, made{pc, fmt.Sprintf("2026-10-%02d %s:00:00", 1+d, hour), folder, tags})
			}
		}
	}
	twiceADay("DESK", "Letters", 4, "source=letters")
	twiceADay("DESK", "Games", 3, "source=games")
	twiceADay("DESK", "Vault", 2, "source=vault")
	twiceADay("DESK", "Gone", 2, "source=gone")
	twiceADay("LAPTOP", "Letters", 2, "source=letters")
	backups = append(backups,
		made{"DESK", "2026-10-02 12:00:00", "Recordings", []string{restic.ArchiveTag, "aged=games"}},
		made{"DESK", "2026-10-02 13:00:00", "Recordings", []string{restic.ArchiveTag, "aged=games"}},
		made{"DESK", "2026-10-02 14:00:00", "By hand", nil},
		made{"DESK", "2026-10-02 15:00:00", "By hand", nil},
	)
	root := store(t, repo, backups)
	at := func(folder string) []string { return []string{filepath.Join(root, folder)} }

	cfg := &config.Config{PC: "desk", // as another program might have spelled it
		Repos: []config.Repo{{Name: "personal"}, {Name: "spare"}},
		Categories: []config.Category{{ID: "documents", Repo: "personal", Priority: config.PriorityNormal,
			Retention: config.Retention{Daily: 3}}},
		Sources: []config.Source{
			{ID: "letters", Category: "documents", Paths: at("Letters")},
			{ID: "games", Category: "documents", Priority: config.PriorityBulk, Paths: at("games")}, // Windows does not mind
			{ID: "vault", Category: "documents", Archived: true, Paths: at("Vault")},
		}}
	if _, err := PolicyFor(cfg, "spare", nil); err == nil {
		t.Error("a repository nothing backs up to has a policy")
	}

	box := &fakeBox{files: map[string]string{authorizedKeys: sample}}
	w := boxWindow(t, box)
	stored := func() []restic.Snapshot {
		snaps, err := repo.Snapshots(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		return snaps
	}
	policy, err := PolicyFor(cfg, "personal", goneWell(stored()))
	if err != nil {
		t.Fatal(err)
	}
	plan := policy.Plan(stored())
	res := Prune(context.Background(), repo, w, plan, "5G", nil)
	if err := res.Err(); err != nil || !res.Closed {
		t.Fatalf("closed %v: %v", res.Closed, err)
	}
	if box.files[authorizedKeys] != sample {
		t.Error("the repository was left writable")
	}

	left := map[string][]string{}
	for _, s := range stored() {
		k := s.Hostname + " " + filepath.Base(s.Paths[0])
		left[k] = append(left[k], s.Time.Format("02 15"))
	}
	for k, want := range map[string]string{
		// The newest of each of its last three days.
		"DESK Letters": "02 17, 03 17, 04 17",
		"DESK Games":   "03 17",
		// None of the rest is this cleanup's to judge.
		"DESK Vault":      "01 09, 01 17, 02 09, 02 17",
		"DESK Gone":       "01 09, 01 17, 02 09, 02 17",
		"DESK Recordings": "02 12, 02 13",
		"DESK By hand":    "02 14, 02 15",
		"LAPTOP Letters":  "01 09, 01 17, 02 09, 02 17",
	} {
		slices.Sort(left[k])
		if got := strings.Join(left[k], ", "); got != want {
			t.Errorf("%s has the backups of %s, want %s", k, got, want)
		}
	}
	if got, want := plan.Folders["letters"], (Tally{Keep: 3, Remove: 5}); got != want {
		t.Errorf("letters: %+v, want %+v", got, want)
	}
	if got, want := plan.Folders["games"], (Tally{Keep: 1, Remove: 5}); got != want {
		t.Errorf("games: %+v, want %+v", got, want)
	}
	if len(plan.Remove) != 10 || plan.Others != 4 || plan.Apart != 12 {
		t.Errorf("%d removed, %d of another PC's and %d apart; want 10, 4 and 12", len(plan.Remove), plan.Others, plan.Apart)
	}

	// Again at once: nothing is left to remove, so nothing is opened.
	asked := len(box.ran)
	plan = policy.Plan(stored())
	res = Prune(context.Background(), repo, w, plan, "5G", nil)
	if err := res.Err(); err != nil || !res.Closed || len(plan.Remove) != 0 {
		t.Errorf("a second cleanup would remove %d more: %v", len(plan.Remove), err)
	}
	if len(box.ran) != asked {
		t.Error("the repository was made writable with nothing to remove")
	}
}

// The policy is worked out here, and has to come out as restic's own would for
// a single folder: that is what the numbers in Settings have always meant.
func TestThinningAgreesWithRestic(t *testing.T) {
	t.Parallel()
	repo := testRepo(t)
	base := time.Date(2026, 12, 20, 21, 30, 0, 0, time.Local)
	var backups []made
	at := func(folder string, ago time.Duration) {
		backups = append(backups, made{"DESK", base.Add(-ago).Format(time.DateTime), folder, []string{"source=letters"}})
	}
	const day = 24 * time.Hour
	for _, hours := range []int{0, 3, 20, 26, 30, 47, 49, 71, 75} {
		at("Letters", time.Duration(hours)*time.Hour)
	}
	for _, days := range []int{4, 5, 6, 7, 9, 11, 14, 17, 21, 24, 29, 33, 41, 55, 60, 80, 95, 130, 170, 230, 290, 380} {
		at("Letters", time.Duration(days)*day)
	}
	// The folder as it was before it was moved.
	for _, days := range []int{400, 401, 420, 431} {
		at("Old place", time.Duration(days)*day)
	}
	root := store(t, repo, backups)
	snaps, err := repo.Snapshots(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// Archives stay, and change nothing about that. The first two are the newest of a day that
	// has backups, the one of today of all there is, and the last is the oldest.
	archived := slices.Clone(snaps)
	for i, ago := range []time.Duration{-time.Hour, 5*day - 2*time.Hour, 390 * day} {
		archived = append(archived, restic.Snapshot{ID: fmt.Sprint("archive ", i), Hostname: "DESK", Time: base.Add(-ago),
			Paths: []string{filepath.Join(root, "Letters")}, Tags: []string{"source=letters", restic.ArchiveTag}})
	}
	keeping := func(keep config.Retention) Policy {
		return Policy{Mine: func(string) bool { return true }, Made: goneWell(archived), Folders: map[string]Folder{"letters": {
			Paths: []string{filepath.Join(root, "Letters"), filepath.Join(root, "Old place")}, Keep: keep}}}
	}

	for _, keep := range []config.Retention{{Daily: 14, Weekly: 8, Monthly: 24}, {Daily: 7, Weekly: 4, Monthly: 12},
		{Daily: 1}, {Weekly: 4}, {Daily: 3, Monthly: 6}, {Monthly: 1}, {Daily: 2, Weekly: 2, Monthly: 2}} {
		cmd := exec.Command(repo.Binary, "forget", "--dry-run", "--no-lock", "--no-cache", "--json",
			"--keep-daily", fmt.Sprint(keep.Daily), "--keep-weekly", fmt.Sprint(keep.Weekly),
			"--keep-monthly", fmt.Sprint(keep.Monthly))
		cmd.Env = append(os.Environ(), "RESTIC_REPOSITORY="+repo.URL, "RESTIC_PASSWORD=test")
		out, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		var groups []struct {
			Remove []restic.Snapshot `json:"remove"`
		}
		if err := json.Unmarshal(out, &groups); err != nil {
			t.Fatal(err)
		}
		var want []string
		for _, g := range groups {
			want = append(want, IDs(g.Remove)...)
		}
		got := IDs(keeping(keep).Plan(snaps).Remove)
		slices.Sort(want)
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("%+v removes %d here and %d by restic's own count", keep, len(got), len(want))
		}
		beside := IDs(keeping(keep).Plan(archived).Remove)
		slices.Sort(beside)
		if !slices.Equal(beside, got) {
			t.Errorf("%+v removes %d with archives among them, and %d without", keep, len(beside), len(got))
		}
	}

	// Nobody having said is not the same as keeping none, and neither is a count
	// that cannot be one. Whoever made them.
	for _, keep := range []config.Retention{{}, {Daily: -1}, {Daily: -1, Weekly: 2, Monthly: 1}} {
		for _, made := range []map[string]history.Outcome{goneWell(snaps), nil} {
			policy := keeping(keep)
			policy.Made = made
			if gone := policy.Plan(snaps).Remove; len(gone) != 0 {
				t.Errorf("%+v removes %d backups", keep, len(gone))
			}
		}
	}
}

// What stands in for a backup has to be as good as it is. Each of these is a
// folder that keeps one a day or only one, and a newest backup that is worse
// than the ones before it, which it used to push out, and with it the folder's
// only good copy.
func TestABackupMakesRoomOnlyForOneAsGood(t *testing.T) {
	now := time.Now()
	type stored struct {
		name  string
		ago   time.Duration
		files int64           // -1 for restic having written down no number
		went  history.Outcome // "" for one this PC has no record of
	}
	const day = 24 * time.Hour
	// The hours of one day. A day less an hour is another day when it is past
	// eleven at night, and this failed then.
	at := func(days, hour int) time.Duration {
		y, m, d := now.AddDate(0, 0, -days).Date()
		return now.Sub(time.Date(y, m, d, hour, 0, 0, 0, time.Local))
	}
	well, partly, failed := history.OutcomeSuccess, history.OutcomePartial, history.OutcomeFailed
	one, week := config.Retention{Daily: 1}, config.Retention{Daily: 7}
	for _, c := range []struct {
		what    string
		keep    config.Retention
		backups []stored
		gone    string
	}{
		{"a new PC's first backup, of a folder with little in it yet", one, []stored{
			{"old PC, last", 9 * day, 5000, ""},
			{"new PC, first", 2 * day, 2, well},
			{"new PC, second", time.Hour, 3, well},
		}, "new PC, first"},
		{"a disk that was failing before the PC was replaced", one, []stored{
			{"old PC, good", 10 * day, 5000, ""},
			{"old PC, half of it unreadable", at(9, 10), 2500, ""},
			{"old PC, half of it unreadable again", at(9, 11), 2500, ""},
			{"new PC", time.Hour, 5000, well},
		}, "old PC, half of it unreadable"},
		{"everything in the folder skipped", one, []stored{
			{"good", 2 * day, 40, well}, {"nothing", day, 0, failed}, {"nothing again", time.Hour, 0, failed},
		}, "nothing"},
		{"a folder that was empty for a while", week, []stored{
			{"good", 30 * day, 40, well}, {"better", 29 * day, 41, well},
			{"empty 1", 9 * day, 0, well}, {"empty 2", 8 * day, 0, well}, {"empty 3", 7 * day, 0, well}, {"empty 4", 6 * day, 0, well},
			{"empty 5", 5 * day, 0, well}, {"empty 6", 4 * day, 0, well}, {"empty 7", 3 * day, 0, well}, {"empty 8", 2 * day, 0, well},
		}, "empty 1"},
		{"a file that is open every time", one, []stored{
			{"good", 5 * day, 40, well}, {"left one out", 2 * day, 39, partly}, {"left one out again", time.Hour, 39, partly},
		}, "left one out"},
		{"a clock that was a year ahead for a day", one, []stored{
			{"good", 2 * day, 40, well}, {"next year", -365 * day, 40, well}, {"today", time.Hour, 41, well},
		}, "good"},
		{"a clock a few minutes ahead, which is no mistake", one, []stored{
			{"good", 2 * day, 40, well}, {"in five minutes", -5 * time.Minute, 41, well},
		}, "good"},
		// restic before 0.17 did not say how many files, which is not none.
		{"backups from an older restic", one, []stored{
			{"older", 2 * day, -1, well}, {"newer", time.Hour, -1, well},
		}, "older"},
	} {
		var snaps []restic.Snapshot
		made := map[string]history.Outcome{}
		for _, b := range c.backups {
			s := restic.Snapshot{ID: b.name, Time: now.Add(-b.ago), Paths: []string{`C:\Letters`}, Tags: []string{"source=letters"}, Hostname: "DESK"}
			if b.files >= 0 {
				s.Summary = &restic.SnapshotSummary{TotalFiles: b.files}
			}
			if b.went != "" {
				made[b.name] = b.went
			}
			snaps = append(snaps, s)
		}
		policy := Policy{Mine: func(string) bool { return true }, Made: made,
			Folders: map[string]Folder{"letters": {Paths: []string{`c:\letters\`}, Keep: c.keep}}}
		plan := policy.Plan(snaps)
		if got := strings.Join(IDs(plan.Remove), ", "); got != c.gone {
			t.Errorf("%s: a cleanup removes %q, want %q", c.what, got, c.gone)
		}
		if want := (Tally{Keep: len(snaps) - 1, Remove: 1}); plan.Folders["letters"] != want {
			t.Errorf("%s: it is counted as %+v, want %+v", c.what, plan.Folders["letters"], want)
		}
	}
}

// A cleanup goes by what a folder is said to keep now, so it is only for what
// the folder still adds to. The rest is what someone removed, moved or put
// there themselves, and was told would stay.
func TestACleanupLeavesWhatAFolderNoLongerAddsTo(t *testing.T) {
	week := func(tag string, paths ...string) (out []restic.Snapshot) {
		for d := range 7 {
			out = append(out, restic.Snapshot{ID: fmt.Sprint(tag, paths, d), Hostname: "DESK", Paths: paths, Tags: []string{tag},
				Time: time.Date(2026, 12, 7+d, 9, 0, 0, 0, time.Local)})
		}
		return out
	}
	cfg := &config.Config{PC: "DESK", Repos: []config.Repo{{Name: "nas"}, {Name: "usb"}},
		Categories: []config.Category{{ID: "c", Repo: "nas", Priority: config.PriorityBulk}, {ID: "elsewhere", Repo: "usb", Priority: config.PriorityBulk}},
		Sources: []config.Source{
			{ID: "letters", Category: "c", Paths: []string{`D:\Letters`}},
			{ID: "photos", Category: "elsewhere", Paths: []string{`C:\Photos`}},
			// A file edited by hand can have two with one ID.
			{ID: "twice", Category: "c", Paths: []string{`C:\One`}, Retention: config.Retention{Daily: 2}},
			{ID: "twice", Category: "c", Paths: []string{`C:\Two`}, Retention: config.Retention{Daily: 3}},
			{ID: "stored", Category: "c", Paths: []string{`C:\Here`}},
			{ID: "stored", Category: "c", Paths: []string{`C:\Away`}, Archived: true},
			// Or one with none.
			{Category: "c", Paths: []string{`C:\Maps`}},
		}}
	for _, c := range []struct {
		what  string
		snaps []restic.Snapshot
		stay  int
	}{
		{"the folder as it is", week("source=letters", `D:\Letters`), 1},
		{"with what a link in it leads to", week("source=letters", `D:\Letters`, `E:\Letters 2019`), 1},
		{"where it was before it moved", week("source=letters", `C:\Letters`), 7},
		{"another folder that had its name first", week("source=letters", `C:\Users\me\Old\Letters`), 7},
		{"a folder below it", week("source=letters", `D:\Letters\2026`), 7},
		{"a folder that goes to other storage now", week("source=photos", `C:\Photos`), 7},
		{"the first of two with one ID", week("source=twice", `C:\One`), 3},
		{"the second", week("source=twice", `C:\Two`), 3},
		{"one of two with one ID, where the other is archived", week("source=stored", `C:\Here`), 7},
		{"made by hand, of a folder that has no ID", week("mine", `C:\Maps`), 7},
	} {
		policy, err := PolicyFor(cfg, "nas", goneWell(c.snaps))
		if err != nil {
			t.Fatal(err)
		}
		plan := policy.Plan(c.snaps)
		if stay := len(c.snaps) - len(plan.Remove); stay != c.stay {
			t.Errorf("%s: %d of 7 stay, want %d", c.what, stay, c.stay)
		}
		if apart := c.stay == 7; apart != (plan.Apart == 7) {
			t.Errorf("%s: %d are counted as left alone", c.what, plan.Apart)
		}
	}
}

// A folder that goes to two storages keeps the same history in both. The second had no
// rule, so nothing in it was ever thinned.
func TestACleanupGoesByAFolderInEachOfItsStorages(t *testing.T) {
	cfg := &config.Config{Repos: []config.Repo{{Name: "server"}, {Name: "drive"}, {Name: "spare"}},
		Categories: []config.Category{{ID: "c", Repo: "server", Also: []string{"drive"}, Retention: config.Retention{Daily: 3}}},
		Sources: []config.Source{
			{ID: "letters", Category: "c", Paths: []string{`D:\Letters`}},
			{ID: "maps", Repo: "drive", Paths: []string{`D:\Maps`}, Retention: config.Retention{Daily: 5}},
			{ID: "old", Category: "c", Paths: []string{`D:\Old`}, Archived: true},
		}}
	for repo, want := range map[string]map[string]int{
		"server": {"letters": 3}, "drive": {"letters": 3, "maps": 5}, "spare": nil,
	} {
		p, err := PolicyFor(cfg, repo, nil)
		got := map[string]int{}
		for id, f := range p.Folders {
			got[id] = f.Keep.Daily
		}
		if !maps.Equal(got, want) || (err != nil) != (want == nil) {
			t.Errorf("%s goes by %v, %v; want %v", repo, got, err, want)
		}
	}
}

// After a delete that did not get through, what is left is looked up in storage
// only when some of it may be gone.
func TestAResultSaysWhetherAnythingMayBeGone(t *testing.T) {
	t.Parallel()
	repo := testRepo(t)
	store(t, repo, []made{{"DESK", "2026-12-01 09:00:00", "Docs", []string{"source=docs"}},
		{"DESK", "2026-12-02 09:00:00", "Docs", []string{"source=docs"}}})
	count := func() []restic.Snapshot {
		t.Helper()
		snaps, err := repo.Snapshots(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return snaps
	}
	ids := IDs(count())
	keys := func() map[string]string { return map[string]string{authorizedKeys: sample} }

	for _, c := range []struct {
		what   string
		w      Window
		stopAt Phase
		began  bool
		fails  bool
		left   int
	}{
		{"with no key to open the storage with", personal(), "", false, true, 2},
		{"cut off while it was opened", boxWindow(t, &fakeBox{files: keys(), cut: true}), "", false, true, 2},
		{"cancelled as they were to go", boxWindow(t, &fakeBox{files: keys()}), PhaseDeleting, true, true, 2},
		{"gone through", boxWindow(t, &fakeBox{files: keys()}), "", true, false, 0},
	} {
		ctx, cancel := context.WithCancel(t.Context())
		res := Delete(ctx, repo, c.w, ids, "0", func(p Phase) {
			if p == c.stopAt {
				cancel()
			}
		})
		cancel()
		if res.Began != c.began || (res.PruneErr != nil) != c.fails || !res.Closed {
			t.Errorf("a delete %s: %+v", c.what, res)
		}
		if n := len(count()); n != c.left {
			t.Errorf("a delete %s leaves %d backups, want %d", c.what, n, c.left)
		}
	}
	if res := Prune(t.Context(), repo, personal(), Plan{}, "0", nil); res.Began || res.Err() != nil {
		t.Errorf("a prune with nothing to remove: %+v", res)
	}
}

// A folder is backed up, archived a little later with no archive tag, as archives
// once were, and backed up again, empty, the same day. A cleanup keeps the oldest
// and the newest of a day, and took the archive between them for a spare, though it
// was the only copy of the folder.
func TestACleanupNeverRemovesTheOnlyCopy(t *testing.T) {
	at := func(clock string, tags ...string) restic.Snapshot {
		when, err := time.Parse(time.DateTime, clock)
		if err != nil {
			t.Fatal(err)
		}
		return restic.Snapshot{ID: clock, Time: when, Paths: []string{`C:\Letters`}, Hostname: "DESK",
			Tags: append(tags, "source=letters")}
	}
	snaps := []restic.Snapshot{at("2026-10-01 12:00:00"), at("2026-10-01 13:00:00"), at("2026-10-01 14:00:00")}
	cfg := &config.Config{PC: "DESK",
		Categories: []config.Category{{ID: "c", Repo: "r", Priority: config.PriorityCritical}},
		Sources: []config.Source{{ID: "letters", Name: "Letters", Category: "c", Paths: []string{`C:\Letters`},
			Archived: true, ArchiveSnapshot: snaps[1].ID}}}
	removes := func() []string {
		policy, err := PolicyFor(cfg, "r", goneWell(snaps))
		if err != nil {
			t.Fatal(err)
		}
		return IDs(policy.Plan(snaps).Remove)
	}
	if gone := removes(); len(gone) != 0 {
		t.Errorf("an archived folder would lose %v", gone)
	}

	// Brought back, it is thinned like any other. The archive made since then
	// carries its tag, and stays between two backups of the same day.
	cfg.Sources[0].Archived = false
	snaps = append(snaps, at("2026-10-02 12:00:00"), at("2026-10-02 13:00:00", restic.ArchiveTag), at("2026-10-02 14:00:00"))
	want := []string{"2026-10-01 13:00:00", "2026-10-02 12:00:00"}
	if gone := removes(); !slices.Equal(gone, want) {
		t.Errorf("a folder on this PC would lose %v, want %v", gone, want)
	}
}
