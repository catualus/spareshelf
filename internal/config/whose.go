package config

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"

	"github.com/catualus/spareshelf/internal/home"
)

// Several PCs can share one storage, and several people one PC. Every install starts
// with a "documents", so a backup's tag says which folder it is of and not whose. The
// name that it is stored under does, and which one that is is settled here. So is where
// the folders of a PC are on the one that takes its place.

// NewPC is the name that a new install stores its backups under: the computer's, and
// whose account it is where several people have one on it. Each of them has a Spareshelf
// of their own there, and under one name either could delete the other's backups.
//
// Whoever gives this program a home of its own in the environment, as the tests do, is
// the only one there is.
func NewPC() string {
	home := filepath.Clean(homeDir())
	profile, err := knownFolder(windows.FOLDERID_Profile)
	if err != nil || !strings.EqualFold(filepath.Clean(profile), home) || accounts() < 2 {
		return ThisPC()
	}
	return ThisPC() + " (" + filepath.Base(home) + ")"
}

// accounts is how many people have signed in to this PC and still have a folder on it.
// A test answers for it.
var accounts = func() (n int) {
	const list = `SOFTWARE\Microsoft\Windows NT\CurrentVersion\ProfileList`
	all, err := registry.OpenKey(registry.LOCAL_MACHINE, list, registry.ENUMERATE_SUB_KEYS)
	if err != nil {
		return 1
	}
	defer all.Close()
	ids, _ := all.ReadSubKeyNames(-1)
	for _, id := range ids {
		// The others are Windows' own.
		if !strings.HasPrefix(id, "S-1-5-21-") && !strings.HasPrefix(id, "S-1-12-1-") {
			continue
		}
		one, err := registry.OpenKey(registry.LOCAL_MACHINE, list+`\`+id, registry.QUERY_VALUE)
		if err != nil {
			continue
		}
		at, _, err := one.GetStringValue("ProfileImagePath")
		one.Close()
		if err != nil {
			continue
		}
		if at, err = registry.ExpandString(at); err != nil {
			continue
		}
		if _, err := os.Stat(at); err == nil {
			n++
		}
	}
	return n
}

// NameIn is what this PC's backups are stored under in a storage.
func (c *Config) NameIn(repo string) string {
	r, _ := c.Repo(repo)
	return cmp.Or(r.PC, c.PC)
}

// Mine reports whether a backup that is in repo under the name host is this PC's.
//
// Asked wherever backups are picked by source: a source's ID says which
// folder a backup is of, and not whose.
func (c *Config) Mine(repo, host string) bool { return strings.EqualFold(host, c.NameIn(repo)) }

// Apart is a name for this PC that none of the others has: the one it goes by, or else
// one like it.
func (c *Config) Apart(others []string) string {
	taken := func(name string) bool {
		return slices.ContainsFunc(others, func(o string) bool { return strings.EqualFold(o, name) })
	}
	if !taken(c.PC) {
		return c.PC
	}
	pc, who := ThisPC(), filepath.Base(homeDir())
	name := fmt.Sprintf("%s (%s)", pc, who)
	for n := 2; taken(name); n++ {
		name = fmt.Sprintf("%s (%s %d)", pc, who, n)
	}
	return name
}

// OthersHere reports whether paths are of somebody else who has an account on this PC:
// some of them are in that one's folder, and none in this user's.
func OthersHere(paths []string) bool { return OtherHere(paths) != "" }

// OtherHere is the folder's name of whose paths they are by OthersHere, or "".
func OtherHere(paths []string) (name string) {
	asked := map[string]bool{} // old recordings are in a backup file by file
	for _, p := range paths {
		user, rest := profileOf(p)
		if user == "" || rest == "" {
			continue
		}
		if strings.EqualFold(user, filepath.Clean(homeDir())) {
			return ""
		}
		if key := strings.ToLower(user); name == "" && !asked[key] {
			asked[key] = true
			if _, err := os.Stat(user); err == nil {
				name = filepath.Base(user)
			}
		}
	}
	return name
}

// Move is a folder of the PC whose place this one took, and where that is here.
type Move struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// Moves are all of them, the ones that others are in before those.
type Moves []Move

// of is where path went, or path itself. The nearest of the folders around it says.
func (ms Moves) of(path string) string {
	var near Move
	for _, m := range ms {
		if len(m.From) > len(near.From) && Covers(m.From, path) {
			near = m
		}
	}
	if near.From == "" {
		return path
	}
	rel, err := filepath.Rel(near.From, path)
	if err != nil {
		return path
	}
	return filepath.Join(near.To, rel)
}

// then is what these come to once now has happened too. The PC that a stick is from may
// have taken the place of another itself, and there are backups from the time of each.
func (ms Moves) then(now Moves) Moves {
	all := slices.Clone(now)
	for _, m := range ms {
		all = append(all, Move{m.From, now.of(m.To)})
		for _, n := range now { // a folder inside it that went somewhere else
			if rel, err := filepath.Rel(m.To, n.From); err == nil && rel != "." && Covers(m.To, n.From) {
				all = append(all, Move{filepath.Join(m.From, rel), n.To})
			}
		}
	}
	slices.SortStableFunc(all, func(a, b Move) int { return len(a.From) - len(b.From) })
	var out Moves
	for _, m := range all {
		known := slices.ContainsFunc(out, func(o Move) bool { return strings.EqualFold(o.From, m.From) })
		if !known && !strings.EqualFold(out.of(m.From), m.To) {
			out = append(out, m)
		}
	}
	return out
}

// MovedTo is where the set-up in another PC's place wrote down that path went, or path itself.
// Here also goes by what is looked after now.
func (c *Config) MovedTo(path string) string { return c.Moved.of(path) }

// Here is where on this PC something belongs that a backup or a stick has at path. What is
// looked after at that very place goes first, and then what the set-up wrote down. A PC that
// was not set up from another's stick goes by HomeFor.
func (c *Config) Here(path string) string {
	in := func(p string) bool { return p != "" && Covers(p, path) }
	if slices.ContainsFunc(c.Sources, func(s Source) bool { return slices.ContainsFunc(s.Paths, in) }) ||
		c.Keys != nil && slices.ContainsFunc(c.Keys.Items, func(it KeyItem) bool { return in(it.Path) }) {
		return path
	}
	if at := c.Moved.of(path); at != path {
		return at
	}
	return HomeFor(path)
}

// HomeFor is where something from path goes back to on this PC. A path in another
// user's profile folder that does not exist here — the old PC's user name, on
// a new PC — goes into this user's profile instead, at the same place inside
// it. Anything else is left as it is.
//
// Without it, a restore on a new PC made C:\Users\<old name>\.ssh: a folder
// no program looks in, owned by nobody who logs in.
func HomeFor(path string) string {
	user, rest := profileOf(path)
	if user == "" || rest == "" || strings.EqualFold(user, filepath.Clean(homeDir())) {
		return path
	}
	if _, err := os.Stat(user); !errors.Is(err, fs.ErrNotExist) {
		return path
	}
	return filepath.Join(homeDir(), rest)
}

// profileOf is the user's folder that path is in, and where in it that is, going by where
// this PC has them. The one that all users share is nobody's.
func profileOf(path string) (user, rest string) {
	users := filepath.Dir(filepath.Clean(homeDir()))
	rel, err := filepath.Rel(users, path)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) {
		return "", ""
	}
	name, rest, _ := strings.Cut(rel, string(filepath.Separator))
	if strings.EqualFold(name, "Public") {
		return "", ""
	}
	return filepath.Join(users, name), rest
}

// The folders that Windows has for every user, by what Spareshelf calls them. The others are
// in the first, unless they were put somewhere else.
var placeNames = []string{"home", "documents", "desktop", "pictures"}

// places is where Windows has them for this user.
func places() map[string]string {
	return map[string]string{
		"home":      filepath.Clean(homeDir()),
		"documents": ownFolder(windows.FOLDERID_Documents, "Documents"),
		"desktop":   ownFolder(windows.FOLDERID_Desktop, "Desktop"),
		"pictures":  ownFolder(windows.FOLDERID_Pictures, "Pictures"),
	}
}

// ForStick is the settings as they go on a stick, with where the user's own folders are.
func (c *Config) ForStick() ([]byte, error) {
	of := *c
	of.Places = places()
	return json.MarshalIndent(of, "", "  ")
}

// TakeOver makes the settings of another PC, or of another account on this one, fit here,
// and writes down in Moved what went where.
//
// The user's own folder goes by the name it has here, also where somebody else has one of
// the old name. Documents, Desktop and Pictures go where Windows has them. OneDrive may look
// after them on one of the two PCs and not on the other, and the folder that is left under
// the plain name is empty: it was backed up every hour, as a success. What was in the folder
// of somebody else there stays where it was: they may get their account here later.
func (c *Config) TakeOver() {
	here, was := places(), c.Places
	if was == nil {
		was = c.placesThere()
	}
	var now Moves
	for _, name := range placeNames {
		if from := was[name]; from != "" {
			now = append(now, Move{filepath.Clean(from), here[name]})
		}
	}
	now = Moves(nil).then(now)

	for i := range c.Repos {
		r := &c.Repos[i]
		for j, o := range r.Options {
			r.Options[j] = InOption(o, now.of)
		}
		if at := r.Folder(); at != "" && now.of(at) != at {
			r.URL, r.Drive = now.of(at), nil // the drive it is on is this PC's own
		}
		if r.SheetAmiss == SheetHere { // which was there
			r.SheetDue, r.SheetAmiss = true, ""
		}
	}
	for i := range c.Sources {
		s := &c.Sources[i]
		s.RestBack = nil // which was put back on the disk of that PC
		for j, p := range s.Paths {
			s.Paths[j] = now.of(p)
		}
		for j, p := range s.Excludes {
			if filepath.IsAbs(p) { // one folder picked by hand, not a name
				s.Excludes[j] = now.of(p)
			}
		}
	}
	if c.Keys != nil {
		for i := range c.Keys.Items {
			c.Keys.Items[i].Path = now.of(c.Keys.Items[i].Path)
		}
	}
	if c.Settings.MaintenanceKey != "" {
		c.Settings.MaintenanceKey = now.of(c.Settings.MaintenanceKey)
	}
	c.Moved, c.Places = c.Moved.then(now), nil
}

// FollowHome has the folders to back up that are, or are in, one of Spareshelf's own two follow
// those to their new name, and says which did. Somebody may well have the settings and the record
// of every run backed up, and would have had a folder on their list that is not there any more.
func FollowHome() (did []string, err error) {
	var now Moves
	for _, p := range home.Renamed() {
		now = append(now, Move{p[0], p[1]})
	}
	follow := func(c *Config) (did []string) {
		for i := range c.Sources {
			for _, list := range [][]string{c.Sources[i].Paths, c.Sources[i].Excludes} {
				for j, p := range list {
					if filepath.IsAbs(p) && now.of(p) != p {
						list[j] = now.of(p)
						did = append(did, list[j])
					}
				}
			}
		}
		return did
	}
	if len(now) == 0 {
		return nil, nil
	}
	// Settings that need no change are not written anew.
	if c, err := Load(); err != nil || len(follow(c)) == 0 {
		if errors.Is(err, ErrNoConfig) {
			err = nil
		}
		return nil, err
	}
	err = Update(func(c *Config) error {
		did = follow(c)
		c.Moved = c.Moved.then(now) // the backups from before have the old path
		return nil
	})
	return did, err
}

// placesThere is where the PC that these settings are from had those folders, for a copy
// from before that was in it. The user's own is the one with the keys that storage is opened
// with, or else the one that most of what is looked after is in, and the others were in it by
// their plain names, or in OneDrive's folder there.
func (c *Config) placesThere() map[string]string {
	in, home := map[string]int{}, ""
	see := func(path string, weight int) {
		user, rest := profileOf(path)
		if user == "" || rest == "" {
			return
		}
		if in[strings.ToLower(user)] += weight; home == "" || in[strings.ToLower(user)] > in[strings.ToLower(home)] {
			home = user
		}
	}
	const key = 1000
	for _, r := range c.Repos {
		for _, o := range r.Options {
			InOption(o, func(path string) string { see(path, key); return path })
		}
	}
	see(c.Settings.MaintenanceKey, key)
	for _, s := range c.Sources {
		for _, p := range s.Paths {
			see(p, 1)
		}
	}
	if c.Keys != nil {
		for _, it := range c.Keys.Items {
			see(it.Path, 1)
		}
	}
	if home == "" {
		return nil
	}
	was := map[string]string{"home": home, "documents": filepath.Join(home, "Documents"),
		"desktop": filepath.Join(home, "Desktop"), "pictures": filepath.Join(home, "Pictures")}
	for _, s := range c.Sources {
		if !slices.Contains(placeNames[1:], s.ID) {
			continue
		}
		for _, p := range s.Paths {
			if rel, err := filepath.Rel(home, p); err == nil {
				dir, name, in := strings.Cut(rel, string(filepath.Separator))
				if in && strings.HasPrefix(strings.ToLower(dir), "onedrive") && !strings.ContainsRune(name, filepath.Separator) {
					was[s.ID] = p
				}
			}
		}
	}
	return was
}

// pathInOption finds the paths in one of restic's settings for a repository, such
// as the key in "rclone.program=ssh -p23 -i C:/Users/sam/.ssh/key you@host".
var pathInOption = regexp.MustCompile(`"[A-Za-z]:[\\/][^"]*"|[A-Za-z]:[\\/][^\s"']*`)

// InOption is such a setting with every path in it where to says that it is.
func InOption(opt string, to func(path string) string) string {
	return pathInOption.ReplaceAllStringFunc(opt, func(was string) string {
		path := filepath.FromSlash(strings.Trim(was, `"`))
		now := to(path)
		if now == path {
			return was
		}
		if strings.Contains(was, "/") {
			now = filepath.ToSlash(now)
		}
		if strings.Contains(now, " ") {
			now = `"` + now + `"`
		}
		return now
	})
}
