package main

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/history"
	"github.com/catualus/spareshelf/internal/restic"
	"github.com/catualus/spareshelf/internal/schedule"
)

// serversOwn is storage that a server puts dumps of its database into every night, and
// that is only looked after here.
func serversOwn() config.Repo {
	return config.Repo{Name: "server-db", URL: "sftp:box:server-db", Backend: "sftp", Secret: "server-db", Host: "box",
		External: true, KeepWithin: "14d", SnapshotHost: "server", PruneEveryDays: 10, QuietHours: "01:00-02:00"}
}

// Every way the GUI reaches a repository for a backup — a source, the
// fallback, and the repository handle itself — must refuse an external one.
func TestNoBackupPathReachesAnExternalRepo(t *testing.T) {
	cfg := withStorage("restic")

	// Listed first, so a fallback to "the first repository" would find it.
	cfg.Repos = append([]config.Repo{serversOwn()}, cfg.Repos...)
	if got := cfg.FirstBackupRepo(); got == "server-db" || got == "" {
		t.Errorf("FirstBackupRepo fell back to %q", got)
	}

	// The handle refuses before restic is ever started.
	repo, err := openRepo(cfg, "server-db")
	if err != nil {
		t.Fatal(err)
	}
	if !repo.NoBackup {
		t.Fatal("the server-db handle is not marked NoBackup")
	}
	_, err = repo.Backup(context.Background(), []string{`C:\anything`}, restic.BackupOptions{}, func(restic.Event) {})
	if !errors.Is(err, restic.ErrNoBackup) {
		t.Errorf("a backup into server-db was not refused: %v", err)
	}

	// And Spareshelf's own repositories are unaffected.
	own, err := openRepo(cfg, "personal")
	if err != nil {
		t.Fatal(err)
	}
	if own.NoBackup || own.RetryLock != 0 {
		t.Errorf("personal was given external treatment: NoBackup %v RetryLock %v", own.NoBackup, own.RetryLock)
	}
	if repo.RetryLock == 0 {
		t.Error("server-db does not wait for the other writer's lock")
	}
}

// A prune that runs into the server's lock is deferred: recorded as skipped, not
// shown as a failure, and tried again after the usual retry delay.
func TestALockedExternalRunIsDeferredNotFailed(t *testing.T) {
	r := serversOwn()
	start := time.Date(2026, 10, 11, 4, 16, 0, 0, time.Local)
	locked := errors.New(`restic: {"message_type":"exit_error","code":11,"message":"unable to create lock in ` +
		`backend: repository is already locked by PID 812 on server by root"}: exit status 11`)

	run := history.Run{Started: start, Action: history.ActionPrune, Repo: r.Name,
		Outcome: classify(locked, 0), ErrorMessage: text(locked)}
	if !deferExternal(&run, r, locked) {
		t.Fatal("a lock conflict was not deferred")
	}
	if run.Outcome != history.OutcomeSkipped {
		t.Errorf("outcome = %s, want skipped", run.Outcome)
	}
	if !strings.Contains(run.ErrorMessage, "tried again") {
		t.Errorf("message %q does not say it will be retried", run.ErrorMessage)
	}

	interval := every(pruneEvery(config.Default("restic"), r))
	if d := schedule.Due(interval, stateOf(run), start.Add(10*time.Minute)); d.Due {
		t.Error("retried immediately rather than after the retry delay")
	}
	if d := schedule.Due(interval, stateOf(run), start.Add(schedule.RetryAfter)); !d.Due {
		t.Error("a deferred prune was not retried — it would wait a whole week")
	}

	// Anything else is still a failure.
	other := history.Run{Outcome: history.OutcomeFailed}
	if deferExternal(&other, r, errors.New("wrong password or no key found")) {
		t.Error("a wrong password was treated as a lock conflict")
	}
	if other.Outcome != history.OutcomeFailed {
		t.Errorf("outcome = %s, want failed", other.Outcome)
	}
}

func TestExternalMaintenanceWaitsOutQuietHours(t *testing.T) {
	r := serversOwn()
	day := time.Date(2026, 10, 11, 0, 0, 0, 0, time.Local)
	for _, hm := range []time.Duration{time.Hour, time.Hour + 30*time.Minute, time.Hour + 59*time.Minute} {
		if ok, _ := outsideQuietHours(r, day.Add(hm)); ok {
			t.Errorf("maintenance allowed at %s, inside the server's backup window", day.Add(hm).Format("15:04"))
		}
	}
	for _, hm := range []time.Duration{30 * time.Minute, 2 * time.Hour, 14 * time.Hour} {
		if ok, why := outsideQuietHours(r, day.Add(hm)); !ok {
			t.Errorf("maintenance held at %s: %s", day.Add(hm).Format("15:04"), why)
		}
	}
	// Unreadable quiet hours hold rather than being ignored.
	r.QuietHours = "sometime"
	if ok, _ := outsideQuietHours(r, day.Add(14*time.Hour)); ok {
		t.Error("unparseable quiet hours were ignored")
	}
}

func TestExternalPruneInterval(t *testing.T) {
	cfg := withStorage("restic")
	r := serversOwn()
	if got := pruneEvery(cfg, r); got != 10 {
		t.Errorf("server-db pruned every %d days, want its own 10", got)
	}
	personal, _ := cfg.Repo("personal")
	if got := pruneEvery(cfg, personal); got != cfg.Settings.PruneEveryDays {
		t.Errorf("personal pruned every %d days, want the setting's %d", got, cfg.Settings.PruneEveryDays)
	}
	cfg.Settings.PruneEveryDays = 0
	if got := pruneEvery(cfg, r); got != 0 {
		t.Error("turning pruning off in Settings did not turn it off for server-db")
	}
}

func TestHowLongInWords(t *testing.T) {
	for within, want := range map[string]string{
		"30d": "30 days", "1d": "1 day", "1y6m14d": "1 year, 6 months and 14 days", "2m12h": "2 months and 12 hours",
		"": "", "30": "30", "d": "d", "3w": "3w", "2 days": "2 days",
	} {
		if got := spelled(within); got != want {
			t.Errorf("%q is %q, want %q", within, got, want)
		}
	}
}

func TestExternalRowSaysWhatItNeeds(t *testing.T) {
	cfg := config.Default("restic")
	r := serversOwn()

	newProfile(t) // with nobody's passwords in it
	m := RepoMaintenance{Repo: r.Name, Needs: "password"}
	externalView(cfg, r, &m, history.Run{}, history.Run{})
	if m.CanPrune {
		t.Error("prune offered without a password")
	}
	if !strings.Contains(m.Blocker, "password") {
		t.Errorf("blocker %q does not mention the password", m.Blocker)
	}
	if want := "keeps 14 days of " + r.SnapshotHost + "'s backups, and is cleaned up every 10 days"; !m.External || m.Policy != want {
		t.Errorf("the policy is %q, want %q", m.Policy, want)
	}

	// Figures come from whichever successful run recorded them last.
	now := time.Now()
	check := history.Run{Started: now.Add(-48 * time.Hour), Snapshots: 50, BytesTotal: 4 << 30,
		Oldest: now.Add(-60 * 24 * time.Hour), Newest: now.Add(-49 * time.Hour)}
	prune := history.Run{Started: now.Add(-2 * time.Hour), Snapshots: 62, BytesTotal: 5 << 30,
		Oldest: now.Add(-30 * 24 * time.Hour), Newest: now.Add(-3 * time.Hour)}
	m = RepoMaintenance{Repo: r.Name}
	externalView(cfg, r, &m, check, prune)
	if !m.CanPrune || m.Blocker != "" {
		t.Errorf("with a password: canPrune %v blocker %q", m.CanPrune, m.Blocker)
	}
	if m.Snapshots != 62 || m.SizeBytes != 5<<30 || m.SpanDays != 29 {
		t.Errorf("figures = %d snapshots, %d bytes, %d days", m.Snapshots, m.SizeBytes, m.SpanDays)
	}
}
