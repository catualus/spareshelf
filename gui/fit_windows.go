package main

import (
	"unsafe"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/w32"
)

// firstRoom is what the main screen has beside the taskbar, where the window appears first. Wails
// doesn't know its screens before it runs, and the window is made with its size.
func firstRoom() (room application.Size) {
	screen := w32.MonitorFromPoint(0, 0, w32.MONITOR_DEFAULTTOPRIMARY)
	info := w32.MONITORINFO{CbSize: uint32(unsafe.Sizeof(w32.MONITORINFO{}))}
	var across, down w32.UINT
	if !w32.GetMonitorInfo(screen, &info) ||
		w32.GetDPIForMonitor(screen, w32.MDT_EFFECTIVE_DPI, &across, &down) != 0 || across == 0 {
		return room
	}
	const unscaled = 96
	room.Width = int(info.RcWork.Right-info.RcWork.Left) * unscaled / int(across)
	room.Height = int(info.RcWork.Bottom-info.RcWork.Top) * unscaled / int(across)
	return room
}
