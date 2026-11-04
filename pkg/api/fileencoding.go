package api

import (
	"fmt"
	"strings"

	"github.com/dustin/go-humanize"
	"github.com/xbapps/xbvr/pkg/models"
)

// codecLevelLabel renders a codec-specific level designator (e.g. "L6.1") for
// the raw ffmpeg level_idc value. HEVC packs level 6.1 as 183 (level*30 + sub*3);
// H.264 packs it as 61 (level*10 + sub).
func codecLevelLabel(codec string, level int) string {
	if level <= 0 {
		return ""
	}
	switch strings.ToLower(codec) {
	case "hevc", "h265":
		return fmt.Sprintf("L%d.%d", level/30, (level%30)/3)
	case "h264", "avc":
		return fmt.Sprintf("L%d.%d", level/10, level%10)
	default:
		return fmt.Sprintf("L%d", level)
	}
}

// encodingSpecParts builds the decode-relevant encoding specs (codec, profile,
// level, bit depth, bitrate) of a file, omitting any part that is unknown.
func encodingSpecParts(f models.File) []string {
	var parts []string
	if f.VideoCodecName != "" {
		s := strings.ToUpper(f.VideoCodecName)
		if f.VideoProfile != "" {
			s += " " + f.VideoProfile
		}
		if l := codecLevelLabel(f.VideoCodecName, f.VideoLevel); l != "" {
			s += " " + l
		}
		parts = append(parts, s)
	}
	if f.VideoBitDepth > 0 {
		parts = append(parts, fmt.Sprintf("%d-bit", f.VideoBitDepth))
	}
	if f.VideoBitRate > 0 {
		parts = append(parts, fmt.Sprintf("%.1f Mb/s", float64(f.VideoBitRate)/1e6))
	}
	return parts
}

// fileVariantLabel returns the player-facing label for a variant source,
// preferring the explicit DisplayName stored on transcoded outputs (e.g.
// "Quest 2 high (3072p)") and falling back to the encoding-derived label.
func fileVariantLabel(i, n int, f models.File) string {
	if f.DisplayName != "" {
		return f.DisplayName
	}
	return fileEncodingLabel(i, n, f)
}

// fileEncodingLabel builds the player-facing picker label for file i of n
// (1-based), e.g. "File 1/2 · 4096p · HEVC Main L6.1 · 8-bit · 62.6 Mb/s · 13 GB".
func fileEncodingLabel(i, n int, f models.File) string {
	parts := []string{fmt.Sprintf("File %v/%v", i+1, n)}
	if f.VideoHeight > 0 {
		parts = append(parts, fmt.Sprintf("%vp", f.VideoHeight))
	}
	if specs := encodingSpecParts(f); len(specs) > 0 {
		parts = append(parts, strings.Join(specs, " · "))
	}
	if f.Size > 0 {
		parts = append(parts, humanize.Bytes(uint64(f.Size)))
	}
	return strings.Join(parts, " · ")
}
