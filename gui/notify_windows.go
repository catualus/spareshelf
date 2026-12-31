//go:build windows

package main

import (
	"encoding/xml"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"git.sr.ht/~jackmordaunt/go-toast/v2/wintoast"

	"github.com/catualus/spareshelf/internal/home"
)

// Windows toast notifications, sent through the Windows Runtime's own COM
// interface and nothing else.
//
// Wails' notification service is not used for this, deliberately. It registers
// the executable as a COM server under HKCU so a click can relaunch it, and
// until 3.0.0-beta.23 it also ran PowerShell when the COM call failed. An
// unsigned program that starts PowerShell and writes launch entries looks like
// malware to virus scanners. Here a toast that cannot be shown is logged and
// dropped; a click on one does nothing beyond dismissing it.

const toastAppID = "Spareshelf"

var (
	toastOnce  sync.Once
	toastReady bool
)

func setupToasts() {
	// The icon Windows shows beside the toast has to be a file on disk.
	var iconPath string
	if p, err := home.Local("toast-icon.png"); err == nil {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err == nil && os.WriteFile(p, appIconPNG, 0o644) == nil {
			iconPath = p
		}
	}
	if err := wintoast.SetAppData(wintoast.AppData{AppID: toastAppID, IconPath: iconPath}); err != nil {
		log.Printf("notify: toasts unavailable: %v", err)
		return
	}
	toastReady = true
}

// notify shows a toast. It never blocks the caller for long and never fails
// anything: a notification is a courtesy on top of the Activity log, which is
// where the record is.
func notify(title, body string) {
	toastOnce.Do(setupToasts)
	if !toastReady {
		return
	}
	doc := fmt.Sprintf(`<toast><visual><binding template="ToastGeneric"><text>%s</text><text>%s</text></binding></visual></toast>`,
		escapeXML(title), escapeXML(body))
	go func() {
		if err := wintoast.Push(toastAppID, doc); err != nil {
			log.Printf("notify: %v", err)
		}
	}()
}

func escapeXML(s string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}
