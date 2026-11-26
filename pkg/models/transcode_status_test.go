package models

import (
	"testing"
)

var (
	targetQ2VeryHigh, _ = TranscodeTargetForDevice("metaquest2_very_high")
	targetQ2High, _     = TranscodeTargetForDevice("metaquest2_high")
	targetQ2MediumPlus, _ = TranscodeTargetForDevice("metaquest2_medium_plus")
	targetQ2Medium, _   = TranscodeTargetForDevice("metaquest2_medium")
	targetQ2Low, _      = TranscodeTargetForDevice("metaquest2_low")
	targetQ2UltraLow, _ = TranscodeTargetForDevice("metaquest2_ultra_low")
	targetQ3, _         = TranscodeTargetForDevice("metaquest3")
)

// Typical library file: HEVC Main 8-bit L6.1, 2:1, 60 fps, bt709.
func testFile(w, h int) File {
	return File{
		Type:                 "video",
		VideoCodecName:       "hevc",
		VideoProfile:         "Main",
		VideoLevel:           hevcLevel61,
		VideoBitDepth:        8,
		VideoPixFmt:          "yuv420p",
		VideoWidth:           w,
		VideoHeight:          h,
		VideoBitRate:         50_000_000,
		VideoAvgFrameRateVal: 60,
		VideoProjection:      "180_sbs",
	}
}

// Classification is STATIC per device family: the quality tier must not
// change the colors.
func TestClassifyFileIsStaticAcrossTiers(t *testing.T) {
	for _, w := range []int{4096, 6144, 8192} {
		for _, fps := range []float64{30, 60, 90} {
			f := testFile(w, w/2)
			f.VideoAvgFrameRateVal = fps
			got := map[string]TranscodeStatus{}
			for _, tgt := range TranscodeTargets() {
				got[tgt.Device] = ClassifyFile(f, tgt.Family)
			}
			for _, d := range []string{"metaquest2_very_high", "metaquest2_high", "metaquest2_medium_plus", "metaquest2_medium", "metaquest2_low", "metaquest2_ultra_low"} {
				if got[d] != got["metaquest2_high"] {
					t.Fatalf("quest2 tiers disagree for %dx%d@%v: %v", w, w/2, fps, got)
				}
			}
		}
	}
}

func TestClassifyFileAspectGate(t *testing.T) {
	f := testFile(1920, 1080)
	if got := ClassifyFile(f, Quest2Family); got != TranscodeStatusBlue {
		t.Fatalf("16:9: got %d, want blue", got)
	}
	f = testFile(4096, 2100)
	if got := ClassifyFile(f, Quest2Family); got == TranscodeStatusBlue {
		t.Fatalf("ratio 1.95 within tolerance must not be blue")
	}
	f = testFile(4096, 2103)
	if got := ClassifyFile(f, Quest2Family); got != TranscodeStatusBlue {
		t.Fatalf("ratio 1.9487 outside tolerance: got %d, want blue", got)
	}
	if got := ClassifyFile(File{Type: "video"}, Quest2Family); got != TranscodeStatusNone {
		t.Fatalf("unprobed: got %d, want none", got)
	}
}

func TestClassifyFileRed(t *testing.T) {
	f := testFile(4096, 2048)
	f.VideoCodecName = "av1"
	if got := ClassifyFile(f, Quest2Family); got != TranscodeStatusRed {
		t.Fatalf("av1: got %d, want red", got)
	}
	// HEVC level above family max: L6.2 on quest2 (max 6.1); L6.2 is fine on quest3.
	f = testFile(4096, 2048)
	f.VideoLevel = hevcLevel62
	if got := ClassifyFile(f, Quest2Family); got != TranscodeStatusRed {
		t.Fatalf("L6.2 on quest2: got %d, want red", got)
	}
	if got := ClassifyFile(f, Quest3Family); got == TranscodeStatusRed {
		t.Fatalf("L6.2 on quest3 must not be red (quest3 decodes 8K120)")
	}
	// The library's L6.1 8-bit files are only *orange* on quest2.
	f = testFile(4096, 2048)
	if got := ClassifyFile(f, Quest2Family); got != TranscodeStatusOrange {
		t.Fatalf("L6.1 8-bit on quest2: got %d, want orange", got)
	}
	f = testFile(4096, 2048)
	f.VideoBitRate = 81_000_000
	if got := ClassifyFile(f, Quest2Family); got != TranscodeStatusRed {
		t.Fatalf("81 Mbps: got %d, want red", got)
	}
	// fps > 60 and width > cap (Quest 2: 4096, Quest 3: 8192).
	f = testFile(6144, 3072)
	f.VideoAvgFrameRateVal = 90
	if got := ClassifyFile(f, Quest2Family); got != TranscodeStatusRed {
		t.Fatalf("6144@90 on quest2: got %d, want red", got)
	}
	if got := ClassifyFile(f, Quest3Family); got == TranscodeStatusRed {
		t.Fatalf("6144@90 fits quest3's 8192 cap: got %d, must not be red", got)
	}
	// fps ≤ 60 and width ≥ 8192 (both devices).
	f = testFile(8192, 4096)
	if got := ClassifyFile(f, Quest3Family); got != TranscodeStatusRed {
		t.Fatalf("8192@60: got %d, want red", got)
	}
}

func TestClassifyFileGreen(t *testing.T) {
	green := func(w, h int, fps float64) File {
		f := testFile(w, h)
		f.VideoLevel = hevcLevel51
		f.VideoAvgFrameRateVal = fps
		return f
	}
	// Compliant Quest 2 file — 8-bit HEVC Main is GREEN (bit depth no longer
	// disqualifies).
	if got := ClassifyFile(green(4096, 2048, 60), Quest2Family); got != TranscodeStatusGreen {
		t.Fatalf("4096 Main L5.1 8-bit @60: got %d, want green", got)
	}
	// Level ≤ 5.1 counts (not only exactly 5.1).
	f := green(4096, 2048, 60)
	f.VideoLevel = hevcLevel50
	if got := ClassifyFile(f, Quest2Family); got != TranscodeStatusGreen {
		t.Fatalf("L5.0 must be green: got %d", got)
	}
	// Width not a multiple of 512 → orange.
	f = green(4000, 2000, 60)
	if got := ClassifyFile(f, Quest2Family); got != TranscodeStatusOrange {
		t.Fatalf("4000-wide: got %d, want orange", got)
	}
	// fps ≤ 60: green width cap is exclusive (< 8000 on Q2, < 8192 on Q3).
	f = green(8000, 4000, 60)
	if got := ClassifyFile(f, Quest2Family); got != TranscodeStatusOrange {
		t.Fatalf("8000-wide on quest2: got %d, want orange", got)
	}
	// On Quest 3 an L6.1 file at 7680 is green.
	f = green(7680, 3840, 60)
	f.VideoLevel = hevcLevel61
	if got := ClassifyFile(f, Quest3Family); got != TranscodeStatusGreen {
		t.Fatalf("7680 L6.1 on quest3: got %d, want green", got)
	}
	// >60 fps green width caps: ≤4096 on Q2, ≤8192 on Q3.
	f = green(6144, 3072, 90)
	if got := ClassifyFile(f, Quest2Family); got != TranscodeStatusRed {
		t.Fatalf("6144@90 on quest2: got %d, want red", got)
	}
	f = green(7680, 3840, 120)
	f.VideoLevel = hevcLevel62
	if got := ClassifyFile(f, Quest3Family); got != TranscodeStatusGreen {
		t.Fatalf("7680@120 L6.2 on quest3: got %d, want green", got)
	}
}

func TestSceneTranscodeStatus(t *testing.T) {
	files := []File{
		{Type: "video", TranscodeStatus: int(TranscodeStatusRed)},
		{Type: "video", TranscodeStatus: int(TranscodeStatusGreen)},
		{Type: "script"},
	}
	if got := SceneTranscodeStatus(files); got != TranscodeStatusGreen {
		t.Fatalf("got %d, want green", got)
	}
	if got := SceneTranscodeStatus(nil); got != TranscodeStatusNone {
		t.Fatalf("empty: got %d, want none", got)
	}
}

func TestPlanTranscodeVeryHigh(t *testing.T) {
	// The headline L6.1@120 math: highest 512-multiple at 120fps = 5632x2816.
	f := testFile(8192, 4096)
	f.VideoAvgFrameRateVal = 120
	plan := PlanTranscode(targetQ2VeryHigh, f, "slr-vh1")
	if plan.Width != 5632 || plan.Height != 2816 {
		t.Fatalf("8192@120 very high: got %dx%d, want 5632x2816", plan.Width, plan.Height)
	}
	if plan.FPS != 120 || plan.FPSFilter != "" {
		t.Fatalf("120fps source keeps 120fps: got fps=%v filter=%q", plan.FPS, plan.FPSFilter)
	}
	if plan.LevelIDC != hevcLevel61 {
		t.Fatalf("5632@120 tag: got level %d, want %d (6.1)", plan.LevelIDC, hevcLevel61)
	}
	// ≤60fps keeps full 8192 (cap 8192 regardless).
	f = testFile(8192, 4096)
	plan = PlanTranscode(targetQ2VeryHigh, f, "slr-vh2")
	if plan.Width != 8192 || plan.Height != 4096 || plan.Downscale {
		t.Fatalf("8192@60 very high: got %dx%d, want 8192x4096 untouched", plan.Width, plan.Height)
	}
	if plan.LevelIDC != hevcLevel61 {
		t.Fatalf("8192@60 tag: got level %d, want %d (6.1)", plan.LevelIDC, hevcLevel61)
	}
	// 90fps: L6.1 envelope = 6656x3328 (fps kept, no halving).
	f = testFile(8192, 4096)
	f.VideoAvgFrameRateVal = 90
	plan = PlanTranscode(targetQ2VeryHigh, f, "slr-vh3")
	if plan.Width != 6656 || plan.Height != 3328 {
		t.Fatalf("8192@90 very high: got %dx%d, want 6656x3328", plan.Width, plan.Height)
	}
	if plan.FPS != 90 || plan.FPSFilter != "" {
		t.Fatalf("90fps source keeps 90fps: got fps=%v filter=%q", plan.FPS, plan.FPSFilter)
	}
}

func TestPlanTranscodeQuestTiers(t *testing.T) {
	f := testFile(8192, 4096)
	// high: 7680 cap, no fps change at 60.
	if plan := PlanTranscode(targetQ2High, f, "s"); plan.Width != 7680 || plan.FPS != 60 {
		t.Fatalf("high 8192@60: got %dx%d@%v, want 7680x3840@60", plan.Width, plan.Height, plan.FPS)
	}
	// high: >60fps halved (8192@90 → 7680x3840@45).
	f90 := testFile(8192, 4096)
	f90.VideoAvgFrameRateVal = 90
	plan := PlanTranscode(targetQ2High, f90, "s")
	if plan.Width != 7680 || plan.FPS != 45 || plan.FPSFilter != "framestep=2" {
		t.Fatalf("high 8192@90: got %dx%d@%v filter=%q, want 7680x3840@45 framestep=2", plan.Width, plan.Height, plan.FPS, plan.FPSFilter)
	}
	// medium+: 6144 cap, >60 halved (8192@90 → 6144x3072@45; min-fitting
	// level for 6144x3072@45 is L6.0, clamped to the tier's 6.1 max).
	plan = PlanTranscode(targetQ2MediumPlus, f90, "s")
	if plan.Width != 6144 || plan.FPS != 45 || plan.LevelIDC != hevcLevel60 {
		t.Fatalf("medium+ 8192@90: got %dx%d@%v L%d, want 6144x3072@45 L6.0", plan.Width, plan.Height, plan.FPS, plan.LevelIDC)
	}
	// medium: 6144 cap @30 (60 → framestep=2; tag L6.0).
	f60 := testFile(8192, 4096)
	plan = PlanTranscode(targetQ2Medium, f60, "s")
	if plan.Width != 6144 || plan.Height != 3072 || plan.FPS != 30 || plan.FPSFilter != "framestep=2" {
		t.Fatalf("medium 8192@60: got %dx%d@%v filter=%q, want 6144x3072@30 framestep=2", plan.Width, plan.Height, plan.FPS, plan.FPSFilter)
	}
	if plan.LevelIDC != hevcLevel60 {
		t.Fatalf("medium tag: got level %d, want %d (6.0)", plan.LevelIDC, hevcLevel60)
	}
	// medium from 90fps source: exact framestep=3 to 30.
	plan = PlanTranscode(targetQ2Medium, f90, "s")
	if plan.FPS != 30 || plan.FPSFilter != "framestep=3" {
		t.Fatalf("medium 8192@90: got fps=%v filter=%q, want 30 via framestep=3", plan.FPS, plan.FPSFilter)
	}
	// low: 4096 cap, >60 halved (8192@90 → 4096x2048@45, tag L5.1).
	plan = PlanTranscode(targetQ2Low, f90, "s")
	if plan.Width != 4096 || plan.FPS != 45 || plan.LevelIDC != hevcLevel51 {
		t.Fatalf("low 8192@90: got %dx%d@%v L%d, want 4096x2048@45 L5.1", plan.Width, plan.Height, plan.FPS, plan.LevelIDC)
	}
	// ultra low: 4096 cap @30 (tag L5.0).
	plan = PlanTranscode(targetQ2UltraLow, f60, "s")
	if plan.Width != 4096 || plan.FPS != 30 || plan.LevelIDC != hevcLevel50 {
		t.Fatalf("ultra low 8192@60: got %dx%d@%v L%d, want 4096x2048@30 L5.0", plan.Width, plan.Height, plan.FPS, plan.LevelIDC)
	}
}

func TestPlanTranscodeQuest3(t *testing.T) {
	// 8192@90 within quest3 limits is green → NoOp (nothing to transcode).
	f := testFile(8192, 4096)
	f.VideoAvgFrameRateVal = 90
	if plan := PlanTranscode(targetQ3, f, "s"); !plan.NoOp {
		t.Fatalf("quest3 8192@90 within limits must be NoOp (green), got %dx%d@%v", plan.Width, plan.Height, plan.FPS)
	}
	// An over-bitrate 8192@90 is red → transcode keeps dims/fps (quest3
	// handles 8K90), tagged L6.2.
	f = testFile(8192, 4096)
	f.VideoAvgFrameRateVal = 90
	f.VideoBitRate = 90_000_000
	plan := PlanTranscode(targetQ3, f, "s")
	if plan.Width != 8192 || plan.FPS != 90 || plan.Downscale {
		t.Fatalf("quest3 8192@90: got %dx%d@%v downscale=%v, want 8192x4096@90 untouched", plan.Width, plan.Height, plan.FPS, plan.Downscale)
	}
	if plan.LevelIDC != hevcLevel62 {
		t.Fatalf("quest3 8192@90 tag: got level %d, want %d (6.2)", plan.LevelIDC, hevcLevel62)
	}
	// 8192@120: over-bitrate → red → keep 8192x4096@120, tagged L6.2.
	f = testFile(8192, 4096)
	f.VideoAvgFrameRateVal = 120
	f.VideoBitRate = 90_000_000
	plan = PlanTranscode(targetQ3, f, "s")
	if plan.Width != 8192 || plan.FPS != 120 || plan.LevelIDC != hevcLevel62 {
		t.Fatalf("quest3 8192@120: got %dx%d@%v L%d, want 8192x4096@120 L6.2", plan.Width, plan.Height, plan.FPS, plan.LevelIDC)
	}
	// 8192@60 is RED on quest3 (≤60 boundary) → 7680.
	f = testFile(8192, 4096)
	plan = PlanTranscode(targetQ3, f, "s")
	if plan.Width != 7680 || plan.FPS != 60 {
		t.Fatalf("quest3 8192@60: got %dx%d@%v, want 7680x3840@60", plan.Width, plan.Height, plan.FPS)
	}
}

func TestPlanTranscodeMisc(t *testing.T) {
	// Non-512 width below the cap still floors down (3000 → 2560) — GREEN
	// requires 512 alignment, so unaligned sources are never kept as-is.
	f := testFile(3000, 1500)
	if plan := PlanTranscode(targetQ2High, f, "slr-3"); plan.Width != 2560 || plan.Height != 1280 {
		t.Fatalf("3000-wide: got %dx%d, want 2560x1280", plan.Width, plan.Height)
	}
	// The common 3840x1920 VR size is not a 512 multiple: it floors to
	// 3584x1792 (and the output then classifies GREEN, unlike 3840).
	f = testFile(3840, 1920)
	vrPlan := PlanTranscode(targetQ2High, f, "slr-9")
	if vrPlan.Width != 3584 || vrPlan.Height != 1792 || !vrPlan.Downscale {
		t.Fatalf("3840-wide: got %dx%d downscale=%v, want 3584x1792 downscaled", vrPlan.Width, vrPlan.Height, vrPlan.Downscale)
	}
	if got := ClassifyFile(File{VideoCodecName: "hevc", VideoLevel: hevcLevel51, VideoWidth: vrPlan.Width, VideoHeight: vrPlan.Height, VideoBitRate: f.VideoBitRate, VideoAvgFrameRateVal: 60}, Quest2Family); got != TranscodeStatusGreen {
		t.Fatalf("3584-wide output must classify GREEN, got %d", got)
	}
	// Exact multiple stays.
	f = testFile(6144, 3072)
	if plan := PlanTranscode(targetQ2High, f, "slr-4"); plan.Width != 6144 || plan.Downscale {
		t.Fatalf("6144 multiple: got %dx%d downscale=%v", plan.Width, plan.Height, plan.Downscale)
	}
	// NoOp paths.
	f = testFile(1920, 1080)
	if plan := PlanTranscode(targetQ2High, f, "slr-7"); !plan.NoOp {
		t.Fatalf("blue file must be NoOp")
	}
	green := testFile(4096, 2048)
	green.VideoLevel = hevcLevel51
	if plan := PlanTranscode(targetQ2High, green, "slr-8"); !plan.NoOp {
		t.Fatalf("green file must be NoOp")
	}
	// Filename/label.
	f = testFile(8192, 4096)
	plan := PlanTranscode(targetQ2High, f, "slr-1234")
	want := "XBVR_transcode_metaquest2_high_slr-1234_hevc_3840-180_sbs.mp4"
	if plan.OutFilename != want {
		t.Fatalf("filename: got %q, want %q", plan.OutFilename, want)
	}
	if plan.Label != "Quest 2 high (3840p)" {
		t.Fatalf("label: got %q", plan.Label)
	}
}

// Alpha-in-frame sources (SLR passthrough/mkx: HasAlpha set by the volume
// scanner's filename detection over a plain yuv420p stream) get the "alpha"
// name token so the scanner's filename-based alpha detection re-flags
// has_alpha on the output at every rescan. Plain sources keep the bare name.
func TestPlanTranscodeAlphaFilename(t *testing.T) {
	f := testFile(8192, 4096)
	f.HasAlpha = true
	f.VideoProjection = "fisheye190"
	target, ok := TranscodeTargetForDevice("metaquest2_medium")
	if !ok {
		t.Fatal("missing target")
	}
	plan := PlanTranscode(target, f, "realvr-327440")
	if !plan.PreserveAlpha {
		t.Fatalf("PreserveAlpha must be set for an alpha source")
	}
	want := "XBVR_transcode_metaquest2_medium_realvr-327440_hevc_3072-fisheye190_alpha.mp4"
	if plan.OutFilename != want {
		t.Fatalf("alpha filename: got %q, want %q", plan.OutFilename, want)
	}

	f.HasAlpha = false
	plan = PlanTranscode(target, f, "slr-plain")
	if plan.PreserveAlpha {
		t.Fatalf("PreserveAlpha must stay false for a plain source")
	}
	want = "XBVR_transcode_metaquest2_medium_slr-plain_hevc_3072-fisheye190.mp4"
	if plan.OutFilename != want {
		t.Fatalf("plain filename: got %q, want %q", plan.OutFilename, want)
	}
}

func TestTranscodeTargetForDevice(t *testing.T) {
	if _, ok := TranscodeTargetForDevice("nope"); ok {
		t.Fatalf("unknown device must not resolve")
	}
	for _, tgt := range TranscodeTargets() {
		if got, ok := TranscodeTargetForDevice(tgt.Device); !ok || got.Device != tgt.Device {
			t.Fatalf("round-trip failed for %q", tgt.Device)
		}
	}
	if fam := TranscodeFamilyForDevice("metaquest2_low"); fam.Device != "quest2" {
		t.Fatalf("metaquest2_low family: got %q, want quest2", fam.Device)
	}
	if fam := TranscodeFamilyForDevice("metaquest3"); fam.Device != "quest3" {
		t.Fatalf("metaquest3 family: got %q, want quest3", fam.Device)
	}
}

// The authoritative per-tier display data (height/fps/level/label) must be
// derived correctly from the tier caps. maxHeight is the Y-axis (height).
func TestTranscodeTargetDisplayData(t *testing.T) {
	cases := []struct {
		device     string
		wantHeight int
		wantFPS    float64
		wantLevel  string
		wantLabel  string
	}{
		// The "(up to Xp@Y)" pair is the simultaneously-achievable combo:
		// very high's 4096p headline is the ≤60 band (at 120 the envelope
		// limits to 2816p), while TargetFPS stays 120 (fps kept).
		{"metaquest2_very_high", 4096, 120, "L6.1", "Meta Quest 2 - Very High (up to 4096p@60)"},
		{"metaquest2_high", 3840, 60, "L6.1", "Meta Quest 2 - High (up to 3840p@60)"},
		{"metaquest2_medium_plus", 3072, 60, "L6.1", "Meta Quest 2 - Medium+ (up to 3072p@60)"},
		{"metaquest2_medium", 3072, 30, "L6.0", "Meta Quest 2 - Medium (up to 3072p@30)"},
		{"metaquest2_low", 2048, 60, "L5.1", "Meta Quest 2 - Low (up to 2048p@60)"},
		{"metaquest2_ultra_low", 2048, 30, "L5.0", "Meta Quest 2 - Ultra Low (up to 2048p@30)"},
		{"metaquest3", 4096, 120, "L6.2", "Meta Quest 3 (up to 4096p@120)"},
	}
	for _, c := range cases {
		t.Run(c.device, func(t *testing.T) {
			tgt, ok := TranscodeTargetForDevice(c.device)
			if !ok {
				t.Fatalf("unknown device %q", c.device)
			}
			if h := tgt.MaxHeight(); h != c.wantHeight {
				t.Fatalf("MaxHeight = %d, want %d", h, c.wantHeight)
			}
			if f := tgt.TargetFPS(); f != c.wantFPS {
				t.Fatalf("TargetFPS = %v, want %v", f, c.wantFPS)
			}
			if l := tgt.HevcLevelLabel(); l != c.wantLevel {
				t.Fatalf("HevcLevelLabel = %q, want %q", l, c.wantLevel)
			}
			if label := tgt.DisplayName(); label != c.wantLabel {
				t.Fatalf("DisplayName = %q, want %q", label, c.wantLabel)
			}
			if tgt.Hint == "" {
				t.Fatalf("Hint must not be empty")
			}
		})
	}
}

func TestHevcLevelIDC(t *testing.T) {
	cases := []struct {
		w, h  int
		fps   float64
		max   int
		want  int
	}{
		{4096, 2048, 30, hevcLevel62, hevcLevel50},
		{4096, 2048, 60, hevcLevel62, hevcLevel51},
		{4096, 2048, 120, hevcLevel62, hevcLevel52},
		{6144, 3072, 30, hevcLevel62, hevcLevel60},  // PS exceeds L5.x → 6.0
		{6144, 3072, 60, hevcLevel62, hevcLevel61},
		{7680, 3840, 60, hevcLevel62, hevcLevel61},
		{8192, 4096, 90, hevcLevel62, hevcLevel62},
		{8192, 4096, 120, hevcLevel62, hevcLevel62},
		{4096, 2048, 30, hevcLevel50, hevcLevel50},  // clamped to tier max
		{8192, 4096, 60, hevcLevel51, hevcLevel51},  // clamped up to max
	}
	for _, c := range cases {
		if got := HevcLevelIDC(c.w, c.h, c.fps, c.max); got != c.want {
			t.Fatalf("HevcLevelIDC(%dx%d@%v, max %d) = %d, want %d", c.w, c.h, c.fps, c.max, got, c.want)
		}
	}
}
