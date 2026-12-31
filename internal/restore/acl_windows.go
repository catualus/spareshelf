//go:build windows

package restore

import (
	"context"
	"io/fs"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"
)

// resetACLs makes a staging tree deletable by the current user.
//
// Shelling out to takeown and icacls rather than calling the Win32 security
// APIs directly is a deliberate trade. Doing this properly means opening each
// object, taking ownership with SE_TAKE_OWNERSHIP_NAME enabled, then rebuilding
// and writing a DACL — several hundred lines of syscall plumbing, all of it
// security-sensitive, to delete an empty directory the application created
// itself moments earlier. These two commands are what a person would run, they
// are present on every Windows install, and the worst outcome if they fail is
// the empty directory that would have been left anyway.
//
// Scoped tightly on purpose: only ever called on a path this package created,
// named .filesync-restore-*, and never on user data. Both of them go through links, to whatever
// folder one leads to, so with any of those left in it they are not run.
func resetACLs(root string) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	run := func(name string, args ...string) {
		cmd := exec.CommandContext(ctx, name, args...)
		cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 0x08000000} // CREATE_NO_WINDOW
		_ = cmd.Run()
	}
	// Whether there is one can only be told of a folder that can be looked into. What is one's own
	// needs neither of the two for that, and the others are opened one by one, from the top down.
	adopt(root)
	for shut := shutIn(root); shut != ""; {
		run("takeown", "/F", shut)
		run("icacls", shut, "/reset", "/Q")
		next := shutIn(root)
		if next == shut || ctx.Err() != nil {
			return
		}
		shut = next
	}
	if !unlinked(root) {
		return
	}
	run("takeown", "/F", root, "/R", "/D", "Y")
	run("icacls", root, "/reset", "/T", "/C", "/Q")
}

// shutIn is the first folder in root that can't be looked into, or "".
func shutIn(root string) (shut string) {
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil && d != nil && !isLink(p, d) {
			shut = p
			return fs.SkipAll
		}
		return nil
	})
	return shut
}
