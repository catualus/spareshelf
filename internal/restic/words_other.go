//go:build !windows

package restic

// english is only something to do on Windows, which has a word for each failure in every language.
func english(msg string) string { return msg }
