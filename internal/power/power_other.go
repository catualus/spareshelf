//go:build !windows

package power

func acquire(string) func() { return nil }
