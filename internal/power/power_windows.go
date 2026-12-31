//go:build windows

package power

import (
	"log"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	kernel32           = windows.NewLazySystemDLL("kernel32.dll")
	procCreateRequest  = kernel32.NewProc("PowerCreateRequest")
	procSetRequest     = kernel32.NewProc("PowerSetRequest")
	procClearRequest   = kernel32.NewProc("PowerClearRequest")
	powerRequestSystem = uintptr(1) // PowerRequestSystemRequired
)

// reasonContext is REASON_CONTEXT with the simple-string form of its union.
// The union is sized by its larger, detailed form — a module handle, two
// ULONGs and a pointer — which the padding stands in for.
type reasonContext struct {
	Version uint32
	Flags   uint32
	Simple  *uint16
	_       [2]uintptr
}

const (
	powerRequestContextVersion      = 0
	powerRequestContextSimpleString = 0x1
)

// acquire takes a system-required power request. A power request, unlike
// SetThreadExecutionState, belongs to a handle rather than a thread, so it
// holds however Go schedules the goroutines that took and release it.
func acquire(reason string) func() {
	s, err := windows.UTF16PtrFromString("Spareshelf: " + reason)
	if err != nil {
		return nil
	}
	rc := reasonContext{Version: powerRequestContextVersion, Flags: powerRequestContextSimpleString, Simple: s}
	h, _, callErr := procCreateRequest.Call(uintptr(unsafe.Pointer(&rc)))
	if windows.Handle(h) == windows.InvalidHandle || h == 0 {
		log.Printf("power: could not create a power request: %v", callErr)
		return nil
	}
	if ok, _, callErr := procSetRequest.Call(h, powerRequestSystem); ok == 0 {
		log.Printf("power: could not keep the machine awake: %v", callErr)
		_ = windows.CloseHandle(windows.Handle(h))
		return nil
	}
	return func() {
		_, _, _ = procClearRequest.Call(h, powerRequestSystem)
		_ = windows.CloseHandle(windows.Handle(h))
	}
}
