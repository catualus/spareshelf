//go:build !windows

package restore

import (
	"errors"
	"io/fs"
)

type folderLock = int

const noLock folderLock = -1

func lockFolder(string, bool) (folderLock, bool, error) { return noLock, false, errors.ErrUnsupported }
func (u *using) release(folderLock)                     {}
func lockedBy(string) (held, known bool)                { return false, false }
func missing(err error) bool                            { return errors.Is(err, fs.ErrNotExist) }
