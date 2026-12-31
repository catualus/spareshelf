package main

import (
	"log"
	"maps"
	"sync"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/storage"
)

// Windows tells every top-level window when a drive letter comes or goes,
// with WM_DEVICECHANGE. The screens that show drives listen for "drives" and
// read their list again, so a stick plugged in while one is open shows up
// without leaving it. And a backup that waited for its drive starts.
const (
	wmDeviceChange          = 0x0219
	dbtDeviceArrival        = 0x8000
	dbtDeviceRemoveComplete = 0x8004
	// drivesSettle lets a burst of messages — one per window, one per
	// partition — become one event, and gives a new volume a moment to be
	// readable before the screen asks for its label.
	drivesSettle = 500 * time.Millisecond

	// wmQueryEndSession comes before Windows shuts down or signs out. wmEndSession follows when
	// it does, and also when it doesn't after all: then with nothing in wParam.
	wmQueryEndSession = 0x0011
	wmEndSession      = 0x0016
)

var drivesTimer struct {
	sync.Mutex
	t *time.Timer
}

// driveLook is which storage was on a drive that is not there, when that was looked at last.
type driveLook struct {
	mu     sync.Mutex
	absent map[string]string
}

var storageDrives driveLook

// changed looks again, and reports whether that is other storage than the last time. Most
// drives that come and go have none on them.
func (d *driveLook) changed(cfg *config.Config) bool {
	now := storage.Absent(cfg)
	d.mu.Lock()
	defer d.mu.Unlock()
	was := d.absent
	d.absent = now
	return !maps.Equal(was, now)
}

// fromWindows is the application's WndProcInterceptor: it sees what Windows tells the program
// before Wails does.
//
// A drive that comes or goes is only noted here. A shutdown that was called off is kept from
// Wails, which takes that message for the end whatever it says and quits. Somebody who pressed
// Cancel, because another program had something unsaved, went on working on a PC that backed
// nothing up any more, until they next signed in.
func fromWindows(_ uintptr, msg uint32, wParam, _ uintptr) (answer uintptr, handled bool) {
	switch msg {
	case wmDeviceChange:
		if wParam == dbtDeviceArrival || wParam == dbtDeviceRemoveComplete {
			drivesChanged()
		}
	case wmQueryEndSession:
		sessionEnds.Store(true)
	case wmEndSession:
		sessionEnds.Store(wParam != 0)
		if wParam == 0 {
			log.Printf("windows: the shutdown was called off")
			return 0, true
		}
	}
	return 0, false
}

func drivesChanged() {
	drivesTimer.Lock()
	defer drivesTimer.Unlock()
	if drivesTimer.t != nil {
		drivesTimer.t.Stop()
	}
	drivesTimer.t = time.AfterFunc(drivesSettle, func() {
		// Before the screens ask again: with the drive back, Home and the list of backups
		// went on saying that it is not plugged in, until something else was backed up.
		if a := sched.app; a != nil {
			if cfg, err := a.cfg(); err == nil && storageDrives.changed(cfg) {
				invalidateViews()
			}
		}
		if app := application.Get(); app != nil {
			app.Event.Emit("drives", nil)
		}
		sched.kick()
	})
}
