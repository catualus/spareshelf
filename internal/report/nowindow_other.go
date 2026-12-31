//go:build !windows

package report

import "os/exec"

func hideConsole(*exec.Cmd) {}
