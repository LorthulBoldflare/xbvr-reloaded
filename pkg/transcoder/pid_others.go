//go:build !windows

package transcoder

import (
	"errors"
	"syscall"
)

// processAlive reports whether pid names a live process on this host. A
// permission error still means the process exists.
func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}
