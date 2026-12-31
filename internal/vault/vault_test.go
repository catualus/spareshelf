package vault

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/restic"
)

// Every key in these tests is a dummy written by the test itself. Nothing here
// reads a real key.

func resticBin(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(os.Getenv("LOCALAPPDATA"), "Microsoft", "WinGet", "Links", "restic.exe")
	if _, err := os.Stat(bin); err == nil {
		return bin
	}
	if p, err := exec.LookPath("restic"); err == nil {
		return p
	}
	t.Skip("restic not installed")
	return ""
}

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// dummyKeys lays out a key of each kind that a vault can hold: two loose files,
// one USB-only, one in a folder whose name is a glob pattern, and a folder of
// keys.
type dummies struct {
	dir                    string
	ops, recovery, release string
	ssh                    string
	items                  []config.KeyItem
}

func dummyKeys(t *testing.T) dummies {
	t.Helper()
	d := dummies{dir: t.TempDir()}
	d.ops = filepath.Join(d.dir, "SigningKeys", "ops.key")
	d.recovery = filepath.Join(d.dir, "SigningKeys", "recovery.key")
	d.release = filepath.Join(d.dir, "tools [x]", ".release_key.pem")
	d.ssh = filepath.Join(d.dir, "ssh")
	write(t, d.ops, "DUMMY OPS KEY\n")
	write(t, d.recovery, "DUMMY RECOVERY KEY\n")
	write(t, d.release, "DUMMY RELEASE KEY\n")
	write(t, filepath.Join(d.ssh, "id_dummy"), "DUMMY SSH KEY\n")
	write(t, filepath.Join(d.ssh, "id_dummy.pub"), "ssh-ed25519 DUMMY\n")
	d.items = []config.KeyItem{
		{ID: "ops", Name: "ops key", Path: d.ops},
		{ID: "recovery", Name: "recovery key", Path: d.recovery, USBOnly: true},
		{ID: "release", Name: "release key", Path: d.release},
		{ID: "ssh", Name: "SSH keys", Path: d.ssh},
	}
	return d
}

func repoAt(t *testing.T, bin, dir, password string, never []string) *restic.Repo {
	return &restic.Repo{Binary: bin, URL: dir, Backend: "local", Connections: 2,
		CacheDir: filepath.Join(t.TempDir(), "cache"), Password: restic.StaticPassword(password), Never: never}
}

func paths(entries []Entry) []string {
	var out []string
	for _, e := range entries {
		out = append(out, strings.ToLower(e.Path))
	}
	return out
}

func holds(entries []Entry, p string) bool {
	for _, e := range paths(entries) {
		if e == strings.ToLower(p) {
			return true
		}
	}
	return false
}

// The whole cycle the Keys screen drives, against real restic, with local
// folders standing in for the storage box and the USB stick.
func TestTheVaultKeepsUSBOnlyKeysOffTheOnlineCopyAndRestoresEverything(t *testing.T) {
	bin := resticBin(t)
	ctx := context.Background()
	d := dummyKeys(t)
	cfg := &config.Config{Keys: &config.KeyVault{Items: d.items}}

	onlineDir := filepath.Join(t.TempDir(), "online")
	online := repoAt(t, bin, onlineDir, "correct horse battery", cfg.NeverOnline())

	// Nothing there yet, and not asked to create one: refused, not created.
	if _, err := Write(ctx, online, d.items, WriteOptions{}); !errors.Is(err, ErrNoVault) {
		t.Fatalf("a write to a missing vault without Create: got %v, want ErrNoVault", err)
	}

	res, err := Write(ctx, online, d.items, WriteOptions{Create: true})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Created || res.Files != 4 {
		t.Errorf("online write: created=%v files=%d, want a new vault holding 4 files", res.Created, res.Files)
	}
	if _, ok := res.Items["recovery"]; ok {
		t.Error("the USB-only key was recorded as part of the online copy")
	}
	entries, err := Contents(ctx, online, res.Snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if holds(entries, d.recovery) {
		t.Fatal("the USB-only key reached the online copy")
	}
	for _, p := range []string{d.ops, d.release, filepath.Join(d.ssh, "id_dummy")} {
		if !holds(entries, p) {
			t.Errorf("the online copy is missing %s; it holds %v", p, paths(entries))
		}
	}

	// A wrong password is told apart from a missing vault.
	if err := Exists(ctx, repoAt(t, bin, onlineDir, "wrong", nil)); !errors.Is(err, ErrWrongPassword) {
		t.Errorf("wrong password: got %v, want ErrWrongPassword", err)
	}

	// The USB copy: everything, the repository passwords, restic.exe and the
	// page on how to restore.
	stick := t.TempDir()
	if err := PrepareUSB(stick, bin); err != nil {
		t.Fatal(err)
	}
	pw := FormatPasswords([]RepoPassword{{Repo: "personal", URL: "rclone:", Secret: "docs-archive",
		Password: "dummy repo password"}}, time.Now(), "test")
	usb := repoAt(t, bin, USBRepo(stick), "correct horse battery", nil)
	settings := []byte(`{"repos":[{"name":"personal"}]}`)
	ures, err := Write(ctx, usb, d.items, WriteOptions{USB: true, Passwords: pw, Settings: settings, Create: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := WritePage(ctx, usb, stick, d.items); err != nil {
		t.Fatal(err)
	}
	if n := names(t, filepath.Join(stick, USBFolder)); !slices.Equal(n, []string{pageName, "restic.exe", "vault"}) {
		t.Errorf("on the stick is %q", n)
	}
	if page := read(t, filepath.Join(stick, USBFolder, pageName)); strings.Contains(page, "DUMMY") || strings.Contains(page, "dummy repo") {
		t.Error("the page on the stick quotes a key or a password")
	}
	if !ures.Settings {
		t.Error("the settings were not written and read back")
	}
	if ss, err := Latest(ctx, usb, TagSettings); err != nil || len(ss) != 1 {
		t.Errorf("no settings snapshot: %v", err)
	} else if got, err := ReadSettings(ctx, usb, ss[0].ID); err != nil || !bytes.Equal(got, settings) {
		t.Errorf("the settings read back as %q (%v)", got, err)
	}
	if ures.Files != 5 || !ures.Passwords {
		t.Errorf("USB write: files=%d passwords=%v, want 5 files and the passwords", ures.Files, ures.Passwords)
	}
	if !HasUSBVault(stick) {
		t.Error("HasUSBVault does not see the copy just written")
	}
	ps, err := Latest(ctx, usb, TagPasswords)
	if err != nil || len(ps) != 1 {
		t.Fatalf("no passwords snapshot: %v", err)
	}
	got, err := ReadPasswords(ctx, usb, ps[0].ID)
	if err != nil || !bytes.Equal(got, pw) {
		t.Fatalf("the passwords read back as %q (%v)", got, err)
	}

	// With both copies recorded, the recovery key can come off the PC.
	cfg.Keys.Record(config.KeyCopy{Where: config.CopyOnline, Snapshot: res.Snapshot, At: time.Now(), Items: res.Items})
	cfg.Keys.Record(config.KeyCopy{Where: config.CopyUSB, Serial: "TEST-0001", Snapshot: ures.Snapshot,
		At: time.Now(), Items: ures.Items, Passwords: true})
	st := Check(cfg.Keys, nil)
	var rec ItemStatus
	for _, is := range st.Items {
		if is.ID == "recovery" {
			rec = is
		}
	}
	if !rec.Removable {
		t.Fatalf("the recovery key is not offered for removal after a checked USB copy: %+v", rec)
	}
	if err := RemoveFromPC(ctx, cfg.Keys, "ops", usb); err == nil {
		t.Error("a key that is not USB-only was removed from the PC")
	}

	// A different key of the same size with the same date looks identical to
	// the record. Removal reads the stick, so it is not fooled.
	info, _ := os.Stat(d.recovery)
	write(t, d.recovery, "DUMMY RECOVERY KEX\n")
	_ = os.Chtimes(d.recovery, info.ModTime(), info.ModTime())
	if !HeldOnUSB(cfg.Keys, cfg.Keys.Items[1]) {
		t.Fatal("the test needs the record to be fooled")
	}
	if err := RemoveFromPC(ctx, cfg.Keys, "recovery", usb); err == nil {
		t.Fatal("a key the stick does not hold was removed from the PC")
	}
	write(t, d.recovery, "DUMMY RECOVERY KEY\n")
	_ = os.Chtimes(d.recovery, info.ModTime(), info.ModTime())

	if err := RemoveFromPC(ctx, cfg.Keys, "recovery", repoAt(t, bin, USBRepo(stick), "wrong", nil)); err == nil {
		t.Fatal("removal went ahead without opening the stick")
	}
	if err := RemoveFromPC(ctx, cfg.Keys, "recovery", usb); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(d.recovery); !os.IsNotExist(err) {
		t.Fatalf("the recovery key is still on the PC: %v", err)
	}
	if st := Check(cfg.Keys, nil); st.State != StateOK {
		t.Errorf("after removal the vault should be all safe, got %s: %v", st.State, st.Summary)
	}

	// The next copy to the stick cannot include the removed key. The stick
	// still holds it, one snapshot back, and both the record and a restore
	// must go on finding it there.
	later, err := Write(ctx, usb, d.items, WriteOptions{USB: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(later.Missing) != 1 {
		t.Errorf("the second copy should report the removed key as not on the PC: %v", later.Missing)
	}
	cfg.Keys.Record(config.KeyCopy{Where: config.CopyUSB, Serial: "TEST-0001", Snapshot: later.Snapshot,
		At: time.Now(), Items: later.Items, Passwords: true})
	if st := Check(cfg.Keys, nil); st.State != StateOK {
		t.Errorf("after a later copy the removed key reads as lost: %s %v", st.State, st.Summary)
	}

	// The stick, read back on its own, holds what its record says — the
	// removed key included, one snapshot back.
	stickRec, _ := cfg.Keys.Copy(config.CopyUSB, "TEST-0001")
	if err := VerifyCopy(ctx, usb, d.items, stickRec); err != nil {
		t.Fatalf("checking the stick: %v", err)
	}
	// A record claiming a key the stick never held fails the check.
	ghost := append(d.items, config.KeyItem{ID: "ghost", Name: "ghost key", Path: filepath.Join(filepath.Dir(d.ops), "ghost.key")})
	claimed := stickRec
	claimed.Items = maps.Clone(stickRec.Items)
	claimed.Items["ghost"] = config.Fingerprint{Files: 1, Bytes: 10}
	if err := VerifyCopy(ctx, usb, ghost, claimed); err == nil || !strings.Contains(err.Error(), "ghost key") {
		t.Errorf("a stick missing a recorded key passed its check: %v", err)
	}

	// The removed key lives on the stick alone. Unread for longer than
	// ReadBackDays, it is no longer counted as safe without a word; a check
	// puts that right.
	for i := range cfg.Keys.Copies {
		if cfg.Keys.Copies[i].Serial == "TEST-0001" {
			cfg.Keys.Copies[i].At = time.Now().AddDate(0, 0, -(ReadBackDays + 10))
		}
	}
	if st := Check(cfg.Keys, nil); st.State != StateWarn || !strings.Contains(strings.Join(st.Summary, " "), "not checked") {
		t.Errorf("a stick unread for %d days raised nothing: %s %v", ReadBackDays+10, st.State, st.Summary)
	}
	cfg.Keys.MarkVerified(config.CopyUSB, "TEST-0001", time.Now())
	if st := Check(cfg.Keys, nil); st.State != StateOK {
		t.Errorf("a stick checked just now still raises: %s %v", st.State, st.Summary)
	}

	// Disaster: the ops key is lost and the release key has been
	// overwritten. Restoring from the online copy puts both back, and keeps
	// the stranger beside the release key rather than destroying it.
	os.Remove(d.ops)
	write(t, d.release, "SOMETHING ELSE\n")
	r, err := Restore(ctx, online, res.Snapshot, []string{d.ops, d.release}, RestoreOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if r.Written != 2 || len(r.Kept) != 1 {
		t.Errorf("restore: %+v, want 2 written and 1 kept aside", r)
	}
	if read(t, d.ops) != "DUMMY OPS KEY\n" || read(t, d.release) != "DUMMY RELEASE KEY\n" {
		t.Error("the restored keys are not the ones that were copied")
	}
	if len(r.Kept) == 1 && read(t, r.Kept[0]) != "SOMETHING ELSE\n" {
		t.Error("the file that was in the way was not kept")
	}
	// Restoring again finds everything already in place.
	if r, err := Restore(ctx, online, res.Snapshot, []string{d.ops}, RestoreOptions{}); err != nil || r.Same != 1 || r.Written != 0 {
		t.Errorf("a second restore rewrote an identical key: %+v %v", r, err)
	}

	// The recovery key comes back from the stick, and only from the stick,
	// from the newest snapshot that still has it.
	if oheld, err := Holding(ctx, online); err != nil {
		t.Fatal(err)
	} else if _, ok := HolderOf(oheld, d.recovery); ok {
		t.Error("the online copy holds the USB-only key")
	}
	held, err := Holding(ctx, usb)
	if err != nil {
		t.Fatal(err)
	}
	h, ok := HolderOf(held, d.recovery)
	if !ok || h.Snapshot.ID != ures.Snapshot {
		t.Fatalf("the stick's holder of the recovery key is %+v, want the first copy %s", h, ures.Snapshot)
	}
	if h, _ := HolderOf(held, d.ops); h.Snapshot.ID != later.Snapshot {
		t.Errorf("the ops key should come from the newest copy, not %s", h.Snapshot.ID)
	}
	if _, err := Restore(ctx, usb, h.Snapshot.ID, []string{d.recovery}, RestoreOptions{}); err != nil {
		t.Fatal(err)
	}
	if read(t, d.recovery) != "DUMMY RECOVERY KEY\n" {
		t.Error("the recovery key did not come back from the stick")
	}
}

// A key written online before it was marked USB-only comes out of the online
// copy, and nothing else does.
func TestPurgeTakesOneKeyOutOfEveryOnlineSnapshot(t *testing.T) {
	bin := resticBin(t)
	ctx := context.Background()
	d := dummyKeys(t)
	before := []config.KeyItem{d.items[0], {ID: "recovery", Name: "recovery key", Path: d.recovery}}
	repo := repoAt(t, bin, filepath.Join(t.TempDir(), "online"), "correct horse battery", nil)
	if _, err := Write(ctx, repo, before, WriteOptions{Create: true}); err != nil {
		t.Fatal(err)
	}
	write(t, d.ops, "DUMMY OPS KEY, NEWER\n")
	if _, err := Write(ctx, repo, before, WriteOptions{}); err != nil {
		t.Fatal(err)
	}

	if others, err := Purge(ctx, repo, []string{strings.ToUpper(d.recovery)}); err != nil || len(others) > 0 {
		t.Fatalf("another PC is said to hold it: %v; %v", others, err)
	}
	held, err := Holding(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	snaps, _ := repo.Snapshots(ctx, TagKeys)
	if len(snaps) != 2 {
		t.Errorf("purging should keep both snapshots, rewritten: %d left", len(snaps))
	}
	for _, s := range snaps {
		entries, err := Contents(ctx, repo, s.ID)
		if err != nil {
			t.Fatal(err)
		}
		if holds(entries, d.recovery) {
			t.Errorf("snapshot %.8s still holds the key", s.ID)
		}
		if !holds(entries, d.ops) {
			t.Errorf("snapshot %.8s lost the ops key", s.ID)
		}
	}
	if _, ok := HolderOf(held, d.ops); !ok {
		t.Error("the ops key is no longer held")
	}
}

// Two PCs can share one vault, and each keeps something of its own at the same
// path. What a PC puts back or takes out is its own copy, however new the
// other's is.
func TestTwoPCsInOneVaultKeepTheirKeysApart(t *testing.T) {
	bin := resticBin(t)
	ctx := context.Background()
	d := dummyKeys(t)
	items := []config.KeyItem{d.items[0], {ID: "recovery", Name: "recovery key", Path: d.recovery}}
	dir := filepath.Join(t.TempDir(), "online")
	on := func(pc string) *restic.Repo {
		r := repoAt(t, bin, dir, "correct horse battery", nil)
		r.Host = pc
		return r
	}
	desk, laptop := on("DESK"), on("LAPTOP")
	if _, err := Write(ctx, desk, items, WriteOptions{Create: true}); err != nil {
		t.Fatal(err)
	}
	write(t, d.recovery, "DUMMY RECOVERY KEY OF THE LAPTOP\n")
	theirs, err := Write(ctx, laptop, items, WriteOptions{})
	if err != nil {
		t.Fatal(err)
	}

	held, err := Holding(ctx, desk)
	if err != nil {
		t.Fatal(err)
	}
	if h, ok := HolderOf(held, d.recovery); !ok || h.Snapshot.Hostname != "DESK" {
		t.Errorf("the desk would put back the copy of %q", h.Snapshot.Hostname)
	}
	// A PC with no copy of its own, one being set up, is told of each that has one: the
	// newest first, and once however often that one copied.
	if _, err := Write(ctx, laptop, items, WriteOptions{}); err != nil {
		t.Fatal(err)
	}
	for pc, want := range map[string][]string{"NEW": {"LAPTOP", "DESK"}, "desk": {"DESK", "LAPTOP"}} {
		snaps, err := Latest(ctx, on(pc), TagKeys)
		var got []string
		for _, s := range snaps {
			got = append(got, s.Hostname)
		}
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("on %s the copies of %v are found, want %v (%v)", pc, got, want, err)
		}
	}

	others, err := Purge(ctx, desk, []string{d.recovery})
	if err != nil {
		t.Fatal(err)
	}
	if len(others) != 1 || others[0] != "LAPTOP" {
		t.Errorf("nothing says the laptop still keeps a key there: %v", others)
	}
	if entries, err := Contents(ctx, laptop, theirs.Snapshot); err != nil || !holds(entries, d.recovery) {
		t.Errorf("the laptop's own key went with the desk's: %v %v", paths(entries), err)
	}
	snaps, err := repoAt(t, bin, dir, "correct horse battery", nil).Snapshots(ctx, TagKeys)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range snaps {
		if entries, err := Contents(ctx, desk, s.ID); s.Hostname == "DESK" && (err != nil || holds(entries, d.recovery)) {
			t.Errorf("the desk's snapshot %.8s still holds its key (%v)", s.ID, err)
		}
	}
}

// Reading back is what makes a copy count. A file that differs between the
// copy and the PC must fail the check, not pass it.
func TestACopyThatDiffersFromThePCFailsTheCheck(t *testing.T) {
	bin := resticBin(t)
	ctx := context.Background()
	d := dummyKeys(t)
	repo := repoAt(t, bin, filepath.Join(t.TempDir(), "r"), "correct horse battery", nil)
	res, err := Write(ctx, repo, []config.KeyItem{d.items[0], d.items[3]}, WriteOptions{Create: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := verify(ctx, repo, res.Snapshot, []string{d.ops, d.ssh}, nil); err != nil {
		t.Fatalf("an unchanged copy failed the check: %v", err)
	}
	write(t, d.ops, "CHANGED SINCE\n")
	if _, _, err := verify(ctx, repo, res.Snapshot, []string{d.ops}, nil); err == nil {
		t.Error("a key that changed since the copy passed the check")
	}
	// A key added to a folder since the copy is missing from it.
	write(t, filepath.Join(d.ssh, "new_key"), "NEW\n")
	if _, _, err := verify(ctx, repo, res.Snapshot, []string{d.ssh}, nil); err == nil {
		t.Error("a folder with a key the copy lacks passed the check")
	}
}

// The guard that matters most: whichever source covers the folder, a key kept
// on USB only never reaches a repository, even when the configuration spells
// its path in a different case from the disk and the folder name is a glob.
func TestNeverKeepsAKeyOutOfAnyBackup(t *testing.T) {
	bin := resticBin(t)
	ctx := context.Background()
	dir := t.TempDir()
	keys := filepath.Join(dir, "Signing Keys [1]")
	write(t, filepath.Join(keys, "ops.key"), "DUMMY OPS\n")
	write(t, filepath.Join(keys, "recovery.key"), "DUMMY RECOVERY\n")
	// What a restore leaves beside it: the file it moved aside, and one it
	// was writing when it was interrupted.
	write(t, filepath.Join(keys, "recovery.key.before-restore"), "DUMMY OLDER RECOVERY\n")
	write(t, filepath.Join(keys, "recovery.key.restore-12345"), "DUMMY HALF\n")

	never := []string{strings.ToUpper(filepath.Join(keys, "recovery.key"))}
	repo := repoAt(t, bin, filepath.Join(dir, "repo"), "pw", never)
	if err := repo.Init(ctx); err != nil {
		t.Fatal(err)
	}
	sum, err := repo.Backup(ctx, []string{keys}, restic.BackupOptions{}, func(restic.Event) {})
	if err != nil {
		t.Fatal(err)
	}
	entries, err := Contents(ctx, repo, sum.SnapshotID)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"recovery.key", "recovery.key.before-restore", "recovery.key.restore-12345"} {
		if holds(entries, filepath.Join(keys, f)) {
			t.Errorf("a source backup took %s", f)
		}
	}
	if !holds(entries, filepath.Join(keys, "ops.key")) {
		t.Fatalf("the guard took more than the one key: %v", paths(entries))
	}
}

// A restore brings a key back with its time rounded to the second. A key
// written late in a second must not then read as changed since its copy.
func TestARestoredKeyMatchesItsCopy(t *testing.T) {
	bin := resticBin(t)
	ctx := context.Background()
	d := dummyKeys(t)
	late := time.Date(2026, 12, 1, 10, 0, 31, 900_000_000, time.Local)
	if err := os.Chtimes(d.ops, late, late); err != nil {
		t.Fatal(err)
	}
	repo := repoAt(t, bin, filepath.Join(t.TempDir(), "r"), "correct horse battery", nil)
	res, err := Write(ctx, repo, d.items[:1], WriteOptions{Create: true})
	if err != nil {
		t.Fatal(err)
	}
	os.Remove(d.ops)
	if _, err := Restore(ctx, repo, res.Snapshot, []string{d.ops}, RestoreOptions{}); err != nil {
		t.Fatal(err)
	}
	after, _, _ := Fingerprint(d.ops)
	if after != res.Items["ops"] {
		t.Errorf("restored %+v, copied %+v", after, res.Items["ops"])
	}
}

func TestFingerprintChangesWhenAKeyDoes(t *testing.T) {
	d := dummyKeys(t)
	a, ok, err := Fingerprint(d.ssh)
	if err != nil || !ok || a.Files != 2 {
		t.Fatalf("folder fingerprint: %+v %v %v", a, ok, err)
	}
	write(t, filepath.Join(d.ssh, "id_dummy"), "A LONGER DUMMY SSH KEY\n")
	b, _, _ := Fingerprint(d.ssh)
	if a == b {
		t.Error("the fingerprint did not change with the key")
	}
	if _, ok, err := Fingerprint(filepath.Join(d.dir, "nope")); ok || err != nil {
		t.Errorf("a missing key: ok=%v err=%v", ok, err)
	}
}

func TestStatusSaysWhatEachKeyNeeds(t *testing.T) {
	d := dummyKeys(t)
	v := &config.KeyVault{URL: "sftp:box:key-vault", Items: d.items, RepoPasswords: true}

	st := Check(v, nil)
	if st.State != StateWarn {
		t.Errorf("no copies anywhere: state %s", st.State)
	}
	want := []string{"Need a USB copy:", "Need an online copy:", "passwords of your storage have no USB copy"}
	joined := strings.Join(st.Summary, "\n")
	for _, w := range want {
		if !strings.Contains(joined, w) {
			t.Errorf("summary lacks %q:\n%s", w, joined)
		}
	}
	if strings.Contains(joined, "Need an online copy: ops key, recovery key") {
		t.Error("the USB-only key is asked for online")
	}

	// A key that cannot be found and has no copy is the worst case.
	os.Remove(d.ops)
	if st := Check(v, nil); st.State != StateBad {
		t.Errorf("a lost key with no copy: state %s", st.State)
	}

	// A leak goes first on the dashboard.
	leak := Leak{ItemID: "recovery", ItemName: "recovery key", SourceName: "SigningKeys", Repo: "Box", Backups: 1}
	st = Check(v, []Leak{leak})
	if len(st.Summary) == 0 || st.Summary[0] != "recovery key is in a backup of “SigningKeys” in “Box”, but should only be on USB." {
		t.Errorf("the leak is not the first line: %v", st.Summary)
	}

	// Two storages that hold one are two things to do, and each says which it is. An older
	// copy without a password is told of once.
	other := leak
	other.Repo = "NAS"
	plain, too := Leak{ItemID: "ops", ItemName: "ops key", SourceName: "SigningKeys", Repo: "Box", Backups: 2, Plain: true}, other
	too.ItemID, too.ItemName, too.Plain = "ops", "ops key", true
	st = Check(v, []Leak{leak, other, plain, too})
	if len(st.Summary) < 2 || !strings.Contains(st.Summary[0], "in “Box”") || !strings.Contains(st.Summary[1], "in “NAS”") ||
		!strings.Contains(strings.Join(st.Summary, "\n"), "Older backups hold keys without their password: ops key (in “SigningKeys”).") {
		t.Errorf("held by two storages: %q", st.Summary)
	}
	for _, is := range st.Items {
		if said := strings.Join(is.Problems, "\n"); is.ID == "recovery" && !strings.Contains(said, "in 1 backup of “SigningKeys” in “NAS”. It should") {
			t.Errorf("what the page says of it: %s", said)
		}
	}

	if st := Check(nil, nil); st.SetUp || len(st.Summary) != 1 {
		t.Errorf("no vault: %+v", st)
	}
}

// A vault with nowhere online to keep a copy is not short of one. Asked for it
// anyway, on a PC with no way to make it, the dashboard would never be clear.
func TestAStickIsEnoughWhereNothingIsKeptOnline(t *testing.T) {
	d := dummyKeys(t)
	v := &config.KeyVault{RepoPasswords: true}
	held := map[string]config.Fingerprint{}
	for _, it := range d.items {
		if it.USBOnly {
			continue // still on this PC, which is a warning of its own
		}
		fp, ok, err := Fingerprint(it.Path)
		if err != nil || !ok {
			t.Fatalf("%s: %v %v", it.Name, ok, err)
		}
		v.Items, held[it.ID] = append(v.Items, it), fp
	}
	none, now := Known{Passwords: map[string]time.Time{}}, time.Now()

	st := CheckWith(v, none)
	for _, is := range st.Items {
		if is.Online != "off" || is.State != StateWarn {
			t.Errorf("%s with no copy anywhere: online %q, state %s", is.Name, is.Online, is.State)
		}
	}
	if s := strings.Join(st.Summary, "\n"); !strings.Contains(s, "Need a USB copy:") || strings.Contains(s, "online") {
		t.Errorf("summary: %s", s)
	}

	v.Copies = []config.KeyCopy{{Where: config.CopyUSB, Label: "STICK", Serial: "1", At: now, Items: held}}
	if st = CheckWith(v, none); st.State != StateOK || len(st.Summary) != 0 {
		t.Errorf("with every key on a stick, and no passwords here to put beside them: %s, %v", st.State, st.Summary)
	}

	// A password stored since is not on that stick.
	if st = CheckWith(v, Known{Passwords: map[string]time.Time{"mine": now}}); len(st.Summary) != 1 ||
		!strings.Contains(st.Summary[0], "passwords of your storage have no USB copy") {
		t.Errorf("with a password no stick has: %v", st.Summary)
	}
	// And once there is somewhere online, a copy there is worth asking for.
	v.URL = "sftp:box:key-vault"
	if st = CheckWith(v, none); st.State != StateWarn || !strings.Contains(strings.Join(st.Summary, "\n"), "Need an online copy:") {
		t.Errorf("with somewhere online to keep one: %s, %v", st.State, st.Summary)
	}
}

// A stick that was made when Spareshelf was called FileSync gives everything back, and goes on
// being the same one.
func TestAStickFromFileSync(t *testing.T) {
	bin := resticBin(t)
	ctx := context.Background()
	d := dummyKeys(t)
	stick := t.TempDir()
	at := filepath.Join(stick, "FileSync Keys")
	if err := os.Mkdir(at, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := PrepareUSB(stick, bin); err != nil {
		t.Fatal(err)
	}
	usb := repoAt(t, bin, USBRepo(stick), "correct horse battery", nil)
	res, err := Write(ctx, usb, d.items, WriteOptions{USB: true, Create: true})
	if err != nil {
		t.Fatal(err)
	}
	pw := FormatPasswords([]RepoPassword{{Repo: "mine", URL: `D:\backups`, Secret: "mine", Password: "dummy repo password"}}, time.Now(), "test")
	ps, err := usb.BackupStdin(ctx, "FileSync repository passwords.txt", pw, []string{"filesync-passwords"})
	if err != nil {
		t.Fatal(err)
	}
	ss, err := usb.BackupStdin(ctx, "FileSync settings.json", []byte("{}"), []string{"filesync-settings"})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := ReadPasswords(ctx, usb, ps.SnapshotID); err != nil || !bytes.Equal(got, pw) {
		t.Errorf("the passwords: %q, %v", got, err)
	}
	if got, err := ReadSettings(ctx, usb, ss.SnapshotID); err != nil || string(got) != "{}" {
		t.Errorf("the settings: %q, %v", got, err)
	}
	if held, err := Latest(ctx, usb, TagKeys); err != nil || len(held) != 1 || held[0].ID != res.Snapshot {
		t.Errorf("the keys: %+v, %v", held, err)
	}

	// The page has the commands for the files as they are called there.
	if err := WritePage(ctx, usb, stick, d.items); err != nil {
		t.Fatal(err)
	}
	page := read(t, filepath.Join(at, pageName))
	if !strings.Contains(page, "FileSync repository passwords.txt") || strings.Contains(page, PasswordsFile) {
		t.Errorf("the page on the stick:\n%s", page)
	}
	if n := names(t, stick); !slices.Equal(n, []string{"FileSync Keys"}) {
		t.Errorf("on the stick is %q", n)
	}
	// The next copy has them by the new names.
	next, err := Write(ctx, usb, d.items, WriteOptions{USB: true, Passwords: pw, Settings: []byte("{}")})
	if err != nil || !next.Settings || next.Created {
		t.Errorf("another copy: %+v, %v", next, err)
	}
	if err := WritePage(ctx, usb, stick, d.items); err != nil {
		t.Fatal(err)
	}
	if page := read(t, filepath.Join(at, pageName)); !strings.Contains(page, PasswordsFile) || strings.Contains(page, passwordsBefore) {
		t.Errorf("the page after that:\n%s", page)
	}
}

func TestRepositoryPasswordsSurviveTheRoundTrip(t *testing.T) {
	in := []RepoPassword{
		{Repo: "personal", URL: "rclone:", Options: []string{"rclone.program=ssh -p23 x"},
			Secret: "docs-archive", Password: "a: password with  spaces"},
		{Repo: "server-db", URL: "sftp:box:server-db", Secret: "server-db", Password: "x=y"},
		{Repo: "bucket", URL: "s3:https://s3.example/mine/spareshelf", Options: []string{"s3.region=eu-1"},
			Secret: "repo-bucket", Password: "p", Account: "KEYID", AccountSecret: "a/secret+key=="},
		// A server takes a password as it is, with whatever is at its ends.
		{Repo: "server", URL: "sftp://ann@nas.local:22/spareshelf", Secret: "repo-server", Password: "p",
			Account: "ann", AccountSecret: " two: words "},
	}
	page := FormatPasswords(in, time.Now(), "pc")
	out, err := ParsePasswords(page)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(out, in) {
		t.Errorf("round trip: %+v", out)
	}
	if !strings.Contains(string(page), "An account is") || strings.Contains(string(FormatPasswords(in[:2], time.Now(), "pc")), "account") {
		t.Error("accounts are explained where there are none, or not where there are")
	}
	if _, err := ParsePasswords([]byte("Repository: x\r\nStored as: x\r\n")); err == nil {
		t.Error("a file with no password parsed")
	}
}

// What a restore moves out of a key's way is an older copy of the key, often
// one without a password. It stays out of every backup for every key the
// vault looks after — it used to only for USB-only ones — and beside each
// file of a folder of keys too.
func TestWhatARestoreMovesAsideStaysOutOfBackups(t *testing.T) {
	bin := resticBin(t)
	ctx := context.Background()
	d := dummyKeys(t)
	keys := filepath.Dir(d.ops)
	write(t, d.ops+".before-restore", "DUMMY OLDER OPS\n")
	write(t, d.ops+".before-restore-2", "DUMMY OLDEST OPS\n")
	write(t, d.ops+".restore-12345", "DUMMY HALF OPS\n")
	write(t, filepath.Join(d.ssh, "id_dummy.before-restore"), "DUMMY OLDER SSH\n")
	write(t, filepath.Join(d.ssh, "deeper", "id_more.restore-1"), "DUMMY HALF SSH\n")
	write(t, filepath.Join(d.ssh, "deeper", "id_more"), "DUMMY SSH 2\n")
	cfg := &config.Config{Keys: &config.KeyVault{Items: d.items}}

	repo := repoAt(t, bin, filepath.Join(t.TempDir(), "repo"), "pw", nil)
	repo.Aside = cfg.LeftoverGuards()
	if err := repo.Init(ctx); err != nil {
		t.Fatal(err)
	}
	sum, err := repo.Backup(ctx, []string{keys, d.ssh}, restic.BackupOptions{}, func(restic.Event) {})
	if err != nil {
		t.Fatal(err)
	}
	entries, err := Contents(ctx, repo, sum.SnapshotID)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.Contains(e.Path, ".before-restore") || strings.Contains(e.Path, ".restore-") {
			t.Errorf("a source backup took %s", e.Path)
		}
	}
	for _, p := range []string{d.ops, filepath.Join(d.ssh, "id_dummy"), filepath.Join(d.ssh, "deeper", "id_more")} {
		if !holds(entries, p) {
			t.Errorf("the guard took %s as well: %v", p, paths(entries))
		}
	}

	// And the Keys screen says they are there, until they are deleted.
	st := Check(cfg.Keys, nil)
	for _, is := range st.Items {
		switch is.ID {
		case "ops":
			if len(is.Leftovers) != 3 || is.State == StateOK {
				t.Errorf("ops key: %s, leftovers %v", is.State, is.Leftovers)
			}
		case "ssh":
			if len(is.Leftovers) != 2 {
				t.Errorf("SSH keys: leftovers %v", is.Leftovers)
			}
		default:
			if len(is.Leftovers) != 0 {
				t.Errorf("%s: leftovers %v", is.ID, is.Leftovers)
			}
		}
	}
	if !strings.Contains(strings.Join(st.Summary, "\n"), "Older copies are still on this PC beside: ops key and SSH keys") {
		t.Errorf("summary: %v", st.Summary)
	}
}

// The repository passwords on a stick are judged against the ones on this
// PC, repository by repository. A password set after the last copy, or one a
// copy never held, is said to be missing from USB; the flag that some stick
// once held some passwords never said so.
func TestRepositoryPasswordsOnUSBGoOutOfDate(t *testing.T) {
	set := time.Date(2026, 12, 1, 10, 0, 0, 123456700, time.Local)
	v := &config.KeyVault{RepoPasswords: true}
	v.Record(config.KeyCopy{Where: config.CopyUSB, Serial: "A", Label: "STICK (E:)", Passwords: true,
		PasswordRepos: map[string]time.Time{"personal": set}})

	now := Known{Passwords: map[string]time.Time{"personal": set}}
	if st := CheckWith(v, now); len(st.PasswordsOutdated) > 0 {
		t.Errorf("the stick holds the current password: %v", st.Summary)
	}
	changed := CheckWith(v, Known{Passwords: map[string]time.Time{"personal": set.Add(time.Minute)}})
	if len(changed.PasswordsOutdated) != 1 || changed.State == StateOK {
		t.Errorf("a password changed since the copy: %+v", changed)
	}
	added := CheckWith(v, Known{Passwords: map[string]time.Time{"personal": set, "bulk": set}})
	if len(added.PasswordsOutdated) != 1 || added.PasswordsOutdated[0] != "bulk" ||
		!strings.Contains(strings.Join(added.Summary, "\n"), "current address and password of bulk") {
		t.Errorf("a password the copy never held: %+v", added)
	}
	// A record from before Spareshelf noted which passwords a stick holds.
	old := &config.KeyVault{RepoPasswords: true}
	old.Record(config.KeyCopy{Where: config.CopyUSB, Serial: "A", Passwords: true})
	if st := CheckWith(old, now); len(st.PasswordsOutdated) != 1 {
		t.Errorf("an old record taken as holding the current password: %v", st.Summary)
	}
	// Not knowing the PC's passwords is the check there was before.
	if st := Check(old, nil); len(st.PasswordsOutdated) > 0 {
		t.Errorf("without the PC's passwords: %v", st.Summary)
	}

	// And the JSON round trip of the record keeps the time exact.
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var back config.KeyVault
	if err := json.Unmarshal(data, &back); err != nil {
		t.Fatal(err)
	}
	if st := CheckWith(&back, now); len(st.PasswordsOutdated) > 0 {
		t.Errorf("the record read back no longer matches: %v", st.Summary)
	}
}

// A vault an earlier, failed copy created holds nothing, and the retry that
// finds it must be recorded as a new copy, not added to the place's old
// record: that record's keys were never written to this repository.
func TestAnEmptyVaultCountsAsNew(t *testing.T) {
	bin := resticBin(t)
	ctx := context.Background()
	d := dummyKeys(t)
	repo := repoAt(t, bin, filepath.Join(t.TempDir(), "stick"), "correct horse battery", nil)
	if err := repo.Init(ctx); err != nil {
		t.Fatal(err)
	}

	res, err := Write(ctx, repo, d.items, WriteOptions{USB: true})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Created {
		t.Error("a copy into an empty vault was not reported as a new vault")
	}
	res, err = Write(ctx, repo, d.items, WriteOptions{USB: true})
	if err != nil {
		t.Fatal(err)
	}
	if res.Created {
		t.Error("a second copy into the same vault was reported as a new vault")
	}
}
