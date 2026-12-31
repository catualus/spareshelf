package main

import (
	"cmp"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"maps"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/catualus/spareshelf/internal/catalog"
	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/excludes"
	"github.com/catualus/spareshelf/internal/restic"
	"github.com/catualus/spareshelf/internal/storage"
	"github.com/wailsapp/wails/v3/pkg/application"
)

// The Files screen: everything in storage, browsed like a drive.
//
// Snapshots answer "which backups exist". The question people bring is "is my
// file in there, and can I have it back" — and answering it by picking a
// snapshot and then walking into it one two-second listing at a time asks them
// to think in the storage format instead of in their own folders. This screen
// shows every saved thing as a folder, each at its newest backup: browsable,
// searchable and restorable file by file, with older versions one click away.
//
// It is quick because it does not ask the storage box while you browse. Each
// backup is indexed once, in full, in the background (see internal/catalog),
// and every folder, total and search after that is answered from the index.
// Until an index exists, folders are listed one at a time straight from the
// repository, so nothing is ever blocked behind indexing.

// filesGroup is one thing that has been saved — a folder source, archived
// recordings, an untagged backup — and every backup of it, newest first.
type filesGroup struct {
	Key  string `json:"key"`
	Name string `json:"name"`
	Kind string `json:"kind"` // source | aged | other
	Repo string `json:"repo"`
	// PC is the other PC these are the backups of, or "" for this one's.
	PC string `json:"pc,omitempty"`
	// Tag selects this group's snapshots for restic, which is how a file's
	// versions are found without searching every snapshot in the repository.
	Tag string `json:"tag"`
	// Archived: the copy in storage is the only one; it is not on this disk.
	Archived bool `json:"archived"`
	// Gone: stored, but no longer set up to be backed up.
	Gone bool `json:"gone"`
	// Twin: another storage has one of the same name. A folder that is sent to
	// other storage stays in the one it was in.
	Twin bool `json:"twin,omitempty"`
	// Read is when the storage was asked for these. What was stored after that is not
	// among them, which says nothing about whether it is there.
	Read  time.Time   `json:"read"`
	Snaps []groupSnap `json:"snaps"`
}

// title is the group's name on a screen, which says what storage it is in when
// nothing else tells it from its twin.
func (g *filesGroup) title() string {
	if g.Twin {
		return g.Name + " (" + g.Repo + ")"
	}
	return g.Name
}

type groupSnap struct {
	ID    string    `json:"id"`
	Time  time.Time `json:"time"`
	Paths []string  `json:"paths"`
	Files int64     `json:"files"` // from restic's summary; 0 when it has none
	Bytes int64     `json:"bytes"`
	Tree  string    `json:"tree,omitempty"`
	// Empty is a backup that holds no file, by restic's own count.
	Empty bool `json:"empty,omitempty"`
	// Archive is a backup made to delete the files it holds, which no prune
	// removes.
	Archive bool `json:"archive,omitempty"`
	// Original is the ID that it had before somebody took something out of it.
	Original string `json:"original,omitempty"`
	// Partly is one that something was taken out of because it could not be read.
	Partly bool `json:"partly,omitempty"`
	// Parts is set on the one made-up backup of an aged group: everything
	// its archives hold, read as one folder. It is not a snapshot; these are.
	Parts []string `json:"parts,omitempty"`
}

func (s groupSnap) merged() bool { return len(s.Parts) > 0 }

// mergedID begins the ID of a made-up backup. The rest of it is made of its parts'.
const mergedID = "all-"

func (g *filesGroup) latest() groupSnap { return g.Snaps[0] }

// snap is the backup with that ID, or one that was made of it.
func (g *filesGroup) snap(id string) (groupSnap, bool) {
	is := func(it string) bool { return it != "" && it == id || len(id) >= 8 && strings.HasPrefix(it, id) }
	i := slices.IndexFunc(g.Snaps, func(s groupSnap) bool { return is(s.ID) })
	if i < 0 {
		i = slices.IndexFunc(g.Snaps, func(s groupSnap) bool { return is(s.Original) })
	}
	if i < 0 {
		return groupSnap{}, false
	}
	return g.Snaps[i], true
}

// ------------------------------------------------------------------ grouping

// groupSnapshots sorts one repository's snapshots into the things they are
// backups of, using the tags every job writes and the PC that made them.
//
// The PC because two of them can share a repository, and the tags alone do not
// say whose a backup is: every install has a "documents". Listed as one thing,
// the newest backup was whichever PC ran last, so a folder showed the other
// PC's files, and deleting it deleted both.
func groupSnapshots(cfg *config.Config, repoName string, snaps []restic.Snapshot) []*filesGroup {
	byKey, cut := map[string]*filesGroup{}, agreeable.cut(repoName)
	var order []string
	for _, s := range snaps {
		if s.Mending() {
			continue // it is a part of others
		}
		kind, id, tag := classifySnapshot(s.Tags)
		if kind == "other" {
			id = pathsKey(s.Paths)
		}
		key, pc := repoName+"/"+kind+":"+id, madeBy(cfg, repoName, s)
		if pc != "" {
			key += "@" + pc
		}
		g, ok := byKey[key]
		if !ok {
			g = &filesGroup{Key: key, Kind: kind, Repo: repoName, PC: pc, Tag: tag}
			byKey[key] = g
			order = append(order, key)
		}
		gs := groupSnap{ID: s.ID, Time: s.Time, Paths: s.Paths, Tree: s.Tree, Empty: s.Empty(),
			Archive: slices.Contains(s.Tags, restic.ArchiveTag), Original: s.Original, Partly: s.Partly() || cut[s.Original]}
		if s.Summary != nil {
			gs.Files, gs.Bytes = s.Summary.TotalFiles, s.Summary.TotalBytes
		}
		g.Snaps = append(g.Snaps, gs)
	}
	out := make([]*filesGroup, 0, len(order))
	for _, key := range order {
		g := byKey[key]
		sort.SliceStable(g.Snaps, func(i, j int) bool { return g.Snaps[i].Time.After(g.Snaps[j].Time) })
		// The settings say whether this PC's folder is archived. Another PC's
		// are not here to ask, but an archive is always the last backup made
		// of a folder until it is restored.
		if g.PC != "" {
			g.Archived = g.latest().Archive
		}
		if isApart(g.Kind) {
			mergeAged(cfg, g)
		}
		nameGroup(cfg, g)
		out = append(out, g)
	}
	return out
}

// folderIn is what a storage has of one folder of this PC, by what it said at read that
// it has. A folder that it has nothing of is in it all the same, with no backups.
func folderIn(cfg *config.Config, repoName, id string, snaps []restic.Snapshot, read time.Time) *filesGroup {
	return newContents(read, groupSnapshots(cfg, repoName, snaps)).folder(repoName, id)
}

// mergeAged puts a made-up backup in front of an aged group's archives that
// holds all of them at once. Each night archives only what aged out that
// night, so any one of them is a fraction of what was moved off the disk, and
// finding a recording would mean knowing which night took it.
//
// An archive is backed up file by file, so its own paths are those files.
// Every archive of the group is given the source's folders as its roots
// instead, which is what lets their indexes line up and be merged.
func mergeAged(cfg *config.Config, g *filesGroup) {
	var roots []string
	src, listed := sourceOf(cfg, g)
	if listed {
		roots = src.Paths
	} else if g.Kind == "rest" {
		roots = restRoots(g)
	} else {
		var all []string
		for _, s := range g.Snaps {
			all = append(all, s.Paths...)
		}
		roots = []string{commonDir(all)}
	}
	m := groupSnap{Time: g.Snaps[0].Time, Paths: roots}
	for i := range g.Snaps {
		if g.Snaps[i].Paths = rootsThen(cfg, roots, g.Snaps[i].Paths); !listed {
			g.Snaps[i].Paths = roots
		}
		m.Partly = m.Partly || g.Snaps[i].Partly
		m.Parts = append(m.Parts, g.Snaps[i].ID)
		m.Files += g.Snaps[i].Files
		m.Bytes += g.Snaps[i].Bytes
	}
	sum := sha1.Sum([]byte(strings.Join(m.Parts, ",")))
	m.ID = mergedID + hex.EncodeToString(sum[:8])
	g.Snaps = append([]groupSnap{m}, g.Snaps...)
}

// rootsThen is where the folders at roots were when files in them were archived. That was
// somewhere else on the PC whose place this one took, and by where they are now nothing of
// what it had archived was found.
func rootsThen(cfg *config.Config, roots, files []string) []string {
	out := slices.Clone(roots)
	for i, root := range roots {
		for _, f := range files {
			at := placeOf(cfg, f)
			rel, err := filepath.Rel(root, at)
			if err == nil && rel == "." { // what was left of an archived folder, which is all of it
				out[i] = f
				break
			}
			if err != nil || !config.Covers(root, at) {
				continue
			}
			if n := len(f) - len(rel); !strings.EqualFold(at, f) && n > 1 && strings.EqualFold(f[n:], rel) {
				out[i] = strings.TrimRight(f[:n], `\`)
			}
			break
		}
	}
	return out
}

// commonDir is the deepest folder holding every one of paths, which are
// files.
func commonDir(paths []string) string {
	if len(paths) == 0 {
		return ""
	}
	split := func(p string) []string {
		return strings.FieldsFunc(p, func(r rune) bool { return r == '/' || r == '\\' })
	}
	first := split(paths[0])
	common := first[:max(len(first)-1, 0)]
	for _, p := range paths[1:] {
		segs := split(p)
		n := 0
		for n < len(common) && n < len(segs)-1 && strings.EqualFold(common[n], segs[n]) {
			n++
		}
		common = common[:n]
	}
	if len(common) > 0 && len(common[0]) == 2 && common[0][1] == ':' {
		return strings.Join(common, `\`)
	}
	return "/" + strings.Join(common, "/")
}

// classifySnapshot reads what a snapshot is a backup of from its tags.
func classifySnapshot(tags []string) (kind, id, tag string) {
	for _, t := range tags {
		if id, ok := strings.CutPrefix(t, agedTagPrefix); ok {
			return "aged", id, restic.ArchiveTag + "," + agedTagPrefix + id
		}
		if id, ok := strings.CutPrefix(t, restTag); ok && slices.Contains(tags, restic.ArchiveTag) {
			return "rest", id, restic.ArchiveTag + "," + restTag + id
		}
	}
	if src := restic.SourceOf(tags); src != "" {
		return "source", src, "source=" + src
	}
	return "other", "", ""
}

// pathsKey identifies an untagged backup by what it backed up, so repeated
// backups of the same folders group together.
func pathsKey(paths []string) string {
	p := append([]string(nil), paths...)
	sort.Strings(p)
	sum := sha1.Sum([]byte(strings.Join(p, "\x00")))
	return hex.EncodeToString(sum[:6])
}

// sourceKey is the key of the group that holds a source of this PC's backups in a
// repository.
func sourceKey(repoName, id string) string { return repoName + "/source:" + id }

// sourceOf is the source of this PC that g holds the backups of. Another PC's
// source with the same ID is a different folder, so its groups have none.
func sourceOf(cfg *config.Config, g *filesGroup) (config.Source, bool) {
	if g.PC != "" {
		return config.Source{}, false
	}
	return cfg.Source(groupID(g))
}

// onPC is a folder's name with the PC it is on, for one that is not this one.
func onPC(name, pc string) string {
	if pc == "" {
		return name
	}
	return name + " on " + pc
}

func nameGroup(cfg *config.Config, g *filesGroup) {
	latest := g.latest()
	src, ok := sourceOf(cfg, g)
	switch g.Kind {
	case "source":
		if ok {
			g.Name, g.Archived = src.Name, src.Archived
			return
		}
		// What another PC still backs up is not known here.
		g.Gone = g.PC == ""
		g.Name = onPC(firstBase(latest.Paths, groupID(g)), g.PC)
	case "aged":
		// Whatever is in here was deleted from disk once it was stored.
		g.Archived = true
		name := firstBase(latest.Paths, groupID(g))
		if ok {
			name = src.Name
		}
		g.Name = onPC(name, g.PC) + " — archived recordings"
	case "rest":
		g.Archived = true
		name := firstBase(latest.Paths, groupID(g))
		if ok {
			// Bringing the folder back brings these back too, but not those of an earlier time that it
			// was archived. Having it backed up again brings nothing back.
			name, g.Archived = src.Name, src.Archived || slices.ContainsFunc(g.Snaps, func(s groupSnap) bool {
				return !s.merged() && !s.Empty && !src.IsBack(s.ID, s.Original, s.Time, s.Files, s.Bytes)
			})
		}
		g.Name = onPC(name, g.PC) + " — archived later"
	default:
		g.Name = onPC(firstBase(latest.Paths, "Other backup"), g.PC)
	}
}

func firstBase(paths []string, fallback string) string {
	if len(paths) == 0 {
		return fallback
	}
	p := append([]string(nil), paths...)
	sort.Strings(p)
	if b := filepathBase(p[0]); b != "" {
		return b
	}
	return fallback
}

// kindRank orders the top level: what was chosen to be backed up, then what
// was archived, then anything else. Another PC's come after all of this one's,
// in the same order.
var kindRank = map[string]int{"source": 0, "aged": 1, "rest": 1, "other": 2}

func sortGroups(gs []*filesGroup) {
	sort.SliceStable(gs, func(i, j int) bool {
		a, b := gs[i], gs[j]
		if a.PC != b.PC {
			return strings.ToLower(a.PC) < strings.ToLower(b.PC) // "" first
		}
		if kindRank[a.Kind] != kindRank[b.Kind] {
			return kindRank[a.Kind] < kindRank[b.Kind]
		}
		if a.Gone != b.Gone {
			return !a.Gone
		}
		return cmp.Or(cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)), cmp.Compare(a.Repo, b.Repo)) < 0
	})
}

// tellApart finds the groups whose name is in more than one storage.
func tellApart(gs []*filesGroup) {
	in := map[string][]string{}
	for _, g := range gs {
		if n := strings.ToLower(g.Name); !slices.Contains(in[n], g.Repo) {
			in[n] = append(in[n], g.Repo)
		}
	}
	for _, g := range gs {
		g.Twin = len(in[strings.ToLower(g.Name)]) > 1
	}
}

// ------------------------------------------------------------------- manager

// filesMgr owns the list of saved things and their indexes.
type filesMgr struct {
	app *App

	mu       sync.Mutex
	groups   []*filesGroup
	fromDisk bool            // the list is last run's, not yet confirmed this run
	listed   map[string]bool // the repositories it has been read from this run
	// asked is when each repository was last asked, in this run or an earlier one, by its name.
	// By its key it is when one was asked for a folder alone, after that, and had nothing of it.
	asked    map[string]time.Time
	failed   map[string]string // those that could not be read the last time, and why
	listedAt time.Time         // last successful listing this run
	triedAt  time.Time         // last attempt, successful or not
	listing  bool
	again    bool          // asked for while it was listing
	learnt   []*filesGroup // what storage said of one saved thing meanwhile, see learn
	listErr  string        // why none of it could be read
	lost     []LostArchive // what tellArchives told of last
	relistT  *time.Timer
	reading  sync.WaitGroup // every reading, until what it found is on disk as well

	mem    map[string]*memIndex // snapshot ID → index held in memory
	builds map[string]*indexBuild
	queue  []*indexBuild
	wake   chan struct{}
	loadMu sync.Mutex // one index read from disk at a time
}

type memIndex struct {
	x    *catalog.Index
	used time.Time
}

// indexBuild is an index being made, waiting to be, or that failed.
type indexBuild struct {
	snapshotID string
	key        string
	repo       string
	roots      []string
	tree       string
	when       time.Time
	total      int64
	done       atomic.Int64

	background bool
	running    bool
	err        string
	failedAt   time.Time
}

// IndexState is what the screen is told about one backup's index.
type IndexState struct {
	Key        string `json:"key"`
	SnapshotID string `json:"snapshotId"`
	When       string `json:"when,omitempty"`
	// ready | building | queued | waiting | failed | none. "waiting" is a
	// background index held back while a backup or restore runs.
	State string `json:"state"`
	Done  int64  `json:"done"`
	Total int64  `json:"total"`
	Error string `json:"error,omitempty"`
}

var files = newFiles(nil)

// newFiles is a list with nothing in it yet.
func newFiles(a *App) *filesMgr {
	return &filesMgr{
		app:    a,
		listed: map[string]bool{},
		asked:  map[string]time.Time{},
		mem:    map[string]*memIndex{},
		builds: map[string]*indexBuild{},
		wake:   make(chan struct{}, 1),
	}
}

// memIdle is how long an unused index stays in memory. The application runs
// all day in the tray; the largest index is tens of megabytes, and holding it
// for a screen nobody has looked at since lunch is not a good trade. Reading
// one back from disk takes well under a second.
const memIdle = 10 * time.Minute

func (m *filesMgr) start(a *App) {
	m.app = a
	if gs, asked, err := loadGroups(); err == nil {
		m.mu.Lock()
		m.groups, m.asked, m.fromDisk = gs, asked, true
		m.mu.Unlock()
	}
	go m.worker()
	go m.janitor()
	// After the startup caches, which also talk to the storage box. Racing
	// them buys nothing over a single link.
	time.AfterFunc(40*time.Second, m.relist)
}

// soon relists shortly after something may have changed what is stored. A
// run of queued jobs finishing one after another relists once, not per job.
func (m *filesMgr) soon() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.app == nil {
		return
	}
	if m.relistT != nil {
		m.relistT.Stop()
	}
	m.relistT = time.AfterFunc(20*time.Second, m.relist)
}

// ensureListed relists in the background if the list is older than maxAge.
func (m *filesMgr) ensureListed(maxAge time.Duration) {
	// A minute between attempts, so a storage box that cannot be reached is
	// not asked again every time the screen redraws.
	m.ifStale(maxAge, time.Minute)
}

// daily relists once a day, for the scheduler. Every job has that done, but where nothing is
// backed up by itself, as with nothing but archives, there may be none for weeks, and nobody
// would hear that something else had deleted one.
func (m *filesMgr) daily() {
	m.mu.Lock()
	begun := !m.triedAt.IsZero() // see start
	m.mu.Unlock()
	if begun {
		m.ifStale(24*time.Hour, time.Hour)
	}
}

func (m *filesMgr) ifStale(maxAge, between time.Duration) {
	m.mu.Lock()
	stale := !m.listing && (m.listedAt.IsZero() || time.Since(m.listedAt) > maxAge) &&
		time.Since(m.triedAt) > between
	m.mu.Unlock()
	if stale {
		go m.relist()
	}
}

// relist reads again what is stored. Asked while it is reading already, it goes
// round once more afterwards: what it is reading may be from before whatever it
// was asked for, such as storage that has just been added.
func (m *filesMgr) relist() {
	m.mu.Lock()
	if m.listing || m.app == nil {
		m.again = m.listing
		m.mu.Unlock()
		return
	}
	m.listing, m.again, m.triedAt, m.learnt = true, false, time.Now(), nil
	m.reading.Add(1)
	defer m.reading.Done()
	m.mu.Unlock()
	emitFiles("files-roots", nil)

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	byRepo, failed, err := m.app.discoverFiles(ctx)
	elsewhere := false // some of it, since it was asked
	if now, wrong := m.app.cfg(); wrong == nil {
		for repoName, has := range byRepo {
			elsewhere = elsewhere || has.elsewhere(now, repoName)
		}
	}

	m.mu.Lock()
	m.listing, m.again = false, m.again || elsewhere
	if m.again {
		defer m.relist()
	}
	if elsewhere {
		m.mu.Unlock()
		return
	}
	if err != nil {
		m.listErr = err.Error()
		m.mu.Unlock()
		emitFiles("files-roots", nil)
		return
	}
	news := false
	for repoName, has := range byRepo {
		news = news || !m.known(repoName)
		has.moved = has.movedAt.After(m.asked[repoName])
		byRepo[repoName] = has
		m.listed[repoName] = true
		m.forget(repoName, has.asked)
		m.asked[repoName] = has.asked
	}
	merged, asked := m.merge(byRepo, failed), maps.Clone(m.asked)
	m.groups, m.failed, m.listErr = merged, failed, ""
	none := len(byRepo) == 0 && len(failed) > 0
	if !none {
		m.fromDisk, m.listedAt = false, time.Now()
	}
	m.mu.Unlock()

	if !none {
		m.app.followArchives(byRepo)
		if m.app.takeIn(byRepo) || news {
			learned()
		}
		m.tellArchives()
		saveGroups(merged, asked)
		m.pruneDisk()
		m.prefetch()
	}
	emitFiles("files-roots", nil)
}

// merge is the list after a reading of everything: byRepo is what each storage has, and
// failed those that could not be read. m.mu is held.
func (m *filesMgr) merge(byRepo map[string]contents, failed map[string]string) []*filesGroup {
	var all []*filesGroup
	for _, has := range byRepo {
		all = append(all, has.groups...)
	}
	// A repository that could not be reached keeps what was known about it,
	// so one unreachable box does not make everything in it vanish.
	for repoName := range failed {
		for _, g := range m.groups {
			if g.Repo == repoName {
				kept := *g // the one on the list is being read
				all = append(all, &kept)
			}
		}
	}
	tellApart(all)
	sortGroups(all)

	// What a storage was asked for on its own meanwhile, right after a backup, is newer
	// than what this reading had already heard from it.
	for _, now := range m.learnt {
		asked := byRepo[now.Repo].asked
		if i := slices.IndexFunc(all, func(g *filesGroup) bool { return g.Key == now.Key }); i >= 0 {
			asked = all[i].Read
		}
		if now.Read.After(asked) {
			all = with(all, now)
		}
	}
	return all
}

// learn has the list say of one saved thing what its storage said just now.
func (m *filesMgr) learn(now *filesGroup) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.listing {
		m.learnt = append(m.learnt, now)
	}
	m.groups = with(m.groups, now)
	delete(m.asked, now.Key)
	if len(now.Snaps) == 0 {
		m.asked[now.Key] = now.Read
	}
}

// forget drops when a repository was asked, and when it was for a folder alone unless that
// was after then. m.mu is held.
func (m *filesMgr) forget(repoName string, then time.Time) {
	delete(m.asked, repoName)
	maps.DeleteFunc(m.asked, func(key string, at time.Time) bool {
		return strings.HasPrefix(key, repoName+"/") && !at.After(then)
	})
}

// with is these groups with now in the place of what they have of the same saved thing.
// One without any backups is none. They are new ones, as those on the list are being read.
func with(gs []*filesGroup, now *filesGroup) []*filesGroup {
	var all []*filesGroup
	for _, g := range gs {
		if g.Key != now.Key {
			one := *g
			all = append(all, &one)
		}
	}
	if len(now.Snaps) > 0 {
		one := *now
		all = append(all, &one)
	}
	tellApart(all)
	sortGroups(all)
	return all
}

// discoverFiles lists every repository's snapshots and groups them. A
// repository that cannot be read is reported in failed rather than failing
// the whole listing.
func (a *App) discoverFiles(ctx context.Context) (map[string]contents, map[string]string, error) {
	cfg, err := a.cfg()
	if err != nil {
		return nil, nil, err
	}
	byRepo := map[string]contents{}
	failed := map[string]string{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, r := range cfg.Repos {
		// What Spareshelf stored, not what another machine did — and listing it
		// would report "no stored password" here until one is set. What its owner
		// took back has nothing in it any more.
		if r.External || r.TakenBack != nil {
			continue
		}
		// All at once: restic goes on for minutes with storage that does not
		// answer, and a drive in this PC would be read after it, or not at all.
		// Without a network it is not asked in the first place. Whoever wants a folder
		// back from that drive waits for all of them.
		wg.Go(func() {
			why, has := "", contents{}
			if repo, err := openRepo(cfg, r.Name); err != nil {
				why = err.Error()
			} else if there, out := reachable(cfg, r.Name); !there {
				why = strings.TrimPrefix(out, waitingForNetwork)
			} else if has, err = listing(cfg, r.Name, cfg.Sources, func() ([]restic.Snapshot, error) { return repo.Snapshots(ctx) }); err != nil {
				// A folder in which nothing changes is up to date for a week without its
				// storage being asked. This asks after each run, and so it is what finds out
				// that the owner took it back.
				why = text(a.whyGone(cfg, r.Name, repo, err))
			} else if r.LentBy != "" {
				// Or stopped it. Where there is nothing but archives, nothing else asks at all.
				if said, err := storage.Said(ctx, r, repo); err == nil {
					a.heard(r, said.LimitBytes, said.Stopped || said.TakenBack)
				}
			}
			mu.Lock()
			defer mu.Unlock()
			if why != "" {
				failed[r.Name] = why
				return
			}
			has.movedAt = r.MovedAt
			byRepo[r.Name] = has
		})
	}
	wg.Wait()
	return byRepo, failed, nil
}

// prefetch queues an index of each group's newest backup, smallest first, so
// the many small ones are ready within seconds and the one enormous one does
// not hold them up.
func (m *filesMgr) prefetch() {
	m.mu.Lock()
	gs := append([]*filesGroup(nil), m.groups...)
	m.mu.Unlock()
	sort.SliceStable(gs, func(i, j int) bool { return gs[i].latest().Files < gs[j].latest().Files })
	for _, g := range gs {
		m.request(g, g.latest(), true)
	}
}

// pruneDisk deletes indexes nothing will ask for again: everything except each
// group's newest backup, the newest one already indexed (still shown while the
// newest is prepared), and whatever is open or being built.
func (m *filesMgr) pruneDisk() {
	dir, err := catalog.CacheDir()
	if err != nil {
		return
	}
	keep := map[string]bool{}
	m.mu.Lock()
	for id := range m.mem {
		keep[id] = true
	}
	for id := range m.builds {
		keep[id] = true
	}
	gs := append([]*filesGroup(nil), m.groups...)
	m.mu.Unlock()
	for _, g := range gs {
		keep[g.latest().ID] = true
		// A merged view is made from every part's index, so all are kept.
		for _, id := range g.latest().Parts {
			keep[id] = true
		}
		for _, s := range g.Snaps {
			if catalog.Has(dir, s.ID) {
				keep[s.ID] = true
				break
			}
		}
	}
	catalog.Prune(dir, keep)
}

func (m *filesMgr) group(key string) *filesGroup {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, g := range m.groups {
		if g.Key == key {
			return g
		}
	}
	return nil
}

// folder is what a repository has of a folder of this PC. That can be one without any backups,
// and it is nil where nobody has asked yet.
func (m *filesMgr) folder(repoName, id string) *filesGroup {
	key := sourceKey(repoName, id)
	if g := m.group(key); g != nil {
		return g
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	asked, alone := m.asked[key]
	if !alone {
		asked = m.asked[repoName]
	}
	if asked.IsZero() {
		return nil
	}
	return &filesGroup{Key: key, Kind: "source", Repo: repoName, Read: asked}
}

// isListed reports whether a repository has a backup, by the list, whoever's it is by now.
func (m *filesMgr) isListed(repoName, id string) bool {
	return slices.ContainsFunc(m.snapshotGroups(), func(g *filesGroup) bool {
		_, there := g.snap(id)
		return g.Repo == repoName && there
	})
}

func (m *filesMgr) snapshotGroups() []*filesGroup {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]*filesGroup(nil), m.groups...)
}

// listedNow is the list, and which repositories it has been read from since
// Spareshelf started. What is kept from last time is fine to look at, but no
// basis for saying what a change would remove: with one of two repositories out
// of reach, a question said nothing would go from it.
func (m *filesMgr) listedNow() ([]*filesGroup, map[string]bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.groups), maps.Clone(m.listed)
}

// freeID is the ID to back a folder up under: one that no other folder has, on
// the list or in storage.
//
// A folder that was taken off the list still has its backups filed under its
// ID. A new one of the same name came by it, and with it the old one's backups:
// they were shown as its versions, thinned by its history and deleted with its
// own.
//
// The same folder put on the list again goes on where it left off, whatever it
// was called there.
func (m *filesMgr) freeID(cfg *config.Config, src config.Source) string {
	want := config.NewID("src", src.Name)
	free := func(id string) bool {
		_, taken := cfg.Source(id)
		return !taken && !m.holdsAnother(cfg, id, src.Paths)
	}
	// What has never been read here may hold a folder of any name: a PC that has
	// just been set up does not know yet. A number of its own keeps them apart.
	if slices.ContainsFunc(cfg.Resolve(src).Storages(), func(repo string) bool { return !m.knows(repo) }) {
		want = fmt.Sprintf("%s-%d", want, time.Now().UnixNano()%1e6)
	} else if g := m.latestOf(cfg, src.Paths, free); g != nil {
		return groupID(g)
	}
	return config.Unused(want, func(id string) bool { return !free(id) })
}

// latestOf is what holds the newest backup this PC has made of the folder at
// paths, of those whose ID is free, or nil.
func (m *filesMgr) latestOf(cfg *config.Config, paths []string, free func(id string) bool) *filesGroup {
	var newest *filesGroup
	for _, g := range m.snapshotGroups() {
		if g.PC == "" && g.Kind == "source" && (newest == nil || g.latest().Time.After(newest.latest().Time)) &&
			restic.OfFolder(placesOf(cfg, g.latest().Paths), paths) && free(groupID(g)) {
			newest = g
		}
	}
	return newest
}

// knows reports whether what a repository holds has been read, now or when
// Spareshelf last ran.
func (m *filesMgr) knows(repoName string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.known(repoName)
}

// known is knows, with m.mu held.
func (m *filesMgr) known(repoName string) bool {
	_, asked := m.asked[repoName]
	return asked || m.listed[repoName] ||
		slices.ContainsFunc(m.groups, func(g *filesGroup) bool { return g.Repo == repoName })
}

// added is about storage that was put in the settings just now. There is nothing in it where
// made says that Spareshelf has made it itself. Of any other nobody knows, whatever was in the
// one that had this name before.
func (m *filesMgr) added(repoName string, made bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.listed[repoName] = made
	if m.forget(repoName, time.Now()); made {
		m.asked[repoName] = time.Now()
	}
}

// replace is about storage that is somewhere else since just now, and has this in it there. It
// takes the place of what was in it where it was, before anything is asked for from there.
func (m *filesMgr) replace(repoName string, has contents) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var all []*filesGroup
	for _, g := range m.groups {
		if g.Repo != repoName {
			one := *g // the one on the list is being read
			all = append(all, &one)
		}
	}
	all = append(all, has.groups...)
	tellApart(all)
	sortGroups(all)
	m.groups, m.listed[repoName] = all, true
	m.forget(repoName, has.asked)
	m.asked[repoName] = has.asked
	delete(m.failed, repoName)
}

// holdsAnother reports whether any of what this PC has stored under a source ID
// is of some other folder than the one at paths.
func (m *filesMgr) holdsAnother(cfg *config.Config, id string, paths []string) bool {
	var below []string
	for _, p := range paths {
		below = append(below, strings.ToLower(filepath.Clean(p)))
	}
	return slices.ContainsFunc(m.snapshotGroups(), func(g *filesGroup) bool {
		// What was archived later is of a folder that has an archive as well, which says it.
		if g.PC != "" || g.Kind == "other" || g.Kind == "rest" || groupID(g) != id {
			return false
		}
		return slices.ContainsFunc(g.Snaps, func(s groupSnap) bool {
			were := placesOf(cfg, s.Paths)
			if g.Kind == "aged" {
				// Recordings are archived from below the folder, not as it.
				return !slices.ContainsFunc(were, func(p string) bool {
					return excludes.Under(strings.ToLower(filepath.Clean(p)), below)
				})
			}
			return !restic.OfFolder(were, paths)
		})
	})
}

// had is every path that this PC's backups of a folder have had, the older ones as well, in
// whichever storage. Which links in it are followed goes by that; see coverage.Expand.
func (m *filesMgr) had(cfg *config.Config, id string) []string {
	paths := map[string]bool{}
	for _, g := range m.snapshotGroups() {
		if g.PC != "" || g.Kind != "source" || groupID(g) != id {
			continue
		}
		for _, s := range g.Snaps {
			for _, p := range s.Paths {
				paths[p] = true
			}
		}
	}
	return placesOf(cfg, slices.Collect(maps.Keys(paths)))
}

// has reports whether an index is available without reading it.
func (m *filesMgr) has(id string) bool {
	m.mu.Lock()
	_, ok := m.mem[id]
	m.mu.Unlock()
	if ok {
		return true
	}
	if s, ok := m.mergedSnap(id); ok {
		for _, p := range s.Parts {
			if !m.has(p) {
				return false
			}
		}
		return true
	}
	dir, err := catalog.CacheDir()
	return err == nil && catalog.Has(dir, id)
}

// index returns a backup's index, reading it from disk if need be, or nil if
// there is none yet.
func (m *filesMgr) index(id string) *catalog.Index {
	m.mu.Lock()
	if mi, ok := m.mem[id]; ok {
		mi.used = time.Now()
		m.mu.Unlock()
		return mi.x
	}
	m.mu.Unlock()

	if s, ok := m.mergedSnap(id); ok {
		return m.mergedIndex(s)
	}

	m.loadMu.Lock()
	defer m.loadMu.Unlock()
	m.mu.Lock() // someone else may have read it while this waited
	if mi, ok := m.mem[id]; ok {
		mi.used = time.Now()
		m.mu.Unlock()
		return mi.x
	}
	m.mu.Unlock()

	dir, err := catalog.CacheDir()
	if err != nil || !catalog.Has(dir, id) {
		return nil
	}
	x, err := catalog.Load(dir, id)
	if err != nil {
		// Damaged, or written by an older version: rebuilt on request.
		log.Printf("files: %v; discarding it", err)
		catalog.Discard(dir, id)
		return nil
	}
	m.mu.Lock()
	m.mem[id] = &memIndex{x: x, used: time.Now()}
	m.mu.Unlock()
	return x
}

// holds reports whether one backup is known to have every file of another, as that has it.
// That takes the lists of both, and nothing is read for it: without them it is not known.
func (m *filesMgr) holds(id, other string) bool {
	x := m.index(id)
	if x == nil {
		return false
	}
	o := m.index(other)
	return o != nil && x.Holds(o)
}

// indexWait is index for someone who needs the answer now: an index that
// does not exist yet is asked for in the foreground and waited for, up to
// timeout. nil if it is not there by then, or its build failed.
func (m *filesMgr) indexWait(g *filesGroup, s groupSnap, timeout time.Duration) *catalog.Index {
	if x := m.index(s.ID); x != nil {
		return x
	}
	m.request(g, s, false)
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		time.Sleep(250 * time.Millisecond)
		if x := m.index(s.ID); x != nil {
			return x
		}
		if m.state(g.Key, s).State == "failed" {
			return nil
		}
	}
	return nil
}

// mergedSnap finds the made-up backup with this ID.
func (m *filesMgr) mergedSnap(id string) (groupSnap, bool) {
	if !strings.HasPrefix(id, mergedID) {
		return groupSnap{}, false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, g := range m.groups {
		if len(g.Snaps) > 0 && g.Snaps[0].ID == id && g.Snaps[0].merged() {
			return g.Snaps[0], true
		}
	}
	return groupSnap{}, false
}

// mergedIndex is made from its parts' indexes once all of them exist. It is
// cheap to make — the parts are tens of files each — so it is kept in memory
// only and made again when needed.
func (m *filesMgr) mergedIndex(s groupSnap) *catalog.Index {
	parts := make([]*catalog.Index, 0, len(s.Parts))
	for _, p := range s.Parts {
		x := m.index(p)
		if x == nil {
			return nil
		}
		parts = append(parts, x)
	}
	x := catalog.Merge(s.ID, parts)
	m.mu.Lock()
	m.mem[s.ID] = &memIndex{x: x, used: time.Now()}
	m.mu.Unlock()
	return x
}

// request makes sure an index of s will exist. A foreground request — someone
// is looking at it — goes to the front of the queue and runs even while a job
// does; a background one waits for the queue to be idle.
func (m *filesMgr) request(g *filesGroup, s groupSnap, background bool) {
	if m.has(s.ID) {
		return
	}
	if s.merged() {
		for _, id := range s.Parts {
			if p, ok := g.snap(id); ok {
				m.request(g, p, background)
			}
		}
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if b, ok := m.builds[s.ID]; ok {
		if b.running {
			return
		}
		if b.err != "" {
			// A failure is retried when someone asks, but not re-attempted
			// in the background every few minutes against a box that is
			// down.
			if background && time.Since(b.failedAt) < 30*time.Minute {
				return
			}
			b.err = ""
			b.done.Store(0)
			b.background = background
			m.enqueueLocked(b)
			return
		}
		if !background && b.background {
			b.background = false
			m.removeLocked(b)
			m.enqueueLocked(b)
		}
		return
	}
	b := &indexBuild{
		snapshotID: s.ID, key: g.Key, repo: g.Repo, roots: s.Paths, tree: s.Tree,
		when: s.Time, total: s.Files, background: background,
	}
	m.builds[s.ID] = b
	m.enqueueLocked(b)
}

func (m *filesMgr) enqueueLocked(b *indexBuild) {
	if b.background {
		m.queue = append(m.queue, b)
	} else {
		// The most recent thing asked for is what is on screen now.
		m.queue = append([]*indexBuild{b}, m.queue...)
	}
	select {
	case m.wake <- struct{}{}:
	default:
	}
}

func (m *filesMgr) removeLocked(b *indexBuild) {
	for i, q := range m.queue {
		if q == b {
			m.queue = append(m.queue[:i], m.queue[i+1:]...)
			return
		}
	}
}

func (m *filesMgr) state(key string, s groupSnap) IndexState {
	st := IndexState{Key: key, SnapshotID: s.ID, When: humanTime(s.Time), Total: s.Files}
	if m.has(s.ID) {
		st.State = "ready"
		return st
	}
	if s.merged() {
		// As far along as its parts are, and in the state of the first one
		// that is not done.
		g := m.group(key)
		st.State = "ready"
		for _, id := range s.Parts {
			var p groupSnap
			ok := false
			if g != nil {
				p, ok = g.snap(id)
			}
			if !ok {
				continue
			}
			ps := m.state(key, p)
			if ps.State == "ready" {
				st.Done += p.Files
				continue
			}
			st.Done += ps.Done
			if st.State == "ready" {
				st.State, st.Error = ps.State, ps.Error
			}
		}
		return st
	}
	busy := runner.busy()
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.builds[s.ID]
	switch {
	case !ok:
		st.State = "none"
	case b.running:
		st.State, st.Done = "building", b.done.Load()
	case b.err != "":
		st.State, st.Error = "failed", b.err
	case b.background && busy:
		st.State = "waiting"
	default:
		st.State = "queued"
	}
	return st
}

// worker builds indexes one at a time. One is plenty: the work is a single
// restic listing each, and two at once would only share the same link.
func (m *filesMgr) worker() {
	for {
		b := m.next()
		m.run(b)
	}
}

func (m *filesMgr) next() *indexBuild {
	for {
		busy := runner.busy()
		m.mu.Lock()
		pick := -1
		for i, b := range m.queue {
			if !b.background {
				pick = i
				break
			}
		}
		if pick < 0 && len(m.queue) > 0 && !busy {
			pick = 0
		}
		if pick >= 0 {
			b := m.queue[pick]
			m.queue = append(m.queue[:pick], m.queue[pick+1:]...)
			b.running = true
			m.mu.Unlock()
			return b
		}
		m.mu.Unlock()
		select {
		case <-m.wake:
		case <-time.After(30 * time.Second):
		}
	}
}

func (m *filesMgr) run(b *indexBuild) {
	m.emitBuild(b)
	start := time.Now()
	x, err := m.build(b)

	m.mu.Lock()
	b.running = false
	if err != nil {
		b.err, b.failedAt = restic.Explain(err.Error()), time.Now()
	} else {
		delete(m.builds, b.snapshotID)
		// Kept in memory only if someone is likely to look at it soon: it was
		// asked for, or the screen has been used recently.
		if !b.background || recentlyUsed() {
			m.mem[b.snapshotID] = &memIndex{x: x, used: time.Now()}
		}
	}
	m.mu.Unlock()

	if err != nil {
		log.Printf("files: index of %s (%s) failed after %s: %v", b.key, short(b.snapshotID), time.Since(start).Round(time.Second), err)
	} else {
		log.Printf("files: indexed %s (%s): %d entries in %s", b.key, short(b.snapshotID), x.Len(), time.Since(start).Round(time.Second))
	}
	m.emitBuild(b)
}

func (m *filesMgr) build(b *indexBuild) (*catalog.Index, error) {
	if x := m.reuseIdentical(b); x != nil {
		return x, nil
	}
	cfg, err := m.app.cfg()
	if err != nil {
		return nil, err
	}
	repo, err := openBrowseRepo(cfg, b.repo)
	if err != nil {
		return nil, err
	}
	// Generous: a source of some hundred thousand files takes a few minutes. A
	// listing still going after half an hour is stuck, not slow.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()

	bl := catalog.NewBuilder(b.snapshotID, b.roots)
	last := time.Now()
	err = repo.WalkSnapshot(ctx, b.snapshotID, func(e restic.Entry) {
		bl.Add(e)
		if e.Type == "file" {
			b.done.Add(1)
			if time.Since(last) > 400*time.Millisecond {
				last = time.Now()
				m.emitBuild(b)
			}
		}
	})
	if err != nil {
		return nil, err
	}
	x := bl.Finish()
	if bl.Orphans > 0 {
		log.Printf("files: %s: %d entries arrived before their folder and are missing from the index", short(b.snapshotID), bl.Orphans)
	}
	if dir, err := catalog.CacheDir(); err == nil {
		if err := catalog.Save(dir, x); err != nil {
			log.Printf("files: %v", err)
		}
	}
	return x, nil
}

func (m *filesMgr) emitBuild(b *indexBuild) {
	st := IndexState{
		Key: b.key, SnapshotID: b.snapshotID, When: humanTime(b.when),
		Done: b.done.Load(), Total: b.total,
	}
	m.mu.Lock()
	switch {
	case b.running:
		st.State = "building"
	case b.err != "":
		st.State, st.Error = "failed", b.err
	default:
		st.State = "ready"
	}
	m.mu.Unlock()
	emitFiles("files-index", st)

	// Someone looking at a merged view is waiting on this part too.
	if g := m.group(b.key); g != nil && len(g.Snaps) > 0 && g.Snaps[0].merged() {
		emitFiles("files-index", m.state(g.Key, g.Snaps[0]))
	}
}

// lastUsed is when the screen last asked for anything.
var lastUsed atomic.Int64

func touchFiles() { lastUsed.Store(time.Now().UnixNano()) }

func recentlyUsed() bool {
	return time.Since(time.Unix(0, lastUsed.Load())) < memIdle
}

// janitor lets go of indexes nobody is looking at.
func (m *filesMgr) janitor() {
	for range time.Tick(time.Minute) {
		freed := false
		m.mu.Lock()
		for id, mi := range m.mem {
			if time.Since(mi.used) > memIdle {
				delete(m.mem, id)
				freed = true
			}
		}
		m.mu.Unlock()
		if freed {
			// Hand the memory back rather than keeping it reserved for an
			// index that may not be read again today.
			debug.FreeOSMemory()
		}
	}
}

func emitFiles(name string, data any) {
	if app := application.Get(); app != nil {
		app.Event.Emit(name, data)
	}
}

func short(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

// ------------------------------------------------------------ saved list

const groupsFile = "groups.json"

// The list of saved things is kept between runs, so the screen opens on what
// was there last time — straight away, and without a network — and corrects
// itself once the storage box has been asked. asked is when that was, as
// filesMgr has it: each is on the list as something without any backups.
func loadGroups() (out []*filesGroup, asked map[string]time.Time, err error) {
	dir, err := catalog.CacheDir()
	if err != nil {
		return nil, nil, err
	}
	b, err := os.ReadFile(filepath.Join(dir, groupsFile))
	if err != nil {
		return nil, nil, err
	}
	var gs []*filesGroup
	if err := json.Unmarshal(b, &gs); err != nil {
		return nil, nil, err
	}
	asked = map[string]time.Time{}
	for _, g := range gs {
		switch {
		case g == nil:
		case len(g.Snaps) > 0:
			out = append(out, g)
		default:
			asked[cmp.Or(g.Key, g.Repo)] = g.Read
		}
	}
	return out, asked, nil
}

func saveGroups(gs []*filesGroup, asked map[string]time.Time) {
	gs = slices.Clone(gs)
	for _, of := range slices.Sorted(maps.Keys(asked)) {
		g := &filesGroup{Repo: of, Read: asked[of]}
		if repoName, _, alone := strings.Cut(of, "/"); alone {
			g.Key, g.Repo = of, repoName
		}
		gs = append(gs, g)
	}
	dir, err := catalog.CacheDir()
	if err != nil {
		return
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return
	}
	b, err := json.Marshal(gs)
	if err != nil {
		return
	}
	final := filepath.Join(dir, groupsFile)
	tmp := final + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return
	}
	_ = os.Rename(tmp, final)
}

// browseConnections is what the screen's own reads use. They are bound by
// latency — one listing, one file — so more connections buy nothing, and they
// may run while a backup holds six: the Storage Box refuses more than ten at
// once, and documents checksum errors above that.
const browseConnections = 2

func openBrowseRepo(cfg *config.Config, name string) (*restic.Repo, error) {
	r, err := openRepo(cfg, name)
	if err == nil {
		r.Connections = browseConnections
	}
	return r, err
}

// snapshotLabel names what a snapshot is a backup of, the way the Files screen
// names it: the source or the folder, and the PC when it is another one.
func snapshotLabel(cfg *config.Config, repoName string, s restic.Snapshot) string {
	kind, id, _ := classifySnapshot(s.Tags)
	src, pc, ok := config.Source{}, madeBy(cfg, repoName, s), false
	if pc == "" {
		src, ok = cfg.Source(id)
	}
	switch kind {
	case "source":
		if ok {
			return src.Name
		}
		return onPC(firstBase(s.Paths, id), pc)
	case "aged":
		if ok {
			return src.Name + " (archived recordings)"
		}
		return onPC(firstBase([]string{commonDir(s.Paths)}, id), pc) + " (archived recordings)"
	case "rest":
		if ok {
			return src.Name + " (archived later)"
		}
		return onPC(firstBase(s.Paths, id), pc) + " (archived later)"
	}
	return onPC(firstBase(s.Paths, "Backup"), pc)
}

// reuseIdentical returns an index for b made from one already built for a
// snapshot with the same content, if there is one. Most nightly backups
// change nothing: restic still writes a new snapshot, with the same root tree,
// and indexing it again walked the whole thing — two minutes for the largest
// source — to arrive at what was already on disk.
func (m *filesMgr) reuseIdentical(b *indexBuild) *catalog.Index {
	g := m.group(b.key)
	if b.tree == "" || g == nil {
		return nil
	}
	for _, s := range g.Snaps {
		if s.ID == b.snapshotID || s.Tree != b.tree || !samePaths(s.Paths, b.roots) || !m.has(s.ID) {
			continue
		}
		old := m.index(s.ID)
		if old == nil {
			continue
		}
		x := old.As(b.snapshotID)
		if dir, err := catalog.CacheDir(); err == nil {
			if err := catalog.Save(dir, x); err != nil {
				log.Printf("files: %v", err)
			}
		}
		log.Printf("files: %s (%s) has the same content as %s; index reused", b.key, short(b.snapshotID), short(s.ID))
		return x
	}
	return nil
}

func samePaths(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	x, y := append([]string(nil), a...), append([]string(nil), b...)
	sort.Strings(x)
	sort.Strings(y)
	for i := range x {
		if x[i] != y[i] {
			return false
		}
	}
	return true
}
