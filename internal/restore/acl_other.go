//go:build !windows

package restore

// resetACLs is a Windows problem. Everywhere else, clearing the write bit is
// enough to make a directory deletable.
func resetACLs(string) {}
