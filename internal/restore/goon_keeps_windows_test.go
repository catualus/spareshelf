package restore

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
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

// closedToMe has nobody be able to look into dir until the test is over.
func closedToMe(t *testing.T, dir string) {
	t.Helper()
	permit(t, dir, "D:(D;;0x1;;;WD)(A;OICI;FA;;;WD)", true)
	t.Cleanup(func() { _ = setPermissions(dir, "D:(A;OICI;FA;;;WD)", true) })
	if _, err := os.ReadDir(dir); err == nil {
		t.Skip("whoever runs this may look into anything")
	}
}

// ended is the ID of a program that has ended.
func ended(t *testing.T) int {
	t.Helper()
	c := exec.Command("cmd", "/c", "exit")
	if err := c.Run(); err != nil {
		t.Fatal(err)
	}
	return c.Process.Pid
}

// absent is a drive that this PC does not have.
func absent(t *testing.T) string {
	t.Helper()
	have, err := windows.GetLogicalDrives()
	if err != nil {
		t.Fatal(err)
	}
	for n := 25; n > 3; n-- {
		if have&(1<<n) == 0 {
			return string(rune('A'+n)) + ":"
		}
	}
	t.Skip("there is a drive by every letter")
	return ""
}

// What can't be looked at for now, since the line to a server dropped or a drive was pulled out,
// counted as nothing. So it was deleted if that came back quickly, and forgotten if not.
func TestWhatCannotBeLookedAtIsNotNothing(t *testing.T) {
	dir := removable(t)
	at := func(name string) string { return filepath.Join(dir, stagingName+name) }
	for _, name := range []string{"some", "only folders", "only its own", "shut", "shut in it"} {
		if err := os.MkdirAll(filepath.Join(at(name), "C", "films"), 0o755); err != nil {
			t.Fatal(err)
		}
		write(t, filepath.Join(at(name), lockName), "")
	}
	write(t, filepath.Join(at("some"), "C", "films", "a.bin"), "it came")
	write(t, filepath.Join(at("only its own"), noteName), "{}")
	closedToMe(t, at("shut"))
	closedToMe(t, filepath.Join(at("shut in it"), "C", "films"))
	for name, want := range map[string]bool{"some": false, "only folders": true, "only its own": true,
		"shut": false, "shut in it": false, "deleted": true} {
		if got := empty(at(name)); got != want {
			t.Errorf("%s: that nothing is there: %v", name, got)
		}
	}
	if empty(absent(t) + `\` + stagingName + "1") {
		t.Error("nothing is there on a drive that is not plugged in")
	}
	if Came(at("only its own")) || !Came(at("some")) {
		t.Error("the lock counts as something that came")
	}
}

// The line to where a restore goes drops in the middle of it.
func TestWhatCameStaysWhereItCannotBeReached(t *testing.T) {
	const some = `{"message_type":"status","total_files":2,"total_bytes":24,"bytes_restored":12}`
	for what, restore := range map[string]func(ctx context.Context, repo *restic.Repo, dest string, emit func(restic.Event)) (*Result, error){
		"a copy": func(ctx context.Context, repo *restic.Repo, dest string, emit func(restic.Event)) (*Result, error) {
			res, err := SaveTo(ctx, repo, "abcdef12", []string{"/C/films"}, dest, FileOptions{}, emit)
			return &res.Result, err
		},
		"a whole backup": func(ctx context.Context, repo *restic.Repo, dest string, emit func(restic.Event)) (*Result, error) {
			return ToFolder(ctx, repo, "abcdef1234567890", dest, Options{}, emit)
		},
	} {
		t.Run(what, func(t *testing.T) {
			dest := removable(t)
			ctx, cancel := context.WithCancelCause(t.Context())
			defer cancel(nil)
			at := ""
			res, err := restore(ctx, says(t, "+C/films/a.bin", some, "wait"), dest, func(ev restic.Event) {
				if s, ok := ev.(restic.Status); ok && s.BytesDone > 0 && at == "" {
					all, _ := os.ReadDir(dest)
					at = filepath.Join(dest, all[0].Name())
					closedToMe(t, at)
					cancel(errors.New("cancelled"))
				}
			})
			if err == nil || at == "" || res.Left != at || !exists(at) {
				t.Errorf("%v; it says that it left %q, and that is %q", err, res.Left, at)
			}
		})
	}
}

// A note that can't be read says nothing about whether anybody is waiting for what came.
func TestANoteThatCannotBeReadIsNoReasonToDelete(t *testing.T) {
	dir := t.TempDir()
	pid := ended(t)
	in := func(n int) string {
		p := filepath.Join(dir, fmt.Sprintf("%s%s-%d-%d", stagingName, thisPC(), pid, n))
		write(t, filepath.Join(p, "C", "a.bin"), "it came")
		return p
	}
	spoilt, none, used := in(1), in(2), in(3)
	write(t, filepath.Join(spoilt, noteName), "\x00\x00\x00\x00") // as after a power cut
	l, _, err := lockFolder(used, true)
	if err != nil {
		t.Fatal(err)
	}
	defer inUse.release(l)
	SweepStaging(dir)
	if !exists(spoilt) || exists(none) || !exists(used) {
		t.Errorf("there is the one with a spoilt note: %v, the one without: %v, and the one in use: %v", exists(spoilt), exists(none), exists(used))
	}
	old := time.Now().Add(-Kept - time.Hour)
	if err := os.Chtimes(spoilt, old, old); err != nil {
		t.Fatal(err)
	}
	if SweepStaging(dir); exists(spoilt) {
		t.Error("nor does it go after a week")
	}
}

// Another PC can restore the same backup to the same folder on a server. It went on in a folder
// that this one was moving the last files out of, and that then deleted.
func TestAWholeBackupHasItsFolderToTheEnd(t *testing.T) {
	dest := t.TempDir()
	work := filepath.Join(dest, unfinishedName+"backup abcdef12")
	was := perFile
	perFile = time.Second
	defer func() { perFile = was }()
	const some = `{"message_type":"status","total_files":1,"total_bytes":8,"bytes_restored":8}`
	const sum = `{"message_type":"summary","total_files":1,"files_restored":1}`
	open := func() {}
	watched, over := make(chan string), make(chan struct{})
	go func() {
		said := ""
		// It lets go of the folder a moment before it says that it is over, which on a PC with much
		// to do is long enough to be seen. The file can't be moved for far longer than this.
		const moment = 300 * time.Millisecond
		var free time.Time
		for {
			select {
			case <-over:
				watched <- said
				return
			case <-time.After(20 * time.Millisecond):
				switch held, _ := lockedBy(work); {
				case held || !exists(filepath.Join(work, "C", "a.bin")):
					free = time.Time{}
				case free.IsZero():
					free = time.Now()
				case time.Since(free) > moment:
					said = "anybody could have gone on in there"
				}
			}
		}
	}()
	res, err := ToFolder(t.Context(), says(t, "+C/a.bin", some, sum), "abcdef1234567890", dest, Options{}, func(ev restic.Event) {
		if _, ok := ev.(restic.Status); ok {
			open = lock(t, filepath.Join(work, "C", "a.bin")) // so that it can't be moved
		}
	})
	close(over)
	if said := <-watched; said != "" {
		t.Error(said)
	}
	open()
	if err != nil || res.Target != work || res.Files != 1 || len(res.Warnings) == 0 || !fileExists(filepath.Join(work, "C", "a.bin")) {
		t.Errorf("%v; %+v", err, res)
	}
	if exists(filepath.Join(work, lockName)) {
		t.Error("the lock is among what was restored")
	}
}

// Somebody else on this PC has restored the same to the same folder. What they left is closed to
// everybody else, and each restore of it ended there.
func TestAWholeBackupBesideThatOfAnotherAccount(t *testing.T) {
	dest := removable(t)
	work := filepath.Join(dest, unfinishedName+"backup abcdef12")
	write(t, filepath.Join(work, "C", "theirs.bin"), "it came")
	closedToMe(t, work)
	res, err := ToFolder(t.Context(), says(t, "+C/a.bin", `{"message_type":"summary","total_files":1,"files_restored":1}`),
		"abcdef1234567890", dest, Options{}, nil)
	if err != nil || res.Target != dest || !fileExists(filepath.Join(dest, "C", "a.bin")) || !exists(work) {
		t.Errorf("%v; %+v", err, res)
	}

	// One's own is by the next name, and that is gone on in if it is cut off.
	if err := os.RemoveAll(filepath.Join(dest, "C")); err != nil {
		t.Fatal(err)
	}
	for _, again := range []bool{false, true} {
		ctx, cancel := context.WithCancel(t.Context())
		at := ""
		res, err := ToFolder(ctx, says(t, "+C/a.bin", `{"message_type":"status","total_files":2,"total_bytes":24,"bytes_restored":12}`, "wait"),
			"abcdef1234567890", dest, Options{Fetching: func(dir string) {
				if at = dir; exists(filepath.Join(dir, "C", "a.bin")) != again {
					t.Errorf("that something came of it before: %v", !again)
				}
			}}, func(ev restic.Event) {
				if s, ok := ev.(restic.Status); ok && s.BytesDone > 0 {
					cancel()
				}
			})
		cancel()
		if err == nil || at != work+" (2)" || res.Left != at {
			t.Errorf("%v; it was fetched to %q, and what is left is in %q", err, at, res.Left)
		}
	}
}

// After a power cut a server has the lock of the PC open for a while still. The restore began
// from nothing then, and did not say so.
func TestAServerThatHasNotNoticedYet(t *testing.T) {
	dir := overShare(t, t.TempDir())
	patience, pause := serverPatience, serverPause
	t.Cleanup(func() { serverPatience, serverPause = patience, pause })
	serverPatience, serverPause = 300*time.Millisecond, 20*time.Millisecond
	const snap = "abcdef1234567890"
	items := []string{"/C/films"}
	at := filepath.Join(dir, fmt.Sprintf("%s%s-%d-1", stagingName, thisPC(), ended(t)))
	work := filepath.Join(dir, unfinishedName+"backup "+snap[:8])
	for _, p := range []string{at, work} {
		write(t, filepath.Join(p, "C", "films", "a.bin"), "it came")
	}
	if err := (note{Items: items, Snapshot: snap}).write(at); err != nil {
		t.Fatal(err)
	}
	hold := func(p string) func() {
		l, _, err := lockFolder(p, true)
		if err != nil {
			t.Fatal(err)
		}
		return func() { inUse.release(l) }
	}
	copied, whole := hold(at), hold(work)
	none := says(t, "exit 1") // which is not to be asked
	res, err := SaveTo(t.Context(), none, snap, items, dir, FileOptions{}, nil)
	if res == nil || !res.Unreached || len(res.Lost) != 1 {
		t.Errorf("whoever restores several hears of %+v", res)
	}
	_, err2 := ToFolder(t.Context(), none, snap, dir, Options{}, nil)
	was := freeAt
	t.Cleanup(func() { freeAt = was })
	freeAt = func(string) int64 { return 10 } // which would do for the rest
	err3 := part{top: dir, first: filepath.Join(dir, "films"), take: items, size: 15}.room(t.Context(), snap, items, nil, &FilesResult{})
	freeAt = was
	for _, err := range []error{err, err2, err3} {
		if said, ok := errors.AsType[Refused](err); !ok || !strings.Contains(string(said), "as far as that server can tell") {
			t.Errorf("it ended with %v", err)
		}
	}
	if left := leftovers(t, dir); len(left) != 1 {
		t.Errorf("there is %q", left)
	}
	stopped, stop := context.WithCancel(t.Context())
	stop()
	if _, err := SaveTo(stopped, none, snap, items, dir, FileOptions{}, nil); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled, it ended with %v", err)
	}

	serverPatience = time.Minute
	time.AfterFunc(200*time.Millisecond, func() { copied(); whole() })
	f, err := fetchInto(t.Context(), dir, snap, items)
	if err != nil || !f.again || f.dir != at {
		t.Errorf("once it has noticed, it goes on in %+v, %v", f, err)
	} else {
		inUse.end(at)
	}
	if got, again, err := unfinished(t.Context(), dir, snap, Options{}); err != nil || !again || got != work {
		t.Errorf("and the whole backup in %q, %v, %v", got, again, err)
	} else {
		inUse.end(work)
	}
}

// inTheCloud makes a file or a folder be what OneDrive makes of one: it leads nowhere else.
func inTheCloud(t *testing.T, p string) {
	t.Helper()
	name, err := windows.UTF16PtrFromString(p)
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(name, windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(h)
	// The tag of nobody in particular, which goes with an ID.
	buf := binary.LittleEndian.AppendUint32(nil, 0x42)
	buf = binary.LittleEndian.AppendUint32(buf, 4) // bytes of data after the ID
	buf = append(buf, "a made-up ID...."...)
	buf = append(buf, 1, 2, 3, 4)
	var n uint32
	if err := windows.DeviceIoControl(h, windows.FSCTL_SET_REPARSE_POINT, &buf[0], uint32(len(buf)), nil, 0, &n, nil); err != nil {
		t.Fatal(err)
	}
}

// Go says of what is in OneDrive that it is neither a file nor a folder, as of a link. It was
// deleted for that when a restore into OneDrive went on.
func TestWhatIsInOneDriveIsNoLink(t *testing.T) {
	dir := removable(t)
	film, folder := filepath.Join(dir, "film (from backup).bin"), filepath.Join(dir, "folder")
	write(t, film, "it came")
	real := filepath.Join(removable(t), "real")
	for _, p := range []string{folder, real} {
		if err := os.Mkdir(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	info, err := os.Stat(film)
	if err != nil {
		t.Fatal(err)
	}
	inTheCloud(t, film)
	inTheCloud(t, folder)
	junction(t, filepath.Join(dir, "elsewhere"), real)
	if now, err := os.Lstat(film); err != nil || now.Mode().IsRegular() {
		t.Fatalf("it is an ordinary file still: %v, %v", now.Mode(), err)
	}
	unlinked(dir) // which it can't be sure of here, with no OneDrive to say what is in that folder
	if !exists(film) || !exists(folder) || exists(filepath.Join(dir, "elsewhere")) || !exists(real) {
		t.Errorf("there is the film: %v, the folder: %v, the link: %v, and what that leads to: %v",
			exists(film), exists(folder), exists(filepath.Join(dir, "elsewhere")), exists(real))
	}
	if !isBeside(filepath.Join(dir, "film.bin"), "from backup", info.Size(), info.ModTime()) {
		t.Error("it is put beside itself once more")
	}
}

// A folder that was closed to others was made anew when it was put back, with what the folder
// around it passes on, and so was open to all of them. That was so for all that is brought back.
func TestAClosedFolderComesBackClosed(t *testing.T) {
	ownDrive(t)
	tmp := removable(t)
	repo := localRestic(t, tmp)
	shared := filepath.Join(tmp, "Shared")
	private, open, full := filepath.Join(shared, "Private"), filepath.Join(shared, "Open"), filepath.Join(shared, "Full")
	letter, deep := filepath.Join(private, "letter.txt"), filepath.Join(private, "old", "letter.txt")
	for _, p := range []string{letter, deep, filepath.Join(open, "list.txt"), filepath.Join(full, "in", "list.txt")} {
		write(t, p, "dear all")
	}
	all := []string{private, filepath.Dir(deep), letter, deep, open, filepath.Join(open, "list.txt"),
		full, filepath.Join(full, "in"), filepath.Join(full, "in", "list.txt")}
	permit(t, shared, "D:(A;OICI;FA;;;WD)", true)
	permit(t, full, "D:(D;;0x6;;;WD)", false) // nobody is to put anything into it
	permit(t, private, theirs(myAccount(t)), true)
	permit(t, open, "D:(A;OICI;FR;;;BG)", false) // which it has besides what it gets from above
	was := map[string][]string{}
	for _, p := range all {
		was[p] = permissions(t, p)
	}
	sum, err := repo.Backup(t.Context(), []string{shared}, restic.BackupOptions{}, func(restic.Event) {})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		what  string
		gone  []string
		items []string
		back  []string
	}{
		{"the folders", []string{private, open, full}, []string{shared}, all},
		{"a file of one", []string{private}, []string{letter}, []string{private, letter}},
		{"a folder further down", []string{private}, []string{filepath.Dir(deep)}, []string{private, filepath.Dir(deep), deep}},
	} {
		for _, p := range c.gone {
			if err := os.RemoveAll(p); err != nil {
				t.Fatal(err)
			}
		}
		res, err := PutBack(t.Context(), repo, sum.SnapshotID, c.items, FileOptions{Conflict: Skip}, nil)
		if err != nil || len(res.Warnings) > 0 {
			t.Fatalf("%s: %v, %q", c.what, err, res.Warnings)
		}
		for _, p := range c.back {
			if got := permissions(t, p); !slices.Equal(got, was[p]) {
				t.Errorf("%s: %s has the permissions %q, and had %q", c.what, p, got, was[p])
			}
		}
	}
}

// A file out of a folder that everybody uses was as open to them in one's own.
func TestACopyOutOfAnOpenFolderIsClosedInOnesOwn(t *testing.T) {
	tmp := removable(t)
	repo := localRestic(t, tmp)
	public, closed, dest := filepath.Join(tmp, "Public"), filepath.Join(tmp, "Closed"), filepath.Join(tmp, "Mine")
	for _, p := range []string{filepath.Join(public, "tax.txt"), filepath.Join(public, "Papers", "a.txt"), filepath.Join(closed, "letter.txt")} {
		write(t, p, "dear all")
	}
	if err := os.Mkdir(dest, 0o755); err != nil {
		t.Fatal(err)
	}
	permit(t, public, "D:(A;OICI;FA;;;WD)", true)
	guests := filepath.Join(public, "for guests.txt")
	write(t, guests, "come in")
	permit(t, guests, "D:(A;;FR;;;AN)", false) // which it has besides what everybody has from above
	permit(t, closed, theirs(myAccount(t)), true)
	permit(t, dest, "D:(A;OICI;FA;;;"+myAccount(t)+")(A;OICI;FR;;;BG)", true)
	sum, err := repo.Backup(t.Context(), []string{public, closed}, restic.BackupOptions{}, func(restic.Event) {})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := SaveTo(t.Context(), repo, sum.SnapshotID,
		[]string{filepath.Join(public, "tax.txt"), guests, filepath.Join(public, "Papers"), filepath.Join(closed, "letter.txt")}, dest, FileOptions{}, nil); err != nil {
		t.Fatal(err)
	}
	likeItsFolder(t, filepath.Join(dest, "tax.txt"))
	if got := permissions(t, filepath.Join(dest, "for guests.txt")); !slices.Contains(got, "A;;FR;;;AN") ||
		slices.ContainsFunc(got, func(a string) bool { return strings.HasSuffix(a, ";WD") }) {
		t.Errorf("the one with permissions of its own has %q", got)
	}
	for _, p := range []string{filepath.Join(dest, "Papers"), filepath.Join(dest, "Papers", "a.txt")} {
		if got := permissions(t, p); slices.ContainsFunc(got, func(a string) bool { return strings.HasSuffix(a, ";WD") }) {
			t.Errorf("%s has the permissions %q", p, got)
		}
	}
	if got := permissions(t, filepath.Join(dest, "letter.txt")); len(got) != 3 { // no more open than it was
		t.Errorf("the closed letter has the permissions %q", got)
	}
}

// A folder in what a restore has left can be closed to whoever runs this, and have a link in it.
// The programs that open it go through that, and gave what it leads to other permissions.
func TestALinkInAClosedFolderIsNotFollowed(t *testing.T) {
	tmp := removable(t)
	real := filepath.Join(tmp, "real")
	letter := filepath.Join(real, "letter.txt")
	write(t, letter, "dear all")
	permit(t, tmp, "D:(A;OICI;FA;;;WD)", true)
	permit(t, letter, theirs(myAccount(t)), true)
	permit(t, real, "D:(A;OICI;FA;;;"+myAccount(t)+")(A;OICI;FR;;;BG)", false)
	was, wasIn := permissions(t, real), permissions(t, letter)
	for what, do := range map[string]func(dir string) bool{
		"it is deleted":    func(dir string) bool { return RemoveStaging(dir) == nil && !exists(dir) },
		"it is reset":      func(dir string) bool { resetACLs(dir); return unlinked(dir) },
		"it is gone on in": secured,
	} {
		left := filepath.Join(tmp, "left")
		shut := filepath.Join(left, "C", "shut")
		write(t, filepath.Join(shut, "deeper", "a.bin"), "it came")
		junction(t, filepath.Join(shut, "deeper", "elsewhere"), real)
		permit(t, filepath.Join(shut, "deeper"), "D:(D;;0x1;;;WD)(A;OICI;FA;;;"+myAccount(t)+")", true)
		permit(t, shut, "D:(A;OICI;FA;;;"+anotherAccount+")", true)
		if unlinked(left) {
			t.Fatal("it can be looked into")
		}
		if !do(left) {
			t.Errorf("%s: it was not", what)
		}
		if exists(filepath.Join(shut, "deeper", "elsewhere")) {
			t.Errorf("%s: the link is there still", what)
		}
		if got, in := permissions(t, real), permissions(t, letter); !slices.Equal(got, was) || !slices.Equal(in, wasIn) {
			t.Errorf("%s: what it leads to has the permissions %q and %q", what, got, in)
		}
		if err := os.RemoveAll(left); err != nil {
			t.Fatal(err)
		}
	}

	// Nor when a link is put back where it was.
	closed := filepath.Join(tmp, "closed")
	if err := os.Mkdir(closed, 0o755); err != nil {
		t.Fatal(err)
	}
	permit(t, closed, "D:(A;OICI;FA;;;"+myAccount(t)+")(A;OICI;FR;;;AN)", true)
	link := filepath.Join(closed, "link")
	junction(t, link, real)
	res := &FilesResult{}
	if res.settled(link, FileOptions{settle: true}); !slices.Equal(permissions(t, real), was) || len(res.Warnings) > 0 {
		t.Errorf("what it leads to has the permissions %q now; %q", permissions(t, real), res.Warnings)
	}
}

// A folder on another drive can be mounted in the one that is restored. Windows copies a file
// there, and gives the copy what the folder has.
func TestAFileIsClosedOnAnotherDriveAsWell(t *testing.T) {
	was := carry
	t.Cleanup(func() { carry = was })
	carry = func(from, to string) error { // as it does then
		data, err := os.ReadFile(from)
		if err == nil {
			err = os.WriteFile(to, data, 0o600)
		}
		if err == nil {
			err = os.Remove(from)
		}
		return err
	}
	tmp := removable(t)
	from, to := filepath.Join(tmp, "from"), filepath.Join(tmp, "to")
	for _, name := range []string{"closed.txt", "guests.txt", "plain.txt"} {
		write(t, filepath.Join(from, name), "dear all")
	}
	if err := os.Mkdir(to, 0o755); err != nil {
		t.Fatal(err)
	}
	permit(t, to, "D:(A;OICI;FA;;;WD)", true)
	permit(t, from, "D:(A;OICI;FA;;;"+myAccount(t)+")", true)
	permit(t, filepath.Join(from, "closed.txt"), theirs(myAccount(t)), true)
	permit(t, filepath.Join(from, "guests.txt"), "D:(A;;FR;;;AN)", false)
	closed := permissions(t, filepath.Join(from, "closed.txt"))
	for _, name := range []string{"closed.txt", "guests.txt", "plain.txt"} {
		at := filepath.Join(to, name)
		no := errors.New("somebody has it open")
		if err := moveAcross(filepath.Join(from, name), at, func(string) error { return no }); err != no || !exists(filepath.Join(from, name)) {
			t.Fatalf("where it can't have its name it ends with %v, and it is back: %v", err, exists(filepath.Join(from, name)))
		}
		if err := moveAcross(filepath.Join(from, name), at, func(part string) error { return os.Rename(part, at) }); err != nil {
			t.Fatal(err)
		}
	}
	if got := permissions(t, filepath.Join(to, "closed.txt")); !slices.Equal(got, closed) {
		t.Errorf("the closed one has the permissions %q", got)
	}
	if got := permissions(t, filepath.Join(to, "guests.txt")); !slices.Contains(got, "A;;FR;;;AN") {
		t.Errorf("the one for guests has the permissions %q", got)
	}
	likeItsFolder(t, filepath.Join(to, "plain.txt"))
}

// A read-only file that a program has open can't be replaced. Spareshelf had tried, and took its
// own trying for somebody's work when the restore went on.
func TestTryingToReplaceIsNoChange(t *testing.T) {
	was := perFile
	perFile = 100 * time.Millisecond
	t.Cleanup(func() { perFile = was })
	tmp := t.TempDir()
	staging, live := filepath.Join(tmp, "staging"), filepath.Join(tmp, "live", "letter.txt")
	then := time.Now().Add(-24 * time.Hour)
	staged(t, staging, live, "backed up", then)
	write(t, live, "on the PC")
	if err := os.Chtimes(live, then.Add(time.Hour), then.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(live, 0o444); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	asked := time.Now()
	time.Sleep(50 * time.Millisecond)
	unlock := lock(t, live)
	try := func() *FilesResult {
		res := &FilesResult{}
		merge(staging, restic.SnapshotPath(live), FileOptions{Conflict: Replace, Asked: asked, Suffix: "from backup", wait: newPatience(t.Context())}, res)
		return res
	}
	res := try()
	info, err := os.Stat(live)
	unlock()
	if len(res.Lost) != 1 || err != nil || info.Mode().Perm()&0o200 != 0 {
		t.Fatalf("while it is open: %+v, %v", res, err)
	}
	if res := try(); res.Replaced != 1 || read(t, live) != "backed up" {
		t.Errorf("and then: %+v", res)
	}
}

// To Go it is one and the same whether there is no such file or no answer from a server.
func TestNoAnswerIsNotNoFile(t *testing.T) {
	if _, err := os.Lstat(filepath.Join(t.TempDir(), "none")); !missing(err) {
		t.Errorf("%v is not that there is none", err)
	}
	if err := error(&fs.PathError{Op: "lstat", Err: windows.ERROR_BAD_NETPATH}); !errors.Is(err, fs.ErrNotExist) || missing(err) {
		t.Errorf("%v is that there is none", err)
	}
}

// A drive that something goes to is not there. That part was never begun, which whoever keeps
// note of what is still to come has to hear of.
func TestADriveThatIsNotThereIsNotDone(t *testing.T) {
	was := topOf
	t.Cleanup(func() { topOf = was })
	gone := absent(t) + `\`
	topOf = func(string) string { return gone }
	item := "/" + gone[:1] + "/film.bin"
	res, err := PutBack(t.Context(), says(t, "list", entry("file", item, 300, time.Now())), "abcdef12", []string{item}, FileOptions{}, nil)
	if _, ok := errors.AsType[Refused](err); !ok || !res.Unreached {
		t.Errorf("it ended with %v, %+v", err, res)
	}
	one := &FilesResult{}
	if one.Add(res); !one.Unreached {
		t.Error("nobody hears of it")
	}
	if _, err := os.Lstat(gone); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("there is such a drive: %v", err)
	}
}
