// Command spareshelf archives selected data to a restic repository. This is the
// headless core; the GUI drives the same packages.
package main

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/coverage"
	"github.com/catualus/spareshelf/internal/history"
	"github.com/catualus/spareshelf/internal/procgroup"
	"github.com/catualus/spareshelf/internal/restic"
	"github.com/catualus/spareshelf/internal/restore"
	"github.com/catualus/spareshelf/internal/secrets"
	"github.com/catualus/spareshelf/internal/storage"
	"golang.org/x/term"
)

func main() {
	if restic.AnswerSSH() {
		return
	}
	// Tie restic and its ssh child to this process, so killing this one does
	// not leave a backup running headless with the repository locked.
	if err := procgroup.Init(); err != nil {
		fmt.Fprintln(os.Stderr, "warning:", err)
	}
	// Ctrl-C cancels the restic child too, so a half-written pack is cleaned up
	// by restic itself rather than left for the next run to trip over.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	err := run(ctx, os.Args[1:]...)
	stop()
	// An older copy of the settings was used throughout, whatever came of it:
	// that is why a folder added since is not there. The app shows this too.
	if note := config.Recovered(); note != "" {
		fmt.Fprintln(os.Stderr, "warning:", note)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		if _, ok := errors.AsType[*storage.NoSecretError](err); ok {
			fmt.Fprintln(os.Stderr, "`spareshelf setup` asks for it too")
		}
		os.Exit(exitCode(err))
	}
}

// lacksError is a backup that was made and that something is missing from.
type lacksError struct{ what string }

func (e lacksError) Error() string { return "not all of it was stored: " + e.what }

// exitCode is what the program ends with where something is wrong: 3 if that is no more than
// what a backup lacks, as restic has it, and else 1.
func exitCode(err error) int {
	if several, ok := err.(interface{ Unwrap() []error }); ok {
		for _, one := range several.Unwrap() {
			if exitCode(one) != 3 {
				return 1
			}
		}
		return 3
	}
	if _, ok := errors.AsType[lacksError](err); ok {
		return 3
	}
	return 1
}

// openRepo is a configured repository as this command uses it.
func openRepo(c *config.Config, name string, conns int) (*restic.Repo, error) {
	r, ok := c.Repo(name)
	if !ok && len(c.Repos) == 0 {
		return nil, fmt.Errorf("%w; `spareshelf setup` says how to add it", config.ErrNoStorage)
	}
	if !ok {
		return nil, fmt.Errorf("no repo %q", name)
	}
	repo, err := storage.Open(c, r)
	if err != nil {
		return nil, err
	}
	repo.Connections = conns
	// The same treatment the GUI gives a repository another machine writes to:
	// never a backup target, and a lock held by that machine is waited for.
	if r.External {
		repo.NoBackup = true
		repo.RetryLock = 5 * time.Minute
		repo.Connections = 2
	}
	return repo, nil
}

func cmdSetup() error {
	cfg, err := config.Load()
	if errors.Is(err, config.ErrNoConfig) {
		cfg = config.Default("")
		if err := cfg.Save(); err != nil {
			return err
		}
		p, _ := config.Path()
		fmt.Println("wrote", p)
	} else if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if _, err := restic.BinaryVersion(ctx, cfg.ResticBinary); err != nil {
		return fmt.Errorf("restic isn't installed, or doesn't run (%w): install Spareshelf again, which brings it", err)
	}

	store, err := secrets.DefaultStore()
	if err != nil {
		return err
	}

	for _, r := range cfg.Repos {
		if r.TakenBack != nil {
			continue
		}
		if err := askSecret(store, r, r.Secret, "password", strings.TrimSpace); err != nil {
			return err
		}
		if r.Account != "" {
			clean := func(secret string) string { return storage.Typed(r, secret) }
			if err := askSecret(store, r, r.AccountSecret(), storage.SecretWords(r), clean); err != nil {
				return err
			}
		}
	}

	if cfg.FirstBackupRepo() == "" {
		p, err := config.Path()
		if err != nil {
			return err
		}
		fmt.Printf(`
No storage has been set up yet, so there is nowhere to back anything up to.
Add some in Spareshelf's own window, under Settings, or by hand:
  1. make a restic repository:  restic -r D:/Backups init
  2. write it into %s
     by changing  "repos": []
     to           "repos": [{"name": "mine", "url": "D:/Backups"}]
  3. run this again to store its password
`, p)
		return nil
	}

	fmt.Println("\nReminder: DPAPI binds these to this Windows user on this machine.")
	fmt.Println("They do not replace your recovery sheet. Keep the passwords somewhere other than this PC too.")
	return nil
}

// askSecret asks for one of a repository's secrets and stores it under name,
// unless there is one there already. what is the word for it, and clean takes
// off what a paste brings along.
func askSecret(store *secrets.Store, r config.Repo, name, what string, clean func(string) string) error {
	if store.Has(name) {
		fmt.Printf("%-10s %s already stored\n", r.Name, what)
		return nil
	}
	fmt.Printf("%s for repo %q (%s)\n", what, r.Name, r.URL)
	secret, err := readPassword("  type or paste it: ")
	if err != nil {
		return err
	}
	if secret = clean(secret); secret == "" {
		fmt.Println("  skipped")
		return nil
	}
	if err := store.Set(name, secret); err != nil {
		return err
	}
	fmt.Println("  stored, DPAPI-wrapped")
	return nil
}

// piped is what a script sends instead of someone typing. One reader for all of
// it, since it may take in more than the line it is asked for.
var piped = bufio.NewReader(os.Stdin)

// readPassword reads a line without echoing. Falls back to a plain read when
// stdin is not a terminal, so the command still works when driven by a script.
func readPassword(prompt string) (string, error) {
	fmt.Print(prompt)
	if fd := int(os.Stdin.Fd()); term.IsTerminal(fd) {
		b, err := term.ReadPassword(fd)
		fmt.Println()
		return string(b), err
	}
	line, err := piped.ReadString('\n')
	if line != "" {
		err = nil // the last line of a file may have no end
	}
	return strings.TrimRight(line, "\r\n"), err
}

// cmdBackup backs a source up into all of its storages. force reads every file again
// instead of trusting its size and date: an incremental run skips almost everything, and says
// nothing of how fast it could read. readers is how many it reads at once, or 0 for what the
// settings say.
func cmdBackup(ctx context.Context, name string, force bool, readers int) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	src, ok := cfg.Source(name)
	switch {
	case !ok:
		there := ""
		for _, s := range cfg.Sources {
			there += fmt.Sprintf("\n  %-30s %s", s.ID, s.Name)
		}
		return fmt.Errorf("no source %q. The ones there are:%s", name, cmp.Or(there, " none"))
	case src.Archived:
		return fmt.Errorf("%s is archived, so its files are not on this PC. Bring it back in Spareshelf's window first", src.Name)
	case len(src.Paths) == 0:
		return fmt.Errorf("source %q has no paths configured", name)
	}

	// Each storage that it goes to gets a backup of its own, and one that is in the way of
	// its own does not keep the others from theirs.
	var failed []error
	for _, in := range src.Each() {
		repo, err := backupTarget(cfg, in.Repo)
		if err == nil {
			err = backup(ctx, cfg, in, repo, restic.BackupOptions{
				Force: force, ReadConcurrency: cmp.Or(readers, cfg.Settings.ReadConcurrency),
			})
		}
		if ctx.Err() != nil {
			return errors.Join(append(failed, cmp.Or(err, ctx.Err()))...)
		}
		if err != nil && len(src.Also) > 0 {
			err = fmt.Errorf("%s: %w", in.Repo, err)
		}
		if err != nil {
			failed = append(failed, err)
		}
	}
	return errors.Join(failed...)
}

// backupTarget opens a repository to back up into.
func backupTarget(cfg *config.Config, name string) (*restic.Repo, error) {
	if r, ok := cfg.Repo(name); ok && r.NeedsSheet() {
		return nil, fmt.Errorf("the recovery sheet for “%s” has not been saved yet. Save it in Spareshelf's window first: "+
			"without it, nobody can open what is stored there once this PC is gone", r.Name)
	}
	return openRepo(cfg, name, cfg.Settings.Connections)
}

// followed is the paths of a source, given for the storage that repo opens, and the targets of
// the links in them: restic does not follow links, so those become paths of their own. Which of
// them do goes by what is in that storage already.
func followed(ctx context.Context, cfg *config.Config, src config.Source, repo *restic.Repo) ([]string, []coverage.Link) {
	if src.FollowLinks != nil && !*src.FollowLinks {
		return src.Paths, nil
	}
	snaps, err := repo.Snapshots(ctx, "source="+src.ID)
	if err != nil && ctx.Err() == nil {
		fmt.Printf("  ! what its backups so far have in them could not be read: %v\n", err)
	}
	var had []string
	for _, s := range snaps {
		if cfg.Mine(src.Repo, s.Hostname) {
			had = append(had, s.Paths...)
		}
	}
	// Stopped meanwhile, it is the source's own paths, and the backup says that it was stopped.
	expanded, links, _ := coverage.Expand(ctx, src.Paths, src.Excludes, had)
	for _, l := range links {
		fmt.Printf("  following %s -> %s\n", l.Path, l.Target)
	}
	return expanded, links
}

// backup backs a source up into the one storage that it is given for. how says how to read it.
func backup(ctx context.Context, cfg *config.Config, src config.Source, repo *restic.Repo, how restic.BackupOptions) error {
	paths, links := followed(ctx, cfg, src, repo)
	fmt.Printf("backing up %d path(s) into %s\n", len(paths), src.Repo)
	start := time.Now()
	var missed coverage.Missed

	end := begin(history.Run{
		Started: start, Action: history.ActionBackup,
		SourceID: src.ID, SourceName: src.Name, Category: src.Category, Repo: src.Repo,
	})
	how.Tags, how.Excludes = append([]string{"source=" + src.ID}, src.Tags...), src.Excludes
	notHere, err := coverage.OnlyOnline(ctx, src, paths, func() ([]restic.Snapshot, error) {
		snaps, err := repo.Snapshots(ctx, "source="+src.ID)
		return slices.DeleteFunc(snaps, func(s restic.Snapshot) bool { return !cfg.Mine(src.Repo, s.Hostname) }), err
	}, coverage.StoredIn(repo))
	notHere.Apply(&how)
	heard := func(ev restic.Event) {
		switch e := ev.(type) {
		case restic.Status:
			printStatus(e)
		case restic.Sizing:
			fmt.Printf("\r\033[K  checking that it fits  %5.1f%%", e.Percent*100)
		case restic.ErrorEvent:
			missed.Add(e)
			fmt.Printf("\r\033[K  ! %s: %s\n", e.Item, e.Message)
		}
	}
	if notHere.Files > 0 {
		fmt.Printf("  leaving out %d file(s) that are only online, %s\n", notHere.Files, humanBytes(notHere.Bytes))
	}
	if notHere.Dropped > 0 {
		fmt.Printf("  earlier backups have %d of those, and this one would have to download them\n", notHere.Dropped)
	}
	var sum *restic.BackupSummary
	if err == nil {
		sum, err = repo.Backup(ctx, paths, how, heard)
	}
	fmt.Print("\r\033[K")
	// A backup with no files in it is not a copy of anything, however it went.
	if err == nil && sum.FilesProcessed == 0 {
		if why := coverage.NothingStored(src, paths, repo.Never, missed); why != "" {
			err = errors.New(why)
		}
	}
	without := ""
	if err == nil {
		without = missed.Say(links)
	}

	// Record the run whatever happened. A failed backup is exactly the thing
	// the dashboard must show, so recording only successes would make the
	// status screen lie by omission.
	var full *restic.NoRoomError
	var cut *restic.UnfinishedError
	var closed *storage.ClosedError
	var dropped []string
	if err == nil {
		dropped = notHere.Warnings()
	}
	record(history.Run{
		Started: start, Duration: time.Since(start), Action: history.ActionBackup,
		SourceID: src.ID, SourceName: src.Name, Category: src.Category, Repo: src.Repo, Warnings: dropped,
		Outcome: outcome(ctx, err, missed.Count()), ErrorCount: missed.Count(), Missing: missed.Gone,
		SnapshotID:   snapshotID(sum),
		Files:        filesProcessed(sum),
		BytesTotal:   bytesProcessed(sum),
		BytesStored:  bytesStored(sum),
		ErrorMessage: cmp.Or(errText(ctx, err), without),
		NoRoom:       errors.As(err, &full) && !full.Others,
		Stopped:      errors.As(err, &closed) && !closed.TakenBack,
		Unfinished:   errors.As(err, &cut),
	})
	end()

	if err != nil {
		return err
	}

	fmt.Printf("snapshot %s in %s\n", sum.SnapshotID[:12], time.Since(start).Round(time.Second))
	fmt.Printf("  %s processed, %s new, %s uploaded\n",
		humanBytes(sum.BytesProcessed), humanBytes(sum.DataAdded), humanBytes(sum.DataAddedPack))
	if sum.BytesProcessed > 0 && sum.Duration > 0 {
		mbit := float64(sum.DataAddedPack) * 8 / 1e6 / sum.Duration.Seconds()
		fmt.Printf("  upload rate %.0f Mbit/s\n", mbit)
	}
	if without != "" {
		return lacksError{without}
	}
	return nil
}

func printStatus(s restic.Status) {
	line := fmt.Sprintf("  %5.1f%%  %s / %s  %d/%d files",
		s.Percent*100, humanBytes(s.BytesDone), humanBytes(s.Bytes), s.FilesDone, s.Files)
	if s.Remaining > 0 {
		line += "  eta " + s.Remaining.Round(time.Second).String()
	}
	fmt.Printf("\r\033[K%s", line)
}

func cmdSnapshots(ctx context.Context, repoName, tag string) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	repo, err := openRepo(cfg, repoName, 0)
	if err != nil {
		return err
	}
	var tags []string
	if tag != "" {
		tags = []string{tag}
	}
	snaps, err := repo.Snapshots(ctx, tags...)
	if err != nil {
		return err
	}
	if len(snaps) == 0 {
		fmt.Println("no snapshots")
		return nil
	}
	// The PC as well as the tags: two that share a repository tag theirs alike.
	for _, s := range snaps {
		fmt.Printf("%s  %s  %-15s  %-18s  %s\n",
			s.ShortID, s.Time.Local().Format("2006-01-02 15:04"), s.Hostname,
			strings.Join(s.Tags, ","), strings.Join(s.Paths, " "))
	}
	return nil
}

// cmdRestore restores a snapshot into target, or with none given to where it was.
func cmdRestore(ctx context.Context, repoName, id, target string, verify bool) error {
	inPlace := target == ""
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	repo, err := openRepo(cfg, repoName, restic.SeedConnections)
	if err != nil {
		return err
	}

	// Through internal/restore, which is the path the GUI uses. Calling
	// repo.Restore directly here would mean the command available for a restore
	// drill exercised different code from the button someone actually presses —
	// and a drill that does not test the real path proves nothing about it.
	//
	// Verification is on by default; --fast opts out.
	opt := restore.Options{Verify: verify}
	emit := func(ev restic.Event) {
		switch e := ev.(type) {
		case restic.Status:
			printStatus(e)
		case restic.ReadingBack:
			fmt.Print("\r\033[K  comparing what came back with the backup")
		}
	}

	// As with restic, one folder of a snapshot is that after a colon.
	id, folder, only := strings.Cut(id, ":")
	if only && inPlace {
		return errors.New("--in-place puts all of a snapshot back, and not one folder of it")
	}
	snap, err := snapshotOf(ctx, cfg, repo, repoName, id)
	if err != nil {
		return err
	}
	if inPlace && id == "latest" && !cfg.Mine(repoName, snap.Hostname) {
		return fmt.Errorf("the last one in %s is %s, and it is not of this PC but of %s. If its files are to go in place here, give that ID",
			repoName, snap.ShortID, snap.Hostname)
	}

	// Say what is about to be restored and, in place, overwritten: every file in the
	// snapshot is put back over the copy on disk, and files that it does not hold are kept.
	where, what := "into "+target, snap.Paths
	if inPlace {
		where = "IN PLACE (files in the snapshot overwrite those on disk; others are kept)"
	}
	if only {
		what = []string{folder}
	}
	fmt.Printf("restoring %s, made on %s by %s, %s:\n", snap.ShortID, snap.Time.Local().Format("2006-01-02 15:04"), snap.Hostname, where)
	for _, p := range what {
		fmt.Printf("  %s\n", p)
	}

	var res *restore.Result
	if inPlace {
		res, err = restore.ToOriginal(ctx, repo, snap.ID, snap.Paths, opt, emit)
	} else {
		what := snap.ID
		opt.Paths, opt.Name = snap.Paths, "from backup "+snap.Time.Local().Format("2006-01-02 15.04")
		if only {
			what, opt.Paths = what+":"+folder, nil
		}
		res, err = restore.ToFolder(ctx, repo, what, target, opt, emit)
	}
	fmt.Print("\r\033[K")
	if res == nil {
		res = &restore.Result{}
	}
	if len(res.Unsound) > 0 {
		parts := restore.PartsOf(res.Unsound, history.Parts)
		record(history.Run{
			Started: time.Now(), Action: history.ActionCheck,
			SourceID: history.RepoID(repoName), SourceName: repoName, Repo: repoName, Part: parts[0], Also: parts[1:],
			Outcome: history.OutcomeFailed, ErrorMessage: "Found by a restore: " + restore.Without(res.Unsound), Damaged: true,
		})
	}
	if err != nil {
		if res.Left != "" {
			fmt.Printf("what had come by then is in %s, where files may still be incomplete\n", res.Left)
			if !only { // of which nobody can tell later whether it was the same folder
				fmt.Printf("restoring %s into %s once more goes on from there\n", snap.ShortID, target)
			}
		}
		return err
	}
	noun := "files"
	if res.Files == 1 {
		noun = "file"
	}
	fmt.Printf("restored %d %s, %s into %s\n", res.Files, noun, humanBytes(res.Bytes), res.Target)
	if res.Doubt != "" {
		fmt.Printf("  warning: %s\n", res.Doubt)
	}
	for _, w := range res.Warnings {
		fmt.Printf("  warning: %s\n", w)
	}
	for _, l := range res.Lost {
		fmt.Printf("  missing: %s: %s\n", restic.LocalPath(l.Path), l.Why)
	}
	if len(res.Lost) > 0 {
		return errors.New("not all of it came back: " + restore.Without(res.Lost))
	}
	return nil
}

// snapshotOf is the snapshot that somebody means by its ID, the beginning of that, or "latest".
//
// That is the last one of this PC. It was the last of all, and where two PCs share a storage and
// their users have the same name, the other's files went over those here. Only where another
// machine is the one to write to a storage is there none but that one's.
func snapshotOf(ctx context.Context, cfg *config.Config, repo *restic.Repo, repoName, id string) (*restic.Snapshot, error) {
	snaps, err := repo.Snapshots(ctx)
	if err != nil {
		return nil, err
	}
	if id != "latest" {
		return byID(snaps, repoName, id)
	}
	// What a repair that was cut off had stored is no backup of anything.
	snaps = slices.DeleteFunc(snaps, restic.Snapshot.Mending)
	if len(snaps) == 0 {
		return nil, fmt.Errorf("there is no snapshot in %s", repoName)
	}
	r, _ := cfg.Repo(repoName)
	var others []string
	for _, s := range snaps {
		if !r.External && !cfg.Mine(repoName, s.Hostname) && !slices.Contains(others, s.Hostname) {
			others = append(others, s.Hostname)
		}
	}
	snaps = slices.DeleteFunc(snaps, func(s restic.Snapshot) bool { return slices.Contains(others, s.Hostname) })
	if len(snaps) == 0 {
		return nil, fmt.Errorf("no snapshot in %s is of this PC, which is %s there. They are of %s: `spareshelf snapshots %s` lists them, so give the ID of one",
			repoName, cfg.NameIn(repoName), strings.Join(others, ", "), repoName)
	}
	last := slices.MaxFunc(snaps, func(a, b restic.Snapshot) int { return a.Time.Compare(b.Time) })
	return &last, nil
}

// byID is the one of these snapshots that has that ID, or one that begins like it. Nothing at
// all begins every ID, and would be the one snapshot of a storage that has no more.
func byID(snaps []restic.Snapshot, repoName, id string) (*restic.Snapshot, error) {
	if id == "" {
		return nil, errors.New("an ID is missing: give at least how it begins")
	}
	snaps = slices.DeleteFunc(slices.Clone(snaps), func(s restic.Snapshot) bool { return !strings.HasPrefix(s.ID, id) })
	switch len(snaps) {
	case 0:
		return nil, fmt.Errorf("no snapshot %q in %s", id, repoName)
	case 1:
		return &snaps[0], nil
	}
	return nil, fmt.Errorf("%d snapshots in %s begin with %q, so give more of the ID", len(snaps), repoName, id)
}

// readable reports whether restic knows how much of the data a check with that subset is to
// read back: a part of several, a share or a size.
func readable(subset string) bool {
	if n, of, cut := strings.Cut(subset, "/"); cut {
		part, err := strconv.ParseUint(n, 10, 0)
		parts, perr := strconv.ParseUint(of, 10, 0)
		return err == nil && perr == nil && 1 <= part && part <= parts && parts <= 256
	}
	if share, cut := strings.CutSuffix(subset, "%"); cut {
		f, err := strconv.ParseFloat(share, 64)
		return err == nil && f > 0 && f <= 100
	}
	size, err := strconv.ParseUint(strings.TrimRight(subset, "bBkKmMgGtT"), 10, 63)
	return err == nil && size > 0 && len(strings.TrimLeft(subset, "0123456789")) == 1
}

// partRead is which part of the data a check with that subset reads back, as Spareshelf counts
// them, or whether it reads all of it. Of "5%" nobody can say which it was.
func partRead(subset string) (part int, whole bool) {
	var parts int
	if n, _ := fmt.Sscanf(subset, "%d/%d", &part, &parts); n == 2 {
		switch parts {
		case 1:
			return 0, true
		case history.Parts:
			return part, false
		}
	}
	return 0, subset == "100%"
}

func cmdCheck(ctx context.Context, repoName, subset string) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	repo, err := openRepo(cfg, repoName, 0)
	if err != nil {
		return err
	}
	if subset != "" {
		fmt.Printf("checking %s including %s of pack data\n", repoName, subset)
	} else {
		fmt.Printf("checking %s (metadata only)\n", repoName)
	}
	start := time.Now()
	var errCount int
	err = repo.Check(ctx, subset, func(ev restic.Event) {
		if e, ok := ev.(restic.ErrorEvent); ok {
			errCount++
			fmt.Printf("  ! %s\n", e.Message)
		}
	})

	// Recorded so the dashboard's "last verified" is true whichever front end
	// ran it. A check that happened but is not in the log reads as one that
	// never happened, which is the same wrong answer as never checking.
	part, whole := partRead(subset)
	record(history.Run{
		Started: start, Duration: time.Since(start), Action: history.ActionCheck,
		SourceID: history.RepoID(repoName), SourceName: repoName, Repo: repoName,
		Part: part, Whole: whole,
		Outcome:      outcome(ctx, err, errCount),
		ErrorCount:   errCount,
		ErrorMessage: errText(ctx, err),
		Damaged:      err != nil && restic.Damaged(err.Error()),
	})

	if err != nil {
		return err
	}
	fmt.Println("no errors found")
	if runs, err := history.Default(); err == nil {
		if known, err := runs.LastDamaged(); err == nil {
			for _, part := range known[repoName].Parts {
				fmt.Printf("there was damage in a part of the data that this did not read: spareshelf check %s %d/%d\n",
					repoName, part, history.Parts)
			}
		}
	}
	return nil
}

func cmdStats(ctx context.Context, repoName string) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	repo, err := openRepo(cfg, repoName, 0)
	if err != nil {
		return err
	}
	s, err := repo.Stats(ctx, "raw-data")
	if err != nil {
		return err
	}
	fmt.Printf("%s: %s in %d blobs across %d snapshot(s)\n",
		repoName, humanBytes(s.TotalSize), s.TotalBlobCount, s.SnapshotsCount)
	return nil
}

func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}
