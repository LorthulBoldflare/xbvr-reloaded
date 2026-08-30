//go:build !unix && !windows

package dms

import "context"

func isHiddenPath(ctx context.Context, path string) (bool, error) {
	return false, nil
}

func isReadablePath(ctx context.Context, path string) (bool, error) {
	return tryToOpenPath(ctx, path)
}
