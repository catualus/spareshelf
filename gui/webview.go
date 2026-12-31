package main

import (
	"errors"
	"log"
	"runtime/debug"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/wailsapp/wails/v3/pkg/application"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// Spareshelf's window is drawn by Microsoft's WebView2, which is a part of Windows 11 and of most
// of Windows 10. Where it is missing, or doesn't come up, Wails ends the program on the spot.
// Nothing appeared on the screen, at this start or at any later one, nothing was ever backed up,
// and only the log knew. So this says it in a message of Windows' own, which needs no WebView2.

const (
	// webView2 is what Microsoft's updater calls it.
	webView2 = "{F3017226-FE2A-4295-8BDF-00C3A9A7E4C5}"
	// webView2Page is where Microsoft sends people for it.
	webView2Page = "https://developer.microsoft.com/microsoft-edge/webview2/consumer/"
)

// previewsOfEdge bring one along that Wails takes as well: Beta, Dev and Canary.
var previewsOfEdge = []string{
	"{2CD8A007-E189-409D-A2C8-9AF4EF3C72AA}",
	"{0D50BFEC-CD6A-4F9A-964C-C7416E3ACB10}",
	"{65C35B14-6C1D-4122-AC46-7148CC9D6497}",
}

// webViewThere reports whether this PC has one, for everybody or for this account.
func webViewThere() bool {
	const updater = `Software\Microsoft\EdgeUpdate`
	return webViewIn(registry.LOCAL_MACHINE, updater) || webViewIn(registry.CURRENT_USER, updater)
}

// webViewIn looks into what the updater wrote down: where Microsoft says to look, and where Wails
// does (find_dll_installed.go, to be compared when Wails is upgraded). It is missing only where
// neither place has one, since somebody who is told so can't use Spareshelf.
func webViewIn(root registry.Key, updater string) bool {
	value := func(key, name string) string {
		k, err := registry.OpenKey(root, updater+`\`+key, registry.QUERY_VALUE|registry.WOW64_32KEY)
		if err != nil {
			return ""
		}
		defer k.Close()
		v, _, _ := k.GetStringValue(name)
		return v
	}
	if v := value(`Clients\`+webView2, "pv"); v != "" && v != "0.0.0.0" {
		return true
	}
	return slices.ContainsFunc(append([]string{webView2}, previewsOfEdge...), func(id string) bool {
		return value(`ClientState\`+id, "EBWebView") != ""
	})
}

// lacksWebView tells whoever starts Spareshelf on a PC without it what is missing and where it is
// to be had, and reports whether that is so.
func lacksWebView() bool {
	if webViewThere() {
		return false
	}
	log.Printf("window: this PC has no WebView2, so Spareshelf can't start")
	if messageBox("Spareshelf", windows.MB_YESNO|windows.MB_ICONWARNING, "Spareshelf needs a part of Windows that this PC "+
		"doesn't have, Microsoft Edge WebView2. It draws Spareshelf's window, and without it nothing is backed up.\n\n"+
		"It is free. Install it, then start Spareshelf again.\n\nOpen Microsoft's page for it now?") == idYes {
		if msg := showFolder(webView2Page); msg != "" {
			log.Printf("window: %s could not be opened: %s", webView2Page, msg)
		}
	}
	return true
}

// sessionEnds is set from when Windows asks whether it may shut down or sign out, until it says
// that it doesn't. What goes wrong with the window in between is of no interest to anybody, and a
// message about it would hold the PC up.
var sessionEnds atomic.Bool

// wentWrong gets the errors of Wails'. Most are only written down. With some it ends the program
// as soon as this returns: then whoever sits there is told first.
func wentWrong(err error) {
	fatal, ends := errors.AsType[*application.FatalError](err)
	if !ends {
		log.Printf("wails: %v", err)
		// Wails says so again every few seconds for as long as the page hangs.
		if strings.Contains(err.Error(), givenUpOnWindow) && !staysBlank.Swap(true) {
			if w := mainWindow.Load(); w != nil && w.IsVisible() {
				go sayItStaysBlank()
			}
		}
		return
	}
	log.Printf("wails: Spareshelf has to stop: %v\n%s", err, debug.Stack())
	sayItStops(strings.TrimSpace(fatal.Unwrap().Error())) // without the box of stars around it
}

// sayItStops is said just before Wails ends the program.
func sayItStops(reason string) {
	if sessionEnds.Load() || quitting.Load() {
		return
	}
	messageBox("Spareshelf", windows.MB_OK|windows.MB_ICONERROR, "Spareshelf can't show its window, and stops when you close this message. "+
		"Nothing is backed up until it runs again.\n\n"+
		"Start it again from the Start menu. If the message comes back, restart the PC.\n\nThe error: "+reason)
}

// Wails puts WebView2 back when it breaks down while Spareshelf runs. After three times for nothing
// it leaves the window blank, says so with these words, and everything else goes on.
const givenUpOnWindow = "the window will stay blank until the application restarts"

// staysBlank is set from then on, until the page is there again after all: Wails gives up on one
// that only hangs as well, and that may pass (pageIsThere).
var staysBlank, sayingSo atomic.Bool

// pageIsThere is called whenever the page has loaded and its own code runs.
func pageIsThere(*application.WindowEvent) { staysBlank.Store(false) }

func sayItStaysBlank() {
	if sessionEnds.Load() || quitting.Load() || !sayingSo.CompareAndSwap(false, true) {
		return
	}
	defer sayingSo.Store(false)
	messageBox("Spareshelf", windows.MB_OK|windows.MB_ICONWARNING, "Spareshelf can't draw its window any more. Backups go on all the same.\n\n"+
		"To see the window again, right-click Spareshelf's icon in the notification area and choose Quit, "+
		"then start Spareshelf from the Start menu.")
}

// lastWords reads along in the log for the one error that Wails doesn't hand to wentWrong: that
// WebView2 did not come up at the start. It lets go of our handler before it reports that, so all
// it does is write the log and end the program.
//
// The log is locked until the message is closed, and whatever writes to it waits as long. So the
// message has a thread of its own: on this one Windows would go on handing messages to Spareshelf's
// window, and what writes down one of those would wait for itself.
type lastWords struct{}

const webViewError = "[WebView2 Error] "

func (lastWords) Write(line []byte) (int, error) {
	// After the date and the time. Anywhere else it could be the name of somebody's file.
	if parts := strings.SplitN(string(line), " ", 3); len(parts) == 3 {
		if reason, ends := strings.CutPrefix(parts[2], webViewError); ends {
			closed := make(chan struct{})
			go func() {
				defer close(closed)
				sayItStops(strings.TrimSpace(reason))
			}()
			<-closed
		}
	}
	return len(line), nil
}
