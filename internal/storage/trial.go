package storage

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/remote"
	"github.com/catualus/spareshelf/internal/restic"
)

// Finding is something about a login that whoever gives it away has to know.
type Finding struct {
	// Stops says that nobody is invited while it is so.
	Stops bool   `json:"stops"`
	What  string `json:"what"`
	// Do is what to change, where something can be done about it.
	Do string `json:"do,omitempty"`
}

// Trial is what came of signing in with a login that is meant for somebody else,
// and looking how far it reaches.
type Trial struct {
	Repo config.Repo
	// Free and Total are the room that this login is told it has, zero where the
	// storage does not say.
	Free, Total int64
	Findings    []Finding
}

// Passed reports whether the login can be given away.
func (t *Trial) Passed() bool {
	return !slices.ContainsFunc(t.Findings, func(f Finding) bool { return f.Stops })
}

func (t *Trial) stop(what, do string) {
	t.Findings = append(t.Findings, Finding{Stops: true, What: what, Do: do})
}
func (t *Trial) note(what, do string) {
	if f := (Finding{What: what, Do: do}); !slices.Contains(t.Findings, f) {
		t.Findings = append(t.Findings, f)
	}
}

// Own is a repository of the owner's, by the name they know it by.
type Own struct {
	Name string
	*restic.Repo
}

// Theirs is a space that somebody was given before, by who that is. The login in it is what
// they were given for it, and is empty where nobody here knows that any more.
type Theirs struct {
	Name string
	Given
}

// Try signs in as somebody else will, and finds out what they would get: a place
// to keep things in, and nothing besides. mine are the owner's own repositories and
// others the spaces that were given away before, none of which may be within its
// reach. limit is how much room it is to be.
//
// On a server and on a NAS, what somebody else has shows on the way from the top to where
// this login ends up. That this place is itself in what they have shows only from theirs. A
// key can open a bucket that it is told nothing of, and so can the key that somebody was given
// before.
//
// Storage that looks as if it kept people apart does not always. The manual of
// one well-known NAS says so of its own SFTP.
//
// Whatever could not be found out is in the findings as well: to somebody who reads
// that all is well, it would be the same as having been looked for in vain.
//
// An error is a login that could not be tried.
func (d Draft) Try(ctx context.Context, limit int64, mine []Own, others ...Theirs) (Trial, error) {
	d.Passed = true // it is tried the way it will be used
	r, err := d.Repo()
	if err != nil {
		return Trial{}, err
	}
	t := Trial{Repo: r}
	repo := d.open("", r, NobodysPassword)
	switch d.Kind {
	case KindHetzner, KindSFTP:
		err = t.server(ctx, d.Kind == KindHetzner, repo, mine, others)
	case KindS3:
		err = t.bucket(ctx, repo, mine, others)
	default:
		folder := r.Folder()
		if !strings.HasPrefix(folder, `\\`) {
			return Trial{}, wrong("path", "A drive has no logins, so nobody can be given a part of it.")
		}
		err = t.share(ctx, filepath.VolumeName, folder, mine, others)
	}
	if err != nil {
		return Trial{}, d.explain(r, err)
	}
	if t.Total > 0 && t.Free < limit {
		t.note(fmt.Sprintf("There is room for %s there now, and you are giving them %s.", restic.Size(t.Free), restic.Size(limit)),
			"They can store less until you make room.")
	}
	return t, nil
}

const (
	shutIn = "Lock this login into a folder of its own on the server. The steps above say how."
	ownDir = "Make them a folder of their own with nothing in it."
)

// server tries a login on a server. box is a Storage Box, whose server is
// Hetzner's and not the owner's: what else it does for people is Hetzner's to say,
// and leads nowhere of the owner's.
func (t *Trial) server(ctx context.Context, box bool, repo *restic.Repo, mine []Own, others []Theirs) error {
	at, err := sshTo(repo)
	if err != nil {
		return err
	}
	if box && !strings.Contains(at.user, "-sub") {
		t.stop("This is the main login of the Storage Box. It opens everything in the box, and your own backups with it.",
			"Make a sub-account at Hetzner and type its user name here. It ends in -sub and a number.")
		return nil
	}
	host, _, user, err := at.Settled(ctx)
	if err != nil {
		return err
	}
	// What the owner has on servers. One server can go by several names, so none of
	// them is taken for another one than this.
	var own []onSSH
	var unknown []string // the storages of which nobody here knows where on a server they are
	for _, m := range mine {
		switch config.BackendOf(m.URL) {
		case "sftp":
		case "local", "s3":
			continue
		default: // a program of its own reaches it
			unknown = append(unknown, m.Name)
			continue
		}
		o, err := sshTo(m.Repo)
		if err != nil && !path.IsAbs(o.dir) {
			unknown = append(unknown, m.Name)
			continue
		}
		if h, _, u, err := o.Settled(ctx); err == nil && strings.EqualFold(h, host) && u == user {
			t.stop("This is your own login for that server, and your backups are behind it.",
				"Make a login that is only for them.")
			return nil
		}
		o.name = m.Name
		own = append(own, o)
	}

	files, err := at.Files(ctx)
	if err != nil {
		return err
	}
	defer files.Close()
	start, err := files.Start(ctx)
	if err != nil {
		return err
	}
	dir := at.dir
	if !path.IsAbs(dir) {
		dir = path.Join(start, dir)
	}
	lock := shutIn
	if box {
		lock = "At Hetzner, give the sub-account a base directory of its own, one that nothing else is in."
	}
	if err := t.lookAround(ctx, files, start, dir, lock); err != nil {
		return err
	}
	lost, err := t.lookForMine(ctx, files, own, lock)
	if err != nil {
		return err
	}
	if unknown = append(unknown, lost...); len(unknown) > 0 {
		t.note(fmt.Sprintf("Spareshelf could not find out where on a server your backups in %s are. That this login does not "+
			"get to them goes by what it can see there.", quoted(unknown)), "")
	}
	if !box {
		if err := t.otherUses(ctx, at); err != nil {
			return err
		}
	}
	if err := t.somebodys(ctx, files.In(dir), others); err != nil {
		return err
	}
	_, err = files.Stat(ctx, dir)
	fresh := errors.Is(err, fs.ErrNotExist)
	where := ""
	if !box {
		where = "Where a login is locked in, the top of what it sees often belongs to the server. If there is a folder " +
			"in it that they may write in, type that one, such as data/spareshelf."
	}
	stored, err := t.tryStoring(ctx, files.In(dir), where)
	if err != nil {
		return err
	}
	if t.Passed() {
		if err := t.insideLogin(ctx, at, dir, others); err != nil {
			return err
		}
		way := onTheWay(strings.Trim(dir, "/"), func(at string) remote.Folder { return files.In("/" + at) })
		if err := t.binned(ctx, stored, way, "this login", "Switch the bin off for their folder, or have it emptied every few days."); err != nil {
			return err
		}
	}
	if free, total, err := files.Space(ctx, dir); err == nil {
		t.Free, t.Total = free, total
	} else if free, total, err := files.Space(ctx, start); err == nil {
		t.Free, t.Total = free, total
	}
	if fresh {
		_ = files.Rmdir(ctx, dir)
	}
	return nil
}

// Folders that storage makes among everybody's own, besides its recycle bins. They are nobody's
// while there is no file in them, and the last has only what Windows writes down for itself.
var kept = []string{"lost+found", "@eaDir", "@Recently-Snapshot", ".@__thumb", "$RECYCLE.BIN", ofWindows}

const ofWindows = "System Volume Information"

// isBin reports whether a folder of that name is where storage keeps what is deleted over the
// network, which is one for all that is shared under one name. In that of Windows is only what
// somebody deletes at that PC.
func isBin(name string) bool {
	name = strings.ToLower(name)
	return strings.HasPrefix(name, ".trash") || slices.Contains([]string{"#recycle", "@recycle", ".recycle", ".recycle.bin"}, name)
}

// Where storage keeps what a folder held before. Most of them are in no list, and
// open for whoever knows the name.
var snapshots = []string{".zfs/snapshot", "#snapshot", ".snapshot", ".snapshots"}

// states is how many older states of a folder are looked into, from the first to
// the last. There can be a thousand.
const states = 20

// The hidden files that a login's own folder has from the start, on one system or
// another, and what is in its .ssh.
var (
	settingsOfALogin = []string{".bash_logout", ".bash_profile", ".bashrc", ".cshrc", ".hushlogin", ".kshrc", ".login",
		".login_conf", ".mail_aliases", ".mailrc", ".mkshrc", ".profile", ".rhosts", ".sh_history", ".shrc", ".zshrc"}
	signInFiles = []string{"authorized_keys", "authorized_keys2", "known_hosts"}
)

// testFile is what the file begins with that a try stores and deletes. Storage may
// keep it all the same, as an older version or in its recycle bin, where it can have
// another name: "Copy #1 of" it.
const testFile = "spareshelf-test-"

// ours reports whether a file is one that Spareshelf, or Windows, leaves by the way. The first
// that is asked for is what a try stored while Spareshelf was called FileSync.
func ours(name string) bool {
	return strings.Contains(name, "filesync-test-") || strings.Contains(name, testFile) || name == TermsFile || strings.EqualFold(name, "desktop.ini")
}

func somebodys(name string) bool { return !ours(name) }

// holds reports whether there is somebody's file below a folder that the storage
// made itself. One with folders in folders without end is somebody's too.
func holds(ctx context.Context, f remote.Folder, dir string) (bool, error) {
	found, err := has(ctx, f, dir, somebodys)
	if errors.Is(err, errTooMany) {
		return true, nil
	}
	return found, err
}

// has reports whether there is a file below such a folder that is meant. It looks into
// a few folders for that, and fails with errTooMany where there are more.
func has(ctx context.Context, f remote.Folder, dir string, meant func(name string) bool) (bool, error) {
	todo := []string{dir}
	for looks := 0; len(todo) > 0 && dir != ofWindows; looks++ {
		if looks == 50 {
			return false, errTooMany
		}
		at := todo[len(todo)-1]
		todo = todo[:len(todo)-1]
		in, err := f.List(ctx, at)
		if err := refusal(err); err != nil {
			return false, err
		}
		for _, e := range in {
			switch {
			case e.Dir:
				todo = append(todo, path.Join(at, e.Name))
			case meant(e.Name):
				return true, nil
			}
		}
	}
	return false, nil
}

// What to say of a place that was a space when Spareshelf was called FileSync, and was taken back.
// The note about it stays there, and with it the place can be given away once more.
const (
	wasGiven = "This place was given away before, in the folder " + folderBefore + "."
	typeIt   = "To give it away again, type " + folderBefore + " as the folder."
)

// givenBefore reports whether there is such a folder in f, with that note and nothing else.
func givenBefore(ctx context.Context, f remote.Folder) bool {
	in, err := f.List(ctx, folderBefore)
	return err == nil && len(in) == 1 && in[0].Name == TermsFile
}

// lookAround lists every folder on the way from the top of the server to where a
// login starts and to where its backups would go, and finds what there is in them
// besides that way.
func (t *Trial) lookAround(ctx context.Context, files *remote.SFTP, start, dir, lock string) error {
	var levels []string
	way := map[string][]string{} // what is theirs in each of them
	for _, to := range []string{dir, start} {
		for at := to; ; at = path.Dir(at) {
			if !slices.Contains(levels, at) {
				levels = append(levels, at)
			}
			up := path.Dir(at)
			if up == at {
				break
			}
			way[up] = append(way[up], path.Base(at))
		}
	}
	home := func(at string) bool {
		return at == start || strings.HasPrefix(at, strings.TrimSuffix(start, "/")+"/")
	}
	// What the login has no list of, and which hidden files are not of the kind that
	// every login has.
	var shut, hidden []string
	list := func(at string) ([]remote.Entry, error) {
		in, err := files.List(ctx, at)
		if err == nil || errors.Is(err, fs.ErrNotExist) {
			return in, nil
		}
		if !slices.Contains(shut, at) {
			shut = append(shut, at)
		}
		return nil, refusal(err)
	}
	// What there is besides in a folder, or in a snapshot of it.
	others := func(at, of string) ([]string, error) {
		in, err := list(at)
		if err != nil {
			return nil, err
		}
		var out []string
		for _, e := range in {
			switch {
			case slices.Contains(way[of], e.Name), of == dir && e.Name == TermsFile:
				continue
			case slices.Contains(kept, e.Name), isBin(e.Name):
				if found, err := holds(ctx, files.In(at), e.Name); err != nil {
					return nil, err
				} else if !found {
					continue
				}
			case home(of) && of != dir && strings.HasPrefix(e.Name, "."):
				own := slices.Contains(settingsOfALogin, e.Name) ||
					slices.ContainsFunc(snapshots, func(s string) bool { return strings.HasPrefix(s+"/", e.Name+"/") })
				if e.Name == ".ssh" {
					in, err := list(path.Join(at, e.Name))
					if err != nil {
						return nil, err
					}
					own = !slices.ContainsFunc(in, func(e remote.Entry) bool { return !slices.Contains(signInFiles, e.Name) })
				}
				if !own && !slices.Contains(hidden, e.Name) {
					hidden = append(hidden, e.Name)
				}
				continue
			}
			out = append(out, e.Name)
		}
		return out, nil
	}
	outside := false
	for _, level := range levels {
		found, err := others(level, level)
		if err != nil {
			return err
		}
		switch {
		case len(found) == 0:
		case level == dir && slices.Contains(found, "config") && slices.Contains(found, "keys"):
			t.stop(fmt.Sprintf("There are backups in %s already.", level), "Use a folder that nobody has used yet.")
		case level == dir:
			t.stop(fmt.Sprintf("There is something in %s already: %s.", level, names(found)), ownDir)
		case dir == path.Join(level, defaultFolder) && slices.Equal(found, []string{folderBefore}) && givenBefore(ctx, files.In(level)):
			t.stop(wasGiven, typeIt)
		case home(level):
			t.stop(fmt.Sprintf("There is something in %s already: %s.", level, names(found)),
				ownDir+" If one of these is meant to be theirs, type that one as the folder, such as "+
					strings.TrimPrefix(path.Join(level, found[0], defaultFolder), "/")+".")
		case !outside: // once is enough, and the first is the nearest to home
			outside = true
			t.stop(fmt.Sprintf("This login gets out of its folder. In %s it sees %s.", level, names(found)), lock)
		}
		for _, name := range snapshots {
			at := path.Join(level, name)
			all, err := files.List(ctx, at)
			if err != nil {
				if err := refusal(err); err != nil {
					return err
				}
				continue
			}
			older := false
			for _, one := range some(all, states) {
				found, err := others(path.Join(at, one.Name), level)
				if err != nil {
					return err
				}
				if len(found) > 0 {
					older = true
					t.stop(fmt.Sprintf("Older states of the storage open with this login too. In %s there is %s.",
						path.Join(at, one.Name), names(found)),
						"Hide the snapshots of this folder on the server, or use a folder that is in none of them.")
					break
				}
			}
			if !older && len(all) > states {
				t.note(fmt.Sprintf("There are %d older states of the storage in %s. Spareshelf looked into %d of them, and "+
					"nothing of anybody's is in those.", len(all), at, states), "")
			}
		}
	}
	if len(hidden) > 0 {
		t.note(fmt.Sprintf("There are hidden files where this login begins: %s.", names(hidden)),
			"As a rule they are the login's own. If one of them is yours, take it away first.")
	}
	if len(shut) > 0 {
		t.note(fmt.Sprintf("This login gets no list of what is in %s. Spareshelf looked in there for your backups, and cannot "+
			"tell what else would open for somebody who knows its name.", names(shut)),
			"Keep files of your own in there closed to other users.")
	}
	return nil
}

// lookForMine looks for the owner's own repositories by their addresses. A folder
// that no list has in it can still open. lost are those of which even the owner's
// own login could not say where they are.
func (t *Trial) lookForMine(ctx context.Context, files *remote.SFTP, own []onSSH, lock string) (lost []string, err error) {
	begins := map[string]string{} // where the owner's logins begin, "" for one that did not work
	for _, o := range own {
		dir := o.dir
		if !path.IsAbs(dir) {
			// Only the server knows, and it says so to nobody else.
			who := strings.Join(o.Args, " ")
			start, asked := begins[who]
			if !asked {
				s, err := o.Files(ctx)
				if err == nil {
					start, err = s.Start(ctx)
					s.Close()
				}
				if ctx.Err() != nil {
					return nil, context.Cause(ctx)
				}
				if err != nil {
					start = ""
					log.Printf("storage: where %s is on its server could not be found out: %v", o.name, err)
				}
				begins[who] = start
			}
			if start == "" {
				lost = append(lost, o.name)
				continue
			}
			dir = path.Join(start, dir)
		}
		_, err := files.Stat(ctx, path.Join(dir, "config"))
		if err == nil {
			t.stop(fmt.Sprintf("This login gets to your own backups, in %s.", dir), lock)
		} else if err := refusal(err); err != nil {
			return nil, err
		}
	}
	return lost, nil
}

// otherUses finds out what a server does for a login besides keeping its files.
func (t *Trial) otherUses(ctx context.Context, at onSSH) error {
	var programs, tunnel bool
	var one, two error
	var wg sync.WaitGroup
	wg.Go(func() { programs, one = at.Shell(ctx) })
	wg.Go(func() { tunnel, two = at.Tunnel(ctx, "127.0.0.1", at.port) })
	wg.Wait()
	if err := errors.Join(one, two); err != nil {
		return err
	}
	if programs {
		t.stop("This login can run programs on your server, and not only store files.",
			"Set ForceCommand internal-sftp for it. The steps above say where.")
	}
	if tunnel {
		t.stop("Your server passes this login's connections on. They could reach everything in your network that the "+
			"server reaches.", "Set DisableForwarding yes for it. The steps above say where.")
	}
	return nil
}

// somebodys finds out whether a place is one that somebody has by another address: two
// logins can lead to the same folder. Until they have moved in there is nothing in it but the
// note that it was given to them.
func (t *Trial) somebodys(ctx context.Context, f remote.Folder, others []Theirs) error {
	says, err := readTerms(ctx, f)
	if err != nil || says == nil || says.ID == "" {
		return err
	}
	for _, o := range others {
		switch {
		case o.Terms.ID != says.ID || Same(config.Repo{URL: o.URL}, t.Repo):
		case says.TakenBack:
			t.stop(fmt.Sprintf("This is the folder that %s had, and the login you made for them may still open it.", o.Name),
				fmt.Sprintf("Delete that login where you made it, and take %s's space off the list under “Spaces you gave”. Then test "+
					"this one again.", o.Name))
		default:
			t.stop(fmt.Sprintf("This is the folder that %s has already, by another address.", o.Name), ownDir)
		}
	}
	return nil
}

// inside finds out whether somebody who has a space already gets to this folder as well, since
// it is in theirs. That does not show from in there, where the folder that a login is locked
// into looks like the top of everything. So a file is put there for a moment, and seenBy looks
// for it wherever one of them gets.
func (t *Trial) inside(ctx context.Context, f remote.Folder, others []Theirs, seenBy func(ctx context.Context, o Theirs, name string) (bool, error)) error {
	if len(others) == 0 {
		return nil
	}
	name := testName()
	defer func() { // even if somebody tires of waiting
		soon, late := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		defer late()
		_ = f.Remove(soon, name)
	}()
	if err := f.Write(ctx, name, []byte("Spareshelf looks for this file and deletes it again.\n")); err != nil {
		return err
	}
	found := make([]Finding, len(others))
	err := each(ctx, len(others), func(ctx context.Context, i int) {
		o := others[i]
		switch in, err := seenBy(ctx, o, name); {
		case in:
			found[i] = Finding{Stops: true, What: fmt.Sprintf("This folder is inside the one that %s's login opens, so %s could delete "+
				"what is in it.", o.Name, o.Name), Do: fmt.Sprintf("Make them a folder beside that one, and not in it. If %s doesn't need "+
				"that login any more, you can also delete it where you made it.", o.Name)}
		case err != nil && !(o.Ending && restic.Refused(err.Error())): // which is how that ought to end
			found[i] = Finding{What: fmt.Sprintf("Spareshelf could not find out whether this folder is inside the one %s has.", o.Name),
				Do: fmt.Sprintf("If it is, %s could delete what is in it. Keep the folders beside each other.", o.Name)}
		}
	})
	t.Findings = append(t.Findings, slices.DeleteFunc(found, func(f Finding) bool { return f.What == "" })...)
	return err
}

// insideLogin is inside for a folder on a server, where each of them has a login to look with.
func (t *Trial) insideLogin(ctx context.Context, at onSSH, dir string, others []Theirs) error {
	near := slices.DeleteFunc(slices.Clone(others), func(o Theirs) bool {
		if config.BackendOf(o.URL) != "sftp" || Same(config.Repo{URL: o.URL}, t.Repo) {
			return true
		}
		has, err := sshTo(&restic.Repo{URL: o.URL})
		return err != nil || !sameServer(at, has)
	})
	if len(near) == 0 {
		return nil
	}
	// A session of its own, that is still there to delete the file when ctx has ended.
	still, done := context.WithCancel(context.WithoutCancel(ctx))
	defer done()
	files, err := at.Files(still)
	if err != nil {
		return err
	}
	defer files.Close()
	return t.inside(ctx, files.In(dir), near, func(ctx context.Context, o Theirs, name string) (bool, error) {
		r, err := o.Login.Repo()
		if err != nil {
			return false, err
		}
		has, err := sshTo(o.Login.open("", r, NobodysPassword))
		if err != nil {
			return false, err
		}
		theirs, err := has.Files(ctx)
		if err != nil {
			return false, err
		}
		defer theirs.Close()
		start, err := theirs.Start(ctx)
		if err != nil {
			return false, err
		}
		return sees(ctx, theirs.In("/"), name, func(err error) bool { return refusal(err) == nil }, start, "/")
	})
}

// insideShare is inside for a folder on a NAS. What is shared there by one name can lie in
// what is shared by another, and this PC gets into both. It looks with the owner's login and
// not with theirs, so where it is not let in, that says nothing about them. shared is as for
// share.
func (t *Trial) insideShare(ctx context.Context, shared func(folder string) string, folder string, others []Theirs) error {
	near := slices.DeleteFunc(slices.Clone(others), func(o Theirs) bool {
		at := config.Repo{URL: o.URL}
		return Same(at, t.Repo) || !strings.EqualFold(computerOf(at.Folder()), computerOf(folder))
	})
	return t.inside(ctx, remote.Here(folder), near, func(ctx context.Context, o Theirs, name string) (bool, error) {
		return sees(ctx, remote.Here(shared(config.Repo{URL: o.URL}.Folder())), name, notThere, "")
	})
}

// computerOf is the computer in the network that shares a folder, by the name that it goes by
// in the folder's address. There is none for what is not such a folder.
func computerOf(folder string) string {
	name, _, _ := strings.Cut(strings.TrimPrefix(folder, `\\`), `\`)
	return name
}

// sameServer reports whether two logins are for one server, as far as their addresses tell.
// Each sub-account of a Storage Box has an address of its own.
func sameServer(a, b onSSH) bool {
	plain := func(host string) string {
		host = strings.ToLower(host)
		if account, ok := strings.CutSuffix(host, boxHost); ok {
			host, _, _ = strings.Cut(account, "-sub")
		}
		return host
	}
	return plain(a.host) == plain(b.host)
}

// mostFolders is how many folders of somebody's are looked into. The one of somebody else is
// near the top as a rule, and what comes after so many are files of their own.
const mostFolders = 200

// sees reports whether a file of a name is in some folders, or anywhere below them. closed
// reports whether an error says that nobody gets into a folder. It does not look among what
// restic keeps, nor among what storage keeps by itself: nobody makes a folder for somebody
// else in there.
func sees(ctx context.Context, f remote.Folder, name string, closed func(error) bool, from ...string) (bool, error) {
	seen := map[string]bool{}
	for todo := from; len(todo) > 0; todo = todo[1:] {
		dir := todo[0]
		if seen[dir] {
			continue
		}
		if len(seen) == mostFolders {
			return false, errTooMany
		}
		seen[dir] = true
		in, err := f.List(ctx, dir)
		if err := cmp.Or(context.Cause(ctx), err); err != nil && !closed(err) {
			return false, err
		}
		backups := slices.ContainsFunc(in, func(e remote.Entry) bool { return e.Name == "keys" && e.Dir })
		for _, e := range in {
			switch {
			case e.Name == name:
				return true, nil
			case e.Dir && !byItself(e.Name) && !(backups && slices.Contains(ofBackups, e.Name)):
				todo = append(todo, path.Join(dir, e.Name))
			}
		}
	}
	return false, nil
}

var errTooMany = errors.New("there are too many folders to look into")

// testName is a name that no file has yet. Replaceable, because a recycle bin in a test has to
// have it before.
var testName = func() string {
	var id [8]byte
	rand.Read(id[:])
	return testFile + hex.EncodeToString(id[:])
}

// tryStoring writes a file, reads it back and deletes it, and returns what it was called. where
// is what may help when that is refused.
func (t *Trial) tryStoring(ctx context.Context, f remote.Folder, where string) (name string, err error) {
	name = testName()
	data := make([]byte, 64<<10)
	rand.Read(data)
	err = f.Mkdir(ctx, "")
	if err == nil {
		err = f.Write(ctx, name, data)
	}
	if err != nil {
		if lost := refusal(err); lost != nil {
			return name, lost
		}
		_ = f.Remove(ctx, name) // it may have got half way
		t.stop(fmt.Sprintf("Nothing can be stored with this login: %v.", plain(err)), where)
		return name, nil
	}
	got, err := f.Read(ctx, name, int64(len(data)))
	if err := refusal(err); err != nil {
		return name, err
	}
	if err != nil || !bytes.Equal(got, data) {
		t.stop("What is stored with this login does not come back as it was.", "Let it read in that folder as well as write.")
	}
	if err := f.Remove(ctx, name); err != nil {
		if lost := refusal(err); lost != nil {
			return name, lost
		}
		t.stop(fmt.Sprintf("This login cannot delete what it stored: %v.", plain(err)),
			"Let it delete in that folder. Without that, old backups never make room for new ones. Then delete "+
				name+" there yourself.")
	}
	return name, nil
}

// forGone is what comes of a cleanup of theirs where storage keeps what was deleted.
const forGone = "Old backups that their Spareshelf deletes stay there as well, and it takes them for gone."

// binned finds out whether what is deleted goes to a recycle bin, by what became of the file
// that was stored for a moment. way is the folders that it was in, whose the login that this
// looks with, and off how to change it.
func (t *Trial) binned(ctx context.Context, stored string, way []remote.Folder, whose, off string) error {
	found, shut, err := inBin(ctx, way, func(name string) bool { return strings.Contains(name, stored) })
	const until = "takes up room until somebody empties it. " + forGone
	switch {
	case found:
		t.note("What is deleted there goes to a recycle bin, and "+until, off)
	case shut:
		t.note(fmt.Sprintf("There is a recycle bin there that %s does not open. If it is switched on, what is deleted goes to it, and %s", whose, until), off)
	}
	return err
}

// Beyond finds out what a login opens besides the space that it is for, once somebody lives
// there: a key that is typed in later is in the next invitation like the first one. Where a
// login goes on a server is settled by its address, and that was tried when it was given.
func (d Draft) Beyond(ctx context.Context, mine []Own, others ...Theirs) (Trial, error) {
	d.Passed = true
	r, err := d.Repo()
	t := Trial{Repo: r}
	if err != nil || d.Kind != KindS3 {
		return t, err
	}
	at, err := s3To(d.open("", r, NobodysPassword))
	if err != nil {
		return t, err
	}
	if known, unknown, yours := t.doors(at, mine, others); !yours {
		err = t.elsewhere(ctx, at, known, unknown)
	}
	if err != nil {
		return t, d.explain(r, err)
	}
	return t, nil
}

// OpenTo finds out who gets into the bucket that a draft is for with a key they were given
// for another one. At the time there may have been only theirs, and nothing that showed that
// the key opens every bucket there will ever be.
func (d Draft) OpenTo(ctx context.Context, others ...Theirs) ([]Finding, error) {
	r, err := d.Repo()
	if err != nil || d.Kind != KindS3 {
		return nil, err
	}
	at, err := s3To(d.open("", r, NobodysPassword))
	if err != nil {
		return nil, err
	}
	found, err := openTo(ctx, at, others)
	if err != nil {
		return nil, d.explain(r, err)
	}
	return found, nil
}

func openTo(ctx context.Context, at onS3, others []Theirs) ([]Finding, error) {
	found := make([]Finding, len(others))
	err := each(ctx, len(others), func(ctx context.Context, i int) {
		o, name := others[i], others[i].Name
		if config.BackendOf(o.URL) != "s3" {
			return
		}
		r, err := o.Login.Repo()
		if err != nil { // there is nothing to ask with
			theirs, _ := s3To(&restic.Repo{URL: o.URL}) // which has the address without a key too
			if provider(theirs.Endpoint) != provider(at.Endpoint) || theirs.same(at) {
				return
			}
			do := "Type it again under “Spaces you gave”, and then try this again."
			if o.Ending {
				do = fmt.Sprintf("%s's space was taken back. If that key is still there, delete it at your provider.", name)
			}
			found[i] = Finding{What: fmt.Sprintf("This PC doesn't have %s's key, so Spareshelf could not find out whether that opens this "+
				"bucket too.", name), Do: do}
			return
		}
		has, err := s3To(o.Login.open("", r, NobodysPassword))
		if err != nil || has.Key == at.Key && has.same(at) {
			return
		}
		theirs := (&remote.S3{Endpoint: at.Endpoint, Region: at.Region, Key: has.Key, Secret: has.Secret}).Anywhere()
		var opens bool
		var why error
		for _, dir := range []string{"", at.dir} { // a key can be for one folder of a bucket
			_, err := theirs.List(ctx, at.bucket, dir)
			yes, unclear := answered(err)
			opens, why = opens || yes, cmp.Or(why, unclear)
		}
		switch {
		case opens:
			found[i] = Finding{Stops: true, What: fmt.Sprintf("%s's key opens this bucket too, so %s could delete what is in it.", name, name),
				Do: fmt.Sprintf("If %s doesn't need that key any more, delete it at your provider. Otherwise give them one that opens "+
					"only their own bucket.", name)}
		case why != nil && provider(has.Endpoint) == provider(at.Endpoint): // any other does not even know the key
			found[i] = Finding{Stops: true, What: fmt.Sprintf("Spareshelf could not find out whether %s's key opens this bucket too: %s.",
				name, plain(why)), Do: "Try again in a while. If it stays like this, look at your provider what that key may open."}
		}
	})
	return slices.DeleteFunc(found, func(f Finding) bool { return f.What == "" }), err
}

// doors are the buckets of the owner's own backups and of the spaces of others, as a key for
// somebody else gets there. unknown are the storages that this kind of key may open, and that
// cannot be asked. yours is that it is the owner's own key, and then there is nothing more to
// find out.
func (t *Trial) doors(at onS3, mine []Own, others []Theirs) (known []door, unknown []string, yours bool) {
	all := slices.Clone(mine)
	for _, o := range others {
		if config.BackendOf(o.URL) == "s3" {
			all = append(all, Own{o.Name, &restic.Repo{URL: o.URL}}) // whose key has no part in this
		}
	}
	for i, m := range all {
		whose, file := "your own backups", "config"
		if i >= len(mine) {
			whose, file = m.Name+"'s space", TermsFile // which is there before they move in
		}
		switch config.BackendOf(m.URL) {
		case "s3":
		case "local", "sftp":
			continue
		default: // the same provider can be reached in other ways
			unknown = append(unknown, m.Name)
			continue
		}
		o, err := s3To(m.Repo) // one without a stored key has its address all the same
		if o.bucket == "" {
			unknown = append(unknown, m.Name)
			continue
		}
		near := provider(o.Endpoint) == provider(at.Endpoint)
		switch {
		case err == nil && o.Key == at.Key && (near || o.Secret == at.Secret):
			t.stop("This is your own access key, and it opens your backups.", "Make a key that is only for them, for their bucket.")
			return nil, nil, true
		case i >= len(mine) && o.same(at): // the place that this key is for
			continue
		}
		theirs := &remote.S3{Endpoint: o.Endpoint, Region: o.Region, Key: at.Key, Secret: at.Secret}
		known = append(known, door{at: theirs.Anywhere(), bucket: o.bucket, whose: whose, backups: path.Join(o.bucket, o.dir),
			file: path.Join(o.dir, file), near: near, shared: strings.EqualFold(o.Endpoint, at.Endpoint) && o.bucket == at.bucket})
	}
	return known, unknown, false
}

const onlyTheirs = "Make them a bucket of their own, and a key that opens nothing but that bucket."

// bucket tries an access key for S3 storage.
func (t *Trial) bucket(ctx context.Context, repo *restic.Repo, mine []Own, others []Theirs) error {
	at, err := s3To(repo)
	if err != nil {
		return err
	}
	known, unknown, yours := t.doors(at, mine, others)
	if yours {
		return nil
	}
	within := "" // what the key gets a list of: all of the bucket, or only their folder
	top, err := at.List(ctx, at.bucket, "")
	switch {
	case errors.Is(err, fs.ErrNotExist):
		t.stop(fmt.Sprintf("There is no bucket called %s there.", at.bucket), "Make the bucket first, and then a key that opens only that one.")
		return nil
	case errors.Is(err, fs.ErrPermission): // it may be for one folder of the bucket, or no key at all
		if _, err := at.List(ctx, at.bucket, at.dir); err != nil {
			return err
		}
		within = at.dir
	case err != nil:
		return err
	}
	first, _, _ := strings.Cut(at.dir, "/")
	var found []string
	for _, e := range top {
		if e.Name != first {
			found = append(found, e.Name)
		}
	}
	switch {
	case len(found) == 0:
	case at.dir == defaultFolder && slices.Equal(found, []string{folderBefore}) && givenBefore(ctx, at.In(at.bucket, "")):
		t.stop(wasGiven, typeIt)
	default:
		t.stop(fmt.Sprintf("There is something in the bucket %s already: %s.", at.bucket, names(found)), onlyTheirs)
	}
	for sub := at.dir; sub != "."; sub = path.Dir(sub) {
		in, err := at.List(ctx, at.bucket, sub)
		if err != nil {
			return err
		}
		found := []string{}
		for _, e := range in {
			if e.Name != TermsFile && !strings.HasPrefix(at.dir+"/", path.Join(sub, e.Name)+"/") {
				found = append(found, e.Name)
			}
		}
		switch {
		case len(found) == 0:
		case slices.Contains(found, "config") && slices.Contains(found, "keys"):
			t.stop(fmt.Sprintf("There are backups in %s of that bucket already.", sub), "Use a folder that nobody has used yet.")
		default:
			t.stop(fmt.Sprintf("There is something in %s of that bucket already: %s.", sub, names(found)), onlyTheirs)
		}
	}

	if t.Passed() { // and otherwise it is somebody's already, whose key opens it of course
		found, err := openTo(ctx, at, others)
		if err != nil {
			return err
		}
		t.Findings = append(t.Findings, found...)
		// Deleting a file there may only put it out of sight.
		older, err := at.Older(ctx, at.bucket, within)
		if err != nil {
			return err
		}
		older = slices.DeleteFunc(older, func(name string) bool { return path.Dir(name) == at.dir && ours(path.Base(name)) })
		if len(older) > 0 {
			t.stop(fmt.Sprintf("The bucket %s still has older versions of files that are not in it any more: %s. This key opens "+
				"them.", at.bucket, names(older)), "Make them a new bucket.")
		}
	}
	if err := t.elsewhere(ctx, at, known, unknown); err != nil {
		return err
	}
	if err := t.somebodys(ctx, at.In(at.bucket, at.dir), others); err != nil {
		return err
	}
	stored, err := t.tryStoring(ctx, at.In(at.bucket, at.dir), "Let the key write in "+at.bucket+", and not only read.")
	if err != nil || !t.Passed() {
		return err
	}
	// Whether a bucket keeps older versions does not show before there is one.
	older, err := at.Older(ctx, at.bucket, at.dir)
	if slices.Contains(older, path.Join(at.dir, stored)) {
		t.note(fmt.Sprintf("The bucket %s keeps an older version of what is deleted, and that takes up room until it is deleted too. %s", at.bucket, forGone),
			"Have it keep only the last version of each file. Your provider has that under versioning, or among the lifecycle rules. "+
				"If you have done that, all is well: some take a day to delete the older ones.")
	}
	return err
}

// elsewhere finds out which other buckets a key opens, and whether it gets to what is in one
// of those of doors.
func (t *Trial) elsewhere(ctx context.Context, at onS3, known []door, unknown []string) error {
	listed, err := t.listed(ctx, at)
	if err != nil {
		return err
	}
	const most = 1000 // of whoever has more, these tell as much
	doors := append(known, listed[:min(len(listed), most)]...)
	if err := knock(ctx, doors); err != nil {
		return err
	}
	const look = "Look at your provider what the key may open."
	var opens, unclear, shown []string
	var why error
	once := func(all *[]string, bucket string) {
		if !slices.Contains(*all, bucket) {
			*all = append(*all, bucket)
		}
	}
	for _, d := range doors {
		if d.backups == "" {
			once(&shown, d.bucket)
		}
		switch {
		case d.opens:
			once(&opens, d.bucket)
		case d.reads:
			t.stop(fmt.Sprintf("This key gets to %s, in %s.", d.whose, d.backups), onlyTheirs)
		case d.err == nil:
		case d.backups == "":
			once(&unclear, d.bucket)
			why = d.err
		case d.near:
			t.stop(fmt.Sprintf("Spareshelf could not find out whether this key gets to %s, in %s: %s.", d.whose, d.backups, plain(d.err)),
				"Try again in a while. If it stays like this, look at your provider what the key may open.")
		default: // where a key of another provider's is as a rule not even known
			t.note(fmt.Sprintf("Spareshelf could not find out at %s whether this key gets to %s there: %s.",
				server(config.Repo{URL: d.at.Endpoint}), d.whose, plain(d.err)), "")
		}
	}
	if len(opens) > 0 {
		t.stop(fmt.Sprintf("This key opens other buckets too: %s.", names(opens)), "Make a key that opens only "+at.bucket+".")
	}
	switch {
	case len(unclear) > 0:
		t.note(fmt.Sprintf("Spareshelf could not find out whether this key also opens %s: %s.", names(unclear), plain(why)), look)
	case len(opens) > 0:
	case len(listed) > most:
		t.note(fmt.Sprintf("This key shows what your other buckets are called. There are %d of them. Spareshelf tried %d, and it "+
			"opens none of those.", len(listed), most), look)
	case len(shown) > 0:
		t.note(fmt.Sprintf("This key opens no other bucket, but it shows what yours are called: %s.", names(shown)), "")
	}
	if len(unknown) > 0 {
		t.note(fmt.Sprintf("Spareshelf has no way to find out whether this key gets to your backups in %s.", quoted(unknown)),
			"If those are at the same provider, look there what the key may open.")
	}
	return nil
}

// door is a bucket that a key for somebody else must not open, and what came of
// trying it.
type door struct {
	at     *remote.S3 // with their key, at the address where that bucket is
	bucket string
	// backups are what must not open in it, as they would be named, whose they are, and file
	// one that is there for certain. Without any it is a bucket that the key was told of.
	backups, whose, file string
	near                 bool // it is at the same provider, which knows the key
	shared               bool // it is the bucket that they are to have themselves

	opens, reads bool  // the bucket opens, or at least the backups in it
	err          error // why that cannot be told
}

// listed are the buckets that a key is told the names of, but for the one it is
// for. A key for one bucket is as a rule not told of the others.
func (t *Trial) listed(ctx context.Context, at onS3) (all []door, err error) {
	for _, endpoint := range append([]string{at.Endpoint}, addresses(at.Endpoint)...) {
		here := at.S3
		if endpoint != at.Endpoint {
			here = &remote.S3{Endpoint: endpoint, Key: at.Key, Secret: at.Secret}
		}
		names, err := here.Buckets(ctx)
		_, unclear := answered(err)
		var nowhere *net.DNSError
		switch {
		case ctx.Err() != nil:
			return nil, context.Cause(ctx)
		case endpoint == at.Endpoint && refusal(err) != nil:
			return nil, err
		case errors.As(err, &nowhere) && nowhere.IsNotFound: // the provider has no such place
		case unclear != nil:
			t.note(fmt.Sprintf("Spareshelf could not find out at %s which other buckets this key opens: %s.",
				server(config.Repo{URL: endpoint}), plain(unclear)), "Look at your provider what the key may open.")
		}
		for _, b := range names {
			if b != at.bucket {
				all = append(all, door{at: here.Anywhere(), bucket: b, near: true})
			}
		}
	}
	return all, nil
}

// addresses are the others of a provider that has one for each place, and says at
// none of them what there is at the rest. Its keys open all of them.
func addresses(endpoint string) (others []string) {
	scheme, host, _ := strings.Cut(endpoint, "://")
	var all []string
	const hetzner, cloudflare = ".your-objectstorage.com", ".r2.cloudflarestorage.com"
	if strings.HasSuffix(host, hetzner) {
		all = []string{"fsn1" + hetzner, "nbg1" + hetzner, "hel1" + hetzner}
	} else if account, ok := strings.CutSuffix(host, cloudflare); ok {
		account, _, _ = strings.Cut(account, ".")
		all = []string{account + cloudflare, account + ".eu" + cloudflare, account + ".us" + cloudflare, account + ".fedramp" + cloudflare}
	}
	for _, h := range all {
		if h != host {
			others = append(others, scheme+"://"+h)
		}
	}
	return others
}

// provider is the part of an address that is the same for everything of one
// provider's.
func provider(endpoint string) string {
	_, host, _ := strings.Cut(strings.ToLower(endpoint), "://")
	host, _, _ = strings.Cut(host, ":")
	parts := strings.Split(host, ".")
	if len(parts) < 3 || net.ParseIP(host) != nil {
		return host
	}
	return strings.Join(parts[len(parts)-2:], ".")
}

// knock tries doors.
func knock(ctx context.Context, doors []door) error {
	return each(ctx, len(doors), func(ctx context.Context, i int) {
		d := &doors[i]
		if !d.shared {
			_, err := d.at.List(ctx, d.bucket, "")
			if d.opens, d.err = answered(err); d.opens {
				return
			}
		}
		if d.backups != "" { // a key may open files without getting a list of them
			_, err := d.at.Read(ctx, d.bucket, d.file, 1<<20)
			var unclear error
			d.reads, unclear = answered(err)
			d.err = cmp.Or(d.err, unclear)
		}
	})
}

// each asks storage n things, a few at a time.
func each(ctx context.Context, n int, ask func(ctx context.Context, i int)) error {
	turn := make(chan struct{}, 8)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			turn <- struct{}{}
			defer func() { <-turn }()
			ctx, stop := context.WithTimeoutCause(ctx, 30*time.Second, errors.New("there was no answer in half a minute"))
			defer stop()
			ask(ctx, i)
		})
	}
	wg.Wait()
	return context.Cause(ctx)
}

// answered is what storage says to a key that asks for something: yes or no, or
// neither. What is wrong with the request, or with the storage, says nothing about
// what the key may do.
func answered(err error) (yes bool, unclear error) {
	var no *remote.S3Error
	switch {
	case err == nil, errors.Is(err, remote.ErrTooLarge):
		return true, nil
	case !errors.As(err, &no):
		return false, err
	}
	switch no.Status {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound:
		if no.Code != "SignatureDoesNotMatch" && no.Code != "RequestTimeTooSkewed" {
			return false, nil
		}
	}
	return false, err
}

// share looks at a folder on a NAS that is meant for somebody else. shared is the
// shared folder that one is in, or is itself.
//
// It goes there as this PC does. Windows signs in to a server as one person at a
// time, so theirs cannot be tried from here, and what it opens besides is left to
// the owner to find out. That is said, and not passed over.
func (t *Trial) share(ctx context.Context, shared func(folder string) string, folder string, mine []Own, others []Theirs) error {
	const own = "Make them a shared folder of their own, with nothing in it."
	top := shared(folder)
	for _, m := range mine {
		if at := (config.Repo{URL: m.URL}).Folder(); at != "" && config.Covers(top, at) {
			t.stop(fmt.Sprintf("Your own backups are in that shared folder, in %s.", at), own)
			return nil
		}
	}
	var link *fs.PathError
	switch err := remote.Straight(folder); {
	case errors.Is(err, remote.ErrElsewhere) && errors.As(err, &link):
		t.stop(fmt.Sprintf("%s is a link to somewhere else.", link.Path), "Use a folder that is really in that shared folder. A link "+
			"can be made to lead anywhere, and Spareshelf deletes what is in the folder when you take the space back.")
		return nil
	case err != nil:
		return wrong("path", "%s could not be opened: %s.", folder, plainly(err))
	}
	if IsRepository(folder) {
		t.stop(fmt.Sprintf("There are backups in %s already.", folder), "Use a folder that nobody has used yet.")
		return nil
	}
	for level := folder; ; level = strings.TrimSuffix(filepath.Dir(level), `\`) { // which it leaves at the top
		in, err := os.ReadDir(level + `\`)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return wrong("path", "%s could not be opened: %v.", level, plainly(err))
		}
		var found []string
		for _, e := range in {
			switch name := e.Name(); {
			case config.Covers(filepath.Join(level, name), folder), level == folder && name == TermsFile:
			case strings.HasPrefix(name, "@"), strings.HasPrefix(name, "#"), slices.Contains(kept, name), isBin(name):
				// Where a NAS keeps what was deleted, small pictures and older states.
				// It opens for them like the rest.
				if holds, err := t.keeps(ctx, level, name); err != nil {
					return err
				} else if holds {
					found = append(found, name)
				}
			default:
				found = append(found, name)
			}
		}
		if len(found) > 0 {
			t.stop(fmt.Sprintf("There is something in %s already: %s.", level, names(found)), own)
		}
		if len(level) <= len(top) {
			break
		}
	}
	if err := t.somebodys(ctx, remote.Here(folder), others); err != nil {
		return err
	}
	for _, o := range others {
		if o.Ending && Same(config.Repo{URL: o.URL}, t.Repo) {
			t.note(fmt.Sprintf("%s had this folder before.", o.Name),
				fmt.Sprintf("If it is for somebody else now, take away %s's access to it on the NAS.", o.Name))
		}
	}
	_, err := os.Stat(folder)
	fresh := errors.Is(err, fs.ErrNotExist)
	stored, err := t.tryStoring(ctx, remote.Here(folder), "Let your own user write there as well. Spareshelf leaves a note in it "+
		"that says how much room they have.")
	if err != nil {
		return err
	}
	if t.Passed() {
		if err := t.insideShare(ctx, shared, folder, others); err != nil {
			return err
		}
		way := onTheWay(filepath.ToSlash(strings.Trim(folder[len(top):], `\`)),
			func(at string) remote.Folder { return remote.Here(filepath.Join(top, filepath.FromSlash(at))) })
		if err := t.binned(ctx, stored, way, "your own login", "Switch the bin off for that shared folder, or have the NAS empty it every few days."); err != nil {
			return err
		}
	}
	if fresh {
		_ = os.Remove(folder)
	}
	t.Free, t.Total = Space(top)
	t.note("Spareshelf looked at that folder with your own login. Windows signs in to a NAS as one person at a time, so "+
		"theirs has not been tried.",
		"Sign in with theirs once, on the web page of the NAS or from another PC. Nothing of yours or of anybody else's may show up there.")
	return nil
}

// keeps reports whether there is somebody's file in a folder that a NAS made
// itself. One for older states has a folder for each of them.
func (t *Trial) keeps(ctx context.Context, level, name string) (bool, error) {
	f := remote.Here(level)
	if !strings.Contains(strings.ToLower(name), "snap") {
		return holds(ctx, f, name)
	}
	in, err := f.List(ctx, name)
	if err := refusal(err); err != nil {
		return false, err
	}
	for _, one := range some(in, states) {
		if somebodys, err := holds(ctx, f, path.Join(name, one.Name)); somebodys || err != nil {
			return somebodys, err
		}
	}
	if len(in) > states {
		t.note(fmt.Sprintf("There are %d older states of the shared folder in %s. Spareshelf looked into %d of them, and nothing "+
			"of anybody's is in those.", len(in), filepath.Join(level, name), states), "")
	}
	return false, nil
}

// refusal is nil for storage that answered no, and the error for one that did not
// answer. That a login may not do something is what is to be found out here, and
// a line that dropped says nothing about that.
func refusal(err error) error {
	var server *remote.StatusError
	var bucket *remote.S3Error
	var disk *fs.PathError
	if err == nil || errors.As(err, &server) ||
		errors.As(err, &bucket) && bucket.Status < 500 && bucket.Status != http.StatusTooManyRequests ||
		errors.As(err, &disk) && !restic.Unanswered(err.Error()) {
		return nil
	}
	return err
}

// plain is a storage's no without its full stop, to be put in a sentence.
func plain(err error) string { return strings.TrimRight(strings.TrimSpace(err.Error()), ".") }

// some is at most n of a list, from its beginning to its end.
func some[T any](all []T, n int) []T {
	if len(all) <= n {
		return all
	}
	out := make([]T, 0, n)
	for i := range n {
		out = append(out, all[i*(len(all)-1)/(n-1)])
	}
	return out
}

// quoted is names for those that somebody gave to something.
func quoted(all []string) string {
	out := make([]string, len(all))
	for i, n := range all {
		out[i] = "“" + n + "”"
	}
	return names(out)
}

// names is a list of names in a sentence, without all of a long one.
func names(all []string) string {
	const most = 3
	shown := make([]string, 0, most)
	for _, n := range all[:min(len(all), most)] {
		if r := []rune(n); len(r) > 40 {
			n = string(r[:40]) + "…"
		}
		shown = append(shown, n)
	}
	switch more := len(all) - len(shown); {
	case more > 0:
		return fmt.Sprintf("%s and %d more", strings.Join(shown, ", "), more)
	case len(shown) > 1:
		return strings.Join(shown[:len(shown)-1], ", ") + " and " + shown[len(shown)-1]
	}
	return strings.Join(shown, "")
}
