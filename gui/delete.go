package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/coverage"
	"github.com/catualus/spareshelf/internal/history"
	"github.com/catualus/spareshelf/internal/maintenance"
	"github.com/catualus/spareshelf/internal/restic"
)

// Deleting from storage was the one thing the application could not do.
//
// Everything here could put data there — back it up, archive it — and
// nothing could take it off again. "Remove" on a source only stopped
// scheduling it and said so, but the button is called Remove and sits on the
// row, so reading it as "remove the stored copy too" is the obvious reading,
// not a careless one. Storage that only fills up is not storage the user
// controls.

// DeletePreview is what would be destroyed, resolved against the repository
// before anything is confirmed.
//
// The IDs are carried through to the deletion itself. Re-resolving by tag at
// delete time could match a snapshot taken in between — the one nobody agreed
// to lose — so what is shown and what is destroyed are the same list.
type DeletePreview struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
	Name string `json:"name"`
	Repo string `json:"repo"`

	SnapshotIDs []string `json:"snapshotIds"`
	Count       int      `json:"count"`
	// Stay is how many backups of it there are not deleted: see PreviewKeyDelete.
	Stay int `json:"stay,omitempty"`
	// NotHere is that its files are not on this disk. Older is the date of the backup that an
	// archived folder comes back from after this, where its archive goes and nothing newer stays.
	NotHere bool   `json:"notHere,omitempty"`
	Older   string `json:"older,omitempty"`
	// Later is how many backups with the key in them are not among these, because they are of
	// what was archived by itself: LaterIn is what Files has them under. Unread is what to say of
	// the ones that could not be looked into.
	Later   int    `json:"later,omitempty"`
	LaterIn string `json:"laterIn,omitempty"`
	Unread  string `json:"unread,omitempty"`

	Bytes  int64  `json:"bytes"`
	Oldest string `json:"oldest,omitempty"`
	Newest string `json:"newest,omitempty"`

	// LastCopy is the flag that changes what this action means. When the data
	// is not also on disk — an archived source — deleting
	// the snapshots destroys the only copy that exists anywhere.
	LastCopy bool   `json:"lastCopy"`
	Why      string `json:"why,omitempty"`
	// Unsure is set with it when it could not be looked up: the folder cannot
	// be read, or is on another PC, or other storage has some of it, or may.
	Unsure bool `json:"unsure,omitempty"`
	// Elsewhere is the other storage that has all of it, when it is not on this
	// disk any more.
	Elsewhere []string `json:"elsewhere,omitempty"`
	// PC is the other PC these are the backups of.
	PC string `json:"pc,omitempty"`
	// Again says that the folder goes on being backed up there, so that this
	// frees the space only until its next backup.
	Again string `json:"again,omitempty"`
	// Finishes says what else goes with it for good: see vanished.
	Finishes string `json:"finishes,omitempty"`
	// ArchivedAs is the backup there that the folder was archived as when this was
	// looked up, if it was. The answer brings it back with it: see startDelete.
	ArchivedAs string `json:"archivedAs,omitempty"`

	// Blocker is set when deletion cannot be offered at all.
	Blocker string `json:"blocker,omitempty"`
	Error   string `json:"error,omitempty"`
}

// PreviewRemoteDelete resolves what deleting a folder's backups from one of the
// storages that have some would destroy. repoName is "" when none is known to have
// any: the one that the folder goes to is asked then, and says so itself, or why it
// could not be read.
// ctx is the call's own: Wails cancels it when the page cancels the promise,
// which the page does when the dialog waiting on it closes. Before, a closed
// dialog left restic running out its timeout on the connection budget.
func (a *App) PreviewRemoteDelete(ctx context.Context, kind, id, repoName string) DeletePreview {
	cfg, err := a.cfg()
	if err != nil {
		return DeletePreview{Kind: kind, ID: id, Error: err.Error()}
	}
	return a.previewDelete(ctx, cfg, kind, id, repoName, nil)
}

// previewDelete is that, for all of the folder's backups or those that only picks. That says
// why there is nothing to delete where it picks none.
func (a *App) previewDelete(ctx context.Context, cfg *config.Config, kind, id, repoName string,
	only func(context.Context, *restic.Repo, []restic.Snapshot) (going []restic.Snapshot, none string, err error),
) DeletePreview {
	p := DeletePreview{Kind: kind, ID: id}
	src, err := deleteTarget(cfg, kind, id, repoName)
	if err != nil {
		p.Error = err.Error()
		return p
	}
	repoName = cmp.Or(repoName, src.Repo)
	p.Name, p.Repo, p.Again, p.ArchivedAs = src.Name, repoName, comesBack(src, repoName), src.ArchiveIn(repoName)

	repo, err := openRepo(cfg, repoName)
	if err != nil {
		p.Error = err.Error()
		return p
	}

	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()

	snaps, err := ownSnapshots(ctx, cfg, repo, repoName, src.ID)
	if err != nil {
		p.Error = restic.Explain(err.Error())
		return p
	}
	if len(snaps) == 0 && only == nil {
		p.Blocker = "This PC has stored nothing for it in " + repoName + "."
		return p
	}
	all := snaps
	if only != nil {
		if snaps, p.Blocker, err = only(ctx, repo, all); err != nil {
			p.Error = restic.Explain(err.Error())
		}
		if len(snaps) == 0 {
			return p
		}
		if p.Stay = len(all) - len(snaps); p.Stay > 0 {
			p.Again = "" // it is there all along
		}
	}

	sort.Slice(snaps, func(i, j int) bool { return snaps[i].Time.Before(snaps[j].Time) })
	for _, s := range snaps {
		p.SnapshotIDs = append(p.SnapshotIDs, s.ID)
	}
	p.Count = len(snaps)
	p.Oldest = humanTime(snaps[0].Time)
	p.Newest = humanTime(snaps[len(snaps)-1].Time)
	// The same question as in Files, so the same answer: the row used to go by
	// the archive mark alone, and deleting the last copy of a folder that had
	// gone from this disk was asked about like any other delete.
	p.Finishes = finishes(cfg, repoName, src.Name)
	g := folderIn(cfg, repoName, src.ID, all, time.Now())
	staying := slices.DeleteFunc(slices.Clone(all), func(s restic.Snapshot) bool { return slices.Contains(p.SnapshotIDs, s.ID) })
	p.LastCopy, p.Unsure, p.Why, p.Elsewhere = lastBeside(ctx, cfg, g, repoName, snaps, staying, alsoIn(cfg, g))
	if len(staying) > 0 {
		away, _ := notHere(ctx, cfg, g)
		p.NotHere = away != ""
		if dropsArchive(src, repoName, p.SnapshotIDs) && !slices.ContainsFunc(src.ArchivedIn(), func(name string) bool {
			return name != repoName && hasArchive(cfg, src, name)
		}) {
			if old := copyIn(cfg, src.In(repoName), folderIn(cfg, repoName, src.ID, staying, time.Now())); old.Fallback {
				p.Older = old.When
			}
		}
	}

	// Restore size of the newest snapshot, which is the figure that answers
	// "how much am I losing" — not the repository saving, which deduplication
	// makes smaller and which nobody is asking about at this moment.
	if st, err := repo.StatsFor(ctx, "restore-size", snaps[len(snaps)-1].ID); err == nil {
		p.Bytes = st.TotalSize
	}
	return p
}

// comesBack says of a folder that is backed up into a repository on a schedule
// that deleting its backups there does not keep it out.
func comesBack(src config.Source, repoName string) string {
	if !src.Backupable() || src.Schedule == "" || !src.GoesTo(repoName) {
		return ""
	}
	if len(src.Storages()) > 1 { // off, it would be backed up nowhere
		return "It is backed up there again when it is next due. To stop that, change its storage in Folders."
	}
	return "It is backed up there again when it is next due. To stop that, switch it off in Folders."
}

// deleteTarget is the folder a delete is of. It is shared by the preview and
// the deletion so the two cannot disagree about what a target refers to.
//
// One that was taken off the list is known by what repoName has of it. Keys offers to
// delete the backups of a folder that has a key in it, whether it is still on the list or not.
func deleteTarget(cfg *config.Config, kind, id, repoName string) (config.Source, error) {
	if kind != "source" {
		return config.Source{}, fmt.Errorf("unknown kind %q", kind)
	}
	if src, ok := cfg.Source(id); ok {
		return src, nil
	}
	for _, key := range []string{sourceKey(repoName, id), repoName + "/rest:" + id} {
		if g := files.group(key); g != nil {
			return config.Source{ID: id, Name: g.Name, Kind: config.KindFolder, Repo: repoName}, nil
		}
	}
	return config.Source{}, config.ErrNoFolder
}

// StartDeleteRemote destroys the stored copies named by a preview.
//
// It takes the snapshot IDs the user was shown rather than re-deriving them,
// so a snapshot created between the confirmation and the deletion is not
// silently swept up in it. archivedAs and lastCopy are the preview's as well.
func (a *App) StartDeleteRemote(kind, id, repoName string, snapshotIDs []string, archivedAs string, lastCopy bool) string {
	if len(snapshotIDs) == 0 {
		return "nothing was selected for deletion"
	}
	// The IDs come from the page and go to restic forget as arguments; anything
	// but a full snapshot ID — a flag such as --keep-last=1 above all — would
	// let the page forget far more than it showed.
	for _, s := range snapshotIDs {
		if !isSnapshotID(s) {
			return fmt.Sprintf("%q is not a backup ID", s)
		}
	}
	cfg, err := a.cfg()
	if err != nil {
		return err.Error()
	}

	src, err := deleteTarget(cfg, kind, id, repoName)
	if err != nil {
		return err.Error()
	}
	repo, err := openRepo(cfg, repoName)
	if err != nil {
		return err.Error()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	snaps, err := ownSnapshots(ctx, cfg, repo, repoName, src.ID)
	if err != nil {
		return "Could not check what is stored for this, so nothing was deleted: " + restic.Explain(err.Error())
	}
	var own []string
	for _, s := range snaps {
		own = append(own, s.ID)
	}
	if stray := strayID(snapshotIDs, own); stray != "" {
		return fmt.Sprintf("Backup %s is not one of this folder's, so nothing was deleted. "+
			"Open the delete again to see what it would remove now.", short(stray))
	}
	return a.startDelete(cfg, repoName, sourceKey(repoName, id), cmp.Or(src.Name, id), id, snapshotIDs, archivedAs, lastCopy)
}

// PreviewDeleteStored resolves what deleting one saved thing, as the Files
// screen lists it, would destroy.
//
// It reaches what the source and game deletes cannot: sources that are no
// longer configured — listed nowhere else, so their backups would otherwise
// stay in storage for ever — a game's data, and untagged backups. The
// repository is asked afresh rather than trusting the list on screen, because
// what is confirmed has to be what is there now.
// ctx is the call's own: Wails cancels it when the page cancels the promise,
// which the page does when the dialog waiting on it closes. Before, a closed
// dialog left restic running out its timeout on the connection budget.
func (a *App) PreviewDeleteStored(ctx context.Context, key string) DeletePreview {
	p := DeletePreview{Kind: "stored", ID: key}
	g := files.group(key)
	if g == nil {
		p.Error = "that is no longer in storage"
		return p
	}
	p.Name, p.Repo, p.PC = g.Name, g.Repo, g.PC

	cfg, err := a.cfg()
	if err != nil {
		p.Error = err.Error()
		return p
	}
	if src, ok := sourceOf(cfg, g); ok && g.Kind == "source" {
		p.Again, p.ArchivedAs = comesBack(src, g.Repo), src.ArchiveIn(g.Repo)
	}
	repo, err := openRepo(cfg, g.Repo)
	if err != nil {
		p.Error = err.Error()
		return p
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()

	cur, snaps, err := storedNow(ctx, cfg, repo, g)
	if err != nil {
		p.Error = restic.Explain(err.Error())
		return p
	}
	if cur == nil || len(cur.Snaps) == 0 {
		p.Blocker = "nothing is stored for this any more"
		return p
	}

	// Everything an aged group's archives hold, together, is the size of
	// what deleting it loses — and the made-up backup that says so is not a
	// snapshot to delete.
	if cur.Snaps[0].merged() {
		p.Bytes = cur.Snaps[0].Bytes
		cur = &filesGroup{Key: cur.Key, Kind: cur.Kind, Repo: cur.Repo, PC: cur.PC, Archived: cur.Archived, Snaps: cur.Snaps[1:]}
	}
	// Oldest first, as the other preview lists them.
	for i := len(cur.Snaps) - 1; i >= 0; i-- {
		p.SnapshotIDs = append(p.SnapshotIDs, cur.Snaps[i].ID)
	}
	p.Count = len(cur.Snaps)
	p.Newest = humanTime(cur.Snaps[0].Time)
	p.Oldest = humanTime(cur.Snaps[len(cur.Snaps)-1].Time)
	// The newest backup's size answers "how much am I losing".
	if p.Bytes == 0 {
		p.Bytes = cur.Snaps[0].Bytes
	}
	if p.Bytes == 0 {
		if st, err := repo.StatsFor(ctx, "restore-size", cur.Snaps[0].ID); err == nil {
			p.Bytes = st.TotalSize
		}
	}
	p.Finishes = finishes(cfg, g.Repo, g.Name)
	p.LastCopy, p.Unsure, p.Why, p.Elsewhere = lastCopy(ctx, cfg, cur, snaps, alsoIn(cfg, cur))
	return p
}

// finishes is what deleting any backup of name in a storage does to archives of other folders
// that are gone from there, or "". The space is freed in one go, and theirs with it.
func finishes(cfg *config.Config, repoName, name string) string {
	gone := slices.DeleteFunc(vanishedFrom(cfg, repoName), func(of string) bool { return of == name })
	if len(gone) == 0 {
		return ""
	}
	return fmt.Sprintf("The %s of %s %s gone from “%s”. This also deletes what is left there of the files, so put %s back first if you can.",
		plural(len(gone), "archive", "archives"), named(gone), plural(len(gone), "is", "are"), repoName, plural(len(gone), "it", "them"))
}

// storedNow is a saved thing as the repository holds it now, or nil if it
// holds none of it, and its backups as restic lists them.
func storedNow(ctx context.Context, cfg *config.Config, repo *restic.Repo, g *filesGroup) (*filesGroup, []restic.Snapshot, error) {
	snaps, err := repo.Snapshots(ctx)
	if err != nil {
		return nil, nil, err
	}
	for _, f := range groupSnapshots(cfg, g.Repo, snaps) {
		if f.Key == g.Key {
			return f, slices.DeleteFunc(snaps, func(s restic.Snapshot) bool { _, its := f.snap(s.ID); return !its }), nil
		}
	}
	return nil, nil, nil
}

// strayID is the first of ids that is not in want, or "".
//
// Both deletes take the snapshot IDs the page sends back, so that what is
// destroyed is what the preview showed. Checking only that each was a
// snapshot ID trusted the page for the rest: a preview left over from another
// row, or any slip in the page, would have forgotten whatever it named —
// another archived source's only copy among it — inside the maintenance
// window. So the target is resolved again here, and every ID must be one of
// its own.
func strayID(ids, want []string) string {
	have := make(map[string]bool, len(want))
	for _, w := range want {
		have[w] = true
	}
	for _, id := range ids {
		if !have[id] {
			return id
		}
	}
	return ""
}

// notHere says why the files of a saved thing cannot be had from this disk, or "" when
// they can. unsure is set when it cannot be looked up from here.
//
// Beyond what the configuration records — an archived source — a folder that is
// simply not on this disk any more counts as well: deleting the backups of a
// removed source whose folder is gone destroys the only copy just the same, and
// deserves the same typed confirmation. So does one that is there with nothing
// in it, which is what a reinstalled Windows has. Every folder the backup is of
// has to be here: one of two still in place used to answer for both.
//
// So does deleting another PC's: this disk says nothing about whether its
// files still exist, and a folder at the same path here is not the same one.
func notHere(ctx context.Context, cfg *config.Config, g *filesGroup) (why string, unsure bool) {
	switch {
	case g.PC != "":
		return fmt.Sprintf("%s made these, and this PC cannot tell whether %s still has the files", g.PC, g.PC), true
	case g.Kind == "source" && g.Archived:
		return "This folder is archived, and its files are not on this disk", false
	case g.Kind == "aged":
		return "These recordings were deleted from disk once they were archived", false
	case g.Kind == "rest" && g.Archived:
		return "These files were deleted from disk once they were archived", false
	}
	here := false
	var gone, empty, unread []string
	for _, dir := range placesOf(cfg, g.latest().Paths) {
		switch has, err := coverage.HasFiles(dir); {
		case has:
			here = true
		case errors.Is(err, fs.ErrNotExist):
			gone = append(gone, dir)
		case err != nil:
			unread = append(unread, dir)
		default:
			empty = append(empty, dir)
		}
	}
	lost := slices.Concat(gone, empty)
	switch {
	case len(unread) > 0:
		return fmt.Sprintf("Spareshelf cannot read %s, so it cannot tell whether the files are still there", someOf(unread)), true
	case here && len(lost) == 0:
		return mostGone(ctx, cfg, g), false
	case here:
		return fmt.Sprintf("What was in %s is not on this disk any more", someOf(lost)), false
	case len(empty) > 0:
		return "The folder it was backed up from has nothing in it any more", false
	}
	return "The folder it was backed up from is not on this disk any more", false
}

// countHereFor is how long the files of a folder are counted while somebody waits for a
// question about it.
const countHereFor = 10 * time.Second

// mostGone says of a folder that more than half of what was in it once is gone, going by the
// backup of it that has the most files, or "". One file that was left there answered for ten
// thousand, and their only copy went as if it were one of two.
//
// Every file counts, also one that its backups skip: they may not have when that one was made.
// And where so many are found that the time is up, it has not been emptied.
func mostGone(ctx context.Context, cfg *config.Config, g *filesGroup) string {
	// The one that is several in one is no backup, and counts what is in two of them twice.
	most := slices.MaxFunc(slices.DeleteFunc(slices.Clone(g.Snaps), groupSnap.merged), func(a, b groupSnap) int { return cmp.Compare(a.Files, b.Files) })
	ctx, cancel := context.WithTimeout(ctx, countHereFor)
	defer cancel()
	enough, here := (most.Files+1)/2, int64(0)
	for _, dir := range placesOf(cfg, g.latest().Paths) { // it can have moved since
		_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
			if here >= enough || ctx.Err() != nil {
				return fs.SkipAll
			}
			if err == nil && d.Type().IsRegular() {
				here++
			}
			return nil
		})
	}
	if here >= enough || ctx.Err() != nil {
		return ""
	}
	return fmt.Sprintf("At least %d of the %s in its backup of %s are not on this disk any more",
		most.Files-here, count(int(most.Files), "file", "files"), humanTime(most.Time))
}

// lastCopy reports whether a saved thing exists only in the storage it is to be deleted from,
// and why. unsure is set when it may not, and cannot be looked up from here.
//
// What is not on this disk may still be in the PC's other storage, and then deleting it from
// the one loses nothing. others is asked now, since the list can be from days ago; and what
// cannot be asked may not have it any more.
//
// snaps is the backups that would be deleted, as restic lists them.
func lastCopy(ctx context.Context, cfg *config.Config, g *filesGroup, snaps []restic.Snapshot, others []string) (last, unsure bool, why string, elsewhere []string) {
	away, unsure := notHere(ctx, cfg, g)
	switch {
	case away == "":
		return false, false, "", nil
	case g.PC != "":
		return true, unsure, away, nil
	}
	has, failed := make([][]restic.Snapshot, len(others)), make([]error, len(others))
	var wg sync.WaitGroup
	for i, name := range others {
		wg.Go(func() { has[i], failed[i] = ofItIn(ctx, cfg, name, g) })
	}
	wg.Wait()

	hurt := unsound(cfg)
	var unasked, less []string
	for i, name := range others {
		if failed[i] != nil {
			log.Printf("delete: could not ask %s what it has of %s: %v", name, g.Key, failed[i])
			unasked = append(unasked, name)
			continue
		}
		if len(has[i]) == 0 {
			continue
		}
		lacking := lacks(g.Kind, archiveOf(cfg, g, name), snaps, has[i])
		if lacking == "" && hurt[name] {
			// It is on the list there. Whether the files are, nobody knows.
			lacking = "has the same, but some of what is stored there is damaged"
		}
		if lacking != "" {
			less = append(less, "“"+name+"” "+lacking)
			continue
		}
		elsewhere = append(elsewhere, name)
	}
	switch {
	case len(elsewhere) > 0:
		return false, false, "", elsewhere
	case len(unasked) > 0:
		return true, true, away + ". Spareshelf cannot ask " + named(unasked) + " now whether it is still in there", nil
	case len(less) > 0:
		return true, true, away + ". " + someOf(less), nil
	case unsure:
		return true, true, away, nil
	}
	return true, false, away + onlyThisCopy, nil
}

const onlyThisCopy = ", so the stored copy is the only copy"

// archiveOf is the backup in repoName that a folder is archived as, or "".
func archiveOf(cfg *config.Config, g *filesGroup, repoName string) string {
	if g.Kind != "source" || !g.Archived {
		return ""
	}
	src, _ := sourceOf(cfg, g)
	return src.ArchiveIn(repoName)
}

// alsoIn is the other storage that may have a saved thing too. One that it is being deleted
// from has not: asked now it would still answer for the other, and the other had answered
// for it.
func alsoIn(cfg *config.Config, g *filesGroup) []string {
	return slices.DeleteFunc(othersOf(cfg, g), func(name string) bool {
		return runner.holds("delete", name+strings.TrimPrefix(g.Key, g.Repo))
	})
}

// othersOf is where else the folder of a saved thing goes, and where the list has some of it.
func othersOf(cfg *config.Config, g *filesGroup) []string {
	if g.Kind != "source" && !isApart(g.Kind) {
		return nil
	}
	thing := strings.TrimPrefix(g.Key, g.Repo) // the same in each
	in := map[string]bool{}
	if src, ok := sourceOf(cfg, g); ok {
		for _, name := range src.Storages() {
			in[name] = true
		}
	}
	for _, x := range files.snapshotGroups() {
		in[x.Repo] = in[x.Repo] || x.Key == x.Repo+thing
	}
	var out []string
	for _, r := range cfg.Repos {
		if in[r.Name] && r.Name != g.Repo && !r.External && r.TakenBack == nil {
			out = append(out, r.Name)
		}
	}
	return out
}

// ofItIn is what a storage has of a saved thing of this PC's that is in another as well.
// Its owner is waiting for the question.
func ofItIn(ctx context.Context, cfg *config.Config, repoName string, g *filesGroup) ([]restic.Snapshot, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if ok, why := reachable(cfg, repoName); !ok {
		return nil, errors.New(why)
	}
	repo, err := openRepo(cfg, repoName)
	if err != nil {
		return nil, err
	}
	snaps, err := repo.Snapshots(ctx)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(snaps, func(s restic.Snapshot) bool {
		kind, id, _ := classifySnapshot(s.Tags)
		return madeBy(cfg, repoName, s) != "" || kind != g.Kind || id != groupID(g)
	}), nil
}

// lacks says what is missing from other, which is some storage's backups of a thing, for
// them to stand in for snaps, which is another's: "" is nothing, and otherwise it goes on
// from the storage's name. archive is the backup in other that the folder was archived to.
//
// An archive is the same in each storage: nothing was deleted before all of them had it.
// Any other two backups were made at different times, and only one that is no older, and
// has no fewer files in it, is taken to have what is in the other. An older one is where
// Spareshelf has the lists of both, and nothing is missing from it: of the backups of one night
// in two storages, one was always begun before the other, and which one is chance.
//
// That is about the newest of snaps. The ones before it can have far more in them, where
// somebody has cleared the folder out since, and storage that came later has none of that.
//
// A backup that something was taken out of because it could not be read has the date and the
// numbers of before that, so it stands in for nothing.
func lacks(kind, archive string, snaps, other []restic.Snapshot) string {
	if slices.ContainsFunc(other, restic.Snapshot.Partly) {
		other = slices.DeleteFunc(slices.Clone(other), restic.Snapshot.Partly)
		if why := lacks(kind, archive, snaps, other); why == "" {
			return ""
		}
		return "has it too, but with some of it missing, since that could not be read there any more"
	}
	if kind == "aged" {
		// Each night archives what aged out that night, by itself, and storage that
		// came later has only the nights since. One name can have been used twice.
		files := map[string]int{}
		for _, s := range other {
			for _, p := range s.Paths {
				files[strings.ToLower(p)]++
			}
		}
		for _, s := range snaps {
			for _, p := range s.Paths {
				if files[strings.ToLower(p)]--; files[strings.ToLower(p)] < 0 {
					return "has only some of them"
				}
			}
		}
		return ""
	}
	if kind == "rest" {
		// Each was made in every storage before anything was deleted, from the same files.
		for _, s := range snaps {
			if !slices.ContainsFunc(other, func(o restic.Snapshot) bool {
				return s.Summary != nil && o.Summary != nil && s.Summary.TotalFiles == o.Summary.TotalFiles && s.Summary.TotalBytes == o.Summary.TotalBytes
			}) {
				return "may have only some of them"
			}
		}
		return ""
	}
	byTime := func(a, b restic.Snapshot) int { return a.Time.Compare(b.Time) }
	full := func(all []restic.Snapshot) []restic.Snapshot {
		return slices.DeleteFunc(slices.Clone(all), restic.Snapshot.Empty)
	}
	had, has := full(snaps), full(other)
	switch {
	case archive != "" && slices.ContainsFunc(other, func(s restic.Snapshot) bool { return strings.HasPrefix(s.ID, archive) }):
		return ""
	case len(had) == 0: // so there is nothing in them to lose
		return ""
	case len(has) == 0:
		return "has only backups of it with nothing in them"
	}
	filesIn := func(s restic.Snapshot) int64 {
		if s.Summary == nil {
			return 0
		}
		return s.Summary.TotalFiles
	}
	most := filesIn(slices.MaxFunc(had, func(a, b restic.Snapshot) int { return cmp.Compare(filesIn(a), filesIn(b)) }))
	if !slices.ContainsFunc(has, func(s restic.Snapshot) bool { return s.Summary == nil || 2*filesIn(s) >= most }) {
		return "has backups of it too, but none with even half as many files"
	}
	was := slices.MaxFunc(had, byTime)
	if archive == "" && slices.ContainsFunc(has, func(s restic.Snapshot) bool {
		return !s.Time.Before(was.Time) && !slices.ContainsFunc(was.Paths, func(p string) bool { return !restic.OfFolder(s.Paths, []string{p}) }) &&
			(s.Summary == nil || was.Summary == nil || s.Summary.TotalFiles >= was.Summary.TotalFiles)
	}) {
		return ""
	}
	if slices.ContainsFunc(has, func(s restic.Snapshot) bool { return files.holds(s.ID, was.ID) }) {
		return ""
	}
	if newest := slices.MaxFunc(has, byTime); newest.Time.Before(was.Time) {
		return "has only older backups of it, the newest from " + humanTime(newest.Time)
	}
	return "has backups of it too, but the newest may lack some of what is in these"
}

// mostNamed is how many of a list a sentence names.
const mostNamed = 3

// someOf names the first few of a list, for a sentence.
func someOf(names []string) string { return firstOf(names, len(names)) }

// firstOf is someOf for a list that is not at hand as a whole. all is how many are in it.
func firstOf(names []string, all int) string {
	names = slices.Clone(names[:min(len(names), mostNamed)])
	if more := all - len(names); more > 0 {
		names = append(names, fmt.Sprintf("%d more", more))
	}
	if last := len(names) - 1; last > 0 {
		return strings.Join(names[:last], ", ") + " and " + names[last]
	}
	return strings.Join(names, "")
}

// named is someOf with each of them in quotes.
func named(names []string) string {
	in := make([]string, len(names))
	for i, name := range names {
		in[i] = "“" + name + "”"
	}
	return someOf(in)
}

// StartDeleteStored deletes the backups a PreviewDeleteStored listed, by ID.
// archivedAs and lastCopy are the preview's as well.
func (a *App) StartDeleteStored(key string, snapshotIDs []string, archivedAs string, lastCopy bool) string {
	if len(snapshotIDs) == 0 {
		return "nothing was selected for deletion"
	}
	for _, id := range snapshotIDs {
		if !isSnapshotID(id) {
			return fmt.Sprintf("%q is not a backup ID", id)
		}
	}
	g := files.group(key)
	if g == nil {
		return "that is no longer in storage"
	}
	cfg, err := a.cfg()
	if err != nil {
		return err.Error()
	}
	repo, err := openRepo(cfg, g.Repo)
	if err != nil {
		return err.Error()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cur, _, err := storedNow(ctx, cfg, repo, g)
	if err != nil {
		return "Could not check what is stored for this, so nothing was deleted: " + restic.Explain(err.Error())
	}
	var own []string
	if cur != nil {
		for _, s := range cur.Snaps {
			// An aged group's combined view is made up here, not a snapshot.
			if !s.merged() {
				own = append(own, s.ID)
			}
		}
	}
	if stray := strayID(snapshotIDs, own); stray != "" {
		return fmt.Sprintf("Backup %s is not one of this item's, so nothing was deleted. "+
			"Open the delete again to see what it would remove now.", short(stray))
	}
	sourceID := ""
	if src, ok := sourceOf(cfg, g); ok && g.Kind == "source" {
		sourceID = src.ID
	}
	return a.startDelete(cfg, g.Repo, key, g.Name, sourceID, snapshotIDs, archivedAs, lastCopy)
}

// groupID is the source ID or app ID a saved thing's key names. For another
// PC's it is an ID in that PC's settings: use sourceOf to find a source here.
func groupID(g *filesGroup) string {
	_, rest, _ := strings.Cut(g.Key, "/")
	return strings.TrimSuffix(strings.TrimPrefix(rest, g.Kind+":"), "@"+g.PC)
}

func isSnapshotID(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// lastNow asks once more what the question before a delete was about, just before anything
// goes: whether these backups are all there is. Then it says why.
//
// One made since the question stays, and can have it all. And other storage that it is about
// to be deleted from as well still has it: whoever asked for that was told that the rest is
// the last of it.
func lastNow(ctx context.Context, cfg *config.Config, repo *restic.Repo, repoName, key string, snapshotIDs []string) (why string, err error) {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	g, snaps, err := storedNow(ctx, cfg, repo, &filesGroup{Key: key, Repo: repoName})
	if err != nil || g == nil {
		return "", err
	}
	var going, staying []restic.Snapshot
	for _, s := range snaps {
		if slices.Contains(snapshotIDs, s.ID) {
			going = append(going, s)
		} else {
			staying = append(staying, s)
		}
	}
	_, _, why, _ = lastBeside(ctx, cfg, g, repoName, going, staying, othersOf(cfg, g))
	return why, nil
}

// comingBack reports whether something of a saved thing is being restored, or waits to be.
func comingBack(key, sourceID string, snapshotIDs []string) bool {
	return runner.has(func(q QueuedJob) bool {
		return q.Kind == "restore" && q.TargetID != "" && (q.TargetID == sourceID || strings.HasPrefix(q.TargetID, restoreJob(key)) ||
			slices.ContainsFunc(snapshotIDs, func(id string) bool { return strings.HasPrefix(id, q.TargetID) }))
	})
}

// startDelete queues the deletion of snapshots from one repository, through
// the maintenance window that an append-only one needs. key is the group they
// are listed under in Files. sourceID, when set, names a source whose archive
// may be among them, and is no longer looked for there afterwards. archivedAs
// is which one that was when somebody was asked about this, and lastCopy is
// whether they were told that there may be no other copy.
func (a *App) startDelete(cfg *config.Config, repoName, key, name, sourceID string, snapshotIDs []string, archivedAs string, lastCopy bool) string {
	r, ok := cfg.Repo(repoName)
	if !ok {
		return noSuchStorage(repoName)
	}
	if r.External {
		return fmt.Sprintf("another machine writes its backups to %s, so nothing is deleted from it here", repoName)
	}

	// Deleting from an append-only repository needs the unrestricted key.
	// Checking now means the user is told why it cannot happen before they
	// confirm, rather than watching a job fail after they have.
	window, err := maintenance.ForRepo(r, cfg.Settings.MaintenanceKey)
	if err != nil {
		return err.Error()
	}
	if err := window.Validate(); err != nil {
		return fmt.Sprintf("deleting needs the maintenance key, which is not usable: %v", err)
	}
	repo, err := openRepo(cfg, repoName)
	if err != nil {
		return err.Error()
	}

	// An archive of this source that is running or waiting is about to make
	// its newest snapshot the only copy, and delete the files on disk. What
	// was confirmed was shown before that, as a copy whose files are still
	// here, so it must not go ahead in the meantime.
	if sourceID != "" && (runner.holds("archive", sourceID) || runner.holds("archive", "aged:"+sourceID)) {
		return name + " is being archived. Delete its backups once that has finished, " +
			"so you are asked about the archive copy on its own."
	}
	// Somebody bringing it back wants to be rid of the backups after that. If it
	// does not all come back, those are what is left of it.
	restoring := func() string {
		of := sourceID
		if _, id, ok := strings.Cut(key, "/rest:"); ok && of == "" {
			of = id // which the folder is brought back with
		}
		if !comingBack(key, of, snapshotIDs) {
			return ""
		}
		return name + " is being restored. Delete its backups once that has finished, and you have seen that everything came back."
	}
	if why := restoring(); why != "" {
		return why
	}

	// Nor once one has ended that was at it while the question was open, which with
	// several storages can be for hours. Its backup was on the list by then, and
	// the files still here. Whoever said yes to that has not said yes to losing
	// what brings them back.
	overtaken := func(cfg *config.Config) string {
		src, _ := cfg.Source(sourceID)
		as := src.ArchiveIn(repoName)
		if as == "" || as == archivedAs || !slices.Contains(snapshotIDs, as) {
			return ""
		}
		return name + " was archived after you were asked about this, so its files are not on this PC any more, " +
			"and one of these backups is what brings them back. Nothing was deleted. " +
			"Open the delete again to see what it would remove now."
	}
	if why := overtaken(cfg); why != "" {
		return why
	}

	recordedAs := cmp.Or(sourceID, key)

	return runner.enqueue("delete", name, key, func(ctx context.Context) {
		start := time.Now()
		var left remains
		record := func(outcome history.Outcome, msg string) {
			recordRun(history.Run{
				Started: start, Duration: time.Since(start), Action: history.ActionDelete,
				SourceID: recordedAs, SourceName: name, Repo: repoName,
				Outcome: outcome, ErrorMessage: msg, Emptied: left.nothing, Left: left.last,
			})
		}

		// It has waited in the queue, and the settings above were read before what
		// is stored was, which can take a minute. So look again.
		now, err := a.cfg()
		if err != nil {
			msg := "Spareshelf could not look up whether " + name + " has been archived since, so nothing was deleted: " + err.Error()
			record(history.OutcomeFailed, msg)
			runner.finish(ctx, true, msg)
			return
		}
		if why := cmp.Or(overtaken(now), restoring()); why != "" {
			record(history.OutcomeCancelled, why)
			runner.finish(ctx, true, why)
			return
		}
		// Nor has whoever said yes to deleting one copy of several said yes to deleting the
		// last. In the time it waited, a check can have found damage in the other storage,
		// somebody can have deleted it there, or the folder has gone from this disk.
		if !lastCopy {
			runner.progress(ctx, func(s *JobState) { s.Phase = makingSure + "this is not the only copy" })
			why, err := lastNow(ctx, now, repo, repoName, key, snapshotIDs)
			switch {
			case ctx.Err() != nil:
				record(history.OutcomeCancelled, text(context.Cause(ctx)))
				runner.finish(ctx, true, text(context.Cause(ctx)))
				return
			case err != nil:
				msg := "Spareshelf could not look up whether these are the only backups of " + name + ", so nothing was deleted. " + capital(text(err))
				record(history.OutcomeFailed, msg)
				runner.finish(ctx, true, msg)
				return
			case why != "":
				msg := sentences("Nothing was deleted, because these may be the only copy of "+name+" by now", why,
					"Open the delete again to see what it would remove now")
				record(history.OutcomeCancelled, msg)
				runner.finish(ctx, true, msg)
				return
			}
		}

		// Turned off in the middle of it, the PC would take what is gone for somebody else's doing.
		defer begin(history.Run{Started: start, Action: history.ActionDelete, SourceID: recordedAs, SourceName: name, Repo: repoName})()
		// What a repair that was cut off had stored can be of these files as well, and nothing
		// else shows that it is there. Repairs and deletions never run at the same time.
		going := snapshotIDs
		if snaps, err := repo.Snapshots(ctx); err != nil {
			log.Printf("delete: could not look for what a repair of %s left: %v", repoName, err)
		} else {
			going = slices.Clone(snapshotIDs)
			for _, s := range mending(now, repoName, snaps) {
				going = append(going, s.ID)
			}
		}
		// Nor could it say later that the archive did not get lost. That is written down before.
		src, _ := now.Source(sourceID)
		drops := sourceID != "" && dropsArchive(src, repoName, snapshotIDs)
		goes := func(so bool) {
			if err := a.updateCfg(func(c *config.Config) error { return c.ArchiveGoes(sourceID, repoName, so) }); err != nil {
				log.Printf("delete: that the archive of %s goes from %s could not be written down: %v", name, repoName, err)
			}
		}
		if drops {
			goes(true)
		}
		res := maintenance.Delete(ctx, repo, window, going, repackAtMost(repo),
			func(ph maintenance.Phase) {
				runner.progress(ctx, func(s *JobState) { s.Phase = string(ph) })
			})

		err = res.Err()
		if !res.Closed {
			log.Printf("maintenance: FAILED TO CLOSE the window for %s: %v", repoName, res.CloseErr)
		}
		left.asked = len(snapshotIDs)
		var cerr error
		if res.Began {
			runner.progress(ctx, func(s *JobState) { s.Phase = "looking up what is left" })
			left, cerr = a.afterDelete(now, repo, repoName, sourceID, snapshotIDs, err == nil)
		} else if drops {
			goes(false)
		}
		if err != nil {
			msg := cutOff(res, len(snapshotIDs), left.asked)
			record(classify(err, 0), msg)
			runner.finish(ctx, true, msg)
			go files.relist() // some of what it lists may be gone
			return
		}

		record(history.OutcomeSuccess, "")
		invalidateViews()
		msg := fmt.Sprintf("%s deleted from %s — %s removed%s",
			name, repoName, count(len(snapshotIDs), "backup", "backups"), lockedAgain(window))
		if left.others > 0 {
			msg = fmt.Sprintf("%s of %s deleted from %s, %s still there%s", count(len(snapshotIDs), "backup", "backups"),
				name, repoName, count(left.others, "other is", "others are"), lockedAgain(window))
		}
		if cerr != nil {
			// The delete happened; only the bookkeeping did not, which leaves
			// a Restore button for something no longer stored.
			log.Printf("delete: %s is gone but the archive mark could not be cleared: %v", name, cerr)
			msg += ". Spareshelf could not update its settings (" + cerr.Error() +
				"), so it may still offer to restore it: check that the settings file can be written."
		}
		runner.finish(ctx, false, msg)
		// The Files screen should not go on listing what was just deleted for
		// the time a debounced relist waits.
		go files.relist()
	})
}

// remains is what a delete left of a folder's backups.
type remains struct {
	asked   int       // how many of those it was to delete are still stored, or -1 where nobody knows
	others  int       // how many more of a folder's there are, which it was not to delete
	nothing bool      // none is that says anything of the folder; see history.Run.Emptied
	last    time.Time // when the last one there was, otherwise; see history.Run.Left
}

// afterDelete looks up what a delete left, however it ended.
//
// A folder with nothing left in storage is no longer archived: it is nothing,
// and its Restore button could not work. That goes by what is there, not by
// what was asked for. An archive that finished after the question was asked
// made a backup this delete did not touch, which is now the only copy. And a
// delete cut off part way may have taken the archive and left older backups,
// which Restore can still use; trying again then deletes those, the archive no
// longer among them, and going by its ID the mark stayed for good.
//
// This is about the one storage. Archived to others as well, the folder still is.
func (a *App) afterDelete(cfg *config.Config, repo *restic.Repo, repoName, sourceID string, asked []string, done bool) (left remains, err error) {
	// Its own context: cancelling is one way a delete is cut off.
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	when := time.Now()
	snaps, lerr := repo.Snapshots(ctx)
	stored := false
	for _, s := range snaps {
		if slices.Contains(asked, s.ID) {
			left.asked++
		}
		if restic.SourceOf(s.Tags) == sourceID && madeBy(cfg, repoName, s) == "" {
			if stored = true; !slices.Contains(asked, s.ID) {
				left.others++
			}
		}
	}
	if lerr != nil {
		log.Printf("delete: could not look up what is left: %v", lerr)
		left.asked = -1
	}
	switch {
	case sourceID == "", lerr != nil && !done:
		return left, nil
	case stored:
		left.last = newContents(when, groupSnapshots(cfg, repoName, snaps)).last(cfg, repoName, sourceID)
		left.nothing = left.last.IsZero()
		// The archive goes first and the space it took after that, which can take long and be cut
		// off. So this goes by what is there as well.
		drops := func(src config.Source) bool { return dropsArchive(src, repoName, asked) }
		if !slices.ContainsFunc(cfg.Sources, func(s config.Source) bool { return s.ID == sourceID && drops(cfg.Resolve(s)) }) {
			return left, nil
		}
		return left, a.updateCfg(func(c *config.Config) error {
			src, _ := c.Source(sourceID)
			as := src.ArchiveIn(repoName)
			if !drops(src) || slices.ContainsFunc(snaps, func(s restic.Snapshot) bool {
				return strings.HasPrefix(s.ID, as) || strings.HasPrefix(s.Original, as)
			}) {
				return c.ArchiveGoes(sourceID, repoName, false)
			}
			return c.DropArchive(sourceID, repoName)
		})
	}
	left.nothing = true
	return left, a.updateCfg(func(c *config.Config) error {
		src, _ := c.Source(sourceID)
		// Not looked up after all, so what was deleted has to do.
		if as := src.ArchiveIn(repoName); lerr != nil && as != "" && !slices.Contains(asked, as) {
			return nil
		}
		// Other storage can be on record as having it too, and have lost it. Whoever deletes the
		// last there is on purpose is not to be told that it is lost.
		if l := lostOf(lostArchives(c), sourceID); src.Archived && src.GoesTo(repoName) && l.ID != "" &&
			!slices.ContainsFunc(slices.Concat(l.In, l.older()), func(in string) bool { return in != repoName }) {
			return c.SetArchived(sourceID)
		}
		return c.LoseArchive(sourceID, repoName)
	})
}

// dropsArchive reports whether the backup in repoName that a resolved source is archived as is one
// of these.
func dropsArchive(src config.Source, repoName string, ids []string) bool {
	as := src.ArchiveIn(repoName)
	return src.Archived && as != "" && slices.ContainsFunc(ids, func(id string) bool { return strings.HasPrefix(id, as) })
}

// cutOff says why a delete did not get through, and what it had deleted by
// then: of asked backups, left are still stored, or -1 when that is not known.
func cutOff(res maintenance.Result, asked, left int) string {
	why := text(res.Err())
	if errors.Is(res.Err(), errCancelled) {
		if left == asked {
			return why // the job bar says that it was cancelled
		}
		why = "Cancelled"
	}
	why = strings.TrimRight(why, ".") + ". "
	switch {
	case left == asked:
		return why + "Nothing was deleted."
	case left < 0:
		return why + "Some of its backups may be gone already: look in Files once the storage can be read."
	case left > 0:
		return why + fmt.Sprintf("%d of %d backups were deleted before it stopped. Delete it again to remove the rest.", asked-left, asked)
	case res.PruneErr != nil:
		return why + "Its backups are gone, but the space they took is not free yet: the next cleanup that deletes something frees it."
	}
	return why + "Its backups are gone."
}
