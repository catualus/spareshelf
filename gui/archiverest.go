package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/catualus/spareshelf/internal/archive"
	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/restic"
)

// What is in an archived folder on this PC all the same can be archived as well: what was in
// use or changed as the folder was, and stayed for that, and what was saved there since. None of
// it is backed up otherwise, and it goes on taking up the space that was to be freed.
//
// The archive itself cannot take anything more in, since a backup is never changed, and one of
// the whole folder can't be made without the files that are in storage only. So this makes a
// small one beside it, and the folder comes back from both; see bringing.withRest.

// restTag marks such an archive. It is none of the folder's own backups: as the newest of
// those it would be taken for how the folder was last, with next to nothing in it.
const restTag = "rest="

// isApart reports whether backups of this kind hold only a part of their folder each, beside the
// ones of all of it.
func isApart(kind string) bool { return kind == "aged" || kind == "rest" }

// StartArchiveRest archives what is left of an archived folder on this PC, in every storage
// that the folder is archived in, and then deletes it here. What the folder skips stays.
func (a *App) StartArchiveRest(sourceID string) string {
	job := a.restJob(sourceID)
	if job.why != "" {
		return job.why
	}
	label := job.src.Name + ": what was left here"
	return runner.enqueue("archive", label, job.src.ID, func(ctx context.Context) {
		job := a.restJob(sourceID)
		if job.why == "" {
			if in, why := noAnswer(job.cfg, job.src); why != "" {
				job.why = fmt.Sprintf("%s has to be in “%s” as well before anything is deleted here, and %s.", restOf(in), in.Repo, why)
			}
		}
		if job.why != "" {
			runner.finish(ctx, job.skip == "", job.why)
			return
		}
		w := &archiving{cfg: job.cfg, src: job.src, to: job.to, label: label, not: restOf(job.src) + " was not archived",
			files: max(1, int(a.PreviewArchiveRest(sourceID).StoredFiles)), start: time.Now()}
		res, err := archive.Run(ctx, w.to, job.src.Paths, archive.Options{
			Tags:      []string{restic.ArchiveTag, restTag + job.src.ID},
			Excludes:  job.src.Excludes,
			NotOnline: job.src.SkipOnline,
			At:        w.next(ctx),
			Looking:   w.looking(ctx),
		}, w.heard(ctx))
		a.restDone(ctx, w, res, err)
	})
}

// PreviewArchiveRest is PreviewArchive for what is left of an archived folder.
func (a *App) PreviewArchiveRest(sourceID string) ArchivePreview {
	out := ArchivePreview{SourceID: sourceID, To: []GoesTo{}}
	job := a.restJob(sourceID)
	if out.Name = job.src.Name; job.why != "" {
		out.Blocker = job.why
		return out
	}
	out.To = goesTo(job.cfg, devicesOf(job.cfg), job.src)
	out.measure(job.cfg, job.src, job.src.Paths)
	if out.StoredFiles == 0 {
		out.Blocker = "There is nothing left of " + job.src.Name + " here that could be archived."
	}
	return out
}

func (a *App) restDone(ctx context.Context, w *archiving, res *archive.Result, err error) {
	partial := w.partly(res, err)
	err = w.over(a, res, err)
	files.soon()
	switch {
	case err == nil:
		runner.finish(ctx, false, sentences(w.done(count(int(res.Deleted), "more file", "more files")+" of "+w.src.Name+" archived", res),
			stillHere(w.src, res.Kept, res.KeptFiles)))
	case partial:
		by := fmt.Sprintf("By then %s had been archived and deleted here. Restore brings back all of %s", count(int(res.Deleted), "more file", "more files"), w.src.Name)
		if errors.Is(err, errCancelled) {
			runner.cancelled(ctx, by)
			return
		}
		runner.finish(ctx, true, sentences(text(err), by))
	case errors.Is(err, errCancelled):
		runner.cancelled(ctx, "")
	default:
		runner.finish(ctx, true, w.told(err))
	}
}

func restOf(src config.Source) string { return "What is left of " + src.Name + " here" }

// restJob reads what archiving the rest of sourceID needs. src is as it is in the storages that
// it is archived in, with those of its folders that are there. why is what is in the way, and
// skip is set where that is nothing to complain about.
func (a *App) restJob(sourceID string) sourceJob {
	cfg, err := a.cfg()
	if err != nil {
		return sourceJob{why: err.Error()}
	}
	src, ok := cfg.Source(sourceID)
	if !ok {
		return sourceJob{why: config.ErrNoFolder.Error()}
	}
	names := src.ArchivedIn()
	switch {
	case !src.Archived:
		return sourceJob{src: src, why: src.Name + " is not archived, so it is backed up as it is", skip: "not archived"}
	case len(names) == 0:
		return sourceJob{src: src, why: "Spareshelf has no note of the backup that " + src.Name + " was archived to, so nothing more is archived with it"}
	case runner.holds("restore", sourceID):
		return sourceJob{src: src, why: src.Name + " is on its way back already", skip: "restored"}
	}
	src.ArchiveSnapshot, src.Repo, src.Also = src.ArchiveIn(names[0]), names[0], names[1:]
	src.Paths = slices.DeleteFunc(slices.Clone(src.Paths), func(p string) bool { _, err := os.Stat(p); return err != nil })
	if len(src.Paths) == 0 {
		return sourceJob{src: src, why: "There is nothing left of " + src.Name + " here", skip: "nothing here"}
	}
	if in, why := noArchive(cfg, unsound(cfg), src); why != "" {
		return sourceJob{src: in, why: restOf(src) + " was not archived: " + why + "."}
	}
	if in := inside(cfg, src); len(in) > 0 {
		return sourceJob{src: src, why: fmt.Sprintf("%s was not archived, because everything in it goes, and %s in it is on the list by itself. "+
			"Free the space of that first, or stop backing it up by itself.", restOf(src), named(in))}
	}
	to, in, why := openAll(cfg, src)
	if why != "" {
		return sourceJob{src: in, why: why}
	}
	return sourceJob{cfg: cfg, src: src, to: to}
}

// archivedSince is what of an archived folder was archived after it, the newest first.
func archivedSince(ctx context.Context, cfg *config.Config, repo *restic.Repo, repoName string, src config.Source) ([]restic.Snapshot, error) {
	snaps, err := repo.Snapshots(ctx, restTag+src.ID)
	if err != nil {
		return nil, err
	}
	// From the times before it came back once there may be others.
	snaps = slices.DeleteFunc(snaps, func(s restic.Snapshot) bool {
		return madeBy(cfg, repoName, s) != "" || !slices.Contains(s.Tags, restTag+src.ID) || !s.Time.After(src.ArchivedAt)
	})
	slices.SortStableFunc(snaps, func(a, b restic.Snapshot) int { return b.Time.Compare(a.Time) })
	return snaps, nil
}

// restRoots gives each of a folder's later archives the same roots, so that they can be shown
// as one: any of them may be of only some of the folder's paths.
func restRoots(g *filesGroup) (roots []string) {
	for _, s := range g.Snaps {
		for _, p := range s.Paths {
			if !slices.ContainsFunc(roots, func(r string) bool { return strings.EqualFold(r, p) }) {
				roots = append(roots, p)
			}
		}
	}
	slices.Sort(roots)
	return roots
}
