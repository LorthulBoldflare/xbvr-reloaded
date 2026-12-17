//go:build !windows
// +build !windows

package otel

import (
	"io"
	"os"
	"sync"

	"golang.org/x/sys/unix"
)

// ndjsonFile is a finalizer-free sink backed by a raw file descriptor. The
// exporters hand it to sdk background goroutines (the trace batcher and the
// periodic metric reader) that keep writing for the lifetime of the process.
// Go's *os.File installs a runtime finalizer that closes its descriptor when
// the internal file struct is collected; on the current Go toolchain that
// finalizer can fire on a file that is still in use, turning every later write
// into "write ... bad file descriptor". Writing straight through a raw fd
// avoids that lifecycle entirely (verified: raw fds survive GCs that kill
// equivalent *os.File handles).
type ndjsonFile struct {
	mu   sync.Mutex
	name string
	fd   int
}

func newNDJSONFile(name string) (*ndjsonFile, error) {
	fd, err := unix.Open(name, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: name, Err: err}
	}
	return &ndjsonFile{name: name, fd: fd}, nil
}

func (f *ndjsonFile) Write(p []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fd < 0 {
		return 0, os.ErrClosed
	}
	n, err := unix.Write(f.fd, p)
	if err != nil {
		return n, &os.PathError{Op: "write", Path: f.name, Err: err}
	}
	return n, nil
}

func (f *ndjsonFile) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fd < 0 {
		return os.ErrClosed
	}
	err := unix.Close(f.fd)
	f.fd = -1
	if err != nil {
		return &os.PathError{Op: "close", Path: f.name, Err: err}
	}
	return nil
}

var _ io.Writer = (*ndjsonFile)(nil)
