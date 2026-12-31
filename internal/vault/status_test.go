package vault

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/config"
)

// away is a vault of two keys, of which only one is on this PC: the other is kept on sticks
// alone, and has been taken off. on is what a stick has of the one that is here.
func away(t *testing.T) (v *config.KeyVault, on config.Fingerprint) {
	t.Helper()
	dir := t.TempDir()
	here := filepath.Join(dir, "ops.key")
	write(t, here, "DUMMY OPS KEY\n")
	on, ok, err := Fingerprint(here)
	if err != nil || !ok {
		t.Fatalf("%v %v", ok, err)
	}
	return &config.KeyVault{RepoPasswords: true, Items: []config.KeyItem{
		{ID: "ops", Name: "ops key", Path: here},
		{ID: "recovery", Name: "recovery key", Path: filepath.Join(dir, "recovery.key"), USBOnly: true, RemovedAt: time.Now()},
	}}, on
}

func stickOf(label, serial string, at time.Time, set map[string]time.Time, items map[string]config.Fingerprint) config.KeyCopy {
	return config.KeyCopy{Where: config.CopyUSB, Label: label, Serial: serial, At: at, Items: items,
		Passwords: len(set) > 0, PasswordRepos: set}
}

// A stick that had failed its check, or that somebody had tidied the copy off, went on being
// counted as a safe copy of all that was once on it. So did one that was lost, for good.
func TestAStickThatIsNoCopyAnyMoreDoesNotCount(t *testing.T) {
	set, now := map[string]time.Time{"NAS": time.Unix(1_700_000_000, 0)}, time.Now()
	for _, c := range []struct {
		name, fault string
		forget      bool
		item        string   // what is said of the key that is on sticks alone
		home        []string // and on Home
		guarded     bool
	}{
		{name: "sound", guarded: true},
		{name: "damaged", fault: config.FaultDamaged, item: "what holds a copy of it is damaged: ONE", guarded: true, home: []string{
			"Missing from this PC: recovery key.", "The copy on ONE is damaged, so it doesn't count any more.",
			"Need a USB copy: ops key.", "The passwords of your storage have no USB copy."}},
		{name: "gone", fault: config.FaultGone, item: "there is no copy of it", home: []string{
			"Missing from this PC: recovery key.", "ONE had a copy, and has none any more.",
			"Need a USB copy: ops key.", "The passwords of your storage have no USB copy."}},
		{name: "forgotten", forget: true, item: "there is no copy of it", home: []string{
			"Missing from this PC: recovery key.", "Need a USB copy: ops key.", "The passwords of your storage have no USB copy."}},
	} {
		v, on := away(t)
		v.Record(stickOf("ONE", "1", now, set, map[string]config.Fingerprint{"ops": on, "recovery": {Files: 1, Bytes: 9, Newest: 5}}))
		v.SetFault(config.CopyUSB, "1", c.fault)
		if c.forget && !v.Forget(config.CopyUSB, "1") {
			t.Errorf("%s: it was not on the list", c.name)
		}
		st := CheckWith(v, Known{Passwords: set})
		if !slices.Equal(st.Summary, c.home) {
			t.Errorf("%s: Home says %q, want %q", c.name, st.Summary, c.home)
		}
		want := StateOK
		if c.item != "" {
			want = StateBad
		}
		is := st.Items[1]
		if said := strings.Join(is.Problems, " "); is.State != want || c.item != "" && !strings.Contains(said, c.item) || c.item == "" && said != "" {
			t.Errorf("%s: the key is %s, %q", c.name, is.State, said)
		}
		if is.Guarded != c.guarded || st.Items[0].Guarded {
			t.Errorf("%s: guarded is %v and %v", c.name, is.Guarded, st.Items[0].Guarded)
		}

		// With a second one that has everything, nothing is missing, and the first is still named.
		v.Record(stickOf("TWO", "2", now, set, map[string]config.Fingerprint{"ops": on, "recovery": {Files: 1, Bytes: 9, Newest: 5}}))
		st = CheckWith(v, Known{Passwords: set})
		if lines := len(st.Summary); st.Items[1].State != StateOK || c.fault == "" && lines > 0 || c.fault != "" && lines != 1 {
			t.Errorf("%s, beside a good one: %s, %q", c.name, st.Items[1].State, st.Summary)
		}
	}
}

// Every stick with some version of a key that is not on this PC was as good as any other. The
// one with the older version was the one that came back, and nobody had said that there were two.
func TestWhichStickHasTheLaterVersionIsSaid(t *testing.T) {
	now := time.Now()
	v, on := away(t)
	has := func(newest int64, locked bool) map[string]config.Fingerprint {
		return map[string]config.Fingerprint{"ops": on, "recovery": {Files: 1, Bytes: 9, Newest: newest, Locked: locked}}
	}
	set := func(sticks ...config.KeyCopy) ItemStatus {
		v.Copies = nil
		for _, c := range sticks {
			v.Record(c)
		}
		return Check(v, nil).Items[1]
	}

	is := set(stickOf("ONE", "1", now, nil, has(100, false)), stickOf("TWO", "2", now, nil, has(200, false)))
	want := "ONE has an older version of it than TWO. To bring that up to date, restore it from TWO, copy to ONE, and remove it from this PC again."
	if is.USBCurrent != 1 || is.USBOlder != 1 || is.State != StateOK || !slices.Equal(is.Problems, []string{want}) {
		t.Errorf("%d current and %d older, %s, %q", is.USBCurrent, is.USBOlder, is.State, is.Problems)
	}
	// Whether anybody has read the later one lately is what counts, and not the other.
	is = set(stickOf("ONE", "1", now, nil, has(100, false)), stickOf("TWO", "2", now.AddDate(0, 0, -200), nil, has(200, false)))
	if is.State != StateWarn || !strings.Contains(strings.Join(is.Problems, " "), "none has been read back for 200 days") {
		t.Errorf("with the later one unread for long: %s, %q", is.State, is.Problems)
	}
	// Two of one make, in the same letter one after the other.
	is = set(stickOf("STICK (E:)", "1", time.Date(2026, 3, 1, 12, 0, 0, 0, time.Local), nil, has(100, false)),
		stickOf("STICK (E:)", "2", time.Date(2026, 9, 5, 12, 0, 0, 0, time.Local), nil, has(200, false)))
	if said := strings.Join(is.Problems, " "); !strings.Contains(said, "STICK (E:) of 1 Mar 2026 has an older version of it than STICK (E:) of 5 Sep 2026.") {
		t.Errorf("two by one name: %q", said)
	}
	// The same on both, and one that got its password on each of them by itself.
	if is = set(stickOf("ONE", "1", now, nil, has(100, false)), stickOf("TWO", "2", now, nil, has(100, false))); is.USBCurrent != 2 || len(is.Problems) > 0 {
		t.Errorf("the same on both: %d, %q", is.USBCurrent, is.Problems)
	}
	v.Items[1].Policy = true
	if is = set(stickOf("ONE", "1", now, nil, has(100, true)), stickOf("TWO", "2", now, nil, has(200, true))); is.USBCurrent != 2 || len(is.Problems) > 0 {
		t.Errorf("a password added on each: %d, %q", is.USBCurrent, is.Problems)
	}
}

// Nothing on a stick may be the last of its kind without whoever takes it off the list
// hearing of it.
func TestWhatOneStickAloneHas(t *testing.T) {
	now, set := time.Now(), map[string]time.Time{"NAS": time.Unix(1_700_000_000, 0)}
	v, on := away(t)
	both := func() map[string]config.Fingerprint {
		return map[string]config.Fingerprint{"ops": on, "recovery": {Files: 1, Bytes: 9, Newest: 5}}
	}
	v.Record(stickOf("ONE", "1", now, set, both()))
	check := func(when string, lost, bare []string, passwords bool) {
		t.Helper()
		if l, b, p := OnlyOn(v, "1"); !slices.Equal(l, lost) || !slices.Equal(b, bare) || p != passwords {
			t.Errorf("%s: lost %q, bare %q, passwords %v", when, l, b, p)
		}
	}
	check("by itself", []string{"recovery key"}, []string{"ops key"}, true)
	v.SetFault(config.CopyUSB, "1", config.FaultDamaged)
	check("damaged", []string{"recovery key"}, []string{"ops key"}, true) // some of it may still come back
	v.SetFault(config.CopyUSB, "1", config.FaultGone)
	check("gone", nil, nil, false)
	v.SetFault(config.CopyUSB, "1", "")
	v.Record(stickOf("TWO", "2", now, set, both()))
	check("beside another", nil, nil, false)
	v.SetFault(config.CopyUSB, "2", config.FaultDamaged)
	check("beside a damaged one", []string{"recovery key"}, []string{"ops key"}, true)
	v.Forget(config.CopyUSB, "2")
	v.Record(config.KeyCopy{Where: config.CopyOnline, At: now, Items: map[string]config.Fingerprint{"ops": on}})
	check("beside an online copy", []string{"recovery key"}, nil, true)
	if l, b, p := OnlyOn(v, "3"); len(l)+len(b) > 0 || p {
		t.Errorf("a stick that is not on the list has %q, %q, %v", l, b, p)
	}
}

// A key that Spareshelf signs in with and that no copy had was not on the page at all. One that
// the vault looks after by another of its names is.
func TestAKeyThatThisPCSignsInWithIsNamed(t *testing.T) {
	v, on := away(t)
	dir := filepath.Join(t.TempDir(), "keys")
	key, link := filepath.Join(dir, "id_box"), filepath.Join(t.TempDir(), "link")
	write(t, key, "DUMMY")
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, dir).CombinedOutput(); err != nil {
		t.Skipf("no junction: %v %s", err, out)
	}
	known := Known{SignIns: []SignIn{{Path: key, For: []string{"“server”", "cleanups"}}}}
	v.Record(stickOf("ONE", "1", time.Now(), nil, map[string]config.Fingerprint{"ops": on, "recovery": {Files: 1, Bytes: 9, Newest: 5}}))
	v.RepoPasswords = false

	st := CheckWith(v, known)
	if len(st.Loose) != 1 || st.Loose[0].Path != key || st.State != StateWarn ||
		!slices.Equal(st.Summary, []string{"The key for “server” and cleanups has no copy: the key vault doesn't look after it."}) {
		t.Errorf("without it on the list: %+v, %s, %q", st.Loose, st.State, st.Summary)
	}
	for _, at := range []string{key, dir, strings.ToUpper(dir), link, filepath.Join(link, "id_box")} {
		v.Items[0] = config.KeyItem{ID: "ops", Name: "server's", Path: at, USBOnly: true}
		fp, ok, err := Fingerprint(BehindLink(at))
		if err != nil || !ok {
			t.Fatal(at, ok, err)
		}
		v.Copies[0].Items["ops"] = fp
		st := CheckWith(v, known)
		if len(st.Loose) > 0 {
			t.Errorf("looked after as %s, and it is said not to be", at)
		}
		if is := st.Items[0]; is.Removable || is.State != StateOK ||
			!slices.Equal(is.Problems, []string{"It stays on this PC, because Spareshelf signs in with it for “server” and cleanups."}) {
			t.Errorf("as %s: it could be taken off this PC: %+v", at, is)
		}
		if st := Check(v, nil); !st.Items[0].Removable {
			t.Errorf("as %s, and with nothing that signs in with it, it stays: %+v", at, st.Items[0])
		}
	}
}

// Home goes by the lines, and there was none for a key that nothing is known of.
func TestAKeyThatCannotBeRead(t *testing.T) {
	v := &config.KeyVault{Items: []config.KeyItem{{ID: "odd", Name: "odd key", Path: filepath.Join(t.TempDir(), "a\x00b.key")}}}
	if st := Check(v, nil); st.Items[0].State != StateBad || !slices.Contains(st.Summary, "Spareshelf could not read: odd key.") {
		t.Errorf("the key is %+v, and Home says %q", st.Items[0], st.Summary)
	}
}

// What the files on a stick tell without its password.
func TestAStickThatHasLostItsCopy(t *testing.T) {
	const id = "0123456789abcdef"
	make := func(files ...string) string {
		root := t.TempDir()
		for _, f := range files {
			write(t, filepath.Join(USBRepo(root), filepath.FromSlash(f)), "x")
		}
		return root
	}
	all := []string{"config", "keys/" + id, "snapshots/" + id, "index/" + id, "data/01/" + id}
	for name, c := range map[string]struct {
		root, fault string
		there       bool
	}{
		"whole":                  {make(all...), "", true},
		"nothing on it":          {t.TempDir(), config.FaultGone, false},
		"begun, and nothing yet": {make("config", "keys/"+id), config.FaultGone, false},
		"without its config":     {make(all[1:]...), config.FaultDamaged, true},
		"with the keys alone":    {make("keys/" + id), config.FaultDamaged, false},
		"with another's copies":  {make("config", "keys/"+id, "keys/ffff", "snapshots/ffff"), "", false},
		"another vault":          {make("config", "keys/ffff", "snapshots/ffff"), config.FaultGone, false},
		"without its keys":       {make("config", "snapshots/"+id), config.FaultDamaged, true},
		"pulled out":             {filepath.Join(t.TempDir(), "not here"), "", false},
	} {
		if got := CopyFault(c.root, config.KeyCopy{Vault: []string{id}}); got != c.fault {
			t.Errorf("%s: %q, want %q", name, got, c.fault)
		}
		if got := CopyThere(c.root, id); got != c.there {
			t.Errorf("%s: the copy is there: %v", name, got)
		}
	}
}

// One damaged key had none of the others come back, and the list of what is on the stick could
// not be read either.
func TestADamagedKeyDoesNotKeepTheOthers(t *testing.T) {
	bin, ctx, dir := resticBin(t), t.Context(), t.TempDir()
	noise := func(i int) string { // so that each of them is a part of the pack by itself
		var b strings.Builder
		for n := uint32(i); b.Len() < 4000; {
			n = n*1664525 + 1013904223
			b.WriteByte(byte(33 + n>>24%90))
		}
		return b.String()
	}
	item := config.KeyItem{ID: "keys", Name: "keys", Path: filepath.Join(dir, "keys")}
	was := map[string]string{}
	for i, name := range []string{"a", "b", "c", "d"} {
		was[filepath.Join(item.Path, name)] = noise(i + 1)
		write(t, filepath.Join(item.Path, name), noise(i+1))
	}
	stick := filepath.Join(dir, "stick")
	repo := repoAt(t, bin, stick, "the vault's", nil)
	res, err := Write(ctx, repo, []config.KeyItem{item}, WriteOptions{USB: true, Create: true})
	if err != nil {
		t.Fatal(err)
	}
	entries, err := Contents(ctx, repo, res.Snapshot)
	if err != nil || len(entries) != 4 || InCopy(repo, entries, item.Path).Files != 4 {
		t.Fatalf("the copy as it was made: %+v, %v", entries, err)
	}

	pack := ""
	for _, p := range must(files(filepath.Join(stick, "data"))) {
		if pack == "" || len(read(t, p)) > len(read(t, pack)) {
			pack = p
		}
	}
	sound := []byte(read(t, pack))
	put := func(b []byte) {
		t.Helper()
		if err := os.Chmod(pack, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(pack, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	bad := slices.Clone(sound)
	bad[len(bad)/2] ^= 0x55
	put(bad)

	entries, err = Contents(ctx, repo, res.Snapshot)
	if err != nil {
		t.Fatalf("the list of a copy with one damaged file: %v", err)
	}
	var broken []string
	for _, e := range entries {
		if e.Damaged {
			broken = append(broken, e.Path)
		}
	}
	if len(entries) != 4 || len(broken) != 1 || InCopy(repo, entries, item.Path).Files != 0 {
		t.Fatalf("one file is damaged, and it lists %+v", entries)
	}
	if err := os.RemoveAll(item.Path); err != nil {
		t.Fatal(err)
	}
	opt := RestoreOptions{Done: map[string]bool{}}
	got, err := Restore(ctx, repo, res.Snapshot, []string{item.Path}, opt)
	if err != nil || got.Written != 3 || len(got.Left) != 1 || got.Left[0].To != broken[0] || !got.Left[0].Damaged {
		t.Errorf("it brought back %+v, %v", got, err)
	}
	for path, text := range was {
		if path == broken[0] {
			if _, err := os.Stat(path); err == nil {
				t.Errorf("%s is damaged, and it is here all the same", path)
			}
		} else if read(t, path) != text {
			t.Errorf("%s came back as something else", path)
		}
	}
	if _, _, err := verify(ctx, repo, res.Snapshot, []string{item.Path}, nil); err == nil {
		t.Error("a copy with a damaged file passed for a good one")
	}

	// Nothing is left of any of them. That is four files that are damaged, and no more.
	put(nil)
	if entries, err := Contents(ctx, repo, res.Snapshot); err != nil || len(entries) != 4 ||
		slices.ContainsFunc(entries, func(e Entry) bool { return !e.Damaged }) {
		t.Errorf("with nothing left of them: %+v, %v", entries, err)
	}

	// A stick that is pulled out meanwhile has no damaged files. They are on it.
	put(bad)
	for run := 2; run <= 4; run++ {
		out := repoAt(t, bin, stick, "the vault's", nil)
		n := 0
		out.Password = func() (string, error) {
			if n++; n == run {
				if err := os.Rename(stick, stick+" out"); err != nil {
					t.Error(err)
				}
			}
			return "the vault's", nil
		}
		entries, err := Contents(ctx, out, res.Snapshot)
		if n < run && run > 2 { // it had all of them by then: fewer runs do where the damaged one is the last
			break
		}
		if err == nil || slices.ContainsFunc(entries, func(e Entry) bool { return e.Damaged && e.Path != broken[0] }) {
			t.Errorf("pulled out at restic's run %d of %d: %v, %+v", run, n, err, entries)
		}
		if err := os.Rename(stick+" out", stick); err != nil {
			t.Fatal(err)
		}
	}
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}
