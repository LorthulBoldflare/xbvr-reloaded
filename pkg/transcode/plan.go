package transcode

import (
	"fmt"
	"math"
	"path/filepath"
	"strings"
)

// Media is the probed video description the planner and the encoder share.
// It is not a database row.
type Media struct {
	ID                   uint
	Path                 string
	Filename             string
	VideoWidth           int
	VideoHeight          int
	VideoBitRate         int
	VideoAvgFrameRateVal float64
	VideoCodecName       string
	VideoProfile         string
	VideoLevel           int
	VideoBitDepth        int
	VideoPixFmt          string
	VideoColorTransfer   string
	VideoDuration        float64
	VideoProjection      string
	HasAlpha             bool
}

// FilePath is the absolute path of the source media.
func (m Media) FilePath() string {
	return filepath.Join(m.Path, m.Filename)
}

// Status classifies a video file against the hardware decode limits
// of a target device (Meta Quest 2 / Quest 3). It is stored on the files
// table as an integer enum and recomputed at scan time and whenever the
// configured target device changes.
type Status int

const (
	// StatusNone: unprobed / not a video / classification unavailable.
	StatusNone Status = 0
	// StatusBlue: aspect ratio is not 2:1 (±0.05) — likely non-VR
	// media, excluded from the conversion pipeline.
	StatusBlue Status = 1
	// StatusRed: the hardware decoder will crash, lag, or fail to
	// render — the file MUST be transcoded.
	StatusRed Status = 2
	// StatusOrange: plays on the device, but is suboptimal (battery
	// drain, wasted space) — transcode recommended.
	StatusOrange Status = 3
	// StatusGreen: fully optimized for the target device.
	StatusGreen Status = 4
)

// HEVC packs the level as level*30 + sublevel*3 in general_level_idc.
const (
	HEVCLevel50 = 150
	HEVCLevel51 = 153
	HEVCLevel52 = 156
	HEVCLevel60 = 180
	HEVCLevel61 = 183
	HEVCLevel62 = 186
)

// hevcLevelLimit pairs an HEVC level with its main-tiger luma limits.
type hevcLevelLimit struct {
	idc   int
	maxPS int64 // max luma picture size (px/frame)
	maxSR int64 // max luma sample rate (px/s)
}

// hevcLevels in ascending order (main tier, from ITU-T H.265 Annex A level tables).
var hevcLevels = []hevcLevelLimit{
	{HEVCLevel50, 8912896, 267386880},   // 4K30-class
	{HEVCLevel51, 8912896, 534773760},   // 4K60-class
	{HEVCLevel52, 8912896, 1069547520},  // 4K120-class
	{HEVCLevel60, 35651584, 1069547520}, // 8K30-class
	{HEVCLevel61, 35651584, 2139095040}, // 8K60-class
	{HEVCLevel62, 35651584, 4278190080}, // 8K120-class
}

// HevcLevelIDC returns the lowest HEVC level (idc) that legally holds
// width x height at fps, clamped to maxIDC. The returned tag is always
// spec-legal for the output stream (e.g. 6144x3072@30 cannot be L5.x because
// the L5 picture-size cap is 4096x2176-class, so it lands on 6.0).
func HevcLevelIDC(width, height int, fps float64, maxIDC int) int {
	if fps <= 0 {
		fps = 60
	}
	px := int64(width) * int64(height)
	sr := int64(float64(px) * fps)
	for _, l := range hevcLevels {
		if l.idc > maxIDC {
			break
		}
		if px <= l.maxPS && sr <= l.maxSR {
			return l.idc
		}
	}
	return maxIDC
}

// Family is the hardware device family whose static decode limits
// classify files red / orange / green. The classification is STATIC per
// family — the transcode quality tier (high / medium / low / ...) changes
// only the output profile, never these colors.
type Family struct {
	Device           string // "quest2" | "quest3"
	Label            string
	RedMaxLevel      int // HEVC level above this ⇒ RED
	GreenMaxLevel    int // GREEN requires level ≤ this
	RedWidthOver60   int // fps > 60: width above this ⇒ RED
	RedWidthAtMost60 int // fps ≤ 60: width ≥ this ⇒ RED
	GreenWidthOver60 int // fps > 60: GREEN requires width ≤ this
	GreenWidthUpTo60 int // fps ≤ 60: GREEN requires width < this (exclusive)
}

// Quest2Family classifies for the Meta Quest 2 / Quest Pro (XR2).
var Quest2Family = Family{
	Device: "quest2", Label: "Meta Quest 2/Pro",
	RedMaxLevel: HEVCLevel61, GreenMaxLevel: HEVCLevel51,
	RedWidthOver60: 4096, RedWidthAtMost60: 8192,
	GreenWidthOver60: 4096, GreenWidthUpTo60: 8000,
}

// Quest3Family classifies for the Meta Quest 3, which decodes up to
// 8192x4096@120 (L6.2-class).
var Quest3Family = Family{
	Device: "quest3", Label: "Meta Quest 3",
	RedMaxLevel: HEVCLevel62, GreenMaxLevel: HEVCLevel62,
	RedWidthOver60: 8192, RedWidthAtMost60: 8192,
	GreenWidthOver60: 8192, GreenWidthUpTo60: 8192,
}

// Target describes one selectable output profile. Classification
// (colors) uses Family; output dimensions use the tier caps/rules below.
type Target struct {
	Device     string // stable key, used in output filenames (e.g. "metaquest2_medium_plus")
	Label      string // UI select label
	ShortLabel string // quality label used in DisplayName (e.g. "Quest 2 medium+")
	Family     Family

	// TierLabel is the human tier word ("Very High", "Medium+", …) used when
	// composing the display name; empty for the Quest 3 (no separate tier).
	TierLabel string
	// Hint is the per-tier description shown in the UI (authoritative, so the
	// frontend holds no duplicate copy).
	Hint string

	WidthCapLe60 int     // fps ≤60: max output width (512 multiple); 0 = L6.1 envelope at the output fps (very high)
	WidthCapGT60 int     // fps >60: max output width; 0 = L6.1 envelope at the output fps
	HalveOverFps float64 // source fps above this is halved (exact framestep, repeated if needed); 0 = off
	FpsTarget    float64 // exact output fps (framestep when the division is exact, else fps filter); 0 = off
	LevelMaxIDC  int     // tier's max HEVC level (idc) — the tag is the minimum fitting level up to this
}

// TargetFPS returns the frame rate the tier targets for its output: the
// explicit FpsTarget when set, else the fps that higher-fps sources are halved
// to (HalveOverFps). Every selectable tier has one of these nonzero.
func (t Target) TargetFPS() float64 {
	if t.FpsTarget > 0 {
		return t.FpsTarget
	}
	return t.HalveOverFps
}

// MaxHeight returns the tier's maximum output HEIGHT in pixels (the vertical /
// Y-axis pixel count — NOT the width, which is what WidthCap* express). It is
// derived from the largest width cap across fps bands, with the L6.1-envelope
// fallback when both caps are zero (very high). The result is 2:1 (height =
// width/2).
func (t Target) MaxHeight() int {
	capW := t.WidthCapLe60
	if t.WidthCapGT60 > capW {
		capW = t.WidthCapGT60
	}
	if capW == 0 {
		capW = l61EnvelopeWidth(60)
	}
	return capW / 2
}

// FamilyLabel returns the user-facing device family name ("Meta Quest 2" or
// "Meta Quest 3").
func (t Target) FamilyLabel() string {
	if t.Family.Device == "quest3" {
		return "Meta Quest 3"
	}
	return "Meta Quest 2"
}

// HevcLevelLabel formats the tier's max HEVC level tag from its idc, e.g.
// HEVCLevel61 → "L6.1".
func (t Target) HevcLevelLabel() string {
	return fmt.Sprintf("L%d.%d", t.LevelMaxIDC/30, (t.LevelMaxIDC%30)/3)
}

// MaxHeightFPS returns the fps at which the tier actually delivers
// MaxHeight(): the tier's target fps for the fixed-cap tiers, and 60 for the
// L6.1-envelope tier (both caps zero — very high), whose headline height is
// derived from the envelope evaluated at 60 fps (120 fps sources are limited
// to a lower resolution there). This keeps the "(up to Xp@Y)" pair in
// DisplayName a simultaneously achievable combination, matching the Hint.
func (t Target) MaxHeightFPS() float64 {
	if t.WidthCapLe60 == 0 && t.WidthCapGT60 == 0 {
		return 60
	}
	return t.TargetFPS()
}

// DisplayName composes the full user-facing tier name from the authoritative
// height/fps data, e.g. "Meta Quest 2 - High (up to 3840p@60)".
func (t Target) DisplayName() string {
	s := t.FamilyLabel()
	if t.TierLabel != "" {
		s += " - " + t.TierLabel
	}
	return fmt.Sprintf("%s (up to %dp@%d)", s, t.MaxHeight(), int(t.MaxHeightFPS()))
}

// Targets lists the selectable output profiles in UI order.
func Targets() []Target {
	return []Target{
		{ // very high: L6.1 envelope, width capped at 8192, fps kept up to 120.
			Device: "metaquest2_very_high", Label: "Meta Quest 2 (very high, HEVC L6.1)", ShortLabel: "Quest 2 very high",
			TierLabel:    "Very High",
			Hint:         "Max quality — up to 4096p at ≤60 fps, 2816p at 120 fps; frame rate kept · HEVC L6.1",
			Family:       Quest2Family,
			WidthCapLe60: 0, WidthCapGT60: 0, HalveOverFps: 120, LevelMaxIDC: HEVCLevel61,
		},
		{ // high: 7680 cap, >60fps halved to keep resolution.
			Device: "metaquest2_high", Label: "Meta Quest 2 (high, HEVC L6.1)", ShortLabel: "Quest 2 high",
			TierLabel:    "High",
			Hint:         "Up to 3840p; sources above 60 fps are halved to 60 fps, keeping full resolution · HEVC L6.1",
			Family:       Quest2Family,
			WidthCapLe60: 7680, WidthCapGT60: 4096, HalveOverFps: 60, LevelMaxIDC: HEVCLevel61,
		},
		{ // medium+: 6144 cap, >60fps halved.
			Device: "metaquest2_medium_plus", Label: "Meta Quest 2 (medium+, HEVC L6.1)", ShortLabel: "Quest 2 medium+",
			TierLabel:    "Medium+",
			Hint:         "Up to 3072p, halved to 60 fps above 60 fps · HEVC L6.1",
			Family:       Quest2Family,
			WidthCapLe60: 6144, WidthCapGT60: 6144, HalveOverFps: 60, LevelMaxIDC: HEVCLevel61,
		},
		{ // medium: 6144 cap, fps capped at 30. (L5.2 cannot hold 6144x3072 —
			// the L5.x picture-size cap is 4096x2176 — so the tag lands on 6.0.)
			Device: "metaquest2_medium", Label: "Meta Quest 2 (medium, HEVC L6.0)", ShortLabel: "Quest 2 medium",
			TierLabel:    "Medium",
			Hint:         "Up to 3072p locked to 30 fps · HEVC L6.0",
			Family:       Quest2Family,
			WidthCapLe60: 6144, WidthCapGT60: 6144, FpsTarget: 30, LevelMaxIDC: HEVCLevel60,
		},
		{ // low: 4096 cap, >60fps halved (L5.1 = 4096x2176@60-class).
			Device: "metaquest2_low", Label: "Meta Quest 2 (low, HEVC L5.1)", ShortLabel: "Quest 2 low",
			TierLabel:    "Low",
			Hint:         "Up to 2048p, halved to 60 fps above 60 fps · HEVC L5.1",
			Family:       Quest2Family,
			WidthCapLe60: 4096, WidthCapGT60: 4096, HalveOverFps: 60, LevelMaxIDC: HEVCLevel51,
		},
		{ // ultra low: same 4096 frame as low, but fps capped at 30.
			Device: "metaquest2_ultra_low", Label: "Meta Quest 2 (ultra low, HEVC L5.0)", ShortLabel: "Quest 2 ultra low",
			TierLabel:    "Ultra Low",
			Hint:         "Up to 2048p locked to 30 fps · HEVC L5.0",
			Family:       Quest2Family,
			WidthCapLe60: 4096, WidthCapGT60: 4096, FpsTarget: 30, LevelMaxIDC: HEVCLevel50,
		},
		{ // Quest 3: distinct tier — up to 8192x4096@120; fps kept ≤120.
			Device: "metaquest3", Label: "Meta Quest 3", ShortLabel: "Quest 3",
			Hint:         "Up to 4096p (3840p at 60 fps), frame rate kept up to 120 fps · HEVC L6.2",
			Family:       Quest3Family,
			WidthCapLe60: 7680, WidthCapGT60: 8192, HalveOverFps: 120, LevelMaxIDC: HEVCLevel62,
		},
	}
}

// TargetForDevice resolves a device key to its target. The second
// return value is false for an unknown key (the Meta Quest 3 target is
// returned as a safe default).
func TargetForDevice(device string) (Target, bool) {
	targets := Targets()
	for _, t := range targets {
		if t.Device == device {
			return t, true
		}
	}
	return targets[len(targets)-1], false
}

// FamilyForDevice returns the static classification family for a
// selectable target device key (metaquest2_* → quest2, metaquest3 → quest3).
func FamilyForDevice(device string) Family {
	t, _ := TargetForDevice(device)
	return t.Family
}

// Classify assigns the transcode candidate status of one probed video
// file against a device family's STATIC decode limits. The quality tier
// (high/medium/low/...) does not change these colors — it only changes the
// transcode output profile.
//
// Note: the "CRF lower than 18" orange criterion from the spec is not
// implementable — the encoder CRF is not recorded in container metadata, so
// it is deliberately omitted here.
func Classify(f Media, fam Family) Status {
	if f.VideoCodecName == "" || f.VideoWidth <= 0 || f.VideoHeight <= 0 {
		return StatusNone
	}

	// Aspect ratio gate: anything not 2:1 (±0.05) is likely non-VR media.
	if math.Abs(float64(f.VideoWidth)/float64(f.VideoHeight)-2.0) > 0.05 {
		return StatusBlue
	}

	codec := strings.ToLower(f.VideoCodecName)
	hevc := codec == "hevc" || codec == "h265"
	h264 := codec == "h264" || codec == "avc"
	fps := f.VideoAvgFrameRateVal

	// RED: the hardware decoder will crash, lag, or fail to render.
	switch {
	case !hevc && !h264: // unsupported codec (AV1, VP9, ...)
		return StatusRed
	case hevc && f.VideoLevel > fam.RedMaxLevel:
		return StatusRed
	case f.VideoBitRate > 80_000_000:
		return StatusRed
	case fps > 60 && f.VideoWidth > fam.RedWidthOver60:
		return StatusRed
	case fps <= 60 && f.VideoWidth >= fam.RedWidthAtMost60:
		return StatusRed
	}

	// GREEN: fully playable without change. HEVC of any bit depth can be
	// green — 8-bit alone never demotes an otherwise-green file.
	if hevc &&
		f.VideoLevel > 0 && f.VideoLevel <= fam.GreenMaxLevel &&
		f.VideoBitRate <= 120_000_000 &&
		f.VideoWidth%512 == 0 &&
		((fps > 60 && f.VideoWidth <= fam.GreenWidthOver60) || (fps <= 60 && f.VideoWidth < fam.GreenWidthUpTo60)) {
		return StatusGreen
	}

	return StatusOrange
}

// Plan is the full conversion plan for one source file. It is pure
// (no disk access); the caller checks whether OutFilename already exists on
// disk (same name ⇒ assume already transcoded, skip).
type Plan struct {
	NoOp          bool    // nothing to do (Reason explains why)
	Reason        string  // NoOp reason or plan notes
	SourceFileID  uint    //
	Device        string  // target device key (goes into the filename)
	Label         string  // DisplayName for the output row, e.g. "Quest 2 high (3072p)"
	OutDir        string  // same directory as the source file
	OutFilename   string  // XBVR_transcode_<device>_<scene-id>_<codec>_<height>-<projection>[_alpha].mp4
	Width         int     // output width (2:1 with Height)
	Height        int     // output height (the "vertical res" in the filename)
	FPS           float64 // output frame rate (source fps adjusted by the tier's rules)
	FPSFilter     string  // ffmpeg filter for the fps change: "framestep=N" | "fps=F" | "" (keep)
	LevelIDC      int     // HEVC level tag (minimum fitting, clamped to the tier max)
	Downscale     bool    // true when the output is smaller than the source
	PreserveAlpha bool    // source is alpha (packed in-frame or stream plane) and the alpha is kept; false when IgnoreAlpha drops a yuva plane
}

// PlanTranscode computes the conversion plan for one source file and target.
// Classification (red/orange/green) uses the target's device FAMILY (static);
// the output dimensions use the target TIER's caps.
//
// Width rules: the source width is capped to the tier's fps-band cap and then
// floored to a multiple of 512. The floor applies even below the cap because
// the GREEN classification requires a 512-aligned width (Classify), and
// output that can never reach GREEN would leave the file in the candidate
// pool forever (3840 → 3584, 3000 → 2560); an already-aligned source is
// untouched (6144 stays 6144). Height follows at exactly half the width (2:1).
//
// FPS rules: never changed for in-spec sources. A >60fps source on a
// "halving" tier (high/medium+/low) is halved (exact) to keep maximal
// resolution instead of crushing to the >60 width cap; a hard-fps tier
// (medium/ultra-low) targets 30 fps exactly.
func (t Target) Plan(f Media, sceneID string) Plan {
	plan := Plan{
		SourceFileID:  f.ID,
		Device:        t.Device,
		OutDir:        f.Path,
		FPS:           f.VideoAvgFrameRateVal,
		PreserveAlpha: f.HasAlpha,
	}

	if status := Classify(f, t.Family); status == StatusNone {
		plan.NoOp, plan.Reason = true, "unprobed or not a video"
		return plan
	} else if status == StatusBlue {
		plan.NoOp, plan.Reason = true, "non-2:1 aspect ratio (excluded)"
		return plan
	} else if status == StatusGreen {
		plan.NoOp, plan.Reason = true, "already fully optimized for this target"
		return plan
	}

	width, fps := f.VideoWidth, f.VideoAvgFrameRateVal

	// FPS rules (not applied to in-spec sources).
	switch {
	case t.FpsTarget > 0 && fps > t.FpsTarget:
		// Exact target: framestep when the division is integral (prefer
		// framestep per the spec), else a plain fps filter.
		if step := int(math.Round(fps / t.FpsTarget)); step >= 2 && math.Abs(fps/float64(step)-t.FpsTarget) < 0.01 {
			plan.FPSFilter = fmt.Sprintf("framestep=%d", step)
		} else {
			plan.FPSFilter = fmt.Sprintf("fps=%v", t.FpsTarget)
		}
		fps = t.FpsTarget
	case t.HalveOverFps > 0 && fps > t.HalveOverFps:
		steps := 0
		for fps > t.HalveOverFps && steps < 3 { // 90→45, 120→60, 144→72→36
			fps = fps / 2
			steps++
		}
		plan.FPSFilter = fmt.Sprintf("framestep=%d", 1<<steps)
	}

	// Width cap: >60 vs ≤60 caps; a zero cap means the L6.1 envelope at the
	// output fps (very high — the headline 5632x2816@120 derives here).
	var capW int
	if fps > 60 {
		capW = t.WidthCapGT60
	} else {
		capW = t.WidthCapLe60
	}
	if capW == 0 {
		capW = l61EnvelopeWidth(fps)
	}
	if width > capW {
		width = capW
	}
	// Floor to a multiple of 512 (a no-op when already a multiple).
	width = floorTo512(width)
	plan.Downscale = width != f.VideoWidth
	height := width / 2

	plan.Width, plan.Height = width, height
	plan.FPS = fps
	plan.LevelIDC = HevcLevelIDC(width, height, fps, t.LevelMaxIDC)
	plan.Label = fmt.Sprintf("%s (%dp)", t.ShortLabel, height)

	projection := f.VideoProjection
	if projection == "" {
		projection = "flat"
	}
	// The alpha token is applied by the same helper that checks the finished
	// file, so the name and PreserveAlpha cannot drift.
	plan.OutFilename = OutputFilename(t.Device, sceneID, height, projection, plan.PreserveAlpha)
	return plan
}

// l61EnvelopeWidth returns the largest HEVC L6.1-legal output width (multiple
// of 512, hard-capped at 8192) at the given fps — e.g. 60 fps → 8192, 90 fps
// → 6656, 120 fps → 5632.
func l61EnvelopeWidth(fps float64) int {
	if fps <= 0 {
		fps = 60
	}
	pxCap := int64(35651584) // L6.1 max luma picture size
	if sr := int64(float64(2139095040) / fps); sr < pxCap {
		pxCap = sr
	}
	// 2:1 aspect: w*h = w*w/2 ≤ pxCap ⇒ w ≤ sqrt(2*pxCap).
	w := int(math.Sqrt(float64(pxCap) * 2))
	if w > 8192 {
		w = 8192
	}
	return floorTo512(w)
}

func floorTo512(w int) int {
	return w - w%512
}
