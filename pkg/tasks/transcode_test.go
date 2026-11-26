package tasks

import (
	"context"
	"errors"
	"testing"

	"github.com/xbapps/xbvr/pkg/config"
	"github.com/xbapps/xbvr/pkg/models"
)

// testPlanExec is a safe stand-in for the real transcode executor so that any
// dispatcher goroutine which happens to run during a test never touches the
// DB or ffmpeg. The queue tests only exercise bookkeeping/ordering, so this is
// installed for the whole test binary.
func testPlanExec(context.Context, transcodeItem) error { return nil }

func TestMain(m *testing.M) {
	transcodePlanExec = testPlanExec
	// Never spawn real workers during queue tests.
	transcodeQueue.Lock()
	transcodeQueue.noDispatch = true
	transcodeQueue.Unlock()
	m.Run()
}

// resetTranscodeQueueForTest isolates the in-memory queue between test cases.
// The dispatcher is disabled via noDispatch (see TestMain), so items stay in
// transcodeQueue.items for assertions.
func resetTranscodeQueueForTest() {
	transcodeQueue.Lock()
	defer transcodeQueue.Unlock()
	transcodeQueue.items = nil
	transcodeQueue.queued = make(map[string]bool)
	transcodeQueue.inFlightItems = make(map[string]transcodeItem)
	transcodeQueue.progressByVariant = make(map[string]transcodeProgress)
	transcodeQueue.stop = false
	transcodeQueue.processAll = false
	transcodeQueue.status = TranscodeQueueStatus{}
	transcodeActiveMu.Lock()
	activeTranscodes = 1_000_000 // keep the slot counter positive as simulated completions decrement it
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
	it := transcodeItem{scene: scene, file: f, plan: target.PlanTranscode(f, sceneID), manual: manual}
	it.expectedBitrate = itemTargetBitrate(it)
	return it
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
	resetTranscodeQueueForTest()
	f, p := 87, uint(1)

	// Same source file, two quality levels → both queue.
	if n := enqueueTranscodes(t.Context(), []transcodeItem{testVariantItem(t, uint(f), p, "slr-1", "metaquest2_high", true)}, true); n != 1 {
		t.Fatalf("high variant: queued %d, want 1", n)
	}
	if n := enqueueTranscodes(t.Context(), []transcodeItem{testVariantItem(t, uint(f), p, "slr-1", "metaquest2_low", true)}, true); n != 1 {
		t.Fatalf("low variant: queued %d, want 1 (same file, different quality must coexist)", n)
	}
	if got := queueLen(); got != 2 {
		t.Fatalf("queue has %d items, want 2 variants", got)
	}

	// True duplicate (same variant) → rejected.
	if n := enqueueTranscodes(t.Context(), []transcodeItem{testVariantItem(t, uint(f), p, "slr-1", "metaquest2_high", true)}, true); n != 0 {
		t.Fatalf("duplicate variant: queued %d, want 0", n)
	}
	if got := queueLen(); got != 2 {
		t.Fatalf("queue has %d items, want still 2", got)
	}
}

func TestTranscodeQueueManualPromotesBatchVariant(t *testing.T) {
	resetTranscodeQueueForTest()
	f, p := uint(87), uint(1)

	// Batch (auto) holds the same variant plus a different variant of the
	// same file plus an unrelated file.
	enqueueTranscodes(t.Context(), []transcodeItem{
		testVariantItem(t, f, p, "slr-1", "metaquest2_high", false),
		testVariantItem(t, f, p, "slr-1", "metaquest3", false),
		testVariantItem(t, 99, 2, "slr-2", "metaquest2_high", false),
	}, false)
	if got := queueLen(); got != 3 {
		t.Fatalf("batch: queue has %d items, want 3", got)
	}

	// Manual trigger for the high variant: it is promoted out of the batch
	// and re-inserted as a manual item. The other variants are untouched
	// (different quality for the same file coexists).
	if n := enqueueTranscodes(t.Context(), []transcodeItem{testVariantItem(t, f, p, "slr-1", "metaquest2_high", true)}, true); n != 1 {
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
	if n := enqueueTranscodes(t.Context(), []transcodeItem{testVariantItem(t, f, p, "slr-1", "metaquest2_high", true)}, true); n != 0 {
		t.Fatalf("post-promotion duplicate: queued %d, want 0", n)
	}
}

// queueItem makes a transcodeItem with the given source data so that
// itemTargetBitrate computes the desired predicted bitrate (bps). This lets us
// assert real ordering without hitting the DB: bitrate = srcBits * (outPx*fps /
// srcPx*fps).
func queueItem(fileID uint, srcBits int, srcW, srcH int, srcFPS float64, plan models.TranscodePlan, manual bool) transcodeItem {
	it := transcodeItem{
		file:   models.File{ID: fileID, VideoBitRate: srcBits, VideoWidth: srcW, VideoHeight: srcH, VideoAvgFrameRateVal: srcFPS},
		plan:   plan,
		manual: manual,
	}
	it.expectedBitrate = itemTargetBitrate(it)
	return it
}

func (it transcodeItem) fileID() int { return int(it.file.ID) }

func orderOf(items []transcodeItem) []int {
	ids := make([]int, len(items))
	for i, it := range items {
		ids[i] = it.fileID()
	}
	return ids
}

func TestTranscodeQueueOrderingManualFirstThenBitrate(t *testing.T) {
	// The canonical example: a 10M manual plus a 5M auto in the queue; adding
	// a 12M manual must slot it between the two (position 2, still in front of
	// the 5M auto).
	resetTranscodeQueueForTest()
	enqueueTranscodes(t.Context(), []transcodeItem{
		queueItem(10, 10_000_000, 1024, 512, 60, models.TranscodePlan{Width: 1024, Height: 512, FPS: 60}, false), // 10M auto
	}, false)
	enqueueTranscodes(t.Context(), []transcodeItem{
		queueItem(5, 5_000_000, 1024, 512, 60, models.TranscodePlan{Width: 1024, Height: 512, FPS: 60}, true), // 5M manual
	}, true)
	enqueueTranscodes(t.Context(), []transcodeItem{
		queueItem(12, 12_000_000, 1024, 512, 60, models.TranscodePlan{Width: 1024, Height: 512, FPS: 60}, true), // 12M manual
	}, true)

	want := []int{5, 12, 10} // file IDs in expected order: 5M manual, 12M manual, 10M auto
	transcodeQueue.Lock()
	got := orderOf(transcodeQueue.items)
	transcodeQueue.Unlock()
	if len(got) != len(want) {
		t.Fatalf("queue ordering: got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("queue ordering: got %v, want %v", got, want)
		}
	}
}

func TestSortTranscodeItems(t *testing.T) {
	// Unit-test the comparator directly: manual first, then bitrate ascending
	// within each group.
	items := []transcodeItem{
		{file: models.File{ID: 1}, manual: false, expectedBitrate: 10_000_000},
		{file: models.File{ID: 2}, manual: false, expectedBitrate: 5_000_000},
		{file: models.File{ID: 3}, manual: true, expectedBitrate: 12_000_000},
		{file: models.File{ID: 4}, manual: true, expectedBitrate: 8_000_000},
		{file: models.File{ID: 5}, manual: false, expectedBitrate: 1_000_000},
	}
	sortTranscodeItems(items)
	// Manual group [3(8M),4(12M)] then auto group [5(1M),2(5M),1(10M)].
	want := []int{4, 3, 5, 2, 1}
	got := orderOf(items)
	if len(got) != len(want) {
		t.Fatalf("sort: got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("sort: got %v, want %v", got, want)
		}
	}
}

func TestTranscodeQueueFreshRunMode(t *testing.T) {
	// A fresh run (nothing in flight — the fresh test, see enqueueTranscodes)
	// started by a manual trigger: processAll must be false (manual-only).
	resetTranscodeQueueForTest()
	enqueueTranscodes(t.Context(), []transcodeItem{testVariantItem(t, 1, 1, "slr-1", "metaquest2_high", true)}, true)
	if transcodeQueue.processAll {
		t.Fatalf("manual-started run must be processAll=false")
	}
	resetTranscodeQueueForTest()

	// Fresh auto run: processAll=true.
	enqueueTranscodes(t.Context(), []transcodeItem{testVariantItem(t, 1, 1, "slr-1", "metaquest2_high", false)}, false)
	if !transcodeQueue.processAll {
		t.Fatalf("auto-started run must be processAll=true")
	}
	resetTranscodeQueueForTest()

	// An enqueue while an item is in flight is NOT fresh: the counters
	// accumulate onto the running batch instead of resetting it.
	running := testVariantItem(t, 9, 9, "slr-9", "metaquest2_high", true)
	transcodeQueue.Lock()
	transcodeQueue.inFlightItems[variantKey(running)] = running
	transcodeQueue.status.Total = 2
	transcodeQueue.status.Remaining = 1
	transcodeQueue.Unlock()
	enqueueTranscodes(t.Context(), []transcodeItem{testVariantItem(t, 1, 1, "slr-1", "metaquest2_high", false)}, false)
	transcodeQueue.Lock()
	defer transcodeQueue.Unlock()
	if transcodeQueue.status.Total != 3 || transcodeQueue.status.Remaining != 2 || !transcodeQueue.status.Running {
		t.Fatalf("append to a running run must accumulate counters: %+v", transcodeQueue.status)
	}
}

// Regression for the queue wedge: Stop retains manual items and latches
// stop=true; the old fresh test ("queue was empty") could never clear that
// latch, so nothing ever dispatched again. The run must close out when its
// last worker completes (stop latch released, status/idle counters reset),
// and the next enqueue onto the now-idle queue must start a fresh run that
// includes the retained item.
func TestTranscodeQueueResumesAfterStop(t *testing.T) {
	resetTranscodeQueueForTest()
	transcodeActiveMu.Lock()
	activeTranscodes = 1 // the simulated in-flight item below
	transcodeActiveMu.Unlock()

	manual := testVariantItem(t, 1, 1, "slr-1", "metaquest2_high", true)
	if n := enqueueTranscodes(t.Context(), []transcodeItem{manual}, true); n != 1 {
		t.Fatalf("manual enqueue: queued %d, want 1", n)
	}
	// The dispatcher is disabled in tests: register the item as in flight
	// (dispatchTranscodes does this before spawning the worker in prod).
	transcodeQueue.Lock()
	transcodeQueue.items = nil
	transcodeQueue.inFlightItems[variantKey(manual)] = manual
	transcodeQueue.Unlock()

	StopTranscodeGeneration(t.Context())
	transcodeOne(t.Context(), manual) // stop requested → abort + requeue

	transcodeQueue.Lock()
	if len(transcodeQueue.items) != 1 || !transcodeQueue.items[0].manual {
		t.Fatalf("the manual item must survive the stop as queued work")
	}
	if transcodeQueue.stop {
		t.Fatalf("the ended run must release the stop latch")
	}
	if transcodeQueue.status.Running || transcodeQueue.status.Stopping {
		t.Fatalf("idle queue must not report a run: %+v", transcodeQueue.status)
	}
	if transcodeQueue.status.Total != 1 || transcodeQueue.status.Remaining != 1 {
		t.Fatalf("idle counters must track the retained item: %+v", transcodeQueue.status)
	}
	transcodeQueue.Unlock()

	// A later cron-style batch starts a fresh run over the retained item.
	if n := enqueueTranscodes(t.Context(), []transcodeItem{testVariantItem(t, 2, 2, "slr-2", "metaquest2_high", false)}, false); n != 1 {
		t.Fatalf("cron enqueue after stop: queued %d, want 1", n)
	}
	transcodeQueue.Lock()
	defer transcodeQueue.Unlock()
	if transcodeQueue.stop || transcodeQueue.status.Stopping {
		t.Fatalf("post-stop enqueue must restart the run, status=%+v", transcodeQueue.status)
	}
	if !transcodeQueue.status.Running {
		t.Fatalf("fresh run must report Running, status=%+v", transcodeQueue.status)
	}
	if transcodeQueue.status.Total != 2 || transcodeQueue.status.Remaining != 2 || transcodeQueue.status.Completed != 0 {
		t.Fatalf("fresh run counters must include the retained item: %+v", transcodeQueue.status)
	}
	if !transcodeQueue.processAll {
		t.Fatalf("auto-started fresh run must processAll (retained manual item included)")
	}
}

func TestTranscodeStopDropsNonManualKeepsManual(t *testing.T) {
	resetTranscodeQueueForTest()
	enqueueTranscodes(t.Context(), []transcodeItem{testVariantItem(t, 1, 1, "slr-1", "metaquest2_high", false)}, false)
	enqueueTranscodes(t.Context(), []transcodeItem{testVariantItem(t, 2, 2, "slr-2", "metaquest2_high", false)}, false)
	enqueueTranscodes(t.Context(), []transcodeItem{testVariantItem(t, 3, 3, "slr-3", "metaquest2_high", true)}, true)
	if got := queueLen(); got != 3 {
		t.Fatalf("before stop: queue has %d items, want 3", got)
	}

	StopTranscodeGeneration(t.Context())

	transcodeQueue.Lock()
	defer transcodeQueue.Unlock()
	if len(transcodeQueue.items) != 1 {
		t.Fatalf("after stop: queue has %d items, want only the manual item", len(transcodeQueue.items))
	}
	if !transcodeQueue.items[0].manual {
		t.Fatalf("after stop: the surviving item must be manual")
	}
	// Dropped non-manual variants must be gone from the dedup map too.
	if len(transcodeQueue.queued) != 1 {
		t.Fatalf("after stop: queued map has %d entries, want 1", len(transcodeQueue.queued))
	}
	if transcodeQueue.status.Total != 1 || transcodeQueue.status.Remaining != 1 {
		t.Fatalf("after stop: Total=%d Remaining=%d, want Total=1 Remaining=1", transcodeQueue.status.Total, transcodeQueue.status.Remaining)
	}
	if !transcodeQueue.status.Stopping {
		t.Fatalf("after stop: status.Stopping must be true")
	}
}

func TestTranscodeOneRequeuesManualOnStop(t *testing.T) {
	// A manual item aborted by a stop is requeued (not lost); a non-manual
	// one is dropped. We drive the in-flight bookkeeping through transcodeOne
	// with stop already requested.
	resetTranscodeQueueForTest()

	// Manual item: after stop is set, completion must requeue it.
	StopTranscodeGeneration(t.Context()) // sets stop + status.Stopping
	manual := testVariantItem(t, 1, 1, "slr-1", "metaquest2_high", true)
	transcodeQueue.Lock()
	transcodeQueue.inFlightItems[variantKey(manual)] = manual
	transcodeQueue.status.Total = 1
	transcodeQueue.status.Remaining = 1
	transcodeQueue.Unlock()

	transcodeOne(t.Context(), manual)

	transcodeQueue.Lock()
	if got := len(transcodeQueue.items); got != 1 {
		t.Fatalf("manual requeue: queue has %d items, want 1", got)
	}
	if !transcodeQueue.items[0].manual {
		t.Fatalf("manual requeue: requeued item must remain manual")
	}
	if transcodeQueue.status.Remaining != 1 || transcodeQueue.status.Total != 1 {
		t.Fatalf("manual requeue: counters drifted, Total=%d Remaining=%d", transcodeQueue.status.Total, transcodeQueue.status.Remaining)
	}
	transcodeQueue.Unlock()

	resetTranscodeQueueForTest()

	// Non-manual item: after stop is set, completion must drop it.
	StopTranscodeGeneration(t.Context())
	auto := testVariantItem(t, 2, 2, "slr-2", "metaquest2_high", false)
	transcodeQueue.Lock()
	transcodeQueue.inFlightItems[variantKey(auto)] = auto
	transcodeQueue.status.Total = 1
	transcodeQueue.status.Remaining = 1
	transcodeQueue.Unlock()

	transcodeOne(t.Context(), auto)

	transcodeQueue.Lock()
	if got := len(transcodeQueue.items); got != 0 {
		t.Fatalf("auto drop: queue has %d items, want 0", got)
	}
	if transcodeQueue.status.Remaining != 0 || transcodeQueue.status.Total != 0 {
		t.Fatalf("auto drop: counters wrong, Total=%d Remaining=%d", transcodeQueue.status.Total, transcodeQueue.status.Remaining)
	}
	transcodeQueue.Unlock()
}

func TestTranscodeProgressEta(t *testing.T) {
	// The queue payload derives etaSeconds from the parsed ffmpeg speed:
	// remaining source seconds / multiplier. Unknown speed keeps it 0.
	resetTranscodeQueueForTest()
	it := testVariantItem(t, 1, 1, "slr-1", "metaquest2_high", true)
	key := variantKey(it)
	transcodeQueue.Lock()
	transcodeQueue.inFlightItems[key] = it
	transcodeQueue.Unlock()

	setTranscodeProgress(key, 600, 60, "") // no speed report yet
	items := GetTranscodeQueueItems(t.Context())
	if len(items) != 1 {
		t.Fatalf("queue items: got %d, want 1", len(items))
	}
	if items[0].EtaSeconds != 0 {
		t.Fatalf("eta before first speed report: got %v, want 0", items[0].EtaSeconds)
	}

	setTranscodeProgress(key, 600, 300, "1.5x")
	items = GetTranscodeQueueItems(t.Context())
	if want := (600.0 - 300.0) / 1.5; items[0].EtaSeconds != want {
		t.Fatalf("eta at 1.5x: got %v, want %v", items[0].EtaSeconds, want)
	}

	// An unparseable speed line ("N/A") must not wipe the known multiplier.
	setTranscodeProgress(key, 600, 320, "N/Ax")
	items = GetTranscodeQueueItems(t.Context())
	if want := (600.0 - 320.0) / 1.5; items[0].EtaSeconds != want {
		t.Fatalf("eta after N/A line: got %v, want %v", items[0].EtaSeconds, want)
	}
}

func TestHevcRateControlArgs(t *testing.T) {
	// Verifies the rate-control math in hevcRateControlArgs against the
	// documented examples. Factor = (outW*outH*outFPS)/(srcW*srcH*srcFPS);
	// target = min(srcBitrate*factor*2, srcBitrate);
	// ceiling = min(target*2, srcBitrate); bufsize = ceiling*1.5.
	cases := []struct {
		name string
		src  models.File
		plan models.TranscodePlan
		want []string
	}{
		{
			// 1024x512@120 at 60Mbps -> 1024x512@60: factor 0.5 -> 60M/60M/90M.
			name: "halve-fps",
			src:  models.File{VideoWidth: 1024, VideoHeight: 512, VideoAvgFrameRateVal: 120, VideoBitRate: 60_000_000},
			plan: models.TranscodePlan{Width: 1024, Height: 512, FPS: 60},
			want: []string{"-b:v", "60000K", "-maxrate", "60000K", "-bufsize", "90000K"},
		},
		{
			// 8192x4096@60 at 83Mbps -> 4096x2048@60: factor 0.25 -> 41.5M/83M/124.5M.
			name: "quarter-pixels",
			src:  models.File{VideoWidth: 8192, VideoHeight: 4096, VideoAvgFrameRateVal: 60, VideoBitRate: 83_000_000},
			plan: models.TranscodePlan{Width: 4096, Height: 2048, FPS: 60},
			want: []string{"-b:v", "41500K", "-maxrate", "83000K", "-bufsize", "124500K"},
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

func TestApplyIgnoreAlpha(t *testing.T) {
	prev := config.Config.Library.Transcoding.IgnoreAlpha
	t.Cleanup(func() { config.Config.Library.Transcoding.IgnoreAlpha = prev })

	packed := models.File{HasAlpha: true, VideoPixFmt: "yuv420p"}
	yuva := models.File{HasAlpha: true, VideoPixFmt: "yuva420p"}

	config.Config.Library.Transcoding.IgnoreAlpha = false
	plan := models.TranscodePlan{
		PreserveAlpha: true,
		OutFilename:   "XBVR_transcode_metaquest3_slr-1_hevc_4096-180_sbs_alpha.mp4",
	}
	applyIgnoreAlpha(&plan, yuva)
	if !plan.PreserveAlpha {
		t.Fatalf("IgnoreAlpha=false must keep PreserveAlpha")
	}

	// Packed-alpha sources keep the flag and _alpha token even with IgnoreAlpha.
	config.Config.Library.Transcoding.IgnoreAlpha = true
	plan = models.TranscodePlan{
		PreserveAlpha: true,
		OutFilename:   "XBVR_transcode_metaquest3_slr-1_hevc_4096-180_sbs_alpha.mp4",
	}
	applyIgnoreAlpha(&plan, packed)
	if !plan.PreserveAlpha {
		t.Fatalf("packed alpha must keep PreserveAlpha under IgnoreAlpha")
	}
	if plan.OutFilename != "XBVR_transcode_metaquest3_slr-1_hevc_4096-180_sbs_alpha.mp4" {
		t.Fatalf("packed alpha filename rewritten: %q", plan.OutFilename)
	}

	// yuva plane: clear flag and drop the name token.
	plan = models.TranscodePlan{
		PreserveAlpha: true,
		OutFilename:   "XBVR_transcode_metaquest3_slr-1_hevc_4096-180_sbs_alpha.mp4",
	}
	applyIgnoreAlpha(&plan, yuva)
	if plan.PreserveAlpha {
		t.Fatalf("IgnoreAlpha=true must clear PreserveAlpha for a yuva plane")
	}
	want := "XBVR_transcode_metaquest3_slr-1_hevc_4096-180_sbs.mp4"
	if plan.OutFilename != want {
		t.Fatalf("yuva IgnoreAlpha filename: got %q, want %q", plan.OutFilename, want)
	}
}

func TestSelectEncoderSkipsStreamAlpha(t *testing.T) {
	ctx := context.Background()
	src := models.File{VideoPixFmt: "yuva420p10le", VideoBitDepth: 10, VideoWidth: 4096, VideoHeight: 2048, VideoBitRate: 20_000_000, VideoAvgFrameRateVal: 60}
	plan := models.TranscodePlan{Width: 4096, Height: 2048, FPS: 60, LevelIDC: 153, PreserveAlpha: true}
	_, err := selectEncoder(ctx, "ffmpeg", true, src, plan)
	if err == nil {
		t.Fatal("expected skip for stream-alpha with no alpha-capable encoder")
	}
	if !errors.Is(err, errTranscodeSkipped) {
		t.Fatalf("want errTranscodeSkipped, got %v", err)
	}
}
