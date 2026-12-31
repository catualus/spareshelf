//go:build !windows

package restic

import "os"

// passed is not known here.
func passed(*os.Process) int64 { return 0 }
