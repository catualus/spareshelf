//go:build !windows

package restore

import "io/fs"

func isLink(_ string, d fs.DirEntry) bool { return d.Type()&^fs.ModeDir != 0 }

// Only Windows' permissions name accounts that another PC does not have.

func likewise(_, _ string) (later func() error, err error) { return nil, nil }

func locked(string) bool        { return false }
func mine(string) bool          { return true }
func closeOff(string) bool      { return true }
func settleNew(string) error    { return nil }
func adopt(string)              {}
func settle(string) error       { return nil }
func settleFolder(string) error { return nil }

// Private closes a folder or a file to everyone but whoever runs this.
func Private(string) error { return nil }
