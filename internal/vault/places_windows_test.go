package vault

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/policykey"
	"github.com/catualus/spareshelf/internal/restic"
)

// The user of a new PC often goes by another name there. The keys that were copied on the old
// one are in their folder now, and what was copied then and since is one key all the same: to
// check it, to give it a password, and to take it out of the online copy.
func TestAKeyIsTheSameUnderAnotherUsersName(t *testing.T) {
	bin := resticBin(t)
	ctx := t.Context()
	users := t.TempDir()
	was, home := filepath.Join(users, "sam"), filepath.Join(users, "samantha")
	in := func(home string) []config.KeyItem {
		return []config.KeyItem{
			{ID: "ssh", Name: "SSH keys", Path: filepath.Join(home, ".ssh")},
			{ID: "ops", Name: "ops key", Path: filepath.Join(home, "keys", "ops.key"), Policy: true},
		}
	}
	old, now := in(was), in(home)
	write(t, filepath.Join(was, ".ssh", "id_dummy"), "DUMMY SSH KEY\n")
	write(t, filepath.Join(home, "here.txt"), "")
	dummyPolicyKey(t, old[1].Path)
	repo := repoAt(t, bin, filepath.Join(t.TempDir(), "online"), "correct horse battery", nil)
	repo.Host = "DESK"
	first, err := Write(ctx, repo, old, WriteOptions{Create: true})
	if err != nil {
		t.Fatal(err)
	}

	if err := os.RemoveAll(was); err != nil {
		t.Fatal(err)
	}
	t.Setenv("USERPROFILE", home)
	repo.Here = new(config.Config).Here

	held, err := Holding(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	var roots []string
	for _, it := range now {
		h, ok := HolderOf(held, it.Path)
		if !ok || h.At != it.Path || h.PC != "" {
			t.Errorf("%s: held as %+v", it.Name, h)
		}
		roots = append(roots, h.Root)
	}
	if want := []string{old[0].Path, old[1].Path}; len(held) != 2 || !slices.Equal(roots, want) {
		t.Fatalf("the copy has %q, want %q", roots, want)
	}
	r, err := Restore(ctx, repo, first.Snapshot, roots, RestoreOptions{})
	if err != nil || r.Written != 2 || len(r.Moved) != 2 || len(r.Left) > 0 {
		t.Fatalf("put back: %+v, %v", r, err)
	}
	if read(t, filepath.Join(home, ".ssh", "id_dummy")) != "DUMMY SSH KEY\n" {
		t.Error("the key is not the one that was copied")
	}
	if _, err := os.Stat(was); err == nil {
		t.Error("a folder was made for a user who is not on this PC")
	}
	if err := VerifyCopy(ctx, repo, now, config.KeyCopy{Items: first.Items}); err != nil {
		t.Errorf("the copy that they came from: %v", err)
	}
	entries, err := Contents(ctx, repo, first.Snapshot)
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range now {
		if got := InCopy(repo, entries, it.Path); got != first.Items[it.ID] {
			t.Errorf("%s: the copy has %+v of it, and %+v was copied", it.Name, got, first.Items[it.ID])
		}
	}

	// From here on it is copied from where it is now.
	if err := ProtectFile(now[1].Path, keyPW); err != nil {
		t.Fatal(err)
	}
	time.Sleep(1100 * time.Millisecond) // a newer snapshot, by restic's clock
	second, err := Write(ctx, repo, now, WriteOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if held, err = Holding(ctx, repo); err != nil || len(held) != 2 ||
		held[0].Snapshot.ID != second.Snapshot || held[1].Snapshot.ID != second.Snapshot {
		t.Errorf("not each key once, from the newest copy: %+v, %v", held, err)
	}
	vs, err := Versions(ctx, repo, now[1].Path)
	if err != nil || len(vs) != 2 || !vs[0].Locked || vs[1].Locked {
		t.Fatalf("%d copies of the key, %v", len(vs), err)
	}
	if n, kept, err := PurgeUnlocked(ctx, repo, now[1].Path, keyPW); err != nil || n != 1 || kept != 0 {
		t.Fatalf("taking out the copy without a password: %d, %d, %v", n, kept, err)
	}
	if vs, err = Versions(ctx, repo, now[1].Path); err != nil || len(vs) != 1 || !policykey.IsProtected(vs[0].Data) {
		t.Errorf("%d copies are left, %v", len(vs), err)
	}
	if others, err := Purge(ctx, repo, []string{now[0].Path}); err != nil || len(others) > 0 {
		t.Errorf("take the SSH keys out: %q, %v", others, err)
	}
	snaps, err := repo.Snapshots(ctx, TagKeys)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range snaps {
		if has, err := Contents(ctx, repo, s.ID); err != nil ||
			slices.ContainsFunc(has, func(e Entry) bool { return strings.Contains(e.Path, ".ssh") }) {
			t.Errorf("backup %.8s still has the SSH keys: %q, %v", s.ID, paths(has), err)
		}
	}
}

// What another PC copied to the same stick is told apart by whose it is, also where both had
// it in the same place.
func TestEveryPCsKeysAreOnTheList(t *testing.T) {
	bin := resticBin(t)
	d := dummyKeys(t)
	dir := filepath.Join(t.TempDir(), "stick")
	for i, pc := range []string{"LAPTOP", "DESK", "DESK"} {
		repo := repoAt(t, bin, dir, "vault password", nil)
		repo.Host = pc
		if _, err := Write(t.Context(), repo, d.items[:1], WriteOptions{USB: true, Create: i == 0}); err != nil {
			t.Fatal(err)
		}
	}
	repo := repoAt(t, bin, dir, "vault password", nil)
	repo.Host = "DESK"
	held, err := Holding(t.Context(), repo)
	if err != nil {
		t.Fatal(err)
	}
	var of []string
	for _, h := range held {
		of = append(of, h.PC)
	}
	if !slices.Equal(of, []string{"", "LAPTOP"}) {
		t.Errorf("the keys are of %q", of)
	}
}

// One key that has no place on this PC was the end of every set-up from a stick: the old PC
// had a drive that this one does not, or it is the stick that has its letter here.
func TestAKeyThatCannotBePutBackDoesNotStopTheOthers(t *testing.T) {
	bin := resticBin(t)
	d := dummyKeys(t)
	stick := t.TempDir()
	if err := os.MkdirAll(filepath.Join(stick, USBFolder), 0o700); err != nil {
		t.Fatal(err)
	}
	repo := repoAt(t, bin, USBRepo(stick), "vault password", nil)
	res, err := Write(t.Context(), repo, d.items, WriteOptions{USB: true, Create: true})
	if err != nil {
		t.Fatal(err)
	}
	gone := freeLetter(t, filepath.VolumeName(os.Getenv("SystemRoot")))
	onIt := filepath.Join(stick, "keys", "recovery.key")
	repo.Here = func(p string) string {
		switch p {
		case d.ops:
			return gone + `keys\ops.key`
		case d.recovery:
			return onIt
		}
		return p
	}
	if err := os.RemoveAll(d.dir); err != nil {
		t.Fatal(err)
	}
	// Another program has this one open.
	write(t, d.release, "A NEWER KEY\n")
	name, _ := windows.UTF16PtrFromString(d.release)
	h, err := windows.CreateFile(name, windows.GENERIC_READ, windows.FILE_SHARE_READ, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	r, err := Restore(t.Context(), repo, res.Snapshot, []string{d.dir}, RestoreOptions{})
	_ = windows.CloseHandle(h)
	if err != nil {
		t.Fatal(err)
	}
	if r.Written != 2 || read(t, filepath.Join(d.ssh, "id_dummy")) != "DUMMY SSH KEY\n" {
		t.Errorf("the others were not put back: %+v", r)
	}
	why := map[string]string{}
	for _, l := range r.Left {
		why[l.From] = l.To + ": " + l.Why
	}
	for path, want := range map[string]string{
		d.ops:      gone + `keys\ops.key: there is no drive ` + gone[:2] + " on this PC",
		d.recovery: onIt + ": that is on a key stick",
		d.release:  d.release + ": The process cannot access the file",
	} {
		if !strings.HasPrefix(why[path], want) {
			t.Errorf("%s was left out because of %q, want %q", path, why[path], want)
		}
	}
	if len(r.Left) != 3 {
		t.Errorf("left out: %+v", r.Left)
	}
	if _, err := os.Stat(filepath.Dir(onIt)); err == nil {
		t.Error("a key was put on the stick, where anybody can read it")
	}
	if got := names(t, filepath.Dir(d.release)); read(t, d.release) != "A NEWER KEY\n" || len(got) != 1 {
		t.Errorf("the one that was open is not as it was: %q", got)
	}
}

// ssh looks for the key of storage by its name. The one that opens this PC's own storage stays
// under it when a stick has another by the same name, and that one goes beside it, both halves
// under one name.
func TestAKeyThatThisPCUsesStaysWhereItIs(t *testing.T) {
	bin := resticBin(t)
	d := dummyKeys(t)
	repo := repoAt(t, bin, filepath.Join(t.TempDir(), "stick"), "vault password", nil)
	res, err := Write(t.Context(), repo, d.items, WriteOptions{USB: true, Create: true})
	if err != nil {
		t.Fatal(err)
	}
	id := filepath.Join(d.ssh, "id_dummy")
	write(t, id, "THE KEY OF THIS PC\n")
	write(t, id+".pub", "ssh-ed25519 THIS PC\n")
	write(t, id+"_2.pub", "ssh-ed25519 SOMEBODY\n")
	restore := func() Restored {
		t.Helper()
		r, err := Restore(t.Context(), repo, res.Snapshot, []string{d.ssh},
			RestoreOptions{InUse: func(p string) bool { return strings.EqualFold(p, id) }})
		if err != nil || len(r.Left)+len(r.Kept) > 0 {
			t.Fatalf("%+v, %v", r, err)
		}
		return r
	}
	for i, written := range []int{2, 0} { // the second time they are there already
		r := restore()
		if len(r.Beside) != 2 || r.Beside[0].To != id+"_3" || r.Beside[1].To != id+"_3.pub" || r.Written != written {
			t.Errorf("time %d: %+v", i+1, r)
		}
	}
	for path, want := range map[string]string{
		id: "THE KEY OF THIS PC\n", id + ".pub": "ssh-ed25519 THIS PC\n", id + "_2.pub": "ssh-ed25519 SOMEBODY\n",
		id + "_3": "DUMMY SSH KEY\n", id + "_3.pub": "ssh-ed25519 DUMMY\n",
	} {
		if got := read(t, path); got != want {
			t.Errorf("%s has %q, want %q", path, got, want)
		}
	}
	write(t, id, "DUMMY SSH KEY\n")
	write(t, id+".pub", "ssh-ed25519 DUMMY\n")
	if r := restore(); len(r.Beside) > 0 || r.Same != 2 {
		t.Errorf("the very same key: %+v", r)
	}
}

// A folder on a drive lets every account of the PC in, and ssh does not take a key that others
// can read. What is in the user's own folder is theirs by itself.
func TestAKeyOutsideTheUsersFolderIsForNobodyElse(t *testing.T) {
	bin := resticBin(t)
	d := dummyKeys(t)
	repo := repoAt(t, bin, filepath.Join(t.TempDir(), "stick"), "vault password", nil)
	res, err := Write(t.Context(), repo, d.items[:1], WriteOptions{USB: true, Create: true})
	if err != nil {
		t.Fatal(err)
	}
	of := func(path string) string {
		sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
		if err != nil {
			t.Fatal(err)
		}
		return sd.String()
	}
	for _, c := range []struct {
		name, home string
		closed     bool
	}{{"outside", filepath.Join(d.dir, "nobody"), true}, {"inside", d.dir, false}} {
		if err := os.RemoveAll(filepath.Dir(d.ops)); err != nil {
			t.Fatal(err)
		}
		t.Setenv("USERPROFILE", c.home)
		if _, err := Restore(t.Context(), repo, res.Snapshot, []string{d.ops}, RestoreOptions{}); err != nil {
			t.Fatal(err)
		}
		for _, p := range []string{filepath.Dir(d.ops), d.ops} {
			got := of(p)
			closed := strings.HasPrefix(got, "D:P") && strings.Count(got, "(") == 3 &&
				strings.Contains(got, ";;;SY)") && strings.Contains(got, ";;;BA)")
			if closed != c.closed {
				t.Errorf("%s: %s has the permissions %s", c.name, p, got)
			}
		}
	}
}

// What belongs at a place here can be all of what a PC copied, a part of it or more.
func TestWhereACopyHasSomething(t *testing.T) {
	repo := &restic.Repo{Here: func(p string) string { return strings.Replace(p, `\sam\`, `\samantha\`, 1) }}
	s := restic.Snapshot{Paths: []string{`C:\Users\sam\.ssh`, `C:\Users\sam\keys\ops.key`}}
	for path, want := range map[string][]string{
		`C:\Users\samantha\.ssh`:         {`C:\Users\sam\.ssh`},
		`C:\Users\samantha\.ssh\id`:      {`C:\Users\sam\.ssh\id`},
		`C:\Users\samantha\keys`:         {`C:\Users\sam\keys\ops.key`},
		`C:\Users\samantha`:              {`C:\Users\sam\.ssh`, `C:\Users\sam\keys\ops.key`},
		`C:\Users\samantha\keys\ops.key`: {`C:\Users\sam\keys\ops.key`},
		`C:\Users\sam\.ssh`:              nil,
		`C:\Users\samantha\.sshd`:        nil,
	} {
		if got := wereAt(repo, s, path); !slices.Equal(got, want) {
			t.Errorf("%s was at %q, want %q", path, got, want)
		}
	}
}
