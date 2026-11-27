package transcoder

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"

	. "github.com/xbapps/xbvr/pkg/otel"
)

// validScalers are the libswscale flags the worker knows how to emit.
func validScaler(value string) bool {
	switch value {
	case "bilinear", "bicubic", "lanczos":
		return true
	}
	return false
}

// NormalizeScaler returns value when it is a known swscale flag, otherwise lanczos.
func NormalizeScaler(value string) string {
	if validScaler(value) {
		return value
	}
	return "lanczos"
}

// ResolveFFmpeg returns the ffmpeg binary. On Windows the file name is ffmpeg.exe.
// PATH is searched first, then the directory that contains xbvr-transcoder.
func ResolveFFmpeg(ctx context.Context) (string, error) {
	ctx, span := XBVRTrace.Start(ctx, "transcoder.ResolveFFmpeg")
	defer span.End()
	return resolveTool(ctx, "ffmpeg")
}

// ResolveFFprobe returns the ffprobe binary. On Windows the file name is ffprobe.exe.
func ResolveFFprobe(ctx context.Context) (string, error) {
	ctx, span := XBVRTrace.Start(ctx, "transcoder.ResolveFFprobe")
	defer span.End()
	return resolveTool(ctx, "ffprobe")
}

// executableDir is the directory of this process. Tests replace it.
var executableDir = func() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	return filepath.Dir(exe), nil
}

func resolveTool(ctx context.Context, tool string) (string, error) {
	ctx, span := XBVRTrace.Start(ctx, "transcoder.resolveTool")
	defer span.End()
	names := toolFileNames(runtime.GOOS, tool)
	for _, name := range names {
		if path, err := exec.LookPath(name); err == nil {
			return path, nil
		}
	}
	if dir, err := executableDir(); err == nil {
		for _, name := range names {
			candidate := filepath.Join(dir, name)
			if isToolFile(candidate) {
				return candidate, nil
			}
		}
	}
	return "", fmt.Errorf("%s not found in PATH or next to xbvr-transcoder (looked for %s)", tool, names[0])
}

// toolFileNames is the on-disk file name for a tool. Windows builds use the .exe suffix.
func toolFileNames(goos, tool string) []string {
	if goos == "windows" {
		return []string{tool + ".exe", tool}
	}
	return []string{tool}
}

func isToolFile(path string) bool {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return false
	}
	if runtime.GOOS == "windows" {
		return true
	}
	return info.Mode()&0o111 != 0
}
