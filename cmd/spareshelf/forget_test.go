package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/history"
	"github.com/catualus/spareshelf/internal/restic"
	"github.com/catualus/spareshelf/internal/storage/storagetest"
)

// A storage to forget from: store backs the letter up into it as that PC and with these tags,
// forget runs the command on it, and there is how many it has.
func toForgetFrom(t *testing.T) (cfg *config.Config, docs string, save func(),
	store func(pc string, tags ...string) (id string), forget func(args ...string) (string, error), there func() int) {
	t.Helper()
	cfg, docs, save = aPC(t, "Here")
	repo, err := openRepo(cfg, "Here", 1)
	if err != nil {
		t.Fatal(err)
	}
	store = func(pc string, tags ...string) string {
		t.Helper()
		repo.Host = pc
		sum, err := repo.Backup(t.Context(), []string{docs}, restic.BackupOptions{Tags: tags}, func(restic.Event) {})
		if err != nil {
			t.Fatal(err)
		}
		return sum.SnapshotID
	}
	forget = func(args ...string) (string, error) {
		t.Helper()
		return hear(t, func() error { return run(t.Context(), append([]string{"forget", "Here"}, args...)...) })
	}
	there = func() int {
		t.Helper()
		snaps, err := repo.Snapshots(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return len(snaps)
	}
	return cfg, docs, save, store, forget, there
}

// What an archive holds is not on the PC any more. Asked to remove everything with a tag, which
// is for what a failed run left behind, it went too, and the app went on offering to bring the
// folder back.
func TestAnArchiveIsRemovedOnlyIfThatIsMeant(t *testing.T) {
	cfg, docs, save, store, forget, there := toForgetFrom(t)
	older := store("desk", "source=src-docs")
	archive := store("desk", "source=src-docs", restic.ArchiveTag)
	store("laptop", "source=src-docs")
	if err := cfg.SetArchived("src-docs", config.ArchivedTo{Repo: "Here", Snapshot: archive}); err != nil {
		t.Fatal(err)
	}
	save()
	archived := func() bool {
		t.Helper()
		now, err := config.Load()
		if err != nil {
			t.Fatal(err)
		}
		src, _ := now.Source("src-docs")
		return src.Archived
	}

	for _, how := range [][]string{{"--tag", "source=src-docs"}, {"--snapshots", older + "," + archive[:12]}} {
		said, err := forget(how...)
		if err == nil || !strings.Contains(err.Error(), "nothing was removed: archives are among these (2 of 2)") || there() != 3 {
			t.Errorf("%q: %v, and %d are left", how, err, there())
		}
		says(t, said, "archive "+archive[:8])
	}
	if last := recorded(t, history.ActionDelete); last.SourceID != "" {
		t.Errorf("the history has %+v", last)
	}

	// One that is no archive goes, and the folder still is archived.
	said, err := forget("--snapshots", older[:12]+", "+older)
	if err != nil || there() != 2 || !archived() {
		t.Errorf("the older one: %v, %d are left, archived %v", err, there(), archived())
	}
	says(t, said, "removing "+older[:8], " desk ", docs)
	if last := recorded(t, history.ActionDelete); last.SourceID != "src-docs" || last.Repo != "Here" ||
		last.Outcome != history.OutcomeSuccess || last.Emptied || last.Left.IsZero() {
		t.Errorf("with the archive left, the history has %+v", last)
	}

	said, err = forget("--tag", "source=src-docs", "--archives", "--prune")
	if err != nil || there() != 1 || archived() {
		t.Errorf("the archive: %v, %d are left, archived %v", err, there(), archived())
	}
	says(t, said, "removing "+archive[:8], "leaving 1 made by another PC")
	if last := recorded(t, history.ActionDelete); last.SourceID != "src-docs" || !last.Emptied || !last.Left.IsZero() {
		t.Errorf("with nothing left, the history has %+v", last)
	}
	if _, err = forget("--tag", "source=src-docs"); err == nil || !strings.Contains(err.Error(), "this PC has no snapshots tagged") {
		t.Errorf("once more: %v", err)
	}
	// As from a script whose variables have nothing in them: the last one there is stays.
	if _, err = forget("--snapshots", ","); err == nil || !strings.Contains(err.Error(), "an ID is missing") || there() != 1 {
		t.Errorf("without an ID: %v, and %d are left", err, there())
	}
}

// Of a folder whose files are not on the PC, what Spareshelf brings it back from is an archive
// whether it has the tag or not, and where that is gone, any of its backups may be all there is.
func TestWhatAFolderIsBroughtBackFromIsAnArchive(t *testing.T) {
	cfg, _, save, store, forget, there := toForgetFrom(t)
	older, archive := store("desk", "source=src-docs"), store("desk", "source=src-docs")
	if err := cfg.SetArchived("src-docs", config.ArchivedTo{Repo: "Here", Snapshot: archive}); err != nil {
		t.Fatal(err)
	}
	save()
	refused := func(what, want string, how ...string) {
		t.Helper()
		if _, err := forget(how...); err == nil || !strings.Contains(err.Error(), "archives are among these ("+want+")") {
			t.Errorf("%s: %v", what, err)
		}
	}
	refused("the one it is brought back from", "1 of 1", "--snapshots", archive)
	refused("all of them", "2 of 2", "--tag", "source=src-docs")
	if there() != 2 {
		t.Fatalf("%d are left", there())
	}
	if _, err := forget("--snapshots", archive, "--archives"); err != nil || there() != 1 {
		t.Fatalf("with --archives: %v, and %d are left", err, there())
	}
	refused("the last one there is", "1 of 1", "--snapshots", older)
	// That was on purpose, so the storage isn't one that has lost an archive.
	now, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if src, _ := now.Source("src-docs"); !src.Archived || !src.ArchiveDropped("Here") {
		t.Errorf("the settings have %+v", src)
	}
	if _, err := hear(t, func() error { return run(t.Context(), "maintain", "Here") }); err != nil {
		t.Errorf("a clean-up after that: %v", err)
	}

	// With another archive there, it is one like any other.
	store("desk", "source=src-docs", restic.ArchiveTag)
	if _, err := forget("--snapshots", older); err != nil || there() != 1 {
		t.Errorf("with an archive left: %v, and %d are left", err, there())
	}
}

// Where something is damaged, the older backup may be the last that has a file whole. The app
// left such storage alone, and the command cleaned it up.
func TestNothingIsDeletedWhereSomethingIsDamaged(t *testing.T) {
	cfg, docs, _, store, forget, there := toForgetFrom(t)
	for i := range 3 {
		if err := os.WriteFile(filepath.Join(docs, "letter.txt"), fmt.Appendf(nil, "Dear Ann, %d", i), 0o600); err != nil {
			t.Fatal(err)
		}
		store("desk", "source=src-docs")
	}
	maintain := func(how ...string) (string, error) {
		t.Helper()
		return hear(t, func() error { return run(t.Context(), append([]string{"maintain", "Here"}, how...)...) })
	}
	said, err := maintain("--dry-run")
	if err != nil || there() != 3 {
		t.Fatalf("only to say what would go: %v, and %d are left", err, there())
	}
	says(t, said, "2 stay, 1 go", "nothing was changed")

	// It looks for itself where no check has.
	packs, err := filepath.Glob(filepath.Join(cfg.Repos[0].URL, "data", "*", "*"))
	if err != nil || len(packs) == 0 {
		t.Fatal(packs, err)
	}
	if err := os.Rename(packs[0], packs[0]+".away"); err != nil {
		t.Fatal(err)
	}
	if _, err := maintain(); err == nil || !strings.HasPrefix(err.Error(), "nothing was deleted, as that could do more harm") || there() != 3 {
		t.Errorf("where a file is missing: %v, and %d are left", err, there())
	}
	if last := recorded(t, history.ActionCheck); !last.Damaged || last.Repo != "Here" || last.Outcome != history.OutcomeFailed {
		t.Errorf("the history has %+v", last)
	}
	// And from then on it is known.
	for name, command := range map[string]func(...string) (string, error){"maintain": maintain, "forget": forget} {
		if _, err := command(); err == nil || !strings.HasPrefix(err.Error(), "nothing was deleted: damage was found in Here on ") ||
			!strings.HasSuffix(err.Error(), "\n  spareshelf check Here") || there() != 3 {
			t.Errorf("%s once it is known: %v, and %d are left", name, err, there())
		}
	}
	if last := recorded(t, history.ActionPrune); last.Action != "" {
		t.Errorf("the history has a cleanup: %+v", last)
	}

	if err := os.Rename(packs[0]+".away", packs[0]); err != nil {
		t.Fatal(err)
	}
	if err := run(t.Context(), "check", "Here"); err != nil {
		t.Fatal(err)
	}
	said, err = maintain()
	if err != nil || there() != 2 {
		t.Errorf("once it is whole again: %v, and %d are left", err, there())
	}
	if strings.Contains(said, "making sure") {
		t.Errorf("right after a check it looks again: %q", said)
	}
	if last := recorded(t, history.ActionPrune); last.Removed != 1 || last.Outcome != history.OutcomeSuccess {
		t.Errorf("the history has %+v", last)
	}
}

// What the command removes is written down as the app does it, so that Home does not go on
// saying of a folder that it is backed up when its backups are gone.
func TestWhatIsRemovedIsWrittenDown(t *testing.T) {
	cfg, _, _, store, forget, there := toForgetFrom(t)
	var ids []string
	for range 3 {
		if err := run(t.Context(), "backup", "src-docs"); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, recorded(t, history.ActionBackup).SnapshotID)
	}

	// By what each folder keeps, which of one day is the last, and the oldest there is.
	said, err := forget()
	if err != nil || there() != 2 {
		t.Errorf("by what it keeps: %v, and %d are left", err, there())
	}
	says(t, said, "Docs keeps ", "2 stay, 1 go", "remove "+ids[1][:8], "their space is freed by the next cleanup")
	// That is still to come: nothing says that there was one.
	if last := recorded(t, history.ActionPrune); last.Action != "" {
		t.Errorf("by what it keeps, the history has %+v", last)
	}
	if err := run(t.Context(), "backup", "src-docs"); err != nil {
		t.Fatal(err)
	}
	last := recorded(t, history.ActionBackup)
	ids[2] = last.SnapshotID
	newest := last.Started
	if said, err = forget("--prune"); err != nil || there() != 2 || strings.Contains(said, "the next cleanup") {
		t.Errorf("with the space: %v, %d are left, and it says %q", err, there(), said)
	}
	if last := recorded(t, history.ActionPrune); last.SourceID != history.RepoID("Here") || last.Removed != 1 || last.Outcome != history.OutcomeSuccess {
		t.Errorf("with the space, the history has %+v", last)
	}

	// The last one is gone, and what the folder has is from before.
	if _, err := forget("--snapshots", ids[2]); err != nil || there() != 1 {
		t.Fatalf("%v, and %d are left", err, there())
	}
	if last := recorded(t, history.ActionDelete); last.Emptied || last.Left.IsZero() || !last.Left.Before(newest) {
		t.Errorf("without the last one, made at %s, the history has %+v", newest, last)
	}

	// Recordings that were archived out of a folder have a name of their own, and say nothing
	// about the folder.
	aged := store("desk", "aged=src-docs", restic.ArchiveTag)
	if _, err := forget("--snapshots", aged, "--archives"); err != nil || there() != 1 {
		t.Errorf("recordings: %v, and %d are left", err, there())
	}
	if last := recorded(t, history.ActionDelete); last.SourceID != "Here/aged:src-docs" || last.Emptied {
		t.Errorf("recordings: the history has %+v", last)
	}

	// What is refused has removed nothing, and there is nothing to write down.
	written := func() string {
		log, err := history.Default()
		if err != nil {
			t.Fatal(err)
		}
		all, err := log.Recent(0)
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprint(len(slices.DeleteFunc(all, func(r history.Run) bool { return r.Action == history.ActionBackup })))
	}
	before := written()
	storagetest.OnlyForReading(t, cfg.Repos[0].URL)
	if _, err := forget("--snapshots", ids[0]); err == nil || !strings.Contains(err.Error(), "`spareshelf maintain Here` opens it") || there() != 1 {
		t.Errorf("where nothing can be deleted: %v, and %d are left", err, there())
	}
	if now := written(); now != before {
		t.Errorf("where nothing can be deleted, the history has %s that are no backups, after %s", now, before)
	}
}
