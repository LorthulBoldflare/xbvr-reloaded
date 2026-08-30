//go:build unix

package dms

import (
	"context"
	"strings"

	"golang.org/x/sys/unix"
)

func isHiddenPath(ctx context.Context, path string) (bool, error) {
	return strings.Contains(path, "/."), nil
}

func isReadablePath(ctx context.Context, path string) (bool, error) {
	err := unix.Access(path, unix.R_OK)
	switch err {
	case nil:
		return true, nil
	case unix.EACCES:
		return false, nil
	default:
		return false, err
	}
}
