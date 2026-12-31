// Package catalog indexes what a snapshot holds, so its files can be browsed
// like a folder on disk.
//
// Listing a directory in the repository costs a round trip to the storage, which
// is two to three seconds to a server on the internet. That is acceptable for
// looking into one snapshot now and then, and it is what the Snapshots screen
// does. It is not acceptable for a file browser, where every folder opened and
// every step back up would pay it again, and where searching everything saved
// is impossible without having everything to hand.
//
// So each source's latest snapshot is walked once, in full, in the background,
// and kept here: in memory while in use and on disk between runs. A snapshot
// never changes after it is taken, so an index of one never goes stale; a new
// backup produces a new snapshot and a new index.
//
// The layout is parallel arrays rather than a node per entry. A large source can
// hold 400,000 files in more than 100,000 folders; as structs with maps of
// children that is a few hundred megabytes, and as arrays with shared names it
// is a few tens.
package catalog

import (
	"path"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/catualus/spareshelf/internal/restic"
)

// Kind is what an entry is.
type Kind uint8

const (
	Dir Kind = iota
	File
	Symlink
)

// Index is one snapshot's tree.
//
// Entry 0 is the source itself. When the snapshot has a single root — the
// usual case — entry 0 is that folder and its children are the folder's
// contents. When it has several (a source with more than one folder, or one
// whose links were followed), each root is a child of entry 0, named for its
// last path component.
type Index struct {
	SnapshotID string
	Built      time.Time
	Roots      []string // snapshot-form path of each root
	RootNames  []string // display name of each root, when there are several
	Flat       bool     // one root, which entry 0 stands for

	Name   []string
	Parent []int32
	Size   []int64
	MTime  []int64 // Unix seconds
	Kind   []Kind

	// Origin and Sources are set on an index merged from several snapshots:
	// Sources[Origin[i]] is the snapshot entry i was taken from. Both are nil
	// on an ordinary index, whose every entry is from SnapshotID.
	Origin  []int32
	Sources []string

	// Derived on build and on load; never stored.
	childStart []int32
	childCount []int32
	children   []int32
	subFiles   []int64
	subBytes   []int64
	rootOf     []int32 // for multi-root indexes: which root an entry sits under
}

// Len is the number of entries, including the virtual root.
func (x *Index) Len() int { return len(x.Name) }

// Files and Bytes total everything in the snapshot.
func (x *Index) Files() int64 { return x.subFiles[0] }
func (x *Index) Bytes() int64 { return x.subBytes[0] }

// Children lists an entry's children: folders first, then files, each by name
// ignoring case — the order every file browser uses, because "where is that
// folder" is answered by position before it is answered by reading.
func (x *Index) Children(i int32) []int32 {
	if i < 0 || int(i) >= len(x.childStart) {
		return nil
	}
	s := x.childStart[i]
	return x.children[s : s+x.childCount[i]]
}

// HasChildFolders reports whether a folder contains folders, so a tree view
// knows whether to draw an expander without listing the folder first.
func (x *Index) HasChildFolders(i int32) bool {
	c := x.Children(i)
	return len(c) > 0 && x.Kind[c[0]] == Dir
}

// SubFiles and SubBytes are what lies beneath a folder, all the way down; for a
// file they are one and its size.
func (x *Index) SubFiles(i int32) int64 { return x.subFiles[i] }
func (x *Index) SubBytes(i int32) int64 { return x.subBytes[i] }

// Lookup finds an entry by its path relative to the source, with "/" between
// components. The empty path is the source itself.
func (x *Index) Lookup(rel string) (int32, bool) {
	cur := int32(0)
	for _, seg := range strings.Split(strings.Trim(rel, "/"), "/") {
		if seg == "" {
			continue
		}
		found := false
		for _, c := range x.Children(cur) {
			if x.Name[c] == seg {
				cur, found = c, true
				break
			}
		}
		if !found {
			return 0, false
		}
	}
	return cur, true
}

// Holds reports whether everything that is in other is in x as well: each file in the same
// place, as large, and last changed in the same second. Two snapshots of one folder in
// different repositories can be told to be the same by nothing else, since each repository
// cuts large files up in its own way.
func (x *Index) Holds(other *Index) bool {
	return x.Flat == other.Flat && slices.EqualFunc(x.Roots, other.Roots, strings.EqualFold) && x.holds(0, other, 0)
}

func (x *Index) holds(folder int32, other *Index, its int32) bool {
	have := x.Children(folder)
	for _, c := range other.Children(its) {
		// Both are in one order, so what comes before it here is not in the other at all.
		i := slices.IndexFunc(have, func(h int32) bool { return x.Kind[h] == other.Kind[c] && x.Name[h] == other.Name[c] })
		if i < 0 {
			return false
		}
		h := have[i]
		have = have[i+1:]
		if x.Kind[h] != Dir && (x.Size[h] != other.Size[c] || x.MTime[h] != other.MTime[c]) || !x.holds(h, other, c) {
			return false
		}
	}
	return true
}

// RelPath is an entry's path relative to the source.
func (x *Index) RelPath(i int32) string {
	var parts []string
	for i > 0 {
		parts = append(parts, x.Name[i])
		i = x.Parent[i]
	}
	for l, r := 0, len(parts)-1; l < r; l, r = l+1, r-1 {
		parts[l], parts[r] = parts[r], parts[l]
	}
	return strings.Join(parts, "/")
}

// SnapshotPath is an entry's path as restic knows it, for restoring or reading
// it back out of the repository.
func (x *Index) SnapshotPath(i int32) string {
	rel := x.RelPath(i)
	if x.Flat {
		if rel == "" {
			return x.Roots[0]
		}
		return x.Roots[0] + "/" + rel
	}
	if i == 0 {
		return ""
	}
	r := x.rootOf[i]
	root := x.Roots[r]
	// The first component of rel is the root's display name, not a folder
	// inside it.
	if _, rest, ok := strings.Cut(rel, "/"); ok {
		return root + "/" + rest
	}
	return root
}

// Hit is one search result.
type Hit = int32

// Search finds entries whose name contains q, ignoring case.
//
// A linear scan, deliberately. Half a million names take a few milliseconds to
// scan, and an index structure that made this faster would cost memory on
// every entry to save time on the rare search.
func (x *Index) Search(q string, limit int) (hits []int32, total int) {
	q = strings.TrimSpace(q)
	if q == "" {
		return nil, 0
	}
	fold := strings.ToLower(q)
	ascii := isASCII(fold)
	for i := 1; i < len(x.Name); i++ {
		if !containsFold(x.Name[i], fold, ascii) {
			continue
		}
		total++
		if len(hits) < limit {
			hits = append(hits, int32(i))
		}
	}
	return hits, total
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

// containsFold is strings.Contains ignoring case, without allocating a
// lowered copy of every name it looks at — which, across half a million names,
// is the difference between a search that is instant and one that is not.
func containsFold(s, lowerSub string, ascii bool) bool {
	if !ascii || !isASCII(s) {
		return strings.Contains(strings.ToLower(s), lowerSub)
	}
	n, m := len(s), len(lowerSub)
	for i := 0; i+m <= n; i++ {
		j := 0
		for ; j < m; j++ {
			c := s[i+j]
			if 'A' <= c && c <= 'Z' {
				c += 'a' - 'A'
			}
			if c != lowerSub[j] {
				break
			}
		}
		if j == m {
			return true
		}
	}
	return false
}

// ------------------------------------------------------------------ building

// Builder assembles an index from restic's listing as it streams in.
type Builder struct {
	x      *Index
	dirs   map[string]int32 // snapshot path of each folder seen, to find parents
	intern map[string]string
	// Orphans counts entries whose parent never appeared. restic lists a
	// folder before its contents, so this stays zero; it is counted rather
	// than assumed so that a change in that behaviour shows up as a number
	// instead of as files silently missing from the browser.
	Orphans int
}

// Layout is how a snapshot's roots appear in the browser, without anything
// inside them. It is enough to turn a path in the browser into a path in the
// snapshot — which is needed before an index exists, to list one folder at a
// time while the index is still being built.
type Layout struct {
	Roots []string // snapshot form, sorted
	Names []string // display name of each root, when there are several
	Flat  bool
}

// NewLayout normalises roots given in any form. The letter of a drive stays as it is there, as
// restic has it so for all that is in one: of a folder that was backed up as d:\games, which is
// how a link may name it, nothing was ever found under /D/games, and Files did without it.
func NewLayout(roots []string) Layout {
	norm := make([]string, 0, len(roots))
	for _, r := range roots {
		norm = append(norm, strings.TrimRight(restic.TreePath(r), "/"))
	}
	sort.Strings(norm)
	l := Layout{Roots: norm, Flat: len(norm) == 1}
	if !l.Flat {
		l.Names = rootNames(norm)
	}
	return l
}

// Layout is the index's own.
func (x *Index) Layout() Layout {
	return Layout{Roots: x.Roots, Names: x.RootNames, Flat: x.Flat}
}

// SnapshotPath maps a path relative to the source onto the snapshot. With
// several roots, the empty path is the virtual folder holding them, which is
// not in the snapshot at all, and ok is false.
func (l Layout) SnapshotPath(rel string) (string, bool) {
	rel = strings.Trim(rel, "/")
	if len(l.Roots) == 0 {
		return "", false
	}
	if l.Flat {
		if rel == "" {
			return l.Roots[0], true
		}
		return l.Roots[0] + "/" + rel, true
	}
	first, rest, _ := strings.Cut(rel, "/")
	for i, n := range l.Names {
		if n == first {
			if rest == "" {
				return l.Roots[i], true
			}
			return l.Roots[i] + "/" + rest, true
		}
	}
	return "", false
}

// NewBuilder starts an index for a snapshot whose roots are given in any form.
func NewBuilder(snapshotID string, roots []string) *Builder {
	l := NewLayout(roots)
	x := &Index{SnapshotID: snapshotID, Built: time.Now().UTC(), Roots: l.Roots, RootNames: l.Names, Flat: l.Flat}
	b := &Builder{x: x, dirs: map[string]int32{}, intern: map[string]string{}}
	b.push("", -1, Dir, 0, 0)
	if x.Flat {
		b.dirs[l.Roots[0]] = 0
	}
	return b
}

// rootNames gives each root its last path component, disambiguated when two
// roots share one — two folders both called "src", say.
func rootNames(roots []string) []string {
	out := make([]string, len(roots))
	seen := map[string]int{}
	for i, r := range roots {
		base := restic.Base(r)
		if base == "/" || base == "." || base == "" {
			base = r
		}
		seen[strings.ToLower(base)]++
		if n := seen[strings.ToLower(base)]; n > 1 {
			base = base + " (" + itoa(n) + ")"
		}
		out[i] = base
	}
	return out
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

func (b *Builder) push(name string, parent int32, k Kind, size, mtime int64) int32 {
	if s, ok := b.intern[name]; ok {
		name = s
	} else {
		b.intern[name] = name
	}
	x := b.x
	x.Name = append(x.Name, name)
	x.Parent = append(x.Parent, parent)
	x.Size = append(x.Size, size)
	x.MTime = append(x.MTime, mtime)
	x.Kind = append(x.Kind, k)
	return int32(len(x.Name) - 1)
}

// Add takes one entry of the listing. Entries outside the snapshot's roots —
// the ancestors restic lists on the way down to them — are ignored.
func (b *Builder) Add(e restic.Entry) {
	p := strings.TrimRight(e.Path, "/")
	x := b.x

	k := File
	switch e.Type {
	case "dir":
		k = Dir
	case "symlink":
		k = Symlink
	}
	var mt int64
	if !e.MTime.IsZero() {
		mt = e.MTime.Unix()
	}
	size := e.Size
	if k != File {
		size = 0
	}

	if !x.Flat {
		for ri, r := range x.Roots {
			if p == r {
				if _, dup := b.dirs[p]; !dup {
					b.dirs[p] = b.push(x.RootNames[ri], 0, Dir, 0, mt)
				}
				return
			}
		}
	} else if p == x.Roots[0] {
		x.MTime[0] = mt
		return
	}

	parent, ok := b.dirs[path.Dir(p)]
	if !ok {
		if b.underARoot(p) {
			b.Orphans++
		}
		return
	}
	i := b.push(e.Name, parent, k, size, mt)
	if k == Dir {
		b.dirs[p] = i
	}
}

func (b *Builder) underARoot(p string) bool {
	for _, r := range b.x.Roots {
		if strings.HasPrefix(p, r+"/") {
			return true
		}
	}
	return false
}

// Finish completes the index. The builder must not be used afterwards.
func (b *Builder) Finish() *Index {
	b.dirs, b.intern = nil, nil
	b.x.derive()
	return b.x
}

// derive computes everything not stored: the child lists, their order, the
// totals beneath each folder, and which root each entry belongs to.
func (x *Index) derive() {
	n := len(x.Name)
	x.childStart = make([]int32, n)
	x.childCount = make([]int32, n)
	for i := 1; i < n; i++ {
		x.childCount[x.Parent[i]]++
	}
	var sum int32
	for i := 0; i < n; i++ {
		x.childStart[i] = sum
		sum += x.childCount[i]
	}
	x.children = make([]int32, sum)
	fill := make([]int32, n)
	for i := 1; i < n; i++ {
		p := x.Parent[i]
		x.children[x.childStart[p]+fill[p]] = int32(i)
		fill[p]++
	}
	for i := 0; i < n; i++ {
		if x.childCount[i] > 1 {
			c := x.Children(int32(i))
			sort.SliceStable(c, func(a, b int) bool { return x.less(c[a], c[b]) })
		}
	}

	// Parents always precede their children — restic lists a folder before
	// what is in it — so one pass from the end totals every folder.
	x.subFiles = make([]int64, n)
	x.subBytes = make([]int64, n)
	for i := n - 1; i >= 0; i-- {
		if x.Kind[i] == File {
			x.subFiles[i]++
			x.subBytes[i] += x.Size[i]
		}
		if i > 0 {
			p := x.Parent[i]
			x.subFiles[p] += x.subFiles[i]
			x.subBytes[p] += x.subBytes[i]
		}
	}

	if !x.Flat {
		x.rootOf = make([]int32, n)
		for i := 1; i < n; i++ {
			if x.Parent[i] == 0 {
				x.rootOf[i] = int32(indexOf(x.RootNames, x.Name[i]))
			} else {
				x.rootOf[i] = x.rootOf[x.Parent[i]]
			}
		}
	}
}

func indexOf(ss []string, s string) int {
	for i, v := range ss {
		if v == s {
			return i
		}
	}
	return 0
}

func (x *Index) less(a, b int32) bool {
	ad, bd := x.Kind[a] == Dir, x.Kind[b] == Dir
	if ad != bd {
		return ad
	}
	return lessFold(x.Name[a], x.Name[b])
}

// lessFold orders names ignoring case, falling back to exact order so two
// names differing only in case still sort the same way every time.
func lessFold(a, b string) bool {
	s, t := a, b
	for s != "" && t != "" {
		rs, ns := utf8.DecodeRuneInString(s)
		rt, nt := utf8.DecodeRuneInString(t)
		if ls, lt := unicode.ToLower(rs), unicode.ToLower(rt); ls != lt {
			return ls < lt
		}
		s, t = s[ns:], t[nt:]
	}
	if len(s) != len(t) {
		return len(s) < len(t)
	}
	return a < b
}

// As is the same index under another snapshot's ID, for a snapshot whose
// content is identical. The entries are shared, not copied: an index is never
// changed once built.
func (x *Index) As(snapshotID string) *Index {
	y := *x
	y.SnapshotID = snapshotID
	y.Built = time.Now().UTC()
	return &y
}

// Merge combines indexes of snapshots with the same roots into one, the way
// the separate nightly archives of a folder's old files read best: as one
// folder holding everything that was moved out of it. parts are newest first,
// and where two hold the same path the newest wins.
func Merge(id string, parts []*Index) *Index {
	if len(parts) == 0 {
		return nil
	}
	p0 := parts[0]
	x := &Index{SnapshotID: id, Built: time.Now().UTC(), Roots: p0.Roots, RootNames: p0.RootNames, Flat: p0.Flat}
	push := func(name string, parent int32, k Kind, size, mtime int64, origin int32) int32 {
		x.Name = append(x.Name, name)
		x.Parent = append(x.Parent, parent)
		x.Size = append(x.Size, size)
		x.MTime = append(x.MTime, mtime)
		x.Kind = append(x.Kind, k)
		x.Origin = append(x.Origin, origin)
		return int32(len(x.Name) - 1)
	}
	push("", -1, Dir, 0, p0.MTime[0], 0)

	type slot struct {
		parent int32
		name   string
	}
	seen := map[slot]int32{}
	for pi, p := range parts {
		x.Sources = append(x.Sources, p.SnapshotID)
		// An entry's parent always precedes it, so one pass maps every entry
		// of this part onto the merged tree.
		at := make([]int32, p.Len())
		for i := 1; i < p.Len(); i++ {
			parent := at[p.Parent[i]]
			k := slot{parent, strings.ToLower(p.Name[i])}
			if j, ok := seen[k]; ok {
				at[i] = j
				continue
			}
			at[i] = push(p.Name[i], parent, p.Kind[i], p.Size[i], p.MTime[i], int32(pi))
			seen[k] = at[i]
		}
	}
	x.derive()
	return x
}

// OriginOf is the snapshot entry i was taken from.
func (x *Index) OriginOf(i int32) string {
	if int(i) < len(x.Origin) && int(x.Origin[i]) < len(x.Sources) {
		return x.Sources[x.Origin[i]]
	}
	return x.SnapshotID
}

// EachPath calls fn with every entry's snapshot path, folders before what they
// hold. It is SnapshotPath for all entries at once, without climbing to the
// root for each of them. The virtual entry of a multi-root index is skipped.
func (x *Index) EachPath(fn func(i int32, sp string)) {
	paths := make([]string, len(x.Name))
	for i := range x.Name {
		switch {
		case i == 0:
			if !x.Flat {
				continue
			}
			paths[0] = x.Roots[0]
		case x.Parent[i] == 0 && !x.Flat:
			paths[i] = x.Roots[x.rootOf[i]]
		default:
			paths[i] = paths[x.Parent[i]] + "/" + x.Name[i]
		}
		fn(int32(i), paths[i])
	}
}
