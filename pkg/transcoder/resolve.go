package transcoder

import (
	"context"
	"fmt"
	"os/exec"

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

// ResolveFFmpeg returns the ffmpeg binary on PATH.
func ResolveFFmpeg(ctx context.Context) (string, error) {
	ctx, span := XBVRTrace.Start(ctx, "transcoder.ResolveFFmpeg")
	defer span.End()
	path, err := exec.LookPath("ffmpeg")
	if err != nil {
		return "", fmt.Errorf("ffmpeg not found in PATH: %w", err)
	}
	return path, nil
}

// ResolveFFprobe returns the ffprobe binary on PATH.
func ResolveFFprobe(ctx context.Context) (string, error) {
	ctx, span := XBVRTrace.Start(ctx, "transcoder.ResolveFFprobe")
	defer span.End()
	path, err := exec.LookPath("ffprobe")
	if err != nil {
		return "", fmt.Errorf("ffprobe not found in PATH: %w", err)
	}
	return path, nil
}
