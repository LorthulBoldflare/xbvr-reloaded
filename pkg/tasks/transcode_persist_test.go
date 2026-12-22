package tasks

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/xbapps/xbvr/pkg/common"
	"github.com/xbapps/xbvr/pkg/models"
)

func setupQueuePersistDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, _ := db.DB()
	t.Cleanup(func() { sqlDB.Close() })
	if err := db.AutoMigrate(&models.Scene{}, &models.File{}, &models.Volume{}, &models.KV{}); err != nil {
		t.Fatal(err)
	}
	restoreDB := models.SetCommonDBForTests(t.Context(), db)
	t.Cleanup(restoreDB)

	transcodeQueue.Lock()
	transcodeQueue.noPersist = false
	transcodeQueue.Unlock()
	resetWorkForTest()
	t.Cleanup(func() {
		resetWorkForTest()
		transcodeQueue.Lock()
		transcodeQueue.noPersist = true
		transcodeQueue.Unlock()
		resetQueuePersistForTest()
	})
	return db
}

// seedTranscodeFile inserts a scene + red-classified source file and returns
// the matching queue item for device.
func seedTranscodeFile(t *testing.T, db *gorm.DB, fileID, scenePK uint, sceneID, device string) transcodeItem {
	t.Helper()
	scene := models.Scene{ID: scenePK, SceneID: sceneID}
	if err := db.Create(&scene).Error; err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	f := models.File{
		ID:                   fileID,
		SceneID:              scenePK,
		Type:                 "video",
		Path:                 dir,
		Filename:             sceneID + "-src.mp4",
		Size:                 1 << 33,
		VideoWidth:           8192,
		VideoHeight:          4096,
		VideoBitRate:         60_000_000,
		VideoAvgFrameRateVal: 30,
		VideoCodecName:       "hevc",
		VideoPixFmt:          "yuv420p",
		VideoDuration:        3600,
		VideoProjection:      "180_sbs",
	}
	if err := db.Create(&f).Error; err != nil {
		t.Fatal(err)
	}
	target, ok := models.TranscodeTargetForDevice(device)
	if !ok {
		t.Fatalf("unknown device %q", device)
	}
	plan := models.PlanTranscode(target, f, sceneID)
	if plan.NoOp {
		t.Fatalf("seed plan is a no-op: %s", plan.Reason)
	}
	it := transcodeItem{
		scene:      scene,
		file:       f,
		plan:       plan,
		outputPath: filepath.Join(plan.OutDir, plan.OutFilename),
	}
	it.expectedBitrate = itemTargetBitrate(it)
	return it
}

func readPersistedQueue(t *testing.T) persistedQueue {
	t.Helper()
	raw, ok, err := loadTranscodeQueueBlob(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Fatal("expected a persisted queue blob")
	}
	var pq persistedQueue
	if err := json.Unmarshal([]byte(raw), &pq); err != nil {
		t.Fatalf("blob parse: %v (%q)", err, raw)
	}
	return pq
}

func TestQueuePersistsAndReloadsAcrossRestart(t *testing.T) {
	db := setupQueuePersistDB(t)
	manual := seedTranscodeFile(t, db, 101, 11, "slr-11", "metaquest3")
	manual.manual = true
	batch := seedTranscodeFile(t, db, 102, 12, "slr-12", "metaquest2_high")

	if n := enqueueTranscodes(t.Context(), []transcodeItem{manual}, true); n != 1 {
		t.Fatalf("enqueue manual: %d", n)
	}
	if n := enqueueTranscodes(t.Context(), []transcodeItem{batch}, false); n != 1 {
		t.Fatalf("enqueue batch: %d", n)
	}
	jobA, ok := ClaimWork(t.Context(), WorkClient{ClientID: "worker-a"})
	if !ok || jobA.SceneID != "slr-11" {
		t.Fatalf("expected the manual job first, got %+v ok=%v", jobA, ok)
	}

	pq := readPersistedQueue(t)
	if len(pq.Items) != 2 {
		t.Fatalf("persisted items = %d, want 2: %+v", len(pq.Items), pq.Items)
	}
	states := map[string]persistedItem{}
	for _, pi := range pq.Items {
		states[pi.State] = pi
	}
	if inf, ok := states[queueStateInFlight]; !ok || inf.LeaseID != jobA.ID || inf.ClientID != "worker-a" {
		t.Fatalf("in-flight entry: %+v", states[queueStateInFlight])
	}
	if q, ok := states[queueStateQueued]; !ok || q.FileID != 102 {
		t.Fatalf("queued entry: %+v", states[queueStateQueued])
	}

	// Simulate a server restart: wipe in-memory state (DB untouched) and load.
	resetWorkForTest()
	LoadTranscodeQueue(t.Context())

	transcodeQueue.Lock()
	items := len(transcodeQueue.items)
	inFlight := len(transcodeQueue.inFlightItems)
	leases := len(transcodeQueue.leases)
	lease := transcodeQueue.leases[jobA.ID]
	status := transcodeQueue.status
	processAll := transcodeQueue.processAll
	queuedScene := ""
	if len(transcodeQueue.items) == 1 {
		queuedScene = transcodeQueue.items[0].scene.SceneID
	}
	transcodeQueue.Unlock()

	if items != 1 || queuedScene != "slr-12" {
		t.Fatalf("queued after reload: items=%d scene=%q", items, queuedScene)
	}
	if inFlight != 1 || leases != 1 || lease == nil {
		t.Fatalf("in-flight after reload: items=%d leases=%d lease=%v", inFlight, leases, lease)
	}
	if lease.ClientID != "worker-a" {
		t.Fatalf("restored lease client = %q", lease.ClientID)
	}
	if !status.Running || status.Total != 2 || status.Remaining != 2 {
		t.Fatalf("status after reload: %+v", status)
	}
	if !processAll {
		t.Fatal("a restored non-manual batch item must set processAll")
	}

	// The live worker re-adopts its lease with the persisted UUID.
	if cancel, err := ReportProgress(t.Context(), jobA.ID, WorkProgress{ClientID: "worker-a", OutSeconds: 5, Duration: 100}); err != nil || cancel {
		t.Fatalf("re-adopted progress failed: cancel=%v err=%v", cancel, err)
	}
	// Another worker gets the queued batch item, never the leased one.
	jobB, ok := ClaimWork(t.Context(), WorkClient{ClientID: "worker-b"})
	if !ok || jobB.SceneID != "slr-12" {
		t.Fatalf("second claim after reload: %+v ok=%v", jobB, ok)
	}
	if jobB.ID == jobA.ID {
		t.Fatal("reloaded job must not collide with the live lease UUID")
	}
}

func TestPersistenceExcludesPreviewJobs(t *testing.T) {
	db := setupQueuePersistDB(t)
	it := seedTranscodeFile(t, db, 801, 81, "slr-81", "metaquest3")
	it.manual = true
	if n := enqueueTranscodes(t.Context(), []transcodeItem{it}, true); n != 1 {
		t.Fatalf("enqueue transcode: %d", n)
	}
	EnqueueTestPreview(t.Context(), "/videos/preview-src.mp4", "180_sbs", "testhash.mp4", 10, 0.4, 4, 400, false)

	tj, ok := ClaimWork(t.Context(), WorkClient{ClientID: "w"})
	if !ok || tj.Kind != jobKindTranscode || tj.FileID != 801 {
		t.Fatalf("expected transcode first, got %+v ok=%v", tj, ok)
	}
	pj, ok := ClaimWork(t.Context(), WorkClient{ClientID: "w"})
	if !ok || pj.Kind != jobKindPreview {
		t.Fatalf("expected preview second, got %+v ok=%v", pj, ok)
	}

	// Force a snapshot while the preview lease is live: only the transcode
	// lease may be serialized.
	transcodeQueue.Lock()
	snap := snapshotQueueLocked()
	transcodeQueue.Unlock()
	persistTranscodeQueue(t.Context(), snap)

	pq := readPersistedQueue(t)
	if len(pq.Items) != 1 {
		t.Fatalf("persisted items = %d, want only the transcode: %+v", len(pq.Items), pq.Items)
	}
	got := pq.Items[0]
	if got.Kind != jobKindTranscode || got.Device != "metaquest3" || got.FileID != 801 || got.State != queueStateInFlight {
		t.Fatalf("persisted entry should be the in-flight transcode: %+v", got)
	}

	// Simulate a restart: the in-memory preview queue is gone and only the
	// transcode lease is restored.
	resetWorkForTest()
	LoadTranscodeQueue(t.Context())

	items := GetTranscodeQueueItems(t.Context())
	if len(items) != 1 || items[0].SceneID != "slr-81" || !items[0].InFlight {
		t.Fatalf("restored transcode queue: %+v", items)
	}
	if _, err := ReportProgress(t.Context(), pj.ID, WorkProgress{ClientID: "w"}); !errors.Is(err, ErrUnknownJob) {
		t.Fatalf("preview lease must not survive restart, err=%v", err)
	}
	if job, ok := ClaimWork(t.Context(), WorkClient{ClientID: "w"}); ok {
		t.Fatalf("preview job must not be restored, got %+v", job)
	}
}

func TestLoadDropsNonTranscodePersistedEntries(t *testing.T) {
	db := setupQueuePersistDB(t)
	it := seedTranscodeFile(t, db, 802, 82, "slr-82", "metaquest3")
	if n := enqueueTranscodes(t.Context(), []transcodeItem{it}, false); n != 1 {
		t.Fatalf("enqueue: %d", n)
	}
	pq := readPersistedQueue(t)
	pq.Items[0].Kind = jobKindPreview
	data, err := json.Marshal(pq)
	if err != nil {
		t.Fatal(err)
	}
	if err := saveTranscodeQueueBlob(t.Context(), string(data)); err != nil {
		t.Fatal(err)
	}

	resetWorkForTest()
	LoadTranscodeQueue(t.Context())
	if items := GetTranscodeQueueItems(t.Context()); len(items) != 0 {
		t.Fatalf("non-transcode persisted entry must be dropped: %+v", items)
	}
	if pq := readPersistedQueue(t); len(pq.Items) != 0 {
		t.Fatalf("dropped entry should be rewritten out of the blob: %+v", pq.Items)
	}
}

func TestPreviewsAreMemoryOnlyAndBackfillAfterRestart(t *testing.T) {
	db := setupQueuePersistDB(t)
	prevPreviewDir := common.VideoPreviewDir
	common.VideoPreviewDir = t.TempDir()
	t.Cleanup(func() { common.VideoPreviewDir = prevPreviewDir })

	videoDir := t.TempDir()
	vol := models.Volume{Type: "local", Path: videoDir}
	if err := db.Create(&vol).Error; err != nil {
		t.Fatal(err)
	}
	filename := "slr-90.mp4"
	if err := os.WriteFile(filepath.Join(videoDir, filename), []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}
	scene := models.Scene{ID: 90, SceneID: "slr-90", IsAvailable: true, HasVideoPreview: false}
	if err := db.Create(&scene).Error; err != nil {
		t.Fatal(err)
	}
	file := models.File{
		ID: 900, SceneID: 90, VolumeID: vol.ID, Type: "video",
		Path: videoDir, Filename: filename, VideoProjection: "180_sbs",
	}
	if err := db.Create(&file).Error; err != nil {
		t.Fatal(err)
	}

	GeneratePreviews(t.Context())
	job, ok := ClaimWork(t.Context(), WorkClient{ClientID: "w"})
	if !ok || job.Kind != jobKindPreview || job.SceneID != "slr-90" {
		t.Fatalf("expected preview job for slr-90, got %+v ok=%v", job, ok)
	}
	if _, ok, err := loadTranscodeQueueBlob(t.Context()); err != nil {
		t.Fatal(err)
	} else if ok {
		pq := readPersistedQueue(t)
		if len(pq.Items) != 0 {
			t.Fatalf("preview generation must not persist transcode entries: %+v", pq.Items)
		}
	}

	// Simulate a restart. Preview queues are memory-only, so the job is gone
	// and the scene is still flagged as missing a preview.
	resetWorkForTest()
	if status := GetPreviewQueueStatus(t.Context()); status.Running {
		t.Fatalf("preview queue must not survive restart: %+v", status)
	}
	if job, ok := ClaimWork(t.Context(), WorkClient{ClientID: "w"}); ok {
		t.Fatalf("preview job must not survive restart, got %+v", job)
	}

	// The next GeneratePreviews run backfills the missing preview.
	GeneratePreviews(t.Context())
	job, ok = ClaimWork(t.Context(), WorkClient{ClientID: "w"})
	if !ok || job.Kind != jobKindPreview || job.SceneID != "slr-90" {
		t.Fatalf("missing preview should be requeued after restart, got %+v ok=%v", job, ok)
	}
}

func TestInFlightPreviewCanFinishAfterRestart(t *testing.T) {
	db := setupQueuePersistDB(t)
	prevPreviewDir := common.VideoPreviewDir
	common.VideoPreviewDir = t.TempDir()
	t.Cleanup(func() { common.VideoPreviewDir = prevPreviewDir })

	scene := models.Scene{ID: 91, SceneID: "slr-91", IsAvailable: true, HasVideoPreview: false}
	if err := db.Create(&scene).Error; err != nil {
		t.Fatal(err)
	}

	// Simulate a worker that claimed a preview before the restart: its lease
	// is gone, but its progress/upload still carry the preview identity.
	resetWorkForTest()
	progress := WorkProgress{ClientID: "w", Kind: jobKindPreview, SceneID: "slr-91", PreviewFilename: "slr-91.mp4"}
	if cancel, err := ReportProgress(t.Context(), "pre-restart-preview-id", progress); err != nil || cancel {
		t.Fatalf("missing preview progress should be accepted, cancel=%v err=%v", cancel, err)
	}

	upload := PreviewUpload{ClientID: "w", Kind: jobKindPreview, SceneID: "slr-91", Filename: "slr-91.mp4"}
	if cancel, err := SavePreview(t.Context(), "pre-restart-preview-id", upload, strings.NewReader("preview-bytes")); err != nil || cancel {
		t.Fatalf("missing preview upload should be accepted, cancel=%v err=%v", cancel, err)
	}
	got, err := os.ReadFile(filepath.Join(common.VideoPreviewDir, "slr-91.mp4"))
	if err != nil || string(got) != "preview-bytes" {
		t.Fatalf("stored preview = %q err=%v", got, err)
	}
	var flagged models.Scene
	if err := db.First(&flagged, 91).Error; err != nil {
		t.Fatal(err)
	}
	if !flagged.HasVideoPreview {
		t.Fatal("recovered scene preview should set has_video_preview")
	}

	if _, err := ReportProgress(t.Context(), "pre-restart-preview-id", progress); !errors.Is(err, ErrPreviewStored) {
		t.Fatalf("stored preview progress should return conflict, err=%v", err)
	}
	if _, err := SavePreview(t.Context(), "pre-restart-preview-id", upload, strings.NewReader("overwrite")); !errors.Is(err, ErrPreviewStored) {
		t.Fatalf("stored preview upload should return conflict, err=%v", err)
	}
}

func TestReloadedLeaseGetsRestartGrace(t *testing.T) {
	db := setupQueuePersistDB(t)
	it := seedTranscodeFile(t, db, 201, 21, "slr-21", "metaquest3")
	if n := enqueueTranscodes(t.Context(), []transcodeItem{it}, false); n != 1 {
		t.Fatalf("enqueue: %d", n)
	}
	job, ok := ClaimWork(t.Context(), WorkClient{ClientID: "worker-a"})
	if !ok {
		t.Fatal("expected a job")
	}

	resetWorkForTest()
	start := time.Now()
	nowFunc = func() time.Time { return start }
	LoadTranscodeQueue(t.Context())

	transcodeQueue.Lock()
	lease := transcodeQueue.leases[job.ID]
	transcodeQueue.Unlock()
	if lease == nil {
		t.Fatal("in-flight lease not restored")
	}

	// A persisted stale heartbeat must not cause an immediate requeue.
	start = start.Add(30 * time.Second)
	if n := SweepExpiredWork(t.Context()); n != 0 {
		t.Fatalf("reloaded lease swept too early: %d", n)
	}
	start = start.Add(31 * time.Second)
	if n := SweepExpiredWork(t.Context()); n != 1 {
		t.Fatalf("reloaded lease should expire after the normal lease timeout: swept %d", n)
	}
	if _, ok := ClaimWork(t.Context(), WorkClient{ClientID: "worker-b"}); !ok {
		t.Fatal("requeued variant should be claimable")
	}
}

func TestLoadTranscodeQueueDropsStaleEntries(t *testing.T) {
	t.Run("missing file row", func(t *testing.T) {
		db := setupQueuePersistDB(t)
		it := seedTranscodeFile(t, db, 301, 31, "slr-31", "metaquest3")
		enqueueTranscodes(t.Context(), []transcodeItem{it}, false)
		if err := db.Delete(&models.File{}, it.file.ID).Error; err != nil {
			t.Fatal(err)
		}
		resetWorkForTest()
		LoadTranscodeQueue(t.Context())
		if len(GetTranscodeQueueItems(t.Context())) != 0 {
			t.Fatalf("missing file row should drop the entry: %+v", GetTranscodeQueueItems(t.Context()))
		}
	})

	t.Run("unknown device", func(t *testing.T) {
		db := setupQueuePersistDB(t)
		it := seedTranscodeFile(t, db, 302, 32, "slr-32", "metaquest3")
		enqueueTranscodes(t.Context(), []transcodeItem{it}, false)
		pq := readPersistedQueue(t)
		pq.Items[0].Device = "bogus_device"
		data, _ := json.Marshal(pq)
		if err := saveTranscodeQueueBlob(t.Context(), string(data)); err != nil {
			t.Fatal(err)
		}
		resetWorkForTest()
		LoadTranscodeQueue(t.Context())
		if len(GetTranscodeQueueItems(t.Context())) != 0 {
			t.Fatalf("unknown device should drop the entry: %+v", GetTranscodeQueueItems(t.Context()))
		}
	})

	t.Run("output already on disk", func(t *testing.T) {
		db := setupQueuePersistDB(t)
		it := seedTranscodeFile(t, db, 303, 33, "slr-33", "metaquest3")
		enqueueTranscodes(t.Context(), []transcodeItem{it}, false)
		if err := os.WriteFile(it.outputPath, []byte("done"), 0o644); err != nil {
			t.Fatal(err)
		}
		resetWorkForTest()
		LoadTranscodeQueue(t.Context())
		if len(GetTranscodeQueueItems(t.Context())) != 0 {
			t.Fatalf("existing output should drop the entry: %+v", GetTranscodeQueueItems(t.Context()))
		}
	})

	t.Run("expired batch deadline", func(t *testing.T) {
		db := setupQueuePersistDB(t)
		it := seedTranscodeFile(t, db, 304, 34, "slr-34", "metaquest3")
		past := time.Now().Add(-time.Hour)
		it.endTime = &past
		enqueueTranscodes(t.Context(), []transcodeItem{it}, false)
		resetWorkForTest()
		LoadTranscodeQueue(t.Context())
		if len(GetTranscodeQueueItems(t.Context())) != 0 {
			t.Fatalf("expired batch item should be dropped: %+v", GetTranscodeQueueItems(t.Context()))
		}
	})

	t.Run("literal null blob", func(t *testing.T) {
		setupQueuePersistDB(t)
		if err := saveTranscodeQueueBlob(t.Context(), "null"); err != nil {
			t.Fatal(err)
		}
		LoadTranscodeQueue(t.Context())
		if len(GetTranscodeQueueItems(t.Context())) != 0 {
			t.Fatalf("null blob should yield an empty queue: %+v", GetTranscodeQueueItems(t.Context()))
		}
	})

	t.Run("missing blob row", func(t *testing.T) {
		setupQueuePersistDB(t)
		LoadTranscodeQueue(t.Context())
		if len(GetTranscodeQueueItems(t.Context())) != 0 {
			t.Fatalf("missing blob should yield an empty queue: %+v", GetTranscodeQueueItems(t.Context()))
		}
	})
}

func TestPersistDropsOutOfOrderSnapshot(t *testing.T) {
	db := setupQueuePersistDB(t)
	it1 := seedTranscodeFile(t, db, 401, 41, "slr-41", "metaquest3")
	it2 := seedTranscodeFile(t, db, 402, 42, "slr-42", "metaquest3")

	transcodeQueue.Lock()
	transcodeQueue.items = []transcodeItem{it1}
	snap1 := snapshotQueueLocked()
	transcodeQueue.items = []transcodeItem{it1, it2}
	snap2 := snapshotQueueLocked()
	transcodeQueue.Unlock()

	persistTranscodeQueue(t.Context(), snap2)
	persistTranscodeQueue(t.Context(), snap1) // older rev must be ignored

	pq := readPersistedQueue(t)
	if len(pq.Items) != 2 {
		t.Fatalf("newer snapshot should win, got %d items", len(pq.Items))
	}
}

func TestLockedFailureRequeuesWithoutCountingFailure(t *testing.T) {
	db := setupQueuePersistDB(t)
	it := seedTranscodeFile(t, db, 501, 51, "slr-51", "metaquest3")
	if n := enqueueTranscodes(t.Context(), []transcodeItem{it}, false); n != 1 {
		t.Fatalf("enqueue: %d", n)
	}
	job, ok := ClaimWork(t.Context(), WorkClient{ClientID: "a"})
	if !ok {
		t.Fatal("expected a job")
	}
	if err := FailWork(t.Context(), job.ID, "a", "locked: output is locked by another worker"); err != nil {
		t.Fatalf("locked fail: %v", err)
	}
	if _, err := ReportProgress(t.Context(), job.ID, WorkProgress{ClientID: "a"}); !errors.Is(err, ErrUnknownJob) {
		t.Fatalf("settled locked lease should be unknown: %v", err)
	}
	items := GetTranscodeQueueItems(t.Context())
	if len(items) != 1 || items[0].Failed || items[0].InFlight {
		t.Fatalf("locked variant should be queued again, not parked: %+v", items)
	}
	transcodeQueue.Lock()
	explicit := transcodeQueue.items[0].explicitFails
	transcodeQueue.Unlock()
	if explicit != 0 {
		t.Fatalf("locked requeue must not count an explicit failure, got %d", explicit)
	}
	pq := readPersistedQueue(t)
	if len(pq.Items) != 1 || pq.Items[0].State != queueStateQueued || pq.Items[0].ExplicitFails != 0 {
		t.Fatalf("persisted state after locked requeue: %+v", pq.Items)
	}
	next, ok := ClaimWork(t.Context(), WorkClient{ClientID: "b"})
	if !ok {
		t.Fatal("requeued variant should be claimable")
	}
	if next.ID == job.ID {
		t.Fatal("requeue must mint a new job id")
	}
}

func TestSceneTranscodeSourcePrefersOriginal(t *testing.T) {
	db := setupQueuePersistDB(t)
	orig := seedTranscodeFile(t, db, 701, 71, "slr-71", "metaquest3")
	// A larger transcoded variant must not shadow the original source.
	outFile := models.File{
		ID:         702,
		SceneID:    71,
		Type:       "video",
		Path:       orig.file.Path,
		Filename:   TranscodeOutputPrefix + "metaquest3_slr-71_hevc_2048-180_sbs.mp4",
		Size:       orig.file.Size + (1 << 32),
		VideoWidth: 4096, VideoHeight: 2048, VideoCodecName: "hevc",
	}
	if err := db.Create(&outFile).Error; err != nil {
		t.Fatal(err)
	}
	got, err := SceneTranscodeSource(t.Context(), models.Scene{ID: 71, SceneID: "slr-71"})
	if err != nil {
		t.Fatalf("SceneTranscodeSource: %v", err)
	}
	if got.ID != 701 {
		t.Fatalf("selected file ID %d, want original 701", got.ID)
	}
}

func TestParksPersistAcrossRestart(t *testing.T) {
	db := setupQueuePersistDB(t)
	it := seedTranscodeFile(t, db, 601, 61, "slr-61", "metaquest3")
	enqueueTranscodes(t.Context(), []transcodeItem{it}, false)
	var last string
	for i := 0; i < failParkAfter; i++ {
		job, ok := ClaimWork(t.Context(), WorkClient{ClientID: "a"})
		if !ok {
			t.Fatalf("claim %d failed", i)
		}
		last = job.ID
		if err := FailWork(t.Context(), job.ID, "a", "ffmpeg exploded"); err != nil {
			t.Fatal(err)
		}
	}
	_ = last
	pq := readPersistedQueue(t)
	if len(pq.Items) != 1 || pq.Items[0].State != queueStateParked || pq.Items[0].ExplicitFails != failParkAfter {
		t.Fatalf("parked persisted entry: %+v", pq.Items)
	}
	resetWorkForTest()
	LoadTranscodeQueue(t.Context())
	items := GetTranscodeQueueItems(t.Context())
	if len(items) != 1 || !items[0].Failed {
		t.Fatalf("parked state should survive restart: %+v", items)
	}
	if _, ok := ClaimWork(t.Context(), WorkClient{ClientID: "a"}); ok {
		t.Fatal("reloaded parked variant must not be claimable")
	}
}
