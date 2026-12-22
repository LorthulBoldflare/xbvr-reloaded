package tasks

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xbapps/xbvr/pkg/common"
	"github.com/xbapps/xbvr/pkg/transcode"
)

func resetWorkForTest() {
	resetTranscodeQueueForTest()
	previewQueue.Lock()
	previewQueue.items = nil
	previewQueue.leases = make(map[string]*workLease)
	previewQueue.queued = make(map[string]bool)
	previewQueue.status = PreviewQueueStatus{}
	previewQueue.stop = false
	previewQueue.Unlock()
	transcoderClients.Lock()
	transcoderClients.byID = map[string]*ConnectedWorker{}
	transcoderClients.Unlock()
	nowFunc = time.Now
}

func queueTranscodes(items ...transcodeItem) {
	transcodeQueue.Lock()
	defer transcodeQueue.Unlock()
	transcodeQueue.items = append(transcodeQueue.items, items...)
	for _, it := range items {
		transcodeQueue.queued[variantKey(it)] = true
	}
	sortTranscodeItems(transcodeQueue.items)
	transcodeQueue.processAll = true
	transcodeQueue.status.Running = true
	transcodeQueue.status.Total = len(transcodeQueue.items)
	transcodeQueue.status.Remaining = len(transcodeQueue.items)
	transcodeQueue.stop = false
}

func TestClaimTwoClientsOrder(t *testing.T) {
	resetWorkForTest()
	manual := testVariantItem(t, 1, 1, "slr-1", "metaquest3", true)
	manual.expectedBitrate = 9_000_000
	manual.plan.PreserveAlpha = true
	manual.plan.OutFilename = transcode.SetPreserveAlpha(manual.plan.OutFilename, true)
	manual.outputPath = filepath.Join(t.TempDir(), manual.plan.OutFilename)
	slow := testVariantItem(t, 2, 2, "slr-2", "metaquest2_high", false)
	slow.expectedBitrate = 8_000_000
	slow.outputPath = filepath.Join(t.TempDir(), "slow.mp4")
	fast := testVariantItem(t, 3, 3, "slr-3", "metaquest2_low", false)
	fast.expectedBitrate = 1_000_000
	fast.outputPath = filepath.Join(t.TempDir(), "fast.mp4")
	queueTranscodes(slow, fast, manual)

	a, ok := ClaimWork(t.Context(), WorkClient{ClientID: "a", FFmpegVersion: "ffmpeg 7", FFmpegPath: "/usr/bin/ffmpeg"})
	if !ok || a.SceneID != "slr-1" {
		t.Fatalf("first claim should be the manual item, got %+v ok=%v", a, ok)
	}
	b, ok := ClaimWork(t.Context(), WorkClient{ClientID: "b"})
	if !ok || b.SceneID != "slr-3" {
		t.Fatalf("second claim should be the lower bitrate, got %+v", b)
	}
	if a.ID == b.ID {
		t.Fatal("job ids must differ")
	}
	if a.Target != "metaquest3" || a.Level != "" {
		t.Fatalf("quest 3 split: target=%q level=%q", a.Target, a.Level)
	}
	if !a.PreserveAlpha || !transcode.FilenameAlphaAgrees(a.OutputPath, a.PreserveAlpha) {
		t.Fatalf("preserve_alpha must travel with the filename, got %+v", a)
	}
	if b.PreserveAlpha || !transcode.FilenameAlphaAgrees(b.OutputPath, b.PreserveAlpha) {
		t.Fatalf("opaque job must say so, got %+v", b)
	}
	c, ok := ClaimWork(t.Context(), WorkClient{ClientID: "a"})
	if !ok || c.Target != "metaquest2" || c.Level != "high" {
		t.Fatalf("quest 2 high split: %+v", c)
	}
	workers := ListConnectedWorkers(t.Context())
	if len(workers) != 2 {
		t.Fatalf("workers: got %d, want 2 (%v)", len(workers), workers)
	}
}

func TestClaimRecordsBuildVersion(t *testing.T) {
	resetWorkForTest()
	ClaimWork(t.Context(), WorkClient{ClientID: "local", Version: "abc1234", FFmpegVersion: "ffmpeg 7", FFmpegPath: "/usr/bin/ffmpeg"})
	workers := ListConnectedWorkers(t.Context())
	if len(workers) != 1 {
		t.Fatalf("workers: got %d, want 1", len(workers))
	}
	if workers[0].Version != "abc1234" {
		t.Fatalf("version = %q, want abc1234", workers[0].Version)
	}
	if workers[0].FFmpegVersion != "ffmpeg 7" {
		t.Fatalf("ffmpeg = %q", workers[0].FFmpegVersion)
	}
}

func TestProgressExtendsLeaseAndSilenceRequeues(t *testing.T) {
	resetWorkForTest()
	start := time.Now()
	nowFunc = func() time.Time { return start }
	it := testVariantItem(t, 1, 1, "slr-1", "metaquest3", false)
	it.outputPath = filepath.Join(t.TempDir(), "out.mp4")
	queueTranscodes(it)

	job, ok := ClaimWork(t.Context(), WorkClient{ClientID: "a"})
	if !ok {
		t.Fatal("expected a job")
	}
	start = start.Add(50 * time.Second)
	if cancel, err := ReportProgress(t.Context(), job.ID, WorkProgress{ClientID: "a", OutSeconds: 10, Duration: 100, Speed: "1.5x"}); err != nil || cancel {
		t.Fatalf("progress should keep the lease, cancel=%v err=%v", cancel, err)
	}
	start = start.Add(50 * time.Second)
	if n := SweepExpiredWork(t.Context()); n != 0 {
		t.Fatalf("progress should have extended the lease, swept %d", n)
	}
	start = start.Add(61 * time.Second)
	if n := SweepExpiredWork(t.Context()); n != 1 {
		t.Fatalf("silent lease should requeue, swept %d", n)
	}
	if _, err := ReportProgress(t.Context(), job.ID, WorkProgress{ClientID: "a", OutSeconds: 20, Duration: 100}); !errors.Is(err, ErrUnknownJob) {
		t.Fatalf("old id after requeue is unknown, err=%v", err)
	}
	next, ok := ClaimWork(t.Context(), WorkClient{ClientID: "b"})
	if !ok {
		t.Fatal("requeued job should be claimable")
	}
	if next.ID == job.ID {
		t.Fatal("requeue must mint a new uuid")
	}
	if err := FailWork(t.Context(), job.ID, "a", "cancelled"); !errors.Is(err, ErrUnknownJob) {
		t.Fatalf("fail of an unknown id is unknown, err=%v", err)
	}
}

func TestStopCancelsBatchAndRequeuesManual(t *testing.T) {
	resetWorkForTest()
	manual := testVariantItem(t, 1, 1, "slr-1", "metaquest3", true)
	manual.outputPath = filepath.Join(t.TempDir(), "m.mp4")
	batch := testVariantItem(t, 2, 2, "slr-2", "metaquest3", false)
	batch.outputPath = filepath.Join(t.TempDir(), "b.mp4")
	queueTranscodes(batch, manual)

	m, ok := ClaimWork(t.Context(), WorkClient{ClientID: "a"})
	if !ok || m.SceneID != "slr-1" {
		t.Fatalf("manual first, got %+v", m)
	}
	b, ok := ClaimWork(t.Context(), WorkClient{ClientID: "a"})
	if !ok || b.SceneID != "slr-2" {
		t.Fatalf("batch second, got %+v", b)
	}
	StopTranscodeGeneration(t.Context())
	if cancel, err := ReportProgress(t.Context(), m.ID, WorkProgress{ClientID: "a"}); err != nil || !cancel {
		t.Fatalf("stopped manual lease should cancel, cancel=%v err=%v", cancel, err)
	}
	if _, err := ReportProgress(t.Context(), b.ID, WorkProgress{ClientID: "b"}); !errors.Is(err, ErrNotJobOwner) {
		t.Fatalf("wrong client leaves the lease alone, err=%v", err)
	}
	if cancel, err := ReportProgress(t.Context(), b.ID, WorkProgress{ClientID: "a"}); err != nil || !cancel {
		t.Fatalf("stopped batch lease should cancel, cancel=%v err=%v", cancel, err)
	}
	if err := FailWork(t.Context(), m.ID, "a", "cancelled"); err != nil {
		t.Fatal(err)
	}
	if err := FailWork(t.Context(), b.ID, "a", "cancelled"); err != nil {
		t.Fatal(err)
	}
	if transcodeQueue.status.Running {
		t.Fatal("run should be idle after both leases settled")
	}
	if len(transcodeQueue.items) != 1 || !transcodeQueue.items[0].manual {
		t.Fatalf("manual should be requeued, items=%d", len(transcodeQueue.items))
	}
}

func TestExplicitFailsPark(t *testing.T) {
	resetWorkForTest()
	it := testVariantItem(t, 4, 4, "slr-4", "metaquest3", false)
	it.outputPath = filepath.Join(t.TempDir(), "p.mp4")
	queueTranscodes(it)
	var last string
	for i := 0; i < 3; i++ {
		job, ok := ClaimWork(t.Context(), WorkClient{ClientID: "a"})
		if !ok {
			t.Fatalf("claim %d failed", i)
		}
		last = job.ID
		if err := FailWork(t.Context(), job.ID, "a", "ffmpeg exploded"); err != nil {
			t.Fatal(err)
		}
	}
	if _, ok := ClaimWork(t.Context(), WorkClient{ClientID: "a"}); ok {
		t.Fatal("parked variant must not be claimable")
	}
	items := GetTranscodeQueueItems(t.Context())
	if len(items) != 1 || !items[0].Failed {
		t.Fatalf("parked item should show failed, got %+v", items)
	}
	if _, err := ReportProgress(t.Context(), last, WorkProgress{ClientID: "a"}); !errors.Is(err, ErrUnknownJob) {
		t.Fatalf("a settled id is unknown, err=%v", err)
	}
}

func TestUnknownJob(t *testing.T) {
	resetWorkForTest()
	if _, err := ReportProgress(t.Context(), "not-a-job", WorkProgress{ClientID: "a"}); !errors.Is(err, ErrUnknownJob) {
		t.Fatalf("unknown progress: %v", err)
	}
	if err := FailWork(t.Context(), "not-a-job", "a", "done"); !errors.Is(err, ErrUnknownJob) {
		t.Fatalf("unknown fail: %v", err)
	}
	cancel, err := CompleteTranscode(t.Context(), "not-a-job", "a", "/tmp/nope.mp4")
	if cancel || !errors.Is(err, ErrUnknownJob) {
		t.Fatalf("unknown complete: cancel=%v err=%v", cancel, err)
	}
}

func TestCompleteRegistersAndRepeatDoesNotCancel(t *testing.T) {
	resetWorkForTest()
	dir := t.TempDir()
	it := testVariantItem(t, 5, 5, "slr-5", "metaquest3", true)
	it.outputPath = filepath.Join(dir, "out.mp4")
	it.plan.OutFilename = "out.mp4"
	queueTranscodes(it)
	job, ok := ClaimWork(t.Context(), WorkClient{ClientID: "a"})
	if !ok {
		t.Fatal("expected a job")
	}
	if err := os.WriteFile(job.OutputPath, []byte("mp4"), 0o644); err != nil {
		t.Fatal(err)
	}
	cancel, err := CompleteTranscode(t.Context(), job.ID, "a", job.OutputPath)
	if cancel || !errors.Is(err, transcode.ErrOutputMismatch) {
		t.Fatalf("a file that does not match the plan must be rejected, cancel=%v err=%v", cancel, err)
	}
	if _, err := os.Stat(job.OutputPath); !os.IsNotExist(err) {
		t.Fatal("rejected output must be removed")
	}
	cancel, err = CompleteTranscode(t.Context(), job.ID, "a", job.OutputPath)
	if cancel || !errors.Is(err, ErrUnknownJob) {
		t.Fatalf("repeat complete of a settled rejection is unknown, cancel=%v err=%v", cancel, err)
	}
	if _, err := ReportProgress(t.Context(), job.ID, WorkProgress{ClientID: "a"}); !errors.Is(err, ErrUnknownJob) {
		t.Fatalf("progress after complete is unknown, err=%v", err)
	}
}

func TestPreviewUpload(t *testing.T) {
	resetWorkForTest()
	dir := t.TempDir()
	prev := common.VideoPreviewDir
	common.VideoPreviewDir = dir
	t.Cleanup(func() { common.VideoPreviewDir = prev })

	EnqueueTestPreview(t.Context(), "/videos/a.mp4", "180_sbs", "testhash.mp4", 10, 0.4, 4, 400, false)
	job, ok := ClaimWork(t.Context(), WorkClient{ClientID: "a"})
	if !ok || job.Kind != jobKindPreview {
		t.Fatalf("expected a preview job, got %+v", job)
	}
	if job.Preview == nil || job.Preview.Filename != "testhash.mp4" {
		t.Fatalf("preview recipe: %+v", job.Preview)
	}
	cancel, err := SavePreview(t.Context(), job.ID, PreviewUpload{ClientID: "a"}, strings.NewReader("preview-bytes"))
	if err != nil || cancel {
		t.Fatalf("save preview: cancel=%v err=%v", cancel, err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "testhash.mp4"))
	if err != nil || string(got) != "preview-bytes" {
		t.Fatalf("uploaded preview: %q err=%v", got, err)
	}
	if previewQueue.status.Running {
		t.Fatal("preview run should finish after the upload")
	}
}

func TestWrongClientDoesNotDisturbLease(t *testing.T) {
	resetWorkForTest()
	it := testVariantItem(t, 6, 6, "slr-6", "metaquest3", false)
	it.outputPath = filepath.Join(t.TempDir(), "w.mp4")
	queueTranscodes(it)
	job, ok := ClaimWork(t.Context(), WorkClient{ClientID: "owner"})
	if !ok {
		t.Fatal("expected a job")
	}
	if _, err := ReportProgress(t.Context(), job.ID, WorkProgress{ClientID: "other", OutSeconds: 1, Duration: 10}); !errors.Is(err, ErrNotJobOwner) {
		t.Fatalf("wrong client: %v", err)
	}
	if cancel, err := ReportProgress(t.Context(), job.ID, WorkProgress{ClientID: "owner", OutSeconds: 2, Duration: 10, Speed: "1x"}); err != nil || cancel {
		t.Fatalf("owner progress should still be accepted, cancel=%v err=%v", cancel, err)
	}
	items := GetTranscodeQueueItems(t.Context())
	var found bool
	for _, qi := range items {
		if qi.InFlight && qi.SceneID == "slr-6" && qi.OutSeconds == 2 {
			found = true
		}
	}
	if !found {
		t.Fatalf("owner progress should be visible, items=%+v", items)
	}
}

func TestTranscodeOutputReadyIgnoresTmpAndOtherFiles(t *testing.T) {
	dir := t.TempDir()
	it := testVariantItem(t, 7, 7, "slr-7", "metaquest3", false)
	it.plan.OutDir = dir
	it.plan.OutFilename = "XBVR_transcode_metaquest3_slr-7_hevc_2048-180_sbs.mp4"
	it.outputPath = filepath.Join(dir, it.plan.OutFilename)
	if transcodeOutputReady(it) {
		t.Fatal("a missing file is not ready")
	}
	if err := os.WriteFile(it.outputPath+".tmp", []byte("partial"), 0o644); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(dir, "XBVR_transcode_metaquest3_slr-7_hevc_1024-180_sbs.mp4")
	if err := os.WriteFile(other, []byte("other"), 0o644); err != nil {
		t.Fatal(err)
	}
	if transcodeOutputReady(it) {
		t.Fatal("a .tmp or a different output must not count as this transcode")
	}
	if err := os.WriteFile(it.outputPath, []byte("done"), 0o644); err != nil {
		t.Fatal(err)
	}
	if !transcodeOutputReady(it) {
		t.Fatal("the planned file should count")
	}
}

func TestSavePreviewFailureResumesLease(t *testing.T) {
	resetWorkForTest()
	blocked := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(blocked, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	prev := common.VideoPreviewDir
	common.VideoPreviewDir = filepath.Join(blocked, "previews")
	t.Cleanup(func() { common.VideoPreviewDir = prev })

	EnqueueTestPreview(t.Context(), "/videos/a.mp4", "180_sbs", "testhash.mp4", 10, 0.4, 4, 400, false)
	job, ok := ClaimWork(t.Context(), WorkClient{ClientID: "a"})
	if !ok {
		t.Fatal("expected a preview job")
	}
	if _, err := SavePreview(t.Context(), job.ID, PreviewUpload{ClientID: "a"}, strings.NewReader("preview-bytes")); err == nil {
		t.Fatal("expected the upload to fail")
	}
	previewQueue.Lock()
	lease := previewQueue.leases[job.ID]
	previewQueue.Unlock()
	if lease == nil || lease.Completing {
		t.Fatalf("failed upload should leave the job in progress, lease=%v", lease)
	}
}

func TestPreviewLeaseDoesNotExpire(t *testing.T) {
	resetWorkForTest()
	start := time.Now()
	nowFunc = func() time.Time { return start }
	EnqueueTestPreview(t.Context(), "/videos/a.mp4", "180_sbs", "stay.mp4", 10, 0.4, 4, 400, false)
	job, ok := ClaimWork(t.Context(), WorkClient{ClientID: "a"})
	if !ok {
		t.Fatal("expected a preview job")
	}
	start = start.Add(2 * time.Minute)
	if n := SweepExpiredWork(t.Context()); n != 0 {
		t.Fatalf("preview lease must not expire, swept %d", n)
	}
	if cancel, err := ReportProgress(t.Context(), job.ID, WorkProgress{ClientID: "a"}); err != nil || cancel {
		t.Fatalf("preview lease should still be in progress, cancel=%v err=%v", cancel, err)
	}
}

func setPreviewDirForTest(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	prev := common.VideoPreviewDir
	common.VideoPreviewDir = dir
	t.Cleanup(func() { common.VideoPreviewDir = prev })
	return dir
}

func TestPreviewProgressAfterRestartIsAcceptedUntilStored(t *testing.T) {
	resetWorkForTest()
	dir := setPreviewDirForTest(t)

	progress := WorkProgress{ClientID: "a", Kind: jobKindPreview, SceneID: "slr-1", PreviewFilename: "slr-1.mp4"}
	if cancel, err := ReportProgress(t.Context(), "old-preview-id", progress); err != nil || cancel {
		t.Fatalf("progress for missing preview should be accepted, cancel=%v err=%v", cancel, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "slr-1.mp4"), []byte("preview"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReportProgress(t.Context(), "old-preview-id", progress); !errors.Is(err, ErrPreviewStored) {
		t.Fatalf("stored preview progress should be 409 conflict, err=%v", err)
	}
	if _, err := ReportProgress(t.Context(), "old-preview-id", WorkProgress{ClientID: "a"}); !errors.Is(err, ErrUnknownJob) {
		t.Fatalf("unknown job without preview identity should stay unknown, err=%v", err)
	}
}

func TestPreviewProgressLiveLeaseDetectsStoredPreview(t *testing.T) {
	resetWorkForTest()
	dir := setPreviewDirForTest(t)
	EnqueueTestPreview(t.Context(), "/videos/a.mp4", "180_sbs", "already.mp4", 10, 0.4, 4, 400, false)
	job, ok := ClaimWork(t.Context(), WorkClient{ClientID: "a"})
	if !ok || job.Kind != jobKindPreview {
		t.Fatalf("expected preview job, got %+v ok=%v", job, ok)
	}
	if err := os.WriteFile(filepath.Join(dir, "already.mp4"), []byte("preview"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReportProgress(t.Context(), job.ID, WorkProgress{ClientID: "a"}); !errors.Is(err, ErrPreviewStored) {
		t.Fatalf("live preview progress should return conflict when stored, err=%v", err)
	}
	previewQueue.Lock()
	lease := previewQueue.leases[job.ID]
	previewQueue.Unlock()
	if lease != nil {
		t.Fatal("stored preview lease should be settled")
	}
	if status := GetPreviewQueueStatus(t.Context()); status.Running {
		t.Fatalf("preview run should finish after stored conflict: %+v", status)
	}
}

func TestSavePreviewLeaseLessRecovery(t *testing.T) {
	resetWorkForTest()
	dir := setPreviewDirForTest(t)
	upload := PreviewUpload{ClientID: "a", Kind: jobKindPreview, Filename: "recovered.mp4"}
	cancel, err := SavePreview(t.Context(), "old-preview-id", upload, strings.NewReader("new-preview"))
	if err != nil || cancel {
		t.Fatalf("first upload should be accepted, cancel=%v err=%v", cancel, err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "recovered.mp4"))
	if err != nil || string(got) != "new-preview" {
		t.Fatalf("stored preview = %q err=%v", got, err)
	}
	if _, err := SavePreview(t.Context(), "old-preview-id", upload, strings.NewReader("overwrite")); !errors.Is(err, ErrPreviewStored) {
		t.Fatalf("second upload should conflict, err=%v", err)
	}
	got, _ = os.ReadFile(filepath.Join(dir, "recovered.mp4"))
	if string(got) != "new-preview" {
		t.Fatalf("stored preview was overwritten: %q", got)
	}
	if _, err := SavePreview(t.Context(), "old-preview-id", PreviewUpload{ClientID: "a"}, strings.NewReader("x")); !errors.Is(err, ErrUnknownJob) {
		t.Fatalf("upload without preview identity should stay unknown, err=%v", err)
	}
}

func TestSavePreviewLiveLeaseDetectsStoredPreview(t *testing.T) {
	resetWorkForTest()
	dir := setPreviewDirForTest(t)
	EnqueueTestPreview(t.Context(), "/videos/a.mp4", "180_sbs", "exists.mp4", 10, 0.4, 4, 400, false)
	job, ok := ClaimWork(t.Context(), WorkClient{ClientID: "a"})
	if !ok || job.Kind != jobKindPreview {
		t.Fatalf("expected preview job, got %+v ok=%v", job, ok)
	}
	if err := os.WriteFile(filepath.Join(dir, "exists.mp4"), []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := SavePreview(t.Context(), job.ID, PreviewUpload{ClientID: "a"}, strings.NewReader("new")); !errors.Is(err, ErrPreviewStored) {
		t.Fatalf("upload onto stored preview should conflict, err=%v", err)
	}
	got, _ := os.ReadFile(filepath.Join(dir, "exists.mp4"))
	if string(got) != "old" {
		t.Fatalf("stored preview was overwritten: %q", got)
	}
	previewQueue.Lock()
	lease := previewQueue.leases[job.ID]
	previewQueue.Unlock()
	if lease != nil {
		t.Fatal("stored preview lease should be settled")
	}
}
