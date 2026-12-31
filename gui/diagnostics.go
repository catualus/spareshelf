package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/catualus/spareshelf/internal/health"
	"github.com/catualus/spareshelf/internal/home"
	"golang.org/x/sys/windows"
)

// LogView is the tail of the application log, for the Log screen.
type LogView struct {
	Path  string `json:"path"`
	Text  string `json:"text"`
	Error string `json:"error,omitempty"`
}

// logTailBytes bounds what the Log screen reads: the newest part is what is
// wanted, and 2 MiB of text in a <pre> makes the page crawl.
const logTailBytes = 256 << 10

func logFilePath() string {
	at, _ := home.Log()
	return at
}

// LogTail returns the newest part of spareshelf.log, starting on a whole line.
// Until now the log could only be read by finding the file by hand, which is
// the moment someone is least inclined to go looking.
func (a *App) LogTail() LogView {
	p := logFilePath()
	v := LogView{Path: p}
	f, err := os.Open(p)
	if err != nil {
		v.Error = err.Error()
		return v
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		v.Error = err.Error()
		return v
	}
	start := info.Size() - logTailBytes
	if start < 0 {
		start = 0
	}
	if _, err := f.Seek(start, io.SeekStart); err != nil {
		v.Error = err.Error()
		return v
	}
	b, err := io.ReadAll(f)
	if err != nil {
		v.Error = err.Error()
		return v
	}
	if start > 0 {
		if i := bytes.IndexByte(b, '\n'); i >= 0 {
			b = b[i+1:]
		}
	}
	v.Text = strings.ToValidUTF8(string(b), "�")
	return v
}

// OpenLogFolder shows the log folder in Explorer.
func (a *App) OpenLogFolder() string { return showFolder(filepath.Dir(logFilePath())) }

// showFolder opens a folder in Explorer.
func showFolder(folder string) string { return openWithWindows(folder) }

// openWithWindows opens a folder or a web page in what Windows has for it. ShellExecute
// rather than starting explorer.exe as a child, so nothing here spawns a process of its own.
func openWithWindows(what string) string {
	dir, err := windows.UTF16PtrFromString(what)
	if err != nil {
		return err.Error()
	}
	verb, _ := windows.UTF16PtrFromString("open")
	if err := windows.ShellExecute(0, verb, dir, nil, nil, windows.SW_SHOWNORMAL); err != nil {
		return err.Error()
	}
	return ""
}

// HeartbeatView is the monitoring state for Settings: what was last sent to
// the monitor and whether it arrived.
type HeartbeatView struct {
	Configured bool   `json:"configured"`
	At         string `json:"at,omitempty"`
	Healthy    bool   `json:"healthy"`
	Message    string `json:"message,omitempty"`
	Error      string `json:"error,omitempty"`
}

func viewOf(st heartbeatStatus, configured bool) HeartbeatView {
	v := HeartbeatView{Configured: configured, Message: st.Message, Error: st.Err}
	if !st.At.IsZero() {
		v.At = humanSince(st.At)
		v.Healthy = st.Result == health.Success
	}
	return v
}

// HeartbeatStatus is the last report sent to the monitor.
func (a *App) HeartbeatStatus() HeartbeatView {
	cfg, err := a.cfg()
	configured := err == nil && strings.TrimSpace(cfg.Settings.HealthchecksURL) != ""
	beat.mu.Lock()
	st := beat.last
	beat.mu.Unlock()
	return viewOf(st, configured)
}

// TestHeartbeat sends the current verdict now, once, and says whether it
// arrived. It is the real report rather than a made-up "test" ping, so testing
// cannot leave the monitor saying something untrue.
func (a *App) TestHeartbeat() HeartbeatView {
	st, sent := beat.once()
	if !sent {
		return HeartbeatView{Error: "no monitoring URL is saved — paste it above and save settings first"}
	}
	return viewOf(st, true)
}

// checkMonitorURL is the validation SaveSettings applies: empty, or a URL the
// heartbeat can actually send to.
func checkMonitorURL(u string) string {
	if strings.TrimSpace(u) == "" {
		return ""
	}
	if _, err := health.Endpoint(u, health.Success); err != nil {
		return err.Error()
	}
	if !strings.HasPrefix(strings.ToLower(strings.TrimSpace(u)), "https://") {
		return "the monitoring URL must start with https:// — the address itself is the secret that lets anyone ping the check"
	}
	return ""
}
