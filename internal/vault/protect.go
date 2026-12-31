package vault

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/policykey"
	"github.com/catualus/spareshelf/internal/restic"
)

// Putting a password on a policy key, on this PC or on a stick, and taking
// the copies without one away afterwards.

// Names a protection leaves beside a key for as long as it takes. Both start
// with the key's own name, so restic.Repo.Never keeps them out of backups the
// same way it keeps the key out, and SweepLeftovers can find them.
const (
	sufProtecting  = ".protecting-"
	sufUnprotected = ".unprotected-"
	// sufRemoving is what is taken off this PC, until all of it is deleted.
	// FinishRemoval finds it.
	sufRemoving = ".removing-"
)

// ProtectFile puts a password on the key file at path, in place.
//
// The protected file is written beside the key, read back and opened with the
// password, and only then swapped in: the old file is renamed aside, the new
// one renamed into its place, and the old one overwritten and deleted. A crash
// at any point leaves either the old key or the new one under the key's name,
// and at most a leftover that SweepLeftovers settles.
func ProtectFile(path, password string) error {
	plain, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	defer zero(plain)
	if policykey.Inspect(plain) == policykey.Protected {
		return policykey.ErrProtected
	}
	key, err := policykey.PlainKey(plain)
	if err != nil {
		return err
	}
	prot, err := policykey.Protect(plain, password)
	if err != nil {
		return err
	}

	tag := randomTag()
	next := path + sufProtecting + tag
	aside := path + sufUnprotected + tag
	if err := writeSynced(next, prot); err != nil {
		os.Remove(next)
		return fmt.Errorf("nothing was changed: %w", err)
	}
	back, err := os.ReadFile(next)
	if err == nil && !bytes.Equal(back, prot) {
		err = errors.New("the protected file read back differently")
	}
	if err == nil {
		k2, oerr := policykey.Open(back, password)
		switch {
		case oerr != nil:
			err = oerr
		case !policykey.Same(key, k2):
			err = errors.New("the protected file holds a different key")
		}
	}
	if err != nil {
		os.Remove(next)
		return fmt.Errorf("nothing was changed: %w", err)
	}
	if err := os.Rename(path, aside); err != nil {
		os.Remove(next)
		return fmt.Errorf("nothing was changed: %w", err)
	}
	if err := os.Rename(next, path); err != nil {
		// Put the old key back where it was.
		if rerr := os.Rename(aside, path); rerr != nil {
			return fmt.Errorf("the key is at %s — move it back to %s by hand: %v", aside, path, err)
		}
		os.Remove(next)
		return fmt.Errorf("nothing was changed: %w", err)
	}
	// The key has its password now. If the old file cannot be wiped this
	// moment — a virus scanner holding it, say — that is not a failure of
	// what was asked: SweepLeftovers wipes it the next time the Keys screen
	// is read, and restic.Repo.Aside keeps it out of every backup meanwhile.
	if err := wipe(aside); err != nil {
		log.Printf("vault: %s has its password; the old file %s is left for the next sweep: %v", path, aside, err)
	}
	return nil
}

func randomTag() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func writeSynced(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// zero overwrites a buffer that held a key without a password, so the copy in
// this process's memory goes when it is done with rather than when the
// collector gets to it.
func zero(b []byte) {
	for i := range b {
		b[i] = 0
	}
}

// SweepLeftovers settles what a protection interrupted by a crash left beside
// the key at path, and reports what it did:
//
//   - the key is missing and the old one is aside: the old one goes back, so
//     the key is never lost — it has no password again, and says so;
//   - the key has its password: the old copy aside is overwritten and deleted;
//   - a protected file that was never swapped in is deleted.
//
// keptOff is a key meant to be missing (see KeptOffPC). Its old copy is not
// put back: the sweep runs every time the Keys screen is read and cannot
// otherwise tell a crash from a removal, and putting it back undid both the
// removal and the password — a key kept on USB only, back on this PC with
// no password. The copy aside is left where it is, kept out of backups by
// restic.Repo.Aside, for the person to deal with.
func SweepLeftovers(path string, keptOff bool) ([]string, error) {
	dir, base := filepath.Split(path)
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var asides, nexts []string
	for _, e := range entries {
		name := e.Name()
		switch {
		case strings.HasPrefix(strings.ToLower(name), strings.ToLower(base+sufUnprotected)):
			asides = append(asides, filepath.Join(dir, name))
		case strings.HasPrefix(strings.ToLower(name), strings.ToLower(base+sufProtecting)):
			nexts = append(nexts, filepath.Join(dir, name))
		}
	}
	if len(asides)+len(nexts) == 0 {
		return nil, nil
	}
	slices.Sort(asides)
	var did []string
	_, statErr := os.Stat(path)
	missing := errors.Is(statErr, fs.ErrNotExist)
	// A protection that stopped between its two renames leaves the key moved
	// aside and the protected file, already verified, beside it under the
	// same tag. For a key that may be on this PC the old key simply goes back
	// (below). For one meant to be kept off it, that would put a copy with no
	// password back, and deleting the unfinished file — as is done otherwise —
	// left no key at all: so the protected file goes into place instead. The
	// key was on the PC when its protection started.
	if missing && keptOff {
		lower := strings.ToLower(base)
		for i, n := range nexts {
			tag := strings.ToLower(filepath.Base(n))[len(lower+sufProtecting):]
			matched := false
			for _, a := range asides {
				if strings.ToLower(filepath.Base(a))[len(lower+sufUnprotected):] == tag {
					matched = true
					break
				}
			}
			if !matched {
				continue
			}
			if err := os.Rename(n, path); err != nil {
				return did, err
			}
			did = append(did, "finished an interrupted protection: put the protected key at "+path)
			nexts = append(nexts[:i], nexts[i+1:]...)
			missing = false
			break
		}
	}
	if missing && keptOff && len(asides) > 0 {
		did = append(did, "left alone a copy without a password beside a key kept off this PC: "+
			strings.Join(asides, ", "))
	}
	if missing && !keptOff && len(asides) > 0 {
		if err := os.Rename(asides[len(asides)-1], path); err != nil {
			return did, err
		}
		did = append(did, "put the key without a password back at "+path)
		asides = asides[:len(asides)-1]
	}
	if locked(path) {
		for _, a := range asides {
			if err := wipe(a); err != nil {
				return did, err
			}
			did = append(did, "removed a leftover copy without a password: "+a)
		}
	}
	for _, n := range nexts {
		if err := os.Remove(n); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return did, err
		}
		did = append(did, "removed an unfinished protected file: "+n)
	}
	return did, nil
}

// KeptOffPC reports a key that is meant not to be on this PC: one Spareshelf
// removed after a checked USB copy, or one kept on USB only that a stick is
// recorded as holding — the person may have moved it off by hand.
func KeptOffPC(v *config.KeyVault, it config.KeyItem) bool {
	if !it.RemovedAt.IsZero() {
		return true
	}
	if !it.USBOnly || v == nil {
		return false
	}
	for _, c := range v.USB() {
		if _, ok := c.Items[it.ID]; ok {
			return true
		}
	}
	return false
}

// leftoversBeside lists what a protection or a restore left beside the key at
// path: old copies and unfinished new ones alike.
func leftoversBeside(path string) ([]string, error) {
	dir, base := filepath.Split(path)
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var out []string
	for _, e := range entries {
		name := strings.ToLower(e.Name())
		b := strings.ToLower(base)
		if strings.HasPrefix(name, b+sufUnprotected) || strings.HasPrefix(name, b+sufProtecting) ||
			strings.HasPrefix(name, b+".before-restore") || strings.HasPrefix(name, b+".restore-") {
			out = append(out, filepath.Join(dir, e.Name()))
		}
	}
	return out, nil
}

// ReadKey reads the single file at path out of a snapshot, into memory. path is where it is
// on this PC, or where the one that made the copy had it.
func ReadKey(ctx context.Context, repo *restic.Repo, snapshot, path string) ([]byte, error) {
	want := strings.ToLower(entryName(path))
	is := func(name string) bool {
		return strings.ToLower(strings.TrimPrefix(name, "/")) == want ||
			strings.ToLower(entryName(repo.Place(localPath(name)))) == want
	}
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
			if h.Typeflag == tar.TypeReg && is(h.Name) {
				got, err = readCapped(tr)
				return err
			}
		}
	})
	if err != nil {
		return nil, err
	}
	if got == nil {
		return nil, fmt.Errorf("%w: %s", ErrNotHeld, path)
	}
	return got, nil
}

// ErrNotHeld is a snapshot that does not hold the key asked for — taken out
// of it already, or never in it.
var ErrNotHeld = errors.New("the copy does not hold")

// WriteFromMemory stores data in repo as the file at path, without it ever
// being a file on this PC, then reads it back and compares.
//
// It is how a USB-only key gets its password: the key comes off the stick
// into memory, is protected there, and goes back the same way. A temporary
// file, however private its folder, is a plaintext key on this PC's disk for
// as long as it exists and wherever its blocks go after.
func WriteFromMemory(ctx context.Context, repo *restic.Repo, path string, data []byte) (string, error) {
	sum, err := repo.BackupStdin(ctx, restic.SnapshotPath(path), data, []string{TagKeys, TagFromMemory})
	if err != nil {
		return "", fmt.Errorf("write the key to the copy: %w", err)
	}
	if err := repo.Check(ctx, "100%", func(restic.Event) {}); err != nil {
		return "", fmt.Errorf("the copy failed its integrity check: %w", err)
	}
	back, err := ReadKey(ctx, repo, sum.SnapshotID, path)
	if err != nil {
		return "", err
	}
	if !bytes.Equal(back, data) {
		return "", errors.New("the key read back from the copy differently from what was written")
	}
	return sum.SnapshotID, nil
}

// Version is one snapshot's copy of a key.
type Version struct {
	Snapshot restic.Snapshot
	Locked   bool
	Data     []byte
}

// Versions reads every copy of the key at path that repo holds: this PC's, the newest
// first, and then those of others.
func Versions(ctx context.Context, repo *restic.Repo, path string) ([]Version, error) {
	snaps, err := tagged(ctx, repo, TagKeys)
	if err != nil {
		return nil, err
	}
	var out []Version
	for _, s := range snaps {
		if len(wereAt(repo, s, path)) == 0 {
			continue
		}
		data, err := ReadKey(ctx, repo, s.ID, path)
		if errors.Is(err, ErrNotHeld) {
			continue // taken out of this snapshot already
		}
		if err != nil {
			// A dropped connection must not read as "no such version": the
			// check after a cleanup would pass on a copy it never saw.
			return nil, fmt.Errorf("read backup %.8s: %w", s.ID, err)
		}
		out = append(out, Version{Snapshot: s, Locked: policykey.IsProtected(data), Data: data})
	}
	return out, nil
}

// PurgeUnlocked takes the copies of the key at path that have no password out
// of every snapshot in repo, keeping everything else in those snapshots. It
// reports how many snapshots it changed, and how many older copies it kept
// because they hold a different key.
//
// It opens the newest copy with the key's password first, and refuses unless
// that works: removing the old copies leaves the password as the only way in,
// so it has to be the right one. Only copies of that same key go — an older
// copy of a different key, from before it was replaced, is somebody's only
// copy of it. Afterwards it checks the newest copy is still there, byte for
// byte: removing the old ones must never remove the last good one.
func PurgeUnlocked(ctx context.Context, repo *restic.Repo, path, password string) (removed, kept int, err error) {
	vs, err := Versions(ctx, repo, path)
	if err != nil {
		return 0, 0, err
	}
	if len(vs) == 0 {
		return 0, 0, errors.New("this copy holds no version of that key")
	}
	if !vs[0].Locked {
		return 0, 0, errors.New("the newest copy here has no password yet, so nothing was removed — " +
			"put the password on first")
	}
	key, err := policykey.Open(vs[0].Data, password)
	if err != nil {
		return 0, 0, errors.New("that is not the key's password, so nothing was removed")
	}
	good := vs[0].Data
	ids, at := []string(nil), []string{restic.SnapshotPath(path)}
	for _, v := range vs {
		if v.Locked {
			continue
		}
		old, perr := policykey.PlainKey(v.Data)
		zero(v.Data)
		if perr != nil || !policykey.Same(old, key) {
			kept++
			continue
		}
		ids = append(ids, v.Snapshot.ID)
		for _, was := range wereAt(repo, v.Snapshot, path) {
			if was = restic.SnapshotPath(was); !slices.Contains(at, was) {
				at = append(at, was)
			}
		}
	}
	if len(ids) == 0 {
		return 0, kept, nil
	}
	if err := repo.RewriteOutOf(ctx, ids, at); err != nil {
		return 0, kept, fmt.Errorf("take out the copies without a password: %w", err)
	}
	if err := repo.Prune(ctx, ""); err != nil {
		return 0, kept, fmt.Errorf("reclaim the space: %w", err)
	}
	after, err := Versions(ctx, repo, path)
	if err != nil {
		return 0, kept, err
	}
	if len(after) == 0 || !bytes.Equal(after[0].Data, good) {
		return 0, kept, errors.New("the copy with a password is not as it was after the cleanup — check this copy")
	}
	for _, v := range after {
		if v.Locked {
			continue
		}
		old, perr := policykey.PlainKey(v.Data)
		zero(v.Data)
		if perr == nil && policykey.Same(old, key) {
			return 0, kept, fmt.Errorf("backup %.8s still holds the key without a password", v.Snapshot.ID)
		}
	}
	return len(ids), kept, nil
}

// SameKeyAs reports whether a key file — with a password or without — holds
// key. password opens it when it has one.
func SameKeyAs(data []byte, password string, key *ecdsa.PrivateKey) (bool, error) {
	switch policykey.Inspect(data) {
	case policykey.Plain:
		k, err := policykey.PlainKey(data)
		if err != nil {
			return false, err
		}
		return policykey.Same(k, key), nil
	case policykey.Protected:
		k, err := policykey.Open(data, password)
		if err != nil {
			return false, err
		}
		return policykey.Same(k, key), nil
	}
	return false, policykey.ErrNotAKey
}
