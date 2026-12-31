package report

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/history"
	"github.com/catualus/spareshelf/internal/secrets"
	"github.com/catualus/spareshelf/internal/storage"
)

// hermetic points history and secrets at an empty folder, so Build reads
// nothing of the machine it runs on.
func hermetic(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("APPDATA", dir)
	t.Setenv("LOCALAPPDATA", dir)
}

func TestOfflineBuildServesRememberedFigures(t *testing.T) {
	hermetic(t)
	cfg := &config.Config{Repos: []config.Repo{
		{Name: "personal", URL: "rclone:", Host: "box"},
		{Name: "new", URL: "sftp:box:new", Host: "box"},
		{Name: "elsewhere", URL: "sftp:other:x", External: true},
	}}
	at := time.Date(2026, 12, 16, 11, 0, 0, 0, time.UTC)
	last := &Storage{
		Host: HostUsage{Host: "box", UsedBytes: 120, TotalBytes: 1000, Available: true, MeasuredAt: at},
		Repos: []RepoUsage{
			{Name: "personal", Bytes: 100, Snapshots: 7, Reachable: true, MeasuredAt: at},
			// Never measured: nothing to fall back on.
			{Name: "new", Bytes: 5},
		},
	}

	d := Build(context.Background(), cfg, Options{Last: last, Offline: true})

	if len(d.Repos) != 2 {
		t.Fatalf("repos = %d, want 2: an external repository is not Spareshelf's to report", len(d.Repos))
	}
	p := d.Repos[0]
	if !p.Remembered || p.Reachable || p.Bytes != 100 || p.Snapshots != 7 || !p.MeasuredAt.Equal(at) {
		t.Errorf("personal = %+v, want the remembered 100 bytes from %v", p, at)
	}
	n := d.Repos[1]
	if n.Remembered || n.Bytes != 0 || n.Error != "" {
		t.Errorf("new = %+v, want no figure and no error: it was never measured", n)
	}
	if d.StoredBytes != 100 {
		t.Errorf("stored = %d, want 100", d.StoredBytes)
	}
	if !d.Host.Available || !d.Host.Remembered || d.Host.UsedBytes != 120 {
		t.Errorf("host = %+v, want the remembered figure", d.Host)
	}
}

// What keeps a storage from giving its figures decides what Home offers: to
// wait for the drive, to give the password, or to try again.
func TestWhatAStorageWaitsForIsTold(t *testing.T) {
	hermetic(t)
	cfg := &config.Config{Repos: []config.Repo{
		{Name: "BACKUP", URL: `Q:\Spareshelf backups`, Drive: &config.Volume{Serial: "no such drive", Label: "BACKUP"}},
		{Name: "folder", URL: t.TempDir(), Secret: "folder"},
		{Name: "bucket", URL: "s3:https://s3.example.invalid/backups", Secret: "bucket", Account: "KEY-ID"},
		{Name: "server", URL: "sftp://me@server.example.invalid:22/spareshelf", Secret: "server", Account: "me"},
		{Name: "theirs", URL: t.TempDir(), Secret: "theirs", LentBy: "Ann", LimitBytes: 500, Stopped: true},
	}}
	at := time.Date(2026, 12, 16, 11, 0, 0, 0, time.UTC)
	last := &Storage{Repos: []RepoUsage{
		{Name: "BACKUP", Bytes: 100, FreeBytes: 40, TotalBytes: 200, Reachable: true, MeasuredAt: at},
		{Name: "theirs", Bytes: 100, LentBy: "Ann", LimitBytes: 300, Reachable: true, MeasuredAt: at},
	}}

	began := time.Now()
	d := Build(context.Background(), cfg, Options{Last: last})

	want := []RepoUsage{
		{Name: "BACKUP", Absent: "the drive BACKUP"},
		{Name: "folder", Needs: "password"},
		{Name: "bucket", Needs: "secret access key"},
		{Name: "server", Needs: "sign-in password"},
		{Name: "theirs", Needs: "password"},
	}
	if len(d.Repos) != len(want) {
		t.Fatalf("%d storages, want %d", len(d.Repos), len(want))
	}
	for i, w := range want {
		u := d.Repos[i]
		if u.Name != w.Name || u.Absent != w.Absent || u.Needs != w.Needs || u.Reachable || u.NotFound || u.Error == "" {
			t.Errorf("%s: absent %q, needs %q, reachable %v, error %q; want absent %q, needs %q",
				u.Name, u.Absent, u.Needs, u.Reachable, u.Error, w.Absent, w.Needs)
		}
		if u.FailedAt.Before(began) {
			t.Errorf("%s: that was found out at %v, and not since %v", u.Name, u.FailedAt, began)
		}
	}
	// Unplugged, it still says how full it was.
	if u := d.Repos[0]; !u.Remembered || u.Bytes != 100 || u.FreeBytes != 40 || u.TotalBytes != 200 {
		t.Errorf("%+v, want what it held on 16 December", u)
	}
	// What its owner said last is in the settings, and may have come since: that there is more
	// room, and that it is stopped.
	if u := d.Repos[4]; !u.Remembered || u.Bytes != 100 || u.LimitBytes != 500 || !u.Stopped {
		t.Errorf("%+v, want what Ann said last", u)
	}
}

// A NAS that nobody answers at may have another name by now, and backups that aren't in their
// folder may have been moved. Of storage that is there and won't let anybody in, Home doesn't
// say so.
func TestStorageThatMayBeSomewhereElse(t *testing.T) {
	hermetic(t)
	for _, x := range []struct {
		says string
		is   bool
	}{
		{`unable to open config file: stat \\nas\backups\config: The network path was not found.`, true},
		{"unable to open repository at sftp:me@box:/spareshelf: unable to start the sftp session, error: EOF: subprocess ssh: " +
			"ssh: Could not resolve hostname box: No such host is known.", true},
		{"subprocess ssh: ssh: connect to host box port 22: Connection refused", true},
		{"Fatal: repository does not exist: unable to open config file: Is there a repository at the following location?", true},
		{"subprocess ssh: me@box: Permission denied (publickey,password).", false},
		{"Fatal: wrong password or no key found", false},
		{"repository contains errors: ciphertext verification failed", false},
		{"There is not enough space on the disk.", false},
	} {
		u := RepoUsage{Name: "Box"}
		u.failed(errors.New(x.says))
		if u.NotFound != x.is || u.Error == "" || u.FailedAt.IsZero() || u.Absent+u.Needs != "" {
			t.Errorf("%s: %+v, want %v", x.says, u, x.is)
		}
	}
}

// Storage that was switched off has just had a backup sent to it. Its figures take a minute to
// read, and Home is not to say all that time that it can't be opened.
func TestStorageThatHasAnsweredSinceCanBeOpened(t *testing.T) {
	hermetic(t)
	log, err := history.Default()
	if err != nil {
		t.Fatal(err)
	}
	failed := time.Now().Add(-time.Hour)
	for _, x := range []struct {
		name string
		run  history.Run // ends two minutes after it began
		says bool        // that it can't be opened
	}{
		{"backed up to since", history.Run{Action: history.ActionBackup, Outcome: history.OutcomeSuccess, Started: failed}, false},
		{"but for a locked file", history.Run{Action: history.ActionBackup, Outcome: history.OutcomePartial, Started: failed}, false},
		{"begun before", history.Run{Action: history.ActionPrune, Outcome: history.OutcomeSuccess, Started: failed.Add(-time.Minute)}, false},
		{"read, and damaged", history.Run{Action: history.ActionCheck, Outcome: history.OutcomeFailed, Damaged: true, Started: failed}, false},
		{"over by then", history.Run{Action: history.ActionBackup, Outcome: history.OutcomeSuccess, Started: failed.Add(-3 * time.Minute)}, true},
		{"tried in vain", history.Run{Action: history.ActionBackup, Outcome: history.OutcomeFailed, Started: failed}, true},
		{"not asked, as nothing had changed", history.Run{Action: history.ActionBackup, Outcome: history.OutcomeSuccess, Unchanged: true, Started: failed}, true},
	} {
		x.run.Repo, x.run.Duration = x.name, 2*time.Minute
		if err := log.Append(x.run); err != nil {
			t.Fatal(err)
		}
		was := []RepoUsage{
			{Name: x.name, Bytes: 100, Remembered: true, Error: "It gave no answer.", Absent: "the drive BACKUP", Needs: "password", NotFound: true, FailedAt: failed},
			{Name: "another", Error: "It gave no answer.", FailedAt: failed},
		}
		d := Dashboard{Repos: was}
		d.FromHistory(&config.Config{}, nil)
		u := d.Repos[0]
		if (u.Error != "") != x.says || (u.Absent != "") != x.says || (u.Needs != "") != x.says || u.NotFound != x.says || u.Bytes != 100 || !u.Remembered {
			t.Errorf("%s: %+v", x.name, u)
		}
		if d.Repos[1].Error == "" {
			t.Errorf("%s: that says nothing about another storage", x.name)
		}
		if was[0].Error == "" {
			t.Errorf("%s: what Home is showing was changed under it", x.name)
		}
	}
}

// A drive says itself how full it is. A server that is asked for that by name
// has the figure for all that is on it, and not the drive.
func TestAFolderTellsHowFullItsDriveIs(t *testing.T) {
	bin := filepath.Join(os.Getenv("LOCALAPPDATA"), "Microsoft", "WinGet", "Links", "restic.exe")
	if _, err := os.Stat(bin); err != nil {
		t.Skip("restic not installed")
	}
	hermetic(t)
	store, err := secrets.DefaultStore()
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Set("folder", "test"); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "repo")
	cfg := &config.Config{ResticBinary: bin, Repos: []config.Repo{
		{Name: "folder", URL: dir, Backend: "local", Secret: "folder"},
		{Name: "of a server", URL: dir, Backend: "local", Secret: "folder", Host: "box.example.invalid"},
	}}
	repo, err := storage.Open(cfg, cfg.Repos[0])
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
	for i, r := range cfg.Repos {
		var u RepoUsage
		if err := measure(t.Context(), cfg, r, &u); err != nil || !u.Reachable || u.MeasuredAt.IsZero() {
			t.Errorf("%s: %+v, %v", r.Name, u, err)
		}
		if told := u.FreeBytes > 0 && u.TotalBytes >= u.FreeBytes; told != (i == 0) {
			t.Errorf("%s: %d bytes free of %d", r.Name, u.FreeBytes, u.TotalBytes)
		}
	}
}

func TestRememberedHostMustBeTheSameHost(t *testing.T) {
	hermetic(t)
	cfg := &config.Config{Repos: []config.Repo{{Name: "personal", Host: "newbox"}}}
	last := &Storage{Host: HostUsage{Host: "oldbox", Available: true, UsedBytes: 1, MeasuredAt: time.Now()}}

	d := Build(context.Background(), cfg, Options{Last: last, Offline: true})
	if d.Host.Available {
		t.Errorf("host = %+v: a figure for another box is not this box's", d.Host)
	}
}
