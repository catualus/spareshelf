package restore

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"iter"
	"os"
	"path/filepath"
	"slices"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/catualus/spareshelf/internal/restic"
)

// A backup holds every file's Windows permissions, and restic puts them back
// with the file. They name accounts, and an account belongs to one installation
// of Windows: on a new PC, or on the same one after Windows was installed again,
// the same person under the same name is somebody else. Everything out of their
// own user folder then belonged to an account that no longer existed, and they
// could neither open nor move nor delete it. Restoring "Documents" there ended
// in "the backup did not contain what was chosen", with every file fetched and
// thrown away again.
//
// So before anything is put in place, a restore looks whether whoever runs it
// may use all of what came. If not, whatever they may not use gets the
// permissions of the folder it is in, as a copied file does. What they may use
// keeps its own, which on the PC it was backed up from is everything.

// usable reports whether whoever runs this may read, change and delete path. It
// asks for the rights and not for the contents, so neither a read-only file nor
// one that another program has open is taken for one that is not.
func usable(path string) bool {
	return allowed(path, windows.DELETE|windows.FILE_READ_EA|windows.FILE_WRITE_EA)
}

// fillable reports whether they may put files and folders into dir.
func fillable(dir string) bool {
	return allowed(dir, windows.FILE_WRITE_DATA|windows.FILE_APPEND_DATA) // as Windows calls that for a file
}

func allowed(path string, rights uint32) bool {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return true
	}
	h, err := windows.CreateFile(name, rights,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return !errors.Is(err, windows.ERROR_ACCESS_DENIED)
	}
	_ = windows.CloseHandle(h)
	return true
}

// locked reports whether there is anything at root, itself included, that
// whoever runs this may not use.
func locked(root string) bool {
	found := false
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrPermission) || err == nil && !isLink(p, d) && !usable(p) {
			found = true
			return fs.SkipAll
		}
		return nil
	})
	return found
}

// adopt goes through what a restore left at root, and gives whatever in it
// whoever runs this may not use the permissions of the folder it is in. From the
// top down: a folder has to be open before what is in it can be looked at.
func adopt(root string) {
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		switch {
		case err == nil && !isLink(p, d) && !usable(p):
			_ = inherit(p) // if that fails, so does putting it in place, which says why
		case errors.Is(err, fs.ErrPermission) && d != nil && inherit(p) == nil:
			// A folder that could be used, but not looked into.
			if _, err := os.ReadDir(p); err == nil {
				adopt(p)
			}
		}
		return nil
	})
}

// inherit gives path the permissions of the folder it is in and none of its own.
func inherit(path string) error { return setPermissions(path, "D:", false) }

// isLink reports what leads to somewhere else, as a link or a junction does. Changing a link's
// permissions would change those of what it leads to, wherever that is.
//
// Files and folders in OneDrive are neither files nor folders to Go, as links are. They are where
// they are, though, and going on with a restore into OneDrive deleted what had come of it.
func isLink(p string, d fs.DirEntry) bool {
	switch d.Type() &^ fs.ModeDir {
	case 0:
		return false
	case fs.ModeSymlink:
		return true
	}
	name, err := windows.UTF16PtrFromString(p)
	if err != nil {
		return true
	}
	var data windows.Win32finddata
	h, err := windows.FindFirstFile(name, &data)
	if err != nil {
		return true
	}
	_ = windows.FindClose(h)
	const elsewhere = 0x20000000 // what Windows has in the tag of all that stand for something else
	return data.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 && data.Reserved0&elsewhere != 0
}

// The three below are for drives of this PC. A server has accounts and rules of
// its own: closing a folder there to all but an account of this PC would close
// it to whoever restores as well.

// Private closes a folder, with what will be in it, or a file to everyone but
// whoever runs this, administrators and the system, as a user's own folder is.
func Private(path string) error { return private(path) }

// closeOff does so for a folder that a restore fetches into, and leaves a mark on what is passed
// on in there: rights for the owner of a file, who has all of them already. By that is told what
// has nothing of its own from the backup; see settleNew. It reports whether it was closed before.
func closeOff(dir string) (was bool) {
	if marked(dir, false) {
		return true
	}
	_ = private(dir, "OW") // some drives keep no permissions
	return false
}

// marked reports whether path has that mark, passedOn whether it is from the folder it was in.
func marked(path string, passedOn bool) bool {
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return false
	}
	dacl, _, _ := sd.DACL()
	if dacl == nil {
		return false
	}
	for i := range uint32(dacl.AceCount) {
		var ace *windows.ACCESS_ALLOWED_ACE
		if windows.GetAce(dacl, i, &ace) == nil && ace.Header.AceType == windows.ACCESS_ALLOWED_ACE_TYPE &&
			(ace.Header.AceFlags&windows.INHERITED_ACE != 0) == passedOn &&
			(*windows.SID)(unsafe.Pointer(&ace.SidStart)).IsWellKnown(windows.WinCreatorOwnerRightsSid) {
			return true
		}
	}
	return false
}

// settleNew has whatever at root got its permissions from the folder that it was fetched into
// take them from the one that it is in now. What came with its own from the backup keeps them:
// a letter that was closed to others is no more open for being saved to a folder that they use.
//
// Nor is one out of a folder that everybody uses open to them any longer in a folder of one's
// own. It got that from a folder above that nobody has asked for.
func settleNew(root string) (err error) {
	if restic.OnNetwork(root) {
		return nil
	}
	if info, serr := os.Lstat(root); serr == nil && !isLink(root, fs.FileInfoToDirEntry(info)) && openFromAbove(root) {
		err = settle(root)
	}
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, werr error) error {
		if werr == nil && !isLink(p, d) && marked(p, true) {
			err = cmp.Or(err, settle(p))
		}
		return nil
	})
	return err
}

// openFromAbove reports whether what path got from the folder that it was in lets every account
// of this PC in.
func openFromAbove(path string) bool {
	dacl, alone := permissionsOf(path)
	if dacl == nil || alone {
		return false
	}
	for ace := range entries(dacl) {
		who := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		if ace.Header.AceFlags&windows.INHERITED_ACE != 0 && ace.Header.AceType == windows.ACCESS_ALLOWED_ACE_TYPE &&
			slices.ContainsFunc([]windows.WELL_KNOWN_SID_TYPE{windows.WinWorldSid, windows.WinAuthenticatedUserSid,
				windows.WinBuiltinUsersSid, windows.WinInteractiveSid}, who.IsWellKnown) {
			return true
		}
	}
	return false
}

// likewise gives a folder that was just made the permissions of a restored one, if that has some
// of its own. Those that would keep whoever runs this out of it are no use here; see adopt.
//
// Some people keep a program from writing to a folder by letting nobody put anything into it.
// later is what to do then once everything is in there. Until then the folder is private.
func likewise(from, made string) (later func() error, err error) {
	if restic.OnNetwork(made) || !keepsPermissions(made) || !usable(from) {
		return nil, nil
	}
	dacl, alone := ownOf(from)
	if dacl == nil {
		return nil, nil
	}
	if err := give(made, dacl, alone); err != nil || fillable(made) {
		return nil, err
	}
	if err := private(made); err != nil {
		return nil, err
	}
	return func() error { return give(made, dacl, alone) }, nil
}

// give has path have these permissions, unless whoever runs this could not use it then.
func give(path string, dacl *windows.ACL, alone bool) error {
	if err := apply(path, dacl, alone); err != nil {
		return err
	}
	if !usable(path) {
		return inherit(path)
	}
	return nil
}

// ownOf is permissionsOf for what has some that are not from above, and nil for all else.
func ownOf(path string) (dacl *windows.ACL, alone bool) {
	dacl, alone = permissionsOf(path)
	if dacl == nil || alone {
		return dacl, alone
	}
	for ace := range entries(dacl) {
		if ace.Header.AceFlags&windows.INHERITED_ACE == 0 {
			return dacl, false
		}
	}
	return nil, false
}

// permissionsOf is the list of them that path has, or nil, and whether it takes none from above.
func permissionsOf(path string) (dacl *windows.ACL, alone bool) {
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return nil, false
	}
	control, _, err := sd.Control()
	if err != nil {
		return nil, false
	}
	dacl, _, _ = sd.DACL()
	return dacl, control&windows.SE_DACL_PROTECTED != 0
}

// entries is each of a list. Of those that allow or deny something, the account begins at SidStart.
func entries(dacl *windows.ACL) iter.Seq[*windows.ACCESS_ALLOWED_ACE] {
	return func(yield func(*windows.ACCESS_ALLOWED_ACE) bool) {
		for i := range uint32(dacl.AceCount) {
			var ace *windows.ACCESS_ALLOWED_ACE
			if windows.GetAce(dacl, i, &ace) == nil && !yield(ace) {
				return
			}
		}
	}
}

func private(path string, also ...string) error {
	if restic.OnNetwork(path) {
		return nil
	}
	me, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	passOn := ""
	if info, err := os.Stat(path); err == nil && info.IsDir() {
		passOn = "OICI"
	}
	sddl := "D:"
	for _, who := range append([]string{"SY", "BA", me.User.Sid.String()}, also...) {
		sddl += "(A;" + passOn + ";FA;;;" + who + ")"
	}
	return setPermissions(path, sddl, true)
}

// mine reports whether a folder was made by whoever runs this, or by Windows or an administrator.
// Anybody with an account on this PC can make one at the top of a drive, with a name of their
// choosing and files in it that somebody else would then have among their own.
func mine(dir string) bool {
	if restic.OnNetwork(dir) {
		return true // a server has accounts of its own, and lets in whom it likes
	}
	if !keepsPermissions(dir) {
		return true // and so nobody's name either
	}
	owner := ownerOf(dir)
	return owner != nil && (isMe(owner) ||
		owner.IsWellKnown(windows.WinBuiltinAdministratorsSid) || owner.IsWellKnown(windows.WinLocalSystemSid))
}

func ownerOf(path string) *windows.SID {
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return nil
	}
	owner, _, err := sd.Owner()
	if err != nil {
		return nil
	}
	return owner
}

func isMe(who *windows.SID) bool {
	me, err := windows.GetCurrentProcessToken().GetTokenUser()
	return err == nil && who.Equals(me.User.Sid)
}

// settle has what path got from the folder above come from the folder it is in
// now. Moving a file does not do that: it kept what it had from the folder it
// was restored into, and at the root of a drive that lets everyone on the PC
// change it. Permissions of its own stay.
func settle(path string) error {
	if restic.OnNetwork(path) {
		return nil
	}
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	if control, _, err := sd.Control(); err != nil || control&windows.SE_DACL_PROTECTED != 0 {
		return err // it has nothing from above
	}
	dacl, _, _ := sd.DACL()
	if dacl == nil {
		return nil // nor has anything on a drive that keeps no permissions
	}
	return apply(path, dacl, false)
}

// settleFolder does the same for a folder that was made to restore into, which
// has no permissions of its own to keep.
func settleFolder(path string) error {
	if restic.OnNetwork(path) {
		return nil
	}
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	if dacl, _, _ := sd.DACL(); dacl == nil {
		return nil
	}
	return inherit(path)
}

// setPermissions gives path these permissions, in Windows' own notation, alone
// or besides those of the folder above.
func setPermissions(path, sddl string, alone bool) error {
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return err
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	return apply(path, dacl, alone)
}

func apply(path string, dacl *windows.ACL, alone bool) error {
	if dacl == nil { // to Windows, no list at all means that everyone may do everything
		return fmt.Errorf("no permissions given for %s", path)
	}
	what := windows.SECURITY_INFORMATION(windows.DACL_SECURITY_INFORMATION | windows.UNPROTECTED_DACL_SECURITY_INFORMATION)
	if alone {
		what = windows.DACL_SECURITY_INFORMATION | windows.PROTECTED_DACL_SECURITY_INFORMATION
	} else if !passedOn(path) {
		var err error
		if dacl, err = withMine(dacl); err != nil {
			return err
		}
	}
	return windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, what, nil, nil, dacl, nil)
}

// passedOn reports whether the folder that path is in lets anyone use what is in
// it. It can have permissions for itself and pass none on, and what takes its own
// from there then has none, which is not open to everyone but to nobody.
func passedOn(path string) bool {
	info, err := os.Lstat(path)
	if err != nil {
		return true
	}
	sd, err := windows.GetNamedSecurityInfo(filepath.Dir(path), windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return true
	}
	dacl, _, _ := sd.DACL()
	if dacl == nil {
		return false
	}
	mask, want := uint8(windows.OBJECT_INHERIT_ACE), uint8(windows.OBJECT_INHERIT_ACE)
	if info.IsDir() { // and on to everything in that one
		mask |= windows.CONTAINER_INHERIT_ACE | windows.NO_PROPAGATE_INHERIT_ACE
		want |= windows.CONTAINER_INHERIT_ACE
	}
	for i := range uint32(dacl.AceCount) {
		var ace *windows.ACCESS_ALLOWED_ACE
		if windows.GetAce(dacl, i, &ace) == nil &&
			ace.Header.AceType != windows.ACCESS_DENIED_ACE_TYPE && ace.Header.AceFlags&mask == want {
			return true
		}
	}
	return false
}

// withMine is dacl with whoever runs this and the system besides, which is what
// Windows gives a new file in a folder that passes nothing on.
func withMine(dacl *windows.ACL) (*windows.ACL, error) {
	me, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, err
	}
	system, err := windows.CreateWellKnownSid(windows.WinLocalSystemSid)
	if err != nil {
		return nil, err
	}
	var both []windows.EXPLICIT_ACCESS
	for _, sid := range []*windows.SID{me.User.Sid, system} {
		both = append(both, windows.EXPLICIT_ACCESS{
			AccessPermissions: windows.STANDARD_RIGHTS_REQUIRED | windows.SYNCHRONIZE | 0x1FF, // all there are for a file
			AccessMode:        windows.GRANT_ACCESS,
			Inheritance:       windows.SUB_CONTAINERS_AND_OBJECTS_INHERIT,
			Trustee:           windows.TRUSTEE{TrusteeForm: windows.TRUSTEE_IS_SID, TrusteeValue: windows.TrusteeValueFromSID(sid)},
		})
	}
	return windows.ACLFromEntries(both, dacl)
}
