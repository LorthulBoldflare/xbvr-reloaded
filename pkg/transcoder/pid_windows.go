//go:build windows

package transcoder

import "os"

// processAlive reports whether pid names a live process on this host. Unlike
// Unix (where os.FindProcess always succeeds), Windows FindProcess opens a
// handle and fails for a pid that does not exist.
func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	p, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	_ = p.Release()
	return true
}
