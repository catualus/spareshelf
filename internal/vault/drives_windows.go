package vault

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Drives lists the drives a USB copy could go to: USB sticks, memory cards
// and external USB disks, and never a drive on the disk Windows runs from. A
// copy on the system disk is not an offline copy, whatever partition or folder
// it is in.
//
// A USB hard disk or SSD reports itself as fixed, just like a second disk
// inside the PC, so the drive type alone cannot tell them apart; the bus the
// disk hangs off can (see offered). Removable ones come first.
func Drives() []Drive {
	mask, err := windows.GetLogicalDrives()
	if err != nil {
		return nil
	}
	var removable, fixed []Drive
	for i := 0; i < 26; i++ {
		if mask&(1<<uint(i)) == 0 {
			continue
		}
		root := string(rune('A'+i)) + `:\`
		rp, _ := windows.UTF16PtrFromString(root)
		kind := windows.GetDriveType(rp)
		if kind != windows.DRIVE_REMOVABLE && kind != windows.DRIVE_FIXED {
			continue
		}
		bus, busErr := busType(root[:2])
		if !offered(kind, bus, busErr == nil) {
			continue
		}
		if OnSystemDisk(root) {
			continue
		}
		label, serial, err := VolumeOf(root)
		if err != nil {
			continue // no medium in the reader, or unreadable
		}
		d := Drive{Root: root, Label: label, Serial: serial,
			Removable: kind == windows.DRIVE_REMOVABLE, HasVault: HasUSBVault(root)}
		var free, total, totalFree uint64
		if windows.GetDiskFreeSpaceEx(rp, &free, &total, &totalFree) == nil {
			d.FreeBytes = int64(free)
		}
		if d.Removable {
			removable = append(removable, d)
		} else {
			fixed = append(fixed, d)
		}
	}
	return append(removable, fixed...)
}

// STORAGE_BUS_TYPE values that decide whether a drive is offered.
const (
	busUnknown = 0x00
	bus1394    = 0x04
	busUSB     = 0x07
	busSD      = 0x0C
	busMMC     = 0x0D
)

// offered reports whether a drive of this type, on this bus, can take a USB
// copy. known is false when Windows would not say which bus the disk is on.
//
//   - A disk on USB or FireWire is offered whatever type it reports: sticks
//     say removable, external hard disks and SSDs say fixed.
//   - Any other fixed drive is a disk inside the PC — a second SSD in a
//     laptop, say — and is not: it dies or is stolen with the PC.
//   - A removable drive on a card bus is a memory card in a built-in reader.
//   - A removable drive whose bus cannot be told is taken at its word.
//
// A removable drive on an internal disk bus (SATA, NVMe and the rest) is not
// offered: it is a disk in the PC that sets the removable bit.
//
// External disks on Thunderbolt report NVMe, the same as an internal SSD, and
// are not offered; nothing in the bus type tells the two apart.
func offered(kind uint32, bus uint32, known bool) bool {
	if known && (bus == busUSB || bus == bus1394) {
		return true
	}
	if kind != windows.DRIVE_REMOVABLE {
		return false
	}
	if !known || bus == busUnknown {
		return true
	}
	return bus == busSD || bus == busMMC
}

// Internal reports whether root is a disk inside this PC: a fixed drive that
// is not on USB or FireWire. It is the dashboard's counterpart to offered,
// which picks out the opposite. A drive whose bus cannot be told is taken at
// its fixed word. External disks on Thunderbolt count as internal, for the
// reason offered gives.
func Internal(root string) bool {
	rp, err := windows.UTF16PtrFromString(root)
	if err != nil || windows.GetDriveType(rp) != windows.DRIVE_FIXED {
		return false
	}
	bus, err := busType(root[:2])
	return err != nil || (bus != busUSB && bus != bus1394)
}

// busType is busOf, replaceable so a test can say which bus a drive is on.
var busType = busOf

// storagePropertyQuery is STORAGE_PROPERTY_QUERY asking for the device
// descriptor (StorageDeviceProperty, PropertyStandardQuery).
type storagePropertyQuery struct {
	PropertyID           uint32
	QueryType            uint32
	AdditionalParameters [4]byte
}

const (
	ioctlStorageQueryProperty = 0x2D1400
	// busTypeOffset is where BusType sits in STORAGE_DEVICE_DESCRIPTOR:
	// after Version, Size, four one-byte fields and four offsets.
	busTypeOffset = 28
)

// busOf asks which bus the disk under a volume ("E:") is on. Like diskOf it
// opens the volume with no access rights, which this query allows without
// elevation; the volume passes it down to its disk.
func busOf(letter string) (uint32, error) {
	p, err := windows.UTF16PtrFromString(`\\.\` + letter)
	if err != nil {
		return 0, err
	}
	h, err := windows.CreateFile(p, 0, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil,
		windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		return 0, err
	}
	defer windows.CloseHandle(h)
	q := storagePropertyQuery{}
	var out [512]byte
	var n uint32
	if err := windows.DeviceIoControl(h, ioctlStorageQueryProperty,
		(*byte)(unsafe.Pointer(&q)), uint32(unsafe.Sizeof(q)),
		&out[0], uint32(len(out)), &n, nil); err != nil {
		return 0, err
	}
	if n < busTypeOffset+4 {
		return 0, fmt.Errorf("the device descriptor is %d bytes, too short to hold the bus type", n)
	}
	return binary.LittleEndian.Uint32(out[busTypeOffset:]), nil
}

// VolumeOf returns the label and serial number of the volume holding path.
func VolumeOf(path string) (label, serial string, err error) {
	root := filepath.VolumeName(filepath.Clean(path)) + `\`
	rp, err := windows.UTF16PtrFromString(root)
	if err != nil {
		return "", "", err
	}
	name := make([]uint16, windows.MAX_PATH+1)
	var sn, maxLen, flags uint32
	if err := windows.GetVolumeInformation(rp, &name[0], uint32(len(name)), &sn, &maxLen, &flags, nil, 0); err != nil {
		return "", "", err
	}
	return windows.UTF16ToString(name), fmt.Sprintf("%04X-%04X", sn>>16, sn&0xffff), nil
}

func systemLetter() string {
	return strings.ToUpper(filepath.VolumeName(os.Getenv("SystemRoot")))
}

// OnSystemDisk reports whether a drive is the system volume or shares its
// physical disk.
//
// The letter alone is not enough. A subst drive is the system volume under
// another letter, which its serial number gives away; a second partition on
// the same SSD has its own serial, and only the disk's device number says it
// dies with the first.
//
// A drive whose disk cannot be told counts as the system disk. Windows does
// not answer the question for spanned or striped volumes, Storage Spaces and
// some RAID and VHD set-ups, and a second partition of the system disk among
// those used to pass as an offline stick. Leaving a drive off the list costs
// a different stick; taking it for offline costs the only offline copy.
func OnSystemDisk(root string) bool {
	on, err := systemDisk(root)
	return on || err != nil
}

// systemDisk is OnSystemDisk, saying why when it cannot tell.
func systemDisk(root string) (bool, error) {
	letter := strings.ToUpper(filepath.VolumeName(filepath.Clean(root)))
	system := systemLetter()
	if letter == "" || system == "" || letter == system {
		return true, nil
	}
	if _, a, err := VolumeOf(letter + `\`); err == nil {
		if _, b, err := VolumeOf(system + `\`); err == nil && a == b {
			return true, nil
		}
	}
	a, aerr := diskNumber(letter)
	b, berr := diskNumber(system)
	if aerr == nil && berr == nil {
		return a.DeviceType == b.DeviceType && a.DeviceNumber == b.DeviceNumber, nil
	}
	// A drive on a bus Windows cannot boot from in place — a USB stick, a
	// card — is not the disk Windows is on, whatever the disk query says.
	// Windows does not answer it for a mirrored or spanned system volume,
	// and taking that as "same disk" refused every real stick on such a PC.
	if bus, err := busType(letter); err == nil && removableBus(bus) {
		return false, nil
	}
	if aerr != nil {
		return false, fmt.Errorf("which disk %s is on: %w", letter, aerr)
	}
	return false, fmt.Errorf("which disk Windows is on: %w", berr)
}

// SameDisk reports whether two drives ("C:", "E:") are on one disk, so that both go when
// it breaks: two partitions of it, or one drive that has two letters. A drive that Windows
// cannot say the disk of is taken to have one of its own.
func SameDisk(a, b string) bool {
	if strings.EqualFold(a, b) {
		return true
	}
	an, aerr := diskNumber(a)
	bn, berr := diskNumber(b)
	if aerr == nil && berr == nil {
		return an.DeviceType == bn.DeviceType && an.DeviceNumber == bn.DeviceNumber
	}
	// A letter made with subst has no disk to ask for, but it has the serial number of the
	// drive it leads to.
	_, as, aerr := VolumeOf(a)
	_, bs, berr := VolumeOf(b)
	return aerr == nil && berr == nil && as == bs
}

// removableBus is a bus whose disks leave the PC with their owner.
func removableBus(bus uint32) bool {
	return bus == busUSB || bus == bus1394 || bus == busSD || bus == busMMC
}

// diskNumber is diskOf, replaceable so a test can make the query fail.
var diskNumber = diskOf

// storageDeviceNumber is STORAGE_DEVICE_NUMBER.
type storageDeviceNumber struct {
	DeviceType      uint32
	DeviceNumber    uint32
	PartitionNumber uint32
}

const ioctlStorageGetDeviceNumber = 0x2D1080

// diskOf asks which physical disk a volume is on. Opening the volume with no
// access rights is enough for this query and needs no elevation.
func diskOf(letter string) (storageDeviceNumber, error) {
	var dn storageDeviceNumber
	p, err := windows.UTF16PtrFromString(`\\.\` + letter)
	if err != nil {
		return dn, err
	}
	h, err := windows.CreateFile(p, 0, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil,
		windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		return dn, err
	}
	defer windows.CloseHandle(h)
	var n uint32
	err = windows.DeviceIoControl(h, ioctlStorageGetDeviceNumber, nil, 0,
		(*byte)(unsafe.Pointer(&dn)), uint32(unsafe.Sizeof(dn)), &n, nil)
	return dn, err
}

// CheckStick says why root cannot take a USB copy, or nil if it can.
func CheckStick(root string) error {
	if len(root) != 3 || root[1] != ':' || root[2] != '\\' ||
		!strings.ContainsRune("ABCDEFGHIJKLMNOPQRSTUVWXYZ", rune(strings.ToUpper(root)[0])) {
		return errors.New("pick a drive, such as E:\\")
	}
	on, err := systemDisk(root)
	if err != nil {
		return fmt.Errorf("Spareshelf cannot tell whether that drive is on the same disk as Windows, "+
			"so a copy there would not count as offline (%v) — use a USB stick", err)
	}
	if on {
		return errors.New("that drive is on the same disk as Windows — a copy there is not offline")
	}
	// The same rule as the list the page offers: a second disk inside the PC
	// is lost with it, so it is not a stick either.
	rp, err := windows.UTF16PtrFromString(root)
	if err != nil {
		return err
	}
	bus, busErr := busType(root[:2])
	if !offered(windows.GetDriveType(rp), bus, busErr == nil) {
		return errors.New("that drive is a disk inside this PC, not a USB stick — a copy there is not offline")
	}
	return nil
}
