package main

import (
	"bytes"
	"cmp"
	_ "embed"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"sync"

	"github.com/wailsapp/wails/v3/pkg/application"
)

//go:embed build/appicon.png
var appIconPNG []byte

// trayState is what the tray icon and its tooltip say: whether the schedule
// is paused, and whether every scheduled source is healthy. Both are owned
// here so one cannot overwrite the other — the pause item used to set the
// whole tooltip on its own.
//
// Only one goroutine, started by attach, writes to the tray. The setters
// record the state and wake it; it reads the newest state and pushes that.
// Before, each setter pushed its own reading outside the lock, so two at once
// could land in the wrong order: the older tooltip went up last, and the
// record of what was shown said the newer one was, so nothing corrected it.
type trayState struct {
	mu       sync.Mutex
	tray     *application.SystemTray
	paused   bool
	known    bool // a health verdict has arrived
	healthy  bool
	summary  string
	quitting bool

	wake chan struct{}

	// Owned by the writer goroutine alone.
	shown   string // the tooltip last set, so a repeat does not touch the UI thread
	alerted bool   // which icon is up
}

var trayStatus = &trayState{wake: make(chan struct{}, 1)}

func (t *trayState) attach(tray *application.SystemTray) {
	t.mu.Lock()
	t.tray = tray
	t.mu.Unlock()
	// The tray starts with the plain icon and "Spareshelf", set in main.
	t.shown = "Spareshelf"
	go t.writer()
	t.apply()
}

// setQuitting replaces the tooltip while running jobs are being stopped, so
// a health update arriving meanwhile cannot put "backups healthy" back.
func (t *trayState) setQuitting() {
	t.mu.Lock()
	t.quitting = true
	t.mu.Unlock()
	t.apply()
}

func (t *trayState) setPaused(paused bool) {
	t.mu.Lock()
	t.paused = paused
	t.mu.Unlock()
	t.apply()
}

func (t *trayState) setHealth(healthy bool, summary string) {
	t.mu.Lock()
	t.known, t.healthy, t.summary = true, healthy, summary
	t.mu.Unlock()
	t.apply()
}

// apply asks the writer to bring the tray up to date. It never blocks: one
// waiting request covers any number made before the writer gets to it.
func (t *trayState) apply() {
	select {
	case t.wake <- struct{}{}:
	default:
	}
}

// writer is the one goroutine that touches the tray. The calls into the tray
// wait for the UI thread, so they are made outside the lock — a menu handler
// on the UI thread that wanted it would otherwise deadlock against this.
func (t *trayState) writer() {
	for range t.wake {
		t.push()
	}
}

// push sets the tray from the state as it is now. Only writer calls it.
func (t *trayState) push() {
	t.mu.Lock()
	tray := t.tray
	tip, alert := t.wantedLocked()
	t.mu.Unlock()
	if tray == nil {
		return
	}
	if tip != t.shown {
		tray.SetTooltip(tip)
		t.shown = tip
	}
	if alert != t.alerted {
		if alert {
			tray.SetIcon(alertIcon())
		} else {
			tray.SetIcon(trayIcon)
		}
		t.alerted = alert
	}
}

// wantedLocked is the tooltip and icon the state calls for. Caller holds mu.
func (t *trayState) wantedLocked() (tip string, alert bool) {
	if t.quitting {
		return "Spareshelf — stopping what is running before quitting", t.known && !t.healthy
	}
	return trayTooltip(t.paused, t.known, t.healthy, t.summary), t.known && !t.healthy
}

// trayTooltip fits Windows' 127-character tooltip limit. Where all is well, summary is what is
// worth a word all the same.
func trayTooltip(paused, known, healthy bool, summary string) string {
	tip := "Spareshelf"
	switch {
	case known && !healthy:
		tip += " — " + summary
	case known:
		tip += " — " + cmp.Or(summary, "backups healthy")
	}
	if paused {
		tip += " (schedule paused)"
	}
	if r := []rune(tip); len(r) > 127 {
		tip = string(r[:126]) + "…"
	}
	return tip
}

var (
	alertOnce sync.Once
	alertPNG  []byte
)

// alertIcon is the application icon with a red dot in its corner, drawn once
// from the embedded PNG rather than shipped as a second asset that could fall
// out of step with the first.
func alertIcon() []byte {
	alertOnce.Do(func() {
		src, err := png.Decode(bytes.NewReader(appIconPNG))
		if err != nil {
			alertPNG = trayIcon
			return
		}
		b := src.Bounds()
		img := image.NewRGBA(b)
		draw.Draw(img, b, src, b.Min, draw.Src)
		size := b.Dx()
		r := float64(size) * 0.24
		cx, cy := float64(b.Max.X)-r-1, float64(b.Max.Y)-r-1
		white := color.RGBA{255, 255, 255, 255}
		red := color.RGBA{0xd9, 0x30, 0x25, 255}
		ring := r * 1.18
		for y := b.Min.Y; y < b.Max.Y; y++ {
			for x := b.Min.X; x < b.Max.X; x++ {
				dx, dy := float64(x)+0.5-cx, float64(y)+0.5-cy
				d := dx*dx + dy*dy
				switch {
				case d <= r*r:
					img.Set(x, y, red)
				case d <= ring*ring:
					img.Set(x, y, white)
				}
			}
		}
		var buf bytes.Buffer
		if err := png.Encode(&buf, img); err != nil {
			alertPNG = trayIcon
			return
		}
		alertPNG = buf.Bytes()
	})
	return alertPNG
}

// healthSummary is the short form of a failing verdict, for the tooltip.
func healthSummary(problems int) string {
	if problems == 1 {
		return "1 folder needs attention"
	}
	return fmt.Sprintf("%d folders need attention", problems)
}
