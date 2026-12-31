package vault

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/policykey"
	"github.com/catualus/spareshelf/internal/restic"
)

// Dummy policy keys, made here. Nothing reads a real key.

const keyPW = "dummy key password, long enough"

func dummyPolicyKey(t *testing.T, path string) *ecdsa.PrivateKey {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, _ := x509.MarshalPKCS8PrivateKey(k)
	write(t, path, string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})))
	return k
}

func names(t *testing.T, dir string) []string {
	t.Helper()
	es, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range es {
		out = append(out, e.Name())
	}
	return out
}

func TestProtectFileKeepsTheKeyAndLeavesNothingBehind(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "ops.key")
	key := dummyPolicyKey(t, path)
	before, _, _ := Fingerprint(path)
	if before.Locked {
		t.Fatal("a plain key reads as locked")
	}

	if err := ProtectFile(path, keyPW); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	k, err := policykey.Open(data, keyPW)
	if err != nil || !policykey.Same(k, key) {
		t.Fatalf("the protected key: %v", err)
	}
	if got := names(t, dir); len(got) != 1 || got[0] != "ops.key" {
		t.Errorf("left beside the key: %v", got)
	}
	if after, _, _ := Fingerprint(path); !after.Locked {
		t.Error("the protected key does not read as locked")
	}
	if err := ProtectFile(path, keyPW); !errors.Is(err, policykey.ErrProtected) {
		t.Errorf("protecting twice: %v", err)
	}
}

func TestProtectFileThatFailsChangesNothing(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "ops.key")
	dummyPolicyKey(t, path)
	orig, _ := os.ReadFile(path)
	if err := ProtectFile(path, "short"); err == nil {
		t.Fatal("a short password was accepted")
	}
	now, _ := os.ReadFile(path)
	if !bytes.Equal(orig, now) || len(names(t, dir)) != 1 {
		t.Error("a refused protection changed something")
	}
	write(t, filepath.Join(dir, "notes.key"), "not a key")
	if err := ProtectFile(filepath.Join(dir, "notes.key"), keyPW); !errors.Is(err, policykey.ErrNotAKey) {
		t.Errorf("a file that is not a key: %v", err)
	}
}

// A crash part-way through leaves one of three states beside the key; each
// is settled without losing the key.
func TestSweepSettlesWhatACrashLeft(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "ops.key")
	dummyPolicyKey(t, path)
	plain, _ := os.ReadFile(path)
	prot, err := policykey.Protect(plain, keyPW)
	if err != nil {
		t.Fatal(err)
	}

	// Crashed between the two renames: the key's name is empty and the old
	// key is aside. It goes back.
	os.Rename(path, path+sufUnprotected+"aaa")
	write(t, path+sufProtecting+"aaa", string(prot))
	if _, err := SweepLeftovers(path, false); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(path); !bytes.Equal(got, plain) {
		t.Fatal("the key was not put back")
	}
	if len(names(t, dir)) != 1 {
		t.Errorf("left: %v", names(t, dir))
	}

	// Crashed after the swap, before the wipe: the old key aside goes.
	write(t, path+sufUnprotected+"bbb", string(plain))
	write(t, path, string(prot))
	if _, err := SweepLeftovers(path, false); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(path); !bytes.Equal(got, prot) || len(names(t, dir)) != 1 {
		t.Errorf("after the swap: %v", names(t, dir))
	}

	// Crashed before the swap: the key is untouched, the new file goes.
	write(t, path, string(plain))
	write(t, path+sufProtecting+"ccc", string(prot))
	if _, err := SweepLeftovers(path, false); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(path); !bytes.Equal(got, plain) || len(names(t, dir)) != 1 {
		t.Errorf("before the swap: %v", names(t, dir))
	}
}

// A key kept on USB only gets its password on the stick: out into memory,
// protected, and back, with nothing written to this PC.
func TestAUSBOnlyKeyIsProtectedOnTheStickAlone(t *testing.T) {
	bin := resticBin(t)
	ctx := context.Background()
	dir := t.TempDir()
	recovery := filepath.Join(dir, "SigningKeys [1]", "recovery.key")
	key := dummyPolicyKey(t, recovery)
	items := []config.KeyItem{{ID: "recovery", Name: "recovery key", Path: recovery, USBOnly: true, Policy: true}}

	stick := repoAt(t, bin, filepath.Join(t.TempDir(), "stick"), "vault password", nil)
	if _, err := Write(ctx, stick, items, WriteOptions{USB: true, Create: true}); err != nil {
		t.Fatal(err)
	}
	os.Remove(recovery)

	held, err := Holding(ctx, stick)
	if err != nil {
		t.Fatal(err)
	}
	h, _ := HolderOf(held, recovery)
	data, err := ReadKey(ctx, stick, h.Snapshot.ID, recovery)
	if err != nil {
		t.Fatal(err)
	}
	prot, err := policykey.Protect(data, keyPW)
	if err != nil {
		t.Fatal(err)
	}
	snap, err := WriteFromMemory(ctx, stick, recovery, prot)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(recovery); !os.IsNotExist(err) {
		t.Fatal("writing from memory left the key on this PC")
	}
	if es, _ := os.ReadDir(filepath.Dir(recovery)); len(es) != 0 {
		t.Errorf("left in the key's folder: %v", es)
	}

	// The stick now gives the protected key back, at its own path.
	held, _ = Holding(ctx, stick)
	h, ok := HolderOf(held, recovery)
	if !ok || h.Snapshot.ID != snap {
		t.Fatalf("the newest holder is %+v, want the snapshot just written %s", h, snap)
	}
	back, _ := ReadKey(ctx, stick, snap, recovery)
	k, err := policykey.Open(back, keyPW)
	if err != nil || !policykey.Same(k, key) {
		t.Fatalf("the stick's protected key: %v", err)
	}
	entries, _ := Contents(ctx, stick, snap)
	if len(entries) != 1 || !strings.EqualFold(entries[0].Path, recovery) || !entries[0].Locked {
		t.Errorf("the snapshot holds %+v", entries)
	}
	if _, err := Restore(ctx, stick, snap, []string{recovery}, RestoreOptions{}); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(recovery); !bytes.Equal(got, prot) {
		t.Error("a restore did not bring back the protected key")
	}

	// The old copy without a password comes out; the protected one stays.
	vs, _ := Versions(ctx, stick, recovery)
	if len(vs) != 2 || !vs[0].Locked || vs[1].Locked {
		t.Fatalf("versions before cleanup: %d", len(vs))
	}
	if n, _, err := PurgeUnlocked(ctx, stick, recovery, keyPW); err != nil || n != 1 {
		t.Fatalf("purge: %d, %v", n, err)
	}
	vs, _ = Versions(ctx, stick, recovery)
	if len(vs) != 1 || !vs[0].Locked || !bytes.Equal(vs[0].Data, prot) {
		t.Errorf("after cleanup: %d versions", len(vs))
	}
}

// Cancelled part-way, nothing is written and nothing is left on this PC.
func TestACancelledWriteFromMemoryChangesNothing(t *testing.T) {
	bin := resticBin(t)
	dir := t.TempDir()
	recovery := filepath.Join(dir, "recovery.key")
	dummyPolicyKey(t, recovery)
	items := []config.KeyItem{{ID: "recovery", Name: "recovery key", Path: recovery, USBOnly: true}}
	stick := repoAt(t, bin, filepath.Join(t.TempDir(), "stick"), "vault password", nil)
	if _, err := Write(context.Background(), stick, items, WriteOptions{USB: true, Create: true}); err != nil {
		t.Fatal(err)
	}
	plain, _ := os.ReadFile(recovery)
	os.Remove(recovery)
	prot, _ := policykey.Protect(plain, keyPW)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := WriteFromMemory(ctx, stick, recovery, prot); err == nil {
		t.Fatal("a cancelled write reported success")
	}
	vs, err := Versions(context.Background(), stick, recovery)
	if err != nil || len(vs) != 1 || vs[0].Locked {
		t.Errorf("after a cancel the stick holds %d versions (%v)", len(vs), err)
	}
	if es, _ := os.ReadDir(dir); len(es) != 0 {
		t.Errorf("left on this PC: %v", es)
	}
}

// Removing the old copies never removes the last good one, and keeps every
// other key in the snapshots it touches.
func TestPurgeUnlockedRefusesWithoutAGoodCopyAndKeepsTheRest(t *testing.T) {
	bin := resticBin(t)
	ctx := context.Background()
	d := dummyKeys(t)
	ops := filepath.Join(d.dir, "SigningKeys", "ops.key")
	dummyPolicyKey(t, ops)
	items := []config.KeyItem{{ID: "ops", Name: "ops key", Path: ops, Policy: true}, d.items[2]}
	repo := repoAt(t, bin, filepath.Join(t.TempDir(), "online"), "vault password", nil)
	if _, err := Write(ctx, repo, items, WriteOptions{Create: true}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := PurgeUnlocked(ctx, repo, ops, keyPW); err == nil {
		t.Fatal("old copies were removed while no copy had a password")
	}

	if err := ProtectFile(ops, keyPW); err != nil {
		t.Fatal(err)
	}
	time.Sleep(1100 * time.Millisecond) // a newer snapshot, by restic's clock
	if _, err := Write(ctx, repo, items, WriteOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := PurgeUnlocked(ctx, repo, ops, "not the key password"); err == nil {
		t.Fatal("old copies were removed with the wrong key password")
	}
	if n, _, err := PurgeUnlocked(ctx, repo, ops, keyPW); err != nil || n != 1 {
		t.Fatalf("purge: %d, %v", n, err)
	}
	snaps, _ := repo.Snapshots(ctx, TagKeys)
	for _, s := range snaps {
		entries, _ := Contents(ctx, repo, s.ID)
		if !holds(entries, d.release) {
			t.Errorf("snapshot %.8s lost the release key", s.ID)
		}
		for _, e := range entries {
			if strings.EqualFold(e.Path, ops) && !e.Locked {
				t.Errorf("snapshot %.8s still holds the ops key without a password", s.ID)
			}
		}
	}
}

// A copy without a password never quietly replaces a key that has one.
func TestRestoreAsksBeforeUndoingAPassword(t *testing.T) {
	bin := resticBin(t)
	ctx := context.Background()
	dir := t.TempDir()
	ops := filepath.Join(dir, "ops.key")
	dummyPolicyKey(t, ops)
	items := []config.KeyItem{{ID: "ops", Name: "ops key", Path: ops, Policy: true}}
	repo := repoAt(t, bin, filepath.Join(t.TempDir(), "r"), "vault password", nil)
	res, err := Write(ctx, repo, items, WriteOptions{Create: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := ProtectFile(ops, keyPW); err != nil {
		t.Fatal(err)
	}
	prot, _ := os.ReadFile(ops)

	r, err := Restore(ctx, repo, res.Snapshot, []string{ops}, RestoreOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Unprotect) != 1 || r.Unprotect[0].To != ops || r.Written != 0 {
		t.Fatalf("restore without asking: %+v", r)
	}
	if got, _ := os.ReadFile(ops); !bytes.Equal(got, prot) {
		t.Fatal("the protected key was replaced without asking")
	}
	r, err = Restore(ctx, repo, res.Snapshot, []string{ops}, RestoreOptions{Unprotect: true})
	if err != nil || r.Written != 1 || len(r.Kept) != 1 {
		t.Fatalf("restore when asked: %+v %v", r, err)
	}
	if got, _ := os.ReadFile(r.Kept[0]); !bytes.Equal(got, prot) {
		t.Error("the protected key was not kept beside the restored one")
	}
}

func TestStatusTellsAPasswordFromAStrayChange(t *testing.T) {
	dir := t.TempDir()
	ops := filepath.Join(dir, "ops.key")
	dummyPolicyKey(t, ops)
	recovery := filepath.Join(dir, "recovery.key")
	it := config.KeyItem{ID: "key-ops", Name: "ops key", Path: ops, Policy: true}
	rec := config.KeyItem{ID: "key-recovery", Name: "recovery key", Path: recovery, Policy: true, USBOnly: true}
	plainFP, _, _ := Fingerprint(ops)
	v := &config.KeyVault{Items: []config.KeyItem{it, rec}}
	v.Record(config.KeyCopy{Where: config.CopyOnline, Label: "online",
		Items: map[string]config.Fingerprint{"key-ops": plainFP}})
	v.Record(config.KeyCopy{Where: config.CopyUSB, Serial: "A", Label: "USB (E:)", Items: map[string]config.Fingerprint{
		"key-ops": plainFP, "key-recovery": {Files: 1, Bytes: 240}}})

	st := Check(v, nil)
	if is := st.Items[0]; !is.Policy || is.Password != "no" || is.Protect != "pc" {
		t.Errorf("a plain ops key: %+v", is)
	}
	if is := st.Items[1]; is.Password != "no" || is.Protect != "usb" {
		t.Errorf("a plain recovery key on the stick: %+v", is)
	}
	if !strings.Contains(strings.Join(st.Summary, "\n"), "No password yet") {
		t.Errorf("summary: %v", st.Summary)
	}

	// The key gets its password; the copies are not written yet. That is
	// said as what it is, not as a change nobody can account for.
	if err := ProtectFile(ops, keyPW); err != nil {
		t.Fatal(err)
	}
	st = Check(v, nil)
	is := st.Items[0]
	if is.Password != "yes" || is.Online != "nopassword" || len(is.NoPassword) != 2 {
		t.Fatalf("after protecting, before copying: %+v", is)
	}
	joined := strings.Join(is.Problems, "\n")
	if strings.Contains(joined, "changed since") || !strings.Contains(joined, "no password yet") {
		t.Errorf("problems: %v", is.Problems)
	}

	// Copies written: current, and the old copies are marked for removal.
	lockedFP, _, _ := Fingerprint(ops)
	v.Record(config.KeyCopy{Where: config.CopyOnline, Label: "online",
		Items: map[string]config.Fingerprint{"key-ops": lockedFP}})
	v.Record(config.KeyCopy{Where: config.CopyUSB, Serial: "A", Label: "USB (E:)",
		Items: map[string]config.Fingerprint{"key-ops": lockedFP}})
	is = Check(v, nil).Items[0]
	if is.Online != "current" || is.USBCurrent != 1 || len(is.NoPassword) != 0 || len(is.StaleIn) != 2 {
		t.Fatalf("after copying: %+v", is)
	}
	v.ClearStale(config.CopyOnline, "", "key-ops")
	v.ClearStale(config.CopyUSB, "A", "key-ops")
	if is := Check(v, nil).Items[0]; is.State != StateOK {
		t.Errorf("after cleanup: %+v", is)
	}
}

// An older copy of a different key — the one before it was replaced — is
// somebody's only copy of that key, and stays.
func TestPurgeKeepsAnOlderDifferentKey(t *testing.T) {
	bin := resticBin(t)
	ctx := context.Background()
	dir := t.TempDir()
	ops := filepath.Join(dir, "ops.key")
	dummyPolicyKey(t, ops) // the first key
	items := []config.KeyItem{{ID: "ops", Name: "ops key", Path: ops, Policy: true}}
	repo := repoAt(t, bin, filepath.Join(t.TempDir(), "r"), "vault password", nil)
	if _, err := Write(ctx, repo, items, WriteOptions{Create: true}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(1100 * time.Millisecond)
	dummyPolicyKey(t, ops) // replaced by a new key
	if _, err := Write(ctx, repo, items, WriteOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := ProtectFile(ops, keyPW); err != nil {
		t.Fatal(err)
	}
	time.Sleep(1100 * time.Millisecond)
	if _, err := Write(ctx, repo, items, WriteOptions{}); err != nil {
		t.Fatal(err)
	}
	n, kept, err := PurgeUnlocked(ctx, repo, ops, keyPW)
	if err != nil || n != 1 || kept != 1 {
		t.Fatalf("purge removed %d, kept %d (%v); want the same key's old copy gone and the other key kept", n, kept, err)
	}
	vs, _ := Versions(ctx, repo, ops)
	if len(vs) != 2 || !vs[0].Locked || vs[1].Locked {
		t.Errorf("after: %d versions", len(vs))
	}
}

// What adding a password leaves beside any policy key for a moment stays out
// of every backup.
func TestASetAsideKeyStaysOutOfBackups(t *testing.T) {
	bin := resticBin(t)
	ctx := context.Background()
	dir := t.TempDir()
	ops := filepath.Join(dir, "SigningKeys", "ops.key")
	write(t, ops, "DUMMY")
	write(t, ops+sufUnprotected+"abc", "DUMMY OLD")
	write(t, ops+sufProtecting+"abc", "DUMMY NEW")
	repo := repoAt(t, bin, filepath.Join(dir, "repo"), "pw", nil)
	repo.Aside = []string{strings.ToUpper(ops)}
	if err := repo.Init(ctx); err != nil {
		t.Fatal(err)
	}
	sum, err := repo.Backup(ctx, []string{filepath.Dir(ops)}, restic.BackupOptions{}, func(restic.Event) {})
	if err != nil {
		t.Fatal(err)
	}
	entries, _ := Contents(ctx, repo, sum.SnapshotID)
	if len(entries) != 1 || !strings.EqualFold(entries[0].Path, ops) {
		t.Errorf("the backup holds %v", paths(entries))
	}
}

// A record written before Spareshelf knew about passwords has no Locked flag.
// A key that already had its password then is the same file, not a new one.
func TestAnOldRecordOfAProtectedKeyIsNotAFalseAlarm(t *testing.T) {
	dir := t.TempDir()
	ops := filepath.Join(dir, "ops.key")
	dummyPolicyKey(t, ops)
	if err := ProtectFile(ops, keyPW); err != nil {
		t.Fatal(err)
	}
	fp, _, _ := Fingerprint(ops)
	old := fp
	old.Locked = false // as an older build recorded it
	v := &config.KeyVault{Items: []config.KeyItem{{ID: "key-ops", Name: "ops key", Path: ops, Policy: true}}}
	v.Record(config.KeyCopy{Where: config.CopyOnline, Label: "online", Items: map[string]config.Fingerprint{"key-ops": old}})
	if is := Check(v, nil).Items[0]; is.Online != "current" || is.State != StateOK && len(is.NoPassword) > 0 {
		t.Errorf("an old record of the protected key: %+v", is)
	}
	v.Record(config.KeyCopy{Where: config.CopyOnline, Label: "online", Items: map[string]config.Fingerprint{"key-ops": fp}})
	if c, _ := v.Online(); len(c.Stale) != 0 {
		t.Errorf("the same file was marked as leaving an old copy behind: %v", c.Stale)
	}
}

// A key deliberately taken off this PC stays off. The sweep used to see its
// name empty and an old copy beside it, take that for a crash, and put the
// copy back — a USB-only key back on the PC, without its password.
func TestSweepLeavesAKeyKeptOffThePCOff(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "recovery.key")
	dummyPolicyKey(t, path)
	aside := path + sufUnprotected + "aaa"
	if err := os.Rename(path, aside); err != nil {
		t.Fatal(err)
	}
	did, err := SweepLeftovers(path, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Error("the removed key was put back")
	}
	if _, err := os.Stat(aside); err != nil {
		t.Errorf("the copy aside was not left for the person: %v", err)
	}
	if len(did) != 1 {
		t.Errorf("the sweep reported %v", did)
	}

	v := &config.KeyVault{}
	it := config.KeyItem{ID: "recovery", USBOnly: true}
	if KeptOffPC(v, it) {
		t.Error("a USB-only key with no copy anywhere is taken as kept off the PC")
	}
	v.Record(config.KeyCopy{Where: config.CopyUSB, Serial: "A", Items: map[string]config.Fingerprint{"recovery": {Files: 1}}})
	if !KeptOffPC(v, it) {
		t.Error("a USB-only key a stick holds is not taken as kept off the PC")
	}
	if !KeptOffPC(&config.KeyVault{}, config.KeyItem{ID: "ops", RemovedAt: time.Now()}) {
		t.Error("a key Spareshelf removed is not taken as kept off the PC")
	}
}

// A key kept off the PC whose protection was cut off between its renames is
// finished, not lost: the verified protected file goes into place and the
// copy without a password is wiped.
func TestSweepFinishesAnInterruptedProtectionOfAKeyKeptOff(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "recovery.key")
	dummyPolicyKey(t, path)
	plain, _ := os.ReadFile(path)
	prot, err := policykey.Protect(plain, keyPW)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path, path+sufUnprotected+"aaa"); err != nil {
		t.Fatal(err)
	}
	write(t, path+sufProtecting+"aaa", string(prot))
	if _, err := SweepLeftovers(path, true); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(path); !bytes.Equal(got, prot) {
		t.Fatal("the protected key was not put in place")
	}
	if n := names(t, dir); len(n) != 1 {
		t.Errorf("left: %v", n)
	}
}

// Removing a key from the PC removes it whole, or not at all: an old copy
// without a password beside it that cannot be settled stops the removal
// before the stick is even read.
func TestRemoveFromPCRefusesWhileAnOldCopyIsBeside(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "recovery.key")
	dummyPolicyKey(t, path)
	plain, _ := os.ReadFile(path)
	// A key with no password, and an old copy beside it: nothing says the
	// copy is the same key, so the sweep leaves it.
	write(t, path+sufUnprotected+"aaa", string(plain))
	v := &config.KeyVault{Items: []config.KeyItem{{ID: "recovery", Name: "recovery key", Path: path, USBOnly: true}}}
	// No repository: the refusal comes before the stick is read.
	err := RemoveFromPC(context.Background(), v, "recovery", &restic.Repo{})
	if err == nil || !strings.Contains(err.Error(), "still beside it") {
		t.Fatalf("removal with an old copy beside it: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Error("the key was removed anyway")
	}
}

// An older copy a restore set aside counts as left beside the key, so removing
// the key from the PC refuses while it is there.
func TestLeftoversBesideIncludesWhatARestoreSetAside(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "id_ed25519")
	write(t, path, "key")
	write(t, path+".before-restore", "older key")
	write(t, path+".restore-123", "half restored")
	write(t, filepath.Join(dir, "id_ed25519.pub"), "not a leftover")
	got, err := leftoversBeside(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Errorf("leftovers = %v, want the two a restore left", got)
	}
}
