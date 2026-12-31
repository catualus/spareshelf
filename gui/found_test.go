package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/health"
	"github.com/catualus/spareshelf/internal/history"
	"github.com/catualus/spareshelf/internal/report"
	"github.com/catualus/spareshelf/internal/storage"
)

// A PC that takes the place of one that is gone has its settings, and none of its folders or
// of its history. Home and the monitor said that not one of the folders had ever been backed
// up, to somebody who had just lost their PC.
func TestAPCInThePlaceOfAnother(t *testing.T) {
	network(t, nil)
	a, home := freshPC(t, "Letters", "Photos", "New")
	usb := filepath.Join(t.TempDir(), "usb")
	given(t, a, "Here", filepath.Join(t.TempDir(), "here"))
	given(t, a, "USB", usb)
	drivesHere(t, map[string]string{"Here": "X:", "USB": "Y:"})
	goTo(t, a, "Here", "USB")
	if err := a.updateCfg(func(c *config.Config) error {
		for i := range c.Sources {
			c.Sources[i].Schedule = "04:00"
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	ids := []string{backUp(t, a, "Letters"), backUp(t, a, "Photos")}
	logf, err := history.Default()
	if err != nil {
		t.Fatal(err)
	}
	runs, err := logf.Recent(0)
	if err != nil || len(runs) != 4 {
		t.Fatalf("there are %d backups, %v", len(runs), err)
	}

	// From here on it is the other PC.
	for _, gone := range []string{logf.Path, filepath.Join(home, "Letters"), filepath.Join(home, "Photos")} {
		if err := os.RemoveAll(gone); err != nil {
			t.Fatal(err)
		}
	}
	ownFiles(t, a)
	has := func(want string) {
		t.Helper()
		var got []string
		v := a.buildDashboard(true)
		for _, r := range v.Copies {
			got = append(got, r.inWords())
		}
		if s := strings.Join(got, "; "); s != want {
			t.Errorf("Home has %q, want %q", s, want)
		}
		// Home and Folders have a folder of which nobody knows yet for that, and for no other.
		for _, p := range v.Protection {
			row := sourceView(t, a, p.SourceID)
			open := p.NeverRun && slices.ContainsFunc(p.Copies, func(c report.Copy) bool { return c.Unread })
			if p.Unread != open || row.Unread != open {
				t.Errorf("that nothing is known of %s says Home: %v, and Folders: %v", p.Name, p.Unread, row.Unread)
			}
			for i, c := range p.Copies {
				if row.Copies[i].Unread != c.Unread {
					t.Errorf("that nothing is known of %s in %s says Home: %v, and Folders: %v", p.Name, c.Repo, c.Unread, row.Copies[i].Unread)
				}
			}
		}
	}
	monitor := func(want ...string) {
		t.Helper()
		res, _, problems := (&heartbeat{app: a, started: time.Now().Add(-3 * time.Hour)}).assessNow(settings(t, a))
		var got []string
		for _, p := range problems {
			got = append(got, p.text)
		}
		slices.Sort(got)
		if !slices.Equal(got, want) || res != health.Fail {
			t.Errorf("the monitor says, with %v:\n%s\nwant\n%s", res, strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	}
	const notKnown = "It is not known whether %s has been backed up%s, because Spareshelf could not look into %s yet"
	has("Letters, Photos (all missing): 0 [] Here unread USB unread; New: 1 [] Here unread USB unread")
	monitor(fmt.Sprintf(notKnown, "Letters", "", "its storage"), fmt.Sprintf(notKnown, "New", "", "its storage"),
		fmt.Sprintf(notKnown, "Photos", "", "its storage"))

	// One of the two cannot be read yet.
	if err := os.Rename(usb, usb+" away"); err != nil {
		t.Fatal(err)
	}
	listNow(t)
	// Here, both storages are on one disk, and the second is no copy of its own for that.
	has("Letters, Photos (all missing): 1 [Here] USB with Here; New: 1 [] Here none USB unread")
	monitor(fmt.Sprintf(notKnown, "Letters", " to “USB”", "that")+". 1 more folder goes there as well", fmt.Sprintf(notKnown, "New", "", "its storage"))
	if err := os.Rename(usb+" away", usb); err != nil {
		t.Fatal(err)
	}
	listNow(t)
	has("Letters, Photos (all missing): 1 [Here] USB with Here; New: 1 [] Here none USB none")
	monitor("New has never been backed up")

	// They are the backups that the PC before it made, and as large, and this PC made none.
	now, err := logf.Recent(0)
	if err != nil {
		t.Fatal(err)
	}
	of := func(runs []history.Run) (out []string) {
		for _, r := range runs {
			out = append(out, fmt.Sprintln(r.SourceID, r.Repo, r.SnapshotID, r.Files, r.BytesTotal, r.Outcome))
		}
		slices.Sort(out)
		return out
	}
	if !slices.Equal(of(now), of(runs)) {
		t.Errorf("the history has\n%s\nwant\n%s", of(now), of(runs))
	}
	if made, err := logf.Made(); err != nil || len(made) != 0 {
		t.Errorf("this PC is said to have made %v, %v", made, err)
	}
	if first, err := logf.FirstByRepo(); err != nil || time.Since(first["Here"]) > time.Minute || first["Here"].Before(runs[0].Started) {
		t.Errorf("this PC is said to have used it since %v, %v", first, err)
	}
	for _, id := range ids {
		if v := sourceView(t, a, id); v.NeverRun || !v.LastOK || v.Files != 1 || v.Bytes != 100 {
			t.Errorf("Folders has %+v", v)
		}
	}

	// There is nothing more to be written down the next time, nor once it has a newer one.
	listNow(t)
	if again, err := logf.Recent(0); err != nil || len(again) != len(now) {
		t.Errorf("read again, the history has %d backups, %v", len(again), err)
	}
	putFile(t, filepath.Join(home, "Letters"), "new.txt", 10)
	backUp(t, a, "Letters")
	listNow(t)
	if again, err := logf.Recent(0); err != nil || len(again) != len(now)+2 {
		t.Errorf("with a new backup in each of the two, the history has %d, %v", len(again), err)
	}
}

// A backup that is being made is in storage before it is in the history, and one that has been
// deleted is still in a list that was read before. Neither of them is another PC's.
func TestBackupsThatNoOtherPCMade(t *testing.T) {
	a, _ := freshPC(t, "Letters")
	given(t, a, "Here", filepath.Join(t.TempDir(), "here"))
	letters := backUp(t, a, "Letters")
	listNow(t)
	files.mu.Lock()
	g := *files.groups[0]
	asked := files.asked["Here"]
	files.mu.Unlock()
	listed := map[string]contents{"Here": newContents(asked, []*filesGroup{&g})}
	logf, err := history.Default()
	if err != nil {
		t.Fatal(err)
	}
	has := func(when string, want int) {
		t.Helper()
		a.takeIn(listed)
		runs, err := logf.Recent(0)
		if err != nil {
			t.Fatal(err)
		}
		if n := len(slices.DeleteFunc(runs, func(r history.Run) bool { return r.Action != history.ActionBackup })); n != want {
			t.Errorf("%s, the history has %d backups, want %d", when, n, want)
		}
	}
	has("as it is", 1)
	deleted(t, a, letters, "Here")
	has("with all of it deleted", 1)

	for _, kind := range []string{"backup", "archive"} {
		let := make(chan struct{})
		if msg := runner.add(queued{QueuedJob: QueuedJob{Kind: kind, Target: "Letters", TargetID: letters, Repo: "Here"},
			run: func(ctx context.Context) {
				<-let
				runner.finish(ctx, false, "")
			}}); msg != "" {
			t.Fatal(msg)
		}
		if err := os.Remove(logf.Path); err != nil {
			t.Fatal(err)
		}
		has("on another PC, while a job makes one ("+kind+")", 0)
		close(let)
		idle(t, runner)
		has("and once that is over ("+kind+")", 1)
	}

	// The newest one can be of a day when nothing could be stored, and an older one of a
	// folder that was somewhere else. The one that counts is between them.
	if err := os.Remove(logf.Path); err != nil {
		t.Fatal(err)
	}
	good := g.Snaps[0]
	empty, other := good, good
	empty.ID, empty.Empty, empty.Files, empty.Bytes = "empty", true, 0, 0
	other.ID, other.Paths = "other", []string{filepath.Join(t.TempDir(), "Letters")}
	g.Snaps = []groupSnap{empty, other}
	listed["Here"] = newContents(asked, []*filesGroup{&g})
	has("with nothing of the folder in any of them", 0)
	g.Snaps = []groupSnap{empty, good, other}
	listed["Here"] = newContents(asked, []*filesGroup{&g})
	has("with a good one among them", 1)
	if r := backupsKnown(t)[0]; r.SnapshotID != good.ID || r.Files != 1 {
		t.Errorf("the one that counts is %+v", r)
	}
}

// The last backup that the history has of a folder has to be the last one that is in storage,
// whoever made or deleted any. Each of these is read twice, the second time an hour later. By
// then there is nothing more to be written down, or it would be at every reading.
func TestTheHistoryGoesByWhatIsInStorage(t *testing.T) {
	a, home := freshPC(t, "Letters")
	if err := a.updateCfg(func(c *config.Config) error {
		c.Repos = append(c.Repos, config.Repo{Name: "NAS", URL: t.TempDir(), Backend: "local", Secret: "nas"})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	logf, err := history.Default()
	if err != nil {
		t.Fatal(err)
	}
	begin := time.Now().Add(-24 * time.Hour)
	at := func(hour float64) time.Time { return begin.Add(time.Duration(hour * float64(time.Hour))) }
	hour := func(t time.Time) string {
		if t.IsZero() {
			return "none"
		}
		return fmt.Sprintf("%.1f", t.Sub(begin).Hours())
	}
	backup := func(hour float64, id string) history.Run {
		return history.Run{Started: at(hour), Action: history.ActionBackup, Outcome: history.OutcomeSuccess, SnapshotID: id}
	}
	unchanged := func(hour float64, id string) history.Run {
		r := backup(hour, id)
		r.Unchanged = true
		return r
	}
	deletion := func(hour float64, r history.Run) history.Run {
		r.Started, r.Action, r.Outcome = at(hour), history.ActionDelete, cmp.Or(r.Outcome, history.OutcomeSuccess)
		return r
	}
	id := configIDFor(t, a, "Letters")
	const asked = 10 // and once more an hour later
	long := backup(9.9, "b")
	long.Duration = time.Hour / 2
	nowhere, noID, wrongClock := backup(1, "a"), backup(1, ""), backup(400, "b")
	nowhere.Repo = "-"
	cutOff := deletion(3, history.Run{Outcome: history.OutcomeCancelled})
	old, letters := filepath.Join(t.TempDir(), "Letters"), filepath.Join(home, "Letters")
	in := func(hour float64, id string) groupSnap {
		return groupSnap{ID: id, Time: at(hour), Paths: []string{letters}, Files: 1, Bytes: 100}
	}
	empty, before, changed := in(4, "e"), in(4, "o"), in(1, "z")
	empty.Empty, before.Paths, changed.Original = true, []string{old}, "a"

	for _, c := range []struct {
		is     string
		runs   []history.Run
		there  []groupSnap // the newest first
		writes string
		good   string // the last that counts after that
		gone   bool   // the newest were found to be gone
	}{
		{"all as it should be", []history.Run{backup(1, "a"), backup(2, "b")}, []groupSnap{in(2, "b"), in(1, "a")}, "", "b 2.0", false},
		{"nothing at all", nil, nil, "", "", false},
		{"an older one is gone", []history.Run{backup(1, "a"), backup(2, "b")}, []groupSnap{in(2, "b")}, "", "b 2.0", false},
		{"nothing has changed since the last", []history.Run{backup(1, "a"), unchanged(5, "a")}, []groupSnap{in(1, "a")}, "", "a 5.0", false},
		{"somebody took something out of it", []history.Run{backup(1, "a")}, []groupSnap{changed}, "", "a 1.0", false},

		{"the last one is gone", []history.Run{backup(1, "a"), backup(2, "b")}, []groupSnap{in(1, "a")}, "-b, 1.0 left", "a 1.0", true},
		{"and nothing had changed since", []history.Run{backup(1, "a"), backup(2, "b"), unchanged(3, "b")}, []groupSnap{in(1, "a")},
			"-b, 1.0 left", "a 1.0", true},
		{"the last three are", []history.Run{backup(1, "a"), unchanged(2, "a"), backup(3, "b"), backup(4, "c"), backup(5, "d")},
			[]groupSnap{in(1, "a")}, "-d, 2.0 left", "a 2.0", true},
		{"all are", []history.Run{backup(1, "a"), backup(2, "b")}, nil, "-b, none left", "", true},
		{"all but what is no copy of it", []history.Run{backup(1, "a"), backup(2, "b")}, []groupSnap{empty, before}, "-b, none left", "", true},
		{"all, once more", []history.Run{backup(1, "a"), deletion(2, history.Run{Found: at(2), Emptied: true}), backup(3, "b")}, nil,
			"-b, none left", "", true},
		{"which it was is not on record", []history.Run{noID}, nil, "-, none left", "", true},
		{"nor whether it is there", []history.Run{noID}, []groupSnap{in(1, "x")}, "", " 1.0", false},
		{"where it was is not on record", []history.Run{nowhere}, nil, "", "a 1.0", false},

		{"no backup is on record", nil, []groupSnap{in(2, "b"), in(1, "a")}, "+b 2.0", "b 2.0", false},
		{"nor is the one that is left", []history.Run{backup(3, "b")}, []groupSnap{in(2, "x")}, "-b, 2.0 left; +x 2.0", "x 2.0", true},
		{"nor is one between", []history.Run{backup(1, "a"), backup(2, "b"), backup(4, "c")}, []groupSnap{in(3, "x"), in(1, "a")},
			"-c, 3.0 left; +x 3.0", "x 3.0", true},
		{"nor a newer one than what is gone", []history.Run{backup(2, "b")}, []groupSnap{in(3, "x")}, "+x 3.0", "x 3.0", false},
		{"nor a newer one than what is there", []history.Run{backup(2, "b")}, []groupSnap{in(3, "x"), in(2, "b")}, "", "b 2.0", false},

		{"what was gone is back", []history.Run{backup(1, "a"), backup(2, "b"), deletion(3, history.Run{Found: at(3), Left: at(1)})},
			[]groupSnap{in(2, "b"), in(1, "a")}, "+b 2.0", "b 2.0", false},
		{"all of it is", []history.Run{backup(1, "a"), backup(2, "b"), deletion(3, history.Run{Found: at(3), Emptied: true})},
			[]groupSnap{in(2, "b"), in(1, "a")}, "+b 2.0", "b 2.0", false},
		{"some of it is", []history.Run{backup(1, "a"), backup(2, "b"), deletion(3, history.Run{Found: at(3), Emptied: true})},
			[]groupSnap{in(1, "a")}, "+a 1.0", "a 1.0", true},
		{"what was deleted here is back", []history.Run{backup(1, "a"), deletion(3, history.Run{Emptied: true})},
			[]groupSnap{in(1, "a")}, "+a 1.0", "a 1.0", false},
		{"and gone again", []history.Run{backup(1, "a"), deletion(3, history.Run{Emptied: true}),
			{Started: at(1), Found: at(4), Action: history.ActionBackup, Outcome: history.OutcomeSuccess, SnapshotID: "a"}},
			nil, "-a, none left", "", true},

		{"deleted here", []history.Run{backup(1, "a"), backup(2, "b"), deletion(3, history.Run{Left: at(1)})}, []groupSnap{in(1, "a")},
			"", "a 1.0", false},
		{"all of it was, here", []history.Run{backup(1, "a"), deletion(3, history.Run{Emptied: true})}, nil, "", "", false},
		{"a deletion here that was cut off", []history.Run{backup(1, "a"), backup(2, "b"), cutOff}, []groupSnap{in(1, "a")},
			"-b, 1.0 left, here", "a 1.0", false},
		{"that got to all of it", []history.Run{backup(1, "a"), backup(2, "b"), cutOff}, nil, "-b, none left, here", "", false},
		{"that was before the last one", []history.Run{backup(1, "a"), cutOff, backup(4, "b")}, []groupSnap{in(1, "a")},
			"-b, 1.0 left", "a 1.0", true},
		{"an older one was deleted here", []history.Run{backup(1, "a"), backup(2, "b"), deletion(3, history.Run{Left: at(2)})}, nil,
			"-b, none left", "", true},

		{"one that ended after it was asked", []history.Run{backup(1, "a"), long}, []groupSnap{in(9.9, "b"), in(1, "a")}, "", "b 9.9", false},
		{"one that a wrong clock wrote down", []history.Run{backup(1, "a"), wrongClock}, []groupSnap{in(1, "a")}, "", "a 1.0", false},
		{"and there is no other", []history.Run{wrongClock}, []groupSnap{in(1, "a")}, "", "b 400.0", false},
	} {
		if err := os.Remove(logf.Path); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		for _, r := range c.runs {
			r.SourceID, r.Repo = id, cmp.Or(r.Repo, "NAS")
			if r.Repo == "-" {
				r.Repo = ""
			}
			if err := logf.Append(r); err != nil {
				t.Fatal(err)
			}
		}
		read := func(when float64) (writes string, now []history.Run) {
			var groups []*filesGroup
			if len(c.there) > 0 {
				groups = []*filesGroup{{Key: sourceKey("NAS", id), Kind: "source", Repo: "NAS", Snaps: slices.Clone(c.there)}}
			}
			lines := func() []string {
				b, err := os.ReadFile(logf.Path)
				if err != nil && !os.IsNotExist(err) {
					t.Fatal(err)
				}
				return strings.SplitAfter(string(b), "\n")
			}
			had := len(lines()) - 1
			said := a.takeIn(map[string]contents{"NAS": newContents(at(when), groups)})
			var out []string
			for _, line := range lines()[had:] {
				if line == "" {
					continue
				}
				var r history.Run
				if err := json.Unmarshal([]byte(line), &r); err != nil {
					t.Fatal(err)
				}
				switch {
				case r.Action == history.ActionBackup:
					out = append(out, fmt.Sprintf("+%s %s", r.SnapshotID, hour(r.Started)))
				case r.Found.IsZero():
					out = append(out, fmt.Sprintf("-%s, %s left, here", r.SnapshotID, hour(r.Left)))
				default:
					out = append(out, fmt.Sprintf("-%s, %s left", r.SnapshotID, hour(r.Left)))
				}
				if r.Emptied != (r.Action == history.ActionDelete && r.Left.IsZero()) {
					t.Errorf("%s: that nothing is left says %+v", c.is, r)
				}
			}
			if said != (len(out) > 0) {
				t.Errorf("%s: that there is news is %v", c.is, said)
			}
			runs, err := logf.Recent(0)
			if err != nil {
				t.Fatal(err)
			}
			return strings.Join(out, "; "), runs
		}
		got, runs := read(asked)
		if got != c.writes {
			t.Errorf("%s: %q was written down, want %q", c.is, got, c.writes)
		}
		st := history.StandingsBy(runs).In(id, "NAS")
		good := ""
		if !st.Good.Started.IsZero() {
			good = st.Good.SnapshotID + " " + hour(st.Good.Started)
		}
		if good != c.good || st.Vanished() != c.gone {
			t.Errorf("%s: the last one that counts is %q, and the newest are gone: %v, want %q, %v", c.is, good, st.Vanished(), c.good, c.gone)
		}
		if again, _ := read(asked + 1); again != "" {
			t.Errorf("%s: at the next reading %q was written down", c.is, again)
		}
	}
}

// That storage has nothing in it is known as well, also when Spareshelf is started again while
// it cannot be reached. It is not where somebody else's has been opened, until it was read.
func TestStorageWithNothingInItIsKnown(t *testing.T) {
	network(t, nil)
	a, _ := freshPC(t, "Letters")
	given(t, a, "Here", filepath.Join(t.TempDir(), "here"))
	spare := filepath.Join(t.TempDir(), "spare")
	given(t, a, "Spare", spare)
	goTo(t, a, "Here", "Spare")
	know := func(want string) {
		t.Helper()
		var got []string
		for _, r := range settings(t, a).Repos {
			if !unread(settings(t, a), r.Name) {
				got = append(got, r.Name)
			}
		}
		if s := strings.Join(got, " "); s != want {
			t.Errorf("it is known what is in %q, want %q", s, want)
		}
	}
	know("Here Spare") // it has just made them
	backUp(t, a, "Letters")
	if err := a.updateCfg(func(c *config.Config) error { return c.SendCategory(c.Categories[0].ID, []string{"Here"}) }); err != nil {
		t.Fatal(err)
	}
	deleted(t, a, configIDFor(t, a, "Letters"), "Spare")
	listNow(t)

	// Started again.
	begun := func() {
		t.Helper()
		m := ownFiles(t, a)
		var err error
		if m.groups, m.asked, err = loadGroups(); err != nil {
			t.Fatal(err)
		}
	}
	begun()
	know("Here Spare")
	if v := sourceView(t, a, configIDFor(t, a, "Letters")); v.NeverRun || v.Unread {
		t.Errorf("of a folder that is backed up: %+v", v)
	}

	// The same storage opened under another name, which might have been anybody's.
	if msg := a.RemoveStorage("Spare"); msg != "" {
		t.Fatal(msg)
	}
	listing := files.app
	files.app = nil // so that it stays as it is right after
	if got := a.AddStorage(storage.Draft{Kind: storage.KindFolder, Path: spare}, "Spare", storagePassword, false, ""); got.Name != "Spare" {
		t.Fatalf("%+v", got)
	}
	know("Here")
	files.app = listing
	listNow(t)
	know("Here Spare")
	begun()
	know("Here Spare")
}

// Files that are in an archived folder are in no backup, however they got there. Its page
// said that there are none.
func TestAnArchivedFolderWithFilesInIt(t *testing.T) {
	onAnotherDrive(t)
	a, home := freshPC(t, "Letters", "Work")
	given(t, a, "Here", filepath.Join(t.TempDir(), "here"))
	letters, work := backUp(t, a, "Letters"), configIDFor(t, a, "Work")
	if err := a.updateCfg(func(c *config.Config) error {
		c.Sources[0].Excludes = []string{"**/node_modules/**"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	inUse := func(want bool) {
		t.Helper()
		leftovers.Lock()
		clear(leftovers.until)
		leftovers.Unlock()
		if v := sourceView(t, a, letters); v.InUse != want {
			t.Errorf("that there are files in it is said: %v, want %v", v.InUse, want)
		}
		if v := sourceView(t, a, work); v.InUse {
			t.Error("it is said of a folder that is not archived")
		}
	}
	inUse(false)
	moveAway(t, a, letters)
	inUse(false)
	dir := filepath.Join(home, "Letters")
	putFile(t, dir, "Desktop.ini", 10)
	putFile(t, dir, `web\node_modules\a.js`, 10)
	inUse(false)
	saved := putFile(t, dir, "new.txt", 10)
	inUse(true)
	if err := os.Remove(saved); err != nil {
		t.Fatal(err)
	}
	inUse(false)
	broughtBack(t, a, letters, filepath.Join(dir, "Letters.txt"))
	inUse(false)
}
