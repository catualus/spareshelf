package main

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/history"
	"github.com/catualus/spareshelf/internal/maintenance"
	"github.com/catualus/spareshelf/internal/restic"
)

// forgetting is what forget is to remove, and how.
type forgetting struct {
	// tag and snapshots, of which there is one at most, name what goes instead of what the
	// folders no longer keep: all of this PC's with that tag, or these IDs. That is for tidying
	// duplicates a failed run left behind, where no policy expresses the intent. It is for
	// junk, not for history, so it deliberately ignores retention.
	tag, snapshots string
	// archives is that archives may be among them.
	archives bool
	// prune is to reclaim the space at once.
	prune bool
}

// cmdForget applies retention policies and optionally prunes.
//
// Under an append-only repository this is expected to fail, and that is the
// point. Pruning requires a deliberate maintenance window in which the forced
// command is switched to a writable one. Making the failure loud and
// explaining it beats a cryptic permission error six months from now.
func cmdForget(ctx context.Context, repoName string, what forgetting) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	repo, err := openRepo(cfg, repoName, cfg.Settings.Connections)
	if err != nil {
		return err
	}
	if what.tag != "" || what.snapshots != "" {
		return remove(ctx, cfg, repo, repoName, what)
	}

	fmt.Printf("what each folder keeps in %s:\n", repoName)
	plan, err := planPrune(ctx, cfg, repo, repoName)
	if err != nil {
		return err
	}
	if len(plan.Remove) == 0 {
		fmt.Println("nothing to remove")
		return nil
	}
	r, _ := cfg.Repo(repoName)
	if err := lookFirst(ctx, repo, r); err != nil {
		return err
	}
	if what.prune {
		fmt.Println("pruning (bounded repack, so this cannot become a multi-day job)")
	}
	start := time.Now()
	err = repo.ForgetIDs(ctx, maintenance.IDs(plan.Remove), what.prune, "5G")
	// Without --prune it is no cleanup: what those backups took up is still there. Written down as
	// one, it put off for a month the one that would have freed it.
	if left, known := left(repo, plan.Remove, err); what.prune && (!known || left.gone > 0) {
		record(history.Run{
			Started: start, Duration: time.Since(start), Action: history.ActionPrune,
			SourceID: history.RepoID(repoName), SourceName: repoName, Repo: repoName,
			Outcome: outcome(ctx, err, 0), ErrorMessage: errText(ctx, err), Removed: left.gone,
		})
	}
	if err != nil {
		return refused(ctx, repoName, err)
	}
	done(repoName, what)
	return nil
}

// done says that what was to go is gone, and what becomes of the space that it took up.
func done(repoName string, what forgetting) {
	fmt.Println("done")
	if !what.prune {
		fmt.Printf("their space is freed by the next cleanup, or now by `spareshelf maintain %s`\n", repoName)
	}
}

// refused is why nothing could be removed, with what that means where it is on purpose.
func refused(ctx context.Context, repoName string, err error) error {
	if ctx.Err() != nil {
		return err
	}
	return fmt.Errorf("%w\n\n"+
		"If this repository is append-only, that refusal is working as designed: a compromised or "+
		"buggy client cannot destroy history. `spareshelf maintain %s` opens it, cleans up and closes "+
		"it again, and `spareshelf window %s open` opens it until you close it", err, repoName, repoName)
}

// remove deletes the snapshots that were named, or have that tag.
func remove(ctx context.Context, cfg *config.Config, repo *restic.Repo, repoName string, what forgetting) error {
	var going []restic.Snapshot
	var err error
	if what.tag != "" {
		going, err = tagged(ctx, cfg, repo, repoName, what.tag)
	} else {
		going, err = named(ctx, repo, repoName, what.snapshots)
	}
	if err != nil {
		return err
	}
	show := func(verb string, all []restic.Snapshot) {
		for _, s := range all {
			fmt.Printf("  %s %s  %s  %-15s  %v\n", verb, s.ShortID, s.Time.Local().Format("2006-01-02 15:04"), s.Hostname, s.Paths)
		}
	}
	// What an archive holds was deleted from the PC once it was stored. So it can be all there
	// is, and is nothing that goes because its tag was typed.
	kept, err := archivesOf(ctx, cfg, repo, repoName, going)
	if err != nil {
		return err
	}
	if len(kept) > 0 && !what.archives {
		show("archive", kept)
		return fmt.Errorf("nothing was removed: archives are among these (%d of %d). Their files are not on the PC any more, "+
			"so this can be all there is of them. With --archives they are removed too", len(kept), len(going))
	}

	show("removing", going)
	start := time.Now()
	defer beginRemoving(cfg, repoName, going, start)()
	err = repo.ForgetIDs(ctx, maintenance.IDs(going), what.prune, "0")
	noteRemoved(ctx, cfg, repo, repoName, going, start, err)
	if err != nil {
		return refused(ctx, repoName, err)
	}
	done(repoName, what)
	return nil
}

// archivesOf is which of these are archives. Most have a tag that says so. Of a folder that is
// archived, the one that Spareshelf brings it back from is one without that too, and where no
// other archive of it would be left, so is every backup.
func archivesOf(ctx context.Context, cfg *config.Config, repo *restic.Repo, repoName string, going []restic.Snapshot) ([]restic.Snapshot, error) {
	isOne := func(s restic.Snapshot) bool {
		if slices.Contains(s.Tags, restic.ArchiveTag) {
			return true
		}
		src, aged := folderOf(cfg, repoName, s)
		return aged || src.Archived && s.ID == src.ArchiveIn(repoName)
	}
	snaps, err := repo.Snapshots(ctx)
	if err != nil {
		return nil, err
	}
	safe := map[string]bool{} // the folders of which an archive is left
	for _, s := range snaps {
		if src, aged := folderOf(cfg, repoName, s); !aged && isOne(s) &&
			!slices.ContainsFunc(going, func(g restic.Snapshot) bool { return g.ID == s.ID }) {
			safe[src.ID] = true
		}
	}
	return slices.DeleteFunc(slices.Clone(going), func(s restic.Snapshot) bool {
		src, _ := folderOf(cfg, repoName, s)
		return !isOne(s) && (!src.Archived || safe[src.ID])
	}), nil
}

// tagged is the snapshots with that tag.
//
// A PC sharing the repository files its backups under the same tags as this one, and these are
// removed outright. An external repository holds nothing but another machine's, so there the
// tag is what was meant.
func tagged(ctx context.Context, cfg *config.Config, repo *restic.Repo, repoName, tag string) ([]restic.Snapshot, error) {
	snaps, err := repo.Snapshots(ctx, tag)
	if err != nil {
		return nil, err
	}
	if r, _ := cfg.Repo(repoName); !r.External {
		all := len(snaps)
		snaps = slices.DeleteFunc(snaps, func(s restic.Snapshot) bool { return !cfg.Mine(repoName, s.Hostname) })
		if n := all - len(snaps); n > 0 {
			fmt.Printf("leaving %d made by another PC (--snapshots removes those by ID)\n", n)
		}
	}
	if len(snaps) == 0 {
		return nil, fmt.Errorf("this PC has no snapshots tagged %q in %s", tag, repoName)
	}
	return snaps, nil
}

// named is the snapshots with these IDs, or the beginnings of them.
func named(ctx context.Context, repo *restic.Repo, repoName, list string) ([]restic.Snapshot, error) {
	snaps, err := repo.Snapshots(ctx)
	if err != nil {
		return nil, err
	}
	var out []restic.Snapshot
	for id := range strings.SplitSeq(list, ",") {
		s, err := byID(snaps, repoName, strings.TrimSpace(id))
		if err != nil {
			return nil, err
		}
		if !slices.ContainsFunc(out, func(o restic.Snapshot) bool { return o.ID == s.ID }) {
			out = append(out, *s)
		}
	}
	return out, nil
}

// remains is what is still in a storage once some of it was to be removed.
type remains struct {
	snaps []restic.Snapshot
	gone  int // how many of those that were to go are not there any more
}

// left looks up what there is after going was to be removed, which ended with err. known is
// whether that could be found out.
func left(repo *restic.Repo, going []restic.Snapshot, err error) (is remains, known bool) {
	// Its own context: Ctrl-C is one way in which it can be cut off.
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	snaps, lerr := repo.Snapshots(ctx)
	if lerr != nil {
		fmt.Fprintf(os.Stderr, "warning: could not look up what is left: %v\n", lerr)
		if err == nil {
			is.gone = len(going)
		}
		return is, false
	}
	is.snaps = snaps
	for _, s := range going {
		if !slices.ContainsFunc(snaps, func(o restic.Snapshot) bool { return o.ID == s.ID }) {
			is.gone++
		}
	}
	return is, true
}

// removing is what the history has of a snapshot that is removed: the run of the folder that it
// is of, and that folder, which has no ID where it is none of this PC's.
func removing(cfg *config.Config, repoName string, s restic.Snapshot, start time.Time) (run history.Run, src config.Source, aged bool) {
	src, aged = folderOf(cfg, repoName, s)
	run = history.Run{Started: start, Action: history.ActionDelete, SourceID: src.ID, SourceName: src.Name, Repo: repoName}
	if aged { // which the app has under a name of their own
		run.SourceID, run.SourceName = repoName+"/aged:"+src.ID, src.Name+" — archived recordings"
	}
	return run, src, aged
}

// beginRemoving notes for each folder of this PC that its backups are being deleted. The app
// may look at the storage in the middle of it, and took them for deleted by somebody else. What
// it returns is for after noteRemoved.
func beginRemoving(cfg *config.Config, repoName string, going []restic.Snapshot, start time.Time) (end func()) {
	ends := map[string]func(){}
	for _, s := range going {
		run, src, _ := removing(cfg, repoName, s, start)
		if src.ID != "" && ends[run.SourceID] == nil {
			ends[run.SourceID] = begin(run)
		}
	}
	return func() {
		for _, end := range ends {
			end()
		}
	}
}

// noteRemoved writes down for each folder of this PC that its backups were deleted, as the app
// does when it is the one to do it. What Home says of a folder goes by the history, and it went
// on calling one backed up that had nothing in storage. One that was archived and has nothing
// left there is archived no longer: it is nowhere.
func noteRemoved(ctx context.Context, cfg *config.Config, repo *restic.Repo, repoName string, going []restic.Snapshot, start time.Time, err error) {
	is, known := left(repo, going, err)
	if known && is.gone == 0 {
		return // so there is nothing to say of any
	}
	there := func(id string) bool {
		return slices.ContainsFunc(is.snaps, func(s restic.Snapshot) bool { return s.ID == id })
	}
	noted := map[string]bool{}
	for _, s := range going {
		run, src, aged := removing(cfg, repoName, s, start)
		if src.ID == "" || noted[run.SourceID] || known && there(s.ID) {
			continue
		}
		noted[run.SourceID] = true
		run.Duration, run.Outcome, run.ErrorMessage = time.Since(start), outcome(ctx, err, 0), errText(ctx, err)
		if known && !aged {
			own := slices.DeleteFunc(slices.Clone(is.snaps), func(s restic.Snapshot) bool {
				of, aged := folderOf(cfg, repoName, s)
				return aged || of.ID != src.ID
			})
			run.Left = lastOf(cfg, repoName, src, own)
			run.Emptied = run.Left.IsZero()
			archive := func(s restic.Snapshot) bool {
				as := src.ArchiveIn(repoName)
				return as != "" && (strings.HasPrefix(s.ID, as) || strings.HasPrefix(s.Original, as))
			}
			if dropped := slices.ContainsFunc(going, archive) && !slices.ContainsFunc(own, archive); len(own) == 0 || dropped {
				if err := config.Update(func(c *config.Config) error {
					if len(own) == 0 {
						return c.LoseArchive(src.ID, repoName)
					}
					return c.DropArchive(src.ID, repoName)
				}); err != nil {
					fmt.Fprintf(os.Stderr, "warning: Spareshelf could not take note of what is left of %s in %s: %v\n", src.Name, repoName, err)
				}
			}
		}
		record(run)
	}
}

// folderOf is the folder that a snapshot is of, where that is one of this PC's, and whether
// it is an archive of its old files, which has a tag of its own.
func folderOf(cfg *config.Config, repoName string, s restic.Snapshot) (src config.Source, aged bool) {
	if !cfg.Mine(repoName, s.Hostname) {
		return src, false
	}
	for _, tag := range s.Tags {
		if id, ok := strings.CutPrefix(tag, "aged="); ok {
			src, _ = cfg.Source(id)
			return src, true
		}
	}
	src, _ = cfg.Source(restic.SourceOf(s.Tags))
	return src, false
}

// lastOf is when the newest backup of a folder was that is still there, of these, or zero. By
// the history that can be later than the backup itself, where nothing had changed since. One
// with nothing in it is none, nor is one of where the folder was before.
func lastOf(cfg *config.Config, repoName string, src config.Source, own []restic.Snapshot) (when time.Time) {
	if log, err := history.Default(); err == nil {
		if runs, err := log.Recent(0); err == nil {
			there := history.Newest(runs, func(repo, id string) bool {
				return repo == repoName && slices.ContainsFunc(own, func(s restic.Snapshot) bool { return s.ID == id })
			})
			when = there[history.Place{Source: src.ID, Repo: repoName}].Started
		}
	}
	for _, s := range own {
		here := make([]string, len(s.Paths))
		for i, p := range s.Paths {
			here[i] = cfg.Here(restic.LocalPath(restic.SnapshotPath(p)))
		}
		if !s.Empty() && s.Time.After(when) && restic.OfFolder(here, src.Paths) {
			when = s.Time
		}
	}
	return when
}
