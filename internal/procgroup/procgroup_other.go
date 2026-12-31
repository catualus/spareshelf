//go:build !windows

package procgroup

// Init is a no-op. On Unix a child is reparented rather than orphaned in the
// way that matters here, and process groups already give the shell a way to
// clean up.
func Init() error { return nil }
