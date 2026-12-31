//go:build !windows

package vault

import "errors"

// Drives is Windows-only; Spareshelf runs nowhere else.
func Drives() []Drive { return nil }

// VolumeOf is Windows-only.
func VolumeOf(path string) (label, serial string, err error) {
	return "", "", errors.New("not supported on this platform")
}

// OnSystemDisk is Windows-only.
func OnSystemDisk(root string) bool { return true }

// SameDisk is Windows-only.
func SameDisk(a, b string) bool { return a == b }

// Internal is Windows-only.
func Internal(root string) bool { return false }

// CheckStick is Windows-only.
func CheckStick(root string) error { return errors.New("not supported on this platform") }
