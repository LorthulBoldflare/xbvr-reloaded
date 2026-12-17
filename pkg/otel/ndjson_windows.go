//go:build windows
// +build windows

package otel

import (
	"io"
	"os"
	"sync"
)

// ndjsonFile is an append-only NDJSON sink for the Windows OTel exporters.
// It keeps the *os.File referenced for its lifetime; Go's os.File finalizer
// can only run once the struct is unreachable, so the handle stays open while
// the exporters write to it.
type ndjsonFile struct {
	mu   sync.Mutex
	name string
	f    *os.File
}

func newNDJSONFile(name string) (*ndjsonFile, error) {
	f, err := os.OpenFile(name, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: name, Err: err}
	}
	return &ndjsonFile{name: name, f: f}, nil
}

func (f *ndjsonFile) Write(p []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.f == nil {
		return 0, os.ErrClosed
	}
	n, err := f.f.Write(p)
	if err != nil {
		return n, &os.PathError{Op: "write", Path: f.name, Err: err}
	}
	return n, nil
}

func (f *ndjsonFile) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.f == nil {
		return os.ErrClosed
	}
	err := f.f.Close()
	f.f = nil
	if err != nil {
		return &os.PathError{Op: "close", Path: f.name, Err: err}
	}
	return nil
}

var _ io.Writer = (*ndjsonFile)(nil)
