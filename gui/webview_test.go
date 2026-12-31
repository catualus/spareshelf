package main

import (
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/windows/registry"
)

var updaters atomic.Int32

// updaterKey is a place in this account's registry that stands in for the one where Microsoft's
// updater writes down what it has installed.
func updaterKey(t *testing.T, values map[string][2]string) string {
	t.Helper()
	root := fmt.Sprintf(`Software\Spareshelf tests\%d-%d`, os.Getpid(), updaters.Add(1))
	made := []string{root}
	t.Cleanup(func() {
		for i := len(made) - 1; i >= 0; i-- {
			if err := registry.DeleteKey(registry.CURRENT_USER, made[i]); err != nil {
				t.Errorf("%s is left in the registry: %v", made[i], err)
			}
		}
		_ = registry.DeleteKey(registry.CURRENT_USER, `Software\Spareshelf tests`) // stays while another test uses it
	})
	top, _, err := registry.CreateKey(registry.CURRENT_USER, root, registry.ALL_ACCESS)
	if err != nil {
		t.Fatal(err)
	}
	top.Close()
	for key, value := range values {
		at := root
		for part := range strings.SplitSeq(key, `\`) {
			at += `\` + part
			k, had, err := registry.CreateKey(registry.CURRENT_USER, at, registry.ALL_ACCESS)
			if err != nil {
				t.Fatal(err)
			}
			if !had {
				made = append(made, at)
			}
			if at == root+`\`+key {
				err = k.SetStringValue(value[0], value[1])
			}
			k.Close()
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	return root
}

func TestWhetherThePCHasWebView2(t *testing.T) {
	for _, c := range []struct {
		name   string
		values map[string][2]string
		want   bool
	}{
		{"nothing of Microsoft's updater", nil, false},
		{"as Microsoft says to look", map[string][2]string{`Clients\` + webView2: {"pv", "143.0.3650.80"}}, true},
		{"it was removed", map[string][2]string{`Clients\` + webView2: {"pv", "0.0.0.0"}}, false},
		{"it was removed, and nothing is written there", map[string][2]string{`Clients\` + webView2: {"pv", ""}}, false},
		{"as Wails looks", map[string][2]string{`ClientState\` + webView2: {"EBWebView", `C:\Edge\143.0.3650.80`}}, true},
		{"a preview of Edge brings one", map[string][2]string{`ClientState\` + previewsOfEdge[2]: {"EBWebView", `C:\Edge\145.0.1.1`}}, true},
		{"only Edge itself", map[string][2]string{`Clients\{56EB18F8-B008-4CBD-B6D2-8C97FE7E9062}`: {"pv", "143.0.3650.80"}}, false},
	} {
		if got := webViewIn(registry.CURRENT_USER, updaterKey(t, c.values)); got != c.want {
			t.Errorf("%s: %v", c.name, got)
		}
	}
	if !webViewThere() {
		t.Error("this PC draws Spareshelf's window, and is said to have nothing for it")
	}
}

// What Wails ends the program over is said first, in a message of Windows' own.
func TestTheWindowCannotBeShown(t *testing.T) {
	said := messages(t)
	log.SetOutput(lastWords{})
	flags := log.Flags()
	log.SetFlags(log.LstdFlags | log.Lmicroseconds) // as setupLog has them
	t.Cleanup(func() { log.SetOutput(os.Stderr); log.SetFlags(flags) })

	wentWrong(errors.New("a window is not there"))
	log.Printf(`restic: D:\Photos\[WebView2 Error] and others.txt can't be read`)
	if got := said(); len(got) != 0 {
		t.Errorf("an error that Wails goes on after was shown: %q", got)
	}

	// As Wails puts it when it ends the program.
	timedOut := "WebView2 controller did not complete initialisation within 1m0s"
	ends := func() { log.Printf("[WebView2 Error] %v\n", errors.New(timedOut)) }
	ends()
	if got := said(); len(got) != 1 || !strings.Contains(got[0], "Nothing is backed up until it runs again") || !strings.HasSuffix(got[0], "The error: "+timedOut) {
		t.Fatalf("it was said: %q", got)
	}

	// Windows shuts down and takes WebView2 away before Spareshelf.
	fromWindows(0, wmQueryEndSession, 0, 0)
	ends()
	if got := said(); len(got) != 0 {
		t.Errorf("a message holds up the shutdown: %q", got)
	}
	fromWindows(0, wmEndSession, 0, 0)
	ends()
	if got := said(); len(got) != 1 {
		t.Errorf("once the shutdown is called off, it was said: %q", got)
	}
}

// Wails gives up on a window that breaks down again and again, and tells nobody but its log.
func TestTheWindowStaysBlank(t *testing.T) {
	said := messages(t)
	t.Cleanup(func() { staysBlank.Store(false) })

	wentWrong(errors.New("webview2: process failed (kind=1); recovery attempt 1 of 3"))
	if staysBlank.Load() {
		t.Error("the window is given up while Wails still tries")
	}
	wentWrong(errors.New("webview2: 3 consecutive recovery attempts have not restored the webview; giving up, " + givenUpOnWindow))
	if got := said(); len(got) != 0 {
		t.Errorf("a message came up while the window is hidden: %q", got)
	}

	// Somebody wants to see it, and presses the icon again and again.
	record, closed := messageBox, make(chan struct{})
	messageBox = func(title string, kind uint32, body string) int32 {
		defer func() { <-closed }()
		return record(title, kind, body)
	}
	for range 5 {
		show(nil)
	}
	time.Sleep(200 * time.Millisecond)
	if got := said(); len(got) != 1 || !strings.Contains(got[0], "Backups go on") {
		t.Errorf("it was said: %q", got)
	}
	close(closed)

	// The page only hung for a while.
	pageIsThere(nil)
	if staysBlank.Load() {
		t.Error("the page is back, and the window is still said to be blank")
	}
}

// A full drive can keep both the log from being written and WebView2 from coming up.
func TestTheWindowCannotBeShownAndNothingCanBeLogged(t *testing.T) {
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	said := messages(t)
	for name, set := range map[string]func(){
		"there is no place for a log": func() {
			t.Setenv("LOCALAPPDATA", "")
			if _, err := setupLog(); err == nil {
				t.Error("there is one all the same")
			}
		},
		"it can't be written": func() { logTo(fullDrive{}) },
	} {
		log.SetOutput(os.Stderr)
		set()
		log.Printf("[WebView2 Error] %v\n", errors.New("the drive is full"))
		if got := said(); len(got) != 1 || !strings.HasSuffix(got[0], "The error: the drive is full") {
			t.Errorf("%s: it was said: %q", name, got)
		}
	}
}

type fullDrive struct{}

func (fullDrive) Write([]byte) (int, error) {
	return 0, errors.New("there is not enough space on the disk")
}

// Both are told by their words, so an update of Wails that puts them another way has to be
// noticed here.
func TestWailsStillSaysWhatIsWrongWithTheWindow(t *testing.T) {
	if src := wailsSource(t, "internal/webview2/pkg/edge/chromium.go"); !strings.Contains(src, `log.Printf("`+webViewError+`%v`) {
		t.Errorf("Wails doesn't log %q any more before it ends the program; see lastWords", webViewError)
	}
	if src := wailsSource(t, "pkg/application/webview_window_windows.go"); !strings.Contains(src, givenUpOnWindow) {
		t.Errorf("Wails doesn't say %q any more; see wentWrong", givenUpOnWindow)
	}
}

// messages keeps messages of Windows' own from the screen, and gives what they said since it was
// last asked.
func messages(t *testing.T) (said func() []string) {
	t.Helper()
	var mu sync.Mutex
	var bodies []string
	before := messageBox
	messageBox = func(_ string, _ uint32, body string) int32 {
		mu.Lock()
		defer mu.Unlock()
		bodies = append(bodies, body)
		return 0
	}
	t.Cleanup(func() { messageBox = before; sessionEnds.Store(false) })
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		got := bodies
		bodies = nil
		return got
	}
}
