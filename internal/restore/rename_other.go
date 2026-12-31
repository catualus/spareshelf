//go:build !windows

package restore

// transientRenameError is never true off Windows, where an open file does not
// stop its folder being renamed.
func transientRenameError(error) bool { return false }

// whyNot is why the file at p could not be replaced, which ended with err. Only Windows leaves
// some of that out.
func whyNot(_ string, err error) error { return err }
