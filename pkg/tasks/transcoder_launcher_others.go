//go:build !windows
// +build !windows

package tasks

import (
	"os/exec"
	"syscall"
)

// applyDetachedProcAttr puts the child in a new session so it is not tied to
// XBVR's controlling terminal / process group.
func applyDetachedProcAttr(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}
