package vault

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

// A copy on the disk Windows runs from is not offline, however it is reached.
func TestTheSystemDiskIsNeverAStick(t *testing.T) {
	system := filepath.VolumeName(os.Getenv("SystemRoot")) + `\`
	if !OnSystemDisk(system) {
		t.Errorf("%s is not recognised as the system disk", system)
	}
	if err := CheckStick(system); err == nil {
		t.Errorf("%s was accepted as a stick", system)
	}
	if err := CheckStick(filepath.Join(system, "Users")); err == nil {
		t.Error("a folder was accepted as a stick")
	}
	for _, d := range Drives() {
		if OnSystemDisk(d.Root) {
			t.Errorf("Drives offered %s, which is on the system disk", d.Root)
		}
	}
}

// A drive whose disk Windows will not name — a spanned volume, Storage
// Spaces — is not taken for offline. It used to be: a failed query read as
// "not the system disk", and a second partition of it passed as a stick.
func TestADriveOnAnUnknownDiskIsNotAStick(t *testing.T) {
	system := strings.ToUpper(filepath.VolumeName(os.Getenv("SystemRoot")))
	// A letter with no drive behind it, so nothing real is looked at: its
	// serial cannot be read, and the disk query is the one answer left.
	var root string
	for c := 'Z'; c > 'D'; c-- {
		r := string(c) + `:\`
		if string(c)+":" == system {
			continue
		}
		if _, err := os.Stat(r); err != nil {
			root = r
			break
		}
	}
	if root == "" {
		t.Skip("every drive letter is in use")
	}
	defer func() { diskNumber = diskOf }()

	diskNumber = func(letter string) (storageDeviceNumber, error) {
		if letter == system {
			return storageDeviceNumber{DeviceType: 7, DeviceNumber: 0}, nil
		}
		return storageDeviceNumber{}, errors.New("the request is not supported")
	}
	if !OnSystemDisk(root) {
		t.Errorf("%s, whose disk could not be told, counts as off the system disk", root)
	}
	if err := CheckStick(root); err == nil || !strings.Contains(err.Error(), "cannot tell") {
		t.Errorf("CheckStick on a disk it cannot tell: %v", err)
	}

	// A drive on USB is not the system disk, even when Windows cannot say
	// which disk it is on itself: a mirrored C: does not answer.
	defer func() { busType = busOf }()
	busType = func(string) (uint32, error) { return busUSB, nil }
	diskNumber = func(letter string) (storageDeviceNumber, error) {
		if letter == system {
			return storageDeviceNumber{}, errors.New("the request is not supported")
		}
		return storageDeviceNumber{DeviceType: 7, DeviceNumber: 3}, nil
	}
	if OnSystemDisk(root) {
		t.Errorf("%s, on USB, counts as the system disk because the system's disk could not be told", root)
	}
	busType = busOf

	// And when the query answers, a different disk is still a stick.
	diskNumber = func(letter string) (storageDeviceNumber, error) {
		if letter == system {
			return storageDeviceNumber{DeviceType: 7, DeviceNumber: 0}, nil
		}
		return storageDeviceNumber{DeviceType: 7, DeviceNumber: 3}, nil
	}
	if OnSystemDisk(root) {
		t.Errorf("%s, on another disk, counts as the system disk", root)
	}
}

// A second partition has a letter and a serial number of its own, and dies with the first.
// Only the number of the disk says so, and where Windows does not give one, nothing does.
func TestTwoDrivesCanBeOneDisk(t *testing.T) {
	defer func() { diskNumber = diskOf }()
	system := strings.ToUpper(filepath.VolumeName(os.Getenv("SystemRoot")))
	free := freeLetter(t, system)[:2]
	// Disks and CD drives are both counted from 0.
	const disk, cd = 7, 2
	disks := map[string]storageDeviceNumber{"P:": {DeviceType: disk}, "Q:": {DeviceType: disk},
		"R:": {DeviceType: disk, DeviceNumber: 1}, "S:": {DeviceType: cd}}
	diskNumber = func(letter string) (storageDeviceNumber, error) {
		if n, ok := disks[letter]; ok {
			return n, nil
		}
		return storageDeviceNumber{}, errors.New("the request is not supported")
	}
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"P:", "p:", true}, {"P:", "Q:", true}, {"Q:", "P:", true}, {"P:", "R:", false}, {"P:", "S:", false},
		{system, free, false}, {free, "P:", false},
		{system, system + `\`, true}, // one drive by two names, as a letter made with subst gives it
	} {
		if got := SameDisk(c.a, c.b); got != c.want {
			t.Errorf("SameDisk(%s, %s) = %v, want %v", c.a, c.b, got, c.want)
		}
	}
}

// Which drives are offered for a USB copy, by drive type and bus. A second
// SSD in a laptop says fixed, as a USB disk does; only the bus tells them apart.
func TestOnlyDrivesThatLeaveWithTheirOwnerAreOffered(t *testing.T) {
	const (
		removable = windows.DRIVE_REMOVABLE
		fixed     = windows.DRIVE_FIXED
		busATA    = 0x03
		busRAID   = 0x08
		busSATA   = 0x0B
		busNVMe   = 0x11
		busVirt   = 0x0E
	)
	for _, c := range []struct {
		name  string
		kind  uint32
		bus   uint32
		known bool
		want  bool
	}{
		{"USB stick", removable, busUSB, true, true},
		{"USB hard disk, which says fixed", fixed, busUSB, true, true},
		{"FireWire disk", fixed, bus1394, true, true},
		{"SD card in a built-in reader", removable, busSD, true, true},
		{"MMC card", removable, busMMC, true, true},
		{"removable drive whose bus cannot be told", removable, 0, false, true},
		{"removable drive on an unknown bus", removable, busUnknown, true, true},
		{"second internal NVMe SSD", fixed, busNVMe, true, false},
		{"second internal SATA disk", fixed, busSATA, true, false},
		{"internal ATA disk", fixed, busATA, true, false},
		{"internal RAID volume", fixed, busRAID, true, false},
		{"internal eMMC storage", fixed, busMMC, true, false},
		{"mounted VHD", fixed, busVirt, true, false},
		{"fixed drive whose bus cannot be told", fixed, 0, false, false},
		{"internal disk that sets the removable bit", removable, busSATA, true, false},
	} {
		if got := offered(c.kind, c.bus, c.known); got != c.want {
			t.Errorf("%s: offered = %v, want %v", c.name, got, c.want)
		}
	}
}

// CheckStick holds the same line as the list: a drive off the system disk but
// inside the PC is refused, a USB disk on another disk is not.
func TestCheckStickRefusesADiskInsideThePC(t *testing.T) {
	system := strings.ToUpper(filepath.VolumeName(os.Getenv("SystemRoot")))
	root := freeLetter(t, system)
	defer func() { diskNumber, busType = diskOf, busOf }()
	diskNumber = func(letter string) (storageDeviceNumber, error) {
		if letter == system {
			return storageDeviceNumber{DeviceType: 7, DeviceNumber: 0}, nil
		}
		return storageDeviceNumber{DeviceType: 7, DeviceNumber: 1}, nil
	}

	busType = func(string) (uint32, error) { return 0x11, nil } // NVMe
	if err := CheckStick(root); err == nil || !strings.Contains(err.Error(), "inside this PC") {
		t.Errorf("CheckStick on a second internal SSD: %v", err)
	}
	busType = func(string) (uint32, error) { return busUSB, nil }
	if err := CheckStick(root); err != nil {
		t.Errorf("CheckStick on a USB disk: %v", err)
	}
	busType = func(string) (uint32, error) { return 0, errors.New("the request is not supported") }
	if err := CheckStick(root); err == nil {
		t.Error("CheckStick took a fixed drive whose bus it could not tell")
	}
}

// The bus query answers for the disk Windows runs from, which is never USB on
// a PC that boots normally. Without an answer here, every USB disk would be
// left off the list.
func TestTheSystemDiskHasABus(t *testing.T) {
	system := filepath.VolumeName(os.Getenv("SystemRoot"))
	bus, err := busOf(system)
	if err != nil {
		t.Fatalf("which bus %s is on: %v", system, err)
	}
	t.Logf("%s is on bus type %#x", system, bus)
	for _, d := range Drives() {
		b, err := busOf(d.Root[:2])
		t.Logf("offered %s (removable %v): bus %#x, %v", d.Root, d.Removable, b, err)
	}
}

// freeLetter is a drive letter with nothing behind it, so nothing real is
// looked at.
func freeLetter(t *testing.T, system string) string {
	t.Helper()
	for c := 'Z'; c > 'D'; c-- {
		r := string(c) + `:\`
		if string(c)+":" == system {
			continue
		}
		if _, err := os.Stat(r); err != nil {
			return r
		}
	}
	t.Skip("every drive letter is in use")
	return ""
}
