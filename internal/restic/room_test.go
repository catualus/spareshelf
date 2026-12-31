package restic

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// noise is a file that takes up as much room as it has bytes.
func noise(t *testing.T, path string, size int) {
	t.Helper()
	data := make([]byte, size)
	rand.Read(data)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func bytesIn(t *testing.T, dir string) (n int64) {
	t.Helper()
	err := filepath.WalkDir(dir, func(_ string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return err
		}
		info, err := e.Info()
		if err == nil {
			n += info.Size()
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return n
}

const mib = 1 << 20

// lent is a repository in a folder, of which so many bytes may be used.
func lent(t *testing.T, limit int64) (r *Repo, counted *int) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "space")
	r = localRepo(t, dir, "x")
	if err := r.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
	counted = new(int)
	r.Room = func(context.Context) (int64, int64, error) {
		*counted++
		return limit, bytesIn(t, dir), nil
	}
	return r, counted
}

func TestABackupHasToFit(t *testing.T) {
	ctx := t.Context()
	r, _ := lent(t, 40*mib)
	src := filepath.Join(t.TempDir(), "kept")
	looked := 0
	backup := func() (*BackupSummary, error) {
		looked = 0
		return r.Backup(ctx, []string{src}, BackupOptions{}, func(ev Event) {
			switch ev.(type) {
			case Sizing:
				looked++
			case Status:
				if looked < 0 {
					t.Error("what it adds is looked at while it runs")
				}
			}
		})
	}

	// With plenty of room nobody waits for a closer look.
	noise(t, filepath.Join(src, "a"), 25*mib)
	if _, err := backup(); err != nil || looked != 0 {
		t.Fatalf("%v, after %d looks", err, looked)
	}

	// The folder comes to 30 MiB by now, and only 5 of them are new.
	noise(t, filepath.Join(src, "b"), 5*mib)
	if sum, err := backup(); err != nil || looked == 0 {
		t.Errorf("what fits: %+v, %v, after %d looks", sum, err, looked)
	}

	noise(t, filepath.Join(src, "c"), 20*mib)
	before := filesUnder(t, r.URL)
	_, err := backup()
	var no *NoRoomError
	if !errors.As(err, &no) || no.Limit != 40*mib || no.Others || looked == 0 ||
		no.Adds < 20*mib || no.Adds > 22*mib || no.Held < 30*mib || no.Held > 31*mib {
		t.Fatalf("what does not fit: %+v, %v, after %d looks", no, err, looked)
	}
	if after := filesUnder(t, r.URL); !slices.Equal(before, after) {
		t.Error("something of it was stored")
	}
	for _, say := range []string{"adds 21 MiB", "only 10 MiB is left", "of the 40 MiB", "Nothing was sent"} {
		if !strings.Contains(err.Error(), say) {
			t.Errorf("it does not say %q: %v", say, err)
		}
	}

	// Asked again as things are, it does not read everything once more.
	if _, err := backup(); !errors.As(err, &no) || looked != 0 || no.Adds < 20*mib || no.Adds > 22*mib {
		t.Errorf("asked again: %v, after %d looks", err, looked)
	}
	// Nor with something taken out that is not enough, which is told.
	noise(t, filepath.Join(src, "c"), 15*mib)
	if _, err := backup(); !errors.As(err, &no) || looked != 0 || no.Adds < 15*mib || no.Adds > 17*mib {
		t.Errorf("with a quarter less: %v, after %d looks", err, looked)
	}
	// And it goes once enough was taken out.
	noise(t, filepath.Join(src, "c"), 3*mib)
	if _, err := backup(); err != nil {
		t.Errorf("made to fit: %v", err)
	}
}

// What did not fit once and was stored after all is no reason to turn away what
// comes next.
func TestAnOldRefusalIsForgottenOnceTheBackupWasStored(t *testing.T) {
	r, _ := lent(t, 40*mib)
	extra, count := int64(0), r.Room // what other backups take up
	r.Room = func(ctx context.Context) (int64, int64, error) {
		limit, held, err := count(ctx)
		return limit, held + extra, err
	}
	src := filepath.Join(t.TempDir(), "kept")
	backup := func() error {
		_, err := r.Backup(t.Context(), []string{src}, BackupOptions{}, func(Event) {})
		return err
	}
	noise(t, filepath.Join(src, "a"), 20*mib)
	if err := backup(); err != nil {
		t.Fatal(err)
	}
	extra = 15 * mib
	noise(t, filepath.Join(src, "b"), 10*mib)
	var no *NoRoomError
	if err := backup(); !errors.As(err, &no) {
		t.Fatalf("20 + 15 + 10 of 40 MiB: %v", err)
	}
	extra = 6 * mib // somebody deleted old backups
	if err := backup(); err != nil {
		t.Fatalf("made to fit: %v", err)
	}
	noise(t, filepath.Join(src, "letter"), 10)
	if err := backup(); err != nil {
		t.Errorf("a letter, with 4 MiB left: %v", err)
	}
}

// The connection can drop again and again while another backup goes on for days.
func TestABackupThatIsCutOffDoesNotTakeItsPlaceTwice(t *testing.T) {
	r, _ := lent(t, 100*mib)
	dir := t.TempDir()
	src, list := filepath.Join(dir, "kept"), filepath.Join(dir, "list")
	noise(t, src, 20*mib)
	other, err := r.promise(t.Context(), r.room(), "another", 50*mib)
	if err != nil {
		t.Fatal(err)
	}
	defer other(nil)
	for try := range 4 {
		free, err := r.fit(t.Context(), "folder", []string{"backup", src}, []string{src}, "", func(Event) {})
		if err != nil {
			t.Fatalf("try %d of a backup that fits: %v", try+1, err)
		}
		free(nil)
	}
	for try := range 4 {
		// The list of the same files has another name each time.
		name := fmt.Sprint(list, try)
		if err := os.WriteFile(name, []byte(src+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		free, err := r.fit(t.Context(), "list", []string{"backup", "--files-from-verbatim", name}, nil, name, func(Event) {})
		if err != nil {
			t.Fatalf("try %d of a list that fits: %v", try+1, err)
		}
		free(nil)
	}
	// Both places are kept, for nobody knows how much of them is taken.
	if no := r.room().full("a third", 10*mib); no == nil || !no.Others || no.Held < 90*mib {
		t.Errorf("where 50 + 20 + 20 of 100 MiB are promised, 10 more: %+v", no)
	}
}

func TestNoRoomBesideAnotherIsNotLookedIntoAgain(t *testing.T) {
	r, _ := lent(t, 40*mib)
	other, err := r.promise(t.Context(), r.room(), "another", 30*mib)
	if err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(t.TempDir(), "kept")
	noise(t, filepath.Join(src, "a"), 20*mib)
	looked := false
	backup := func() (no *NoRoomError) {
		t.Helper()
		looked = false
		_, err := r.Backup(t.Context(), []string{src}, BackupOptions{}, func(ev Event) {
			if _, is := ev.(Sizing); is {
				looked = true
			}
		})
		if err != nil && !errors.As(err, &no) {
			t.Fatal(err)
		}
		return no
	}
	for try := range 2 {
		if no := backup(); no == nil || !no.Others || looked != (try == 0) {
			t.Errorf("try %d: %v, looked into: %v", try, no, looked)
		}
	}
	other(&BackupSummary{DataAddedPack: 5 * mib}) // which was most of it stored before
	if no := backup(); no != nil {
		t.Errorf("with the other one done: %v", no)
	}
}

// A backup that got somewhere has left something behind, and one that was turned
// away or found nobody there has not.
func TestABackupThatIsCutOff(t *testing.T) {
	r, _ := lent(t, 200*mib)
	src := filepath.Join(t.TempDir(), "kept")
	noise(t, src, 60*mib)
	ctx, stop := context.WithCancelCause(t.Context())
	defer stop(nil)
	why := errors.New("the lid was closed")
	_, err := r.Backup(ctx, []string{src}, BackupOptions{}, func(ev Event) {
		if s, is := ev.(Status); is && s.BytesDone > 0 {
			stop(why)
		}
	})
	var cut *UnfinishedError
	if !errors.As(err, &cut) || !errors.Is(err, why) || err.Error() != cut.Err.Error() {
		t.Errorf("cut off in the middle: %#v", err)
	}
	r.Room = func(context.Context) (int64, int64, error) { return mib, mib, nil }
	if _, err := r.Backup(t.Context(), []string{src}, BackupOptions{}, func(Event) {}); err == nil || errors.As(err, &cut) {
		t.Errorf("turned away: %#v", err)
	}
	r.Room, r.URL = nil, filepath.Join(t.TempDir(), "nothing here")
	if _, err := r.Backup(t.Context(), []string{src}, BackupOptions{}, func(Event) {}); err == nil || errors.As(err, &cut) {
		t.Errorf("nothing there to send it to: %#v", err)
	}
}

func TestWhatIsSaidWhenItDoesNotFit(t *testing.T) {
	const gib, stays = 1 << 30, " Nothing was sent, and what is stored already stays. "
	for want, no := range map[string]NoRoomError{
		"It adds 12 GiB, and only 10 GiB is left of the 100 GiB there is here." + stays +
			"Take at least 2.0 GiB out of the folder, delete backups you no longer need, or ask for more room.": {
			Limit: 100 * gib, Held: 90 * gib, Adds: 12 * gib},
		// With next to nothing there, all of it is left.
		"It adds 1.1 GiB, and there is only 1.0 GiB here." + stays +
			"Take at least 81 MiB out of the folder, delete backups you no longer need, or ask for more room.": {
			Limit: gib, Held: 5 * mib, Adds: 1100 * mib},
		// Nothing that is taken out of the folder makes room for the rest of it.
		"It adds 3.0 MiB, and nothing is left of the 1.0 GiB there is here." + stays +
			"Delete backups you no longer need, or ask for more room.": {
			Limit: gib, Held: gib + mib, Adds: 3 * mib},
		"It adds 300 MiB, and only 124 MiB is left of the 1.0 GiB there is here." + stays +
			"Another backup is still being stored. Try again once that is done.": {
			Limit: gib, Held: 900 * mib, Adds: 300 * mib, Others: true},
	} {
		if got := no.Error(); got != "This does not fit. "+want {
			t.Errorf("%+v:\n%s\nwant\n%s", no, got, want)
		}
		if got := no.Of("Films"); got != "Films does not fit. "+want {
			t.Errorf("by name: %s", got)
		}
	}
}

// Files that are stored to be deleted afterwards are named in a list.
func TestAListOfFilesHasToFit(t *testing.T) {
	r, _ := lent(t, 20*mib)
	dir := t.TempDir()
	list := filepath.Join(dir, "list.txt")
	small, large := filepath.Join(dir, "small"), filepath.Join(dir, "large")
	noise(t, small, 5*mib)
	noise(t, large, 25*mib)
	for name, fits := range map[string]bool{small: true, large: false} {
		if err := os.WriteFile(list, []byte(name+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := r.Backup(t.Context(), nil, BackupOptions{FilesFrom: list, Force: true}, func(Event) {})
		var no *NoRoomError
		if errors.As(err, &no) == fits || fits && err != nil {
			t.Errorf("%s: %v", filepath.Base(name), err)
		}
	}
}

// One that takes days leaves room for a small one beside it, however much of it
// has arrived.
func TestTwoBackupsShareTheRoom(t *testing.T) {
	ctx := t.Context()
	r := &Repo{URL: filepath.Join(t.TempDir(), "nowhere")}
	held, counted := int64(10), 0
	r.Room = func(context.Context) (int64, int64, error) { counted++; return 100, held, nil }
	m := r.room()
	promise := func(what string, need int64) (func(*BackupSummary), *NoRoomError) {
		t.Helper()
		free, err := r.promise(ctx, m, what, need)
		var no *NoRoomError
		if err != nil && !errors.As(err, &no) {
			t.Fatal(err)
		}
		return free, no
	}

	large, no := promise("films", 60)
	if no != nil {
		t.Fatal(no)
	}
	held = 65 // most of it is there
	small, no := promise("letters", 20)
	if no != nil {
		t.Fatalf("there is no room beside it: %v", no)
	}
	small(&BackupSummary{DataAddedPack: 5})
	if _, no := promise("photos", 30); no == nil || !no.Others || no.Held != 75 {
		t.Errorf("together they come to more than there is: %+v", no)
	}
	// Waiting for the other one would not help this one.
	if _, no := promise("games", 90); no == nil || no.Others || no.Held != 15 {
		t.Errorf("more than there is without the others: %+v", no)
	}
	last, no := promise("photos", 25)
	if no != nil {
		t.Errorf("exactly what is left: %v", no)
	}
	if counted != 1 {
		t.Errorf("the storage was counted %d times while something was on its way to it", counted)
	}

	large(nil) // cut off, nobody knows how far it got
	if _, no := promise("letters", 1); no == nil || !no.Others {
		t.Errorf("its place was given away: %+v", no)
	}
	// What it stored of the 60 is not sent again, and is still there.
	large, no = promise("films", 10)
	if no != nil {
		t.Fatalf("the next try of it: %v", no)
	}
	large(&BackupSummary{DataAddedPack: 8})
	if _, no := promise("letters", 1); no == nil {
		t.Error("what the first try stored was forgotten")
	}

	last(&BackupSummary{DataAddedPack: 25})
	held = 40
	if _, no := promise("films", 70); no == nil || no.Others || no.Held != 40 || counted != 2 {
		t.Errorf("counted again with nothing on its way: %+v, %d times", no, counted)
	}
}

// A large backup takes days, and as long as it runs the storage is not counted again. What its
// owner says in that time holds for whatever begins beside it all the same.
func TestWhatTheOwnerSaysBesideABackup(t *testing.T) {
	r := &Repo{URL: filepath.Join(t.TempDir(), "nowhere")}
	counted, asked := 0, 0
	r.Room = func(context.Context) (int64, int64, error) { counted++; return 100, 10, nil }
	var says Word
	var silent error
	r.Lent = func(context.Context) (Word, error) { asked++; return says, silent }
	m := r.room()
	begin := func(what string, need int64) (func(*BackupSummary), error) {
		return r.promise(t.Context(), m, what, need)
	}

	large, err := begin("films", 50)
	if err != nil || asked != 0 {
		t.Fatalf("the first one: %v, and it was asked %d times what the count has said", err, asked)
	}

	stopped := errors.New("they have stopped it")
	says = Word{Closed: stopped, Limit: 100}
	if _, err := begin("letters", 1); err != stopped {
		t.Errorf("once they have stopped it: %v", err)
	}

	var no *NoRoomError
	says = Word{Limit: 70}
	if _, err := begin("photos", 20); !errors.As(err, &no) || no.Limit != 70 || no.Held != 60 || !no.Others {
		t.Errorf("once they have made it smaller: %v, %+v", err, no)
	}
	says, silent = Word{}, errors.New("no answer")
	if _, err := begin("photos", 20); !errors.As(err, &no) || no.Limit != 70 {
		t.Errorf("without an answer it is as they said last: %v", err)
	}
	small, err := begin("letters", 5)
	if err != nil {
		t.Fatalf("one that fits, without an answer: %v", err)
	}

	says, silent = Word{Limit: 200}, nil
	photos, err := begin("photos", 100)
	if err != nil {
		t.Fatalf("once they have made it larger: %v", err)
	}
	if counted != 1 || asked != 5 {
		t.Errorf("it was counted %d times, and asked %d times", counted, asked)
	}

	for _, done := range []func(*BackupSummary){large, small, photos} {
		done(&BackupSummary{})
	}
	if _, err := begin("letters", 1); err != nil || counted != 2 || asked != 5 {
		t.Errorf("with nothing on its way there: %v, counted %d times, and asked %d times", err, counted, asked)
	}
}

func TestStorageThatDoesNotSayHowMuchIsLeft(t *testing.T) {
	r, _ := lent(t, 40*mib)
	r.Room = func(context.Context) (int64, int64, error) {
		return 0, 0, errors.New("ssh: connect to host 127.0.0.1 port 1: Connection refused")
	}
	src := filepath.Join(t.TempDir(), "a")
	noise(t, src, 10)
	_, err := r.Backup(t.Context(), []string{src}, BackupOptions{}, func(Event) {})
	if err == nil || !strings.Contains(Explain(err.Error()), "could not be reached") {
		t.Errorf("%v", err)
	}
}

// If this were ever less than restic stores, a backup would go over the limit
// without anyone having looked.
func TestTheMostABackupCanComeTo(t *testing.T) {
	r := localRepo(t, filepath.Join(t.TempDir(), "all"), "x")
	if err := r.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
	for name, fill := range map[string]func(dir string){
		"nothing":   func(string) {},
		"one large": func(dir string) { noise(t, filepath.Join(dir, "x"), 20*mib) },
		"many small, with long names": func(dir string) {
			for i := range 300 {
				noise(t, filepath.Join(dir, fmt.Sprintf("folder %d", i%50), fmt.Sprintf("%d %s", i, strings.Repeat("ü", 60))), i%90)
			}
		},
	} {
		dir := t.TempDir()
		fill(dir)
		before := bytesIn(t, r.URL)
		if _, err := r.Backup(t.Context(), []string{dir}, BackupOptions{}, func(Event) {}); err != nil {
			t.Fatal(err)
		}
		most, err := mostOf(t.Context(), []string{dir}, "")
		if took := bytesIn(t, r.URL) - before; err != nil || took > most {
			t.Errorf("%s: it took %d, and at most %d was expected, %v", name, took, most, err)
		}
	}
}
