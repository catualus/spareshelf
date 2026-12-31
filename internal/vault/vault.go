// Package vault keeps secret keys safe: an online copy and USB copies, each a
// restic repository opened by a password nobody stores, every copy read back
// and compared with the PC before it counts.
//
// It never shows a key, logs one or derives anything from one that it keeps.
// What it records about an item is sizes and times, enough to notice that a
// key changed since its last copy and nothing more.
package vault

import (
	"archive/tar"
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/policykey"
	"github.com/catualus/spareshelf/internal/restic"
	"github.com/catualus/spareshelf/internal/restore"
)

// Tags mark what a vault snapshot holds.
const (
	TagKeys      = "filesync-keys"
	TagPasswords = "filesync-passwords"
	// TagSettings marks the snapshot holding a copy of Spareshelf's settings.
	TagSettings = "filesync-settings"
	// TagFromMemory marks a key written to a copy from memory, never from a
	// file on this PC: a USB-only key given its password on the stick.
	TagFromMemory = "filesync-from-memory"
)

// PasswordsFile is the name the repository passwords are stored under.
const PasswordsFile = "Spareshelf repository passwords.txt"

// SettingsFile is the name Spareshelf's settings are stored under on a stick.
// They hold no passwords — only which repositories, sources and keys there
// are, and where — which is what a new PC needs to be Spareshelf again.
const SettingsFile = "Spareshelf settings.json"

// Copies from the time when Spareshelf was called FileSync have the two by these names. The tags
// have stayed as they were: nobody sees them, and that FileSync finds a copy by nothing else.
const (
	passwordsBefore = "FileSync repository passwords.txt"
	settingsBefore  = "FileSync settings.json"
)

// MaxItemBytes bounds an item. A key is a few hundred bytes and a folder of
// SSH keys a few kilobytes; anything near this is a folder added by mistake,
// and it would be read whole into memory to check every copy.
const MaxItemBytes = 64 << 20

var (
	// ErrNoVault is a repository that does not exist yet.
	ErrNoVault = errors.New("there is no key vault there yet")
	// ErrWrongPassword is a password that does not open the vault.
	ErrWrongPassword = errors.New("that password does not open the key vault")
)

// Fingerprint describes an item on disk from sizes and times alone. ok is
// false when nothing is there.
func Fingerprint(path string) (fp config.Fingerprint, ok bool, err error) {
	info, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return fp, false, nil
		}
		return fp, false, err
	}
	if !info.IsDir() {
		fp = config.Fingerprint{Files: 1, Bytes: info.Size(), Newest: seconds(info.ModTime())}
		fp.Locked = locked(path)
		return fp, true, nil
	}
	err = filepath.WalkDir(path, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.Type().IsRegular() {
			return nil
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		fp.Files++
		fp.Bytes += fi.Size()
		if t := seconds(fi.ModTime()); t > fp.Newest {
			fp.Newest = t
		}
		return nil
	})
	return fp, err == nil, err
}

// BehindLink is what a link at path leads to, a folder that is kept elsewhere for one, or
// path itself. A copy of the link would have nothing of what is in it.
func BehindLink(path string) string {
	if info, err := os.Lstat(path); err != nil || info.Mode()&(fs.ModeSymlink|fs.ModeIrregular) == 0 {
		return path
	}
	return restic.FinalPath(path)
}

// linksIn is what in the folder at path is a link.
func linksIn(path string) (links []string) {
	filepath.WalkDir(path, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.Type()&(fs.ModeSymlink|fs.ModeIrregular) != 0 {
			links = append(links, p)
		}
		return nil
	})
	return links
}

// HasPrivateKey reports whether a file is one, or a folder has one, as ssh, OpenSSL and PuTTY
// write them. Next to nobody's .ssh folder is empty: ssh writes down there which servers it
// has met.
func HasPrivateKey(path string) bool {
	all, _ := files(path)
	return slices.ContainsFunc(all, func(p string) bool {
		first, _, _ := strings.Cut(string(headOf(p)), "\n")
		return strings.Contains(first, "PRIVATE KEY") || strings.HasPrefix(first, "PuTTY-User-Key-File-")
	})
}

// locked reports a key file with a password, from its first bytes.
func locked(path string) bool { return policykey.IsProtected(headOf(path)) }

// headOf is the first bytes of a file.
func headOf(path string) []byte {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	head := make([]byte, 256)
	n, _ := io.ReadFull(f, head)
	return head[:n]
}

// seconds is a modification time as a restored key will have it.
//
// Restores come through `restic dump --archive tar`, and Go's tar writer —
// restic's — rounds a time to the nearest second. Truncating here instead
// made a key written at 10:00:31.9 and restored at 10:00:32 read as changed
// since its copy.
func seconds(t time.Time) int64 { return t.Round(time.Second).Unix() }

// files lists the regular files that make up an item.
func files(path string) ([]string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return []string{filepath.Clean(path)}, nil
	}
	var out []string
	err = filepath.WalkDir(path, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type().IsRegular() {
			out = append(out, filepath.Clean(p))
		}
		return nil
	})
	return out, err
}

// open proves the password opens the repository, creating it if asked to.
//
// fresh is whether it holds no earlier copy: made just now, or made by an
// earlier attempt that failed before anything was recorded. The second is
// fresh too. A copy that failed after creating the repository left one that
// a retry finds already there; recorded as an addition to the place's old
// record, its items read as present in a repository that never held them.
func open(ctx context.Context, repo *restic.Repo, create bool) (fresh bool, err error) {
	snaps, err := repo.Snapshots(ctx)
	switch {
	case err == nil:
		return len(snaps) == 0, nil
	case restic.IsWrongPassword(err):
		return false, ErrWrongPassword
	case restic.IsMissing(err) && create:
		if err := repo.Init(ctx); err != nil {
			return false, fmt.Errorf("create the key vault: %w", err)
		}
		return true, nil
	case restic.IsMissing(err):
		return false, ErrNoVault
	}
	return false, err
}

// Exists reports whether the password opens a vault there: nil if it does,
// ErrNoVault if there is none, ErrWrongPassword if it is the wrong password.
func Exists(ctx context.Context, repo *restic.Repo) error {
	_, err := open(ctx, repo, false)
	return err
}

// WriteOptions says what a write of the vault holds.
type WriteOptions struct {
	// USB includes the items kept on USB only. An online write leaves them out.
	USB bool
	// Passwords, when set, is stored beside the keys as PasswordsFile.
	Passwords []byte
	// Settings, when set, is stored beside the keys as SettingsFile.
	Settings []byte
	// Create makes the repository if there is none yet.
	Create bool
}

// Result is a write that was read back and found identical to this PC.
type Result struct {
	Snapshot  string                        `json:"snapshot"`
	Items     map[string]config.Fingerprint `json:"-"`
	Files     int                           `json:"files"`
	Bytes     int64                         `json:"bytes"`
	Passwords bool                          `json:"passwords"`
	Settings  bool                          `json:"settings"`
	// Created is set when the repository held no earlier copy, so the
	// place's old record says nothing about what is in it.
	Created bool `json:"created"`
	// Missing is the items that are not on this PC and so are not in the copy, Empty
	// the folders that nothing is in, and Links what in the others is a link: a copy
	// has it as one, without what it leads to.
	Missing []string `json:"missing,omitempty"`
	Empty   []string `json:"empty,omitempty"`
	Links   []string `json:"links,omitempty"`
	// Sealed is the repositories whose password is not in it: Windows does not
	// open the one that this PC has. Before is those it has from the copy before,
	// because this PC cannot say what theirs is. Whoever collected them says so.
	Sealed []string `json:"sealed,omitempty"`
	Before []string `json:"before,omitempty"`
	// Gone is the items that a copy before this one was recorded to have, and that
	// none in the repository has. Whoever knows the records says so.
	Gone []string `json:"gone,omitempty"`
}

// Write copies the items into repo, checks the repository, and reads every
// file back to compare it with the PC. An error at any step means the copy
// does not count, and nothing is recorded. Without any key to copy it is made of
// what else opt has for it: most people have no key of their own, and lose the
// passwords and the settings with the PC all the same.
//
// Reading back is the part that matters. A backup tool that reports success
// is reporting what it meant to do; the only proof that a copy will restore
// is restoring it, and here that is done into memory, so checking a key does
// not leave one more plaintext copy of it on disk.
func Write(ctx context.Context, repo *restic.Repo, items []config.KeyItem, opt WriteOptions) (Result, error) {
	res := Result{Items: map[string]config.Fingerprint{}}

	var paths []string
	for _, it := range items {
		if it.USBOnly && !opt.USB {
			continue
		}
		fp, ok, err := Fingerprint(it.Path)
		if err != nil {
			return res, fmt.Errorf("%s: %w", it.Name, err)
		}
		if !ok {
			res.Missing = append(res.Missing, it.Name)
			continue
		}
		if fp.Files == 0 { // recorded as copied, it was called safe
			res.Empty = append(res.Empty, it.Name)
			continue
		}
		if fp.Bytes > MaxItemBytes {
			return res, fmt.Errorf("%s is %d MiB — too large for the key vault; back up the folder it is in instead",
				it.Name, fp.Bytes>>20)
		}
		paths = append(paths, filepath.Clean(it.Path))
		res.Items[it.ID] = fp
		res.Links = append(res.Links, linksIn(it.Path)...)
	}
	if len(paths) == 0 && opt.Passwords == nil && opt.Settings == nil {
		return res, errors.New("none of the keys are on this PC, so there is nothing to copy")
	}

	created, err := open(ctx, repo, opt.Create)
	if err != nil {
		return res, err
	}
	res.Created = created

	if len(paths) > 0 {
		sum, err := repo.Backup(ctx, paths, restic.BackupOptions{Tags: []string{TagKeys}}, func(restic.Event) {})
		if err != nil {
			return res, fmt.Errorf("copy the keys: %w", err)
		}
		res.Snapshot = sum.SnapshotID
	}

	var pwSnap string
	if opt.Passwords != nil {
		ps, err := repo.BackupStdin(ctx, PasswordsFile, opt.Passwords, []string{TagPasswords})
		if err != nil {
			return res, fmt.Errorf("copy the storage passwords: %w", err)
		}
		pwSnap = ps.SnapshotID
	}
	var setSnap string
	if opt.Settings != nil {
		ss, err := repo.BackupStdin(ctx, SettingsFile, opt.Settings, []string{TagSettings})
		if err != nil {
			return res, fmt.Errorf("copy the settings: %w", err)
		}
		setSnap = ss.SnapshotID
	}

	// The whole repository, every byte: it is a few kilobytes, so there is no
	// reason to read a sample of it.
	if err := repo.Check(ctx, "100%", func(restic.Event) {}); err != nil {
		return res, fmt.Errorf("the copy failed its integrity check: %w", err)
	}

	if len(paths) > 0 {
		// Left out under every spelling Backup left it out under.
		n, b, err := verify(ctx, repo, res.Snapshot, paths, restic.Spellings(repo.Never, paths))
		if err != nil {
			return res, err
		}
		res.Files, res.Bytes = n, b
	}

	if pwSnap != "" {
		got, err := ReadPasswords(ctx, repo, pwSnap)
		if err != nil {
			return res, err
		}
		if !bytes.Equal(got, opt.Passwords) {
			return res, errors.New("the storage passwords read back differently from what was written")
		}
		res.Passwords = true
	}
	if setSnap != "" {
		got, err := ReadSettings(ctx, repo, setSnap)
		if err != nil {
			return res, err
		}
		if !bytes.Equal(got, opt.Settings) {
			return res, errors.New("the settings read back differently from what was written")
		}
		res.Settings = true
	}
	return res, nil
}

// entryName is a file's name inside a dumped tar: its snapshot path without
// the leading slash.
func entryName(p string) string { return strings.TrimPrefix(restic.SnapshotPath(p), "/") }

// localPath is the inverse of entryName.
func localPath(name string) string {
	return restic.LocalPath("/" + strings.TrimPrefix(filepath.ToSlash(name), "/"))
}

// verify reads the snapshot back and compares every file under paths with the
// same file on disk, wherever the PC that made the copy had it. Files under skip
// were excluded on purpose and are not expected in the copy.
func verify(ctx context.Context, repo *restic.Repo, snapshot string, paths, skip []string) (int, int64, error) {
	want := map[string]string{} // entry name -> path on disk
	var guards []string
	for _, p := range skip {
		guards = append(guards, strings.ToLower(p))
	}
	for _, p := range paths {
		fs, err := files(p)
		if err != nil {
			return 0, 0, err
		}
		for _, f := range fs {
			if under(f, skip) || restic.LeftBesideKey(strings.ToLower(f), guards) {
				continue
			}
			want[strings.ToLower(entryName(f))] = f
		}
	}

	seen := map[string]bool{}
	var total int64
	err := repo.DumpTar(ctx, snapshot, func(r io.Reader) error {
		tr := tar.NewReader(r)
		for {
			h, err := tr.Next()
			if err == io.EOF {
				return nil
			}
			if err != nil {
				return fmt.Errorf("read the copy back: %w", err)
			}
			if h.Typeflag != tar.TypeReg {
				continue
			}
			at, key := localPath(h.Name), strings.ToLower(strings.TrimPrefix(h.Name, "/"))
			disk, ok := want[key]
			if !ok {
				at = repo.Place(at)
				key = strings.ToLower(entryName(at))
				disk, ok = want[key]
			}
			if !ok {
				if under(at, paths) {
					return fmt.Errorf("the copy holds %s, which is not on this PC", at)
				}
				continue
			}
			got, err := readCapped(tr)
			if err != nil {
				return err
			}
			have, err := os.ReadFile(disk)
			if err != nil {
				return err
			}
			if !bytes.Equal(got, have) {
				return fmt.Errorf("%s reads back differently from the file on this PC", disk)
			}
			seen[key] = true
			total += int64(len(got))
		}
	})
	if err != nil {
		return 0, 0, err
	}
	for key, disk := range want {
		if !seen[key] {
			return 0, 0, fmt.Errorf("%s is missing from the copy", disk)
		}
	}
	return len(seen), total, nil
}

func readCapped(r io.Reader) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, MaxItemBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read the copy back: %w", err)
	}
	if len(b) > MaxItemBytes {
		return nil, errTooLarge
	}
	return b, nil
}

var errTooLarge = errors.New("a file in the copy is larger than any key")

func under(p string, roots []string) bool {
	for _, r := range roots {
		if config.Covers(r, p) {
			return true
		}
	}
	return false
}

// mine reports a copy made by the PC repo stores under.
func mine(repo *restic.Repo, s restic.Snapshot) bool {
	return strings.EqualFold(s.Hostname, cmp.Or(repo.Host, config.ThisPC()))
}

// mineFirst puts this PC's copies before another's, the newest first among
// each.
//
// Two PCs can copy to one stick or to one online vault, and both have a
// C:\Users\<name>\.ssh. The newest copy of that path is then as likely the
// other PC's, and restoring it puts the wrong key on this one. Another PC's
// copy still counts where this one has none: that is how a new PC gets any.
func mineFirst(repo *restic.Repo, snaps []restic.Snapshot) {
	sort.SliceStable(snaps, func(i, j int) bool {
		if a, b := mine(repo, snaps[i]), mine(repo, snaps[j]); a != b {
			return a
		}
		return snaps[i].Time.After(snaps[j].Time)
	})
}

// PCOf is the other PC that made a copy, or "" for this one.
func PCOf(repo *restic.Repo, s restic.Snapshot) string {
	if mine(repo, s) {
		return ""
	}
	return s.Hostname
}

// tagged is the snapshots that carry one of the tags, or all of them, in the order of mineFirst.
func tagged(ctx context.Context, repo *restic.Repo, tags ...string) ([]restic.Snapshot, error) {
	snaps, err := repo.Snapshots(ctx, tags...)
	switch {
	case restic.IsWrongPassword(err):
		return nil, ErrWrongPassword
	case restic.IsMissing(err):
		return nil, ErrNoVault
	case err != nil:
		return nil, err
	}
	mineFirst(repo, snaps)
	return snaps, nil
}

// Latest is the newest snapshot carrying tag of each PC that has made one: this one's
// first, and then the others', the one that copied last before the rest.
//
// Of each of them, since a stick is often shared. Only the newest of all was looked at, so
// a PC could be set up as the one that copied last and never as the one that had died.
func Latest(ctx context.Context, repo *restic.Repo, tags ...string) ([]restic.Snapshot, error) {
	snaps, err := tagged(ctx, repo, tags...)
	return latest(snaps), err
}

// latest is the first that each PC has among snapshots in the order of mineFirst.
func latest(snaps []restic.Snapshot) (out []restic.Snapshot) {
	for _, s := range snaps {
		if !slices.ContainsFunc(out, func(o restic.Snapshot) bool { return strings.EqualFold(o.Hostname, s.Hostname) }) {
			out = append(out, s)
		}
	}
	return out
}

// Entry is one file a vault copy holds.
type Entry struct {
	Path    string    `json:"path"`
	Bytes   int64     `json:"bytes"`
	ModTime time.Time `json:"modTime"`
	// Locked is a key file with a password on it.
	Locked bool `json:"locked"`
	// Damaged is one that does not come back out of the copy.
	Damaged bool `json:"damaged,omitempty"`
}

// stored is one file of a copy, as the PC that copied it had it.
type stored struct {
	path    string
	size    int64
	modTime time.Time
	damaged bool // and nothing of it can be read
}

// eachFile gives fn every file of a snapshot, with what is in it. An error of fn ends that.
//
// restic stops at the first file that is damaged. Whoever has only a stick that is wearing
// out got none of the others then, nor a list of what is on it, and could not be set up from
// it. So the rest is read one by one.
func eachFile(ctx context.Context, repo *restic.Repo, snapshot string, fn func(stored, io.Reader) error) error {
	seen := map[string]bool{}
	err := repo.DumpTar(ctx, snapshot, func(r io.Reader) error {
		tr := tar.NewReader(r)
		for {
			h, err := tr.Next()
			if err == io.EOF {
				return nil
			}
			if err != nil {
				return err
			}
			if h.Typeflag != tar.TypeReg {
				continue
			}
			f := stored{path: localPath(h.Name), size: h.Size, modTime: h.ModTime}
			if err := fn(f, tr); err != nil {
				return err
			}
			seen[f.path] = true
		}
	})
	if err == nil || !restic.Unsound(err.Error()) {
		return err
	}
	var rest []stored
	if unlisted := repo.WalkSnapshot(ctx, snapshot, func(e restic.Entry) {
		if p := restic.LocalPath(e.Path); e.Type == "file" && !seen[p] {
			rest = append(rest, stored{path: p, size: e.Size, modTime: e.MTime})
		}
	}); unlisted != nil {
		return err
	}
	for _, f := range rest {
		data, cut, err := repo.ReadFile(ctx, snapshot, f.path, MaxItemBytes)
		switch {
		case cut:
			return errTooLarge
		case err != nil && !restic.Unsound(err.Error()):
			return err
		}
		f.damaged = err != nil
		if err := fn(f, bytes.NewReader(data)); err != nil {
			return err
		}
	}
	return nil
}

// Contents lists what a snapshot holds, without keeping any of it. Only the
// first bytes of each file are looked at, to see whether it has a password.
func Contents(ctx context.Context, repo *restic.Repo, snapshot string) ([]Entry, error) {
	var out []Entry
	err := eachFile(ctx, repo, snapshot, func(f stored, r io.Reader) error {
		head, err := io.ReadAll(io.LimitReader(r, 256))
		if err == nil { // one that breaks off is damaged
			_, err = io.Copy(io.Discard, r)
		}
		if err != nil {
			return err
		}
		out = append(out, Entry{Path: f.path, Bytes: f.size, ModTime: f.modTime, Locked: policykey.IsProtected(head), Damaged: f.damaged})
		return nil
	})
	return out, err
}

// ReadPasswords returns the passwords file a snapshot holds.
func ReadPasswords(ctx context.Context, repo *restic.Repo, snapshot string) ([]byte, error) {
	got, err := readNamed(ctx, repo, snapshot, PasswordsFile, passwordsBefore)
	if err == nil && got == nil {
		err = errors.New("the copy has no storage passwords in it")
	}
	return got, err
}

// ReadSettings reads the settings stored by Write from a snapshot.
func ReadSettings(ctx context.Context, repo *restic.Repo, snapshot string) ([]byte, error) {
	got, err := readNamed(ctx, repo, snapshot, SettingsFile, settingsBefore)
	if err == nil && got == nil {
		err = errors.New("the copy holds no settings")
	}
	return got, err
}

// readNamed reads the file with one of those names out of a snapshot, or nil if it holds
// none.
func readNamed(ctx context.Context, repo *restic.Repo, snapshot string, names ...string) ([]byte, error) {
	var got []byte
	err := repo.DumpTar(ctx, snapshot, func(r io.Reader) error {
		tr := tar.NewReader(r)
		for {
			h, err := tr.Next()
			if err == io.EOF {
				return nil
			}
			if err != nil {
				return err
			}
			if h.Typeflag == tar.TypeReg && slices.Contains(names, filepath.Base(filepath.FromSlash(h.Name))) {
				got, err = readCapped(tr)
				return err
			}
		}
	})
	if err != nil {
		return nil, err
	}
	return got, nil
}

// File is one file of a copy.
type File struct {
	From string // where it was when it was copied
	To   string // where it is on this PC
}

// Left is a file that could not be put back, and why.
type Left struct {
	File
	Why string
	// Damaged is one that does not come out of the copy, whatever is done here.
	Damaged bool
}

// Restored is what a restore did.
type Restored struct {
	Written, Same int
	// Kept is files that were in the way and differed, moved aside rather than
	// overwritten: a key on disk that is not the one in the copy may be newer.
	Kept []string
	// Unprotect is files left as they are because the copy has no password
	// and the file on this PC does. Putting one back needs a yes.
	Unprotect []File
	// Moved is files that went somewhere else than they came from, such as into
	// this user's folder from that of one whom this PC does not have.
	Moved []string
	// Beside is files that differ from the one at their place, which this PC
	// signs in to storage with. That one stays where it is looked for, and To is
	// the name that the copy's has beside it.
	Beside []File
	// Left is what could not be put back. The others are, all the same.
	Left []Left
}

// Add counts what another restore did as well.
func (r *Restored) Add(o Restored) {
	r.Written, r.Same = r.Written+o.Written, r.Same+o.Same
	r.Kept, r.Unprotect = append(r.Kept, o.Kept...), append(r.Unprotect, o.Unprotect...)
	r.Moved, r.Beside, r.Left = append(r.Moved, o.Moved...), append(r.Beside, o.Beside...), append(r.Left, o.Left...)
}

// RestoreOptions is how keys are put back.
type RestoreOptions struct {
	// Unprotect lets a copy without a password replace a key that has one here.
	Unprotect bool
	// InUse reports a private key that this PC signs in to storage with. Nil is none.
	InUse func(path string) bool
	// Done is the places on this PC, in lower case, that a newer copy has seen to. Those
	// are passed over, and Restore adds the ones it sees to. Nil is a copy by itself.
	Done map[string]bool
	// Except is places on this PC that nothing goes to, and into which nothing does.
	Except []string
}

// again reports a place that was seen to before, and has it down as one from now on.
func (o RestoreOptions) again(path string) bool {
	path = strings.ToLower(path)
	done := o.Done[path]
	if o.Done != nil {
		o.Done[path] = true
	}
	return done
}

// inUse is that also of the public half of such a key.
func (o RestoreOptions) inUse(path string) bool {
	key, _ := halves(path)
	return o.InUse != nil && o.InUse(key)
}

// halves splits the name of a public key into that of its private one and ".pub". ssh looks
// for the one by the name of the other.
func halves(path string) (key, pub string) {
	if ext := filepath.Ext(path); strings.EqualFold(ext, ".pub") {
		return strings.TrimSuffix(path, ext), ext
	}
	return path, ""
}

// Restore puts the files under roots, which are paths as the copy has them,
// back where they belong on this PC.
//
// A file already there and identical is left alone. One that differs is moved
// aside to "<name>.before-restore", never overwritten: if the key on disk is
// not the key in the copy, it may be the newer one, and only the person can
// tell. Each file is written beside its destination and renamed into place, so
// an interrupted restore never leaves half a key.
//
// A key on this PC that has a password is never replaced by a copy without
// one unless opt says so: that would quietly undo the password. Such files are
// listed in Unprotect instead, for the caller to ask about.
//
// A file that cannot be put back is no reason to do without the others. The old
// PC may have had a drive that this one does not, and that ended every set-up
// from its stick before it had begun. An error is a copy that cannot be read.
func Restore(ctx context.Context, repo *restic.Repo, snapshot string, roots []string, opt RestoreOptions) (Restored, error) {
	var res Restored
	names := besides{}
	err := eachFile(ctx, repo, snapshot, func(f stored, r io.Reader) error {
		dest := repo.Place(f.path)
		if !under(f.path, roots) || under(dest, opt.Except) {
			return nil
		}
		data, err := readCapped(r)
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if opt.again(dest) {
			return nil
		}
		moved := dest != f.path
		if onStick(repo, dest) {
			// A stick gets the first letter that is free, and on a new PC that
			// is often the one of the old PC's second drive.
			res.Left = append(res.Left, Left{File: File{f.path, dest}, Why: "that is on a key stick, where anybody could read it"})
			return nil
		}
		if f.damaged {
			res.Left = append(res.Left, Left{File: File{f.path, dest}, Why: "what is stored of that is damaged, so only another copy can bring it back", Damaged: true})
			return nil
		}
		if !opt.Unprotect && locked(dest) && !policykey.IsProtected(data) {
			res.Unprotect = append(res.Unprotect, File{f.path, dest})
			return nil
		}
		if opt.inUse(dest) && names.away(dest, data) {
			to := names.of(dest, data)
			res.Beside = append(res.Beside, File{dest, to})
			dest = to
		}
		wrote, kept, err := put(dest, data, f.modTime)
		if err != nil {
			res.Left = append(res.Left, Left{File: File{f.path, dest}, Why: whyNot(dest, err)})
			return nil
		}
		if moved {
			res.Moved = append(res.Moved, dest)
		}
		switch {
		case !wrote:
			res.Same++
		default:
			res.Written++
			if kept != "" {
				res.Kept = append(res.Kept, kept)
			}
		}
		return nil
	})
	return res, err
}

// onStick reports whether path is on a stick with a key vault: the one that repo is on, or
// another. Somebody may have put a copy of such a folder on Windows' own drive, which is
// where keys belong all the same.
func onStick(repo *restic.Repo, path string) bool {
	windows, drive := os.Getenv("SystemDrive")+`\`, filepath.VolumeName(path)+`\`
	if !strings.EqualFold(drive, windows) && HasUSBVault(drive) {
		return true
	}
	own, ok := strings.CutSuffix(filepath.FromSlash(repo.URL), USBRepo(`\`))
	return ok && !strings.EqualFold(own+`\`, windows) && config.Covers(own+`\`, path)
}

// besides is which number a key has that went beside another, for both of its halves. One
// that went to its own place has none, and is in it all the same.
type besides map[string]int

// away reports that data has to go beside what is at path, where a key is that this PC signs
// in to storage with. The public half goes with the private one, which comes before it. ssh
// shows the server the one that it finds under the name of the other, and with somebody
// else's there it is turned away.
func (b besides) away(path string, data []byte) bool {
	key, ext := halves(path)
	n, seen := b[strings.ToLower(key)]
	if ext != "" && seen {
		return n > 0
	}
	have, err := os.ReadFile(path)
	other := err == nil && !bytes.Equal(have, data)
	if ext == "" && !other {
		b[strings.ToLower(key)] = 0
	}
	if ext != "" && errors.Is(err, fs.ErrNotExist) { // whose half this is nobody can tell
		_, err := os.Stat(key)
		return err == nil
	}
	return other
}

// of is the name for data beside the file at path: "id_ed25519_2" and "id_ed25519_2.pub".
func (b besides) of(path string, data []byte) string {
	key, ext := halves(path)
	name := func(n int, ext string) string { return fmt.Sprintf("%s_%d%s", key, n, ext) }
	half := ".pub"
	if ext != "" {
		half = ""
	}
	n := b[strings.ToLower(key)]
	for try := 2; n == 0; try++ {
		have, err := os.ReadFile(name(try, ext))
		_, other := os.Lstat(name(try, half))
		free := errors.Is(err, fs.ErrNotExist) && errors.Is(other, fs.ErrNotExist)
		if same := err == nil && bytes.Equal(have, data); free || same || try > 100 {
			n = try
			b[strings.ToLower(key)] = n
		}
	}
	return name(n, ext)
}

// whyNot says why a key could not be put at path, for a sentence that has the path.
func whyNot(path string, err error) string {
	if vol := filepath.VolumeName(path); len(vol) == 2 {
		if _, gone := os.Stat(vol + `\`); gone != nil {
			return "there is no drive " + vol + " on this PC"
		}
	}
	if errors.Is(err, fs.ErrPermission) {
		return "Windows does not let you write there"
	}
	return said(err)
}

// said is Windows' own words for why it did not do something, without what that was.
func said(err error) string {
	var link *os.LinkError
	var at *fs.PathError
	switch {
	case errors.As(err, &link):
		err = link.Err
	case errors.As(err, &at):
		err = at.Err
	}
	return strings.TrimSuffix(err.Error(), ".")
}

// put writes one restored file. It reports whether it wrote anything and,
// when a different file was in the way, where that file went. With an error
// that one is where it was.
//
// Both names it makes beside the destination — the file moved aside, and the
// one written before the rename — start with the destination's own name, so
// restic.Repo.Aside keeps them out of every backup, and restic.Repo.Never
// too for a key kept on USB only. Nothing removes the file moved aside; Check
// reports it until the person does.
func put(dest string, data []byte, mtime time.Time) (wrote bool, kept string, err error) {
	have, err := os.ReadFile(dest)
	there := err == nil
	switch {
	case there && bytes.Equal(have, data):
		return false, "", nil
	case !there && !errors.Is(err, fs.ErrNotExist):
		// Something is there that cannot be read. Writing over it would
		// destroy what may be the newer key.
		return false, "", fmt.Errorf("read the existing %s: %w", dest, err)
	}
	if err := makeFolder(filepath.Dir(dest)); err != nil {
		return false, "", err
	}
	tmp, err := os.CreateTemp(filepath.Dir(dest), filepath.Base(dest)+".restore-*")
	if err != nil {
		return false, "", err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	closeTo(tmpName)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return false, "", err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return false, "", err
	}
	if err := tmp.Close(); err != nil {
		return false, "", err
	}
	if there {
		if kept, err = asideName(dest); err != nil {
			return false, "", err
		}
		if err := os.Rename(dest, kept); err != nil {
			return false, "", fmt.Errorf("move the existing %s aside: %w", dest, err)
		}
	}
	if err := os.Rename(tmpName, dest); err != nil {
		if there && os.Rename(kept, dest) != nil {
			return false, "", fmt.Errorf("%v; the one that was there is %s now", err, kept)
		}
		return false, "", err
	}
	_ = os.Chtimes(dest, mtime, mtime)
	// Read back what landed, rather than trusting the write.
	back, err := os.ReadFile(dest)
	if err != nil {
		return true, kept, err
	}
	if !bytes.Equal(back, data) {
		return true, kept, fmt.Errorf("%s reads back differently from the copy", dest)
	}
	return true, kept, nil
}

// makeFolder makes dir for a key. In the user's own folder it is theirs alone by itself.
// Anywhere else it would have been open to every account on the PC, as the drive is.
func makeFolder(dir string) error {
	first := ""
	for at := dir; ; at = filepath.Dir(at) {
		if _, err := os.Stat(at); err == nil || at == filepath.Dir(at) {
			break
		}
		first = at
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if first != "" {
		closeTo(first)
	}
	return nil
}

// closeTo leaves a key, or the folder that was made for it, to whoever runs this, Windows
// and administrators alone. ssh does not take a key that anybody else can read. Some drives
// know no such thing, which is no reason to do without the key.
func closeTo(path string) {
	if home, err := os.UserHomeDir(); err == nil && config.Covers(home, path) {
		return
	}
	if err := restore.Private(path); err != nil {
		log.Printf("keys: %s could not be closed to other accounts: %v", path, err)
	}
}

// asideName is the first free "<dest>.before-restore[-n]".
func asideName(dest string) (string, error) {
	for i := 1; i <= 100; i++ {
		name := dest + ".before-restore"
		if i > 1 {
			name = fmt.Sprintf("%s-%d", name, i)
		}
		_, err := os.Lstat(name)
		if errors.Is(err, fs.ErrNotExist) {
			return name, nil
		}
		if err != nil {
			return "", fmt.Errorf("find a name to move %s aside to: %w", dest, err)
		}
	}
	return "", fmt.Errorf("%s has been moved aside 100 times; clear some of those out first", dest)
}

// Held is the newest snapshot holding one of the paths a vault copy was
// written from.
type Held struct {
	Root string // as that PC had it
	At   string // where it belongs on this one
	// PC is the other one that made the copy, or "" for this one's own.
	PC       string
	Snapshot restic.Snapshot
}

// Was is where the copy has what belongs at path on this PC, which is At or something in it.
func (h Held) Was(path string) string {
	rel, err := filepath.Rel(h.At, path)
	if err != nil {
		return h.Root
	}
	return filepath.Join(h.Root, rel)
}

// Holding finds, for every path the vault has ever been written from, the
// newest snapshot that holds it, this PC's first (see mineFirst) and then what
// each of the others has.
//
// Not simply the newest snapshot. A key removed from the PC is left out of
// every copy made after that, so the newest snapshot of a stick no longer has
// it — and a restore that only looked there would say the key is gone while
// the stick still holds it one snapshot back.
//
// Where this PC took another's place its older copies have the paths of that
// one. What belongs at one place here is one key, whichever they are.
func Holding(ctx context.Context, repo *restic.Repo) ([]Held, error) {
	snaps, err := tagged(ctx, repo, TagKeys)
	return holding(repo, snaps), err
}

func holding(repo *restic.Repo, snaps []restic.Snapshot) (out []Held) {
	seen := map[string]bool{}
	for _, s := range snaps {
		pc := PCOf(repo, s)
		for _, p := range roots(s) {
			at := repo.Place(p)
			key := strings.ToLower(pc + "|" + at)
			if !seen[key] {
				seen[key] = true
				out = append(out, Held{Root: p, At: at, PC: pc, Snapshot: s})
			}
		}
	}
	return out
}

// roots is the paths that a snapshot of keys was made from.
func roots(s restic.Snapshot) []string {
	out := make([]string, 0, len(s.Paths))
	for _, p := range s.Paths {
		if hasTag(s, TagFromMemory) {
			p = fromMemoryRoot(p)
		}
		out = append(out, filepath.Clean(p))
	}
	return out
}

// wereAt is where a snapshot has what belongs at path on this PC, which is nowhere if it
// has nothing from there.
func wereAt(repo *restic.Repo, s restic.Snapshot, path string) []string {
	var out []string
	for _, root := range roots(s) {
		at := repo.Place(root)
		if config.Covers(path, at) {
			out = append(out, root)
		} else if rel, err := filepath.Rel(at, path); err == nil && config.Covers(at, path) {
			out = append(out, filepath.Join(root, rel))
		}
	}
	return out
}

func hasTag(s restic.Snapshot, tag string) bool {
	for _, t := range s.Tags {
		if t == tag {
			return true
		}
	}
	return false
}

// fromMemoryRoot is the real path of a key written from memory.
//
// Such a snapshot is made with --stdin-filename "/C/Users/x/recovery.key", and
// the file lands in the tree exactly there. But restic records the snapshot's
// path as that name made absolute on the current drive — "C:\C\Users\x\
// recovery.key" — so the leading volume is dropped and the rest read back in
// snapshot form. Measured against restic 0.19.1 on 2026-11-08.
func fromMemoryRoot(p string) string {
	rest := strings.TrimPrefix(p, filepath.VolumeName(p))
	return restic.LocalPath(filepath.ToSlash(rest))
}

// HolderOf is the entry in held that covers a path of this PC.
func HolderOf(held []Held, path string) (Held, bool) {
	for _, h := range held {
		if config.Covers(h.At, path) {
			return h, true
		}
	}
	return Held{}, false
}

// Purge takes paths out of every keys snapshot this PC made in repo, keeping
// everything else in them, reclaims the space and then checks that none of
// them still holds one. It is how a key that was online before it was marked
// USB-only comes off the online copy without losing the other keys' history.
//
// Another PC's snapshots stay as they are. What it keeps at the same path may
// be a different key, and this its only copy. others names the PCs whose
// snapshots do hold something there, since if it is the same key it is still
// online.
func Purge(ctx context.Context, repo *restic.Repo, paths []string) (others []string, err error) {
	snaps, err := repo.Snapshots(ctx, TagKeys)
	if err != nil {
		return nil, fmt.Errorf("list the online copy: %w", err)
	}
	var ids, sp []string
	for _, p := range paths {
		sp = append(sp, restic.SnapshotPath(p))
	}
	for _, s := range snaps {
		if !mine(repo, s) {
			continue
		}
		ids = append(ids, s.ID)
		for _, p := range paths {
			for _, was := range wereAt(repo, s, p) {
				if was = restic.SnapshotPath(was); !slices.Contains(sp, was) {
					sp = append(sp, was)
				}
			}
		}
	}
	if len(ids) > 0 {
		if err := repo.RewriteOutOf(ctx, ids, sp); err != nil {
			return nil, fmt.Errorf("take the key out of the online copy: %w", err)
		}
		if err := repo.Prune(ctx, ""); err != nil {
			return nil, fmt.Errorf("reclaim the space: %w", err)
		}
	}

	// Listed again: a snapshot rewritten is a new one with an ID of its own.
	if snaps, err = repo.Snapshots(ctx, TagKeys); err != nil {
		return nil, fmt.Errorf("check the key is gone: %w", err)
	}
	made := map[string]restic.Snapshot{}
	for _, s := range snaps {
		made[s.ID] = s
	}
	for _, p := range paths {
		hits, err := repo.Find(ctx, TagKeys, filepath.Base(p))
		if err != nil {
			return nil, fmt.Errorf("check the key is gone: %w", err)
		}
		for _, h := range hits {
			for _, m := range h.Matches {
				if at := restic.LocalPath(m.Path); !config.Covers(p, at) && !config.Covers(p, repo.Place(at)) {
					continue
				}
				s, listed := made[h.Snapshot]
				if !listed || mine(repo, s) {
					return nil, fmt.Errorf("%s is still in backup %.8s after removal", p, h.Snapshot)
				}
				if !slices.Contains(others, s.Hostname) {
					others = append(others, s.Hostname)
				}
			}
		}
	}
	return others, nil
}

// HeldOnUSB reports whether a USB copy was recorded holding an item exactly
// as it is on this PC now. It is what the screen shows; RemoveFromPC does not
// rely on it, and reads the stick itself.
func HeldOnUSB(v *config.KeyVault, it config.KeyItem) bool {
	fp, ok, err := Fingerprint(it.Path)
	if err != nil || !ok {
		return false
	}
	for _, c := range v.USB() {
		if have, ok := c.Items[it.ID]; ok && have.SameFile(fp) && c.Fault == "" {
			return true
		}
	}
	return false
}

// RemoveFromPC deletes a USB-only item from this PC, once the stick in usb
// has been read and found to hold exactly what is on the PC now.
//
// The stick itself, read now, and not a record of an earlier copy: the record
// may be months old and the stick since lost or reformatted, and sizes and
// times cannot tell a key from a different key of the same size copied in
// with its old date.
//
// Each file is overwritten before it is removed. On an SSD that is a courtesy
// rather than a guarantee — the drive decides where the blocks go — so it is
// not described as a secure erase anywhere it is shown.
//
// All of it leaves its place first, in one step that Windows takes or refuses
// as a whole, and is overwritten where it is then. Overwritten in its place, a
// file that another program had open stayed there full of zeros and passed for
// a newer key, which the next copy put before the real one. And of a folder
// with a read-only file in it, the files before that one were gone.
//
// An error means that the key is where it was, unless it is a StillThereError.
func RemoveFromPC(ctx context.Context, v *config.KeyVault, id string, usb *restic.Repo) error {
	it, ok := v.Item(id)
	if !ok {
		return fmt.Errorf("no key %q in the vault", id)
	}
	if !it.USBOnly {
		return fmt.Errorf("%s is not kept on USB only, so it stays on this PC", it.Name)
	}
	if path := BehindLink(it.Path); path != it.Path {
		return fmt.Errorf("%s was not removed, because %s is a link to %s now. Copy it to the stick again first",
			it.Name, it.Path, path)
	}
	was, ok, err := Fingerprint(it.Path)
	if err != nil {
		return err
	} else if !ok {
		return nil // already gone
	}
	if _, err := FinishRemoval(it.Path); err != nil {
		return fmt.Errorf("%s was not removed, because Windows still holds on to %s from the last time (%s)",
			it.Name, strings.Join(unremoved(it.Path), ", "), said(err))
	}
	// What adding a password left beside the key goes first, or the removal
	// does not happen. An old copy without a password, left there because a
	// virus scanner held it when it should have been wiped, would otherwise
	// stay on this PC after the key itself was removed — and the next sweep
	// put it back in the key's place.
	if _, err := SweepLeftovers(it.Path, false); err != nil {
		return fmt.Errorf("%s was not removed: tidying what was left beside it failed: %w", it.Name, err)
	}
	if left, err := leftoversBeside(it.Path); err != nil {
		return err
	} else if len(left) > 0 {
		return fmt.Errorf("%s was not removed, because an older copy of it is still beside it: %s — "+
			"delete that once you are sure it is not needed", it.Name, strings.Join(left, ", "))
	}
	held, err := Holding(ctx, usb)
	if err != nil {
		return err
	}
	h, ok := HolderOf(held, it.Path)
	if !ok {
		return fmt.Errorf("the stick does not hold %s — copy it there first", it.Name)
	}
	if _, _, err := verify(ctx, usb, h.Snapshot.ID, []string{it.Path}, nil); err != nil {
		return fmt.Errorf("%s was not removed, because the stick's copy does not match it: %w", it.Name, err)
	}
	if now, _, err := Fingerprint(it.Path); err != nil || !now.SameFile(was) {
		return fmt.Errorf("%s was not removed, because it changed while the stick was read. Copy it to the stick again first", it.Name)
	}
	gone := it.Path + sufRemoving + randomTag()
	if err := os.Rename(it.Path, gone); err != nil {
		return fmt.Errorf("%s was not removed, because Windows does not let go of it (%s). If another program has it open, "+
			"close that and try again", it.Name, said(err))
	}
	if err := destroy(gone, patience); err != nil {
		return &StillThereError{Name: it.Name, At: gone, Err: err}
	}
	return nil
}

// StillThereError is a key that is out of its place, of which Windows did not let all be
// deleted. FinishRemoval goes on with that.
type StillThereError struct {
	Name, At string
	Err      error
}

func (e *StillThereError) Error() string {
	return fmt.Sprintf("%s is out of its place, but Windows did not let all of it be deleted (%s). "+
		"What is left is at %s. Spareshelf tries again whenever you open Keys", e.Name, said(e.Err), e.At)
}

func (e *StillThereError) Unwrap() error { return e.Err }

// FinishRemoval deletes what a removal has left of the key at path, because the PC went off or
// another program had it open. It had been compared with the stick by then.
func FinishRemoval(path string) (did []string, err error) {
	for _, p := range unremoved(path) {
		if derr := destroy(p, 0); derr != nil {
			err = errors.Join(err, derr)
			continue
		}
		did = append(did, "finished removing "+p)
	}
	return did, err
}

// unremoved is what is still there of the key at path since it was taken off this PC.
func unremoved(path string) (left []string) {
	dir, base := filepath.Split(filepath.Clean(path))
	all, _ := os.ReadDir(dir)
	for _, e := range all {
		tag, ok := strings.CutPrefix(strings.ToLower(e.Name()), strings.ToLower(base+sufRemoving))
		if ok && len(tag) == len(randomTag()) && strings.Trim(tag, "0123456789abcdef") == "" {
			left = append(left, filepath.Join(dir, e.Name()))
		}
	}
	return left
}

// patience is how long a file that another program has open is tried again. Virus scanners
// look at whatever has moved, for a moment.
const patience = 2 * time.Second

// destroy overwrites and deletes a file, or a folder with all that is in it. Files that cannot
// be overwritten in that time stay, and the others go.
func destroy(path string, wait time.Duration) error {
	all, failed := files(path)
	if errors.Is(failed, fs.ErrNotExist) {
		return nil
	}
	until := time.Now().Add(wait)
	for _, f := range all {
		err := wipe(f)
		for err != nil && !errors.Is(err, fs.ErrNotExist) && time.Now().Before(until) {
			time.Sleep(100 * time.Millisecond)
			err = wipe(f)
		}
		if failed == nil && !errors.Is(err, fs.ErrNotExist) {
			failed = err
		}
	}
	if failed != nil {
		return failed
	}
	return os.RemoveAll(path)
}

func wipe(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	_ = os.Chmod(path, 0o600) // a read-only file could not be overwritten
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	zero := make([]byte, 32<<10)
	for left := info.Size(); left > 0; {
		n := int64(len(zero))
		if left < n {
			n = left
		}
		if _, err := f.Write(zero[:n]); err != nil {
			f.Close()
			return err
		}
		left -= n
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Remove(path)
}

// VerifyCopy reads a copy back in full without writing to it, and checks it
// still holds what rec says it does.
//
// A stick that only gets written to is only checked when written to. One
// kept in a drawer for a year, the only home of a USB-only key, counted as
// safe the whole time: flash loses charge, and where only the folder was
// deleted, the stick still has the serial that the record knows it by. This
// reads every byte, and then looks for each key the record says is there.
//
// What is not there it says in a LostError. Any other error is of a copy that is broken, if
// restic.Damaged says so of it, or one that could not be looked at.
func VerifyCopy(ctx context.Context, repo *restic.Repo, items []config.KeyItem, rec config.KeyCopy) error {
	if err := repo.Check(ctx, "100%", func(restic.Event) {}); err != nil {
		if restic.IsWrongPassword(err) {
			return ErrWrongPassword
		}
		return fmt.Errorf("the copy failed its integrity check: %w", err)
	}
	snaps, err := tagged(ctx, repo)
	if err != nil {
		return err
	}
	items = slices.DeleteFunc(slices.Clone(items), func(it config.KeyItem) bool {
		_, ok := rec.Items[it.ID]
		return !ok
	})
	// Another PC that made the vault anew has keys at the same places, and passwords.
	if rec.Snapshot != "" && !slices.ContainsFunc(snaps, func(s restic.Snapshot) bool {
		return mine(repo, s) || s.ID == rec.Snapshot || s.Original == rec.Snapshot
	}) {
		snaps = nil
	}
	there, err := newestOf(ctx, repo, holding(repo, with(snaps, TagKeys)), items)
	if err != nil {
		return err
	}
	var lost LostError
	for _, it := range items {
		// A single key file is compared by size too. A folder is not: its
		// record counts what was on the PC, and files the vault leaves out
		// on purpose are in that count but not in the copy.
		has, ok := there[it.ID]
		if want := rec.Items[it.ID]; !ok || want.Files == 1 && has.Files == 1 && has.Bytes != want.Bytes {
			lost.IDs, lost.Names = append(lost.IDs, it.ID), append(lost.Names, it.Name)
		}
	}
	lost.Passwords = rec.Passwords && len(with(snaps, TagPasswords)) == 0
	if len(lost.IDs) > 0 || lost.Passwords {
		return &lost
	}
	return nil
}

// HeldThere is what repo has of each of items, by its ID, as Fingerprint has it of a file or
// folder here. An item that it has nothing of is not among them.
func HeldThere(ctx context.Context, repo *restic.Repo, items []config.KeyItem) (map[string]config.Fingerprint, error) {
	if len(items) == 0 {
		return nil, nil
	}
	held, err := Holding(ctx, repo)
	if err != nil {
		return nil, err
	}
	return newestOf(ctx, repo, held, items)
}

func newestOf(ctx context.Context, repo *restic.Repo, held []Held, items []config.KeyItem) (map[string]config.Fingerprint, error) {
	out, listed := map[string]config.Fingerprint{}, map[string][]Entry{}
	for _, it := range items {
		h, ok := HolderOf(held, it.Path)
		if !ok {
			continue
		}
		entries, ok := listed[h.Snapshot.ID]
		if !ok {
			var err error
			if entries, err = Contents(ctx, repo, h.Snapshot.ID); err != nil {
				return nil, err
			}
			listed[h.Snapshot.ID] = entries
		}
		if fp := InCopy(repo, entries, it.Path); fp.Files > 0 {
			out[it.ID] = fp
		}
	}
	return out, nil
}

// LostError is a copy that is whole, and does not hold all that was recorded of it.
type LostError struct {
	IDs, Names []string // of the keys
	Passwords  bool     // of the storage
}

func (e *LostError) Error() string {
	what := e.Names
	if e.Passwords {
		what = append(slices.Clone(what), "the passwords of your storage")
	}
	return fmt.Sprintf("the copy no longer holds %s as Spareshelf recorded it", list(what))
}

// with is those of snapshots that carry a tag.
func with(snaps []restic.Snapshot, tag string) []restic.Snapshot {
	return slices.DeleteFunc(slices.Clone(snaps), func(s restic.Snapshot) bool { return !hasTag(s, tag) })
}

// InCopy is what a snapshot with these entries has of what belongs at path on this PC, as
// Fingerprint has it of a file or folder here. Of which one file is damaged, it has nothing to
// count on.
func InCopy(repo *restic.Repo, entries []Entry, path string) config.Fingerprint {
	var fp config.Fingerprint
	for _, e := range entries {
		if !config.Covers(path, repo.Place(e.Path)) {
			continue
		}
		if e.Damaged {
			return config.Fingerprint{}
		}
		fp.Files++
		fp.Bytes += e.Bytes
		fp.Newest = max(fp.Newest, seconds(e.ModTime))
		fp.Locked = e.Locked
	}
	fp.Locked = fp.Locked && fp.Files == 1
	return fp
}
