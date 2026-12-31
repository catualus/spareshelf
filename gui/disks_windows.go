package main

import (
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/storage"
	"github.com/catualus/spareshelf/internal/vault"
)

// LocalDisk is one drive's space, as the dashboard shows it.
type LocalDisk struct {
	Root       string `json:"root"` // "C:\"
	Name       string `json:"name"` // "Windows (C:)"
	FreeBytes  int64  `json:"freeBytes"`
	TotalBytes int64  `json:"totalBytes"`
	// System is the drive Windows runs from.
	System bool `json:"system"`
	// External is a USB or FireWire disk, shown only because a source is on
	// it.
	External bool `json:"external"`
	// Sources is how many sources are backed up from this drive.
	Sources int `json:"sources"`
}

// localDisks is every drive whose space the user would count as theirs: each
// drive inside the PC, partitions included, and an external one only while a
// source is backed up from it.
//
// Not the system drive alone: on a PC with a second disk that would say how full
// C: is while half the space is elsewhere. Network drives are left out: their
// space is someone else's.
func localDisks(cfg *config.Config) []LocalDisk {
	mask, err := windows.GetLogicalDrives()
	if err != nil {
		return nil
	}

	// Sources counted once per drive, however many of their folders are on
	// it. An archived source's files are not on the disk any more, and of one that
	// is switched off nothing is backed up: its files may be gone too.
	onDrive := map[string]int{}
	for _, s := range cfg.Sources {
		if !s.Backupable() {
			continue
		}
		seen := map[string]bool{}
		for _, p := range s.Paths {
			v := strings.ToUpper(filepath.VolumeName(p))
			if v != "" && !seen[v] {
				seen[v] = true
				onDrive[v]++
			}
		}
	}

	sys := strings.ToUpper(filepath.VolumeName(systemDrive()))
	var out []LocalDisk
	for i := 0; i < 26; i++ {
		if mask&(1<<uint(i)) == 0 {
			continue
		}
		letter := string(rune('A'+i)) + ":"
		root := letter + `\`
		rp, _ := windows.UTF16PtrFromString(root)
		kind := windows.GetDriveType(rp)
		if kind != windows.DRIVE_FIXED && kind != windows.DRIVE_REMOVABLE {
			continue
		}
		internal := vault.Internal(root)
		if !internal && onDrive[letter] == 0 {
			continue
		}
		free, total := storage.Space(root)
		if total == 0 {
			continue // a card reader with no card in it
		}
		label, _, _ := vault.VolumeOf(root)
		if label == "" {
			label = "Local disk"
		}
		d := LocalDisk{Root: root, Name: label + " (" + letter + ")", FreeBytes: free, TotalBytes: total,
			System: letter == sys, External: !internal, Sources: onDrive[letter]}
		// The system drive first: it is the one that stops Windows when full.
		if d.System {
			out = append([]LocalDisk{d}, out...)
		} else {
			out = append(out, d)
		}
	}
	return out
}
