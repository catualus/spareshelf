package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// plain is what the tests run with where this has the rights of an administrator, and zero
// elsewhere: then they have no more than anybody anyway.
//
// Hardly anyone runs Spareshelf as an administrator, and files behave differently there. restic
// reads one that another program keeps to itself, no folder is closed, and permissions come back
// that nobody else may set. The PCs that GitHub tests on have no other account.
var plain syscall.Token

func beLikePeople() (err error) {
	if windows.GetCurrentProcessToken().IsElevated() {
		plain, err = plainRights()
	}
	return err
}

// withPlainRights has a program run without the rights of an administrator.
func withPlainRights(c *exec.Cmd) *exec.Cmd {
	if plain != 0 {
		c.SysProcAttr = &syscall.SysProcAttr{Token: plain}
	}
	return c
}

// ownTemp makes the folder that the tests make theirs in, and has them look for it there.
//
// On some PCs, GitHub's among them, what is made in the usual one has its permissions as its own and
// not as passed on from there. A restore then rightly brings them back, where the tests expect a
// file to have those of its folder.
func ownTemp() (clean func(), err error) {
	dir, err := os.MkdirTemp("", "tests-")
	if err != nil {
		return nil, err
	}
	clean = func() { _ = os.RemoveAll(dir) }
	defer func() {
		if err != nil {
			clean()
		}
	}()
	me, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, err
	}
	sd, err := windows.SecurityDescriptorFromString("D:(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;FA;;;" + me.User.Sid.String() + ")")
	if err != nil {
		return nil, err
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return nil, err
	}
	if err := windows.SetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
		return nil, fmt.Errorf("the permissions of %s: %w", dir, err)
	}
	return clean, errors.Join(os.Setenv("TMP", dir), os.Setenv("TEMP", dir))
}

var createRestrictedToken = windows.NewLazySystemDLL("advapi32.dll").NewProc("CreateRestrictedToken")

// plainRights is what Windows gives the programs of an administrator who has not been asked: the
// same account, without what being one allows.
func plainRights() (syscall.Token, error) {
	var own, less windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_ALL_ACCESS, &own); err != nil {
		return 0, err
	}
	defer own.Close()
	const luaToken = 0x4
	if ok, _, err := createRestrictedToken.Call(uintptr(own), luaToken, 0, 0, 0, 0, 0, 0, uintptr(unsafe.Pointer(&less))); ok == 0 {
		return 0, fmt.Errorf("CreateRestrictedToken: %w", err)
	}

	me, err := own.GetTokenUser()
	if err != nil {
		return 0, err
	}
	medium, err := windows.CreateWellKnownSid(windows.WinMediumLabelSid)
	if err != nil {
		return 0, err
	}
	level := windows.Tokenmandatorylabel{Label: windows.SIDAndAttributes{Sid: medium, Attributes: windows.SE_GROUP_INTEGRITY}}
	if err := windows.SetTokenInformation(less, windows.TokenIntegrityLevel, (*byte)(unsafe.Pointer(&level)), level.Size()); err != nil {
		return 0, fmt.Errorf("the level of trust: %w", err)
	}
	// What an administrator makes can belong to all of them, and be open to nobody else.
	owner := me.User.Sid
	if err := windows.SetTokenInformation(less, windows.TokenOwner, (*byte)(unsafe.Pointer(&owner)), uint32(unsafe.Sizeof(owner))); err != nil {
		return 0, fmt.Errorf("whose files are made: %w", err)
	}
	sd, err := windows.SecurityDescriptorFromString("D:(A;;GA;;;SY)(A;;GA;;;" + me.User.Sid.String() + ")")
	if err != nil {
		return 0, err
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return 0, err
	}
	if err := windows.SetTokenInformation(less, windows.TokenDefaultDacl, (*byte)(unsafe.Pointer(&dacl)), uint32(unsafe.Sizeof(dacl))); err != nil {
		return 0, fmt.Errorf("who may use what is made: %w", err)
	}
	return syscall.Token(less), nil
}
