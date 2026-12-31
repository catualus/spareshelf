package restore

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/catualus/spareshelf/internal/restic"
)

// What restic says of a file and of the list of a folder that are damaged in storage, and of a
// file that Windows does not let it write.
const (
	damaged = "decrypting blob <data/a2a4863a> from pack d2b0c2b3853fa12e failed: ciphertext verification failed"
	noList  = "decrypting blob <tree/667fcbe2> from pack 15d9104b5cf547c6 failed: ciphertext verification failed"
	denied  = `open C:\r\C\films\b.bin: Access is denied.`
)

func TestJudgeExcusesOnlyWhatItCanName(t *testing.T) {
	exit := errors.New("restic: exit status 1")
	target := t.TempDir()
	write(t, filepath.Join(target, "C", "films", "a.bin"), "half of it")
	write(t, filepath.Join(target, "C", "films", "odd \uFFFD.bin"), "a name that has it")
	of := func(item, msg string) restic.ErrorEvent {
		return restic.ErrorEvent{Item: filepath.FromSlash(item), Message: msg, During: "restore"}
	}
	cases := []struct {
		name    string
		summary bool
		real    []restic.ErrorEvent
		meta    int
		err     error
		lost    []Lost
		fails   string // what is said when nothing is to be made of it
		none    bool   // and whether that is because of what is lost
	}{
		{name: "clean", summary: true},
		{name: "only metadata", summary: true, meta: 1, err: exit},
		// The case that used to pass: the C:\Users timestamp warning beside a
		// file that was never written.
		{name: "metadata and a file", summary: true, meta: 1, err: exit, real: []restic.ErrorEvent{of("/C/films/a.bin", damaged)},
			lost: []Lost{{Path: "/C/films/a.bin", Unsound: true, Why: damaged}}},
		{name: "one that Windows would not have", summary: true, err: exit, real: []restic.ErrorEvent{of("/C/films/b.bin", denied)},
			lost: []Lost{{Path: "/C/films/b.bin", Why: denied}}},
		{name: "the list of a folder", summary: true, err: exit, real: []restic.ErrorEvent{of("/C/films/old", noList), of("/C/films", denied)},
			lost: []Lost{{Path: "/C/films/old", Folder: true, Unsound: true, Why: noList}, {Path: "/C/films", Folder: true, Why: denied}}},
		{name: "the list of all there is", summary: true, err: exit, real: []restic.ErrorEvent{of("/", noList)},
			lost: []Lost{{Path: "/", Folder: true, Unsound: true, Why: noList}}},
		{name: "a strange name that is there", summary: true, err: exit, real: []restic.ErrorEvent{of("/C/films/odd \uFFFD.bin", damaged)},
			lost: []Lost{{Path: "/C/films/odd \uFFFD.bin", Unsound: true, Why: damaged}}},

		{name: "a name that nobody can tell", summary: true, err: exit, real: []restic.ErrorEvent{of("/C/films/a.bin", damaged), of("/C/films/\uFFFD.bin", damaged)},
			fails: "a.bin is damaged", none: true},
		{name: "a dropped connection", summary: true, err: exit, real: []restic.ErrorEvent{of("/C/films/a.bin", damaged),
			of("/C/films/b.bin", "ReadFull(<data/d2b0c2b385>): ssh command exited: exit status 255")}, fails: "ssh command exited"},
		{name: "a dropped connection, and restic knows what for", summary: true, err: exit, real: []restic.ErrorEvent{
			of("/C/films/b.bin", "ReadFull(<data/d2b0c2b385>): read tcp 127.0.0.1:50000->127.0.0.1:22: wsarecv: "+
				"An existing connection was forcibly closed by the remote host.")}, fails: "forcibly closed"},
		{name: "a failure of nothing in particular", summary: true, err: exit, real: []restic.ErrorEvent{of("", "it broke")}, fails: "it broke"},
		{name: "no summary", meta: 1, err: exit, fails: "exit status 1"},
		{name: "no summary, and a file", err: exit, real: []restic.ErrorEvent{of("/C/films/b.bin", denied)}, fails: "exit status 1"},
		{name: "unexplained exit", summary: true, err: exit, fails: "exit status 1"},
		{name: "what restic reads first", err: errors.New("restic: LoadRaw(<index/762fb0185f>): invalid data returned: exit status 1"),
			fails: "all of it is damaged", none: true},
		{name: "what restic reads first, and nobody answers", err: errors.New("restic: LoadRaw(<index/762fb0185f>): ssh command exited: exit status 255: exit status 1"),
			fails: "ssh command exited"},
	}
	for _, c := range cases {
		lost, err := judge(target, c.summary, c.real, c.meta, c.err)
		if !slices.Equal(lost, c.lost) {
			t.Errorf("%s: lost is %+v\n and not %+v", c.name, lost, c.lost)
		}
		if (err == nil) != (c.fails == "") || err != nil && !strings.Contains(err.Error(), c.fails) {
			t.Errorf("%s: failed with %v, and not %q", c.name, err, c.fails)
		}
		if _, none := errors.AsType[*LostError](err); none != c.none {
			t.Errorf("%s: that something is lost is why: %v", c.name, none)
		}
	}
}

// restic may not set the date of the copy of C:\Users that it makes, and says so before
// anything else. That is never why a restore failed.
func TestADateIsNotWhyARestoreFailed(t *testing.T) {
	repo := says(t,
		`!{"message_type":"error","error":{"message":"failed to restore timestamp of \"C:\\r\\C\\Users\": Access is denied."},"during":"restore","item":"\\C\\Users"}`,
		`!{"message_type":"exit_error","code":1,"message":"Fatal: the disk was on fire"}`,
		"exit 1")
	_, err := SaveTo(t.Context(), repo, "abcdef12", []string{"/C/Users/ann"}, t.TempDir(), FileOptions{}, nil)
	if err == nil || !strings.Contains(err.Error(), "the disk was on fire") || strings.Contains(err.Error(), "Access is denied") {
		t.Errorf("it failed with %v", err)
	}
}

// What restic has restored is compared with the backup, and written once more where it is not the
// same. What had come back once is no worse for the storage going then, or for being in use.
func TestWhatReadingBackFinds(t *testing.T) {
	const (
		lacking = "Load(<data/d2b0c2b385>, 100, 0) failed: The system cannot find the path specified."
		all     = `{"message_type":"summary","total_files":2,"files_restored":2,"total_bytes":100,"bytes_restored":100}`
		// How far along it is. The storage goes as soon as that is heard.
		goes    = `{"message_type":"status","percent_done":0,"total_files":2,"total_bytes":100}`
		onFire  = `!{"message_type":"exit_error","code":1,"message":"Fatal: the disk was on fire"}`
		fails   = "what is written to the disk here does not read back the same, so that disk may be failing"
		removed = "something on this PC removed it again, such as a virus scanner"
	)
	date := wrong("", `failed to restore timestamp of "C:\r\C\films": Access is denied.`)
	first := []string{date, "+C/films/a.bin", "+C/films/b.bin", all, "exit 1"}
	aLost := []string{wrong("a.bin", damaged), "+C/films/b.bin", all, "exit 1"}
	a := Lost{Path: "/C/films/a.bin", Unsound: true, Why: damaged}
	b := func(why string) []Lost { return []Lost{{Path: "/C/films/b.bin", Why: why}} }
	for _, c := range []struct {
		name  string
		first []string
		then  []string
		lost  []Lost
		doubt string
		heard int
	}{
		{name: "all is well", first: first, heard: 1},
		{name: "one was lost before, and still is", first: aLost,
			then: []string{"compare", differs("restored", "a.bin"), all, "again", wrong("a.bin", damaged), all, "exit 1"},
			lost: []Lost{a}, heard: 1},
		{name: "one was lost before, and comes after all", first: aLost,
			then:  []string{"compare", differs("restored", "a.bin"), all, "again", all},
			heard: 2},
		{name: "one was lost before, and comes, but not as it should be", first: aLost,
			then: []string{"compare", differs("restored", "a.bin"), all, "again", all, "compare", differs("updated", "a.bin"), all},
			lost: []Lost{a}, heard: 2},
		// The second time only the other one is compared, which says nothing of the first.
		{name: "one was lost before, and another is not as it should be", first: aLost,
			then: []string{"compare", differs("restored", "a.bin"), differs("updated", "b.bin"), all, "again", wrong("a.bin", damaged), all, "exit 1"},
			lost: []Lost{a}, heard: 2},
		{name: "one is not as it should be", first: first,
			then:  []string{"compare", differs("updated", "b.bin"), all, "again", all},
			heard: 2},
		{name: "one is never as it should be", first: first,
			then: []string{"compare", differs("updated", "b.bin"), all, "again", all, "compare", differs("updated", "b.bin"), all, "again", all,
				"compare", differs("updated", "b.bin"), all},
			lost: b(fails), heard: 3},
		{name: "one is taken away each time", first: append([]string{"+C/films/a.bin"}, date, all, "exit 1"),
			then: []string{"compare", differs("restored", "b.bin"), all, "again", all, "compare", differs("restored", "b.bin"), all, "again", all,
				"compare", differs("restored", "b.bin"), all},
			lost: b(removed), heard: 3},
		{name: "one is not as it should be, and damaged by now", first: first,
			then: []string{"compare", differs("updated", "a.bin"), all, "again", wrong("a.bin", damaged), all, "exit 1"},
			lost: []Lost{a}, heard: 1},
		{name: "one is not as it should be, and the storage goes", first: first,
			then: []string{"compare", differs("updated", "b.bin"), all, "again", goes, wrong("b.bin", lacking), all, "exit 1"},
			lost: b(fails + "; it could not be fetched once more"), heard: 1},
		{name: "one is not as it should be, and restic breaks", first: first,
			then: []string{"compare", differs("updated", "b.bin"), all, "again", onFire, "exit 1"},
			lost: b(fails + "; it could not be fetched once more"), heard: 1},
		{name: "one was lost before, and the storage goes", first: aLost,
			then: []string{"compare", differs("restored", "a.bin"), all, "again", goes, wrong("a.bin", lacking), all, "exit 1"},
			lost: []Lost{a}, heard: 1},
		{name: "two have the same name but for their capitals", first: first,
			then: []string{"compare", differs("updated", "A.bin"), differs("unchanged", "a.bin"), all},
			lost: []Lost{{Path: "/C/films/A.bin", twin: true,
				Why: "the backup has another file there whose name differs from this one only in its capitals, and Windows keeps one of them"}}, heard: 1},
		{name: "what is in a folder is not to be told", first: first,
			then: []string{"compare", wrong("old", noList), all, "exit 1"}, doubt: "part of what came back could not be compared with the backup: ", heard: 1},
		{name: "nothing is to be told", first: first,
			then: []string{"compare", onFire, "exit 1"}, doubt: "what came back could not be compared with the backup: the disk was on fire", heard: 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			repo, heard := says(t, append(slices.Clone(c.first), c.then...)...), 0
			hear := eachTime(func() { heard++ })
			came, err := run(t.Context(), repo, "abcdef12", t.TempDir(), Options{Verify: true}, func(ev restic.Event) {
				if _, ok := ev.(restic.Status); ok {
					_ = os.RemoveAll(repo.URL)
				}
				hear(ev)
			})
			if err != nil || heard != c.heard {
				t.Fatalf("it was read back %d times, and ended with %v", heard, err)
			}
			if !slices.Equal(came.lost, c.lost) || !strings.HasPrefix(came.doubt, c.doubt) || (came.doubt == "") != (c.doubt == "") {
				t.Errorf("lost is %+v\nand in doubt %q", came.lost, came.doubt)
			}
		})
	}
}

// wrong is a line that has restic say what went wrong with something in C:\films.
func wrong(name, why string) string {
	line, _ := json.Marshal(map[string]any{"message_type": "error", "during": "restore",
		"error": map[string]string{"message": why}, "item": `\C\films\` + name})
	return "!" + string(line)
}

// differs is a line that has restic say of a file in C:\films what it would do.
func differs(action, name string) string {
	line, _ := json.Marshal(map[string]any{"message_type": "verbose_status", "action": action, "item": `\C\films\` + name, "size": 50})
	return string(line)
}

// Somebody may have been at work on what an earlier restore has put into the folder.
func TestRestoringBesideAnEarlierOne(t *testing.T) {
	repo := says(t, "+C/films/a.bin", "+C/films/c.bin", wrong("a.bin", damaged), wrong("b.bin", denied),
		`{"message_type":"summary","total_files":3,"files_restored":3,"total_bytes":300,"bytes_restored":300}`, "exit 1")
	dest := t.TempDir()
	for _, name := range []string{"a.bin", "b.bin", "c.bin"} {
		write(t, filepath.Join(dest, "C", "films", name), "from before")
	}
	for i, c := range []struct {
		opt Options
		at  string
	}{
		{Options{}, filepath.Join(dest, "backup abcdef12")}, // without a word on what it is of
		{Options{Paths: []string{`C:\films`}, Name: "from backup 2026-09-20 18.30"}, filepath.Join(dest, "from backup 2026-09-20 18.30")},
		{Options{Paths: []string{`C:\films`}, Name: "from backup 2026-09-20 18.30"}, filepath.Join(dest, "from backup 2026-09-20 18.30 (2)")},
		{Options{Paths: []string{`C:\other`, `C:\films\old`}}, filepath.Join(dest, "backup abcdef12 (2)")}, // there is a c.bin in the way
		{Options{Paths: []string{`D:\films`}}, filepath.Join(dest, "backup abcdef12 (3)")},
	} {
		_ = os.Remove(os.Getenv(saysWhatIsIn) + ".first") // so that it says the same once more
		res, err := ToFolder(t.Context(), repo, "abcdef12", dest, c.opt, nil)
		if err != nil || len(res.Lost) != 2 || len(res.Unsound) != 1 || len(res.Warnings) > 0 {
			t.Fatalf("%d: it ended with %v, and lost is %+v, damaged %+v, and it says %q", i, err, res.Lost, res.Unsound, res.Warnings)
		}
		if res.Target != c.at || res.Files != 1 || res.Bytes != int64(len("restored")) {
			t.Errorf("%d: %d files and %d bytes came back into %s", i, res.Files, res.Bytes, res.Target)
		}
		if got := filepath.Join(c.at, "C", "films"); read(t, filepath.Join(got, "c.bin")) != "restored" || fileExists(filepath.Join(got, "a.bin")) {
			t.Errorf("%d: of the two one came back whole, and that is not all there is", i)
		}
	}
	for _, name := range []string{"a.bin", "b.bin", "c.bin"} {
		if got := read(t, filepath.Join(dest, "C", "films", name)); got != "from before" {
			t.Errorf("%s was left alone, and has %q in it", name, got)
		}
	}
	noneUnfinished(t, dest)
}

// What came stays together, and goes in among nothing that is there.
func TestARestoreStaysTogether(t *testing.T) {
	for name, there := range map[string]string{
		"a folder of it has something else in it": filepath.Join("C", "films", "mine.bin"),
		"something is in the way of one half":     "D",
	} {
		t.Run(name, func(t *testing.T) {
			dest := t.TempDir()
			write(t, filepath.Join(dest, there), "from before")
			repo := says(t, "+C/films/a.bin", "+D/music/b.bin",
				`{"message_type":"summary","total_files":2,"files_restored":2,"total_bytes":16,"bytes_restored":16}`, "exit 0")
			res, err := ToFolder(t.Context(), repo, "abcdef12", dest, Options{Paths: []string{`C:\films`, `D:\music`}}, nil)
			own := filepath.Join(dest, "backup abcdef12")
			if err != nil || res.Target != own || res.Files != 2 ||
				!fileExists(filepath.Join(own, "C", "films", "a.bin")) || !fileExists(filepath.Join(own, "D", "music", "b.bin")) {
				t.Errorf("%+v, %v", res, err)
			}
			if fileExists(filepath.Join(dest, "C", "films", "a.bin")) || read(t, filepath.Join(dest, there)) != "from before" {
				t.Error("some of it went in among what was there")
			}
			noneUnfinished(t, dest)
		})
	}
}

// Two backups of different folders go beside each other into the same one.
func TestRestoringTwoIntoOneFolder(t *testing.T) {
	dest := t.TempDir()
	for _, name := range []string{"films", "letters"} {
		repo := says(t, "+C/Users/ann/"+name+"/a.bin", `{"message_type":"summary","total_files":1,"files_restored":1,"total_bytes":8,"bytes_restored":8}`, "exit 0")
		res, err := ToFolder(t.Context(), repo, "abcdef12", dest, Options{Paths: []string{`c:\Users\ann\` + name}}, nil)
		if err != nil || res.Target != dest || res.Files != 1 {
			t.Fatalf("%s: %+v, %v", name, res, err)
		}
		if got := read(t, filepath.Join(dest, "C", "Users", "ann", name, "a.bin")); got != "restored" {
			t.Errorf("%s has %q in it", name, got)
		}
	}
	noneUnfinished(t, dest)
}

// A restore that ends before its time may have taken hours to get so far.
func TestGoingOnWithARestoreThatWasCutOff(t *testing.T) {
	const all = `{"message_type":"summary","total_files":3,"files_restored":3,"total_bytes":24,"bytes_restored":24}`
	dest := t.TempDir()
	work := filepath.Join(dest, "Unfinished restore of backup abcdef12")
	at := func(name string) string { return filepath.Join(work, "C", "films", name) }

	stop := errors.New("cancelled")
	ctx, cancel := context.WithCancelCause(t.Context())
	repo := says(t, "+C/films/a.bin", "+C/films/b.bin", `{"message_type":"status","total_files":3,"total_bytes":24,"bytes_restored":12}`,
		wrong("b.bin", damaged), "wait")
	res, err := ToFolder(ctx, repo, "abcdef1234", dest, Options{}, func(ev restic.Event) {
		if _, ok := ev.(restic.ErrorEvent); ok {
			cancel(stop)
		}
	})
	if !errors.Is(err, stop) || res.Left != work {
		t.Fatalf("it ended with %v, and what came is in %q", err, res.Left)
	}
	if !fileExists(at("a.bin")) || !fileExists(at("b.bin")) {
		t.Error("a.bin came, and b.bin in part")
	}

	// It was compared, and one was being written once more.
	ctx, cancel = context.WithCancelCause(t.Context())
	var again []bool
	hear := func(ev restic.Event) {
		if e, ok := ev.(restic.Fetching); ok {
			again = append(again, e.Again)
			if len(again) == 2 {
				cancel(stop)
			}
		}
	}
	repo = says(t, "+C/films/b.bin", "+C/films/c.bin", all, "exit 0", "compare", differs("updated", "c.bin"), all, "again", "wait")
	res, err = ToFolder(ctx, repo, "abcdef1234", dest, Options{Verify: true}, hear)
	if !errors.Is(err, stop) || res.Left != work || !slices.Equal(again, []bool{true, true}) {
		t.Fatalf("it ended with %v, what came is in %q, and there was something already: %v", err, res.Left, again)
	}

	// What was chosen of a backup is not all of it.
	repo = says(t, "+C/films/d.bin", all, "exit 0")
	res, err = ToFolder(t.Context(), repo, "abcdef1234", dest, Options{Include: []string{"/C/films/d.bin"}}, nil)
	if err != nil || res.Files != 1 || res.Target != dest || !fileExists(at("a.bin")) {
		t.Errorf("d.bin alone: %+v, %v", res, err)
	}
	if err := os.RemoveAll(filepath.Join(dest, "C")); err != nil {
		t.Fatal(err)
	}

	repo = says(t, "+C/films/c.bin", all, "exit 0")
	res, err = ToFolder(t.Context(), repo, "abcdef1234", dest, Options{Verify: true}, nil)
	if err != nil || res.Files != 3 || res.Target != dest || res.Left != "" {
		t.Errorf("the rest: %+v, %v", res, err)
	}
	noneUnfinished(t, dest)

	// The latest backup can be another one by now.
	dest = t.TempDir()
	write(t, filepath.Join(dest, "Unfinished restore of backup latest", "C", "films", "a.bin"), "of the one before")
	repo = says(t, "+C/films/b.bin", all, "exit 0")
	res, err = ToFolder(t.Context(), repo, "latest", dest, Options{}, nil)
	if err != nil || res.Target != dest || !fileExists(filepath.Join(dest, "C", "films", "b.bin")) || fileExists(filepath.Join(dest, "C", "films", "a.bin")) {
		t.Errorf("the latest: %+v, %v", res, err)
	}
}

// If nothing came, there is nothing to go on with.
func TestARestoreOfWhichNothingCame(t *testing.T) {
	repo := says(t, `!{"message_type":"exit_error","code":1,"message":"Fatal: unable to open repository: ssh command exited: exit status 255"}`, "exit 1")
	dest := t.TempDir()
	res, err := ToFolder(t.Context(), repo, "abcdef12", dest, Options{}, nil)
	if err == nil || res.Left != "" {
		t.Errorf("%+v, %v", res, err)
	}
	noneUnfinished(t, dest)

	// restic makes a file before it has anything to put into it.
	ctx, cancel := context.WithCancel(t.Context())
	repo = says(t, `{"message_type":"status","total_files":1,"total_bytes":24}`, "+C/films/a.bin", wrong("a.bin", damaged), "wait")
	res, err = ToFolder(ctx, repo, "abcdef12", dest, Options{}, func(ev restic.Event) {
		if _, ok := ev.(restic.ErrorEvent); ok {
			cancel()
		}
	})
	if err == nil || res.Left != "" {
		t.Errorf("with only its name there: %+v, %v", res, err)
	}
	noneUnfinished(t, dest)
}

// noneUnfinished makes sure that no restore into dir has left the folder there that it was in
// until it was done.
func noneUnfinished(t *testing.T, dir string) {
	t.Helper()
	all, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range all {
		if strings.HasPrefix(e.Name(), "Unfinished") {
			t.Errorf("%s is still there", e.Name())
		}
	}
}

// What did not come back whole must not end up among anyone's files, and what did has to.
func TestWhatIsLeftOutOfWhatCameBack(t *testing.T) {
	staging := t.TempDir()
	in := func(name string) string { return filepath.Join(staging, "C", "films", filepath.FromSlash(name)) }
	for name, content := range map[string]string{"a.bin": "all of it", "b.bin": "half of it", "c.bin": "half of it", "shut/d.bin": "all of it"} {
		write(t, in(name), content)
	}
	refused := Lost{Path: "/C/films/b.bin", Why: denied}
	unsound := Lost{Path: "/C/films/c.bin", Unsound: true, Why: damaged}
	folder := Lost{Path: "/C/films/shut", Folder: true, Why: denied}
	// What is there by its name is the other one, and whole.
	twin := Lost{Path: "/C/films/A.bin", twin: true, Why: "the other"}
	res := &Result{}
	whole, err := res.leaveOut(staging, []string{"/C/films"}, &came{lost: []Lost{refused, unsound, folder, twin}}, nil,
		func(l Lost) bool { return l == unsound })
	if err != nil || !slices.Equal(whole, []string{"/C/films"}) {
		t.Errorf("to put in place there is %q, and it ended with %v", whole, err)
	}
	if !slices.Equal(res.Lost, []Lost{refused, twin}) || !slices.Equal(res.Unsound, []Lost{unsound}) {
		t.Errorf("lost is %+v, and damaged %+v", res.Lost, res.Unsound)
	}
	for name, there := range map[string]bool{"a.bin": true, "b.bin": false, "c.bin": false, "shut/d.bin": true} {
		if fileExists(in(name)) != there {
			t.Errorf("%s is there: %v", name, !there)
		}
	}

	// Chosen by its own name, it is not to be put in place either.
	res = &Result{}
	whole, err = res.leaveOut(staging, []string{"/C/films/A.bin", "/C/films/a.bin"}, &came{lost: []Lost{twin}}, nil, func(Lost) bool { return false })
	if err != nil || !slices.Equal(whole, []string{"/C/films/a.bin"}) || !slices.Equal(res.Lost, []Lost{twin}) {
		t.Errorf("of the two, there is %q to put in place, and lost is %+v (%v)", whole, res.Lost, err)
	}
}

// A drive that is pulled out takes with it what was being restored to it. That says nothing of
// the files that restic could not write there from then on.
func TestAPlaceThatGoesAway(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "drive")
	repo := says(t, "+C/films/a.bin", wrong("b.bin", denied), `{"message_type":"summary","total_files":2,"files_restored":2}`, "exit 1")
	res, err := ToFolder(t.Context(), repo, "abcdef12", dest, Options{}, func(ev restic.Event) {
		if _, ok := ev.(restic.ErrorEvent); ok {
			_ = os.RemoveAll(dest)
		}
	})
	if err == nil || err.Error() != outOfReach(dest).Error() || len(res.Lost) > 0 || res.Left != "" {
		t.Errorf("%+v, %v", res, err)
	}
}

// What cannot be read once the storage is gone is no damage, whoever ends the restore then.
func TestCancellingOnceTheStorageIsGone(t *testing.T) {
	stop := errors.New("cancelled")
	for _, gone := range []bool{true, false} {
		ctx, cancel := context.WithCancelCause(t.Context())
		repo := says(t, "+C/films/a.bin", wrong("b.bin", damaged), "wait")
		res, err := ToFolder(ctx, repo, "abcdef12", t.TempDir(), Options{}, func(ev restic.Event) {
			if _, ok := ev.(restic.ErrorEvent); ok {
				if gone {
					_ = os.RemoveAll(repo.URL)
				}
				cancel(stop)
			}
		})
		if !errors.Is(err, stop) || (len(res.Unsound) == 0) != gone {
			t.Errorf("with the storage gone %v: %+v, %v", gone, res.Unsound, err)
		}
	}
}

func TestWhatIsLostHasANameAndAReason(t *testing.T) {
	why := `open \\?\C:\.filesync-restore-ab\C\Users\ann\a.txt: The process cannot access the file because it is being used by another process.`
	for _, c := range []struct {
		lost []Lost
		says string
	}{
		{[]Lost{{Path: "/C/Users/ann/a.txt", Why: why}},
			"a.txt could not be written here: The process cannot access the file because it is being used by another process"},
		{[]Lost{{Path: "/C/Users/ann/b.txt", Unsound: true, Why: "file is too short"}, {Path: "/C/x"}, {Path: "/C/y"}},
			"what is stored of b.txt is damaged: file is too short (and 2 more like it)"},
		{[]Lost{{Path: "/C/Users/ann", Folder: true, Unsound: true, Why: "gone"}}, "what is stored of the folder ann is damaged: gone"},
		{[]Lost{{Path: "/", Folder: true, Unsound: true, Why: "gone"}}, "what is stored of all of it is damaged: gone"},
		{[]Lost{{Path: "/C/a.txt", Why: "nothing to split"}}, "a.txt could not be written here: nothing to split"},
	} {
		if got := Without(c.lost); got != c.says {
			t.Errorf("it says %q\n  and not %q", got, c.says)
		}
	}
}

func TestMergeInKeepsWhatTheSnapshotDoesNotHold(t *testing.T) {
	tmp := t.TempDir()
	staged, p := filepath.Join(tmp, "staged"), filepath.Join(tmp, "dest")
	write(t, filepath.Join(staged, "doc.txt"), "from backup")
	write(t, filepath.Join(staged, "sub", "deep.txt"), "deep from backup")
	write(t, filepath.Join(staged, "newdir", "x.txt"), "restored dir")
	write(t, filepath.Join(staged, "was-a-file", "y.txt"), "dir in backup")

	write(t, filepath.Join(p, "doc.txt"), "edited since")
	write(t, filepath.Join(p, "sub", "deep.txt"), "edited deep")
	write(t, filepath.Join(p, "sub", "made-later.txt"), "not in any backup")
	write(t, filepath.Join(p, "node_modules", "pkg.js"), "excluded")
	write(t, filepath.Join(p, "was-a-file"), "a file on disk")

	// An earlier restore that could not be undone left the user's only copy
	// of something in its aside folder; this one must not touch it.
	write(t, filepath.Join(p+".spareshelf-old-abc123", "only-copy.txt"), "keep me")
	write(t, filepath.Join(p+".spareshelf-old-abc123-20261201-101010", "only-copy.txt"), "keep me too")

	m, err := mergeIn(staged, p, "abc123", false)
	if err != nil {
		t.Fatalf("mergeIn: %v", err)
	}
	if warn := m.finish(); warn != "" {
		t.Fatalf("finish: %s", warn)
	}
	for path, want := range map[string]string{
		"doc.txt":             "from backup",
		"sub/deep.txt":        "deep from backup",
		"newdir/x.txt":        "restored dir",
		"was-a-file/y.txt":    "dir in backup",
		"sub/made-later.txt":  "not in any backup",
		"node_modules/pkg.js": "excluded",
	} {
		if got := read(t, filepath.Join(p, filepath.FromSlash(path))); got != want {
			t.Errorf("%s = %q, want %q", path, got, want)
		}
	}
	asides, _ := filepath.Glob(p + ".spareshelf-old-*")
	if len(asides) != 2 {
		t.Errorf("asides after a successful merge: %v, want only the two earlier ones", asides)
	}
	for _, f := range []string{p + ".spareshelf-old-abc123", p + ".spareshelf-old-abc123-20261201-101010"} {
		if !fileExists(filepath.Join(f, "only-copy.txt")) {
			t.Errorf("an earlier restore's aside %s was cleared", f)
		}
	}
}

// A restore of several paths keeps what each replaced until all are in, so a
// later path failing can still put an earlier one back.
func TestMergeInCanBeUndoneAfterItSucceeded(t *testing.T) {
	tmp := t.TempDir()
	staged, p := filepath.Join(tmp, "staged"), filepath.Join(tmp, "dest")
	write(t, filepath.Join(staged, "a.txt"), "backup a")
	write(t, filepath.Join(staged, "n", "new.txt"), "backup new")
	write(t, filepath.Join(p, "a.txt"), "disk a")
	write(t, filepath.Join(p, "keep.txt"), "disk keep")

	m, err := mergeIn(staged, p, "s", false)
	if err != nil {
		t.Fatal(err)
	}
	if note := m.undo(); note != "" {
		t.Fatalf("undo: %s", note)
	}
	if read(t, filepath.Join(p, "a.txt")) != "disk a" || read(t, filepath.Join(p, "keep.txt")) != "disk keep" {
		t.Error("undo did not put the original files back")
	}
	if fileExists(filepath.Join(p, "n", "new.txt")) {
		t.Error("undo left a restored folder in place")
	}
	if asides, _ := filepath.Glob(p + ".spareshelf-old-*"); len(asides) != 0 {
		t.Errorf("undo left %v behind", asides)
	}
}

func TestMergeInIntoNothingIsARename(t *testing.T) {
	tmp := t.TempDir()
	staged, p := filepath.Join(tmp, "staged"), filepath.Join(tmp, "dest")
	write(t, filepath.Join(staged, "a.txt"), "a")
	if _, err := mergeIn(staged, p, "s", false); err != nil {
		t.Fatal(err)
	}
	if read(t, filepath.Join(p, "a.txt")) != "a" {
		t.Fatal("not restored")
	}
	if _, err := os.Lstat(staged); !errors.Is(err, os.ErrNotExist) {
		t.Error("staged tree should have been moved, not copied")
	}
}

// ToOriginal against real restic: an edited file comes back, and what was made
// since and what the backup excluded both survive.
func TestToOriginalAgainstResticKeepsExtras(t *testing.T) {
	bin := filepath.Join(os.Getenv("LOCALAPPDATA"), "Microsoft", "WinGet", "Links", "restic.exe")
	if _, err := os.Stat(bin); err != nil {
		t.Skip("restic not installed")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	tmp := t.TempDir()
	repo := &restic.Repo{
		Binary: bin, URL: filepath.Join(tmp, "repo"), Backend: "local", Connections: 2,
		CacheDir: filepath.Join(tmp, "cache"), Password: restic.StaticPassword("test"),
	}
	if err := repo.Init(ctx); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(tmp, "src")
	write(t, filepath.Join(src, "keep.txt"), "original")
	write(t, filepath.Join(src, "sub", "deep.txt"), "deep")
	write(t, filepath.Join(src, "skip", "noise.bin"), "excluded")
	sum, err := repo.Backup(ctx, []string{src}, restic.BackupOptions{
		Excludes: []string{filepath.Join(src, "skip")},
	}, func(restic.Event) {})
	if err != nil {
		t.Fatal(err)
	}

	write(t, filepath.Join(src, "keep.txt"), "edited")
	_ = os.Remove(filepath.Join(src, "sub", "deep.txt"))
	write(t, filepath.Join(src, "new.txt"), "made after the backup")

	res, err := ToOriginal(ctx, repo, sum.SnapshotID, []string{src}, Options{}, nil)
	if err != nil {
		t.Fatalf("ToOriginal: %v (%+v)", err, res)
	}
	if res.Files != 2 {
		t.Errorf("it says %d files; the backup holds 2", res.Files)
	}
	if got := read(t, filepath.Join(src, "keep.txt")); got != "original" {
		t.Errorf("keep.txt = %q, want the backed-up version", got)
	}
	if got := read(t, filepath.Join(src, "sub", "deep.txt")); got != "deep" {
		t.Errorf("deleted file not restored: %q", got)
	}
	if got := read(t, filepath.Join(src, "new.txt")); got != "made after the backup" {
		t.Error("a file made after the backup was destroyed by the restore")
	}
	if got := read(t, filepath.Join(src, "skip", "noise.bin")); got != "excluded" {
		t.Error("an excluded file was destroyed by the restore")
	}
}

// Restoring an archive keeps what changed on disk after the backup: that
// version has no other copy, and what a restore replaces is deleted.
func TestMergeInKeepNewer(t *testing.T) {
	tmp := t.TempDir()
	staged, p := filepath.Join(tmp, "staged"), filepath.Join(tmp, "dest")
	write(t, filepath.Join(staged, "edited.txt"), "from backup")
	write(t, filepath.Join(staged, "stale.txt"), "from backup")
	write(t, filepath.Join(staged, "gone.txt"), "from backup")
	write(t, filepath.Join(p, "edited.txt"), "edited after the backup")
	write(t, filepath.Join(p, "stale.txt"), "older than the backup")

	backup := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	for _, f := range []string{"edited.txt", "stale.txt", "gone.txt"} {
		if err := os.Chtimes(filepath.Join(staged, f), backup, backup); err != nil {
			t.Fatal(err)
		}
	}
	later, earlier := backup.Add(time.Hour), backup.Add(-time.Hour)
	if err := os.Chtimes(filepath.Join(p, "edited.txt"), later, later); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(filepath.Join(p, "stale.txt"), earlier, earlier); err != nil {
		t.Fatal(err)
	}

	m, err := mergeIn(staged, p, "s", true)
	if err != nil {
		t.Fatalf("mergeIn: %v", err)
	}
	if m.kept != 1 {
		t.Errorf("kept = %d, want 1", m.kept)
	}
	if warn := m.finish(); warn != "" {
		t.Fatalf("finish: %s", warn)
	}
	for path, want := range map[string]string{
		"edited.txt": "edited after the backup",
		"stale.txt":  "from backup",
		"gone.txt":   "from backup",
	} {
		if got := read(t, filepath.Join(p, path)); got != want {
			t.Errorf("%s = %q, want %q", path, got, want)
		}
	}
}
