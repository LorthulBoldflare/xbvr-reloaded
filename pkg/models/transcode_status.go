package models

import (
	"fmt"
	"math"
	"strings"
)

// TranscodeStatus classifies a video file against the hardware decode limits
// of a target device (Meta Quest 2 / Quest 3). It is stored on the files
// table as an integer enum and recomputed at scan time and whenever the
// configured target device changes.
type TranscodeStatus int

const (
	// TranscodeStatusNone: unprobed / not a video / classification unavailable.
	TranscodeStatusNone TranscodeStatus = 0
	// TranscodeStatusBlue: aspect ratio is not 2:1 (±0.05) — likely non-VR
	// media, excluded from the conversion pipeline.
	TranscodeStatusBlue TranscodeStatus = 1
	// TranscodeStatusRed: the hardware decoder will crash, lag, or fail to
	// render — the file MUST be transcoded.
	TranscodeStatusRed TranscodeStatus = 2
	// TranscodeStatusOrange: plays on the device, but is suboptimal (battery
	// drain, banding, wasted space) — transcode recommended.
	TranscodeStatusOrange TranscodeStatus = 3
	// TranscodeStatusGreen: fully optimized for the target device.
	TranscodeStatusGreen TranscodeStatus = 4
)

// HEVC packs the level as level*30 + sublevel*3 in general_level_idc
// (5.1 = 153, 5.2 = 156, 6.0 = 180, 6.1 = 183, 6.2 = 186).
const (
	hevcLevel51 = 153
	hevcLevel52 = 156
	hevcLevel61 = 183
)

// TranscodeTarget describes one selectable output profile. The three Quest 2
// qualities trade maximum level (and therefore resolution) for decode
// headroom; medium/low additionally derive their transcode dimension caps
// from the HEVC level limits (max luma picture size / sample rate).
type TranscodeTarget struct {
	Device     string // stable key, also used in output filenames (e.g. "metaquest2_high")
	Label      string // UI select label (e.g. "Meta Quest 2 (high, HEVC L6.1)")
	ShortLabel string // quality label used in DisplayName (e.g. "Quest 2 high")

	// Classification thresholds.
	RedMaxLevel       int // HEVC level above this ⇒ RED
	GreenMaxLevel     int // GREEN requires level ≤ this
	RedWidthOver60    int // fps > 60: width above this ⇒ RED
	RedWidthAtMost60  int // fps ≤ 60: width ≥ this ⇒ RED
	GreenWidthOver60  int // fps > 60: GREEN requires width ≤ this
	GreenWidthUpTo60  int // fps ≤ 60: GREEN requires width < this (exclusive)

	// Transcode dimension caps. For the hardware targets (high/quest3) the
	// red widths are the caps; medium/low instead derive caps from the HEVC
	// level limits below (0 = unused).
	MaxLumaPS int64 // max luma picture size (px/frame) for the target level
	MaxLumaSR int64 // max luma sample rate (px/s) for the target level
}

// TranscodeTargets lists the selectable output profiles in UI order.
func TranscodeTargets() []TranscodeTarget {
	return []TranscodeTarget{
		{
			Device: "metaquest2_high", Label: "Meta Quest 2 (high, HEVC L6.1)", ShortLabel: "Quest 2 high",
			RedMaxLevel: hevcLevel61, GreenMaxLevel: hevcLevel51,
			RedWidthOver60: 4096, RedWidthAtMost60: 8192,
			GreenWidthOver60: 4096, GreenWidthUpTo60: 8000,
		},
		{
			Device: "metaquest2_medium", Label: "Meta Quest 2 (medium, HEVC L5.2)", ShortLabel: "Quest 2 medium",
			RedMaxLevel: hevcLevel52, GreenMaxLevel: hevcLevel52,
			RedWidthOver60: 4096, RedWidthAtMost60: 8192,
			GreenWidthOver60: 4096, GreenWidthUpTo60: 4097, // 4096 inclusive; width must also be a 512 multiple
			MaxLumaPS: 8912896, MaxLumaSR: 1069547520, // L5.2: 4K-class frame, up to 120 fps
		},
		{
			Device: "metaquest2_low", Label: "Meta Quest 2 (low, HEVC L5.1)", ShortLabel: "Quest 2 low",
			RedMaxLevel: hevcLevel51, GreenMaxLevel: hevcLevel51,
			RedWidthOver60: 4096, RedWidthAtMost60: 8192,
			GreenWidthOver60: 4096, GreenWidthUpTo60: 4097,
			MaxLumaPS: 8912896, MaxLumaSR: 534773760, // L5.1: 4K-class frame, up to 60 fps
		},
		{
			Device: "metaquest3", Label: "Meta Quest 3", ShortLabel: "Quest 3",
			RedMaxLevel: hevcLevel61, GreenMaxLevel: hevcLevel61,
			RedWidthOver60: 6688, RedWidthAtMost60: 8192,
			GreenWidthOver60: 6688, GreenWidthUpTo60: 8192,
		},
	}
}

// TranscodeTargetForDevice resolves a device key to its target. The second
// return value is false for an unknown key (the Meta Quest 3 target is
// returned as a safe default).
func TranscodeTargetForDevice(device string) (TranscodeTarget, bool) {
	targets := TranscodeTargets()
	for _, t := range targets {
		if t.Device == device {
			return t, true
		}
	}
	return targets[len(targets)-1], false
}

// ClassifyFile assigns the transcode candidate status of one probed video
// file for the given target. Pure function of the stored probe columns.
//
// Note: the "CRF lower than 18" orange criterion from the spec is not
// implementable — the encoder CRF is not recorded in container metadata, so
// it is deliberately omitted here.
func ClassifyFile(f File, t TranscodeTarget) TranscodeStatus {
	if f.VideoCodecName == "" || f.VideoWidth <= 0 || f.VideoHeight <= 0 {
		return TranscodeStatusNone
	}

	// Aspect ratio gate: anything not 2:1 (±0.05) is likely non-VR media.
	if math.Abs(float64(f.VideoWidth)/float64(f.VideoHeight)-2.0) > 0.05 {
		return TranscodeStatusBlue
	}

	codec := strings.ToLower(f.VideoCodecName)
	hevc := codec == "hevc" || codec == "h265"
	h264 := codec == "h264" || codec == "avc"
	fps := f.VideoAvgFrameRateVal

	// RED: the hardware decoder will crash, lag, or fail to render.
	switch {
	case !hevc && !h264: // unsupported codec (AV1, VP9, ...)
		return TranscodeStatusRed
	case hevc && f.VideoLevel > t.RedMaxLevel:
		return TranscodeStatusRed
	case f.VideoBitRate > 80_000_000:
		return TranscodeStatusRed
	case fps > 60 && f.VideoWidth > t.RedWidthOver60:
		return TranscodeStatusRed
	case fps <= 60 && f.VideoWidth >= t.RedWidthAtMost60:
		return TranscodeStatusRed
	}

	// GREEN: fully optimized for the target device.
	if hevc &&
		f.VideoBitDepth == 10 &&
		strings.HasPrefix(f.VideoProfile, "Main 10") &&
		f.VideoLevel > 0 && f.VideoLevel <= t.GreenMaxLevel &&
		f.VideoBitRate <= 120_000_000 &&
		f.VideoWidth%512 == 0 &&
		((fps > 60 && f.VideoWidth <= t.GreenWidthOver60) || (fps <= 60 && f.VideoWidth < t.GreenWidthUpTo60)) {
		return TranscodeStatusGreen
	}

	return TranscodeStatusOrange
}

// SceneTranscodeStatus aggregates the per-file statuses of a scene to the
// "best available" candidate color: the least severe status across its video
// files (a playable variant beats a problematic one). Returns
// TranscodeStatusNone when no file is classified.
func SceneTranscodeStatus(files []File) TranscodeStatus {
	best := TranscodeStatusNone
	for _, f := range files {
		if f.Type != "video" {
			continue
		}
		if s := TranscodeStatus(f.TranscodeStatus); s > best {
			best = s
		}
	}
	return best
}

// TranscodePlan is the full conversion plan for one source file. It is pure
// (no disk access); the caller checks whether OutFilename already exists on
// disk (same name ⇒ assume already transcoded, skip).
type TranscodePlan struct {
	NoOp          bool    // nothing to do (Reason explains why)
	Reason        string  // NoOp reason or plan notes
	SourceFileID  uint    //
	Device        string  // target device key (goes into the filename)
	Label         string  // DisplayName for the output row, e.g. "Quest 2 high (3072p)"
	OutDir        string  // same directory as the source file
	OutFilename   string  // XBVR_transcode_<device>_<scene-id>_<codec>_<height>-<projection>.mp4
	Width         int     // output width (2:1 with Height)
	Height        int     // output height (the "vertical res" in the filename)
	FPS           float64 // output frame rate (source fps, halved only as a level-driven last resort)
	Downscale     bool    // true when the output is smaller than the source
	FPSHalved     bool    // true when the level cap forced an fps reduction
	PreserveAlpha bool    // source has an alpha channel that must be preserved
}

// minTranscodeWidth: below this we rather halve the frame rate than shrink
// the picture further (level-driven tradeoff for medium/low targets).
const minTranscodeWidth = 2048

// PlanTranscode computes the conversion plan for one source file and target.
//
// Width rules: only downscale when the source exceeds the target cap;
// otherwise keep the source size. The result is floored to a multiple of 512
// (3000 → 2560; 6144 stays 6144). Height follows at exactly half the width
// (2:1). For the level-derived targets (medium/low) the cap is the largest
// 512-multiple whose pixel count fits the level's luma limits at the source
// frame rate; only when even 2048-wide is impossible is the frame rate halved
// (the documented "FPS tradeoff" — the framerate is otherwise kept exactly).
func (t TranscodeTarget) PlanTranscode(f File, sceneID string) TranscodePlan {
	plan := TranscodePlan{
		SourceFileID:  f.ID,
		Device:        t.Device,
		OutDir:        f.Path,
		FPS:           f.VideoAvgFrameRateVal,
		PreserveAlpha: f.HasAlpha,
	}

	if status := ClassifyFile(f, t); status == TranscodeStatusNone {
		plan.NoOp, plan.Reason = true, "unprobed or not a video"
		return plan
	} else if status == TranscodeStatusBlue {
		plan.NoOp, plan.Reason = true, "non-2:1 aspect ratio (excluded)"
		return plan
	} else if status == TranscodeStatusGreen {
		plan.NoOp, plan.Reason = true, "already fully optimized for this target"
		return plan
	}

	width, fps := f.VideoWidth, f.VideoAvgFrameRateVal

	// Level-driven FPS tradeoff (medium/low only): when even the minimum
	// width cannot fit the level's sample rate at the source fps, halve the
	// frame rate once and recompute the cap (the framerate is otherwise kept
	// exactly as-is).
	if t.MaxLumaSR > 0 && fps > 30 && t.transcodeWidthCap(width, fps) < minTranscodeWidth {
		fps = fps / 2
		plan.FPS, plan.FPSHalved = fps, true
	}

	// Only downscale when the source exceeds the target cap.
	if capW := t.transcodeWidthCap(width, fps); width > capW {
		width = capW
	}
	// Floor to a multiple of 512 (a no-op when already a multiple).
	width = floorTo512(width)
	plan.Downscale = width != f.VideoWidth
	height := width / 2

	plan.Width, plan.Height = width, height
	plan.Label = fmt.Sprintf("%s (%dp)", t.ShortLabel, height)

	projection := f.VideoProjection
	if projection == "" {
		projection = "flat"
	}
	plan.OutFilename = fmt.Sprintf("XBVR_transcode_%s_%s_hevc_%d-%s.mp4", t.Device, sceneID, height, projection)
	return plan
}

// transcodeWidthCap returns the largest output width (multiple of 512) the
// target allows for a source of srcWidth at fps. For the hardware targets the
// red width limits are the caps; for the level-derived targets (medium/low)
// the cap comes from the HEVC level luma limits.
func (t TranscodeTarget) transcodeWidthCap(srcWidth int, fps float64) int {
	if t.MaxLumaSR <= 0 {
		if fps > 60 {
			return floorTo512(t.RedWidthOver60)
		}
		// The red threshold is exclusive ("width ≥ 8192 is red"), so the
		// largest allowed 512-multiple is one step below it.
		return floorTo512(t.RedWidthAtMost60 - 1)
	}
	if fps <= 0 {
		fps = 30
	}
	// Max pixels per frame at this fps, bounded by the level's picture size.
	pxCap := t.MaxLumaPS
	if sr := int64(float64(t.MaxLumaSR) / fps); sr < pxCap {
		pxCap = sr
	}
	// 2:1 aspect: w*h = w*w/2 ≤ pxCap ⇒ w ≤ sqrt(2*pxCap).
	w := int(math.Sqrt(float64(pxCap) * 2))
	if w > srcWidth {
		w = srcWidth
	}
	return floorTo512(w)
}

func floorTo512(w int) int {
	return w - w%512
}
