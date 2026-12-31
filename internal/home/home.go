// Package home is where Spareshelf keeps its things on this PC: the settings and the record of
// every run in the roaming profile, the passwords, the log and the rest in the local one.
//
// Until version 0.7.0 it was called FileSync, and so were both folders. TakeOver gives them the
// new name. For as long as that can't be done they are used by the old one: where the settings
// are not found nothing is backed up, and where the passwords are not, nothing opens.
package home

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

const (
	name = "Spareshelf"
	// before is what the program was called.
	before = "FileSync"

	logName, logBefore = "spareshelf.log", "filesync.log"
)

// Roaming is a path in the folder that goes along with the account.
func Roaming(elem ...string) (string, error) { return at("APPDATA", elem) }

// Local is a path in the folder that is of this PC alone.
func Local(elem ...string) (string, error) { return at("LOCALAPPDATA", elem) }

// Log is where the log is. In a folder that still has its old name it has that too: a setup asks
// FileSync to quit before the folders are taken over, and a second log from that would be in the
// way of the first one then.
func Log() (string, error) {
	dir, err := Local("logs")
	if err != nil {
		return "", err
	}
	if filepath.Base(filepath.Dir(dir)) == before {
		return filepath.Join(dir, logBefore), nil
	}
	return filepath.Join(dir, logName), nil
}

// Renamed is where each of the two folders was, and where it is, for those that have been taken
// over. It goes by what there is, whenever that was done.
func Renamed() (pairs [][2]string) {
	for _, variable := range []string{"APPDATA", "LOCALAPPDATA"} {
		base := os.Getenv(variable)
		if base == "" {
			continue
		}
		was, is := filepath.Join(base, before), filepath.Join(base, name)
		if _, err := os.Lstat(was); errors.Is(err, fs.ErrNotExist) && isFolder(is) {
			pairs = append(pairs, [2]string{was, is})
		}
	}
	return pairs
}

func at(variable string, elem []string) (string, error) {
	base := os.Getenv(variable)
	if base == "" {
		return "", fmt.Errorf("%s is not set", variable)
	}
	dir := filepath.Join(base, name)
	if old := filepath.Join(base, before); !isFolder(dir) && isOurs(old) {
		dir = old
	}
	return filepath.Join(append([]string{dir}, elem...)...), nil
}

// isOurs reports whether a folder by the name from before is from this program. Another one may
// keep its own under so plain a name, and would find its settings gone. The setup goes by the same
// when it is removed (spareshelf.iss).
func isOurs(dir string) bool {
	if passwords, _ := filepath.Glob(filepath.Join(dir, "secrets", "*.dpapi")); len(passwords) > 0 {
		return true
	}
	for _, p := range []string{logBefore, logBefore + ".1"} {
		if _, err := os.Stat(filepath.Join(dir, "logs", p)); err == nil {
			return true
		}
	}
	settings, err := os.ReadFile(filepath.Join(dir, "config.json"))
	if err != nil {
		return !errors.Is(err, fs.ErrNotExist) // for whoever uses them to say so
	}
	// Damaged ones are not to be taken for none either.
	_, err = os.Stat(filepath.Join(dir, "history.jsonl"))
	return err == nil || bytes.Contains(settings, []byte(`"repos"`)) && bytes.Contains(settings, []byte(`"sources"`))
}

func isFolder(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.IsDir()
}

// patience is for how long a folder may still be in use. A program that has only just ended, or
// a virus scanner that looks at it, lets go of a file a moment later.
var patience = 2 * time.Second

// TakeOver gives the folders from before the new name, and says which. A folder is renamed and
// never copied: that is done in one step or not at all, however large it is, and there are no
// second passwords and settings afterwards that nobody looks after.
//
// It must not run while a FileSync does. One from before it could be asked whether it runs has
// its log open in the local folder, and Windows then refuses. So that one goes first, and the
// settings stay with a FileSync that is still at work.
func TakeOver() (did []string, err error) {
	local, roaming := os.Getenv("LOCALAPPDATA"), os.Getenv("APPDATA")
	if local == "" || roaming == "" {
		return nil, errors.New("LOCALAPPDATA or APPDATA is not set")
	}
	for _, base := range []string{local, roaming} {
		from, to := filepath.Join(base, before), filepath.Join(base, name)
		if !isOurs(from) {
			continue
		}
		moved, err := rename(from, to, patience)
		if err != nil {
			return did, fmt.Errorf("it goes on being used by its old name: %w", err)
		}
		if moved {
			did = append(did, to)
		}
		if base != local {
			// What the window remembers, such as which page was open. WebView2 names it after the program.
			_, _ = rename(filepath.Join(roaming, before+".exe"), filepath.Join(roaming, name+".exe"), patience)
			continue
		}
		logs := filepath.Join(to, "logs")
		for _, end := range []string{"", ".1"} {
			_, _ = rename(filepath.Join(logs, logBefore+end), filepath.Join(logs, logName+end), patience)
		}
	}
	return did, nil
}

// rename has what is at from be at to from now on, unless there is something already.
func rename(from, to string, patience time.Duration) (bool, error) {
	if _, err := os.Lstat(from); errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if isFolder(to) {
		_ = os.Remove(to) // only an empty one goes, which nobody misses
	}
	if _, err := os.Lstat(to); !errors.Is(err, fs.ErrNotExist) {
		return false, err
	}
	for until := time.Now().Add(patience); ; time.Sleep(100 * time.Millisecond) {
		switch err := os.Rename(from, to); {
		case err == nil:
			return true, nil
		case errors.Is(err, fs.ErrNotExist): // another Spareshelf was quicker
			return false, nil
		case !time.Now().Before(until):
			return false, err
		}
	}
}
