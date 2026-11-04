package tasks

import (
	"testing"

	"github.com/xbapps/xbvr/pkg/models"
)

// resetTranscodeQueueForTest isolates the in-memory queue between test cases.
// worker=true prevents enqueueTranscodes from spawning the real worker (which
// would need the DB lock); we only exercise queue bookkeeping.
func resetTranscodeQueueForTest() {
	transcodeQueue.Lock()
	defer transcodeQueue.Unlock()
	transcodeQueue.items = nil
	transcodeQueue.queued = make(map[string]bool)
	transcodeQueue.inFlightItems = make(map[string]transcodeItem)
	transcodeQueue.progressByVariant = make(map[string]transcodeProgress)
	transcodeQueue.inFlight = 0
	transcodeQueue.stop = false
	transcodeQueue.processAll = false
	transcodeQueue.worker = true // block real worker spawn
	transcodeQueue.status = TranscodeQueueStatus{}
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
	resetTranscodeQueueForTest()
	f, p := 87, uint(1)

	// Same source file, two quality levels → both queue.
	if n := enqueueTranscodes([]transcodeItem{testVariantItem(t, uint(f), p, "slr-1", "metaquest2_high", true)}, true); n != 1 {
		t.Fatalf("high variant: queued %d, want 1", n)
	}
	if n := enqueueTranscodes([]transcodeItem{testVariantItem(t, uint(f), p, "slr-1", "metaquest2_low", true)}, true); n != 1 {
		t.Fatalf("low variant: queued %d, want 1 (same file, different quality must coexist)", n)
	}
	if got := queueLen(); got != 2 {
		t.Fatalf("queue has %d items, want 2 variants", got)
	}

	// True duplicate (same variant) → rejected.
	if n := enqueueTranscodes([]transcodeItem{testVariantItem(t, uint(f), p, "slr-1", "metaquest2_high", true)}, true); n != 0 {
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
	enqueueTranscodes([]transcodeItem{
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
	if n := enqueueTranscodes([]transcodeItem{testVariantItem(t, f, p, "slr-1", "metaquest2_high", true)}, true); n != 1 {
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
	if n := enqueueTranscodes([]transcodeItem{testVariantItem(t, f, p, "slr-1", "metaquest2_high", true)}, true); n != 0 {
		t.Fatalf("post-promotion duplicate: queued %d, want 0", n)
	}
}

func TestTranscodeQueueFreshRunMode(t *testing.T) {
	// Fresh manual run: processAll must be false (manual-only).
	resetTranscodeQueueForTest()
	transcodeQueue.Lock()
	transcodeQueue.worker = false // allow the "fresh start" branch; worker spawn happens but with no items to lose (we reset after)
	transcodeQueue.Unlock()
	enqueueTranscodes([]transcodeItem{testVariantItem(t, 1, 1, "slr-1", "metaquest2_high", true)}, true)
	if transcodeQueue.processAll {
		t.Fatalf("manual-started run must be processAll=false")
	}
	resetTranscodeQueueForTest()

	// Fresh auto run: processAll=true.
	transcodeQueue.Lock()
	transcodeQueue.worker = false
	transcodeQueue.Unlock()
	enqueueTranscodes([]transcodeItem{testVariantItem(t, 1, 1, "slr-1", "metaquest2_high", false)}, false)
	if !transcodeQueue.processAll {
		t.Fatalf("auto-started run must be processAll=true")
	}
	resetTranscodeQueueForTest()
}
