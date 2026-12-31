package autostart

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/catualus/spareshelf/internal/home"
)

// SignIn is whether Spareshelf was started automatically in this sign-in
// session, and if not, what Windows has to say about it.
type SignIn struct {
	// Checked is false when there is nothing to judge: autostart is off, or
	// the facts could not be read.
	Checked bool
	// Started is true when a startup launch was recorded after this session
	// began.
	Started bool
	LogonAt time.Time
	// Reason explains a failure in terms of what the task reported.
	Reason string
}

// Failed reports a session in which autostart was on and nothing started.
func (s SignIn) Failed() bool { return s.Checked && !s.Started }

// taskIsRunning is what Task Scheduler gives as a task's last result until it ends.
const taskIsRunning = 0x00041301

// VerifySignIn reports whether Spareshelf was started automatically since the
// current user signed in.
//
// It does not trust the configuration to have worked. A Run key can be
// configured, and read as working, and never once start the program, with a line
// in a log nobody reads as the only evidence.
// So the process records its own startup launch, and this compares that record
// with the moment the session began — which is the one test of autostart that
// cannot be fooled by how the entry looks.
func VerifySignIn() SignIn {
	st := Inspect()
	if st.State == Off {
		return SignIn{}
	}
	logon, err := sessionLogonTime()
	if err != nil || logon.IsZero() {
		return SignIn{}
	}
	out := SignIn{Checked: true, LogonAt: logon}

	if last, ok := lastStartupLaunch(); ok && !last.Before(logon) {
		out.Started = true
		return out
	}

	// Not started this session. Say why, from what the task recorded.
	t, terr := queryTask()
	switch {
	case st.State == Broken:
		out.Reason = st.Reason
	case terr != nil || !t.Exists:
		out.Reason = "the sign-in task could not be read"
	case t.LastRunTime().IsZero() || t.LastRunTime().Before(logon):
		out.Reason = "Task Scheduler did not run the sign-in task this session"
	case uint32(t.LastResult) == taskIsRunning:
		out.Started = true // and could not write that down
	case t.LastResult != 0:
		out.Reason = fmt.Sprintf("Task Scheduler ran it and it failed with result 0x%08X", uint32(t.LastResult))
	default:
		out.Reason = "Task Scheduler ran it, but Spareshelf did not record starting"
	}
	return out
}

// RecordStartupLaunch notes that this process was started at sign-in.
//
// Called before anything else in a startup launch, including the single-
// instance check: a second startup launch that finds Spareshelf already running
// still proves the sign-in launch works, and must be recorded as such.
func RecordStartupLaunch() error {
	p, err := recordPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	b, _ := json.Marshal(struct {
		At  time.Time `json:"at"`
		PID int       `json:"pid"`
	}{time.Now().UTC(), os.Getpid()})
	return os.WriteFile(p, b, 0o600)
}

func lastStartupLaunch() (time.Time, bool) {
	p, err := recordPath()
	if err != nil {
		return time.Time{}, false
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return time.Time{}, false
	}
	var r struct {
		At time.Time `json:"at"`
	}
	if json.Unmarshal(b, &r) != nil || r.At.IsZero() {
		return time.Time{}, false
	}
	return r.At, true
}

// recordPath is in LOCALAPPDATA: it describes this machine's sessions, and has
// no business roaming to another one.
func recordPath() (string, error) { return home.Local("last-startup-launch.json") }

var procWTSQuerySessionInformation = windows.NewLazySystemDLL("wtsapi32.dll").NewProc("WTSQuerySessionInformationW")

// wtsInfo is WTSINFOW. Only LogonTime is read; the rest is here for layout.
type wtsInfo struct {
	State                   uint32
	SessionID               uint32
	IncomingBytes           uint32
	OutgoingBytes           uint32
	IncomingFrames          uint32
	OutgoingFrames          uint32
	IncomingCompressedBytes uint32
	OutgoingCompressedBytes uint32
	WinStationName          [32]uint16
	Domain                  [17]uint16
	UserName                [21]uint16
	ConnectTime             int64
	DisconnectTime          int64
	LastInputTime           int64
	LogonTime               int64
	CurrentTime             int64
}

// sessionLogonTime is when the current Windows session was signed into.
//
// Not the boot time: with Fast Startup, "shutting down" hibernates the kernel,
// so a machine that has been switched off and on every day can report a boot
// days ago. Not Explorer's start time either, since Explorer restarts on its
// own now and then. The session's logon time is the moment sign-in actually
// happened.
func sessionLogonTime() (time.Time, error) {
	const (
		wtsCurrentServer  = 0
		wtsCurrentSession = 0xFFFFFFFF
		wtsSessionInfo    = 24
	)
	var buf *wtsInfo
	var n uint32
	r, _, err := procWTSQuerySessionInformation.Call(wtsCurrentServer, wtsCurrentSession, wtsSessionInfo,
		uintptr(unsafe.Pointer(&buf)), uintptr(unsafe.Pointer(&n)))
	if r == 0 {
		return time.Time{}, fmt.Errorf("WTSQuerySessionInformation: %w", err)
	}
	defer windows.WTSFreeMemory(uintptr(unsafe.Pointer(buf)))
	if uintptr(n) < unsafe.Sizeof(wtsInfo{}) || buf.LogonTime <= 0 {
		return time.Time{}, fmt.Errorf("no logon time for this session")
	}
	ft := windows.Filetime{LowDateTime: uint32(buf.LogonTime), HighDateTime: uint32(buf.LogonTime >> 32)}
	return time.Unix(0, ft.Nanoseconds()), nil
}

// RegisteredAt is when autostart was last set up by this program.
//
// A session that began before that has had no sign-in at which autostart could
// have worked, so it is not evidence of anything — without this, turning
// autostart on would immediately report that it had failed.
func RegisteredAt() (time.Time, bool) {
	p, err := registeredPath()
	if err != nil {
		return time.Time{}, false
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return time.Time{}, false
	}
	var r struct {
		At time.Time `json:"at"`
	}
	if json.Unmarshal(b, &r) != nil || r.At.IsZero() {
		return time.Time{}, false
	}
	return r.At, true
}

func recordRegistration() {
	p, err := registeredPath()
	if err != nil {
		return
	}
	_ = os.MkdirAll(filepath.Dir(p), 0o700)
	b, _ := json.Marshal(struct {
		At time.Time `json:"at"`
	}{time.Now().UTC()})
	_ = os.WriteFile(p, b, 0o600)
}

func registeredPath() (string, error) {
	p, err := recordPath()
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(p), "autostart-registered.json"), nil
}
