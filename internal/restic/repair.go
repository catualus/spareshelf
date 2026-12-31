package restic

import (
	"context"
	"errors"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Damaged storage is put right in three steps, and none of them touches what is sound.
//
// The files of it that are broken are taken out first, together with their places in restic's
// own lists. What is whole in them restic stores anew. As long as those lists name a piece it
// counts as stored, and is not sent again however often a file is backed up.
//
// Then whatever was in them is stored once more, from wherever there still is a copy. A piece is
// named after what is in it, so every backup that wants it has it back, also the old ones. It
// does not matter how the other storage had divided the file.
//
// What nobody has is taken out of the backups in the end, if somebody says so. A file then has
// the part of it that could be read.

// brokenFile is where a message of restic's names a file of the storage that is not there or
// not what was stored. A piece in one is named with eight digits, and such a file with ten.
var brokenFile = regexp.MustCompile(`\bpack ([0-9a-f]{64})\b|<data/([0-9a-f]{10})[0-9a-f]*>`)

// BrokenIn is the files of the storage that a failure is about, as Stored names them, or only the
// beginning of that.
func BrokenIn(msg string) []string {
	var out []string
	for _, m := range brokenFile.FindAllStringSubmatch(msg, -1) {
		if id := m[1] + m[2]; !slices.ContainsFunc(out, func(o string) bool { return strings.HasPrefix(o, id) }) {
			out = append(out, id)
		}
	}
	return out
}

// Stored is the names of all files that the storage has with data in them.
func (r *Repo) Stored(ctx context.Context) ([]string, error) {
	out, err := r.output(ctx, "list", "packs", "--no-lock")
	if err != nil {
		return nil, err
	}
	return strings.Fields(string(out)), nil
}

// packsPerCommand is how many broken files are taken out at once. restic puts a copy of each on
// this PC first.
const packsPerCommand = 20

// listed is which of these files restic has on its lists, and whole whether all of the lists can
// be read.
func (r *Repo) listed(ctx context.Context, files []string) (in []string, whole bool, err error) {
	lists, err := r.output(ctx, "list", "index", "--no-lock")
	if err != nil {
		return nil, false, err
	}
	on := map[string]bool{}
	whole = true
	for _, id := range strings.Fields(string(lists)) {
		list, err := r.output(ctx, "cat", "index", id, "--no-lock")
		if err != nil {
			if ctx.Err() != nil || !Unsound(err.Error()) {
				return nil, false, err
			}
			whole = false
			continue
		}
		for _, f := range files {
			on[f] = on[f] || strings.Contains(string(list), f)
		}
	}
	return slices.DeleteFunc(slices.Clone(files), func(f string) bool { return !on[f] }), whole, nil
}

// Relist has restic make its lists anew from what is there: with files on them that had been away
// for a while, and without those that are gone.
//
// It reads the ones in the storage for that. This PC has copies of them, which restic takes
// otherwise, and those are sound where the storage's own is damaged. It went on like that then.
func (r *Repo) Relist(ctx context.Context, emit func(Event)) error {
	return r.run(ctx, KindCheck, emit, "repair", "index", "--no-cache")
}

// TakeOut takes broken files out of the storage, but for what is whole in them, and whatever is
// not there out of restic's lists. scratch is an empty folder, which restic has a copy of each
// file in meanwhile. It needs a storage that lets things be deleted.
//
// What restic keeps of a broken file goes by its lists. With one of them damaged it does not even
// begin, and of a file that is on none it keeps nothing and deletes it all the same, sound or not.
// Such a file has been away, or its list has gone. So the lists are made anew before, but only
// then: that drops a file that has been cut short, before what is left of it was kept. And what is
// on no list after that stays where it is, and does no harm there.
func (r *Repo) TakeOut(ctx context.Context, broken []string, scratch string, emit func(Event)) error {
	in := *r
	in.dir = scratch
	if len(broken) > 0 {
		on, whole, err := r.listed(ctx, broken)
		if err != nil {
			return err
		}
		if !whole || len(on) < len(broken) {
			if err := r.Relist(ctx, emit); err != nil {
				return err
			}
			if on, _, err = r.listed(ctx, broken); err != nil {
				return err
			}
		}
		broken = on
	}
	for some := range slices.Chunk(broken, packsPerCommand) {
		if err := in.run(ctx, KindCheck, emit, append([]string{"repair", "packs"}, some...)...); err != nil {
			return err
		}
		left, err := os.ReadDir(scratch)
		if err != nil {
			return err
		}
		for _, f := range left {
			if strings.HasPrefix(f.Name(), "pack-") {
				_ = os.Remove(scratch + string(os.PathSeparator) + f.Name())
			}
		}
	}
	return r.Relist(ctx, emit)
}

// Gap is what is missing from one backup.
type Gap struct {
	Snapshot string // the beginning of its ID
	// Files are those that are not whole, and Folders those that nobody knows any more what was
	// in them, both as the backup calls them. What is in a folder that several backups have in
	// common is named with only one of them, so the others can have neither.
	Files, Folders []string
	// Nothing of it can be read, so that it is a backup of nothing.
	Nothing bool
}

var (
	gapIn = regexp.MustCompile(`^snapshot ([0-9a-f]{8,64}) of `)
	gapAt = regexp.MustCompile(`^  (\w+) ("(?:[^"\\]|\\.)*"): (.*)$`)
)

// Gaps is what is missing from these backups, or given none from all, by restic's lists. It is
// asked for as if everything that is not whole were to be taken out of them, and nothing is.
func (r *Repo) Gaps(ctx context.Context, ids ...string) ([]Gap, error) {
	out, err := r.output(ctx, append([]string{"repair", "snapshots", "--dry-run", "--no-lock"}, ids...)...)
	if err != nil {
		return nil, err
	}
	return gapsIn(string(out))
}

func gapsIn(said string) ([]Gap, error) {
	var all []Gap
	whole := map[string]bool{}
	for line := range strings.Lines(said) {
		line = strings.TrimRight(line, "\r\n")
		if m := gapIn.FindStringSubmatch(line); m != nil {
			all = append(all, Gap{Snapshot: m[1]})
			whole[m[1]] = true
			continue
		}
		if len(all) > 0 && strings.HasPrefix(line, "would ") && !strings.HasPrefix(line, "would modify") {
			whole[all[len(all)-1].Snapshot] = false // it would be saved without something, or deleted
			continue
		}
		m := gapAt.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		path, err := strconv.Unquote(m[2])
		if err != nil || len(all) == 0 {
			return nil, errors.New("restic says in an unknown way what is missing: " + line)
		}
		g := &all[len(all)-1]
		switch {
		case m[1] == "file":
			g.Files = append(g.Files, path)
		case path == "/":
			g.Nothing = true
		default:
			g.Folders = append(g.Folders, path)
		}
	}
	return slices.DeleteFunc(all, func(g Gap) bool {
		return whole[g.Snapshot] && !g.Nothing && len(g.Files)+len(g.Folders) == 0
	}), nil
}

// KeepReadable takes out of these backups what is missing from them, so that a file is as long as
// the part of it that there is. Each gets another ID, and has the one that it had as Original.
// One of which nothing can be read goes. The others are marked with PartlyTag, unless it is cut off
// before that: then MarkPartly has to be called with the same IDs, once the storage is there again.
func (r *Repo) KeepReadable(ctx context.Context, ids []string) (err error) {
	if len(ids) == 0 {
		return errors.New("repair: no snapshots given") // restic would take all of them
	}
	args := []string{"repair", "snapshots", "--forget"}
	for some := range slices.Chunk(ids, perCommand(args)) {
		if err = r.runJSON(ctx, nil, slices.Concat(args, some)...); err != nil {
			break
		}
	}
	// What was changed by then is changed for good, also when somebody has cancelled the rest.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Minute)
	defer cancel()
	return errors.Join(err, r.MarkPartly(ctx, ids))
}

// PartlyTag marks a backup that something was taken out of because it could not be read. It looks
// like any other, and is not to stand in for one that has everything. Backups have it from when
// Spareshelf was called FileSync, so it stays as it is.
const PartlyTag = "filesync-partly"

// Partly reports whether this is such a one.
func (s Snapshot) Partly() bool { return slices.Contains(s.Tags, PartlyTag) }

// MarkPartly marks the backups that KeepReadable has made of these.
func (r *Repo) MarkPartly(ctx context.Context, of []string) error {
	after, err := r.Snapshots(ctx)
	if err != nil {
		return err
	}
	var ids []string
	for _, s := range after {
		if s.Original != "" && !s.Partly() && slices.Contains(of, s.Original) {
			ids = append(ids, s.ID)
		}
	}
	args := []string{"tag", "--add", PartlyTag}
	for some := range slices.Chunk(ids, perCommand(args)) {
		if err := r.runJSON(ctx, nil, slices.Concat(args, some)...); err != nil {
			return err
		}
	}
	return nil
}
