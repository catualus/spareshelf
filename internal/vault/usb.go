package vault

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/restic"
)

// USBFolder is the one folder a USB copy adds to a stick. Nothing else on the
// stick is touched, so it stays usable for anything else.
const USBFolder = "Spareshelf Keys"

// folderBefore is what it is called on a stick from the time when Spareshelf was FileSync.
const folderBefore = "FileSync Keys"

// FolderOn is what the folder on a stick is called. One that is there already is used on by the
// name it has: beside a second one it would get no more copies, and nobody would know which of
// the two to go by when the keys are needed.
func FolderOn(root string) string {
	if _, err := os.Stat(filepath.Join(root, USBFolder)); err == nil {
		return USBFolder
	}
	if _, err := os.Stat(filepath.Join(root, folderBefore)); err == nil {
		return folderBefore
	}
	return USBFolder
}

// pageName is the page beside the copy that says how to get everything out of it again.
const pageName = "HOW TO RESTORE.txt"

// Drive is a drive a USB copy could go to.
type Drive struct {
	Root      string `json:"root"` // "E:\"
	Label     string `json:"label"`
	Serial    string `json:"serial"`
	Removable bool   `json:"removable"`
	FreeBytes int64  `json:"freeBytes"`
	// HasVault is set when the drive already holds a USB copy.
	HasVault bool `json:"hasVault"`
}

// Name is how a drive is shown: "KINGSTON (E:)".
func (d Drive) Name() string {
	letter := filepath.VolumeName(d.Root)
	if d.Label == "" {
		return "USB drive (" + letter + ")"
	}
	return d.Label + " (" + letter + ")"
}

// USBRepo is where the repository lives on a stick.
func USBRepo(root string) string { return filepath.Join(root, FolderOn(root), "vault") }

// HasUSBVault reports whether root holds a USB copy.
func HasUSBVault(root string) bool {
	_, err := os.Stat(filepath.Join(USBRepo(root), "config"))
	return err == nil
}

// Openers is the names of the files that the vault on a stick is opened with. No other vault
// has one of the same name, and they stay when backups in it are written anew.
func Openers(root string) (names []string) {
	all, _ := os.ReadDir(filepath.Join(USBRepo(root), "keys"))
	for _, f := range all {
		names = append(names, f.Name())
	}
	return names
}

// CopyFault is what is wrong with the copy on a stick that rec is the record of, as far as its
// files tell without a password: config.FaultGone where there is none, or the vault is another
// one by now, config.FaultDamaged where a file is missing that restic opens the rest with, and
// "" for any other, also for one that Windows does not get at.
func CopyFault(root string, rec config.KeyCopy) (fault string) {
	has := func(folder string) bool {
		all, err := os.ReadDir(filepath.Join(USBRepo(root), folder))
		return len(all) > 0 || err != nil && !errors.Is(err, fs.ErrNotExist)
	}
	_, err := os.Stat(filepath.Join(USBRepo(root), "config"))
	switch shut := errors.Is(err, fs.ErrNotExist); {
	case shut && (has("keys") || has("snapshots")):
		fault = config.FaultDamaged
	case !has("snapshots") || rec.Elsewhere(Openers(root)):
		fault = config.FaultGone
	case !has("keys"):
		fault = config.FaultDamaged
	}
	if _, err := os.Stat(root); err != nil {
		return "" // pulled out meanwhile
	}
	return fault
}

// CopyThere reports whether the stick has the copy that is recorded under that snapshot.
func CopyThere(root, snapshot string) bool {
	info, err := os.Stat(filepath.Join(USBRepo(root), "snapshots", snapshot))
	return err == nil && info.Mode().IsRegular()
}

// PrepareUSB puts restic.exe on the stick, so that its copy can be opened on a PC
// without Spareshelf.
func PrepareUSB(root, resticBinary string) error {
	dir := filepath.Join(root, FolderOn(root))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create %s: %w", dir, err)
	}
	from, err := os.Stat(resticBinary)
	if err != nil {
		return err
	}
	// The same size is taken for the same program. Copying 25 MB to a slow stick is the
	// difference between seconds and a minute every time.
	to := filepath.Join(dir, "restic.exe")
	if there, err := os.Stat(to); err == nil && there.Size() == from.Size() {
		return nil
	}
	in, err := os.Open(resticBinary)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := replace(to, in); err != nil {
		return fmt.Errorf("copy restic.exe to the stick: %w", err)
	}
	return nil
}

// WritePage writes the page beside a stick's copy. Everything on it comes from what the stick
// has, so it is written after a copy is checked: written before, it had keys on it that were not
// on this PC and so not on the stick, and the date of a copy that failed.
func WritePage(ctx context.Context, repo *restic.Repo, root string, items []config.KeyItem) error {
	snaps, err := tagged(ctx, repo)
	if err != nil {
		return err
	}
	if err := replace(filepath.Join(root, FolderOn(root), pageName), bytes.NewReader(page(repo, snaps, items))); err != nil {
		return fmt.Errorf("the copy is on the stick, but not the page on how to restore it: %w", err)
	}
	return nil
}

// replace writes a file on the stick. One that is pulled out meanwhile keeps the file it had.
func replace(path string, from io.Reader) (err error) {
	part := path + ".partial"
	out, err := os.Create(part)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			os.Remove(part)
		}
	}()
	if _, err = io.Copy(out, from); err == nil {
		err = out.Sync()
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Rename(part, path)
}

// page says what a stick holds and how to get it back. It names the keys, never what any of
// them says.
//
// Every command has the ID of a copy in it. "latest" is whichever PC copied last, where
// several copy to one stick, and an old key is not in the latest at all.
func page(repo *restic.Repo, snaps []restic.Snapshot, items []config.KeyItem) []byte {
	var b bytes.Buffer
	w := func(lines ...string) {
		for _, l := range lines {
			b.WriteString(l + "\r\n")
		}
	}
	id := func(s restic.Snapshot) string { return s.ID[:min(8, len(s.ID))] }
	made := func(s restic.Snapshot) string {
		when := "made on " + s.Time.Local().Format("2 Jan 2006, 15:04")
		if len(latest(snaps)) > 1 {
			when += " by " + s.Hostname
		}
		return when
	}

	w("Spareshelf Keys",
		"=============",
		"",
		"This folder holds encrypted copies that Spareshelf made. Nothing in it can be",
		"read without the vault password, and that password is not stored here or on",
		"the PC.",
		"",
		"What is in it")
	var keys []restic.Snapshot
	held := holding(repo, with(snaps, TagKeys))
	for _, h := range held {
		if !slices.ContainsFunc(keys, func(s restic.Snapshot) bool { return s.ID == h.Snapshot.ID }) {
			keys = append(keys, h.Snapshot)
		}
	}
	for _, s := range keys {
		w("  Keys, " + made(s) + ": copy " + id(s))
		for _, h := range held {
			if h.Snapshot.ID != s.ID {
				continue
			}
			name := ""
			for _, it := range items {
				if strings.EqualFold(filepath.Clean(it.Path), h.At) {
					name = it.Name + ": "
				}
			}
			w("    - " + name + h.Root)
		}
	}
	passwords, settings := latest(with(snaps, TagPasswords)), latest(with(snaps, TagSettings))
	for _, s := range passwords {
		w("  The passwords of the storage, " + made(s) + ": copy " + id(s))
	}
	for _, s := range settings {
		w("  Spareshelf's settings, " + made(s) + ": copy " + id(s))
	}
	if len(settings) > 0 {
		w("  (The settings are the storage, folders and keys, and where each one is.",
			"  There are no passwords in them.)")
	}

	w("",
		"On a new PC",
		"  Plug this stick in before anything is backed up there and open Spareshelf:",
		"  Home offers to set the PC up from it, in one step.",
		"  By hand, start with the keys. Storage that is signed in to with an SSH",
		"  key, and the online key vault, open only once that key is back. A key",
		"  from another user's folder (C:\\Users\\<old name>\\...) goes back into your",
		"  own when that user does not exist on the new PC.",
		"",
		"With Spareshelf",
		"  1. Open Spareshelf and go to Keys.",
		"  2. Click Restore, pick this drive and type the vault password.",
		"  3. Pick what to put back. Each key goes back where it came from.",
		"",
		"Without Spareshelf",
		"  Open PowerShell in this folder. restic asks for the vault password each",
		"  time.")
	if len(keys) > 0 {
		w("",
			"  The keys. Those of each copy get a folder of their own:")
		for _, s := range keys {
			w("    .\\restic.exe -r .\\vault restore " + id(s) + " --target \"$HOME\\Restored-keys\\" + id(s) + "\"")
		}
		w("  An error about the time or the permissions of C:\\Users does not matter.",
			"  They come with the permissions of the PC they are from. This lets you",
			"  open them:",
			"    icacls \"$HOME\\Restored-keys\" /reset /T /C /Q",
			"  Then put each one where it belongs. In Restored-keys, C:\\Keys is C\\Keys",
			"  in the folder of its copy. Delete Restored-keys when you are done: what is",
			"  in it can be read without the vault password.")
	}
	for _, f := range []struct {
		what, name string
		of         []restic.Snapshot
	}{
		{"The passwords of the storage:", PasswordsFile, passwords},
		{"Spareshelf's settings:", SettingsFile, settings},
	} {
		if len(f.of) == 0 {
			continue
		}
		w("", "  "+f.what)
		for _, s := range f.of {
			name := f.name
			if len(s.Paths) == 1 { // it had another one in copies from before
				name = filepath.Base(filepath.FromSlash(s.Paths[0]))
			}
			w("    .\\restic.exe -r .\\vault dump " + id(s) + " \"/" + name + "\"")
		}
	}
	w("",
		"Keep this stick somewhere safe, apart from where the vault password is",
		"written down.")
	return b.Bytes()
}
