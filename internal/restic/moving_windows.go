package restic

import (
	"os"
	"unsafe"

	"golang.org/x/sys/windows"
)

// passed is how many bytes p has read and written until now, or 0 where that can't be told.
//
// That is exact for files and pipes. Of a connection, Windows counts what it takes to ask it for
// the data, and that has been anything between a twelfth and more than twice as much.
func passed(p *os.Process) int64 {
	var c windows.IO_COUNTERS
	_ = p.WithHandle(func(h uintptr) {
		if windows.NtQueryInformationProcess(windows.Handle(h), windows.ProcessIoCounters,
			unsafe.Pointer(&c), uint32(unsafe.Sizeof(c)), nil) != nil {
			c = windows.IO_COUNTERS{}
		}
	})
	return int64(c.ReadTransferCount + c.WriteTransferCount + c.OtherTransferCount)
}
