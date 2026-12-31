package main

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/restic"
)

// limitedTo saves the settings page with this limit for uploads on it.
func limitedTo(t *testing.T, a *App, mbit int) {
	t.Helper()
	s := a.Settings().Settings
	s.UploadLimit = mbit
	if msg := a.SaveSettings(s); msg != "" {
		t.Fatal(msg)
	}
}

// With a limit for uploads one large backup after the other goes over the internet. Two would
// have half of it each, and be done no sooner. What goes somewhere else has nothing to do with it.
func TestWithALimitTheUploadsTakeTurns(t *testing.T) {
	w := byHand(t)
	w.begin("backup", "Videos", theInternet, false)
	w.begin("backup", "Pictures", theInternet, false)
	w.begin("backup", "Films", "usb", false)
	w.now("Videos", "Films")
	if why := w.inTheWay(theInternet); why != "the backup of Videos" {
		t.Errorf("Pictures waits for %q", why)
	}
	if w.backupLaneFree(theInternet, false) || !w.backupLaneFree(theInternet, true) {
		t.Error("there is no place left, except for one that is soon done")
	}
	w.begin("backup", "Letters", theInternet, true)
	w.begin("backup", "Diary", theInternet, true)
	w.begin("backup", "Mail", "nas", false)
	w.now("Videos", "Films", "Letters+", "Mail")
	w.done("Letters")
	w.now("Videos", "Films", "Diary+", "Mail")
	w.done("Videos")
	w.now("Pictures", "Films", "Diary+", "Mail")
	w.done("Pictures", "Films", "Diary", "Mail")
	waitUntil(t, "the queue to drain", func() bool { return !w.busy() })
}

// The limit is changed while some backups are on their way and others wait. It was only looked
// at when one was put into the queue, and those that waited went by what had been.
func TestTheLimitIsChangedWhileBackupsAreSent(t *testing.T) {
	a, _ := freshPC(t, "Photos")
	network(t, nil)
	w := byHand(t)
	if err := a.updateCfg(func(c *config.Config) error {
		c.Repos = append(c.Repos,
			config.Repo{Name: "to box", URL: "rest:http://localhost:1/", Kept: config.KeptAway, Secret: "test-repo"},
			config.Repo{Name: "to usb", URL: `E:\backups`, Kept: config.KeptAway, Secret: "test-repo"})
		c.Categories[0].Repo = "to box"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	waitsFor := func(want string) {
		t.Helper()
		waitUntil(t, "the next one to wait for "+want, func() bool { return w.inTheWay(theInternet) == want })
	}
	sent := func(want ...string) {
		t.Helper()
		if got := a.BeingSent(); !slices.Equal(got, want) {
			t.Errorf("being sent over the internet: %q, want %q", got, want)
		}
	}

	sent()
	for _, name := range []string{"Videos", "Pictures", "Music", "Letters"} {
		w.begin("backup", name, "box", false)
	}
	w.begin("backup", "Films", "usb", false)
	w.now("Videos", "Pictures", "Films")
	sent("Videos", "Pictures")
	limitedTo(t, a, 20)
	waitsFor("the backups of Videos and Pictures")
	w.done("Videos")
	waitsFor("the backup of Pictures")
	w.done("Pictures")
	waitsFor("the backup of Music")
	w.now("Music", "Films")
	w.done("Films")
	w.now("Music")

	// It is lifted, and there is room for another at once.
	limitedTo(t, a, 0)
	w.now("Music", "Letters")

	// So there is if the storage turns out to be at home.
	limitedTo(t, a, 20)
	w.begin("backup", "Diary", theInternet, false)
	r, _ := settings(t, a).Repo("to box")
	if to := wayTo(settings(t, a), r); to != theInternet {
		t.Errorf("the way to it is %q", to)
	}
	w.done("Letters")
	waitsFor("the backup of Music")
	if err := a.updateCfg(func(c *config.Config) error {
		c.Repos = append(c.Repos, config.Repo{Name: "to the internet", URL: "rest:http://localhost:1/", Secret: "test-repo"})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	sent("Music")
	for _, name := range []string{"to box", "to the internet"} {
		if msg := a.SetStorageKept(name, config.KeptHome); msg != "" {
			t.Fatal(msg)
		}
	}
	w.now("Music", "Diary")
	sent()

	// A folder that is archived is sent once more before it is deleted here.
	w.done("Music", "Diary")
	waitUntil(t, "the queue to drain", func() bool { return !w.busy() })
	if msg := a.SetStorageKept("to box", config.KeptAway); msg != "" {
		t.Fatal(msg)
	}
	id := configIDFor(t, a, "Photos")
	for kind, want := range map[string][]string{"archive": {"Photos"}, "restore": nil, "check": nil} {
		w.begin(kind, id, "", false)
		w.now(id)
		sent(want...)
		w.done(id)
		waitUntil(t, "it to end", func() bool { return !w.busy() })
	}
}

// How much each of them gets, and what restic is told in the end.
func TestWhatTheLimitForUploadsIs(t *testing.T) {
	for _, c := range []struct{ limit, large, short int64 }{
		{0, 0, 0}, {125_000, 100_000, 25_000}, {2_500_000, 2_000_000, 500_000},
	} {
		if large, short := shareOf(c.limit, false), shareOf(c.limit, true); large != c.large || short != c.short {
			t.Errorf("of %d a large backup gets %d, and a short one beside it %d", c.limit, large, short)
		}
	}
	for upload, want := range map[int64]string{0: "5G", 125_000: "429M", 1_250_000: "4291M", 2_500_000: "5G"} {
		if got := repackAtMost(&restic.Repo{Upload: upload}); got != want {
			t.Errorf("at %d bytes a second a cleanup packs %s anew, want %s", upload, got, want)
		}
	}

	onAnotherDrive(t)
	a, home := freshPC(t, "Photos", "Letters")
	at := filepath.Join(t.TempDir(), "at a friend's")
	if err := os.Mkdir(at, 0o755); err != nil {
		t.Fatal(err)
	}
	given(t, a, "Friend", overShare(t, at))
	given(t, a, "Here", filepath.Join(home, "here"))
	if msg := a.SetStorageKept("Friend", config.KeptAway); msg != "" {
		t.Fatal(msg)
	}
	goTo(t, a, "Friend", "Here")
	real := settings(t, a).ResticBinary
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	notes := filepath.Join(t.TempDir(), "asked.txt")
	t.Setenv(resticAsked, notes)
	t.Setenv(resticReal, real)
	if err := a.updateCfg(func(c *config.Config) error { c.ResticBinary = self; return nil }); err != nil {
		t.Fatal(err)
	}

	limit := regexp.MustCompile(`--limit-upload (\d+)`)
	// asks is what restic was asked for since the last time: the command, the storage, the limit.
	asks := func(command string) (got []string) {
		t.Helper()
		data, err := os.ReadFile(notes)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(notes); err != nil {
			t.Fatal(err)
		}
		for line := range strings.Lines(string(data)) {
			if !strings.Contains(line, " "+command+" ") {
				continue
			}
			what := "Here"
			if strings.Contains(line, "localhost") {
				what = "Friend"
			}
			if m := limit.FindStringSubmatch(line); m != nil {
				what += " " + m[1]
			}
			got = append(got, what)
		}
		slices.Sort(got)
		return got
	}
	for _, c := range []struct {
		mbit, saved int
		want        []string
	}{
		{0, 0, []string{"Friend", "Here"}},
		{8, 8, []string{"Friend 781", "Here"}}, // four fifths of a million bytes a second
		{99_999, 10_000, []string{"Friend 976562", "Here"}},
		{-3, 0, []string{"Friend", "Here"}},
	} {
		limitedTo(t, a, c.mbit)
		if got := settings(t, a).Settings.UploadLimit; got != c.saved {
			t.Errorf("%d Mbit/s is saved as %d", c.mbit, got)
		}
		putFile(t, home, "Photos/new.jpg", 1000+c.saved)
		backUp(t, a, "Photos")
		if got := asks("backup"); !slices.Equal(got, c.want) {
			t.Errorf("at %d Mbit/s: %q, want %q", c.mbit, got, c.want)
		}
	}

	over := map[string]bool{}
	for _, s := range a.Settings().Storage {
		over[s.Name] = s.OverInternet
	}
	if !over["Friend"] || over["Here"] {
		t.Errorf("the limit counts for %v", over)
	}

	// What runs alone has all of it.
	limitedTo(t, a, 8)
	if msg := a.StartArchiveSource(configIDFor(t, a, "Letters"), nil); msg != "" {
		t.Fatal(msg)
	}
	idle(t, runner)
	if s := runner.snapshot(); s.Failed {
		t.Fatal(s.Message)
	}
	if got := asks("backup"); !slices.Equal(got, []string{"Friend 976", "Here"}) {
		t.Errorf("a folder that is archived: %q", got)
	}
}
