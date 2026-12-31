// Package onlinetest makes a folder that Windows treats as one of OneDrive's, for tests: with
// real files that are only online. Nothing is online anywhere, and no network is used. Reading
// such a file fails, as it does when OneDrive isn't running.
package onlinetest

import (
	"os"
	"path/filepath"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	cldapi             = windows.NewLazySystemDLL("cldapi.dll")
	registerSyncRoot   = cldapi.NewProc("CfRegisterSyncRoot")
	unregisterSyncRoot = cldapi.NewProc("CfUnregisterSyncRoot")
	createPlaceholders = cldapi.NewProc("CfCreatePlaceholders")
	convert            = cldapi.NewProc("CfConvertToPlaceholder")
)

// registration is CF_SYNC_REGISTRATION, policies CF_SYNC_POLICIES and placeholder
// CF_PLACEHOLDER_CREATE_INFO, as cfapi.h has them.
type registration struct {
	size           uint32
	name, version  *uint16
	identity       *byte
	identityLength uint32
	file           *byte
	fileLength     uint32
	provider       windows.GUID
}

type policies struct {
	size                           uint32
	hydration, hydrationModifier   uint16
	population, populationModifier uint16
	inSync, hardLink, management   uint32
}

type placeholder struct {
	name                             *uint16
	created, accessed, written, meta int64
	attributes                       uint32
	size                             int64
	identity                         *byte
	identityLength                   uint32
	flags                            uint32
	result                           int32
	usn                              int64
}

const (
	alwaysFull  = 3 // Windows never asks for what is in a folder, or for a file
	markInSync  = 1
	noMoreInDir = 1
	isInSync    = 2
)

func check(t testing.TB, what string, hr uintptr) {
	t.Helper()
	if int32(hr) < 0 {
		t.Fatalf("%s: 0x%08x", what, uint32(hr))
	}
}

// Folder makes dir, which has to be there, a folder that a service looks after. It is an
// ordinary one again at the end of the test.
func Folder(t testing.TB, dir string) {
	t.Helper()
	if err := cldapi.Load(); err != nil {
		t.Skipf("this Windows has no files that are only online: %v", err)
	}
	at, id := windows.StringToUTF16Ptr(dir), []byte("spareshelf test")
	reg := registration{name: windows.StringToUTF16Ptr("Spareshelf test"), version: windows.StringToUTF16Ptr("1"),
		identity: &id[0], identityLength: uint32(len(id)), provider: windows.GUID{Data1: 0x6d1f2a3b, Data2: 0x1c2d, Data3: 0x4e5f}}
	reg.size = uint32(unsafe.Sizeof(reg))
	pol := policies{hydration: 2, population: alwaysFull}
	pol.size = uint32(unsafe.Sizeof(pol))
	hr, _, _ := registerSyncRoot.Call(uintptr(unsafe.Pointer(at)), uintptr(unsafe.Pointer(&reg)), uintptr(unsafe.Pointer(&pol)), 0)
	check(t, "make "+dir+" a folder like OneDrive's", hr)
	t.Cleanup(func() { _, _, _ = unregisterSyncRoot.Call(uintptr(unsafe.Pointer(at))) })
}

// File makes a file of size bytes that is only online. The folder it is in has to be one that
// Folder made, or one of FolderIn's.
func File(t testing.TB, path string, size int64) {
	t.Helper()
	place(t, path, windows.FILE_ATTRIBUTE_NORMAL, size, aDay)
}

// aDay is when what is online was last changed.
var aDay = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

// FolderIn makes a folder in one of those, as the service does.
func FolderIn(t testing.TB, path string) {
	t.Helper()
	place(t, path, windows.FILE_ATTRIBUTE_DIRECTORY, 0, aDay)
}

func place(t testing.TB, path string, attributes uint32, size int64, changed time.Time) {
	t.Helper()
	id := []byte(filepath.Base(path))
	when := windows.NsecToFiletime(changed.UnixNano())
	at := int64(when.HighDateTime)<<32 | int64(when.LowDateTime)
	p := placeholder{name: windows.StringToUTF16Ptr(filepath.Base(path)), created: at, accessed: at, written: at, meta: at,
		attributes: attributes, size: size, identity: &id[0], identityLength: uint32(len(id)), flags: noMoreInDir | isInSync}
	var done uint32
	hr, _, _ := createPlaceholders.Call(uintptr(unsafe.Pointer(windows.StringToUTF16Ptr(filepath.Dir(path)))),
		uintptr(unsafe.Pointer(&p)), 1, 0, uintptr(unsafe.Pointer(&done)))
	check(t, "make "+path+" one that is only online", hr)
	check(t, "make "+path+" one that is only online", uintptr(uint32(p.result)))
}

// Here has the service look after a file that is on this PC, and stays there.
func Here(t testing.TB, path string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	id := []byte(filepath.Base(path))
	hr, _, _ := convert.Call(f.Fd(), uintptr(unsafe.Pointer(&id[0])), uintptr(len(id)), markInSync, 0, 0)
	check(t, "have "+path+" looked after", hr)
}

// TakeOff leaves a file that is on this PC only online, with the size and date it had, as
// OneDrive does to save space. Windows does that itself only for a service that is running, so
// another is put in its place.
func TakeOff(t testing.TB, path string) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	place(t, path, windows.FILE_ATTRIBUTE_NORMAL, info.Size(), info.ModTime())
}
