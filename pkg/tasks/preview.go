package tasks

import . "github.com/xbapps/xbvr/pkg/otel"

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"sync"

	"github.com/xbapps/xbvr/pkg/common"
	"github.com/xbapps/xbvr/pkg/config"
	"github.com/xbapps/xbvr/pkg/models"
	"go.opentelemetry.io/otel/metric"
	"gorm.io/gorm"
)

var (
	previewRunsCounter, _      = Meter().Int64Counter("xbvr.tasks.preview.runs", metric.WithDescription("Number of preview generation runs"))
	previewGeneratedCounter, _ = Meter().Int64Counter("xbvr.tasks.preview.generated", metric.WithDescription("Number of previews successfully generated"))
	previewFailedCounter, _    = Meter().Int64Counter("xbvr.tasks.preview.failed", metric.WithDescription("Number of previews that failed to render"))
)

// PreviewQueueStatus describes the state of the preview generation queue.
type PreviewQueueStatus struct {
	Running      bool   `json:"running"`
	Stopping     bool   `json:"stopping"`
	Total        int    `json:"total"`
	Completed    int    `json:"completed"`
	Remaining    int    `json:"remaining"`
	CurrentScene string `json:"currentScene"`
}

// previewJob is one preview the external transcoder should render and upload.
type previewJob struct {
	scene         models.Scene
	sourcePath    string
	projection    string
	outputName    string
	startTime     int
	snippetLength float64
	snippetAmount int
	resolution    int
	extraSnippet  bool
	manual        bool
	test          bool
	explicitFails int
	key           string
}

// previewQueue is deliberately in-memory only and is never serialized to disk.
// Previews are reconstructible from the scenes table (is_available=true,
// has_video_preview=false): a restart drops queued/in-flight previews, workers
// get ErrUnknownJob for old preview job IDs, and the next GeneratePreviews run
// backfills the missing scenes. Only the transcode queue is persisted.
var previewQueue = struct {
	sync.Mutex
	items  []previewJob
	leases map[string]*workLease
	queued map[string]bool
	status PreviewQueueStatus
	stop   bool
}{
	leases: make(map[string]*workLease),
	queued: make(map[string]bool),
}

// GetPreviewQueueStatus returns a snapshot of the preview generation queue.
func GetPreviewQueueStatus(ctx context.Context) PreviewQueueStatus {
	ctx, span := XBVRTrace.Start(ctx, "tasks.GetPreviewQueueStatus")
	defer span.End()
	previewQueue.Lock()
	defer previewQueue.Unlock()
	return previewQueue.status
}

// StopPreviewGeneration asks connected transcoders to abort preview work and
// drops anything still queued.
func StopPreviewGeneration(ctx context.Context) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.StopPreviewGeneration")
	defer span.End()
	previewQueue.Lock()
	defer previewQueue.Unlock()
	if !previewQueue.status.Running && len(previewQueue.leases) == 0 && len(previewQueue.items) == 0 {
		return
	}
	previewQueue.stop = true
	previewQueue.status.Stopping = true
	previewQueue.status.Running = len(previewQueue.leases) > 0
	for _, it := range previewQueue.items {
		delete(previewQueue.queued, it.key)
	}
	previewQueue.items = nil
	for _, lease := range previewQueue.leases {
		lease.Cancel = true
	}
	previewQueue.status.Remaining = len(previewQueue.leases)
	previewQueue.status.Total = previewQueue.status.Completed + len(previewQueue.leases)
	if len(previewQueue.leases) == 0 {
		finishPreviewLocked()
	}
}

func GeneratePreviews(ctx context.Context) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.GeneratePreviews")
	defer span.End()
	if models.CheckLock(ctx, "previews") {
		return
	}
	models.CreateLock(ctx, "previews")
	defer models.RemoveLock(ctx, "previews")
	previewRunsCounter.Add(ctx, 1)

	if entries, err := filepath.Glob(filepath.Join(common.VideoPreviewDir, "tmp-*")); err == nil {
		for _, e := range entries {
			os.RemoveAll(e)
		}
	}

	slog.InfoContext(ctx, "Queueing previews")
	db, _ := models.GetDB(ctx)
	scenes, _ := gorm.G[models.Scene](db).Where("is_available = ?", true).Where("has_video_preview = ?", false).Order("release_date desc").Find(ctx)

	cfg := config.Config.Library.Preview
	jobs := make([]previewJob, 0, len(scenes))
	for _, scene := range scenes {
		files, _ := scene.GetFiles(ctx)
		for i := range files {
			if !files[i].Exists(ctx) || files[i].Type != "video" {
				continue
			}
			jobs = append(jobs, previewJob{
				scene:         scene,
				sourcePath:    files[i].GetPath(ctx),
				projection:    files[i].VideoProjection,
				outputName:    scene.SceneID + ".mp4",
				startTime:     cfg.StartTime,
				snippetLength: cfg.SnippetLength,
				snippetAmount: cfg.SnippetAmount,
				resolution:    cfg.Resolution,
				extraSnippet:  cfg.ExtraSnippet,
				key:           "preview:" + scene.SceneID,
			})
			break
		}
	}
	added := enqueuePreviewJobs(ctx, jobs, false)
	slog.InfoContext(ctx, "Enqueued preview batch", "candidates", len(jobs), "queued", added)
}

// EnqueueTestPreview queues a one-off preview rendered with the supplied
// settings. The file is uploaded under outputName. It does not set a scene's
// has_video_preview flag.
func EnqueueTestPreview(ctx context.Context, sourcePath, projection, outputName string, startTime int, snippetLength float64, snippetAmount int, resolution int, extraSnippet bool) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.EnqueueTestPreview")
	defer span.End()
	enqueuePreviewJobs(ctx, []previewJob{{
		sourcePath:    sourcePath,
		projection:    projection,
		outputName:    outputName,
		startTime:     startTime,
		snippetLength: snippetLength,
		snippetAmount: snippetAmount,
		resolution:    resolution,
		extraSnippet:  extraSnippet,
		manual:        true,
		test:          true,
		key:           "preview:test:" + outputName,
	}}, true)
}

func enqueuePreviewJobs(ctx context.Context, jobs []previewJob, front bool) int {
	ctx, span := XBVRTrace.Start(ctx, "tasks.enqueuePreviewJobs")
	defer span.End()
	if len(jobs) == 0 {
		return 0
	}
	previewQueue.Lock()
	defer previewQueue.Unlock()
	add := make([]previewJob, 0, len(jobs))
	for _, job := range jobs {
		if previewQueue.queued[job.key] {
			continue
		}
		previewQueue.queued[job.key] = true
		add = append(add, job)
	}
	if len(add) == 0 {
		return 0
	}
	if front {
		previewQueue.items = append(add, previewQueue.items...)
	} else {
		previewQueue.items = append(previewQueue.items, add...)
	}
	fresh := len(previewQueue.leases) == 0 && previewQueue.status.Completed == 0 && !previewQueue.status.Running
	// A new request clears a previous stop so the new items can be claimed.
	// Leases already marked cancel stay cancelled.
	previewQueue.stop = false
	previewQueue.status.Stopping = false
	previewQueue.status.Running = true
	if fresh {
		previewQueue.status.Completed = 0
		previewQueue.status.Total = len(previewQueue.items)
		previewQueue.status.Remaining = len(previewQueue.items)
	} else {
		previewQueue.status.Total += len(add)
		previewQueue.status.Remaining += len(add)
	}
	return len(add)
}

func finishPreviewLocked() {
	previewQueue.stop = false
	previewQueue.status.Running = false
	previewQueue.status.Stopping = false
	previewQueue.status.CurrentScene = ""
	previewQueue.status.Total = len(previewQueue.items)
	previewQueue.status.Completed = 0
	previewQueue.status.Remaining = len(previewQueue.items)
}
