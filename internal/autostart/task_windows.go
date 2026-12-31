package autostart

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	ole "github.com/go-ole/go-ole"
	"github.com/go-ole/go-ole/oleutil"
	"golang.org/x/sys/windows"
)

// taskBase is what the name of the task that starts Spareshelf at sign-in begins
// with, and taskBefore what it began with while Spareshelf was called FileSync. In
// its first versions that was the whole name. Variables so tests can register under
// names of their own.
var taskBase, taskBefore = "Spareshelf", "FileSync"

// oldNames is what an account's task can still be called, the newest first.
func oldNames(sid string) []string { return []string{taskBefore + " " + sid, taskBefore} }

// taskName is the name of an account's sign-in task, with the account's SID in it.
//
// All accounts of a PC share one folder of tasks. While the name was the same for
// everybody, a second person who installed Spareshelf could set up no task at all, or
// with administrator rights put theirs in the place of the first one's, whose
// backups then stopped without a word.
func taskName(sid string) string { return taskBase + " " + sid }

// Why a scheduled task rather than the Run key.
//
// The Run key did not start Spareshelf dependably. Windows' Shell-Core log had
// each attempt at sign-in end "Finished execution of command 'Spareshelf.exe"
// --startup' (PID 0)": Explorer tried, and no process was created, with a correct
// entry as well as a malformed one, while other programs in the same sequence got
// real PIDs. Nothing was recorded anywhere else. Task Scheduler launches through
// its own service instead, and keeps the result of every run, so a failure here
// comes with a reason.
//
// Why the COM interface rather than schtasks.exe or PowerShell.
//
// An unsigned program that starts PowerShell to have itself run at sign-in looks
// like malware to virus scanners, and they may remove it. Task Scheduler's own
// COM API is how installers and applications ordinarily do this, starts nothing,
// and returns the task's paths as real UTF-16 rather than schtasks' 8-bit console
// output.
const taskDescription = "Starts Spareshelf when you sign in, so scheduled backups run. " +
	"Created by Spareshelf; switch it off from Spareshelf's Settings."

// Task Scheduler 2.0 constants.
const (
	taskCreateOrUpdate        = 6
	taskLogonInteractiveToken = 3
	taskStateRunning          = 4
)

// taskXML is the definition registered with Task Scheduler.
//
// Every setting here is deliberate, because the defaults are wrong for a
// program that is meant to stay running:
//
//   - ExecutionTimeLimit PT0S. The default is 72 hours, after which Task
//     Scheduler terminates the process — backups would stop three days after
//     each sign-in, on a machine that is only ever put to sleep.
//   - Priority 5. The default, 7, starts the program below normal CPU and I/O
//     priority, and restic inherits it; a launch from the Start Menu would then
//     back up faster than one from sign-in, for no reason anyone would guess.
//   - The battery settings off. The defaults refuse to start on battery and
//     stop the program when the charger is unplugged.
//   - InteractiveToken, LeastPrivilege, for this user only. It must run in the
//     user's desktop session — the tray icon lives there — without elevation.
//   - A short delay after sign-in, so it is not competing with everything else
//     that starts then. The scheduler waits before its first backup anyway.
func taskXML(exe, sid string) string {
	esc := func(s string) string {
		var b bytes.Buffer
		_ = xml.EscapeText(&b, []byte(s))
		return b.String()
	}
	return `<?xml version="1.0" encoding="UTF-16"?>
<Task version="1.2" xmlns="http://schemas.microsoft.com/windows/2004/02/mit/task">
  <RegistrationInfo>
    <Author>Spareshelf</Author>
    <Description>` + esc(taskDescription) + `</Description>
  </RegistrationInfo>
  <Triggers>
    <LogonTrigger>
      <Enabled>true</Enabled>
      <UserId>` + esc(sid) + `</UserId>
      <Delay>PT10S</Delay>
    </LogonTrigger>
  </Triggers>
  <Principals>
    <Principal id="Author">
      <UserId>` + esc(sid) + `</UserId>
      <LogonType>InteractiveToken</LogonType>
      <RunLevel>LeastPrivilege</RunLevel>
    </Principal>
  </Principals>
  <Settings>
    <MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>
    <DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries>
    <StopIfGoingOnBatteries>false</StopIfGoingOnBatteries>
    <AllowHardTerminate>true</AllowHardTerminate>
    <StartWhenAvailable>false</StartWhenAvailable>
    <RunOnlyIfNetworkAvailable>false</RunOnlyIfNetworkAvailable>
    <IdleSettings>
      <StopOnIdleEnd>false</StopOnIdleEnd>
      <RestartOnIdle>false</RestartOnIdle>
    </IdleSettings>
    <AllowStartOnDemand>true</AllowStartOnDemand>
    <Enabled>true</Enabled>
    <Hidden>false</Hidden>
    <RunOnlyIfIdle>false</RunOnlyIfIdle>
    <WakeToRun>false</WakeToRun>
    <ExecutionTimeLimit>PT0S</ExecutionTimeLimit>
    <Priority>5</Priority>
  </Settings>
  <Actions Context="Author">
    <Exec>
      <Command>` + esc(exe) + `</Command>
      <Arguments>` + esc(Flag) + `</Arguments>
      <WorkingDirectory>` + esc(filepath.Dir(exe)) + `</WorkingDirectory>
    </Exec>
  </Actions>
</Task>
`
}

// taskFolder is a folder of Task Scheduler's, by the names of the tasks in it.
type taskFolder interface {
	read(name string) (taskState, error) // Exists is false for one that is not there
	register(name, definition string) error
	remove(name string) error // no error for one that is not there
}

// withTasks hands over the root folder, which has the tasks of every account of
// this PC. A variable so that tests can put another in its place.
var withTasks = func(fn func(taskFolder) error) error {
	return withRootFolder(func(folder *ole.IDispatch) error { return fn(rootFolder{folder}) })
}

// withRootFolder connects to Task Scheduler and hands over the root folder.
//
// COM is initialised on a locked OS thread for the duration, multithreaded,
// and left as it was found: an apartment already set up on this thread is used
// as is rather than treated as an error.
func withRootFolder(fn func(folder *ole.IDispatch) error) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	if err := ole.CoInitializeEx(0, ole.COINIT_MULTITHREADED); err != nil {
		var oe *ole.OleError
		switch {
		case errors.As(err, &oe) && oe.Code() == 1: // S_FALSE: already initialised
			defer ole.CoUninitialize()
		case errors.As(err, &oe) && uint32(oe.Code()) == 0x80010106: // RPC_E_CHANGED_MODE
			// Initialised differently by someone else; use it, do not undo it.
		default:
			return fmt.Errorf("initialise COM: %w", err)
		}
	} else {
		defer ole.CoUninitialize()
	}

	unk, err := oleutil.CreateObject("Schedule.Service")
	if err != nil {
		return fmt.Errorf("open Task Scheduler: %w", err)
	}
	defer unk.Release()
	svc, err := unk.QueryInterface(ole.IID_IDispatch)
	if err != nil {
		return fmt.Errorf("open Task Scheduler: %w", err)
	}
	defer svc.Release()
	if _, err := oleutil.CallMethod(svc, "Connect"); err != nil {
		return fmt.Errorf("connect to Task Scheduler: %w", err)
	}
	fv, err := oleutil.CallMethod(svc, "GetFolder", `\`)
	if err != nil {
		return fmt.Errorf("open the task folder: %w", err)
	}
	folder := fv.ToIDispatch()
	defer folder.Release()
	return fn(folder)
}

// registerTask creates or replaces this account's task. One it has by the name
// from before goes, now that its successor is there.
func registerTask(exe string) error {
	sid, err := currentUserSID()
	if err != nil {
		return err
	}
	err = withTasks(func(folder taskFolder) error {
		if err := folder.register(taskName(sid), taskXML(exe, sid)); err != nil {
			return err
		}
		// Two would do no harm: the second start finds the first and ends.
		if err := removeOld(folder, sid); err != nil {
			log.Printf("autostart: the sign-in task by its old name is still there: %v", err)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("register the sign-in task: %w", err)
	}
	invalidateTaskCache()
	recordRegistration()
	return nil
}

// deleteTask removes this account's task, by either name. Removing one that is
// not there is not an error.
func deleteTask() error {
	sid, err := currentUserSID()
	if err != nil {
		return err
	}
	err = withTasks(func(folder taskFolder) error {
		return errors.Join(folder.remove(taskName(sid)), removeOld(folder, sid))
	})
	invalidateTaskCache()
	if err != nil {
		return fmt.Errorf("remove the sign-in task: %w", err)
	}
	return nil
}

// oldTask is the account's task by a name from before, if it has one. A task of
// such a name may as well be somebody else's on this PC, and is then not there, like
// one that this account may not even look at.
func oldTask(folder taskFolder, sid string) (taskState, bool) {
	for _, name := range oldNames(sid) {
		if t, ok := ownTask(folder, name, sid); ok {
			return t, true
		}
	}
	return taskState{}, false
}

func ownTask(folder taskFolder, name, sid string) (taskState, bool) {
	t, err := folder.read(name)
	return t, err == nil && t.Exists && isAccount(t.User, sid) && startsUs(t)
}

// startsUs reports whether a task was made by this program. So plain a name as the one from before
// somebody may as well have given to a task of their own, which copies files every night.
func startsUs(t taskState) bool {
	exe := filepath.Base(strings.Trim(t.Execute, `"`))
	return (strings.EqualFold(exe, legacyProgram) || strings.EqualFold(exe, ownProgram)) && strings.Contains(t.Arguments, Flag)
}

func removeOld(folder taskFolder, sid string) error {
	var errs []error
	for _, name := range oldNames(sid) {
		if _, ok := ownTask(folder, name, sid); ok {
			errs = append(errs, folder.remove(name))
		}
	}
	return errors.Join(errs...)
}

// isAccount reports whether a task's user is the account with that SID. Windows
// writes the user down as the SID or as PC\name: in one and the same task it has
// been seen to do both.
func isAccount(user, sid string) bool {
	if strings.EqualFold(user, sid) {
		return true
	}
	s, err := windows.StringToSid(sid)
	if err != nil {
		return false
	}
	name, domain, _, err := s.LookupAccount("")
	return err == nil && (strings.EqualFold(user, domain+`\`+name) || strings.EqualFold(user, name))
}

// rootFolder is the real one.
type rootFolder struct{ *ole.IDispatch }

func (f rootFolder) register(name, definition string) error {
	// The principal comes from the definition, so no credentials are
	// passed — and none are stored.
	r, err := oleutil.CallMethod(f.IDispatch, "RegisterTask",
		name, definition, taskCreateOrUpdate, nil, nil, taskLogonInteractiveToken, nil)
	if err != nil {
		return err
	}
	if d := r.ToIDispatch(); d != nil {
		d.Release()
	}
	return nil
}

func (f rootFolder) remove(name string) error {
	if _, err := oleutil.CallMethod(f.IDispatch, "DeleteTask", name, 0); err != nil && !isNotFound(err) {
		return err
	}
	return nil
}

// taskState is what Task Scheduler knows about the task.
type taskState struct {
	Exists     bool
	Old        bool // by the name from before
	Enabled    bool
	Running    bool
	User       string // whose it is: the SID, or PC\name
	Execute    string
	Arguments  string
	LastRun    time.Time // zero when it has never run
	LastResult int64
	Logon      int // enabled logon triggers
}

// LastRunTime is when the task last ran, or zero if it never has.
func (t taskState) LastRunTime() time.Time { return t.LastRun }

// queryTask reads this account's task from Task Scheduler.
func queryTask() (taskState, error) {
	taskCache.Lock()
	if time.Since(taskCache.at) < taskCacheTTL && taskCache.err == nil {
		st := taskCache.st
		taskCache.Unlock()
		return st, nil
	}
	taskCache.Unlock()

	sid, err := currentUserSID()
	if err != nil {
		return taskState{}, err
	}
	var st taskState
	err = withTasks(func(folder taskFolder) (err error) {
		st, err = folder.read(taskName(sid))
		if err != nil || st.Exists {
			return err
		}
		if old, ok := oldTask(folder, sid); ok {
			st, st.Old = old, true
		}
		return nil
	})

	taskCache.Lock()
	taskCache.st, taskCache.err, taskCache.at = st, err, time.Now()
	taskCache.Unlock()
	return st, err
}

func (f rootFolder) read(name string) (st taskState, err error) {
	tv, err := oleutil.CallMethod(f.IDispatch, "GetTask", name)
	if err != nil {
		if isNotFound(err) {
			return st, nil // st.Exists stays false
		}
		return st, err
	}
	task := tv.ToIDispatch()
	defer task.Release()
	st.Exists = true

	if v, err := oleutil.GetProperty(task, "Enabled"); err == nil {
		st.Enabled, _ = v.Value().(bool)
	}
	if v, err := oleutil.GetProperty(task, "State"); err == nil {
		st.Running = toInt(v.Value()) == taskStateRunning
	}
	if v, err := oleutil.GetProperty(task, "LastTaskResult"); err == nil {
		st.LastResult = int64(uint32(toInt(v.Value())))
	}
	if v, err := oleutil.GetProperty(task, "LastRunTime"); err == nil {
		if t, ok := v.Value().(time.Time); ok {
			st.LastRun = ranAt(t, time.Local)
		}
	}
	if v, err := oleutil.GetProperty(task, "Xml"); err == nil {
		parseDefinition(v.ToString(), &st)
	}
	return st, nil
}

// ranAt is the moment that Task Scheduler means by the time of a task's last run,
// or zero for a task that has never run: it says 1899 or 1999 of those, depending
// on how it is asked.
//
// It means the time on this PC's clock, in zone, and the library that hands it over
// calls it UTC. In America a task that had just run then counted as one that had not
// run since the sign-in, and in Asia one from hours before it as one that had.
func ranAt(t time.Time, zone *time.Location) time.Time {
	if t.Year() < 2000 {
		return time.Time{}
	}
	return time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), zone)
}

// parseDefinition reads whose the task is, the action and the triggers out of its
// XML, which COM returns as a proper UTF-16 string.
func parseDefinition(doc string, st *taskState) {
	doc = strings.Replace(doc, `encoding="UTF-16"`, `encoding="UTF-8"`, 1)
	var d struct {
		User      string `xml:"Principals>Principal>UserId"`
		Command   string `xml:"Actions>Exec>Command"`
		Arguments string `xml:"Actions>Exec>Arguments"`
		Logon     []struct {
			Enabled string `xml:"Enabled"`
		} `xml:"Triggers>LogonTrigger"`
	}
	if xml.Unmarshal([]byte(doc), &d) != nil {
		return
	}
	st.User = strings.TrimSpace(d.User)
	st.Execute, st.Arguments = d.Command, d.Arguments
	for _, l := range d.Logon {
		// Enabled defaults to true when the element is absent.
		if !strings.EqualFold(strings.TrimSpace(l.Enabled), "false") {
			st.Logon++
		}
	}
}

func toInt(v interface{}) int64 {
	switch n := v.(type) {
	case int8:
		return int64(n)
	case int16:
		return int64(n)
	case int32:
		return int64(n)
	case int64:
		return n
	case uint8:
		return int64(n)
	case uint16:
		return int64(n)
	case uint32:
		return int64(n)
	case uint64:
		return int64(n)
	case int:
		return int64(n)
	}
	return 0
}

// isNotFound recognises "no such task".
//
// Through IDispatch the failure arrives as DISP_E_EXCEPTION, with the real
// HRESULT inside the exception information, so both places are checked. By
// code, never by message text, which is localised.
func isNotFound(err error) bool {
	notFound := func(code uint32) bool {
		return code == 0x80070002 || code == 0x80070003 // file / path not found
	}
	var oe *ole.OleError
	if !errors.As(err, &oe) {
		return false
	}
	if notFound(uint32(oe.Code())) {
		return true
	}
	if ex, ok := oe.SubError().(ole.EXCEPINFO); ok && notFound(ex.SCODE()) {
		return true
	}
	return false
}

// Reading the task through COM is cheap, but the scheduler asks once a minute
// and the task only changes when this program changes it — or when someone
// edits it in Task Scheduler, which a few minutes' staleness is fine for.
const taskCacheTTL = 5 * time.Minute

var taskCache struct {
	sync.Mutex
	st  taskState
	err error
	at  time.Time
}

func invalidateTaskCache() {
	taskCache.Lock()
	taskCache.at = time.Time{}
	taskCache.Unlock()
}

// currentUserSID identifies the user the task runs as. A SID rather than
// DOMAIN\name, which can contain characters that need care and can change when
// an account is renamed.
func currentUserSID() (string, error) {
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return "", fmt.Errorf("identify the current user: %w", err)
	}
	return u.User.Sid.String(), nil
}
