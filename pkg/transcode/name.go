package transcode

import (
	"path/filepath"
	"strconv"
	"strings"
)

// OutputPrefix marks a library transcode on disk. The volume scanner and the
// cache tools recognize the same prefix.
const OutputPrefix = "XBVR_transcode_"

// alphaToken is the filename suffix that means the alpha plane was kept.
// Packed alpha and stream alpha share it; XBVR decides, and every check uses
// this constant.
const alphaToken = "_alpha"

// OutputFilename builds the transcode name XBVR assigns. preserveAlpha adds
// the alpha token with the same rule OutputKeepsAlpha reads back.
func OutputFilename(device, sceneID string, height int, projection string, preserveAlpha bool) string {
	if projection == "" {
		projection = "flat"
	}
	suffix := ""
	if preserveAlpha {
		suffix = alphaToken
	}
	return OutputPrefix + device + "_" + sceneID + "_hevc_" + strconv.Itoa(height) + "-" + projection + suffix + ".mp4"
}

// SetPreserveAlpha adds or removes the alpha token, leaving the rest of the
// name alone. applyIgnoreAlpha and the completion check both go through it.
func SetPreserveAlpha(filename string, preserve bool) string {
	ext := filepath.Ext(filename)
	base := strings.TrimSuffix(filename, ext)
	base = strings.TrimSuffix(base, alphaToken)
	if preserve {
		base += alphaToken
	}
	if ext == "" {
		ext = ".mp4"
	}
	return base + ext
}

// OutputKeepsAlpha reports whether the filename carries the alpha token.
func OutputKeepsAlpha(path string) bool {
	base := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	return strings.HasSuffix(base, alphaToken)
}

// FilenameAlphaAgrees reports whether the filename token matches the
// preserve-alpha decision that produced it.
func FilenameAlphaAgrees(path string, preserveAlpha bool) bool {
	return OutputKeepsAlpha(path) == preserveAlpha
}

// DeviceKey joins the target family and quality level (metaquest2 + high →
// metaquest2_high). An empty level is the Quest 3 profile.
func DeviceKey(target, level string) string {
	if level == "" {
		return target
	}
	return target + "_" + level
}

// SplitDevice is the inverse of DeviceKey. Quest 2 tiers carry a level;
// Quest 3 is the device key alone.
func SplitDevice(device string) (target, level string) {
	const prefix = "metaquest2_"
	if strings.HasPrefix(device, prefix) {
		return "metaquest2", strings.TrimPrefix(device, prefix)
	}
	return device, ""
}

// HasStreamAlpha reports a real alpha plane (ffprobe pix_fmt yuva*). Packed
// alpha inside a yuv420p frame does not count.
func HasStreamAlpha(pixFmt string) bool {
	return strings.Contains(pixFmt, "yuva")
}
