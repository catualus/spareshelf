package config

import (
	"maps"
	"slices"
	"testing"
	"time"
)

// Two files by one name were saved with one ID, and a folder with nothing in it as copied.
// Settings that say so are put right as they are read, each time in the same way.
func TestAVaultSavedWithFaultsIsPutRight(t *testing.T) {
	saved := []byte(`{"version": 3, "pc": "PC", "keys": {"items": [
		{"id": "key-deploy-key", "name": "deploy.key", "path": "C:\\shop\\deploy.key"},
		{"id": "key-deploy-key-2", "name": "deploy.key (blog)", "path": "C:\\blog\\deploy.key"},
		{"id": "key-deploy-key", "name": "deploy.key (forum)", "path": "C:\\forum\\deploy.key", "usbOnly": true},
		{"id": "ssh", "name": "SSH keys", "path": "C:\\Users\\ann\\.ssh"}],
		"copies": [{"where": "usb", "serial": "1111", "items": {"key-deploy-key": {"files": 1, "bytes": 20}, "ssh": {"files": 0}}}]}}`)
	for range 2 {
		c, err := Parse(saved)
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, it := range c.Keys.Items {
			ids = append(ids, it.ID)
		}
		if want := []string{"key-deploy-key", "key-deploy-key-2", "key-deploy-key-3", "ssh"}; !slices.Equal(ids, want) {
			t.Errorf("the keys are called %q, want %q", ids, want)
		}
		if got := slices.Sorted(maps.Keys(c.Keys.Copies[0].Items)); !slices.Equal(got, []string{"key-deploy-key"}) {
			t.Errorf("the stick is said to have %q", got)
		}
		if id := c.Keys.FreeID("Deploy.key"); id != "key-deploy-key-4" {
			t.Errorf("another one by that name would be called %s", id)
		}
	}
}

func TestCoversIgnoresCaseAndStopsAtFolderBoundaries(t *testing.T) {
	cases := []struct {
		root, path string
		want       bool
	}{
		{`C:\Users\x\Keys`, `C:\Users\x\Keys\recovery.key`, true},
		{`C:\Users\x\Keys`, `c:\users\X\keys\RECOVERY.KEY`, true},
		{`C:\Users\x\Keys`, `C:\Users\x\Keys`, true},
		// A sibling whose name starts the same is not inside.
		{`C:\Users\x\Keys`, `C:\Users\x\KeysOld\recovery.key`, false},
		{`C:\`, `C:\anything`, true},
	}
	for _, c := range cases {
		if got := Covers(c.root, c.path); got != c.want {
			t.Errorf("Covers(%q, %q) = %v, want %v", c.root, c.path, got, c.want)
		}
	}
}

func TestNeverOnlineListsOnlyUSBOnlyKeys(t *testing.T) {
	c := &Config{}
	if c.NeverOnline() != nil {
		t.Error("no vault, yet something is kept off")
	}
	c.Keys = &KeyVault{Items: []KeyItem{
		{ID: "a", Path: `C:\k\ops.key`},
		{ID: "b", Path: `C:\k\recovery.key`, USBOnly: true},
	}}
	got := c.NeverOnline()
	if len(got) != 1 || got[0] != `C:\k\recovery.key` {
		t.Errorf("NeverOnline = %v", got)
	}
}

func TestRecordKeepsOneEntryPerPlace(t *testing.T) {
	v := &KeyVault{}
	now := time.Now()
	v.Record(KeyCopy{Where: CopyOnline, Snapshot: "1", At: now})
	v.Record(KeyCopy{Where: CopyUSB, Serial: "A", Snapshot: "2", At: now})
	v.Record(KeyCopy{Where: CopyUSB, Serial: "B", Snapshot: "3", At: now})
	v.Record(KeyCopy{Where: CopyOnline, Snapshot: "4", At: now})
	v.Record(KeyCopy{Where: CopyUSB, Serial: "A", Snapshot: "5", At: now})

	if on, _ := v.Online(); on.Snapshot != "4" {
		t.Errorf("online copy is %q, want the newest", on.Snapshot)
	}
	usb := v.USB()
	if len(usb) != 2 || usb[0].Snapshot != "5" || usb[1].Snapshot != "3" {
		t.Errorf("sticks: %+v", usb)
	}
}

// A copy made after a key left the PC does not hold it, but the place does,
// in an older snapshot. The record must go on saying so.
func TestANewCopyKeepsWhatTheOldOneHeld(t *testing.T) {
	v := &KeyVault{Items: []KeyItem{{ID: "ops"}, {ID: "recovery", USBOnly: true}}}
	v.Record(KeyCopy{Where: CopyUSB, Serial: "A", Snapshot: "1",
		Items: map[string]Fingerprint{"ops": {Files: 1}, "recovery": {Files: 1, Bytes: 9}, "gone": {}}})
	v.Record(KeyCopy{Where: CopyUSB, Serial: "A", Snapshot: "2",
		Items: map[string]Fingerprint{"ops": {Files: 1, Bytes: 5}}})
	usb := v.USB()[0]
	if usb.Snapshot != "2" || usb.Items["ops"].Bytes != 5 {
		t.Errorf("the new copy did not replace the old: %+v", usb)
	}
	if usb.Items["recovery"].Bytes != 9 {
		t.Error("the stick no longer records the key only its older snapshot holds")
	}
	if _, ok := usb.Items["gone"]; ok {
		t.Error("an item no longer in the vault was carried forward")
	}
	v.Drop(CopyUSB, "A", "recovery")
	if _, ok := v.USB()[0].Items["recovery"]; ok {
		t.Error("Drop left the entry")
	}
}

func TestAnUnknownMarkingCountsAsNow(t *testing.T) {
	before := time.Now()
	if (KeyItem{}).MarkedAt().Before(before) {
		t.Error("an item with no marking time claims to have been USB-only before now")
	}
	at := time.Date(2026, 11, 8, 12, 0, 0, 0, time.UTC)
	if !(KeyItem{USBOnlySince: at}).MarkedAt().Equal(at) {
		t.Error("the recorded time was not used")
	}
}

// A repository made new holds the copy just written and nothing older, so
// nothing from the place's earlier record carries forward — not a key that
// is no longer on the PC, not the repository passwords, not stale copies.
func TestReplaceForgetsWhatANewRepositoryDoesNotHold(t *testing.T) {
	v := &KeyVault{Items: []KeyItem{{ID: "ops"}, {ID: "recovery", USBOnly: true}}}
	v.Record(KeyCopy{Where: CopyUSB, Serial: "A", Snapshot: "1", Passwords: true, Stale: []string{"ops"},
		Items: map[string]Fingerprint{"ops": {Files: 1}, "recovery": {Files: 1}}})
	v.Record(KeyCopy{Where: CopyUSB, Serial: "B", Snapshot: "2",
		Items: map[string]Fingerprint{"recovery": {Files: 1}}})

	v.Replace(KeyCopy{Where: CopyUSB, Serial: "A", Snapshot: "3",
		Items: map[string]Fingerprint{"ops": {Files: 1}}})
	a, _ := v.Copy(CopyUSB, "A")
	if _, held := a.Items["recovery"]; held || a.Passwords || len(a.Stale) > 0 || a.Snapshot != "3" {
		t.Errorf("the new repository inherited the old record: %+v", a)
	}
	if b, _ := v.Copy(CopyUSB, "B"); len(b.Items) != 1 {
		t.Errorf("another stick's record changed: %+v", b)
	}
	v.Replace(KeyCopy{Where: CopyOnline, Snapshot: "4"})
	if on, ok := v.Online(); !ok || on.Snapshot != "4" || len(v.Copies) != 3 {
		t.Errorf("a first online copy was not added: %+v", v.Copies)
	}
}

// Which repository passwords a stick holds comes from the newest write that
// held any: a copy of the keys alone leaves it, and a copy with passwords
// replaces it.
func TestRecordKeepsWhichPasswordsAStickHolds(t *testing.T) {
	first := time.Now()
	v := &KeyVault{}
	v.Record(KeyCopy{Where: CopyUSB, Serial: "A", Passwords: true,
		PasswordRepos: map[string]time.Time{"personal": first}})
	v.Record(KeyCopy{Where: CopyUSB, Serial: "A"})
	if c, _ := v.Copy(CopyUSB, "A"); !c.Passwords || !c.PasswordRepos["personal"].Equal(first) {
		t.Errorf("a copy without passwords lost the record of them: %+v", c)
	}
	later := first.Add(time.Hour)
	v.Record(KeyCopy{Where: CopyUSB, Serial: "A", Passwords: true,
		PasswordRepos: map[string]time.Time{"bulk": later}})
	c, _ := v.Copy(CopyUSB, "A")
	if _, kept := c.PasswordRepos["personal"]; kept || !c.PasswordRepos["bulk"].Equal(later) {
		t.Errorf("a copy with passwords did not replace the record: %+v", c.PasswordRepos)
	}
}
