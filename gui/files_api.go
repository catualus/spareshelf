package main

import (
	"cmp"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/catualus/spareshelf/internal/catalog"
	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/history"
	"github.com/catualus/spareshelf/internal/restic"
	"github.com/catualus/spareshelf/internal/restore"
	"github.com/catualus/spareshelf/internal/storage"
)

// What the Files screen calls. Paths inside a saved thing are "rel": relative
// to it, "/"-separated, "" for its top. The screen never sees snapshot paths.

// ------------------------------------------------------------------ roots

// FilesRoot is one saved thing, as the top level of the screen shows it.
type FilesRoot struct {
	Key      string     `json:"key"`
	Name     string     `json:"name"`
	Kind     string     `json:"kind"`
	Repo     string     `json:"repo"`
	PC       string     `json:"pc,omitempty"` // whose backups these are, when not this PC's
	Paths    []string   `json:"paths"`
	When     string     `json:"when"`
	WhenUnix int64      `json:"whenUnix"`
	Ago      string     `json:"ago"`
	Files    int64      `json:"files"`
	Bytes    int64      `json:"bytes"`
	Versions int        `json:"versions"`
	Archived bool       `json:"archived"`
	Gone     bool       `json:"gone"`
	Index    IndexState `json:"index"`
}

// FilesRootsView is the top level. Loaded distinguishes "nothing is stored"
// from "not asked yet"; Saved marks a list carried over from the last run that
// the storage box has not confirmed yet.
type FilesRootsView struct {
	Roots   []FilesRoot `json:"roots"`
	Loaded  bool        `json:"loaded"`
	Loading bool        `json:"loading"`
	Saved   bool        `json:"saved"`
	// Lost is the storage that whoever lent it took back, with all that was in it.
	Lost []LostStorage `json:"lost"`
	// Unplugged is the storage on drives that are not here to be asked. What it had the
	// last time is on the list. A drive that lies in a drawer is no error.
	Unplugged []string `json:"unplugged"`
	Error     string   `json:"error,omitempty"`
}

func (a *App) FilesRoots() FilesRootsView {
	touchFiles()
	files.ensureListed(10 * time.Minute)

	files.mu.Lock()
	gs, failed := append([]*filesGroup(nil), files.groups...), files.failed
	v := FilesRootsView{Loading: files.listing, Saved: files.fromDisk, Unplugged: []string{}, Error: files.listErr}
	v.Loaded = len(gs) > 0 || !files.listedAt.IsZero() || files.listErr != "" || len(failed) > 0
	files.mu.Unlock()
	if cfg, err := a.cfg(); err == nil {
		v.Lost = lost(cfg)
		absent, wrong := storage.Absent(cfg), []string{}
		for _, name := range slices.Sorted(maps.Keys(failed)) {
			if absent[name] != "" {
				v.Unplugged = append(v.Unplugged, name)
			} else {
				wrong = append(wrong, name+": "+failed[name])
			}
		}
		v.Error = cmp.Or(v.Error, strings.Join(wrong, "; "))
	}

	for _, g := range gs {
		s := g.latest()
		r := FilesRoot{
			Key: g.Key, Name: g.title(), Kind: g.Kind, Repo: g.Repo, PC: g.PC,
			When: humanTime(s.Time), WhenUnix: s.Time.Unix(), Ago: humanSince(s.Time),
			Files: s.Files, Bytes: s.Bytes, Versions: len(g.Snaps) - btoi(s.merged()),
			Archived: g.Archived, Gone: g.Gone, Index: files.state(g.Key, s),
		}
		for _, p := range s.Paths {
			r.Paths = append(r.Paths, restic.LocalPath(restic.SnapshotPath(p)))
		}
		v.Roots = append(v.Roots, r)
	}
	return v
}

// FilesRefresh asks the storage box again, for the refresh button.
func (a *App) FilesRefresh() {
	go files.relist()
}

// StoredIn is one storage that has backups of a folder.
type StoredIn struct {
	Key    string `json:"key"` // of the saved thing in it that is the folder
	Repo   string `json:"repo"`
	LentBy string `json:"lentBy,omitempty"`
	When   string `json:"when"` // the newest of them
	Ago    string `json:"ago"`
	// Absent is the drive it is on, "the drive BACKUP", while that is not plugged in, and
	// Unread that it gave no answer when it was last asked what it has. Damaged is that some
	// of what is there is, so that some files may not come back.
	Absent  string `json:"absent,omitempty"`
	Unread  bool   `json:"unread,omitempty"`
	Damaged bool   `json:"damaged,omitempty"`
	// Former is storage that the folder does not go to any more.
	Former bool `json:"former,omitempty"`

	at time.Time
}

// Stored is where a folder has backups.
type Stored struct {
	In []StoredIn `json:"in"`
	// Error is why none was found, unless it is that there is none.
	Error string `json:"error,omitempty"`
}

// FilesStored finds a folder of this PC in every storage that has backups of it, for
// another screen to show one, or to bring something back from it.
//
// The list of what is stored is read again some seconds after a run. Until then a folder
// that had just been backed up for the first time had nothing stored, or so it said. So
// storage that a newer backup went to is asked for it first.
func (a *App) FilesStored(sourceID string) Stored {
	files.waitListed(90 * time.Second)
	cfg, err := a.cfg()
	if err != nil {
		return Stored{In: []StoredIn{}, Error: text(err)}
	}
	src, _ := cfg.Source(sourceID)
	src.ID = sourceID // one that was taken out of the settings has its backups still
	late := behind(src)
	said := askFor(cfg, src, late)
	v := Stored{In: storedIn(cfg, src)}
	for _, name := range late {
		if why := said[name].why; why != "" && len(v.In) == 0 {
			v.Error = fmt.Sprintf("It was backed up to “%s”, which cannot be opened right now: %s.", name, why)
			break
		}
	}
	return v
}

// storedIn is every storage that has backups of a resolved source, by the list.
//
// The one to go by comes first: of those that are there the one with the newest backup,
// and where several were backed up at about the same time, sound storage and then the
// nearest. A drive in this PC has a folder back in minutes that takes the internet all night.
func storedIn(cfg *config.Config, src config.Source) []StoredIn {
	out := []StoredIn{}
	absent, unread, hurt := storage.Absent(cfg), files.unread(), unsound(cfg)
	for _, g := range files.snapshotGroups() {
		r, ok := cfg.Repo(g.Repo)
		if !ok || g.Kind != "source" || g.PC != "" || groupID(g) != src.ID {
			continue
		}
		s := g.latest()
		out = append(out, StoredIn{Key: g.Key, Repo: g.Repo, LentBy: r.LentBy, When: humanTime(s.Time), Ago: humanSince(s.Time),
			Absent: absent[g.Repo], Unread: unread[g.Repo], Damaged: hurt[g.Repo], Former: !src.GoesTo(g.Repo), at: s.Time})
	}

	var newest time.Time
	there := func(in StoredIn) bool { return in.Absent == "" && !in.Unread }
	for _, in := range out {
		if there(in) && in.at.After(newest) {
			newest = in.at
		}
	}
	worse := func(in StoredIn) int {
		switch {
		case !there(in):
			return 2
		case in.Damaged || newest.Sub(in.at) > time.Hour:
			return 1
		}
		return 0
	}
	far := farAway(cfg)
	slices.SortStableFunc(out, func(a, b StoredIn) int {
		if w := cmp.Compare(worse(a), worse(b)); w != 0 || worse(a) > 0 {
			return cmp.Or(w, b.at.Compare(a.at))
		}
		return cmp.Or(far(a.Repo)-far(b.Repo), btoi(a.Former)-btoi(b.Former))
	})
	return out
}

// behind is the storage that a resolved source was backed up to, by the run history, after
// that storage was last read.
func behind(src config.Source) []string {
	hist, err := history.Default()
	if err != nil {
		return nil
	}
	runs, err := hist.Recent(0)
	if err != nil {
		return nil
	}
	return slices.DeleteFunc(src.Storages(), func(name string) bool {
		i := slices.IndexFunc(runs, func(r history.Run) bool {
			return r.SourceID == src.ID && r.Repo == name && r.SnapshotID != "" &&
				(r.Action == history.ActionBackup || r.Action == history.ActionOffload)
		})
		if i < 0 {
			return true
		}
		if g := files.folder(name, src.ID); g != nil {
			_, there := g.snap(runs[i].SnapshotID)
			if there = there || g.Read.After(runs[i].Started.Add(runs[i].Duration)); there || len(g.Snaps) > 0 {
				return there
			}
		}
		deleted, _ := hist.DeletedSince(runs[i])
		return deleted
	})
}

// answer is what storage said when it was asked for a folder: what it has of it, or why
// nothing is to be had from there now.
type answer struct {
	has *filesGroup
	why string
}

// noWord is why of storage that is there, as far as anyone can tell, and did not answer.
const noWord = "it gives no answer"

// askFor asks these storages, all at once, what they have of a folder of this PC, and puts
// that on the list.
func askFor(cfg *config.Config, src config.Source, names []string) map[string]answer {
	said := make([]answer, len(names))
	var wg sync.WaitGroup
	for i, name := range names {
		wg.Go(func() {
			if said[i].why = notAtHand(cfg, name); said[i].why != "" {
				return
			}
			has, err := listing(cfg, name, []config.Source{src}, func() ([]restic.Snapshot, error) {
				return ofItIn(context.Background(), cfg, name, &filesGroup{Key: sourceKey(name, src.ID), Kind: "source"})
			})
			if err != nil {
				log.Printf("files: %s does not say what it has of %s: %v", name, src.Name, err)
				said[i].why = noWord
				return
			}
			said[i].has = has.folder(name, src.ID)
			files.learn(said[i].has)
		})
	}
	wg.Wait()
	files.tellArchives()
	out := map[string]answer{}
	for i, name := range names {
		out[name] = said[i]
	}
	return out
}

// unread is the storage that could not be asked what it has, the last time.
func (m *filesMgr) unread() map[string]bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[string]bool{}
	for name := range m.failed {
		out[name] = true
	}
	return out
}

// Located is the saved thing that a backup belongs to. With no key the storage does not
// have that backup, or Error is why it could not be asked.
type Located struct {
	Key   string `json:"key"`
	Error string `json:"error,omitempty"`
}

// FilesLocate finds the saved thing a snapshot belongs to, for the Snapshots
// screen's Browse.
func (a *App) FilesLocate(repoName, snapshotID string) Located {
	find := func() string {
		for _, g := range files.snapshotGroups() {
			if g.Repo != repoName {
				continue
			}
			if _, ok := g.snap(snapshotID); ok {
				return g.Key
			}
		}
		return ""
	}
	if k := find(); k != "" {
		return Located{Key: k}
	}
	// A backup newer than the list: ask again, once. relist returns at once
	// when a listing is already running, and looking straight after that told
	// people a backup that was there was "no longer in storage". So a listing
	// in progress is waited for first, and only if that one does not have it
	// is the box asked again.
	if files.waitListing(3 * time.Minute) {
		if k := find(); k != "" {
			return Located{Key: k}
		}
	}
	files.relist()
	files.waitListing(3 * time.Minute) // which another can have begun a moment before
	if k := find(); k != "" {
		return Located{Key: k}
	}
	files.mu.Lock()
	defer files.mu.Unlock()
	return Located{Error: cmp.Or(files.failed[repoName], files.listErr)}
}

// waitListed blocks until this run has listed the storage box at least once,
// or the timeout passes.
func (m *filesMgr) waitListed(timeout time.Duration) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		m.mu.Lock()
		done, busy := !m.listedAt.IsZero(), m.listing
		m.mu.Unlock()
		if done {
			return
		}
		if !busy {
			m.relist()
			return
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// waitListing waits, up to timeout, for a listing already running to finish.
// It reports whether there was one to wait for.
func (m *filesMgr) waitListing(timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	waited := false
	for {
		m.mu.Lock()
		busy := m.listing || m.again // it goes round once more
		m.mu.Unlock()
		if !busy || time.Now().After(deadline) {
			return waited
		}
		waited = true
		time.Sleep(250 * time.Millisecond)
	}
}

// waitRead waits until something is known of what is in these storages, as long as what is
// stored is being read, and up to timeout. Storage that has just been added is read at once
// after that, and what is asked about it next is asked seconds later.
func (m *filesMgr) waitRead(names []string, timeout time.Duration) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		m.mu.Lock()
		busy := m.listing || m.again // it goes round once more
		m.mu.Unlock()
		if !busy || !slices.ContainsFunc(names, func(name string) bool { return !m.knows(name) }) {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// catchUp has what is stored read at once where that is due after a job, and waits for it, or
// for a reading that is going on already, up to timeout.
func (m *filesMgr) catchUp(timeout time.Duration) {
	asked := time.Now()
	m.mu.Lock()
	due := m.relistT != nil && m.relistT.Stop()
	m.mu.Unlock()
	if due {
		go m.relist()
	}
	for time.Since(asked) < timeout {
		m.mu.Lock()
		busy := m.listing || m.again || due && m.triedAt.Before(asked)
		m.mu.Unlock()
		if !busy {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func (m *filesMgr) loaded() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.groups) > 0 || !m.listedAt.IsZero()
}

// BackupPoint is one backup of a saved thing, for choosing which to look at.
type BackupPoint struct {
	ID       string `json:"id"`
	When     string `json:"when"`
	WhenUnix int64  `json:"whenUnix"`
	Ago      string `json:"ago"`
	Files    int64  `json:"files"`
	Bytes    int64  `json:"bytes"`
	Indexed  bool   `json:"indexed"`
	Latest   bool   `json:"latest"`
	// Label names a backup that is not one, such as everything an aged
	// group's archives hold, read together.
	Label string `json:"label,omitempty"`
}

func (a *App) FilesBackups(key string) []BackupPoint {
	touchFiles()
	g := files.group(key)
	if g == nil {
		return nil
	}
	out := make([]BackupPoint, 0, len(g.Snaps))
	for i, s := range g.Snaps {
		p := BackupPoint{
			ID: s.ID, When: humanTime(s.Time), WhenUnix: s.Time.Unix(), Ago: humanSince(s.Time),
			Files: s.Files, Bytes: s.Bytes, Indexed: files.has(s.ID), Latest: i == 0,
		}
		if s.merged() {
			p.Label = fmt.Sprintf("All %d archives together", len(s.Parts))
		}
		out = append(out, p)
	}
	return out
}

// ---------------------------------------------------------------- listing

// FileRow is one entry in a folder.
type FileRow struct {
	Name string `json:"name"`
	Kind string `json:"kind"` // dir | file | link
	// Size is a file's size, or for a folder everything beneath it. Files is
	// how many files a folder holds, all the way down. Both are -1 when not
	// known, which is the case while a backup is still being indexed.
	Size    int64 `json:"size"`
	Files   int64 `json:"files"`
	MTime   int64 `json:"mtime"` // Unix seconds, 0 when unknown
	HasDirs bool  `json:"hasDirs"`
}

type FilesCrumb struct {
	Label string `json:"label"`
	Rel   string `json:"rel"`
}

// FilesListing is one folder of one backup.
type FilesListing struct {
	Key        string       `json:"key"`
	Group      string       `json:"group"`
	Kind       string       `json:"kind"`
	SnapshotID string       `json:"snapshotId"`
	When       string       `json:"when"`
	Latest     bool         `json:"latest"`
	Rel        string       `json:"rel"`
	Local      string       `json:"local"`
	Crumbs     []FilesCrumb `json:"crumbs"`
	Rows       []FileRow    `json:"rows"`
	// Mode says where the listing came from: index (complete, with folder
	// sizes), live (straight from the repository while the index is built),
	// missing (not in this backup; Fallback is the nearest folder that is),
	// wait (the list of saved things has not arrived yet), gone (no longer
	// stored) or error.
	Mode     string `json:"mode"`
	Fallback string `json:"fallback,omitempty"`
	// Select is set when rel named a file: the folder holding it is listed
	// and this is the file's name, to be selected.
	Select string `json:"select,omitempty"`
	// Build is the index being prepared for the backup that was asked for,
	// when the listing had to come from somewhere else in the meantime.
	Build *IndexState `json:"build,omitempty"`
	Error string      `json:"error,omitempty"`
}

func (a *App) FilesList(key, snapshotID, rel string) FilesListing {
	touchFiles()
	rel = cleanRel(rel)
	v := FilesListing{Key: key, Rel: rel}
	g := files.group(key)
	if g == nil {
		v.Mode = "gone"
		if !files.loaded() {
			v.Mode = "wait"
		}
		return v
	}
	v.Group, v.Kind = g.title(), g.Kind

	want, explicit := g.latest(), snapshotID != ""
	if explicit {
		s, ok := g.snap(snapshotID)
		if !ok {
			v.Mode, v.Error = "error", "That backup is no longer in storage."
			return v
		}
		want = s
	}

	show := want
	x := files.index(want.ID)
	if x == nil {
		files.request(g, want, false)
		st := files.state(g.Key, want)
		v.Build = &st
		// An older backup's index is a true picture of that backup, and a far
		// better thing to show while the newest is prepared than one folder
		// at a time — unless what was asked for is not in it.
		if !explicit {
			for _, s := range g.Snaps[1:] {
				if !files.has(s.ID) {
					continue
				}
				if old := files.index(s.ID); old != nil {
					if _, ok := old.Lookup(rel); ok {
						x, show = old, s
					}
					break
				}
			}
		}
	}
	v.SnapshotID, v.When, v.Latest = show.ID, humanTime(show.Time), show.ID == g.latest().ID

	if x != nil {
		listFromIndex(x, rel, &v)
	} else {
		a.listLive(g, show, rel, &v)
	}
	v.Crumbs = crumbsFor(v.Group, v.Rel)
	return v
}

func listFromIndex(x *catalog.Index, rel string, v *FilesListing) {
	i, ok := x.Lookup(rel)
	if !ok {
		v.Mode = "missing"
		p := rel
		for p != "" {
			p = parentRel(p)
			if _, ok := x.Lookup(p); ok {
				break
			}
		}
		v.Fallback = p
		return
	}
	if x.Kind[i] != catalog.Dir {
		v.Select = x.Name[i]
		v.Rel = parentRel(rel)
		i = x.Parent[i]
	}
	v.Mode = "index"
	kids := x.Children(i)
	v.Rows = make([]FileRow, 0, len(kids))
	for _, c := range kids {
		r := FileRow{Name: x.Name[c], MTime: x.MTime[c], Size: x.SubBytes(c)}
		switch x.Kind[c] {
		case catalog.Dir:
			r.Kind, r.Files, r.HasDirs = "dir", x.SubFiles(c), x.HasChildFolders(c)
		case catalog.Symlink:
			r.Kind = "link"
		default:
			r.Kind = "file"
		}
		v.Rows = append(v.Rows, r)
	}
	if sp := x.SnapshotPath(i); sp != "" {
		v.Local = restic.LocalPath(sp)
	}
}

// listLive lists one folder straight from the repository: slower, and without
// folder sizes, but available before the index is.
func (a *App) listLive(g *filesGroup, s groupSnap, rel string, v *FilesListing) {
	l := catalog.NewLayout(s.Paths)
	v.Mode = "live"
	if rel == "" && !l.Flat {
		for _, n := range l.Names {
			v.Rows = append(v.Rows, FileRow{Name: n, Kind: "dir", Size: -1, Files: -1, HasDirs: true})
		}
		return
	}
	sp, ok := l.SnapshotPath(rel)
	if !ok {
		v.Mode = "missing"
		return
	}
	entries, err := a.browseLive(g.Repo, s.ID, sp)
	if err != nil {
		v.Mode, v.Error = "error", restic.Explain(err.Error())
		return
	}
	if len(entries) == 0 && rel != "" {
		// Nothing beneath it: an empty folder, or a file. Its parent says
		// which.
		parent := parentRel(rel)
		var up []restic.Entry
		if pp, ok := l.SnapshotPath(parent); ok {
			up, _ = a.browseLive(g.Repo, s.ID, pp)
		}
		for _, e := range up {
			if e.Name == path.Base(rel) && !e.IsDir() {
				v.Select, v.Rel = e.Name, parent
				if parent == "" && !l.Flat {
					a.listLive(g, s, "", v)
					return
				}
				entries, sp = up, pp(l, parent)
				break
			}
		}
	}
	v.Local = restic.LocalPath(sp)
	for _, e := range entries {
		r := FileRow{Name: e.Name, Size: e.Size, Files: -1}
		if !e.MTime.IsZero() {
			r.MTime = e.MTime.Unix()
		}
		switch e.Type {
		case "dir":
			r.Kind, r.Size, r.HasDirs = "dir", -1, true
		case "symlink":
			r.Kind = "link"
		default:
			r.Kind = "file"
		}
		v.Rows = append(v.Rows, r)
	}
}

func pp(l catalog.Layout, rel string) string {
	p, _ := l.SnapshotPath(rel)
	return p
}

// Listing one folder of a backup costs a round trip to the storage box, and
// browsing goes back up as often as down. A snapshot never changes, so a
// folder listed once stays true until the snapshot is deleted.
var browseCache = struct {
	sync.Mutex
	m map[string][]restic.Entry
}{m: map[string][]restic.Entry{}}

// invalidateBrowse drops listed folders after a delete or prune — the only
// things that can make a snapshot stop existing.
func invalidateBrowse() {
	browseCache.Lock()
	browseCache.m = map[string][]restic.Entry{}
	browseCache.Unlock()
}

func (a *App) browseLive(repoName, snapshotID, sp string) ([]restic.Entry, error) {
	key := repoName + "\x00" + snapshotID + "\x00" + sp
	browseCache.Lock()
	e, hit := browseCache.m[key]
	browseCache.Unlock()
	if hit {
		return e, nil
	}
	cfg, err := a.cfg()
	if err != nil {
		return nil, err
	}
	repo, err := openBrowseRepo(cfg, repoName)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	e, err = repo.Browse(ctx, snapshotID, sp)
	if err != nil {
		return nil, err
	}
	browseCache.Lock()
	browseCache.m[key] = e
	browseCache.Unlock()
	return e, nil
}

// FolderNode is a folder in the tree beside the listing.
type FolderNode struct {
	Name    string `json:"name"`
	HasDirs bool   `json:"hasDirs"`
}

type FolderList struct {
	Folders []FolderNode `json:"folders"`
	Error   string       `json:"error,omitempty"`
}

// FilesFolders lists only the folders in a folder, for the tree. A folder of
// fifty thousand files has no business crossing into the page to draw three
// branches.
func (a *App) FilesFolders(key, snapshotID, rel string) FolderList {
	v := a.FilesList(key, snapshotID, rel)
	out := FolderList{Error: v.Error}
	if v.Select != "" {
		return out // rel is a file
	}
	for _, r := range v.Rows {
		if r.Kind == "dir" {
			out.Folders = append(out.Folders, FolderNode{Name: r.Name, HasDirs: r.HasDirs})
		}
	}
	return out
}

func cleanRel(rel string) string {
	rel = strings.ReplaceAll(rel, `\`, "/")
	var parts []string
	for _, p := range strings.Split(rel, "/") {
		if p != "" && p != "." && p != ".." {
			parts = append(parts, p)
		}
	}
	return strings.Join(parts, "/")
}

func parentRel(rel string) string {
	if i := strings.LastIndex(rel, "/"); i >= 0 {
		return rel[:i]
	}
	return ""
}

func crumbsFor(name, rel string) []FilesCrumb {
	out := []FilesCrumb{{Label: name, Rel: ""}}
	if rel == "" {
		return out
	}
	cur := ""
	for _, seg := range strings.Split(rel, "/") {
		if cur == "" {
			cur = seg
		} else {
			cur += "/" + seg
		}
		out = append(out, FilesCrumb{Label: seg, Rel: cur})
	}
	return out
}

// ----------------------------------------------------------------- search

type SearchHit struct {
	Key        string `json:"key"`
	Group      string `json:"group"`
	SnapshotID string `json:"snapshotId"`
	Rel        string `json:"rel"`
	Name       string `json:"name"`
	Kind       string `json:"kind"`
	Size       int64  `json:"size"`
	Files      int64  `json:"files"`
	MTime      int64  `json:"mtime"`
}

type FilesSearchView struct {
	Query string      `json:"query"`
	Hits  []SearchHit `json:"hits"`
	Total int         `json:"total"`
	// Pending names saved things not searched because they are not indexed
	// yet. Said, rather than quietly searching less than everything.
	Pending []string `json:"pending,omitempty"`
	Took    string   `json:"took"`
}

// searchShown caps what crosses into the page. The total is still counted, so
// the screen can say how many more there are and suggest narrowing it.
const searchShown = 500

// FilesSearch finds names containing query, in one saved thing (key) or in
// all of them.
func (a *App) FilesSearch(query, key, snapshotID string) FilesSearchView {
	touchFiles()
	start := time.Now()
	q := strings.TrimSpace(query)
	v := FilesSearchView{Query: q}
	if q == "" {
		return v
	}
	var gs []*filesGroup
	if key != "" {
		if g := files.group(key); g != nil {
			gs = []*filesGroup{g}
		}
	} else {
		gs = files.snapshotGroups()
	}

	type cand struct {
		hit  SearchHit
		rank int
	}
	var cands []cand
	for _, g := range gs {
		sid := ""
		if key != "" {
			sid = snapshotID
		}
		x, s := files.bestIndex(g, sid)
		if x == nil {
			v.Pending = append(v.Pending, g.title())
			continue
		}
		// More than are shown, so the best matches can be ranked to the top
		// rather than whichever came first in the tree.
		hits, total := x.Search(q, 20*searchShown)
		v.Total += total
		for _, i := range hits {
			h := SearchHit{
				Key: g.Key, Group: g.title(), SnapshotID: s.ID,
				Rel: x.RelPath(i), Name: x.Name[i], Size: x.SubBytes(i), MTime: x.MTime[i],
			}
			switch x.Kind[i] {
			case catalog.Dir:
				h.Kind, h.Files = "dir", x.SubFiles(i)
			case catalog.Symlink:
				h.Kind = "link"
			default:
				h.Kind = "file"
			}
			cands = append(cands, cand{h, rankName(h.Name, q)})
		}
	}
	sort.SliceStable(cands, func(i, j int) bool { return cands[i].rank < cands[j].rank })
	for i := 0; i < len(cands) && i < searchShown; i++ {
		v.Hits = append(v.Hits, cands[i].hit)
	}
	v.Took = time.Since(start).Round(time.Millisecond).String()
	return v
}

// rankName puts an exact name first, then names starting with the query, then
// ones where it starts a word, then the rest.
func rankName(name, q string) int {
	n, l := strings.ToLower(name), strings.ToLower(q)
	switch {
	case n == l || strings.TrimSuffix(n, path.Ext(n)) == l:
		return 0
	case strings.HasPrefix(n, l):
		return 1
	}
	i := strings.Index(n, l)
	if i > 0 && strings.ContainsRune(" _-.([", rune(n[i-1])) {
		return 2
	}
	return 3
}

// bestIndex is the index to search for a saved thing: the backup asked for,
// else the newest one indexed. The newest backup is requested if it is not
// indexed, so the next search covers it.
func (m *filesMgr) bestIndex(g *filesGroup, snapshotID string) (*catalog.Index, groupSnap) {
	if snapshotID != "" {
		if s, ok := g.snap(snapshotID); ok {
			if x := m.index(s.ID); x != nil {
				return x, s
			}
			m.request(g, s, false)
			return nil, s
		}
	}
	for i, s := range g.Snaps {
		if !m.has(s.ID) {
			if i == 0 {
				m.request(g, s, false)
			}
			continue
		}
		if x := m.index(s.ID); x != nil {
			return x, s
		}
	}
	return nil, g.latest()
}

// --------------------------------------------------------------- versions

// FileVersion is one distinct version of a file across backups. Backups that
// hold the same version are counted together rather than listed one by one:
// sixteen identical rows would bury the one that differs.
type FileVersion struct {
	SnapshotID string `json:"snapshotId"` // newest backup holding this version
	When       string `json:"when"`
	WhenUnix   int64  `json:"whenUnix"`
	FirstWhen  string `json:"firstWhen"` // oldest backup holding it
	Backups    int    `json:"backups"`
	Size       int64  `json:"size"`
	MTime      int64  `json:"mtime"`
	OnDisk     bool   `json:"onDisk"`  // what is on disk now is this version
	Viewing    bool   `json:"viewing"` // the backup being browsed holds this version
}

type FileVersionsView struct {
	Name     string        `json:"name"`
	Local    string        `json:"local"`
	OnDisk   string        `json:"onDisk"` // missing | matches | differs
	Versions []FileVersion `json:"versions"`
	Error    string        `json:"error,omitempty"`
}

// ctx is the call's own: Wails cancels it when the page cancels the promise,
// which the page does when the dialog waiting on it closes. Before, a closed
// dialog left restic running out its timeout on the connection budget.
func (a *App) FileVersions(ctx context.Context, key, snapshotID, rel string) FileVersionsView {
	touchFiles()
	v := FileVersionsView{Name: path.Base(cleanRel(rel))}
	g, s, sp, err := a.resolvePath(key, snapshotID, rel)
	if err != nil {
		v.Error = err.Error()
		return v
	}
	cfg, err := a.cfg()
	if err != nil {
		v.Error = err.Error()
		return v
	}
	repo, err := openBrowseRepo(cfg, g.Repo)
	if err != nil {
		v.Error = err.Error()
		return v
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	found, err := repo.FindVersions(ctx, sp, g.Tag)
	if err != nil {
		v.Error = restic.Explain(err.Error())
		return v
	}

	byID := map[string]groupSnap{}
	for _, gs := range g.Snaps {
		byID[gs.ID] = gs
	}
	type held struct {
		s     groupSnap
		size  int64
		mtime time.Time
	}
	var list []held
	for _, f := range found {
		if gs, ok := byID[f.SnapshotID]; ok {
			list = append(list, held{gs, f.Size, f.MTime})
		}
	}
	sort.SliceStable(list, func(i, j int) bool { return list[i].s.Time.After(list[j].s.Time) })

	v.Local = cfg.Here(restic.LocalPath(sp))
	disk, derr := os.Lstat(v.Local)
	v.OnDisk = "missing"
	if derr == nil && !disk.IsDir() {
		v.OnDisk = "differs"
	}
	for i := 0; i < len(list); {
		j := i
		for j+1 < len(list) && list[j+1].size == list[i].size && list[j+1].mtime.Unix() == list[i].mtime.Unix() {
			j++
		}
		fv := FileVersion{
			SnapshotID: list[i].s.ID, When: humanTime(list[i].s.Time), WhenUnix: list[i].s.Time.Unix(),
			FirstWhen: humanTime(list[j].s.Time), Backups: j - i + 1,
			Size: list[i].size, MTime: list[i].mtime.Unix(),
		}
		for k := i; k <= j; k++ {
			if list[k].s.ID == s.ID {
				fv.Viewing = true
			}
		}
		if derr == nil && !disk.IsDir() && sameFile(disk.Size(), disk.ModTime(), fv.Size, list[i].mtime) {
			fv.OnDisk, v.OnDisk = true, "matches"
		}
		v.Versions = append(v.Versions, fv)
		i = j + 1
	}
	return v
}

// sameFile is restic's own test for "unchanged": equal size and modification
// time, with two seconds of slack for FAT's resolution.
func sameFile(size int64, mtime time.Time, wantSize int64, wantMTime time.Time) bool {
	d := mtime.Sub(wantMTime)
	return size == wantSize && d < 2*time.Second && d > -2*time.Second
}

// resolvePath turns a path in the screen into the saved thing, the backup and
// the path inside that backup.
func (a *App) resolvePath(key, snapshotID, rel string) (*filesGroup, groupSnap, string, error) {
	g := files.group(key)
	if g == nil {
		return nil, groupSnap{}, "", errors.New("that is no longer in storage")
	}
	s := g.latest()
	if snapshotID != "" {
		var ok bool
		if s, ok = g.snap(snapshotID); !ok {
			return nil, groupSnap{}, "", errors.New("that backup is no longer in storage")
		}
	}
	rel = cleanRel(rel)
	if x := files.index(s.ID); x != nil {
		i, ok := x.Lookup(rel)
		if !ok {
			return nil, groupSnap{}, "", fmt.Errorf("%s is not in the backup from %s", path.Base(rel), humanTime(s.Time))
		}
		if s.merged() {
			// Everything after this reads one real snapshot: the one this
			// entry came from.
			if s, ok = g.snap(x.OriginOf(i)); !ok {
				return nil, groupSnap{}, "", errors.New("that archive is no longer in storage")
			}
		}
		if sp := pathThere(x, i); sp != "" {
			return g, s, sp, nil
		}
	} else if s.merged() {
		return nil, groupSnap{}, "", errors.New("the archives are still being read; try again in a moment")
	}
	sp, ok := catalog.NewLayout(s.Paths).SnapshotPath(rel)
	if !ok {
		return nil, groupSnap{}, "", errors.New("choose a file or folder inside it")
	}
	return g, s, sp, nil
}

// ---------------------------------------------------------------- preview

// FilePreviewView is what the preview shows: text, an image, or why neither.
type FilePreviewView struct {
	Name      string `json:"name"`
	Kind      string `json:"kind"` // text | image | none
	Text      string `json:"text,omitempty"`
	Data      string `json:"data,omitempty"` // a data: URL, for images
	Truncated bool   `json:"truncated"`
	Size      int64  `json:"size"`
	Reason    string `json:"reason,omitempty"`
	Error     string `json:"error,omitempty"`
}

// Enough of a text file to recognise it and read the part that matters —
// usually the start of a config or the head of a log — without pulling a
// hundred-megabyte log across the link to show its first screen.
const (
	previewTextMax  = 256 << 10
	previewImageMax = 12 << 20
)

var imageTypes = map[string]string{
	".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".gif": "image/gif",
	".webp": "image/webp", ".bmp": "image/bmp", ".ico": "image/x-icon", ".avif": "image/avif",
	// An SVG shown through an <img> cannot run its scripts, which is the
	// only reason it is safe to show one out of a backup at all.
	".svg": "image/svg+xml",
}

// Known not to be text, so not fetched only to find that out.
var binaryExts = map[string]bool{}

func init() {
	for _, e := range strings.Fields(`exe dll sys msi cab zip 7z rar gz tgz bz2 xz zst tar iso img bin dat
		pak vpk gma bsp mdl vtf vvd vtx phy ani wav mp3 flac ogg opus m4a aac wma mp4 mkv avi mov webm wmv m4v
		pdf doc docx xls xlsx ppt pptx odt ods psd ai blend fbx ttf otf woff woff2 db sqlite sqlite3 ldb
		lib a o obj pdb node class jar pyc pyd so dylib apk nupkg tif tiff heic raw cr2 nef dds tga exr`) {
		binaryExts["."+e] = true
	}
}

// ctx is the call's own: Wails cancels it when the page cancels the promise,
// which the page does when the dialog waiting on it closes. Before, a closed
// dialog left restic running out its timeout on the connection budget.
func (a *App) FilePreview(ctx context.Context, key, snapshotID, rel string) FilePreviewView {
	touchFiles()
	v := FilePreviewView{Name: path.Base(cleanRel(rel)), Size: -1}
	g, s, sp, err := a.resolvePath(key, snapshotID, rel)
	if err != nil {
		v.Kind, v.Error = "none", err.Error()
		return v
	}
	if x := files.index(s.ID); x != nil {
		if i, ok := x.Lookup(cleanRel(rel)); ok {
			if x.Kind[i] == catalog.Dir {
				v.Kind, v.Reason = "none", "That is a folder."
				return v
			}
			v.Size = x.Size[i]
		}
	}
	ext := strings.ToLower(path.Ext(v.Name))
	mime, isImage := imageTypes[ext]
	switch {
	case binaryExts[ext]:
		v.Kind, v.Reason = "none", fmt.Sprintf("There is no preview for %s files.", strings.ToUpper(strings.TrimPrefix(ext, ".")))
		return v
	case isImage && v.Size > previewImageMax:
		v.Kind, v.Reason = "none", fmt.Sprintf("This image is too large to preview (%s).", humanBytes(v.Size))
		return v
	}

	cfg, err := a.cfg()
	if err != nil {
		v.Kind, v.Error = "none", err.Error()
		return v
	}
	repo, err := openBrowseRepo(cfg, g.Repo)
	if err != nil {
		v.Kind, v.Error = "none", err.Error()
		return v
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()

	max := int64(previewTextMax)
	if isImage {
		max = previewImageMax
	}
	data, truncated, err := repo.ReadFile(ctx, s.ID, sp, max)
	if err != nil {
		v.Kind, v.Error = "none", restic.Explain(err.Error())
		return v
	}
	if isImage {
		if truncated {
			v.Kind, v.Reason = "none", "This image is too large to preview."
			return v
		}
		v.Kind, v.Data = "image", "data:"+mime+";base64,"+base64.StdEncoding.EncodeToString(data)
		return v
	}
	text, ok := decodeText(data, truncated)
	if !ok {
		v.Kind, v.Reason = "none", "This file is not text, so it cannot be previewed here."
		return v
	}
	v.Kind, v.Text, v.Truncated = "text", text, truncated
	return v
}

// decodeText decides whether bytes are text and returns them as a string.
// UTF-16 is recognised by its byte-order mark — Windows writes it for .reg
// exports and some logs — and anything with NULs or much invalid UTF-8 is
// treated as binary.
func decodeText(b []byte, truncated bool) (string, bool) {
	if len(b) >= 2 && ((b[0] == 0xFF && b[1] == 0xFE) || (b[0] == 0xFE && b[1] == 0xFF)) {
		le := b[0] == 0xFF
		b = b[2:]
		u := make([]uint16, 0, len(b)/2)
		for i := 0; i+1 < len(b); i += 2 {
			if le {
				u = append(u, uint16(b[i])|uint16(b[i+1])<<8)
			} else {
				u = append(u, uint16(b[i])<<8|uint16(b[i+1]))
			}
		}
		return string(utf16.Decode(u)), true
	}
	b = []byte(strings.TrimPrefix(string(b), "\xEF\xBB\xBF"))
	head := b
	if len(head) > 8192 {
		head = head[:8192]
	}
	control := 0
	for _, c := range head {
		switch {
		case c == 0:
			return "", false
		case c < 0x20 && c != '\t' && c != '\n' && c != '\r' && c != '\f' && c != 0x1B:
			control++
		}
	}
	if len(head) > 0 && control*20 > len(head) {
		return "", false
	}
	if truncated {
		// The cut may have landed inside a character.
		for k := 0; k < 3 && len(b) > 0 && !utf8.Valid(b); k++ {
			b = b[:len(b)-1]
		}
	}
	if !utf8.Valid(b) {
		bad := 0
		for s := b; len(s) > 0; {
			r, n := utf8.DecodeRune(s)
			if r == utf8.RuneError && n == 1 {
				bad++
			}
			s = s[n:]
		}
		if bad*20 > len(b) {
			return "", false
		}
		return strings.ToValidUTF8(string(b), "�"), true
	}
	return string(b), true
}

// ---------------------------------------------------------------- restore

// RestoreCheck is what putting things back where they came from would do,
// worked out before anything is touched, so the question about files that
// changed since the backup is asked only when there are some.
type RestoreCheck struct {
	Files    int64    `json:"files"`
	Bytes    int64    `json:"bytes"`
	Missing  int64    `json:"missing"` // not on disk now; will be recreated
	Same     int64    `json:"same"`    // on disk and identical; left alone
	Differ   int64    `json:"differ"`  // on disk and different
	Examples []string `json:"examples,omitempty"`
	Where    []string `json:"where"`
	// PC is the other PC the backup came from. "Back where they came from" is
	// then a place on this PC those files have never been.
	PC string `json:"pc,omitempty"`
	// Known is false when the backup is not indexed yet, so what is on disk
	// could not be compared.
	Known   bool   `json:"known"`
	Partial bool   `json:"partial"`
	Error   string `json:"error,omitempty"`
	// MissingBytes is the size of the missing files alone. Bytes covers every
	// file checked, including those already on disk, so it overstated what a
	// restore of only the missing ones would bring back.
	MissingBytes int64 `json:"missingBytes"`
	// Newer is how many of Differ were changed on disk after the backup was
	// taken. Those are the ones replacing would lose work in; the rest are
	// older than the backup's copy, which is usually what going back wants.
	Newer int64 `json:"newer"`
	// Extra is files on disk, inside the folders being restored, that the
	// backup does not hold. Nothing deletes them. Counting them is what lets
	// "nothing on disk is deleted" be checked rather than taken on trust.
	Extra int64 `json:"extra"`
	// Archived is the folder that this is of, if it is archived here, and Back whether it
	// counts as back on this PC with this; see whetherBack.
	Archived string `json:"archived,omitempty"`
	Back     bool   `json:"back,omitempty"`
	// At is when this was looked at, for the restore that somebody chooses because of it: what
	// is changed after that is not replaced. See comparedAt.
	At int64 `json:"at"`
}

// restoreCheckWait is how long a restore check waits for a backup's file
// list to be read when there is none yet. Restoring a whole backup from the
// Snapshots screen, or an archived source, is usually the first time anyone
// has looked inside that backup, and without its list what is on disk cannot
// be compared at all. A source of some hundred thousand files lists in a few
// minutes; most take seconds.
const restoreCheckWait = 90 * time.Second

func (a *App) FilesRestoreCheck(key, snapshotID string, rels []string) RestoreCheck {
	touchFiles()
	c := RestoreCheck{At: time.Now().UnixMilli()}
	g, s, items, _, err := a.resolveItems(key, snapshotID, rels)
	if err != nil {
		c.Error = err.Error()
		return c
	}
	cfg, err := a.cfg()
	if err != nil {
		c.Error = err.Error()
		return c
	}
	c.PC, c.Where = g.PC, placesOf(cfg, items)
	if src, back, ok := whetherBack(cfg, g, s.ID, items); ok {
		c.Archived, c.Back = src.Name, back
	}
	x := files.indexWait(g, s, restoreCheckWait)
	c.At = time.Now().UnixMilli()
	if x == nil {
		return c
	}
	c.Known = true
	deadline := time.Now().Add(8 * time.Second)

	type node struct {
		i     int32
		local string
		rel   string
	}
	var stack []node
	// A folder in the chosen one may belong somewhere else than that does.
	place := func(i int32) string { return placeOf(cfg, x.SnapshotPath(i)) }
	for _, rel := range rels {
		i, ok := x.Lookup(cleanRel(rel))
		if !ok {
			continue
		}
		if i == 0 && !x.Flat {
			for _, r := range x.Children(0) {
				stack = append(stack, node{r, place(r), x.Name[r]})
			}
			continue
		}
		stack = append(stack, node{i, place(i), cleanRel(rel)})
	}
	for len(stack) > 0 {
		if time.Now().After(deadline) {
			c.Partial = true
			break
		}
		n := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		switch x.Kind[n.i] {
		case catalog.Dir:
			kids := x.Children(n.i)
			held := make(map[string]bool, len(kids))
			for _, ch := range kids {
				held[strings.ToLower(x.Name[ch])] = true
				local := filepath.Join(n.local, x.Name[ch])
				if x.Kind[ch] == catalog.Dir {
					local = place(ch)
				}
				stack = append(stack, node{ch, local, n.rel + "/" + x.Name[ch]})
			}
			// What is here on disk and not in the backup. Names compare
			// without case, as Windows does.
			entries, _ := os.ReadDir(n.local)
			for _, e := range entries {
				if held[strings.ToLower(e.Name())] {
					continue
				}
				if !e.IsDir() {
					c.Extra++
					continue
				}
				k, complete := filesUnder(filepath.Join(n.local, e.Name()), deadline)
				c.Extra += k
				if !complete {
					c.Partial = true
				}
			}
			continue
		}
		c.Files++
		c.Bytes += x.Size[n.i]
		info, err := os.Lstat(n.local)
		switch {
		case err != nil:
			c.Missing++
			c.MissingBytes += x.Size[n.i]
		case sameFile(info.Size(), info.ModTime(), x.Size[n.i], time.Unix(x.MTime[n.i], 0)):
			c.Same++
		default:
			c.Differ++
			// The index keeps whole seconds; more than one past the backup's
			// time is a change made since, not rounding.
			if info.ModTime().After(time.Unix(x.MTime[n.i]+1, 0)) {
				c.Newer++
			}
			if len(c.Examples) < 5 {
				c.Examples = append(c.Examples, n.rel)
			}
		}
	}
	return c
}

// filesUnder counts the files beneath dir, giving up at deadline.
func filesUnder(dir string, deadline time.Time) (n int64, complete bool) {
	complete = true
	_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if time.Now().After(deadline) {
			complete = false
			return filepath.SkipAll
		}
		if err == nil && !d.IsDir() {
			n++
		}
		return nil
	})
	return n, complete
}

// FilesSaveTo restores the chosen items into a folder the user picks, each
// landing directly inside it.
func (a *App) FilesSaveTo(key, snapshotID string, rels []string) string {
	if len(rels) == 0 {
		return "nothing selected"
	}
	dest, err := choose(openDialog().
		CanChooseDirectories(true).
		CanChooseFiles(false).
		CanCreateDirectories(true).
		SetTitle("Save a copy into…"))
	if err != nil {
		return err.Error()
	}
	if dest == "" {
		return "" // cancelled
	}
	return a.filesRestore(key, snapshotID, rels, dest, restore.Skip, time.Time{})
}

// FilesPutBack restores the chosen items to where they were backed up from.
// conflict is replace, keep-both or skip, for files that differ on disk now, and
// compared the At of the RestoreCheck that it was chosen by, or 0 without one.
func (a *App) FilesPutBack(key, snapshotID string, rels []string, conflict string, compared int64) string {
	if len(rels) == 0 {
		return "nothing selected"
	}
	return a.filesRestore(key, snapshotID, rels, "", conflictOf(conflict), comparedAt(compared))
}

// comparedAt is a RestoreCheck's At as a time. Without one, whoever asked for a restore knew
// what was on disk when they asked.
func comparedAt(ms int64) time.Time {
	if ms <= 0 {
		return time.Now()
	}
	return time.UnixMilli(ms)
}

// conflictOf reads what the page chose for files that differ on disk. Anything
// it does not recognise is Skip, the one that changes nothing already there.
func conflictOf(s string) restore.Conflict {
	switch c := restore.Conflict(s); c {
	case restore.Replace, restore.KeepBoth, restore.Skip, restore.Newer:
		return c
	}
	return restore.Skip
}

// restoreJob begins the ID of every restore from a saved thing. What is chosen of it and
// where it goes is the rest of it, so that the same one is not queued twice.
func restoreJob(key string) string { return key + "#" }

// filesRestore queues a restore of chosen items: into dest, or back where they
// came from when dest is empty. asked is restore.FileOptions' Asked.
func (a *App) filesRestore(key, snapshotID string, rels []string, dest string, conflict restore.Conflict, asked time.Time) string {
	return a.restoreFiles(askedFiles{Key: key, Snapshot: snapshotID, Rels: rels, Dest: dest, Conflict: conflict, Asked: asked}, "")
}

// restoreFiles queues that. after is as in halfRestore, or "".
func (a *App) restoreFiles(ask askedFiles, after string) string {
	key, rels, dest, conflict := ask.Key, ask.Rels, ask.Dest, ask.Conflict
	g, s, items, label, err := a.resolveItems(key, ask.Snapshot, rels)
	if err != nil {
		return err.Error()
	}
	ask.Snapshot = s.ID // going on with it is from the same one, when there are later ones
	parts := []restorePart{{s, items}}
	if s.merged() {
		if parts, err = splitByOrigin(g, s, rels); err != nil {
			return err.Error()
		}
	}
	cfg, err := a.cfg()
	if err != nil {
		return err.Error()
	}
	repo, err := openRepo(cfg, g.Repo)
	if err != nil {
		return err.Error()
	}
	verify := cfg.Settings.VerifyRestores
	jobID := restoreJob(key) + pathsKey(append([]string{"from " + s.ID, "to " + dest, string(conflict)}, rels...))
	queuedAs(after, jobID)
	if dest == "" {
		// What is where it belongs is seen when it is compared, and may have been deleted since.
		ask.Through = nil
	}

	return runner.enqueue("restore", label, jobID, func(ctx context.Context) {
		run := history.Run{Started: time.Now(), Action: history.ActionRestore, SourceID: g.Key, SourceName: label,
			Repo: g.Repo, SnapshotID: parts[0].snap.ID}
		defer begin(run)()
		half := beginRestore(halfRestore{Name: label, Repo: g.Repo, After: after, JobID: jobID, Files: &ask})
		phase, emit := follow(ctx)
		emit = half.heard(emit)
		res := &restore.FilesResult{}
		var rerr, refused error
		some := false // of it was there from before this was cut off
		into := maps.Clone(ask.Into)
		if into == nil {
			into = map[string]string{}
		}
		// Before the first of them makes a folder anew that all of them had been in.
		through := map[string]throughBackup{}
		for _, part := range parts {
			if was, ok := ask.throughWith(part.snap.ID); ok {
				through[part.snap.ID] = was
			}
		}
		for _, part := range halfwayFirst(parts, after, dest) {
			if was, ok := through[part.snap.ID]; ok {
				some = true
				res.Lost = append(res.Lost, was.Lost...)
				continue
			}
			phase("from the backup of " + humanTime(part.snap.Time))
			opt := restore.FileOptions{
				Verify: verify, Conflict: conflict, Asked: ask.Asked, Into: into, Fetching: half.fetching, Wanted: half.wanted,
				Suffix: "from backup " + part.snap.Time.Local().Format("2006-01-02"),
			}
			var r *restore.FilesResult
			if dest == "" {
				r, rerr = restore.PutBack(ctx, repo, part.snap.ID, part.items, opt, emit)
			} else {
				r, rerr = restore.SaveTo(ctx, repo, part.snap.ID, part.items, dest, opt, emit)
			}
			res.Add(r)
			if rerr == nil && !r.Unreached {
				half.through(part.snap.ID, r)
			}
			half.into(into)
			// What storage has lost of one, or this PC does not take of it, is no reason to leave
			// the others there.
			if _, ok := errors.AsType[restore.Refused](rerr); ok {
				refused = cmp.Or(refused, rerr)
			} else if _, ok := errors.AsType[*restore.LostError](rerr); rerr != nil && !ok {
				break
			}
			rerr = nil
		}
		switch {
		case rerr != nil || some:
		case refused != nil && res.Files == res.Skipped: // nothing is where it was to go
			rerr = refused
		case res.Files == 0 && len(res.Lost) > 0:
			rerr = &restore.LostError{Lost: res.Lost}
		}
		rerr = a.whyGone(cfg, g.Repo, repo, rerr)
		noteRestore(run, &res.Result, rerr)

		other, kept := elsewhere(cfg, g.Key, res.Lost), half.over(&res.Result, rerr)
		switch {
		case errors.Is(rerr, errCancelled):
			runner.cancelled(ctx, sentences(byThen(dest, res), kept))
			return
		case rerr != nil:
			runner.finish(ctx, true, sentences(nothingFrom(label, g.Repo, rerr), byThen(dest, res), kept, other))
			return
		}
		said, then := "", ""
		if refused != nil && len(res.Lost) == 0 {
			said = text(refused)
		}
		less := len(res.Lost) > 0 || refused != nil
		if dest == "" {
			whole := !less && len(res.Absent) == 0
			then = a.backFromFiles(g, s.ID, items, whole)
			if whole && res.Skipped == 0 {
				a.restFromFiles(g, s.ID, items)
			}
		}
		runner.finish(ctx, less, sentences(cameBack(label, dest, res)+without(res.Lost, g.Repo), said, problems(res), kept, other, then))
	})
}

// halfwayFirst is parts with those first that some of had come when a restore to dest was cut
// off. Another one that has something of the same folder would go on in there otherwise, such as
// that of the night after, and delete what it does not have itself. after is as in halfRestore.
func halfwayFirst(parts []restorePart, after, dest string) []restorePart {
	if len(parts) < 2 {
		return parts
	}
	var came []string
	for _, h := range halfRestores() {
		if !h.Ended.IsZero() && (h.ID == after || strings.EqualFold(h.dest(), dest)) {
			for _, dir := range h.Folders {
				came = append(came, restore.CameOf(dir))
			}
		}
	}
	first := func(p restorePart) int {
		if slices.Contains(came, p.snap.ID) {
			return 0
		}
		return 1
	}
	return slices.SortedStableFunc(slices.Values(parts), func(a, b restorePart) int { return first(a) - first(b) })
}

// backFromFiles has an archived folder count as back on this PC once all of it was put back
// from Files, and says what became of it, or "" for anything else. Nobody was told: its files
// were here again, and whatever was changed in them from then on was in no backup.
func (a *App) backFromFiles(g *filesGroup, snapshotID string, items []string, whole bool) string {
	cfg, err := a.cfg()
	if err != nil {
		return ""
	}
	src, back, ok := whetherBack(cfg, g, snapshotID, items)
	switch {
	case !ok:
		return ""
	case g.Kind == "source" && addedTo(cfg, src):
		return src.Name + " stays archived, because more of it was archived later. Restore in Folders brings back both"
	case !back || !whole:
		return src.Name + " stays archived, so nothing in it is backed up until you bring it back in Folders"
	}
	if err := a.setArchived(src.ID); err != nil {
		log.Printf("restore: %s is back but could not be recorded as restored: %v", src.Name, err)
		return "Spareshelf could not save that " + src.Name + " is no longer archived (" + err.Error() +
			"), so its backups stay off: check that Spareshelf's settings file can be written, then restore it again"
	}
	return src.Name + " is no longer archived, and is backed up as before"
}

// restFromFiles notes that what had been archived of a folder later is on this disk again, once
// the folder itself is and all of that was put back from Files. A restore of the folder says to
// look for it there, if the storage that it came from did not have it.
func (a *App) restFromFiles(g *filesGroup, snapshotID string, items []string) {
	if g.Kind != "rest" {
		return
	}
	cfg, err := a.cfg()
	if err != nil {
		return
	}
	src, ok := sourceOf(cfg, g)
	if !ok || src.Archived || !allOf(cfg, g, src, snapshotID, items) {
		return
	}
	s, _ := g.snap(snapshotID)
	var back []config.RestBack
	for _, id := range append([]string{s.ID}, s.Parts...) {
		if !s.merged() || id != s.ID {
			back = append(back, config.RestBack{ID: id, To: time.Now()})
		}
	}
	if err := a.updateCfg(func(c *config.Config) error { return c.SetRestBack(src.ID, back) }); err != nil {
		log.Printf("restore: what was archived of %s later is back but could not be recorded as that: %v", src.Name, err)
	}
}

// byThen says how much was there already when a restore was given up, or "" for nothing.
func byThen(dest string, res *restore.FilesResult) string {
	n, there := int(res.Created+res.Replaced+res.Renamed), "back"
	if dest != "" {
		n, there = int(res.Files), "saved to "+dest
	}
	if n == 0 {
		return ""
	}
	return "By then " + count(n, "file was ", "files were ") + there
}

// cameBack says what a restore did, but not what it did without.
func cameBack(label, dest string, res *restore.FilesResult) string {
	var b strings.Builder
	if dest != "" {
		fmt.Fprintf(&b, "%s saved to %s — %s, %s", label, dest, count(int(res.Files), "file", "files"), humanBytes(res.Bytes))
	} else {
		fmt.Fprintf(&b, "%s restored", label)
		var parts []string
		add := func(n int64, what string) {
			if n > 0 {
				parts = append(parts, fmt.Sprintf("%d %s", n, what))
			}
		}
		add(res.Created, "brought back")
		add(res.Replaced, "replaced")
		add(res.Renamed-res.Since, "kept alongside the current version")
		add(res.Since, "changed on this PC in the meantime, so the current version stays and the backed-up one is beside it")
		add(int64(res.Kept), "newer on disk and kept")
		add(res.Same, "already matched")
		add(res.Skipped, "left as they are")
		if len(parts) > 0 {
			b.WriteString(" — " + strings.Join(parts, ", "))
		}
	}
	return b.String()
}

// problems says what else there is to say about a restore. Of the small things that is only how
// many there are: they do not fit in a corner of the window.
func problems(res *restore.FilesResult) string {
	small := ""
	if n := len(res.Warnings); n > 0 {
		small = count(n, "problem", "problems") + "; details are in the log"
	}
	return sentences(capital(res.Doubt), small)
}

// restorePart is what to restore from one snapshot.
type restorePart struct {
	snap  groupSnap
	items []string
}

// pathThere is the path of an entry in the backup that it comes from. A merged index has all of
// them under the folders of its newest archive, and an older one can be from another PC.
func pathThere(x *catalog.Index, i int32) string {
	if from := files.index(x.OriginOf(i)); from != nil {
		if j, ok := from.Lookup(x.RelPath(i)); ok {
			return from.SnapshotPath(j)
		}
	}
	return x.SnapshotPath(i)
}

// splitByOrigin turns items chosen in a merged view into what to restore from
// each archive. A file comes from the one archive holding it; a folder from
// every archive that holds any of it, which together is all of it.
func splitByOrigin(g *filesGroup, s groupSnap, rels []string) ([]restorePart, error) {
	x := files.index(s.ID)
	if x == nil {
		return nil, errors.New("the archives are still being read; try again in a moment")
	}
	byID := map[string]*restorePart{}
	var order []string
	add := func(id, sp string) error {
		p, ok := byID[id]
		if !ok {
			gs, found := g.snap(id)
			if !found {
				return errors.New("that archive is no longer in storage")
			}
			p = &restorePart{snap: gs}
			byID[id] = p
			order = append(order, id)
		}
		p.items = append(p.items, sp)
		return nil
	}
	for _, rel := range rels {
		rel = cleanRel(rel)
		i, ok := x.Lookup(rel)
		if !ok {
			return nil, fmt.Errorf("%s is not in the archives", path.Base(rel))
		}
		if x.Kind[i] != catalog.Dir {
			if err := add(x.OriginOf(i), pathThere(x, i)); err != nil {
				return nil, err
			}
			continue
		}
		for _, id := range s.Parts {
			px := files.index(id)
			if px == nil {
				return nil, errors.New("the archives are still being read; try again in a moment")
			}
			j, ok := px.Lookup(rel)
			if !ok {
				continue
			}
			if j == 0 && !px.Flat {
				for _, r := range px.Children(0) {
					if err := add(id, px.SnapshotPath(r)); err != nil {
						return nil, err
					}
				}
				continue
			}
			if err := add(id, px.SnapshotPath(j)); err != nil {
				return nil, err
			}
		}
	}
	out := make([]restorePart, 0, len(order))
	for _, id := range order {
		out = append(out, *byID[id])
	}
	if len(out) == 0 {
		return nil, errors.New("nothing selected")
	}
	return out, nil
}

// resolveItems turns chosen paths into snapshot paths, with a label for the
// job bar.
func (a *App) resolveItems(key, snapshotID string, rels []string) (*filesGroup, groupSnap, []string, string, error) {
	g := files.group(key)
	if g == nil {
		return nil, groupSnap{}, nil, "", errors.New("that is no longer in storage")
	}
	s := g.latest()
	if snapshotID != "" {
		var ok bool
		if s, ok = g.snap(snapshotID); !ok {
			return nil, groupSnap{}, nil, "", errors.New("that backup is no longer in storage")
		}
	}
	x := files.index(s.ID)
	l := catalog.NewLayout(s.Paths)
	if x != nil {
		l = x.Layout()
	}
	var items []string
	for _, rel := range rels {
		rel = cleanRel(rel)
		if rel == "" && !l.Flat {
			items = append(items, l.Roots...)
			continue
		}
		if x != nil {
			i, ok := x.Lookup(rel)
			if !ok {
				return nil, groupSnap{}, nil, "", fmt.Errorf("%s is not in the backup from %s", path.Base(rel), humanTime(s.Time))
			}
			items = append(items, x.SnapshotPath(i))
			continue
		}
		sp, ok := l.SnapshotPath(rel)
		if !ok {
			return nil, groupSnap{}, nil, "", fmt.Errorf("%s is not in the backup", rel)
		}
		items = append(items, sp)
	}
	if len(items) == 0 {
		return nil, groupSnap{}, nil, "", errors.New("nothing selected")
	}
	label := g.title()
	switch {
	case len(rels) == 1 && cleanRel(rels[0]) != "":
		label = path.Base(cleanRel(rels[0]))
	case len(rels) > 1:
		label = fmt.Sprintf("%d items from %s", len(rels), g.title())
	}
	return g, s, items, label, nil
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}
