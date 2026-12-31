package storage

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/catualus/spareshelf/internal/config"
	"github.com/catualus/spareshelf/internal/restic"
	"github.com/catualus/spareshelf/internal/vault"
)

// OwnFolder is the folder Spareshelf puts a repository in when what was picked has
// other things in it.
const OwnFolder = "Spareshelf backups"

// ownBefore is what it is called where that was done while Spareshelf was called FileSync.
const ownBefore = "FileSync backups"

// Picked is the folder that somebody picks to get to a repository in folder. place finds one of
// Spareshelf's own in it by itself.
func Picked(folder string) string {
	return strings.TrimSuffix(strings.TrimSuffix(folder, `\`+OwnFolder), `\`+ownBefore)
}

func (d Draft) folder() (config.Repo, error) {
	path := strings.Trim(strings.TrimSpace(d.Path), `"`)
	if path == "" {
		return config.Repo{}, wrong("path", "Pick a folder or a drive to keep the backups in.")
	}
	if len(path) == 2 && path[1] == ':' {
		path += `\` // "E:" is whatever folder a program was last in on E:
	}
	path = filepath.Clean(filepath.FromSlash(path))
	if !filepath.IsAbs(path) {
		return config.Repo{}, wrong("path", `Write the folder out in full, such as E:\Backups or \\nas\backups.`)
	}
	if server, ok := strings.CutPrefix(path, `\\`); ok {
		path = strings.TrimSuffix(path, `\`) // the whole of a share, which Clean leaves as it was typed
		if !strings.Contains(strings.TrimSuffix(server, `\`), `\`) {
			return config.Repo{}, wrong("path", `Add the name of the shared folder, such as %s\backups.`, path)
		}
	}
	if err := reach(path); err != nil {
		return config.Repo{}, err
	}
	letter := strings.ToUpper(filepath.VolumeName(path))
	if len(letter) == 2 && onNetwork(letter) {
		// Where the letter leads. It is set in Explorer, for one person and
		// often until the next restart, and gone it would be a drive that is
		// not plugged in.
		if to := restic.FinalPath(letter + `\`); strings.HasPrefix(to, `\\`) {
			path, letter = filepath.Join(to, path[len(letter):]), ""
		}
	}
	at, err := place(path)
	if err != nil {
		return config.Repo{}, err
	}
	r := config.Repo{URL: at}
	if len(letter) != 2 || letter == systemLetter() {
		return r, nil // the disk Windows is on keeps its letter
	}
	// One that a RAID or a virtual machine made up may have no number to know
	// it by.
	if label, serial := volumeAt(letter); serial != "" && serial != "0000-0000" {
		r.Drive = &config.Volume{Serial: serial, Label: label}
	}
	return r, nil
}

func systemLetter() string { return strings.ToUpper(filepath.VolumeName(os.Getenv("SystemRoot"))) }

// reachWithin is how long another computer in the network has to answer.
// Windows itself waits a good deal longer for one that is switched off.
const reachWithin = 20 * time.Second

// reach says why the drive or the shared folder that path is in cannot be used.
func reach(path string) error {
	root := filepath.VolumeName(path) + `\`
	answer := make(chan error, 1)
	go func() {
		_, err := os.Stat(root)
		answer <- err
	}()
	var err error
	select {
	case err = <-answer:
	case <-time.After(reachWithin):
		return wrong("path", "%s gave no answer. Check that it is on and in the same network.", strings.TrimSuffix(root, `\`))
	}
	if err == nil {
		return nil
	}
	where := strings.TrimSuffix(root, `\`)
	switch {
	case strings.HasPrefix(root, `\\`):
		return wrong("path", "%s", shareTrouble(where, err))
	case errors.Is(err, fs.ErrNotExist):
		return wrong("path", "There is no drive %s right now. If it is a USB drive, plug it in.", where)
	}
	return wrong("path", "Drive %s could not be opened: %v.", where, plainly(err))
}

// plainly is an error without the name of the Windows call it came from and
// the full stop Windows ends some of its own with.
func plainly(err error) string {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		err = pe.Err
	}
	return strings.TrimSuffix(strings.TrimSpace(err.Error()), ".")
}

// place is which folder a repository goes into when path is what was picked:
// path itself when a repository is there already or nothing at all is, and
// otherwise a folder of its own inside it.
//
// restic makes its folders wherever it is told to, among whatever else is
// there. On a USB drive picked as a whole, "data", "index" and "keys" would lie
// between the photos, and tidying those away would take every backup along.
func place(path string) (string, error) {
	if IsRepository(path) {
		return path, nil
	}
	// Inside another's own folders it would be in the way of both.
	for up := filepath.Dir(path); ; up = filepath.Dir(up) {
		if IsRepository(up) {
			return "", wrong("path", "That is inside backups that are there already. Pick %s to add those, or a "+
				"folder somewhere else.", up)
		}
		if up == filepath.Dir(up) {
			break
		}
	}
	free, err := vacant(path)
	switch root := filepath.VolumeName(path); {
	case errors.Is(err, errAFile):
		return "", wrong("path", "%s is a file. Pick the folder or the drive to keep the backups in.", path)
	case err != nil:
		return "", wrong("path", "%s could not be opened: %v.", path, plainly(err))
	case free && strings.TrimSuffix(path, `\`) != root:
		return path, nil // though not a whole drive, which will not stay empty
	}
	numbered := func(name string, n int) string {
		if n > 1 {
			name = fmt.Sprintf("%s %d", name, n)
		}
		return filepath.Join(path, name)
	}
	// Whoever adds storage again that they had before picks the same folder as then.
	for n := 1; n < 100; n++ {
		own := numbered(ownBefore, n)
		if _, err := os.Stat(own); err != nil {
			break
		}
		if free, _ := vacant(own); free || IsRepository(own) {
			return own, nil
		}
	}
	for n := 1; ; n++ {
		own := numbered(OwnFolder, n)
		if free, _ := vacant(own); free || IsRepository(own) {
			return own, nil
		}
		if n == 100 {
			return "", wrong("path", "%s has no room for a folder of Spareshelf's own. Pick another one.", path)
		}
	}
}

var errAFile = errors.New("it is a file")

// vacant reports whether nothing is at path yet, or only an empty folder. restic
// makes the folder. One that somebody was given has a note in it that says so.
func vacant(path string) (bool, error) {
	info, err := os.Stat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return true, nil
	case err != nil:
		return false, err
	case !info.IsDir():
		return false, errAFile
	}
	entries, err := os.ReadDir(path)
	other := slices.ContainsFunc(entries, func(e fs.DirEntry) bool { return e.Name() != TermsFile })
	return err == nil && !other, err
}

// IsRepository reports whether a folder holds a restic repository.
func IsRepository(folder string) bool {
	config, err := os.Stat(filepath.Join(folder, "config"))
	if err != nil || !config.Mode().IsRegular() {
		return false
	}
	keys, err := os.Stat(filepath.Join(folder, "keys"))
	return err == nil && keys.IsDir()
}

// writable says why Spareshelf cannot write in a folder, or in the nearest one
// above it that is there. It leaves nothing behind.
func writable(folder string) error {
	for {
		if _, err := os.Stat(folder); err == nil {
			break
		}
		parent := filepath.Dir(folder)
		if parent == folder {
			return wrong("path", "%s is not there.", folder)
		}
		folder = parent
	}
	// A folder and not a file, because that is what restic starts with, and at
	// the top of Windows' own drive only folders may be made.
	made, err := os.MkdirTemp(folder, ".spareshelf-")
	if err != nil {
		return wrong("path", "Spareshelf cannot write in %s: %v.", folder, plainly(err))
	}
	return os.Remove(made)
}

// WithWindows reports whether a folder is on the disk that Windows is on, and
// so on the one that most of what is backed up is on as well.
func WithWindows(folder string) bool {
	letter := filepath.VolumeName(folder)
	return len(letter) == 2 && !onNetwork(letter) && vault.OnSystemDisk(letter+`\`)
}

// cautions are what to know about keeping backups in a folder, when it is one
// that does not protect from much.
func cautions(folder string) []string {
	letter := filepath.VolumeName(folder)
	if len(letter) != 2 {
		return nil
	}
	var out []string
	switch {
	case WithWindows(folder):
		out = append(out, "This is on the same disk as Windows. It brings back a file you delete or overwrite, but if "+
			"that disk breaks, the backups go with it.")
	case vault.Internal(letter + `\`):
		out = append(out, "This is a disk inside this PC. It survives the disk with Windows on it breaking, but not the "+
			"PC being stolen or damaged.")
	}
	if InOneDrive(folder) {
		out = append(out, "OneDrive looks after this folder. It uploads every backup, and may take files off "+
			"this PC to save space, which Spareshelf then has to wait for. A folder outside OneDrive works better.")
	}
	return out
}

// InOneDrive reports whether what is at path is in OneDrive as well.
func InOneDrive(path string) bool {
	return slices.ContainsFunc([]string{"OneDrive", "OneDriveConsumer", "OneDriveCommercial"}, func(env string) bool {
		synced := os.Getenv(env)
		return synced != "" && config.Covers(synced, path)
	})
}
