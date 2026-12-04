//go:build windows
// +build windows

package tasks

import (
	"os/exec"
	"syscall"
)

const (
	windowsDetachedProcess     = 0x00000008
	windowsCreateNewProcessGroup = 0x00000200
)

// applyDetachedProcAttr detaches the child and hides its console window.
func applyDetachedProcAttr(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: windowsDetachedProcess | windowsCreateNewProcessGroup,
	}
}
