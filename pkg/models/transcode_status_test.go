package models

import (
	"testing"
)

var (
	targetQ2High, _   = TranscodeTargetForDevice("metaquest2_high")
	targetQ2Medium, _ = TranscodeTargetForDevice("metaquest2_medium")
	targetQ2Low, _    = TranscodeTargetForDevice("metaquest2_low")
	targetQ3, _       = TranscodeTargetForDevice("metaquest3")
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

func TestClassifyFileAspectGate(t *testing.T) {
	f := testFile(1920, 1080) // 16:9 — non-VR
	if got := ClassifyFile(f, targetQ2High); got != TranscodeStatusBlue {
		t.Fatalf("16:9: got %d, want blue (%d)", got, TranscodeStatusBlue)
	}
	// 2:1 ±0.05 → ratio 1.95 still VR.
	f = testFile(4096, 2100) // 1.950
	if got := ClassifyFile(f, targetQ2High); got == TranscodeStatusBlue {
		t.Fatalf("ratio 1.95 within tolerance must not be blue")
	}
	// Outside tolerance → blue.
	f = testFile(4096, 2103) // ≈1.9487
	if got := ClassifyFile(f, targetQ2High); got != TranscodeStatusBlue {
		t.Fatalf("ratio 1.9487 outside tolerance: got %d, want blue", got)
	}
	// Unprobed → none.
	if got := ClassifyFile(File{Type: "video"}, targetQ2High); got != TranscodeStatusNone {
		t.Fatalf("unprobed: got %d, want none", got)
	}
}

func TestClassifyFileRed(t *testing.T) {
	// Unsupported codec (AV1/VP9).
	f := testFile(4096, 2048)
	f.VideoCodecName = "av1"
	if got := ClassifyFile(f, targetQ2High); got != TranscodeStatusRed {
		t.Fatalf("av1: got %d, want red", got)
	}
	// HEVC level above the target's max (6.2 > 6.1).
	f = testFile(4096, 2048)
	f.VideoLevel = 186
	if got := ClassifyFile(f, targetQ2High); got != TranscodeStatusRed {
		t.Fatalf("L6.2 on quest2-high: got %d, want red", got)
	}
	// The whole library's L6.1 is only *orange* on quest2-high …
	f = testFile(4096, 2048)
	if got := ClassifyFile(f, targetQ2High); got != TranscodeStatusOrange {
		t.Fatalf("L6.1 8-bit on quest2-high: got %d, want orange", got)
	}
	// … but red on the stricter targets (medium L5.2, low L5.1).
	if got := ClassifyFile(f, targetQ2Medium); got != TranscodeStatusRed {
		t.Fatalf("L6.1 on quest2-medium: got %d, want red", got)
	}
	if got := ClassifyFile(f, targetQ2Low); got != TranscodeStatusRed {
		t.Fatalf("L6.1 on quest2-low: got %d, want red", got)
	}
	// Bitrate > 80 Mbps.
	f = testFile(4096, 2048)
	f.VideoBitRate = 81_000_000
	if got := ClassifyFile(f, targetQ2High); got != TranscodeStatusRed {
		t.Fatalf("81 Mbps: got %d, want red", got)
	}
	// fps > 60 and width > cap (Quest 2: 4096, Quest 3: 6688).
	f = testFile(6144, 3072)
	f.VideoAvgFrameRateVal = 90
	if got := ClassifyFile(f, targetQ2High); got != TranscodeStatusRed {
		t.Fatalf("6144@90 on quest2: got %d, want red", got)
	}
	if got := ClassifyFile(f, targetQ3); got == TranscodeStatusRed {
		t.Fatalf("6144@90 fits quest3's 6688 cap: got %d, must not be red", got)
	}
	// fps ≤ 60 and width ≥ 8192 (both devices).
	f = testFile(8192, 4096)
	if got := ClassifyFile(f, targetQ3); got != TranscodeStatusRed {
		t.Fatalf("8192@60: got %d, want red", got)
	}
}

func TestClassifyFileGreen(t *testing.T) {
	green := func(w, h int, fps float64) File {
		f := testFile(w, h)
		f.VideoProfile = "Main 10"
		f.VideoBitDepth = 10
		f.VideoPixFmt = "yuv420p10le"
		f.VideoLevel = hevcLevel51
		f.VideoAvgFrameRateVal = fps
		return f
	}
	// Compliant Quest 2 file.
	if got := ClassifyFile(green(4096, 2048, 60), targetQ2High); got != TranscodeStatusGreen {
		t.Fatalf("4096 Main10 L5.1 10-bit @60: got %d, want green", got)
	}
	// Level ≤ 5.1 counts (not only exactly 5.1): L5.0 is fine too.
	f := green(4096, 2048, 60)
	f.VideoLevel = 150
	if got := ClassifyFile(f, targetQ2High); got != TranscodeStatusGreen {
		t.Fatalf("L5.0 must be green: got %d", got)
	}
	// 8-bit Main is not green (banding) → orange.
	f = green(4096, 2048, 60)
	f.VideoBitDepth = 8
	f.VideoProfile = "Main"
	if got := ClassifyFile(f, targetQ2High); got != TranscodeStatusOrange {
		t.Fatalf("8-bit Main: got %d, want orange", got)
	}
	// Width not a multiple of 512 → orange.
	f = green(4000, 2000, 60)
	if got := ClassifyFile(f, targetQ2High); got != TranscodeStatusOrange {
		t.Fatalf("4000-wide: got %d, want orange", got)
	}
	// fps ≤ 60: green width cap is exclusive (< 8000 on Q2, < 8192 on Q3).
	f = green(8000, 4000, 60)
	if got := ClassifyFile(f, targetQ2High); got != TranscodeStatusOrange {
		t.Fatalf("8000-wide on quest2: got %d, want orange", got)
	}
	if got := ClassifyFile(f, targetQ3); got != TranscodeStatusOrange {
		t.Fatalf("8000-wide on quest3: got %d, want orange (not a 512 multiple)", got)
	}
	// On Quest 3 an L6.1 Main10 at 7680 is green.
	f = green(7680, 3840, 60)
	f.VideoLevel = hevcLevel61
	if got := ClassifyFile(f, targetQ3); got != TranscodeStatusGreen {
		t.Fatalf("7680 Main10 L6.1 on quest3: got %d, want green", got)
	}
	// >60 fps green width caps: ≤4096 on Q2, ≤6688 on Q3.
	f = green(6144, 3072, 90)
	if got := ClassifyFile(f, targetQ2High); got != TranscodeStatusRed {
		t.Fatalf("6144@90 on quest2: got %d, want red", got)
	}
	if got := ClassifyFile(f, targetQ3); got != TranscodeStatusGreen {
		t.Fatalf("6144@90 Main10 L6.1 on quest3: got %d, want green", got)
	}
}

func TestSceneTranscodeStatus(t *testing.T) {
	files := []File{
		{Type: "video", TranscodeStatus: int(TranscodeStatusRed)},
		{Type: "video", TranscodeStatus: int(TranscodeStatusGreen)},
		{Type: "script"},
	}
	// Best available = the green variant wins.
	if got := SceneTranscodeStatus(files); got != TranscodeStatusGreen {
		t.Fatalf("got %d, want green", got)
	}
	if got := SceneTranscodeStatus(nil); got != TranscodeStatusNone {
		t.Fatalf("empty: got %d, want none", got)
	}
}

func TestPlanTranscodeWidthCaps(t *testing.T) {
	// 8K60 on quest2-high: cap 8191→floor 8192-512? No — cap is floorTo512(8191)=7680…
	// The red threshold is exclusive (≥8192 red), so 8192 must transcode down.
	f := testFile(8192, 4096)
	plan := targetQ2High.PlanTranscode(f, "slr-1")
	if plan.NoOp {
		t.Fatalf("8192@60 must need transcode: %s", plan.Reason)
	}
	if plan.Width != 7680 || plan.Height != 3840 || !plan.Downscale {
		t.Fatalf("8192@60 on quest2-high: got %dx%d, want 7680x3840", plan.Width, plan.Height)
	}
	// >60 fps: cap 4096.
	f = testFile(6144, 3072)
	f.VideoAvgFrameRateVal = 90
	plan = targetQ2High.PlanTranscode(f, "slr-2")
	if plan.Width != 4096 || plan.Height != 2048 {
		t.Fatalf("6144@90 on quest2-high: got %dx%d, want 4096x2048", plan.Width, plan.Height)
	}
	// Quest 3: 6144@90 fits under 6688 → codec/profile conversion only, no scale.
	plan = targetQ3.PlanTranscode(f, "slr-2")
	if plan.Width != 6144 || plan.Downscale {
		t.Fatalf("6144@90 on quest3: got %dx%d downscale=%v, want 6144x3072 no scale", plan.Width, plan.Height, plan.Downscale)
	}
	// Non-512 width below the cap still floors down (3000 → 2560).
	f = testFile(3000, 1500)
	plan = targetQ2High.PlanTranscode(f, "slr-3")
	if plan.Width != 2560 || plan.Height != 1280 {
		t.Fatalf("3000-wide: got %dx%d, want 2560x1280", plan.Width, plan.Height)
	}
	// Exact multiple stays.
	f = testFile(6144, 3072)
	plan = targetQ2High.PlanTranscode(f, "slr-4")
	if plan.Width != 6144 || plan.Downscale {
		t.Fatalf("6144 (multiple of 512): got %dx%d downscale=%v, want unchanged", plan.Width, plan.Height, plan.Downscale)
	}
}

func TestPlanTranscodeLevelTargets(t *testing.T) {
	// Medium (L5.2): an L6.1 8K60 file must come down to ≤4096-wide.
	f := testFile(8192, 4096)
	plan := targetQ2Medium.PlanTranscode(f, "slr-5")
	if plan.NoOp || plan.Width > 4096 {
		t.Fatalf("8192@60 on medium: got %dx%d, want ≤4096-wide", plan.Width, plan.Height)
	}
	if plan.Width != 4096 || plan.Height != 2048 {
		t.Fatalf("8192@60 on medium: got %dx%d, want 4096x2048", plan.Width, plan.Height)
	}
	// Low (L5.1) with 90 fps: level sample rate forces a deeper shrink.
	f = testFile(6144, 3072)
	f.VideoAvgFrameRateVal = 90
	plan = targetQ2Low.PlanTranscode(f, "slr-6")
	if plan.Width > 3072 {
		t.Fatalf("6144@90 on low: got %dx%d, want ≤3072-wide", plan.Width, plan.Height)
	}
	if plan.FPS != 90 {
		t.Fatalf("fps must be kept when a resolution tradeoff suffices: got %v", plan.FPS)
	}
	// NoOp paths.
	f = testFile(1920, 1080)
	if plan := targetQ2High.PlanTranscode(f, "slr-7"); !plan.NoOp {
		t.Fatalf("blue file must be NoOp")
	}
	green := testFile(4096, 2048)
	green.VideoProfile = "Main 10"
	green.VideoBitDepth = 10
	green.VideoLevel = hevcLevel51
	if plan := targetQ2High.PlanTranscode(green, "slr-8"); !plan.NoOp {
		t.Fatalf("green file must be NoOp")
	}
}

func TestPlanTranscodeFilenameAndLabel(t *testing.T) {
	f := testFile(8192, 4096)
	f.HasAlpha = true
	plan := targetQ2High.PlanTranscode(f, "slr-1234")
	want := "XBVR_transcode_metaquest2_high_slr-1234_hevc_3840-180_sbs.mp4"
	if plan.OutFilename != want {
		t.Fatalf("filename: got %q, want %q", plan.OutFilename, want)
	}
	if plan.Label != "Quest 2 high (3840p)" {
		t.Fatalf("label: got %q", plan.Label)
	}
	if !plan.PreserveAlpha {
		t.Fatalf("alpha flag must carry over")
	}
	if plan.OutDir != f.Path {
		t.Fatalf("output must live next to the source")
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
}
