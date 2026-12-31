package home

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

const settings = `{"version": 3, "repos": [], "sources": []}`

// pc is one with nothing of either program on it.
func pc(t *testing.T) (local, roaming string) {
	t.Helper()
	local, roaming = t.TempDir(), t.TempDir()
	t.Setenv("LOCALAPPDATA", local)
	t.Setenv("APPDATA", roaming)
	was := patience
	patience = 0
	t.Cleanup(func() { patience = was })
	return local, roaming
}

func put(t *testing.T, content string, elem ...string) {
	t.Helper()
	p := filepath.Join(elem...)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func has(t *testing.T, want string, elem ...string) {
	t.Helper()
	got, err := os.ReadFile(filepath.Join(elem...))
	if err != nil || string(got) != want {
		t.Errorf("%s holds %q (%v), want %q", filepath.Join(elem...), got, err, want)
	}
}

func gone(t *testing.T, elem ...string) {
	t.Helper()
	if _, err := os.Lstat(filepath.Join(elem...)); !os.IsNotExist(err) {
		t.Errorf("%s is still there (%v)", filepath.Join(elem...), err)
	}
}

// where checks what the program uses.
func where(t *testing.T, ask func(...string) (string, error), want ...string) {
	t.Helper()
	if got, err := ask("x", "y"); err != nil || got != filepath.Join(append(want, "x", "y")...) {
		t.Errorf("it uses %s (%v), want that in %s", got, err, filepath.Join(want...))
	}
}

func TestEverythingIsTakenOver(t *testing.T) {
	local, roaming := pc(t)
	put(t, settings, roaming, "FileSync", "config.json")
	put(t, "runs", roaming, "FileSync", "history.jsonl")
	put(t, "window", roaming, "FileSync.exe", "EBWebView", "Local State")
	put(t, "password", local, "FileSync", "secrets", "repo.dpapi")
	put(t, "new", local, "FileSync", "logs", "filesync.log")
	put(t, "old", local, "FileSync", "logs", "filesync.log.1")
	where(t, Local, local, "FileSync")
	where(t, Roaming, roaming, "FileSync")

	did, err := TakeOver()
	if err != nil || len(did) != 2 {
		t.Fatalf("it did %q, %v", did, err)
	}
	has(t, settings, roaming, "Spareshelf", "config.json")
	has(t, "runs", roaming, "Spareshelf", "history.jsonl")
	has(t, "window", roaming, "Spareshelf.exe", "EBWebView", "Local State")
	has(t, "password", local, "Spareshelf", "secrets", "repo.dpapi")
	has(t, "new", local, "Spareshelf", "logs", "spareshelf.log")
	has(t, "old", local, "Spareshelf", "logs", "spareshelf.log.1")
	gone(t, local, "FileSync")
	gone(t, roaming, "FileSync")
	gone(t, roaming, "FileSync.exe")
	where(t, Local, local, "Spareshelf")
	where(t, Roaming, roaming, "Spareshelf")

	if did, err := TakeOver(); err != nil || len(did) != 0 {
		t.Errorf("a second time it did %q, %v", did, err)
	}
}

func TestAPCThatNeverHadFileSync(t *testing.T) {
	local, roaming := pc(t)
	if did, err := TakeOver(); err != nil || len(did) != 0 {
		t.Errorf("it did %q, %v", did, err)
	}
	gone(t, local, "Spareshelf") // made by whoever has something to put there
	where(t, Local, local, "Spareshelf")
	where(t, Roaming, roaming, "Spareshelf")
}

// Another program may be called FileSync as well, and must find its own where it was.
func TestTheFoldersOfAnotherFileSyncStay(t *testing.T) {
	local, roaming := pc(t)
	put(t, `{"jobs": []}`, roaming, "FileSync", "config.json")
	put(t, "theirs", roaming, "FileSync.exe", "state")
	put(t, "theirs", local, "FileSync", "logs", "today.log")
	if did, err := TakeOver(); err != nil || len(did) != 0 {
		t.Errorf("it did %q, %v", did, err)
	}
	where(t, Local, local, "Spareshelf")
	where(t, Roaming, roaming, "Spareshelf")
	has(t, `{"jobs": []}`, roaming, "FileSync", "config.json")
	has(t, "theirs", roaming, "FileSync.exe", "state")
	has(t, "theirs", local, "FileSync", "logs", "today.log")
}

// Settings that nobody can read are still this program's, or it would begin with none.
func TestDamagedSettingsAreTakenOver(t *testing.T) {
	_, roaming := pc(t)
	put(t, "\x00\x00", roaming, "FileSync", "config.json")
	put(t, "runs", roaming, "FileSync", "history.jsonl")
	if did, err := TakeOver(); err != nil || len(did) != 1 {
		t.Errorf("it did %q, %v", did, err)
	}
	has(t, "\x00\x00", roaming, "Spareshelf", "config.json")
}

// A FileSync that runs has its log open. Its settings must stay then too: with those gone it would
// take the PC for one that was never set up.
func TestAFileSyncThatRunsKeepsBoth(t *testing.T) {
	local, roaming := pc(t)
	put(t, settings, roaming, "FileSync", "config.json")
	put(t, "line", local, "FileSync", "logs", "filesync.log")
	log, err := os.OpenFile(filepath.Join(local, "FileSync", "logs", "filesync.log"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()

	if did, err := TakeOver(); err == nil || len(did) != 0 {
		t.Errorf("it did %q, %v", did, err)
	}
	has(t, settings, roaming, "FileSync", "config.json")
	where(t, Local, local, "FileSync")
	where(t, Roaming, roaming, "FileSync")

	log.Close()
	if did, err := TakeOver(); err != nil || len(did) != 2 {
		t.Errorf("once it had ended it did %q, %v", did, err)
	}
	has(t, settings, roaming, "Spareshelf", "config.json")
}

// A program that ends lets go of its files a moment later.
func TestAFolderThatIsInUseForAMoment(t *testing.T) {
	local, _ := pc(t)
	patience = 20 * time.Second
	put(t, "line", local, "FileSync", "logs", "filesync.log")
	log, err := os.Open(filepath.Join(local, "FileSync", "logs", "filesync.log"))
	if err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(300*time.Millisecond, func() { log.Close() })
	if did, err := TakeOver(); err != nil || len(did) != 1 {
		t.Errorf("it did %q, %v", did, err)
	}
	has(t, "line", local, "Spareshelf", "logs", "spareshelf.log")
}

// Only one of the two could be moved: each is used where it is, and the next start does the rest.
func TestHalfOfItIsTakenOver(t *testing.T) {
	local, roaming := pc(t)
	put(t, settings, roaming, "FileSync", "config.json")
	put(t, "password", local, "FileSync", "secrets", "repo.dpapi")
	put(t, "line", local, "FileSync", "logs", "filesync.log")
	open, err := os.Open(filepath.Join(roaming, "FileSync", "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	defer open.Close()
	if did, err := TakeOver(); err == nil || len(did) != 1 {
		t.Errorf("it did %q, %v", did, err)
	}
	where(t, Local, local, "Spareshelf")
	where(t, Roaming, roaming, "FileSync")
	has(t, "line", local, "Spareshelf", "logs", "spareshelf.log")
	if got := Renamed(); len(got) != 1 || got[0] != [2]string{filepath.Join(local, "FileSync"), filepath.Join(local, "Spareshelf")} {
		t.Errorf("renamed is %q", got)
	}
	open.Close()
	if did, err := TakeOver(); err != nil || len(did) != 1 {
		t.Errorf("the next time it did %q, %v", did, err)
	}
	where(t, Roaming, roaming, "Spareshelf")
	has(t, settings, roaming, "Spareshelf", "config.json")
}

// A setup has the new program ask the old one to quit, and that writes into the log before anything
// is taken over. With a log of its own there, the one from before could not have its name.
func TestTheLogGoesOn(t *testing.T) {
	local, _ := pc(t)
	put(t, "before\n", local, "FileSync", "logs", "filesync.log")
	at, err := Log()
	if err != nil || at != filepath.Join(local, "FileSync", "logs", "filesync.log") {
		t.Fatalf("the log is %s (%v)", at, err)
	}
	put(t, "before\nquit\n", at)
	if _, err := TakeOver(); err != nil {
		t.Fatal(err)
	}
	if at, err = Log(); err != nil || at != filepath.Join(local, "Spareshelf", "logs", "spareshelf.log") {
		t.Errorf("after that it is %s (%v)", at, err)
	}
	has(t, "before\nquit\n", at)
}

// Nothing of what is there by the new name is ever replaced or deleted.
func TestWhatIsThereByTheNewNameStays(t *testing.T) {
	local, roaming := pc(t)
	put(t, settings, roaming, "FileSync", "config.json")
	put(t, "of now", roaming, "Spareshelf", "config.json")
	put(t, "password", local, "FileSync", "secrets", "repo.dpapi")
	if err := os.Mkdir(filepath.Join(local, "Spareshelf"), 0o700); err != nil { // an empty one is in nobody's way
		t.Fatal(err)
	}
	if did, err := TakeOver(); err != nil || len(did) != 1 {
		t.Errorf("it did %q, %v", did, err)
	}
	has(t, settings, roaming, "FileSync", "config.json")
	has(t, "of now", roaming, "Spareshelf", "config.json")
	where(t, Roaming, roaming, "Spareshelf")
	has(t, "password", local, "Spareshelf", "secrets", "repo.dpapi")
}

func TestNoFoldersToLookIn(t *testing.T) {
	pc(t)
	t.Setenv("APPDATA", "")
	if _, err := Roaming("x"); err == nil {
		t.Error("it has a path without %APPDATA%")
	}
	if _, err := TakeOver(); err == nil {
		t.Error("nothing was said")
	}
}
