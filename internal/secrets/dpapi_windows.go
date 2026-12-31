package secrets

import (
	"fmt"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	crypt32                = windows.NewLazySystemDLL("crypt32.dll")
	procCryptProtectData   = crypt32.NewProc("CryptProtectData")
	procCryptUnprotectData = crypt32.NewProc("CryptUnprotectData")

	kernel32      = windows.NewLazySystemDLL("kernel32.dll")
	procLocalFree = kernel32.NewProc("LocalFree")
)

// CRYPTPROTECT_UI_FORBIDDEN — never show a UI prompt. This runs from a
// scheduled service where there is no desktop to prompt on; without it the
// call could block forever instead of failing.
const cryptprotectUIForbidden = 0x1

type dataBlob struct {
	cbData uint32
	pbData *byte
}

func newBlob(b []byte) dataBlob {
	if len(b) == 0 {
		return dataBlob{}
	}
	return dataBlob{cbData: uint32(len(b)), pbData: &b[0]}
}

// bytes copies the blob out of the memory DPAPI allocated, so the caller owns
// the result and we can LocalFree immediately.
func (b *dataBlob) bytes() []byte {
	if b.pbData == nil || b.cbData == 0 {
		return nil
	}
	out := make([]byte, b.cbData)
	copy(out, unsafe.Slice(b.pbData, b.cbData))
	return out
}

func (b *dataBlob) free() {
	if b.pbData != nil {
		procLocalFree.Call(uintptr(unsafe.Pointer(b.pbData)))
		b.pbData = nil
	}
}

// protect encrypts plaintext so that only this Windows user on this machine can
// decrypt it, with the same entropy.
func protect(plaintext, entropy []byte) ([]byte, error) {
	in := newBlob(plaintext)
	ent := newBlob(entropy)
	var out dataBlob

	r, _, err := procCryptProtectData.Call(
		uintptr(unsafe.Pointer(&in)),
		0, // description
		uintptr(unsafe.Pointer(&ent)),
		0, // reserved
		0, // prompt struct
		cryptprotectUIForbidden,
		uintptr(unsafe.Pointer(&out)),
	)
	if r == 0 {
		return nil, fmt.Errorf("CryptProtectData: %w", err)
	}
	defer out.free()
	return out.bytes(), nil
}

// unprotect reverses protect. It fails on a different machine or under a
// different user account — which is the point, and also why there has to be a
// copy of the passwords somewhere else: the recovery sheet, or a key stick.
func unprotect(blob, entropy []byte) ([]byte, error) {
	in := newBlob(blob)
	ent := newBlob(entropy)
	var out dataBlob

	r, _, err := procCryptUnprotectData.Call(
		uintptr(unsafe.Pointer(&in)),
		0, // description out
		uintptr(unsafe.Pointer(&ent)),
		0, // reserved
		0, // prompt struct
		cryptprotectUIForbidden,
		uintptr(unsafe.Pointer(&out)),
	)
	if r == 0 {
		return nil, fmt.Errorf("CryptUnprotectData (wrong user, wrong machine, or corrupt blob): %w", err)
	}
	defer out.free()
	return out.bytes(), nil
}
