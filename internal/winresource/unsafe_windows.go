//go:build windows

package winresource

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

func unsafePtr(b []byte) unsafe.Pointer                      { return unsafe.Pointer(&b[0]) }
func unsafePtr2(p **windows.VS_FIXEDFILEINFO) unsafe.Pointer { return unsafe.Pointer(p) }
