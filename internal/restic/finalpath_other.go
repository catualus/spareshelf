//go:build !windows

package restic

import "path/filepath"

// finalPath is Windows-only; Spareshelf runs nowhere else.
func finalPath(p string) (string, bool) { return filepath.Clean(p), true }

// OnNetwork is Windows-only; Spareshelf runs nowhere else.
func OnNetwork(p string) bool { return false }
