package autostart

import (
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"testing"
	"time"

	ole "github.com/go-ole/go-ole"
	"github.com/go-ole/go-ole/oleutil"
)

// The definition must be well-formed XML even for paths with characters that
// mean something in XML — a folder may well be called "Q&A".
func TestTaskXMLIsWellFormedForAwkwardPaths(t *testing.T) {
	for _, exe := range []string{
		`C:\Users\Ann\AppData\Local\Programs\Spareshelf\Spareshelf.exe`,
		`C:\Users\Ann\Documents\Q&A <x> "q"\Spareshelf.exe`,
		`C:\Users\Ann\Documents\Spareshelf (copy)\gui\bin\Spareshelf.exe`,
	} {
		doc := taskXML(exe, "S-1-5-21-1-2-3-1001")
		// encoding/xml refuses a UTF-16 declaration on a Go string; the
		// declaration is for schtasks, which reads the UTF-16 file.
		body := strings.Replace(doc, `encoding="UTF-16"`, `encoding="UTF-8"`, 1)

		var parsed struct {
			Command string `xml:"Actions>Exec>Command"`
			Args    string `xml:"Actions>Exec>Arguments"`
			Dir     string `xml:"Actions>Exec>WorkingDirectory"`
		}
		if err := xml.Unmarshal([]byte(body), &parsed); err != nil {
			t.Fatalf("not well-formed for %q: %v", exe, err)
		}
		if parsed.Command != exe {
			t.Errorf("command round-tripped as %q, want %q", parsed.Command, exe)
		}
		if parsed.Args != Flag {
			t.Errorf("arguments %q, want %q", parsed.Args, Flag)
		}
		if parsed.Dir != filepath.Dir(exe) {
			t.Errorf("working directory %q, want %q", parsed.Dir, filepath.Dir(exe))
		}
	}
}

// Task Scheduler's defaults are wrong for a program meant to stay running, and
// each of these would fail quietly — killed after three days, started at low
// priority, refused on battery. Pinned so none of them drifts back.
func TestTaskXMLOverridesTheHarmfulDefaults(t *testing.T) {
	doc := taskXML(`C:\x\Spareshelf.exe`, "S-1-5-21-1-2-3-1001")
	for _, want := range []string{
		"<ExecutionTimeLimit>PT0S</ExecutionTimeLimit>",
		"<Priority>5</Priority>",
		"<DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries>",
		"<StopIfGoingOnBatteries>false</StopIfGoingOnBatteries>",
		"<LogonType>InteractiveToken</LogonType>",
		"<RunLevel>LeastPrivilege</RunLevel>",
		"<MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>",
		"<LogonTrigger>",
		"<UserId>S-1-5-21-1-2-3-1001</UserId>",
	} {
		if !strings.Contains(doc, want) {
			t.Errorf("the task definition is missing %s", want)
		}
	}
}

func TestParseDefinitionReadsTheActionAndCountsEnabledSignInTriggers(t *testing.T) {
	doc := taskXML(`C:\Q&A (x)\Spareshelf.exe`, "S-1-5-21-1-2-3-1001")
	var st taskState
	parseDefinition(doc, &st)
	if st.Execute != `C:\Q&A (x)\Spareshelf.exe` || st.Arguments != Flag || st.Logon != 1 {
		t.Errorf("parsed %+v", st)
	}

	// A trigger switched off in Task Scheduler is not a way in.
	off := strings.Replace(doc, "<LogonTrigger>\n      <Enabled>true</Enabled>",
		"<LogonTrigger>\n      <Enabled>false</Enabled>", 1)
	st = taskState{}
	parseDefinition(off, &st)
	if st.Logon != 0 {
		t.Errorf("a disabled sign-in trigger was counted: %+v", st)
	}
}

func TestHasFlag(t *testing.T) {
	if !HasFlag([]string{"--startup"}) || !HasFlag([]string{"x", "--startup"}) {
		t.Error("the flag was not found")
	}
	if HasFlag(nil) || HasFlag([]string{"--start"}) {
		t.Error("the flag was found where it is not")
	}
}

func TestSessionLogonTimeIsSane(t *testing.T) {
	at, err := sessionLogonTime()
	if err != nil {
		t.Fatalf("sessionLogonTime: %v", err)
	}
	if at.After(time.Now()) || at.Year() < 2020 {
		t.Errorf("logon time %s is not plausible", at)
	}
	t.Logf("this session signed in at %s", at.Local())
}

// tasks stands in for Task Scheduler's root folder.
type tasks struct {
	in     map[string]taskState
	closed map[string]bool // may not even be looked at by this account
}

func (f tasks) read(name string) (taskState, error) {
	if f.closed[name] {
		return taskState{}, errors.New("access is denied")
	}
	return f.in[name], nil
}

func (f tasks) register(name, definition string) error {
	if f.closed[name] {
		return errors.New("access is denied")
	}
	st := taskState{Exists: true, Enabled: true}
	parseDefinition(definition, &st)
	f.in[name] = st
	return nil
}

func (f tasks) remove(name string) error {
	if f.closed[name] {
		return errors.New("access is denied")
	}
	delete(f.in, name)
	return nil
}

// use has the test work in this folder instead of the real one, on a PC where nothing was
// recorded yet.
func (f tasks) use(t *testing.T) (sid string) {
	t.Helper()
	t.Setenv("LOCALAPPDATA", t.TempDir())
	before := withTasks
	withTasks = func(fn func(taskFolder) error) error { return fn(f) }
	invalidateTaskCache()
	t.Cleanup(func() { withTasks = before; invalidateTaskCache() })
	sid, err := currentUserSID()
	if err != nil {
		t.Fatal(err)
	}
	return sid
}

const somebodyElse = "S-1-5-21-1-2-3-1001"

// startsAt is a task that starts that program when the account signs in.
func startsAt(account, exe string) taskState {
	return taskState{Exists: true, Enabled: true, User: account, Execute: exe, Arguments: Flag, Logon: 1}
}

// program puts one where a task can start it.
func program(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "Spareshelf.exe")
	if err := os.WriteFile(p, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// Two people have Spareshelf on one PC. All accounts share the folder of tasks, and there was one
// name for all: the second person's Spareshelf took the first one's task for its own.
func TestEveryAccountHasItsOwnTask(t *testing.T) {
	theirs, mine := startsAt(somebodyElse, program(t)), program(t)
	for name, f := range map[string]tasks{
		"theirs can be looked at": {in: map[string]taskState{taskBefore: theirs, taskName(somebodyElse): theirs}},
		"theirs can't be":         {in: map[string]taskState{taskBefore: theirs}, closed: map[string]bool{taskBefore: true}},
	} {
		t.Run(name, func(t *testing.T) {
			sid := f.use(t)
			before := maps.Clone(f.in)

			if st := Inspect(); st.State != Off {
				t.Errorf("their task counts as this account's: %+v", st)
			}
			if did, err := Repair(); did != "" || err != nil {
				t.Errorf("their task was repaired: %q %v", did, err)
			}
			if err := registerTask(mine); err != nil {
				t.Fatalf("no task of one's own beside theirs: %v", err)
			}
			if st := Inspect(); st.State != On || st.Target != mine {
				t.Errorf("one's own task: %+v", st)
			}
			if err := deleteTask(); err != nil {
				t.Errorf("removing one's own: %v", err)
			}
			if st := Inspect(); st.State != Off {
				t.Errorf("after removing one's own: %+v", st)
			}
			if !maps.Equal(f.in, before) || f.in[taskName(sid)].Exists {
				t.Errorf("their tasks were %+v and are %+v", before, f.in)
			}
		})
	}
}

// The task somebody has from before gets the new name when Spareshelf starts, and goes on starting
// the program it did, wherever that is.
func TestATaskByTheOldNameIsTakenOver(t *testing.T) {
	exe := program(t)
	f := tasks{in: map[string]taskState{}}
	sid := f.use(t)
	for _, name := range oldNames(sid) {
		f.in = map[string]taskState{name: startsAt(sid, exe)}
		f.use(t)
		takesOver(t, f, name, sid, exe)
	}
}

// Somebody may have called a task of their own FileSync, which copies files every night. It is
// not autostart, broken or not, and it stays whatever is done with autostart.
func TestATaskOfSomebodysOwnStays(t *testing.T) {
	copies := taskState{Exists: true, Enabled: true, Execute: `C:\Windows\System32\Robocopy.exe`, Arguments: `C:\a D:\a /MIR`}
	another := taskState{Exists: true, Enabled: true, Execute: `C:\Program Files\Other\FileSync.exe`, Arguments: "/all"}
	mine := program(t)
	for _, theirs := range []taskState{copies, another} {
		f := tasks{in: map[string]taskState{}}
		sid := f.use(t)
		theirs.User = sid
		f.in[taskBefore] = theirs

		if st := Inspect(); st.State != Off {
			t.Errorf("it counts as autostart: %+v", st)
		}
		if did, err := Repair(); did != "" || err != nil {
			t.Errorf("it was repaired: %q, %v", did, err)
		}
		if err := registerTask(mine); err != nil || f.in[taskBefore] != theirs || !f.in[taskName(sid)].Exists {
			t.Errorf("switching it on: %v, and there is %+v", err, f.in)
		}
		if err := deleteTask(); err != nil || len(f.in) != 1 || f.in[taskBefore] != theirs {
			t.Errorf("switching it off: %v, and there is %+v", err, f.in)
		}
	}
}

func TestWhoseStartupEntryItIs(t *testing.T) {
	for command, ours := range map[string]bool{
		`"C:\Users\ann\AppData\Local\Programs\FileSync\FileSync.exe" --startup`: true,
		`C:\Users\ann\FileSync\filesync.exe" --startup`:                         true, // as some were written
		`"C:\Program Files\Other\FileSync.exe" /tray`:                           false,
		`"C:\Program Files\Other\Sync.exe" --startup`:                           false,
		"": false,
	} {
		if startsUsByRunKey(command) != ours {
			t.Errorf("%s: ours is %v, want %v", command, !ours, ours)
		}
	}
}

// One that starts FileSync has to start Spareshelf from now on, though that program is still there:
// it would find neither the settings nor the passwords.
func TestATaskThatStartsFileSyncStartsSpareshelf(t *testing.T) {
	f := tasks{in: map[string]taskState{}}
	sid := f.use(t)
	was := filepath.Join(t.TempDir(), "FileSync.exe")
	is := filepath.Join(os.Getenv("LOCALAPPDATA"), "Programs", "Spareshelf", "Spareshelf.exe")
	for _, p := range []string{was, is} {
		if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o700), os.WriteFile(p, nil, 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	f.in[taskBefore+" "+sid] = startsAt(sid, was)

	if did, err := Repair(); did == "" || err != nil {
		t.Fatalf("Repair said %q, %v", did, err)
	}
	if st := Inspect(); st.State != On || st.Target != is || st.old || len(f.in) != 1 {
		t.Errorf("after: %+v of %+v", st, f.in)
	}
}

func takesOver(t *testing.T, f tasks, name, sid, exe string) {
	t.Helper()
	if st := Inspect(); st.State != On || st.Target != exe {
		t.Fatalf("before: %+v", st)
	}
	if did, err := Repair(); did == "" || err != nil {
		t.Fatalf("Repair said %q, %v", did, err)
	}
	if st := Inspect(); st.State != On || st.Target != exe || st.old {
		t.Errorf("after: %+v", st)
	}
	if len(f.in) != 1 || !f.in[taskName(sid)].Exists {
		t.Errorf("the tasks are now %+v", f.in)
	}
	if did, err := Repair(); did != "" || err != nil {
		t.Errorf("a second time it said %q, %v", did, err)
	}

	// Switched off in Task Scheduler it is left as it is, and it can still be removed.
	off := startsAt(sid, exe)
	off.Enabled = false
	f.in = map[string]taskState{name: off}
	f.use(t)
	if did, err := Repair(); did != "" || err != nil || Inspect().State != Broken || f.in[name] != off {
		t.Errorf("one that is switched off: %q, %v, %+v", did, err, f.in)
	}
	if err := deleteTask(); err != nil || len(f.in) != 0 {
		t.Errorf("removing it: %v, %+v are left", err, f.in)
	}
}

// Windows writes an account down in more than one way.
func TestWhoseATaskIs(t *testing.T) {
	sid, err := currentUserSID()
	if err != nil {
		t.Fatal(err)
	}
	me, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	_, name, _ := strings.Cut(me.Username, `\`)
	for _, u := range []string{sid, strings.ToLower(sid), me.Username, strings.ToUpper(me.Username), name} {
		if !isAccount(u, sid) {
			t.Errorf("%q is not this account", u)
		}
	}
	for _, u := range []string{"", somebodyElse, name + "2", `desk\` + name + "2", sid + "1"} {
		if isAccount(u, sid) {
			t.Errorf("%q passes for this account", u)
		}
	}
}

// Task Scheduler gives the time on the PC's clock, and the library calls it UTC.
func TestWhenATaskLastRan(t *testing.T) {
	const hour = 3600
	for _, zone := range []*time.Location{time.UTC, time.FixedZone("New York", -5*hour), time.FixedZone("Tokyo", 9*hour)} {
		signedIn := time.Date(2026, 3, 9, 8, 30, 0, 0, zone)
		said := func(at time.Time) time.Time { // as it arrives here
			return time.Date(at.Year(), at.Month(), at.Day(), at.Hour(), at.Minute(), at.Second(), 0, time.UTC)
		}
		if ran := ranAt(said(signedIn.Add(10*time.Second)), zone); !ran.Equal(signedIn.Add(10 * time.Second)) {
			t.Errorf("%s: it ran at %s, ten seconds after %s", zone, ran, signedIn)
		}
		if ran := ranAt(said(signedIn.Add(-2*time.Hour)), zone); !ran.Before(signedIn) {
			t.Errorf("%s: the run two hours before the sign-in counts as one after it: %s", zone, ran)
		}
	}
	for _, never := range []int{1899, 1999} {
		if ran := ranAt(time.Date(never, 12, 30, 0, 0, 0, 0, time.UTC), time.Local); !ran.IsZero() {
			t.Errorf("a task that never ran is said to have run at %s", ran)
		}
	}
}

// runTask starts a task now, exactly as its trigger would.
func runTask(name string) error {
	return withRootFolder(func(folder *ole.IDispatch) error {
		tv, err := oleutil.CallMethod(folder, "GetTask", name)
		if err != nil {
			return err
		}
		task := tv.ToIDispatch()
		defer task.Release()
		r, err := oleutil.CallMethod(task, "Run", nil)
		if err != nil {
			return err
		}
		if d := r.ToIDispatch(); d != nil {
			d.Release()
		}
		return nil
	})
}

// Against the real Task Scheduler: register a task under a throwaway name as it was
// called before, have it taken over, read it back, run it on demand, and check the
// result is captured — the thing the Run key never provided.
//
// Spareshelf takes its own task over while it runs, started by just that one. Windows
// doesn't stop what a task started when the task is deleted (Microsoft's page about
// schtasks /delete says so).
func TestTaskRoundTripAgainstTaskScheduler(t *testing.T) {
	if os.Getenv("SPARESHELF_PROBE") == "" {
		t.Skip("set SPARESHELF_PROBE=1 to register a throwaway task")
	}
	t.Setenv("LOCALAPPDATA", t.TempDir()) // when autostart was set up is recorded there
	base, before := taskBase, taskBefore
	n := time.Now().UnixNano() % 1_000_000
	// Both, or this would take over the task that somebody really has from FileSync.
	taskBase, taskBefore = fmt.Sprintf("Spareshelf Test %d", n), fmt.Sprintf("FileSync Test %d", n)
	invalidateTaskCache()
	t.Cleanup(func() {
		_ = deleteTask()
		taskBase, taskBefore = base, before
		invalidateTaskCache()
	})
	sid, err := currentUserSID()
	if err != nil {
		t.Fatal(err)
	}

	// A harmless program that rejects --startup and exits non-zero, so the
	// test also shows a failing result being reported rather than swallowed.
	dir := filepath.Join(t.TempDir(), "Q&A (x)")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(dir, "probe.exe")
	copyFile(t, filepath.Join(os.Getenv("SystemRoot"), "System32", "where.exe"), exe)

	if err := withTasks(func(f taskFolder) error { return f.register(taskBefore, taskXML(exe, sid)) }); err != nil {
		t.Fatalf("register: %v", err)
	}
	if st := Inspect(); st.State != On || st.Target != exe || !st.old {
		t.Fatalf("as it was called before: %+v", st)
	}
	if did, err := Repair(); did == "" || err != nil {
		t.Fatalf("Repair said %q, %v", did, err)
	}
	if err := withTasks(func(f taskFolder) error {
		if st, err := f.read(taskBefore); st.Exists || err != nil {
			t.Errorf("it is still there by its old name: %+v %v", st, err)
		}
		return nil
	}); err != nil {
		t.Error(err)
	}
	st, err := queryTask()
	if err != nil {
		t.Fatalf("queryTask: %v", err)
	}
	if !st.Exists || !st.Enabled || st.Execute != exe || !strings.Contains(st.Arguments, Flag) || st.Logon != 1 ||
		!isAccount(st.User, sid) || st.Old {
		t.Fatalf("read back %+v", st)
	}

	started := time.Now().Add(-time.Second)
	if err := runTask(taskName(sid)); err != nil {
		t.Fatalf("runTask: %v", err)
	}
	deadline := time.Now().Add(20 * time.Second)
	for {
		invalidateTaskCache()
		st, err = queryTask()
		if err == nil && st.LastRunTime().After(started) && !st.Running {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the task did not run: %+v %v", st, err)
		}
		time.Sleep(500 * time.Millisecond)
	}
	t.Logf("ran at %s, result 0x%X", st.LastRunTime().Local(), st.LastResult)
	if st.LastResult == 0 {
		t.Error("where.exe rejects --startup, so a zero result means the result is not being read")
	}

	if err := deleteTask(); err != nil {
		t.Fatalf("deleteTask: %v", err)
	}
	if st, _ := queryTask(); st.Exists {
		t.Error("the task survived deletion")
	}
}

func copyFile(t *testing.T, from, to string) {
	t.Helper()
	src, err := os.Open(from)
	if err != nil {
		t.Skipf("no %s to copy: %v", from, err)
	}
	defer src.Close()
	dst, err := os.Create(to)
	if err != nil {
		t.Fatal(err)
	}
	defer dst.Close()
	if _, err := io.Copy(dst, src); err != nil {
		t.Fatal(err)
	}
}
