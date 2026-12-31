package restore

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"github.com/catualus/spareshelf/internal/restic"
)

// theirs is the permissions of a user's folder: the system, administrators and
// the one account, and nothing from the folder above.
func theirs(account string) string {
	return "D:(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;FA;;;" + account + ")"
}

const (
	// anotherAccount is one that this PC does not have, as every account of
	// another PC is here, and every one from before Windows was installed again.
	anotherAccount = "S-1-5-21-1-2-3-1001"
	// ofUsers is what C:\Users has: all may look, and only administrators may
	// change anything.
	ofUsers = "D:(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;0x1200a9;;;BU)(A;OICI;0x1200a9;;;WD)"
)

func myAccount(t *testing.T) string {
	t.Helper()
	me, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	return me.User.Sid.String()
}

func permit(t *testing.T, path, sddl string, alone bool) {
	t.Helper()
	if err := setPermissions(path, sddl, alone); err != nil {
		t.Fatalf("permissions of %s: %v", path, err)
	}
}

// permissions are who may do what with path, each on its own and in order.
func permissions(t *testing.T, path string) []string {
	t.Helper()
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatalf("permissions of %s: %v", path, err)
	}
	_, list, _ := strings.Cut(sd.String(), "(")
	each := strings.Split(strings.TrimSuffix(list, ")"), ")(")
	if me := myAccount(t); strings.HasSuffix(me, "-500") { // the one that every PC has, for which there is a short name
		for i, one := range each {
			if who, is := strings.CutSuffix(one, ";LA"); is {
				each[i] = who + ";" + me
			}
		}
	}
	slices.Sort(each)
	return each
}

// likeItsFolder checks that a file has the permissions that a new one in the
// same folder gets, and that is all.
func likeItsFolder(t *testing.T, path string) {
	t.Helper()
	fresh := filepath.Join(filepath.Dir(path), "made here.txt")
	write(t, fresh, "")
	defer os.Remove(fresh)
	if got, want := permissions(t, path), permissions(t, fresh); !slices.Equal(got, want) {
		t.Errorf("%s has the permissions %q, and a new file beside it %q", path, got, want)
	}
}

// removable is a folder for a test that can be removed after it whatever became
// of the permissions in it. Most can be without setting those anew, which takes
// longer than many a test: takeown goes through the 256 folders of each storage.
func removable(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Cleanup(func() { _ = RemoveStaging(dir) })
	return dir
}

func localRestic(t *testing.T, dir string) *restic.Repo {
	t.Helper()
	bin := filepath.Join(os.Getenv("LOCALAPPDATA"), "Microsoft", "WinGet", "Links", "restic.exe")
	if _, err := os.Stat(bin); err != nil {
		t.Skip("restic not installed")
	}
	repo := &restic.Repo{
		Binary: bin, URL: filepath.Join(dir, "repo"), Backend: "local", Connections: 2,
		CacheDir: filepath.Join(dir, "cache"), Password: restic.StaticPassword("test"),
	}
	if err := repo.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
	return repo
}

// On a new PC, or after Windows was installed again, someone has another account
// than the one their backups name. None of it could be restored there, in any of
// the ways there are.
func TestRestoringWhatBelongedToAnotherAccount(t *testing.T) {
	tmp := removable(t)
	repo := localRestic(t, tmp)
	home := filepath.Join(tmp, "Users", "Anna")
	docs := filepath.Join(home, "Documents")
	files := map[string]string{"letter.txt": "dear all", filepath.Join("2025", "plan.txt"): "the plan"}
	for name, text := range files {
		write(t, filepath.Join(docs, name), text)
	}
	permit(t, home, theirs(anotherAccount), true)
	// Whoever runs this can read what is in it besides, or there could be no
	// backup of it here.
	permit(t, docs, "D:(A;OICI;0x1200a9;;;"+myAccount(t)+")", false)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	sum, err := repo.Backup(ctx, []string{docs}, restic.BackupOptions{}, func(restic.Event) {})
	if err != nil {
		t.Fatal(err)
	}

	// Anna is on the new PC now, with a folder of the same name that is hers.
	resetACLs(home)
	if err := os.RemoveAll(home); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	permit(t, home, theirs(myAccount(t)), true)

	for _, c := range []struct {
		how     string
		restore func(t *testing.T) (at string)
		alike   bool // its files have their folder's permissions and nothing else
	}{
		{"a copy in a folder", func(t *testing.T) string {
			dest := filepath.Join(tmp, "copy")
			res, err := SaveTo(ctx, repo, sum.SnapshotID, []string{docs}, dest, FileOptions{Verify: true}, nil)
			if err != nil || len(res.Warnings) > 0 || res.Files != 2 {
				t.Errorf("%v, %+v", err, res)
			}
			return filepath.Join(dest, "Documents")
		}, false},
		{"back where it was", func(t *testing.T) string {
			// Until it is where it belongs, it is nobody's business but that of whoever restores it.
			var who []string
			res, err := PutBack(ctx, repo, sum.SnapshotID, []string{docs}, FileOptions{Verify: true}, func(restic.Event) {
				if in, _ := filepath.Glob(fmt.Sprintf(`%s\%s*-%d-*`, filepath.VolumeName(tmp), stagingName, os.Getpid())); len(in) == 1 {
					who = permissions(t, in[0])
				}
			})
			if err != nil || len(res.Warnings) > 0 || res.Created != 2 {
				t.Errorf("%v, %+v", err, res)
			}
			if len(who) == 0 {
				t.Error("nobody saw where it was meanwhile")
			}
			for _, may := range who { // OW is whoever a file belongs to, which is the one who restores it
				if !slices.ContainsFunc([]string{"SY", "BA", "OW", myAccount(t)}, func(one string) bool { return strings.HasSuffix(may, ";"+one) }) {
					t.Errorf("meanwhile it was open to %s", may)
				}
			}
			return docs
		}, true},
		{"a whole backup into a folder", func(t *testing.T) string {
			target := filepath.Join(tmp, "whole")
			// Twice, as someone does who wants another backup beside the first.
			at := ""
			for i := range 2 {
				res, err := ToFolder(ctx, repo, sum.SnapshotID, target, Options{Verify: true, Paths: []string{docs}, Name: "once more"}, nil)
				if err != nil || len(res.Warnings)+len(res.Lost) > 0 || res.Files != 2 {
					t.Fatalf("%v, %+v", err, res)
				}
				if at = res.Target; (at == target) != (i == 0) {
					t.Errorf("the %d. went into %s", i+1, at)
				}
			}
			return filepath.Join(at, "C")
		}, false},
		{"a whole backup back where it was", func(t *testing.T) string {
			res, err := ToOriginal(ctx, repo, sum.SnapshotID, []string{docs}, Options{Verify: true}, nil)
			if err != nil || len(res.Warnings) > 0 {
				t.Errorf("%v, %+v", err, res)
			}
			return docs
		}, true},
	} {
		t.Run(c.how, func(t *testing.T) {
			at := c.restore(t)
			in := at
			if filepath.Base(at) == "C" {
				in = filepath.Join(filepath.Dir(at), filepath.FromSlash(restic.SnapshotPath(docs)))
			}
			for name, text := range files {
				p := filepath.Join(in, name)
				if got, err := os.ReadFile(p); err != nil || string(got) != text {
					t.Errorf("%s reads %q: %v", name, got, err)
					continue
				}
				if c.alike {
					likeItsFolder(t, p)
				}
				if err := os.WriteFile(p, []byte("changed"), 0o600); err != nil {
					t.Errorf("%s cannot be changed: %v", name, err)
				}
			}
			if err := os.RemoveAll(at); err != nil {
				t.Errorf("it cannot be deleted again: %v", err)
			}
		})
	}

	// She has another name on the new PC, and nobody but an administrator may
	// make a user's folder.
	resetACLs(home)
	if err := os.RemoveAll(home); err != nil {
		t.Fatal(err)
	}
	permit(t, filepath.Dir(home), ofUsers, true)
	res, err := PutBack(ctx, repo, sum.SnapshotID, []string{docs}, FileOptions{Conflict: Replace}, nil)
	if want := (Refused("Windows does not let you make " + docs + "; save a copy to a folder of your own instead")); err != want {
		t.Errorf("where her folder cannot be made it says %q, %+v", err, res)
	}
	noneLeft(t, filepath.VolumeName(tmp)+`\`)
}

// What somebody gave a file on purpose is part of what they backed up, and comes
// back with it on the PC it was made on.
func TestPermissionsComeBackForTheAccountTheyName(t *testing.T) {
	tmp := removable(t)
	repo := localRestic(t, tmp)
	home := filepath.Join(tmp, "Users", "Anna")
	docs := filepath.Join(home, "Documents")
	shared, own := filepath.Join(docs, "for guests.txt"), filepath.Join(docs, "letter.txt")
	write(t, shared, "come in")
	write(t, own, "dear all")
	permit(t, home, theirs(myAccount(t)), true)
	permit(t, shared, "D:(A;;FR;;;BG)", false)
	was := map[string][]string{}
	for _, p := range []string{shared, own} {
		was[p] = permissions(t, p)
	}
	if !slices.Contains(was[shared], "A;;FR;;;BG") || len(was[own]) != 3 {
		t.Fatalf("the permissions to begin with are %q", was)
	}
	sum, err := repo.Backup(t.Context(), []string{docs}, restic.BackupOptions{}, func(restic.Event) {})
	if err != nil {
		t.Fatal(err)
	}
	as := func(how, dir string) {
		t.Helper()
		for p, want := range was {
			if got := permissions(t, filepath.Join(dir, filepath.Base(p))); !slices.Equal(got, want) {
				t.Errorf("%s, %s has the permissions %q, and had %q", how, filepath.Base(p), got, want)
			}
		}
	}

	dest := filepath.Join(tmp, "copy")
	if _, err := SaveTo(t.Context(), repo, sum.SnapshotID, []string{docs}, dest, FileOptions{}, nil); err != nil {
		t.Fatal(err)
	}
	as("as a copy", filepath.Join(dest, "Documents"))

	for how, restore := range map[string]func() error{
		"put back": func() error {
			_, err := PutBack(t.Context(), repo, sum.SnapshotID, []string{docs}, FileOptions{Conflict: Replace}, nil)
			return err
		},
		"put back whole": func() error {
			_, err := ToOriginal(t.Context(), repo, sum.SnapshotID, []string{docs}, Options{}, nil)
			return err
		},
	} {
		for what, gone := range map[string]string{"the folder": docs, "a file": shared} {
			if err := os.RemoveAll(gone); err != nil {
				t.Fatal(err)
			}
			if err := restore(); err != nil {
				t.Fatal(err)
			}
			as(how+" after losing "+what, docs)
		}
	}
}

// The same as restic leaves it, with nothing in it for whoever restores it, not
// even leave to see what is there. A backup of that cannot be made here, so this
// is laid out by hand.
func TestOpeningWhatIsClosedToTheOneRestoringIt(t *testing.T) {
	tmp := removable(t)
	outside := filepath.Join(tmp, "outside")
	write(t, filepath.Join(outside, "not restored.txt"), "leave me alone")
	permit(t, outside, "D:(A;OICI;FA;;;SY)(A;OICI;0x1200a9;;;"+myAccount(t)+")", true)
	before := permissions(t, outside)

	// A name longer than Windows took for the first thirty years.
	deep := filepath.Join(strings.Repeat("a", 120), strings.Repeat("b", 120), "deep.txt")
	files := []string{"letter.txt", filepath.Join(".ssh", "id"), deep}
	lay := func(t *testing.T, staging, live string) {
		t.Helper()
		home := filepath.Dir(live)
		for _, f := range files {
			staged(t, staging, filepath.Join(live, f), f, time.Now())
		}
		at := stagedAt(staging, live)
		if out, err := exec.Command("cmd", "/c", "mklink", "/J", filepath.Join(at, "elsewhere"), outside).CombinedOutput(); err != nil {
			t.Fatalf("mklink: %v: %s", err, out)
		}
		// From the inside out, as restic does it.
		permit(t, filepath.Join(at, ".ssh", "id"), "D:(A;;FA;;;"+anotherAccount+")", true)
		permit(t, stagedAt(staging, home), theirs(anotherAccount), true)
		permit(t, filepath.Dir(stagedAt(staging, home)), ofUsers, true)
		if _, err := os.ReadDir(at); err == nil {
			t.Fatal("it can be looked into, so this tries nothing")
		}
	}
	came := func(t *testing.T, at string) {
		t.Helper()
		for _, f := range files {
			p := filepath.Join(at, f)
			if got := read(t, p); got != f {
				t.Errorf("%s reads %q", f, got)
			}
			likeItsFolder(t, p)
		}
		if got := permissions(t, outside); !slices.Equal(got, before) {
			t.Errorf("the folder that a link led to has the permissions %q now, and had %q", got, before)
		}
	}
	live := filepath.Join(tmp, "Users", "Anna", "Documents")

	items := []string{restic.SnapshotPath(live)}

	t.Run("a copy", func(t *testing.T) {
		dest := filepath.Join(tmp, "copy")
		staging := filepath.Join(dest, ".filesync-restore-1")
		lay(t, staging, live)
		if !anyLocked(staging, items) {
			t.Fatal("it is not seen to be locked")
		}
		adopt(staging)
		res := &FilesResult{}
		placeFlat(staging, items, dest, FileOptions{}, res)
		if len(res.Warnings)+len(res.Lost) > 0 {
			t.Fatalf("%q, %+v", res.Warnings, res.Lost)
		}
		came(t, filepath.Join(dest, "Documents"))
	})
	t.Run("a copy where nothing is passed on", func(t *testing.T) {
		for name, sddl := range map[string]string{"bare": "D:(A;;FA;;;", "once": "D:(A;OICINP;FA;;;"} {
			dest := filepath.Join(tmp, name)
			if err := os.Mkdir(dest, 0o755); err != nil {
				t.Fatal(err)
			}
			permit(t, dest, sddl+myAccount(t)+")", true)
			laid, staging := filepath.Join(tmp, "laid "+name), filepath.Join(dest, ".filesync-restore-1")
			lay(t, laid, live)
			if err := os.Rename(laid, staging); err != nil {
				t.Fatal(err)
			}
			permit(t, staging, "D:(A;;FA;;;"+myAccount(t)+")", true)
			adopt(staging)
			res := &FilesResult{}
			placeFlat(staging, items, dest, FileOptions{}, res)
			if len(res.Warnings)+len(res.Lost) > 0 {
				t.Fatalf("%s: %q, %+v", name, res.Warnings, res.Lost)
			}
			for _, f := range files {
				if p := filepath.Join(dest, "Documents", f); read(t, p) != f || !usable(p) {
					t.Errorf("%s: %s cannot be used, with the permissions %q", name, f, permissions(t, p))
				}
			}
		}
	})
	t.Run("put back", func(t *testing.T) {
		staging := filepath.Join(tmp, "staging")
		lay(t, staging, live)
		if !anyLocked(staging, items) {
			t.Fatal("it is not seen to be locked")
		}
		if err := Private(staging); err != nil {
			t.Fatal(err)
		}
		adopt(staging)
		res := &FilesResult{}
		_ = os.Remove(filepath.Join(stagedAt(staging, live), "elsewhere"))
		merge(staging, items[0], FileOptions{settle: true}, res)
		if len(res.Warnings) > 0 || res.Created != int64(len(files)) {
			t.Fatalf("%+v", res)
		}
		came(t, live)
	})
	t.Run("its own", func(t *testing.T) {
		staging := filepath.Join(tmp, "mine")
		staged(t, staging, filepath.Join(live, "letter.txt"), "dear all", time.Now())
		p := filepath.Join(stagedAt(staging, live), "letter.txt")
		if err := os.Chmod(p, 0o444); err != nil {
			t.Fatal(err)
		}
		unlock := lock(t, p)
		defer unlock()
		if anyLocked(staging, []string{live, filepath.Join(live, "not in the backup")}) {
			t.Error("a file of one's own counts as somebody else's when it is read-only and open")
		}
	})
}

// A memory card keeps no permissions, and Windows says of everything on it what
// it says of a file that was opened to all on purpose: that there are none.
// There is nothing to put right about either.
func TestWhereThereAreNoPermissionsNoneAreSet(t *testing.T) {
	tmp := removable(t)
	file, dir := filepath.Join(tmp, "photo.jpg"), filepath.Join(tmp, "photos")
	write(t, file, "x")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for p, settle := range map[string]func(string) error{file: settle, dir: settleFolder} {
		if err := windows.SetNamedSecurityInfo(p, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION, nil, nil, nil, nil); err != nil {
			t.Fatal(err)
		}
		before := permissions(t, p)
		if err := settle(p); err != nil {
			t.Errorf("%s: %v", p, err)
		}
		if got := permissions(t, p); !slices.Equal(got, before) {
			t.Errorf("%s has the permissions %q now, and had %q", p, got, before)
		}
		if locked(p) {
			t.Errorf("%s counts as closed", p)
		}
	}
}

// A folder can have permissions for itself and pass none on. What takes its own
// from there then has none, which is not open to everyone but to nobody, and so
// neither a copy nor what was put back in such a folder could be opened.
func TestRestoringIntoAFolderThatPassesNothingOn(t *testing.T) {
	tmp := removable(t)
	repo := localRestic(t, tmp)
	me := myAccount(t)
	docs := filepath.Join(tmp, "Documents")
	letter, plans := filepath.Join(docs, "letter.txt"), filepath.Join(docs, "plans")
	plan := filepath.Join(plans, "2025", "plan.txt")
	write(t, letter, "dear all")
	write(t, plan, "the plan")
	items := []string{letter, plans}
	sum, err := repo.Backup(t.Context(), items, restic.BackupOptions{}, func(restic.Event) {})
	if err != nil {
		t.Fatal(err)
	}

	bare := func(t *testing.T, name string) string {
		t.Helper()
		dir := filepath.Join(tmp, name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		permit(t, dir, "D:(A;;FA;;;"+me+")", true)
		return dir
	}
	inPlace := func(t *testing.T) string {
		t.Helper()
		for _, p := range items {
			if err := os.RemoveAll(p); err != nil {
				t.Fatal(err)
			}
		}
		return bare(t, "Documents")
	}
	for how, restore := range map[string]func(t *testing.T) (at string, err error){
		"a copy in a folder": func(t *testing.T) (string, error) {
			at := bare(t, "copy")
			_, err := SaveTo(t.Context(), repo, sum.SnapshotID, items, at, FileOptions{}, nil)
			return at, err
		},
		"a whole backup into a folder": func(t *testing.T) (string, error) {
			at := bare(t, "whole")
			_, err := ToFolder(t.Context(), repo, sum.SnapshotID, at, Options{}, nil)
			return filepath.Join(at, filepath.FromSlash(restic.SnapshotPath(docs))), err
		},
		"back where it was": func(t *testing.T) (string, error) {
			at := inPlace(t)
			_, err := PutBack(t.Context(), repo, sum.SnapshotID, items, FileOptions{}, nil)
			return at, err
		},
		"a whole backup back where it was": func(t *testing.T) (string, error) {
			at := inPlace(t)
			_, err := ToOriginal(t.Context(), repo, sum.SnapshotID, items, Options{}, nil)
			return at, err
		},
	} {
		t.Run(how, func(t *testing.T) {
			at, err := restore(t)
			if err != nil {
				t.Fatal(err)
			}
			for _, p := range []string{letter, plan} {
				rel, err := filepath.Rel(docs, p)
				if err != nil {
					t.Fatal(err)
				}
				came := filepath.Join(at, rel)
				if got, err := os.ReadFile(came); err != nil || len(got) == 0 || !usable(came) {
					t.Errorf("%s cannot be used, with the permissions %q: %v", rel, permissions(t, came), err)
				}
			}
			if how != "a whole backup back where it was" {
				return // they have what they had where they were backed up from
			}
			for p, want := range map[string][]string{
				letter: {"A;;FA;;;" + me, "A;;FA;;;SY"},
				plans:  {"A;OICI;FA;;;" + me, "A;OICI;FA;;;SY"},
				plan:   {"A;ID;FA;;;" + me, "A;ID;FA;;;SY"},
			} {
				if got := permissions(t, p); !slices.Equal(got, want) {
					t.Errorf("%s has the permissions %q, want %q", p, got, want)
				}
			}
		})
	}
}

// On a server the accounts are its own. Closing a folder there to all but an
// account of this PC would close it to whoever restores as well.
func TestPermissionsOnAServerAreLeftAlone(t *testing.T) {
	letter, rest, _ := strings.Cut(removable(t), ":")
	tmp := `\\localhost\` + letter + `$` + rest
	file := filepath.Join(tmp, "letter.txt")
	if err := os.WriteFile(file, []byte("dear all"), 0o600); err != nil {
		t.Skip("this PC does not share its own drive: ", err)
	}
	permit(t, file, "D:(A;;FR;;;BG)", false)
	for name, change := range map[string]func(string) error{"private": Private, "settle": settle, "settleFolder": settleFolder} {
		for _, p := range []string{tmp, file} {
			before := permissions(t, p)
			if err := change(p); err != nil {
				t.Errorf("%s of %s: %v", name, p, err)
			}
			if got := permissions(t, p); !slices.Equal(got, before) {
				t.Errorf("after %s, %s has the permissions %q, and had %q", name, p, got, before)
			}
		}
	}
}

// A copy that Windows would not have in the folder is not one that the backup
// lacked, which is what it said.
func TestACopyThatCannotBePlacedSaysWhy(t *testing.T) {
	tmp := removable(t)
	repo := localRestic(t, tmp)
	letter := filepath.Join(tmp, "letter.txt")
	write(t, letter, "dear all")
	sum, err := repo.Backup(t.Context(), []string{letter}, restic.BackupOptions{}, func(restic.Event) {})
	if err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(tmp, "copy")
	save := func(item string) error {
		_, err := SaveTo(t.Context(), repo, sum.SnapshotID, []string{item}, dest, FileOptions{}, nil)
		return err
	}
	if err := save(filepath.Join(tmp, "other.txt")); err == nil || !strings.Contains(err.Error(), "other.txt was not in the backup") {
		t.Errorf("of what was never backed up it says: %v", err)
	}
	// Folders may be made in it, or there would be nothing to try, and no files.
	was := perFile
	t.Cleanup(func() { perFile = was })
	perFile = time.Second
	permit(t, dest, "D:(D;;0x2;;;WD)(A;OICI;FA;;;"+myAccount(t)+")", true)
	if err := save(letter); err == nil || !strings.Contains(err.Error(), "could not place letter.txt") {
		t.Errorf("of what may not be put there it says: %v", err)
	}
}
