package restic

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/maphash"
	"io"
	"io/fs"
	"math/bits"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Connection counts, measured from one home connection to a Hetzner Storage Box.
// Six streams carried more than four times what one did there. Another line gives
// other figures, but the counts are not arbitrary and should not be "tidied".
//
// Six is the ceiling worth using. Hetzner caps a Storage Box account at 10
// simultaneous connections and documents that exceeding it causes checksum
// errors on upload; restic opens extras for locking and metadata, so 6 leaves
// real headroom. Parallelism also halves the variance, which matters more than
// peak throughput on a multi-hour run.
const (
	SeedConnections  = 6 // bulk work, where throughput dominates
	DeltaConnections = 1 // steady state; also what the append-only rclone path allows
)

// PasswordFunc returns the repository password. It is a func so the production
// implementation can unwrap a DPAPI blob on demand and keep the plaintext out
// of long-lived memory.
type PasswordFunc func() (string, error)

// StaticPassword is for tests and one-shot CLI use. Production uses DPAPI.
func StaticPassword(s string) PasswordFunc {
	return func() (string, error) { return s, nil }
}

// Repo is a restic repository reachable through the restic binary.
type Repo struct {
	Binary      string // path to restic.exe, or empty for the one Program finds
	URL         string // e.g. sftp://ann@nas.local:22/spareshelf
	Password    PasswordFunc
	Connections int    // 0 means SeedConnections
	CacheDir    string // empty means restic's default

	// Host is the name everything stored through here carries: config.Config's
	// PC. Empty leaves it to restic, which uses the computer's name of the
	// moment, so a renamed computer would start its history again.
	Host string
	// Here is where on this PC something belongs that a backup has at path. One that
	// took another PC's place has its folders somewhere else than that one had them:
	// see config.Config.Here. Nil is where it was.
	Here func(path string) string

	// Backend names the restic backend for the -o <backend>.connections option.
	// "sftp" where restic signs in to the server itself, "rclone" where an rclone
	// on the far end serves the repository, which can be append-only.
	Backend string
	// Options are extra -o key=value settings, such as the rclone.program that
	// launches `rclone serve restic --stdio` on the far end.
	Options []string
	// Account signs in to storage that asks who is there before it lets restic
	// at the repository. Nil where the address and the options are enough.
	Account AccountFunc

	// NoBackup refuses Backup outright. It is set for a repository something
	// else writes to, and enforced here rather than at each caller because this
	// is the one place every backup, archive and offload passes through.
	NoBackup bool
	// Never is paths that no backup into this repository may contain: keys
	// kept on USB sticks only. Enforced here for the same reason as NoBackup.
	Never []string
	// Aside is the key vault's paths, whose set-aside files — the old key
	// renamed while a password is added, a file a restore moved out of the
	// way — no backup may contain.
	Aside []string
	// Room is asked before every backup, where somebody gave this PC only so much
	// of their storage, and one that does not fit is refused. Nil is storage
	// without such a limit. Enforced here for the same reason as NoBackup.
	Room RoomFunc
	// Lent is asked while something is being stored and once it is, where somebody
	// lent this PC the storage, and by whatever begins beside that. An archive asks
	// before it deletes files here, which are then only there. Nil is storage that is
	// nobody else's. Enforced here for the same reason as NoBackup.
	Lent LentFunc
	// Sweep clears away what backups that were cut off have left half sent, which
	// no command of restic's does. Nil is storage where nothing of the kind stays
	// behind, or where Spareshelf has no way to get at it.
	Sweep func(context.Context) error
	// RetryLock is restic's --retry-lock: how long to wait for a lock another
	// client holds before giving up. Zero fails at once, which suits a
	// repository only this machine writes to — there, a held lock is a stale one.
	RetryLock time.Duration
	// Alone says that no other PC can be at work in it, as on a stick that is in
	// this one. What another has left locked there is then nobody's any more.
	Alone bool
	// Watching is told when a lock may be somebody's and is watched to find out,
	// which takes minutes in which nothing else happens, and what it gives back when
	// that is over. Nil is nobody to tell.
	Watching func(context.Context) (over func())
	// Moving is told every so often how much restic has read and written since the last
	// time, which is all that most of its commands show of getting on. It is no more than
	// a sign of life where the storage is asked over a connection of restic's own: see
	// passed. Nil is nobody to tell.
	Moving func(ctx context.Context, bytes int64)
	// Streams is how many SSH sessions a backup or restore spreads across,
	// for a repository reached through rclone. Below two, one session — what
	// restic does on its own. See StartStreams.
	Streams int
	// Upload is how many bytes a second may be sent at most, and 0 is no limit. Each
	// restic keeps to that by itself, from its start to its end: two at once send twice
	// as much, and a run that has begun can't be told of another limit.
	Upload int64
	// NoLock has a restore not ask for a lock, where one has found out that the
	// storage takes none: see Unlocked.
	NoLock bool

	dir string // the folder that restic is started in, where that matters: see TakeOut
}

// ErrNoBackup is Backup refusing a repository marked NoBackup.
var ErrNoBackup = errors.New("this storage is for another computer's backups, which are only looked after here; " +
	"nothing is ever backed up to it")

// Place is where on this PC something belongs that was at path when it was backed up.
func (r *Repo) Place(path string) string {
	if r.Here == nil {
		return path
	}
	return r.Here(path)
}

func (r *Repo) conns() int {
	if r.Connections > 0 {
		return r.Connections
	}
	return SeedConnections
}

func (r *Repo) backend() string {
	if r.Backend != "" {
		return r.Backend
	}
	return "sftp"
}

// cmd builds a restic invocation.
//
// The password goes in the child's environment, never in argv: on Windows and
// Linux alike the process list is readable by other processes running as the
// same user, so a password on the command line is a password on display.
func (r *Repo) cmd(ctx context.Context, args ...string) (*exec.Cmd, error) {
	// What gets in to the storage comes before what opens the repository on it,
	// so that whoever has given neither is asked in that order.
	var env []string
	if r.Account != nil {
		account, err := r.Account()
		if err != nil {
			return nil, err
		}
		if env, err = account.Env(r.backend()); err != nil {
			return nil, err
		}
	}
	pw, err := r.Password()
	if err != nil {
		return nil, fmt.Errorf("repository password: %w", err)
	}
	env = append(env, "RESTIC_PASSWORD="+pw)

	full := []string{
		"-r", r.URL,
		"-o", fmt.Sprintf("%s.connections=%d", r.backend(), r.conns()),
	}
	for _, o := range r.Options {
		full = append(full, "-o", optionArg(o))
	}
	if r.CacheDir != "" {
		full = append(full, "--cache-dir", r.CacheDir)
	}
	mendCaches(r.CacheDir)
	if r.RetryLock > 0 {
		full = append(full, "--retry-lock", r.RetryLock.String())
	}
	if r.Upload > 0 {
		full = append(full, "--limit-upload", strconv.FormatInt(max(1, r.Upload>>10), 10)) // in KiB
	}
	full = append(full, args...)

	c := exec.CommandContext(ctx, Program(r.Binary), full...)
	c.Dir = r.dir
	c.Env = append(withoutTheirs(c.Environ()), env...)
	hideConsole(c)
	return c, nil
}

// withoutTheirs leaves out what somebody has set for a restic of their own, but for where its cache
// is, how often it says how far it is, and whose certificates it trusts.
//
// restic goes by RESTIC_PASSWORD_FILE and RESTIC_PASSWORD_COMMAND before it looks at
// RESTIC_PASSWORD. With one of those set, every password opened the storage here, a mistyped one
// too, and what was set up got theirs in place of the one on the recovery sheet. Nothing on this PC
// could have noticed, and on another one nothing opened.
func withoutTheirs(env []string) []string {
	return slices.DeleteFunc(env, func(v string) bool {
		name, _, _ := strings.Cut(strings.ToUpper(v), "=")
		switch name {
		case "RESTIC_CACHE_DIR", "RESTIC_PROGRESS_FPS", "RESTIC_CACERT":
			return false
		}
		return strings.HasPrefix(name, "RESTIC_")
	})
}

// clearOwnLock removes the lock a killed restic leaves behind. restic deletes
// its lock when it exits, but a process killed by a cancel cannot, and each
// one blocked every later integrity check until something cleared it — ten
// had piled up. Only stale locks are removed, and one whose process is gone
// counts as stale at once, so a run still in progress is never touched.
//
// args are those of the restic that was killed. Unlocking takes no lock itself,
// and storage that has stopped answering gets it killed too: clearing up after
// that as well went on for as long as the storage was silent, a minute at a
// time, and whoever had asked was never told anything.
func (r *Repo) clearOwnLock(args []string) {
	if args[0] == "unlock" || slices.Contains(args, "--no-lock") {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	_ = r.Unlock(ctx, false)
}

// stopped is why a restic process was stopped from this side, or nil if it
// was not. When a job is cancelled — by the user, or by the watchdog giving up
// on it — restic is killed, and what it printed on the way out says nothing
// about why: often it is only the rclone on the server announcing that it has
// no config file, which is how a cancelled upload came to be reported as that
// notice in red. The reason has to come from here.
func stopped(ctx context.Context) error {
	if ctx.Err() == nil {
		return nil
	}
	return context.Cause(ctx)
}

// pastLocks runs do, and once more if a lock was in its way that nobody holds any
// longer.
//
// A run whose connection broke off leaves its own on the storage, and the one of a
// check or a cleanup keeps every backup out. Another check would clear it, but one
// that failed is only tried again a day later, and until then nothing was backed up.
func (r *Repo) pastLocks(ctx context.Context, do func(*Repo) error) error {
	err := onceTheCacheIsMade(ctx, func() error { return do(r) })
	if !IsLocked(err) {
		return err
	}
	if uerr := r.Unlock(ctx, false); uerr != nil {
		switch {
		case ctx.Err() != nil:
			return stopped(ctx)
		case away(uerr.Error()):
			return uerr
		case IsLocked(uerr):
			return err
		}
		return fmt.Errorf("%w: %w", errStuck, uerr) // which no waiting helps against
	}
	again := *r
	again.RetryLock = 0 // it has waited that long already
	return do(&again)
}

// run executes a restic subcommand that streams JSON events.
func (r *Repo) run(ctx context.Context, kind Kind, emit func(Event), args ...string) error {
	return r.runIn(ctx, nil, kind, emit, args...)
}

// runIn is run with something to feed restic's standard input.
func (r *Repo) runIn(ctx context.Context, stdin []byte, kind Kind, emit func(Event), args ...string) error {
	return r.pastLocks(ctx, func(r *Repo) error { return r.stream(ctx, stdin, kind, emit, args...) })
}

func (r *Repo) stream(ctx context.Context, stdin []byte, kind Kind, emit func(Event), args ...string) error {
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	c, err := r.cmd(ctx, append(args, "--json")...)
	if err != nil {
		return err
	}
	if stdin != nil {
		c.Stdin = bytes.NewReader(stdin)
	}

	stdout, err := c.StdoutPipe()
	if err != nil {
		return err
	}
	stderrPipe, err := c.StderrPipe()
	if err != nil {
		return err
	}
	var stderr bytes.Buffer

	if err := c.Start(); err != nil {
		if why := stopped(ctx); why != nil { // before it had begun
			return why
		}
		return fmt.Errorf("start restic: %w", err)
	}
	measured := r.meter(ctx, c.Process)

	// Drain both pipes in goroutines so restic never blocks on a full pipe
	// while we are busy, and so Wait() below sees a clean EOF.
	//
	// The error events are kept as well as forwarded, so a failure says what
	// actually went wrong rather than only the exit status — a run that died
	// for its own reasons once surfaced as nothing but an unrelated "rclone
	// config file not found" notice.
	//
	// restic 0.20 writes its per-item errors to stderr, not stdout. Reading
	// only stdout meant no error event ever arrived: a backup that could not
	// read a locked file was recorded as a clean success, and a restore that
	// failed to write files was judged by substring-matching the raw stderr —
	// which, restoring anything under C:\Users, always contains a harmless
	// timestamp warning, so the failure passed and the incomplete tree was
	// swapped in over the original. So stderr is decoded too: its error
	// events go through emit like stdout's, and everything else on it is kept
	// as the fatal text.
	//
	// That warning is not why a restore failed, whatever else went wrong, so it is
	// not kept. "Access is denied" was the first thing said about a film that was
	// damaged in storage, and so it was what people were told.
	var mu sync.Mutex // emit and reported are shared by the two readers
	var reported []string
	onEvent := func(ev Event) {
		mu.Lock()
		defer mu.Unlock()
		if e, ok := ev.(ErrorEvent); ok && len(reported) < maxReportedErrors &&
			!(kind == KindRestore && IsMetadataError(e.Message)) {
			reported = append(reported, e.describe())
		}
		emit(ev)
	}
	var wg sync.WaitGroup
	wg.Add(2)
	var scanErr error
	go func() {
		defer wg.Done()
		scanErr = scanJSON(stdout, kind, onEvent)
	}()
	locking := &refusals{of: "Save(<lock/", giveUp: func(why string) { stop(fmt.Errorf("restic: %s: %s", noLock, why)) }}
	if kind == KindRestore {
		locking.most = withoutLock // see restoreFrom
	}
	go func() {
		defer wg.Done()
		scanStderr(stderrPipe, io.MultiWriter(&stderr, locking), onEvent)
	}()
	wg.Wait()
	measured()

	if err := c.Wait(); err != nil {
		if why := stopped(ctx); why != nil {
			if kind != KindRestore || !takesNoLock(why) { // it had none then
				r.clearOwnLock(args)
			}
			return why
		}
		// Both halves: the per-item errors say what went wrong with files,
		// and stderr carries restic's fatal, which is why it stopped. Keeping
		// only the first once let a restore that died on a fatal pass for one
		// that had merely failed to set a timestamp.
		parts := reported
		if msg := stderrText(stderr.String()); msg != "" {
			parts = append(append([]string(nil), reported...), msg)
		}
		if detail := strings.Join(parts, "; "); detail != "" {
			return fmt.Errorf("restic: %s: %w", detail, err)
		}
		return fmt.Errorf("restic ended without saying why: %w", err) // somebody, or a virus scanner, ended it
	}
	return scanErr
}

// maxReportedErrors bounds what a failure message carries. A run that fails on
// every one of 70,000 files must not turn its error into a megabyte of text
// that then goes into the run log and the monitoring ping.
const maxReportedErrors = 5

// runJSON executes a restic subcommand whose whole output is one JSON document.
func (r *Repo) runJSON(ctx context.Context, out any, args ...string) error {
	return r.pastLocks(ctx, func(r *Repo) error { return r.document(ctx, out, args...) })
}

func (r *Repo) document(ctx context.Context, out any, args ...string) error {
	data, err := r.output(ctx, args...)
	if err != nil || out == nil {
		return err
	}
	return json.Unmarshal(data, out)
}

// output is what a restic subcommand prints, in JSON if it has that.
func (r *Repo) output(ctx context.Context, args ...string) ([]byte, error) {
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	c, err := r.cmd(ctx, append(args, "--json")...)
	if err != nil {
		return nil, err
	}
	var stdout, stderr bytes.Buffer
	c.Stdout, c.Stderr = &stdout, &stderr
	refused := &refusals{of: "Save(<lock/", giveUp: func(why string) { stop(fmt.Errorf("restic: %s: %s", noLock, why)) }}
	if args[0] == "unlock" {
		refused = &refusals{of: "Remove(<lock/", most: withoutLock, giveUp: func(why string) { stop(fmt.Errorf("restic: %s", why)) }}
	}
	c.Stderr = io.MultiWriter(&stderr, refused)

	if err = c.Start(); err == nil {
		measured := r.meter(ctx, c.Process)
		err = c.Wait()
		measured()
	}
	if err != nil {
		if why := stopped(ctx); why != nil {
			// As in run: a killed prune leaves its lock behind, and every
			// backup after fails on it until something unlocks.
			r.clearOwnLock(args)
			if told := lastTold(stderr.String()); told != "" && errors.Is(why, context.DeadlineExceeded) {
				return nil, errors.New(told)
			}
			return nil, why
		}
		if msg := stderrText(stderr.String()); msg != "" {
			return nil, fmt.Errorf("restic: %s: %w", msg, err)
		}
		return nil, fmt.Errorf("restic: %w", err)
	}
	// Up to 0.19 restic lists the backups that it can read, only mentions the others, and ends
	// well. Going by such a list, backups that are all there are gone.
	if told := stderr.String(); args[0] == "snapshots" && passedOver.MatchString(told) {
		return nil, fmt.Errorf("restic: %s", stderrText(told))
	}
	return stdout.Bytes(), nil
}

// passedOver is what restic says of a backup that it could not read, or of all of them.
var passedOver = regexp.MustCompile(`(?m)^(Ignoring "|could not load snapshots: )`)

// Init creates the repository. It is not an error for the caller to race here;
// restic refuses to initialise over an existing repo. What this PC and its user are
// called is in it for anyone to read, so storage.Draft.Make does more than this.
func (r *Repo) Init(ctx context.Context) error {
	return r.runJSON(ctx, nil, "init")
}

// AddKey adds a key with the same password, whose file says that user made it on
// host. Anyone who can read the storage can read that, and Init has it say what
// this PC and its user are really called.
func (r *Repo) AddKey(ctx context.Context, host, user string) error {
	return onceTheCacheIsMade(ctx, func() error { return r.addKey(ctx, host, user) })
}

func (r *Repo) addKey(ctx context.Context, host, user string) error {
	pw, err := r.Password()
	if err != nil {
		return fmt.Errorf("repository password: %w", err)
	}
	c, err := r.cmd(ctx, "key", "add", "--host", host, "--user", user)
	if err != nil {
		return err
	}
	c.Stdin = strings.NewReader(pw + "\n") // asked for once where nobody is at a console
	if out, err := c.CombinedOutput(); err != nil {
		if why := stopped(ctx); why != nil {
			return why
		}
		return fmt.Errorf("restic: %s: %w", stderrText(string(out)), err)
	}
	return nil
}

// BackupOptions controls a single backup run.
type BackupOptions struct {
	Tags        []string
	ExcludeFile string
	// Excludes apply inside the paths backed up, never to the folders above
	// them; see scopedExcludes.
	Excludes []string
	// IExcludes are matched ignoring case, as Windows names files. Glob
	// characters in them are live; see LiteralPattern.
	IExcludes []string
	// ReadConcurrency is how many local files restic reads at once. Zero leaves
	// restic's default of 2, which is tuned for spinning disks. On an SSD a
	// source of many small files is limited by per-file latency rather than
	// bandwidth, and reading several concurrently is what fixes it.
	ReadConcurrency int
	// Force re-reads every file rather than trusting size and mtime. A normal
	// run must not set it: it would read everything on every run.
	//
	// Archiving must, because it deletes the files afterwards. Without it restic
	// takes a file whose size and date are as they were for the one it already
	// has, and some programs keep both on purpose: a VeraCrypt container does by
	// default. What was in storage was then last month's, and this month's went
	// with the file. It also serves to measure the read pipeline, where an
	// incremental run would skip almost everything and report nothing useful.
	Force bool
	// FilesFrom names a file listing exactly what to back up, one path per
	// line, taken verbatim. It is how a chosen set of files is stored without
	// passing each one on a command line Windows caps at 32K characters.
	FilesFrom string
	// NotOnline leaves out what is only online, in OneDrive or a service like it. Without it
	// restic reads those files as well, which has all of them downloaded. Without is patterns for
	// single places that are left out besides, which are given to restic as they are, and Parent
	// the snapshot that unchanged files are taken from, where restic is not to look for one.
	NotOnline bool
	Without   []string
	Parent    string
}

// Backup archives paths into the repository, streaming progress to emit.
func (r *Repo) Backup(ctx context.Context, paths []string, opt BackupOptions, emit func(Event)) (*BackupSummary, error) {
	if r.NoBackup {
		return nil, ErrNoBackup
	}
	var summary *BackupSummary
	if err := r.whileLent(ctx, func(ctx context.Context) (err error) {
		summary, err = r.backup(ctx, paths, opt, emit)
		return err
	}); err != nil {
		return nil, err
	}
	return summary, nil
}

func (r *Repo) backup(ctx context.Context, paths []string, opt BackupOptions, emit func(Event)) (*BackupSummary, error) {
	if len(paths) == 0 && opt.FilesFrom == "" {
		return nil, errors.New("backup: no paths given")
	}

	// A path that is not there is looked for here rather than left to restic.
	// restic says "<path> does not exist, skipping" in plain text — no error
	// event — exits 3, and makes a snapshot of the rest, which this function
	// then reported as a clean success: a source covering Documents and an
	// unplugged E:\Photos went green every hour while E: was in no backup at
	// all. Each missing path is now an error event of its own, naming it, so
	// the run is partial and says what it left out; with none there at all,
	// there is nothing to back up and the run fails.
	//
	// Only "does not exist" counts. A path that cannot be read for another
	// reason — access denied, a drive slow to wake — is restic's to report.
	paths, missing := presentPaths(paths)
	if len(missing) > 0 && len(paths) == 0 && opt.FilesFrom == "" {
		return nil, &MissingError{Paths: missing}
	}
	for _, p := range missing {
		emit(ErrorEvent{Message: "not found, so not backed up", During: "scan", Item: p, Missing: true})
	}

	args := []string{"backup"}
	for _, t := range opt.Tags {
		args = append(args, "--tag", t)
	}
	if opt.ExcludeFile != "" {
		args = append(args, "--exclude-file", opt.ExcludeFile)
	}
	for _, e := range opt.IExcludes {
		args = append(args, "--iexclude", e)
	}
	// Each guarded path under every spelling these paths give it, not only
	// the one in the configuration: restic matches an exclude against the
	// path as the source spells it.
	args = append(args, neverArgs(Spellings(r.Never, paths))...)
	args = append(args, asideArgs(Spellings(r.Aside, paths))...)
	args = append(args, "--iexclude", StagingName+"*")
	args = append(args, r.hostArgs()...)
	if opt.ReadConcurrency > 0 {
		args = append(args, "--read-concurrency", strconv.Itoa(opt.ReadConcurrency))
	}
	if opt.Force {
		args = append(args, "--force")
	}
	if opt.NotOnline {
		args = append(args, "--exclude-cloud-files")
	}
	if opt.Parent != "" {
		args = append(args, "--parent", opt.Parent)
	}

	// Both of these can be long: a folder can have thousands of links that lead out of it,
	// each of them a path of its own, and hundreds of things that it leaves out.
	excludes := append(scopedExcludes(opt.Excludes, paths), opt.Without...)
	key := strings.Join(slices.Concat(args, excludes, paths), "\x00")
	without, done, err := listed("--exclude", "--exclude-file", excludes)
	if err != nil {
		return nil, err
	}
	defer done()
	with, done, err := listed("", "--files-from-verbatim", paths)
	if err != nil {
		return nil, err
	}
	defer done()
	if opt.FilesFrom != "" {
		with = append(with, "--files-from-verbatim", opt.FilesFrom)
	}
	args = slices.Concat(args, without, with)

	var summary *BackupSummary
	if r.Room != nil {
		free, err := r.fit(ctx, key, args, paths, opt.FilesFrom, emit)
		if err != nil {
			return nil, err
		}
		defer func() { free(summary) }()
	}

	rr, closeStreams := r.sending().withStreams(ctx)
	defer closeStreams()
	sawError, begun := len(missing) > 0, false
	err = rr.run(ctx, KindBackup, func(ev Event) {
		switch e := ev.(type) {
		case Status:
			begun = begun || e.BytesDone > 0
		case BackupSummary:
			cp := e
			summary = &cp
		case ErrorEvent:
			sawError = true
		}
		emit(ev)
	}, args...)
	// Exit 3 is restic saying the snapshot was made but some files could not
	// be read — routine on Windows, where any open file can be locked. The
	// unreadable files arrive as error events, which is what makes the run
	// partial; reporting it as failed threw the snapshot away and had the
	// scheduler retry it every half hour for as long as the file stayed open.
	//
	// An exit 3 that came with no error event is still partial. restic has
	// said something was left out, in words only — as it does for a path
	// that vanished between the check above and its own walk — and turning
	// that into nil with nothing emitted recorded the run as a clean success.
	// Its own words become the event, so they reach whoever reads the run.
	var ee *exec.ExitError
	if err != nil && summary != nil && errors.As(err, &ee) && ee.ExitCode() == exitPartial {
		if !sawError {
			emit(ErrorEvent{Message: strings.TrimSuffix(Clean(err.Error()), ": exit status 3"), During: "backup"})
		}
		err = nil
	}
	if err != nil {
		if begun && summary == nil {
			err = &UnfinishedError{Err: err}
		}
		return nil, err
	}
	if summary == nil {
		return nil, errors.New("backup finished without a summary message")
	}
	return summary, nil
}

// UnfinishedError is a backup that was cut off after it had begun to send. What had
// arrived by then is in no snapshot. The next one of the same goes on from there, and
// a prune in between clears it away.
//
// restic notes down what has arrived every ten minutes, and there is no telling it to
// do that more often. The last of it is therefore sent again, and all of it where the
// backup had not been going for that long.
type UnfinishedError struct{ Err error }

func (e *UnfinishedError) Error() string { return e.Err.Error() }
func (e *UnfinishedError) Unwrap() error { return e.Err }

// hostArgs names the PC a backup is stored under.
func (r *Repo) hostArgs() []string {
	if r.Host == "" {
		return nil
	}
	return []string{"--host", r.Host}
}

// exitPartial is restic backup's exit status for "snapshot created, but some
// source files could not be read".
const exitPartial = 3

// MissingError is a backup refused because none of the paths it was given is
// on disk. It names them, which restic's own "all source directories/files do
// not exist" does not.
type MissingError struct{ Paths []string }

func (e *MissingError) Error() string {
	what := "it is"
	if len(e.Paths) > 1 {
		what = "they are"
	}
	return fmt.Sprintf("Nothing was backed up: %s — %s not on this disk. If it was archived, restore it "+
		"first; if a drive is unplugged, plug it in; if it was moved, add it where it is now; if it was deleted, stop backing it up.",
		strings.Join(e.Paths, ", "), what)
}

// presentPaths splits paths into those on disk and those that do not exist.
// Anything that fails for another reason counts as present: restic reports it
// better than a guess here would.
func presentPaths(paths []string) (present, missing []string) {
	for _, p := range paths {
		if _, err := os.Stat(p); errors.Is(err, fs.ErrNotExist) {
			missing = append(missing, p)
			continue
		}
		present = append(present, p)
	}
	return present, missing
}

// neverArgs excludes each path exactly and nothing else.
//
// --iexclude rather than --exclude: restic matches case-sensitively, and
// Windows does not, so "C:\users\x\recovery.key" in the configuration would
// otherwise miss "C:\Users\x\recovery.key" on disk and back the key up. A
// whole Windows path is accepted as a pattern, but glob characters in it are
// still live — "Keys [x]" is a character class — so each is made literal.
// Measured against restic 0.19.1 on 2026-11-08.
//
// What is beside it under another name goes too: left in a folder a source
// covers, it would carry the same key online.
func neverArgs(paths []string) []string {
	var out []string
	for _, p := range paths {
		if p = strings.TrimSpace(p); p != "" {
			out = append(append(out, "--iexclude", LiteralPattern(p)), besideArgs(p)...)
		}
	}
	return out
}

// besideKey is what the name of a key goes on with where Spareshelf has put it aside:
//
//   - adding a password renames the old key "<name>.unprotected-*" — a key
//     with no password — and writes the new one as "<name>.protecting-*"; a
//     crash, or a wipe the virus scanner delays, can leave the old file there
//     until the next sweep;
//   - a restore moves a different file in its way to "<name>.before-restore",
//     and writes beside it as "<name>.restore-*". The file moved aside is
//     often the older key without a password, and nothing removes it; only
//     USB-only keys had it kept out, by neverArgs, so for any other key the
//     next backup of its folder carried the copy without a password into an
//     append-only repository;
//   - what is taken off this PC is "<name>.removing-*" until it is deleted, a
//     whole folder of keys as well.
var besideKey = []string{".unprotected-", ".protecting-", ".before-restore", ".restore-", ".removing-"}

func besideArgs(path string) (out []string) {
	for _, name := range besideKey {
		out = append(out, "--iexclude", LiteralPattern(path)+name+"*")
	}
	return out
}

// asideArgs keeps out what is left beside a key under another name, for
// every key the vault looks after, not only USB-only ones.
//
// A folder of keys has what a restore leaves beside each file inside it, which
// "<folder>\**\" reaches; ** matches no folders as well as several.
// Measured against restic 0.19.1 on 2026-12-14.
func asideArgs(paths []string) []string {
	var out []string
	for _, p := range paths {
		if p = strings.TrimSpace(p); p != "" {
			in := anywhereIn(p)
			out = append(append(out, besideArgs(p)...),
				"--iexclude", in+`\*.before-restore*`, "--iexclude", in+`\*.restore-*`)
		}
	}
	return out
}

// LeftBesideKey reports whether path is one of the files asideArgs keeps out:
// next to a guarded file, or anywhere inside a guarded folder for a restore's
// leftovers. Both are in lower case, so that asking it of every file in a
// large folder stays cheap.
func LeftBesideKey(path string, guards []string) bool {
	for _, g := range guards {
		if strings.HasPrefix(path, g+".") {
			rest := path[len(g):]
			if slices.ContainsFunc(besideKey, func(name string) bool { return strings.HasPrefix(rest, name) }) {
				return true
			}
		}
		if strings.HasPrefix(path, g+`\`) {
			base := filepath.Base(path)
			if strings.Contains(base, ".before-restore") || strings.Contains(base, ".restore-") {
				return true
			}
		}
	}
	return false
}

// StagingName begins the name of a folder that a restore fetches files into, which can be there
// for a week after one that was cut off. No backup takes it in: at the top of a drive that is
// backed up as a whole, everything in it would be stored once more.
//
// It is from when Spareshelf was called FileSync, and so are the files in it (see noteName in
// internal/restore). Another PC that still has a FileSync leaves out of its backups, and goes on
// from, no folder by another name.
const StagingName = ".filesync-restore-"

// Staged reports whether path, in lower case, is such a folder or something in one.
func Staged(path string) bool {
	return strings.Contains(path, `\`+StagingName) || strings.HasPrefix(path, StagingName)
}

// Guarded returns a test for the files among paths that are the key vault's to
// look after: a key, and what is left beside one under another name.
//
// Archiving asks it before deleting what a folder skips. A signing key that
// lies in a skipped "build" is not build output, and taking a key off this PC
// is the vault's to do: it reads the other copy first.
func (r *Repo) Guarded(paths []string) func(path string) bool {
	var guards []string
	for _, k := range Spellings(slices.Concat(r.Never, r.Aside), paths) {
		guards = append(guards, strings.ToLower(k))
	}
	return func(path string) bool {
		path = strings.ToLower(filepath.Clean(path))
		return LeftBesideKey(path, guards) || slices.ContainsFunc(guards, func(g string) bool {
			return path == g || strings.HasPrefix(path, g+`\`)
		})
	}
}

// RewriteOutOf removes the given snapshot-form paths from the named snapshots
// and forgets the originals; everything else in them stays.
//
// The paths must be in snapshot form ("/C/Users/x"): unlike backup, rewrite
// matches against the paths inside the snapshot, and the Windows form matches
// nothing — restic then reports "no snapshots were modified" and exits 0.
// Measured against restic 0.19.1 on 2026-11-08.
func (r *Repo) RewriteOutOf(ctx context.Context, ids, snapshotPaths []string) error {
	if len(ids) == 0 || len(snapshotPaths) == 0 {
		return errors.New("rewrite: no snapshots or paths given")
	}
	args := []string{"rewrite", "--forget"}
	for _, p := range snapshotPaths {
		args = append(args, "--iexclude", LiteralPattern(p))
	}
	for batch := range slices.Chunk(ids, perCommand(args)) {
		if err := r.runJSON(ctx, nil, slices.Concat(args, batch)...); err != nil {
			return err
		}
	}
	return nil
}

// Prune removes data no snapshot refers to any more, which is also what a backup
// that was cut off leaves behind. maxRepack bounds how much is written anew for
// that, and "" leaves it to restic.
func (r *Repo) Prune(ctx context.Context, maxRepack string) error {
	args := []string{"prune"}
	if maxRepack != "" {
		args = append(args, "--max-repack-size", maxRepack)
	}
	return r.runJSON(ctx, nil, args...)
}

// FindHit is one snapshot holding files that matched a find.
type FindHit struct {
	Snapshot string `json:"snapshot"`
	Matches  []struct {
		Path  string    `json:"path"`
		Type  string    `json:"type"`
		Size  int64     `json:"size"`
		MTime time.Time `json:"mtime"`
	} `json:"matches"`
}

// Find lists the snapshots carrying tag that hold a file or folder called
// name, ignoring case. Paths in the answer are in snapshot form.
func (r *Repo) Find(ctx context.Context, tag, name string) ([]FindHit, error) {
	args := []string{"find", "--no-lock", "--ignore-case"}
	if tag != "" {
		args = append(args, "--tag", tag)
	}
	var out []FindHit
	if err := r.runJSON(ctx, &out, append(args, LiteralPattern(name))...); err != nil {
		return nil, err
	}
	return out, nil
}

// Holding is which of the named snapshots have a file or folder at one of paths in them, by
// their IDs. The paths are as they are in a snapshot, and case doesn't count.
//
// restic goes only into the folders on the way to them, and reads one that several snapshots
// have in common once. Where it can't read one it says so in the middle of its answer, and goes
// on. unread is the snapshots of which nobody knows because of that.
func (r *Repo) Holding(ctx context.Context, ids, paths []string) (has, unread map[string]bool, err error) {
	args := []string{"find", "--no-lock", "--ignore-case"}
	for _, p := range paths {
		args = append(args, LiteralPattern(p))
	}
	has, unread = map[string]bool{}, map[string]bool{}
	if len(paths) == 0 {
		return has, unread, nil
	}
	for batch := range slices.Chunk(ids, perCommand(args)) {
		in := slices.Clone(args)
		for _, id := range batch {
			in = append(in, "-s", id)
		}
		hits, lost, err := r.found(ctx, in)
		if err != nil {
			return nil, nil, err
		}
		for _, id := range lost {
			unread[id] = true
		}
		for _, h := range hits {
			for _, m := range h.Matches {
				if slices.ContainsFunc(paths, func(p string) bool { return strings.EqualFold(p, m.Path) }) {
					has[h.Snapshot] = true
				}
			}
		}
	}
	// The list that is lost may be of a folder beside the way to them.
	for id := range unread {
		if has[id] || r.isWithout(ctx, id, paths) {
			delete(unread, id)
		}
	}
	return has, unread, context.Cause(ctx)
}

// lostList and lostListOf are what restic says of a list that it can't read, and of which snapshot
// that is. It says both in the middle of its answer, wherever that has got to, and something of
// the answer can come between the two. In the answer itself no line ends anywhere.
var (
	lostList   = regexp.MustCompile(`Unable to load tree [0-9a-f]+\r?\n`)
	lostListOf = regexp.MustCompile(` \.\.\. which belongs to snapshot ([0-9a-f]{64})\r?\n`)
)

// found is the answer to a find with these arguments, and lost the snapshots that a list of could
// not be read.
func (r *Repo) found(ctx context.Context, args []string) (hits []FindHit, lost []string, err error) {
	var data []byte
	if err := r.pastLocks(ctx, func(r *Repo) (err error) { data, err = r.output(ctx, args...); return err }); err != nil {
		return nil, nil, err
	}
	return answerIn(data)
}

func answerIn(data []byte) (hits []FindHit, lost []string, err error) {
	for _, of := range lostListOf.FindAllSubmatch(data, -1) {
		if id := string(of[1]); !slices.Contains(lost, id) {
			lost = append(lost, id)
		}
	}
	data = lostListOf.ReplaceAll(lostList.ReplaceAll(data, nil), nil)
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, lost, nil
	}
	return hits, lost, json.Unmarshal(data, &hits)
}

// FindIn calls fn with what a snapshot has at these paths, which are as they are in it. It is
// slower than WalkSnapshot, and goes on past folders of which the list is lost. lost is that there
// was one, so that something in it may be there and was not named.
func (r *Repo) FindIn(ctx context.Context, snapshotID string, paths []string, fn func(Entry)) (lost bool, err error) {
	const longest, most = 20_000, 20
	want, trips, long := map[string]bool{}, [][]string{}, longest
	for _, p := range paths {
		want[p] = true
		if len(trips) > most {
			continue
		}
		as := LiteralPattern(p)
		if long += len(as) + len(` ""`); long > longest {
			trips, long = append(trips, nil), len(as)
		}
		trips[len(trips)-1] = append(trips[len(trips)-1], as)
	}
	if len(trips) > most {
		trips = [][]string{{"*"}} // everything, once
	}
	for _, patterns := range trips {
		hits, of, err := r.found(ctx, append([]string{"find", "--no-lock", "-s", snapshotID}, patterns...))
		if err != nil {
			return lost, err
		}
		lost = lost || len(of) > 0
		for _, h := range hits {
			for _, m := range h.Matches {
				if want[m.Path] {
					delete(want, m.Path)
					fn(Entry{Name: Base(m.Path), Path: m.Path, Type: m.Type, Size: m.Size, MTime: m.MTime})
				}
			}
		}
	}
	return lost, context.Cause(ctx)
}

// isWithout reports whether a snapshot certainly has nothing at any of these paths. A folder that
// is not there may only be written another way.
func (r *Repo) isWithout(ctx context.Context, id string, paths []string) bool {
	for _, p := range paths {
		in, err := r.ListFolder(ctx, id, path.Dir(p))
		if err != nil || len(in) == 0 || slices.ContainsFunc(in, func(e Entry) bool { return strings.EqualFold(e.Path, p) }) {
			return false
		}
	}
	return true
}

// BackupStdin stores data as a single file called name, without it ever
// touching the disk. It is how the repository passwords reach a USB copy:
// written to a file first, they would sit unwrapped on this machine for as
// long as the backup took, and wherever the file's deleted blocks then went.
func (r *Repo) BackupStdin(ctx context.Context, name string, data []byte, tags []string) (*BackupSummary, error) {
	if r.NoBackup {
		return nil, ErrNoBackup
	}
	args := append([]string{"backup", "--stdin", "--stdin-filename", name}, r.hostArgs()...)
	for _, t := range tags {
		args = append(args, "--tag", t)
	}
	var summary *BackupSummary
	err := r.whileLent(ctx, func(ctx context.Context) error {
		return r.sending().runIn(ctx, data, KindBackup, func(ev Event) {
			if s, ok := ev.(BackupSummary); ok {
				cp := s
				summary = &cp
			}
		}, args...)
	})
	if err != nil {
		return nil, err
	}
	if summary == nil {
		return nil, errors.New("backup finished without a summary message")
	}
	return summary, nil
}

// DumpTar streams a snapshot's whole tree as a tar archive to fn, which reads
// it as it arrives. Nothing is written to disk, which is the point: checking a
// key copy by restoring it somewhere would leave another plaintext copy behind.
//
// Entry names are snapshot paths without the leading slash: "C/Users/x/a.key".
//
// It takes no lock, and none is in its way. A USB stick that is pulled out during a
// cleanup keeps one, and nothing clears it on a new PC, which only reads the stick:
// the keys would be on it and not to be had.
func (r *Repo) DumpTar(ctx context.Context, snapshotID string, fn func(io.Reader) error) error {
	return onceTheCacheIsMade(ctx, func() error { return r.dumpTar(ctx, snapshotID, fn) })
}

func (r *Repo) dumpTar(ctx context.Context, snapshotID string, fn func(io.Reader) error) error {
	c, err := r.cmd(ctx, "dump", "--no-lock", "--archive", "tar", snapshotID, "/")
	if err != nil {
		return err
	}
	stdout, err := c.StdoutPipe()
	if err != nil {
		return err
	}
	var stderr bytes.Buffer
	c.Stderr = &stderr
	if err := c.Start(); err != nil {
		return fmt.Errorf("start restic: %w", err)
	}
	ferr := fn(stdout)
	// Drain whatever fn left unread, so restic is never blocked writing to a
	// pipe nobody reads and Wait returns.
	_, _ = io.Copy(io.Discard, stdout)
	werr := c.Wait()
	if werr != nil {
		if why := stopped(ctx); why != nil {
			return why
		}
		if msg := stderrText(stderr.String()); msg != "" {
			return fmt.Errorf("restic: %s: %w", msg, werr)
		}
		return fmt.Errorf("restic: %w", werr)
	}
	return ferr
}

// Exit statuses restic gives for the two answers a password prompt needs to
// tell apart. Both since restic 0.17.
const (
	exitNoRepository  = 10
	exitWrongPassword = 12
)

// IsMissing reports a repository that does not exist yet.
func IsMissing(err error) bool {
	if err == nil {
		return false
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) && ee.ExitCode() == exitNoRepository {
		return true
	}
	return strings.Contains(strings.ToLower(err.Error()), "repository does not exist")
}

// IsWrongPassword reports a password that does not open the repository.
func IsWrongPassword(err error) bool {
	if err == nil {
		return false
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) && ee.ExitCode() == exitWrongPassword {
		return true
	}
	return strings.Contains(strings.ToLower(err.Error()), "wrong password")
}

// RestoreOptions controls a restore.
type RestoreOptions struct {
	// Include limits the restore to these snapshot paths. They must be in
	// snapshot form — use SnapshotPath to convert a Windows path, or restic
	// matches nothing and reports success having restored zero files.
	Include []string
	// Only has everything deleted in the folders restored that the snapshot does not have
	// there. That is for a target which holds what came of another one.
	Only bool
}

// Restore writes a snapshot (or part of one) to target.
//
// What is there already it has restic compare with the backup, block by block, and fetch only
// what differs. restic could go by size and date instead, but it gives a file both of them even
// if part of it did not come.
//
// It does not have restic compare what it has written with the backup, which it can do by
// itself. That is off as soon as anything goes wrong, and something always does with what a
// person has under C:\Users: the date of the copy of that folder may not be set. Nor does
// restic say how far along it is, for as many hours as it takes. See Compare.
func (r *Repo) Restore(ctx context.Context, snapshotID, target string, opt RestoreOptions, emit func(Event)) (*RestoreSummary, error) {
	how := []string{"--overwrite", "always"}
	if opt.Only {
		how = append(how, "--delete")
	}
	return r.restore(ctx, snapshotID, target, opt.Include, func(named) {}, emit, how...)
}

// Unlike is a file that is not on disk as the backup has it.
type Unlike struct {
	Path string // in the snapshot, as in "/C/Users/ann/film.mkv"
	Size int64  // which it has there
	// Gone is that there is nothing by that name on disk, and Shut that there is and nobody can
	// say what is in it: it is in use, or not for whoever runs this. Otherwise it was read, and
	// has something else in it.
	Gone, Shut bool
	// Twin is that the backup has another file whose name differs from this one only in its
	// capitals. Windows keeps one of them, and that is the other.
	Twin bool
}

// Compare reads everything that a restore has put into target, and says what of it is not as
// the backup has it. It changes nothing there, and asks the storage for nothing but the lists
// of what the files are made of.
func (r *Repo) Compare(ctx context.Context, snapshotID, target string, include []string, emit func(Event)) ([]Unlike, *RestoreSummary, error) {
	var all []Unlike
	// How many there are of each name, whatever its capitals. Which of them matters is not known
	// before the end, and all of them together would take up too much room.
	seed := maphash.MakeSeed()
	name := func(p string) uint64 { return maphash.String(seed, strings.ToLower(p)) }
	have := map[uint64]uint8{}
	// restic says what it would do. A file that it cannot open it would write anew, and so it
	// would each folder, which has no size.
	sum, err := r.restore(ctx, snapshotID, target, include, func(f named) {
		u := Unlike{Path: f.item, Size: f.size}
		have[name(u.Path)]++
		switch f.action {
		case "updated":
			all = append(all, u)
		case "restored":
			switch at := filepath.Join(target, filepath.FromSlash(u.Path)); {
			case !there(at):
				u.Gone = true
				all = append(all, u)
			case f.size > 0:
				u.Shut = !canRead(at)
				all = append(all, u)
			}
		}
	}, emit, "--dry-run", "--overwrite", "always", "--verbose=2") // which has it name each file
	other := map[uint64]uint8{}
	for _, u := range all {
		other[name(u.Path)]++
	}
	first := map[uint64]bool{}
	for i, u := range all {
		n := name(u.Path)
		// If none of them is what is on disk, the first is to be that.
		all[i].Twin = have[n] > 1 && (other[n] < have[n] || first[n])
		first[n] = true
	}
	return all, sum, err
}

func there(p string) bool {
	_, err := os.Lstat(p)
	return !errors.Is(err, fs.ErrNotExist)
}

// canRead reports whether there is a file at p that can be opened. restic could not a moment
// ago, so something was in the way that is gone, or the disk has a part of it no more.
func canRead(p string) bool {
	f, err := os.Open(p)
	if err != nil {
		return false
	}
	defer f.Close()
	info, err := f.Stat()
	return err == nil && !info.IsDir()
}

// restore has restic restore, or say what it would do, and each file that it names told to one
// and everything else to emit. What is named there is a path of the snapshot.
//
// Each drive and each share that the paths are on has a run of its own, which begins right there.
// Where restic comes past a share on its way down, it takes the backslashes in the name for a way
// out of the target, says "invalid child node name" and ends with an error, whether anything of
// that share was asked for or not. What there is of a share is in the folder where it is looked
// for: of `\\nas\photos` in target\nas\photos.
//
// Without any paths the snapshot is restored in one go, which does not get at a share; see Tops.
// And with a snapshotID that names a folder, as in "1a2b3c4d:/C/Users/ann", they are paths in it.
func (r *Repo) restore(ctx context.Context, snapshotID, target string, paths []string,
	one func(named), emit func(Event), how ...string) (*RestoreSummary, error) {
	parts := []fromTop{{paths: paths}}
	if len(paths) > 0 && !strings.Contains(snapshotID, ":") {
		parts = byTop(paths)
	}
	rr, closeStreams := r.withStreams(ctx)
	defer closeStreams()
	own := *rr // in which restoreFrom writes down that the storage takes no lock
	sum := &RestoreSummary{}
	var failed error
	for _, from := range parts {
		part, err := own.restoreFrom(ctx, snapshotID, target, from, *sum, one, emit, how)
		if part == nil {
			return nil, err // it did not get to its end, so nothing is to be made of the others
		}
		sum.add(part)
		if failed == nil {
			failed = err
		}
	}

	// Return the summary even on error. restic exits non-zero for metadata
	// failures that leave every byte correct (see IsMetadataError), and callers
	// that tolerate those still need the counts — discarding the summary here
	// is why a successful restore of many thousand files reported "0 files, 0 B".
	return sum, failed
}

// restoreFrom is one run of restic for it. before is what earlier ones have done.
func (r *Repo) restoreFrom(ctx context.Context, snapshotID, target string, from fromTop, before RestoreSummary,
	one func(named), emit func(Event), how []string) (*RestoreSummary, error) {
	include, done, err := including(from.paths)
	if err != nil {
		return nil, err
	}
	defer done()
	if from.top != "" {
		snapshotID, target = snapshotID+":"+from.top, filepath.Join(target, filepath.FromSlash(from.top))
	}
	at := func(item string) string {
		return cmp.Or(strings.TrimRight(from.top+"/"+strings.Trim(filepath.ToSlash(item), "/"), "/"), "/")
	}
	var sum *RestoreSummary
	told := false // of any file, and so not to be told of it again
	do := func(more ...string) error {
		return r.run(ctx, KindRestore, func(ev Event) {
			switch e := ev.(type) {
			case named:
				e.item, told = at(e.item), true
				one(e)
			case RestoreSummary:
				sum = &e
			case ErrorEvent:
				if e.Item != "" { // otherwise it is of the storage
					e.Item = at(e.Item)
				} else if atLock.MatchString(strings.ToLower(e.Message)) {
					return // it can do without, and if not that is why it failed
				}
				emit(e)
			case Status:
				if files, bytes := before.Files+before.Same, before.Bytes+before.SameBytes; files > 0 {
					e.FilesDone, e.Files = e.FilesDone+files, e.Files+files
					e.BytesDone, e.Bytes = e.BytesDone+bytes, e.Bytes+bytes
					e.Percent = float64(e.BytesDone) / float64(max(e.Bytes, 1))
				}
				emit(e)
			default:
				emit(ev)
			}
		}, slices.Concat([]string{"restore", snapshotID, "--target", target}, include, how, more)...)
	}
	if !r.NoLock {
		if err = do(); sum == nil && !told && takesNoLock(err) {
			r.NoLock = true
			emit(Unlocked{Why: err})
		}
	}
	if r.NoLock {
		err = do("--no-lock")
	}
	if sum == nil && err != nil && from.top != "" && strings.Contains(err.Error(), "path "+from.top[1:]+": not found") {
		return &RestoreSummary{}, nil // the snapshot has nothing of that drive, so not those paths either
	}
	return sum, err
}

// Unlocked is a restore from storage that takes no lock, and Why is what it said. The restore
// goes on without one. Nothing keeps another PC from cleaning up there meanwhile, so what turns
// out to be missing need not be damage.
type Unlocked struct{ Why error }

func (Unlocked) isEvent() {}

// fromTop is what to restore of one drive or share, or from the top of the snapshot, where that
// is "". Without paths it is all there is.
type fromTop struct {
	top   string
	paths []string // in there
}

// byTop sorts paths of a snapshot by the drive or the share that they are on.
func byTop(paths []string) (from []fromTop) {
	all := map[string]bool{}
	for _, p := range paths {
		top, in := topOf(p)
		i := slices.IndexFunc(from, func(f fromTop) bool { return f.top == top })
		if i < 0 {
			i, from = len(from), append(from, fromTop{top: top})
		}
		from[i].paths = append(from[i].paths, in)
		all[top] = all[top] || strings.Trim(in, "/") == ""
	}
	for i, f := range from {
		if all[f.top] {
			from[i].paths = nil
		}
	}
	return from
}

// including is what restic is told to restore some paths and nothing else, and done tidies up
// after that. A thousand of them can be asked for at once: that many small files are in one
// piece of storage, and are all fetched from somewhere else when it is damaged.
func including(paths []string) (args []string, done func(), err error) {
	patterns := make([]string, len(paths))
	for i, p := range paths {
		// Include holds paths; restic wants patterns. See LiteralPattern for
		// the file it restored instead when the two were treated as the same.
		patterns[i] = LiteralPattern(p)
	}
	return listed("--include", "--include-file", patterns)
}

// longList is how much of a command line one list may take up, with what stands before each
// entry. Windows starts no program with more than 32,767 characters to it, and says only that
// a file name is too long.
const longList = 8 << 10

// listed gives restic a list of patterns, each behind flag, or one of paths, where that is "".
// One that is too long for the command line is in a file, behind inFile, and done deletes it.
func listed(flag, inFile string, list []string) (args []string, done func(), err error) {
	size := 0
	for _, entry := range list {
		size += len(flag) + len(entry) + len(`  ""`)
		if flag != "" {
			args = append(args, flag)
		}
		args = append(args, entry)
	}
	if size <= longList {
		return args, func() {}, nil
	}

	args = nil
	var lines strings.Builder
	for _, entry := range list {
		if flag != "" {
			// In a file it passes over what begins with a "#", and blanks around a pattern.
			if strings.HasPrefix(entry, "#") || strings.TrimSpace(entry) != entry {
				args = append(args, flag, entry)
				continue
			}
			// And it puts the values of variables in, as in "$HOME", and "$$" is a dollar.
			entry = strings.ReplaceAll(entry, "$", "$$")
		}
		lines.WriteString(entry + "\n")
	}
	f, err := os.CreateTemp("", "spareshelf-list-*.txt")
	if err != nil {
		return nil, nil, fmt.Errorf("write a list for restic: %w", err)
	}
	done = func() { _ = os.Remove(f.Name()) }
	_, err = f.WriteString(lines.String())
	if err = errors.Join(err, f.Close()); err != nil {
		done()
		return nil, nil, fmt.Errorf("write a list for restic: %w", err)
	}
	return append(args, inFile, f.Name()), done, nil
}

// Fetching is a restore that is about to write what the backup has. Again is that something of
// it is there already, which is read first, and that nothing may be heard for as long as that
// takes.
type Fetching struct{ Again bool }

// ReadingBack is a restore that has written everything, and is about to compare that with the
// backup.
type ReadingBack struct{}

func (Fetching) isEvent()    {}
func (ReadingBack) isEvent() {}

// Snapshot is one entry from `restic snapshots --json`.
type Snapshot struct {
	ID       string    `json:"id"`
	ShortID  string    `json:"short_id"`
	Time     time.Time `json:"time"`
	Paths    []string  `json:"paths"`
	Tags     []string  `json:"tags"`
	Hostname string    `json:"hostname"`
	// Original is the ID that this backup had before something was taken out of it, or before
	// its tags were changed. restic then writes a new one in its place.
	Original string `json:"original,omitempty"`
	// Tree is the hash of the snapshot's root tree. Two snapshots with the
	// same tree hold exactly the same files.
	Tree string `json:"tree"`
	// Summary is what restic recorded about the backup when it took it. It has
	// written this into snapshots since 0.17; older ones lack it.
	Summary *SnapshotSummary `json:"summary,omitempty"`
}

// SnapshotSummary is how much a backup holds.
type SnapshotSummary struct {
	TotalFiles int64 `json:"total_files_processed"`
	TotalBytes int64 `json:"total_bytes_processed"`
}

// Empty reports a backup with no file in it. One that does not say how much it
// holds is taken to hold something.
func (s Snapshot) Empty() bool { return s.Summary != nil && s.Summary.TotalFiles == 0 }

// OfFolder reports whether a backup made of stored is one of the folder at
// paths: whether any of the folder's own paths is in it. The others in a backup
// are where links in the folder led.
func OfFolder(stored, paths []string) bool {
	return slices.ContainsFunc(stored, func(s string) bool {
		return slices.ContainsFunc(paths, func(p string) bool {
			return strings.EqualFold(filepath.Clean(s), filepath.Clean(p))
		})
	})
}

// SourceOf is the ID of the folder a backup is of, from the tag every backup of
// one carries, or "". It is the first of them: whatever tags the folder was
// given come after Spareshelf's own.
func SourceOf(tags []string) string {
	for _, t := range tags {
		if id, ok := strings.CutPrefix(t, "source="); ok {
			return id
		}
	}
	return ""
}

// Snapshots lists snapshots, optionally filtered by tag.
//
// Without a lock: listing only reads, and a locked read fails outright while a
// delete or prune holds the repository — which put "another operation holds
// the repository lock" on the Files screen in the middle of deleting.
func (r *Repo) Snapshots(ctx context.Context, tags ...string) ([]Snapshot, error) {
	args := []string{"snapshots", "--no-lock"}
	for _, t := range tags {
		args = append(args, "--tag", t)
	}
	var out []Snapshot
	if err := r.runJSON(ctx, &out, args...); err != nil {
		return nil, err
	}
	return out, nil
}

// Stats reports repository size. Mode is "restore-size", "files-by-contents",
// "raw-data" or "blobs-per-file"; "raw-data" is what the repo actually occupies.
type Stats struct {
	TotalSize      int64 `json:"total_size"`
	TotalFileCount int64 `json:"total_file_count"`
	TotalBlobCount int64 `json:"total_blob_count"`
	SnapshotsCount int64 `json:"snapshots_count"`
}

func (r *Repo) Stats(ctx context.Context, mode string) (*Stats, error) {
	if mode == "" {
		mode = "raw-data"
	}
	var s Stats
	if err := r.runJSON(ctx, &s, "stats", "--no-lock", "--mode", mode); err != nil {
		return nil, err
	}
	return &s, nil
}

// Check verifies repository structure. readDataSubset like "5%" or "1/12" also
// verifies pack contents; empty checks metadata only.
//
// Bulk data could be verified for less: a Storage Box's restricted shell exposes
// sha256sum, and restic names pack files by the SHA-256 of their contents, so
// packs could be checked there with no download at all.
func (r *Repo) Check(ctx context.Context, readDataSubset string, emit func(Event)) error {
	args := []string{"check"}
	if readDataSubset != "" {
		args = append(args, "--read-data-subset", readDataSubset)
	}
	return r.stillThere(ctx, r.run(ctx, KindCheck, emit, args...))
}

// CheckMore is Check right after another one, for more of the data. What holds the storage
// together was read from there a moment ago, and comes out of the cache this time.
func (r *Repo) CheckMore(ctx context.Context, readDataSubset string, emit func(Event)) error {
	return r.stillThere(ctx, r.run(ctx, KindCheck, emit, "check", "--with-cache", "--read-data-subset", readDataSubset))
}

// MostPieces is how many pieces the data can be read back in: restic goes by the first byte of
// what each file of it is called.
const MostPieces = 256

// Piece is what Check has to be told to read back one of the pieces, counted from nought, that a
// part of the data is divided into. There is a power of two of them, in such an order that the
// first three of eight are the first six of sixteen. The parts are counted from one, as restic
// does.
func Piece(part, parts, piece, pieces int) string {
	at := bits.Reverse(uint(piece)) >> (bits.UintSize - bits.Len(uint(pieces-1)))
	return fmt.Sprintf("%d/%d", part+parts*int(at), parts*pieces)
}

// stillThere is what came of a check, except that damage is none when the storage has
// gone. From a drive that is pulled out in the middle everything is missing, one file
// after another, and restic says of it what it says of a drive that is breaking. What
// it has read and found wrong it had there to read.
func (r *Repo) stillThere(ctx context.Context, err error) error {
	if err == nil || !Damaged(err.Error()) || wrong.MatchString(lasting(err.Error())) || !r.WentAway(ctx) {
		return err
	}
	return errWentAway
}

// WentAway reports whether the storage that something was just read from is no longer
// there to be asked.
func (r *Repo) WentAway(ctx context.Context) bool {
	found, _, why := r.look(ctx, "--no-lock")
	return found == FoundNothing || why != nil && ctx.Err() == nil && away(why.Error())
}

// away reports whether a failure says that there is no storage there now. One that
// says anything else may well be the damage.
func away(msg string) bool {
	return Unanswered(msg) || Dropped(msg) || HungUp(msg) || saysAny(strings.ToLower(english(msg)),
		"the device is not ready", "the device is not connected", "a device which does not exist was specified")
}

var errWentAway = errors.New("the storage went away in the middle of the check")

// AllThere makes sure that storage still has every file that restic's own lists
// name, at its full size, and with them all that the backups with these tags are
// made of. It fails as a check does that found damage.
//
// restic goes by those lists in everything. What they name counts as stored and is
// not sent again, however often a file is read afresh here, and whether it is
// still there comes out when somebody wants it back.
//
// None of the data is read back, so it takes as long as listing what is stored. It
// holds no lock either: others may be storing something meanwhile, and what is on
// its way is in no list yet.
func (r *Repo) AllThere(ctx context.Context, tags []string, emit func(Event)) error {
	emit(Confirming{})
	return r.stillThere(ctx, r.run(ctx, KindCheck, emit, "check", "--no-lock", "--with-cache", "--tag", strings.Join(tags, ",")))
}

// Confirming is storage being asked whether it still has all that it should. There
// is no word of how far along that is.
type Confirming struct{}

func (Confirming) isEvent() {}

// Unlock removes locks left behind by processes that died mid-run.
//
// This matters more than it sounds. A backup takes a shared lock and a prune
// takes an exclusive one, so a lock orphaned by a killed backup keeps every
// later backup working while silently blocking every later prune — the
// repository quietly stops being able to reclaim space, and nothing says so
// until somebody goes looking.
//
// It fails, as IsLocked has it, where one of them may still be somebody's; see
// leftBehind. removeAll takes live locks too, so it is only safe when nothing else
// can be touching the repository.
func (r *Repo) Unlock(ctx context.Context, removeAll bool) error {
	if removeAll {
		return r.document(ctx, nil, "unlock", "--remove-all")
	}
	how, err := r.leftBehind(ctx)
	if how == nil || err != nil {
		return err
	}
	return r.document(ctx, nil, how...)
}

// ArchiveTag marks a snapshot holding files that were deleted from disk once it
// was verified, which makes it the only copy of them. No cleanup removes one;
// see internal/maintenance.
const ArchiveTag = "archive"

// MendingTag marks a snapshot that is of nothing by itself. A repair stores with it what other
// backups in the same storage lack, and forgets it once they have that back.
const MendingTag = "filesync-mending"

// Mending reports whether this is such a one.
func (s Snapshot) Mending() bool { return slices.Contains(s.Tags, MendingTag) }

// ForgetWithin keeps one host's snapshots from the last `within` and forgets
// the rest — the policy for a repository another machine writes to.
//
// restic measures `within` back from the newest snapshot in each group, not
// from now, so a writer that stops backing up keeps its last 30 days rather
// than having them aged out from under it. Grouping is left at restic's
// default of host and paths.
func (r *Repo) ForgetWithin(ctx context.Context, host, within string, prune bool) error {
	if host == "" || within == "" {
		return errors.New("forget: a host and a keep-within duration are both required")
	}
	return r.runJSON(ctx, nil, forgetWithinArgs(host, within, prune)...)
}

func forgetWithinArgs(host, within string, prune bool) []string {
	args := []string{"forget", "--host", host, "--keep-within", within}
	if prune {
		args = append(args, "--prune")
	}
	return args
}

// exitLocked is restic's exit status for "could not lock the repository",
// documented since 0.17.
const exitLocked = 11

// IsLocked reports whether err is restic giving up on a lock that another
// client holds — on a shared repository, an ordinary collision rather than a
// fault. The message is checked as well as the exit status, for a restic old
// enough to exit 1. That it could not make a lock of its own is no sign of another:
// the connection may have broken off, or the disk be full.
//
// A lock that is broken, as after a power cut, keeps everybody out just the same, even
// from getting something back.
func IsLocked(err error) bool {
	if err == nil {
		return false
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) && ee.ExitCode() == exitLocked {
		return true
	}
	return locked(strings.ToLower(err.Error()))
}

func locked(low string) bool {
	return saysAny(low, "repository is already locked", "invalid lock file")
}

// maxPerCommand is how many snapshots one restic command is given by ID.
// Windows allows a command line 32,767 characters and an ID is 64 of them, so
// a first cleanup after months of hourly backups does not fit in one, and
// neither does taking a key out of all of its copies.
var maxPerCommand = 400

// perCommand is maxPerCommand, or fewer when args, which stand before the IDs,
// are long: every path a key is taken out of is among them.
func perCommand(args []string) int {
	room := 30_000 // the rest is for restic's own path and the global options
	for _, a := range args {
		room -= len(a) + len(` ""`)
	}
	return max(1, min(maxPerCommand, room/(64+1)))
}

// ForgetIDs removes exactly the named snapshots, and is the only way Spareshelf
// removes any of its own.
//
// restic can also choose for itself, by a policy or a tag. Naming them is both
// unambiguous and safer: the caller has already worked out, and can show,
// precisely what will be destroyed. Under an append-only backend this is
// refused by design; see package maintenance.
func (r *Repo) ForgetIDs(ctx context.Context, ids []string, prune bool, maxRepack string) error {
	if len(ids) == 0 {
		return errors.New("forget: no snapshots given")
	}
	for _, id := range ids {
		if strings.HasPrefix(id, "-") {
			return fmt.Errorf("forget: %q is not a snapshot ID", id)
		}
	}
	for len(ids) > 0 {
		batch := ids[:min(len(ids), maxPerCommand)]
		ids = ids[len(batch):]
		args := []string{"forget"}
		// Reclaiming the space reads the whole index and rewrites what is left,
		// so once, behind the last of them.
		if prune && len(ids) == 0 {
			args = append(args, "--prune")
			if maxRepack != "" {
				args = append(args, "--max-repack-size", maxRepack)
			}
		}
		if err := r.runJSON(ctx, nil, append(args, batch...)...); err != nil {
			return err
		}
	}
	return nil
}

// StatsFor reports the restore size of specific snapshots, which is what you
// need to confirm one snapshot's contents are genuinely covered by another
// before deleting the first.
func (r *Repo) StatsFor(ctx context.Context, mode string, ids ...string) (*Stats, error) {
	if mode == "" {
		mode = "restore-size"
	}
	args := append([]string{"stats", "--mode", mode}, ids...)
	var s Stats
	if err := r.runJSON(ctx, &s, args...); err != nil {
		return nil, err
	}
	return &s, nil
}
