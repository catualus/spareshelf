//go:build !windows

package archive

// lookAt is Windows-only; Spareshelf runs nowhere else.
func lookAt(path string) look { return look{} }

func isOpen(err error) bool { return false }
