package tasks

import (
	"context"
	"testing"
	"time"

	"github.com/xbapps/xbvr/pkg/config"
	"github.com/xbapps/xbvr/pkg/models"
)

// resetTranscodeQueueForTest isolates the in-memory queue between test cases.
// It waits for any straggler dispatcher goroutine to settle, overrides the
// ffmpeg executor with a no-op, and clears all queue state, so queue
// bookkeeping (dedup/promotion/processAll) can be exercised without touching
// the DB or running a real transcode.
func resetTranscodeQueueForTest(t *testing.T) {
	t.Helper()
	waitForQueueIdle()
	transcodeQueue.Lock()
	transcodeQueue.items = nil
	transcodeQueue.queued = make(map[string]bool)
	transcodeQueue.inFlightItems = make(map[string]transcodeItem)
	transcodeQueue.progressByVariant = make(map[string]transcodeProgress)
	transcodeQueue.stop = false
	transcodeQueue.processAll = false
	transcodeQueue.status = TranscodeQueueStatus{}
	transcodeQueue.Unlock()
	transcodeActiveMu.Lock()
	activeTranscodes = 0
	transcodeActiveMu.Unlock()
	transcodePlanExec = func(context.Context, transcodeItem) error { return nil }
	t.Cleanup(func() { transcodePlanExec = executeTranscodePlan })
}

// waitForQueueIdle blocks until no transcode dispatcher goroutine is in
// flight, so a fresh assertion never races a completion from a prior case.
func waitForQueueIdle() {
	for i := 0; i < 2000; i++ {
		transcodeActiveMu.RLock()
		n := activeTranscodes
		transcodeActiveMu.RUnlock()
		if n == 0 {
			return
		}
		time.Sleep(time.Millisecond)
	}
}

// holdConcurrencySlot simulates a single running transcode filling the only
// concurrency slot, so `dispatchTranscodes` returns early and the queued items
// stay in transcodeQueue.items for deterministic bookkeeping assertions.
func holdConcurrencySlot() {
	config.Config.Library.Transcoding.Concurrency = 1
	transcodeActiveMu.Lock()
	activeTranscodes = 1
	transcodeActiveMu.Unlock()
}

func testVariantItem(t *testing.T, fileID, scenePK uint, sceneID, device string, manual bool) transcodeItem {
	t.Helper()
	target, ok := models.TranscodeTargetForDevice(device)
	if !ok {
		t.Fatalf("unknown device %q", device)
	}
	f := models.File{ID: fileID}
	scene := models.Scene{ID: scenePK, SceneID: sceneID}
	return transcodeItem{scene: scene, file: f, plan: target.PlanTranscode(f, sceneID), manual: manual}
}

func queueLen() (items int) {
	transcodeQueue.Lock()
	defer transcodeQueue.Unlock()
	return len(transcodeQueue.items)
}

func queueFront() transcodeItem {
	transcodeQueue.Lock()
	defer transcodeQueue.Unlock()
	return transcodeQueue.items[0]
}

func TestTranscodeQueueVariantsPerFile(t *testing.T) {
	resetTranscodeQueueForTest(t)
	holdConcurrencySlot() // block dispatch from draining the queue mid-assertion
	f, p := 87, uint(1)
	ctx := context.Background()

	// Same source file, two quality levels → both queue.
	if n := enqueueTranscodes(ctx, []transcodeItem{testVariantItem(t, uint(f), p, "slr-1", "metaquest2_high", true)}, true); n != 1 {
		t.Fatalf("high variant: queued %d, want 1", n)
	}
	if n := enqueueTranscodes(ctx, []transcodeItem{testVariantItem(t, uint(f), p, "slr-1", "metaquest2_low", true)}, true); n != 1 {
		t.Fatalf("low variant: queued %d, want 1 (same file, different quality must coexist)", n)
	}
	if got := queueLen(); got != 2 {
		t.Fatalf("queue has %d items, want 2 variants", got)
	}

	// True duplicate (same variant) → rejected.
	if n := enqueueTranscodes(ctx, []transcodeItem{testVariantItem(t, uint(f), p, "slr-1", "metaquest2_high", true)}, true); n != 0 {
		t.Fatalf("duplicate variant: queued %d, want 0", n)
	}
	if got := queueLen(); got != 2 {
		t.Fatalf("queue has %d items, want still 2", got)
	}
}

func TestTranscodeQueueManualPromotesBatchVariant(t *testing.T) {
	resetTranscodeQueueForTest(t)
	holdConcurrencySlot() // keep the batch queued so promotion can be observed
	f, p := uint(87), uint(1)
	ctx := context.Background()

	// Batch (auto) holds the same variant plus a different variant of the
	// same file plus an unrelated file.
	enqueueTranscodes(ctx, []transcodeItem{
		testVariantItem(t, f, p, "slr-1", "metaquest2_high", false),
		testVariantItem(t, f, p, "slr-1", "metaquest3", false),
		testVariantItem(t, 99, 2, "slr-2", "metaquest2_high", false),
	}, false)
	if got := queueLen(); got != 3 {
		t.Fatalf("batch: queue has %d items, want 3", got)
	}

	// Manual trigger for the high variant: it is promoted out of the batch
	// and re-inserted at the front as manual. The other variants are
	// untouched (different quality for the same file coexists).
	if n := enqueueTranscodes(ctx, []transcodeItem{testVariantItem(t, f, p, "slr-1", "metaquest2_high", true)}, true); n != 1 {
		t.Fatalf("promotion: queued %d, want 1", n)
	}
	if got := queueLen(); got != 3 {
		t.Fatalf("promotion: queue has %d items, want 3", got)
	}
	front := queueFront()
	if !front.manual || front.file.ID != f || front.plan.Device != "metaquest2_high" {
		t.Fatalf("front item: manual=%v file=%d device=%s; want manual variant of file %d at metaquest2_high",
			front.manual, front.file.ID, front.plan.Device, f)
	}

	// After promotion, the same manual variant is a true duplicate again.
	if n := enqueueTranscodes(ctx, []transcodeItem{testVariantItem(t, f, p, "slr-1", "metaquest2_high", true)}, true); n != 0 {
		t.Fatalf("post-promotion duplicate: queued %d, want 0", n)
	}
}

func TestTranscodeQueueFreshRunMode(t *testing.T) {
	resetTranscodeQueueForTest(t)
	ctx := context.Background()

	// Fresh manual run: processAll must be false (manual-only).
	enqueueTranscodes(ctx, []transcodeItem{testVariantItem(t, 1, 1, "slr-1", "metaquest2_high", true)}, true)
	if transcodeQueue.processAll {
		t.Fatalf("manual-started run must be processAll=false")
	}
	resetTranscodeQueueForTest(t)

	// Fresh auto run: processAll=true.
	enqueueTranscodes(ctx, []transcodeItem{testVariantItem(t, 1, 1, "slr-1", "metaquest2_high", false)}, false)
	if !transcodeQueue.processAll {
		t.Fatalf("auto-started run must be processAll=true")
	}
	resetTranscodeQueueForTest(t)
}

func TestHevcRateControlArgs(t *testing.T) {
	// Verifies the rate-control math in hevcRateControlArgs against the
	// documented examples. Factor = (outW*outH*outFPS)/(srcW*srcH*srcFPS);
	// target = srcBitrate*factor; ceiling = min(srcBitrate, target*2);
	// bufsize = ceiling*1.5.
	cases := []struct {
		name string
		src  models.File
		plan models.TranscodePlan
		want []string
	}{
		{
			// 1024x512@120 at 60Mbps -> 1024x512@60: factor 0.5 -> 30M/60M/90M.
			name: "halve-fps",
			src:  models.File{VideoWidth: 1024, VideoHeight: 512, VideoAvgFrameRateVal: 120, VideoBitRate: 60_000_000},
			plan: models.TranscodePlan{Width: 1024, Height: 512, FPS: 60},
			want: []string{"-b:v", "30000K", "-maxrate", "60000K", "-bufsize", "90000K"},
		},
		{
			// 8192x4096@60 at 83Mbps -> 4096x2048@60: factor 0.25 -> ~21M/42M/63M.
			name: "quarter-pixels",
			src:  models.File{VideoWidth: 8192, VideoHeight: 4096, VideoAvgFrameRateVal: 60, VideoBitRate: 83_000_000},
			plan: models.TranscodePlan{Width: 4096, Height: 2048, FPS: 60},
			want: []string{"-b:v", "20750K", "-maxrate", "41500K", "-bufsize", "62250K"},
		},
		{
			// No downscale, same fps: bitrate unchanged.
			name: "unchanged",
			src:  models.File{VideoWidth: 4096, VideoHeight: 2048, VideoAvgFrameRateVal: 60, VideoBitRate: 12_000_000},
			plan: models.TranscodePlan{Width: 4096, Height: 2048, FPS: 60},
			want: []string{"-b:v", "12000K", "-maxrate", "12000K", "-bufsize", "18000K"},
		},
		{
			// Source bitrate unknown -> no rate-control flags.
			name: "no-bitrate",
			src:  models.File{VideoWidth: 8192, VideoHeight: 4096, VideoAvgFrameRateVal: 60, VideoBitRate: 0},
			plan: models.TranscodePlan{Width: 4096, Height: 2048, FPS: 60},
			want: nil,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := hevcRateControlArgs(t.Context(), c.src, c.plan)
			if c.want == nil {
				if got != nil {
					t.Fatalf("expected nil, got %v", got)
				}
				return
			}
			if len(got) != len(c.want) {
				t.Fatalf("got %v, want %v", got, c.want)
			}
			for i := range got {
				if got[i] != c.want[i] {
					t.Fatalf("got %v, want %v", got, c.want)
				}
			}
		})
	}
}

func TestTranscodeScalers(t *testing.T) {
	// The scaler list must always offer lanczos (the default) and the values
	// must be the literal libswscale flags= names.
	values := []string{}
	for _, s := range transcodeScalers() {
		values = append(values, s.Value)
		if s.Display == "" {
			t.Fatalf("scaler %q has empty display text", s.Value)
		}
	}
	if !IsValidTranscodeScaler("lanczos") {
		t.Fatalf("lanczos must remain a valid scaler (and is the documented default); got %v", values)
	}
	if IsValidTranscodeScaler("not-a-scaler") {
		t.Fatalf("unknown scaler must be rejected")
	}
	if effectiveTranscodeScaler() != "lanczos" {
		t.Fatalf("default effective scaler should be lanczos, got %q", effectiveTranscodeScaler())
	}
}

func TestScalerFilterArgs(t *testing.T) {
	// The scaler filter chain should honor the configured scaler in the scale
	// filter, apply the plan's fps filter, and end with the encoder's pixfmt.
	config.Config.Library.Transcoding.Scaler = "bilinear"
	t.Cleanup(func() { config.Config.Library.Transcoding.Scaler = "lanczos" })

	plan := models.TranscodePlan{
		Width: 4096, Height: 2048, Downscale: true, FPSFilter: "framestep=2",
	}
	got := scalerFilterArgs(plan, "p010le")
	want := "scale=4096:2048:flags=bilinear,framestep=2,format=p010le"
	if got != want {
		t.Fatalf("scalerFilterArgs:\n got %q\nwant %q", got, want)
	}

	// No downscale, no fps filter -> only the format.
	plan = models.TranscodePlan{Width: 8192, Height: 4096, Downscale: false}
	if got := scalerFilterArgs(plan, "nv12"); got != "format=nv12" {
		t.Fatalf("no-downscale chain: got %q", got)
	}
}
