//go:build !windows

package main

func systemAppearance() Appearance { return Appearance{} }

func micaSupported() bool { return false }
