// Command gui is the Spareshelf desktop application.
//
// It is a thin shell over the same internal packages the CLI uses. Anything
// that decides whether an action is safe — the archive and pre-delete
// verification, the append-only window — lives in those packages, never here,
// so the two front ends cannot disagree about what is allowed.
package main

import (
	"embed"
	_ "embed"
	"fmt"
	"log"
	"os"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/catualus/spareshelf/internal/autostart"
	"github.com/catualus/spareshelf/internal/procgroup"
	"github.com/catualus/spareshelf/internal/restic"
	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"
)

//go:embed all:frontend/dist
var assets embed.FS

// The .ico rather than the .png. Windows builds the notification-area icon at
// the small-icon metric, and an ICO carries a hand-tuned 16px entry where a
// 256px PNG has to be downscaled to it.
//
//go:embed build/windows/icon.ico
var trayIcon []byte

// buildVersion is stamped in by build.ps1 from the VERSION file.
//
// A default of "dev" rather than a version number, so a binary built by a bare
// `go build` says so instead of claiming to be a release. Knowing which build
// is running is the first question when something behaves unexpectedly, and
// "0.1.0" on a binary compiled from uncommitted changes answers it wrongly.
var buildVersion = "dev"

// mainWindow is set once the window exists. Read by the second-instance
// callback, which runs on another thread, and by dialogs that need a parent.
var mainWindow atomic.Pointer[application.WebviewWindow]

// openDialog is a file or folder picker owned by the main window. Unattached,
// it opened as a separate top-level window that could fall behind Spareshelf,
// leaving the app waiting on a dialog nobody could see.
func openDialog() *application.OpenFileDialogStruct {
	d := application.Get().Dialog.OpenFile()
	if w := mainWindow.Load(); w != nil {
		d.AttachToWindow(w)
	}
	return d
}

// saveDialog is where to save a file, owned by the main window for the same
// reason. kind is what sort of file it is, and pattern what its name ends in, as
// in "*.txt". Its answer goes through chosen.
func saveDialog(title, filename, kind, pattern string) *application.SaveFileDialogStruct {
	d := application.Get().Dialog.SaveFile()
	d.SetOptions(&application.SaveFileDialogOptions{Title: title, Filename: filename, CanCreateDirectories: true,
		Filters: []application.FileFilter{{DisplayName: fmt.Sprintf("%s (%s)", kind, pattern), Pattern: pattern}}})
	if w := mainWindow.Load(); w != nil {
		d.AttachToWindow(w)
	}
	return d
}

// choose shows a picker and returns what was chosen in it, or "" when it was
// closed without choosing anything.
func choose(d *application.OpenFileDialogStruct) (string, error) {
	return chosen(d.PromptForSingleSelection())
}

// chosen reads a picker's answer. To Wails, closing one is an error, and so
// pressing Cancel was answered with a red "cancelled by user". Its error is in
// a package that cannot be imported, which leaves the words to know it by.
func chosen(path string, err error) (string, error) {
	if err != nil && strings.Contains(err.Error(), "cancelled by user") {
		return "", nil
	}
	return path, err
}

func main() {
	if restic.AnswerSSH() {
		return
	}
	// Before the log, which is in one of the folders that this moves.
	took := takeOver(os.Args[1:])
	if _, err := setupLog(); err != nil {
		log.Printf("log file: %v", err)
	}
	if took != "" {
		log.Print(took)
	}

	// A startup launch is recorded before anything else, including the
	// single-instance check below. If Spareshelf is already running, this process
	// exits there — but it still proves that Windows started it at sign-in,
	// which is the fact the verification needs.
	if autostart.LaunchedAtStartup() {
		if err := autostart.RecordStartupLaunch(); err != nil {
			log.Printf("autostart: could not record the startup launch: %v", err)
		}
	}

	// The installer and uninstaller call these, so that registering the
	// sign-in task and stopping cleanly have one implementation rather than one
	// here and another in the installer script. They exit without starting the
	// interface.
	for _, a := range os.Args[1:] {
		switch a {
		case "--register-autostart", "--unregister-autostart":
			err := autostart.Set(a == "--register-autostart")
			log.Printf("autostart: %s: %v", a, err)
			if err != nil {
				os.Exit(1)
			}
			os.Exit(0)
		case "--take-over":
			// The folders have been seen to above. The sign-in task has to start this program
			// before the setup takes the one away that it starts now.
			repairAutostart()
			os.Exit(0)
		case "--quit", "--quit-now":
			came := frontDoor.ring(a == "--quit", patienceFor(a == "--quit"))
			log.Printf("quit: %s: %v", a, came)
			os.Exit(int(came))
		}
	}
	if lacksWebView() {
		os.Exit(1)
	}

	// Tie restic and its ssh child to this process. Without it, killing the
	// application leaves a backup running headless, still uploading and still
	// holding the repository lock, with nothing able to see or stop it.
	if err := procgroup.Init(); err != nil {
		log.Printf("warning: %v", err)
	}

	svc := &App{}

	app := application.New(application.Options{
		Name:        "Spareshelf",
		Description: "Keeps your files backed up, automatically",
		Services: []application.Service{
			application.NewService(svc),
		},
		Assets: application.AssetOptions{
			Handler: application.AssetFileServerFS(assets),
		},
		// Drives plugged in or removed, and a shutdown that was called off (drives.go).
		Windows:      application.WindowsOptions{WndProcInterceptor: fromWindows},
		ErrorHandler: wentWrong,
		// One copy per session. Without this, a working autostart is what
		// causes the problem: Spareshelf starts hidden in the tray at sign-in,
		// nobody sees a window, it gets opened from the Start Menu, and two
		// schedulers then run the same backups against the same repository.
		// A second launch is handed to the first — which shows its window —
		// and exits inside application.New, before anything else starts.
		SingleInstance: &application.SingleInstanceOptions{
			UniqueID: "dev.catualus.filesync",
			OnSecondInstanceLaunch: func(d application.SecondInstanceData) {
				// A second startup launch is Windows starting it again while it
				// is already running, not someone asking to see it.
				if autostart.HasFlag(d.Args) {
					return
				}
				if w := mainWindow.Load(); w != nil {
					w.UnMinimise()
					show(w)
				}
			},
		},
	})

	room := firstRoom()
	size, least := fitted(usualSize, room), fitted(leastSize, room)
	win := app.Window.NewWithOptions(application.WebviewWindowOptions{
		Title:     "Spareshelf",
		Width:     size.Width,
		Height:    size.Height,
		MinWidth:  least.Width,
		MinHeight: least.Height,
		// Frameless, with the title bar drawn in the page. A stock Windows
		// caption above a dark application is the single loudest tell that
		// something is a webview in a box; the app draws its own so the chrome
		// is the same colour and typeface as everything under it.
		//
		// The caption and the three buttons are marked up with
		// --wails-non-client-region, which maps them onto HTCAPTION,
		// HTMINBUTTON, HTMAXBUTTON and HTCLOSE. That keeps the behaviour
		// native: Aero Snap by dragging, double-click to maximise, and the
		// Windows 11 Snap Layouts flyout on hovering maximise.
		Frameless:       true,
		InitialPosition: application.WindowCentered,
		Windows: application.WindowsWindow{
			NonClientRegionSupport: true,
			// Both flags, not one. NonClientRegionSupport alone declares the
			// regions but nothing consults them: Wails only routes WM_NCHITTEST
			// through its non-client handler when the window is composition-
			// hosted. With just the first flag set, the caption does not drag
			// and — because the same handler answers the resize-border hit test
			// — the window cannot be resized either. That is not obvious from
			// either option's name, and it is exactly what happened here.
			WebView2CompositionHosting: true,
			// Windows 11's Mica behind the title bar and navigation pane, the
			// material Settings and File Explorer are drawn on: tinted by the
			// wallpaper, and gone flat when the window loses focus or
			// transparency effects are off, both handled by Windows itself.
			BackdropType: backdrop(),
		},
		BackgroundType: backgroundType(),
		// The theme's own background, so the window does not flash the
		// other theme before the first paint, which is the most common way
		// a webview app looks cheap. With Mica it is unused: Mica is there
		// from the first frame.
		BackgroundColour: application.NewRGB(windowBackground()),
		URL:              "/",
		// A sign-in launch starts to the tray. Putting a window in front of
		// someone who just logged in, for a background task they did not ask
		// to watch, is how an autostarting application gets uninstalled.
		Hidden: autostart.LaunchedAtStartup(),
	})
	mainWindow.Store(win)
	win.OnWindowEvent(events.Common.WindowRuntimeReady, pageIsThere)

	// Closing the window hides it instead of quitting.
	//
	// This is load-bearing rather than a nicety: the scheduler lives in this
	// process, so quitting on close would mean "nightly at 04:00" silently
	// stops working the first time the window is closed — the exact failure
	// this application is supposed to prevent. Quit is on the tray menu, where
	// it means what it says.
	win.RegisterHook(events.Common.WindowClosing, func(e *application.WindowEvent) {
		e.Cancel()
		win.Hide()
	})

	tray := app.SystemTray.New()
	tray.SetIcon(trayIcon)
	tray.SetTooltip("Spareshelf")
	tray.SetMenu(trayMenu(app, win, tray, svc))
	tray.OnDoubleClick(func() { show(win) })
	trayStatus.attach(tray)

	followHome() // before anything is found to be due
	sched.start(svc)

	// Not any sooner: until the application runs, app.Quit does nothing, and
	// Spareshelf would go on with everything stopped.
	app.Event.OnApplicationEvent(events.Common.ApplicationStarted, func(*application.ApplicationEvent) {
		err := frontDoor.answer(func(ask bool) bool {
			return quit(app, ask, "Setup can go on once Spareshelf has quit.")
		})
		if err != nil {
			log.Printf("quit: a setup can't ask this Spareshelf to quit: %v", err)
		}
	})

	if err := app.Run(); err != nil {
		log.Fatal(err)
	}
}

func trayMenu(app *application.App, win application.Window, tray *application.SystemTray, svc *App) *application.Menu {
	m := application.NewMenu()

	m.Add("Open Spareshelf").OnClick(func(*application.Context) { show(win) })
	m.AddSeparator()

	m.Add("Back up what's due").OnClick(func(*application.Context) {
		if msg := svc.RunDueNow(); msg != "" {
			log.Printf("tray: %s", msg)
		}
		show(win)
	})

	// The label says what a click will do, and a click does what the label
	// says. It used to flip whatever the config held while the label was only
	// ever changed by this item's own click: pause from here, resume from
	// Settings, and the item still read "Resume schedule" — and clicking it to
	// make sure backups were running paused them.
	//
	// So the label follows the config from every direction it can change: the
	// scheduler's status event, which fires whoever changed it; a re-read each
	// time the menu is opened, which covers a change the scheduler has not
	// evaluated yet; and this item's own click.
	const pauseLabel, resumeLabel = "Pause schedule", "Resume schedule"
	pause := m.Add(pauseLabel)
	// labelMu guards the label alone. The tooltip is set outside it: that call
	// waits for the UI thread, and the menu-opening handler below runs on the
	// UI thread and takes this lock, so holding it across the tooltip could
	// deadlock the two against each other.
	var labelMu sync.Mutex
	showPaused := func(paused bool) {
		label := pauseLabel
		if paused {
			label = resumeLabel
		}
		labelMu.Lock()
		pause.SetLabel(label)
		labelMu.Unlock()
		// Someone who only ever sees the tray would otherwise have no way to
		// tell that nothing is going to run. The tooltip also carries the
		// heartbeat's verdict, so it is composed in one place: trayStatus.
		trayStatus.setPaused(paused)
	}
	fromConfig := func() {
		if cfg, err := svc.cfg(); err == nil {
			showPaused(cfg.Settings.SchedulePaused)
		}
	}
	pause.OnClick(func(*application.Context) {
		labelMu.Lock()
		paused := pause.Label() == pauseLabel
		labelMu.Unlock()
		if msg := svc.SetSchedulePaused(paused); msg != "" {
			log.Printf("tray: %s", msg)
			return
		}
		showPaused(paused)
	})
	fromConfig()
	// The event's own payload is not used: the config is cheap to read, and is
	// what the scheduler acts on anyway.
	app.Event.On("schedule", func(*application.CustomEvent) { fromConfig() })
	tray.OnRightClick(func() {
		fromConfig()
		tray.OpenMenu()
	})

	m.AddSeparator()
	// Not app.Quit directly: that kills a running prune or delete before it
	// can put the repository back to append-only. See quit.
	m.Add("Quit").OnClick(func(*application.Context) { quit(app, true, "") })
	return m
}

func show(win application.Window) {
	if staysBlank.Load() {
		go sayItStaysBlank()
		return
	}
	fit(win)
	win.Show()
	win.Focus()
	if app := application.Get(); app != nil {
		app.Event.Emit("shown", nil) // the page may be days old
	}
}

// backgroundType and backdrop turn Mica on where Windows has it; see
// micaSupported.
func backgroundType() application.BackgroundType {
	if micaSupported() {
		return application.BackgroundTypeTranslucent
	}
	return application.BackgroundTypeSolid
}

func backdrop() application.BackdropType {
	if micaSupported() {
		return application.Mica
	}
	return application.None
}
