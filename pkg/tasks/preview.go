package tasks

import . "github.com/xbapps/xbvr/pkg/otel"

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/xbapps/xbvr/pkg/common"
	"github.com/xbapps/xbvr/pkg/config"
	"github.com/xbapps/xbvr/pkg/ffprobe"
	"github.com/xbapps/xbvr/pkg/models"
	"go.opentelemetry.io/otel/metric"
	"gorm.io/gorm"
)

var (
	previewRunsCounter, _      = Meter().Int64Counter("xbvr.tasks.preview.runs", metric.WithDescription("Number of preview generation runs"))
	previewGeneratedCounter, _ = Meter().Int64Counter("xbvr.tasks.preview.generated", metric.WithDescription("Number of previews successfully generated"))
	previewFailedCounter, _    = Meter().Int64Counter("xbvr.tasks.preview.failed", metric.WithDescription("Number of previews that failed to render"))
)

// PreviewQueueStatus describes the state of the preview generation queue and
// is propagated to the UI via the "options.previews.queue" websocket topic.
type PreviewQueueStatus struct {
	Running      bool   `json:"running"`
	Stopping     bool   `json:"stopping"`
	Total        int    `json:"total"`
	Completed    int    `json:"completed"`
	Remaining    int    `json:"remaining"`
	CurrentScene string `json:"currentScene"`
}

var previewQueue = struct {
	sync.Mutex
	status PreviewQueueStatus
	stop   bool
}{}

// GetPreviewQueueStatus returns a snapshot of the preview generation queue.
func GetPreviewQueueStatus(ctx context.Context) PreviewQueueStatus {
	ctx, span := XBVRTrace.Start(ctx, "tasks.GetPreviewQueueStatus")
	defer span.End()
	previewQueue.Lock()
	defer previewQueue.Unlock()
	return previewQueue.status
}

// StopPreviewGeneration requests the preview generation queue to stop. The
// currently running ffmpeg process is killed (within ~500ms) and no further
// snippets or scenes are processed.
func StopPreviewGeneration(ctx context.Context) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.StopPreviewGeneration")
	defer span.End()
	previewQueue.Lock()
	if previewQueue.status.Running {
		previewQueue.stop = true
		previewQueue.status.Stopping = true
	}
	previewQueue.Unlock()
	publishPreviewQueueStatus(ctx)
}

func previewStopRequested(ctx context.Context) bool {
	ctx, span := XBVRTrace.Start(ctx, "tasks.previewStopRequested")
	defer span.End()
	previewQueue.Lock()
	defer previewQueue.Unlock()
	return previewQueue.stop
}

func publishPreviewQueueStatus(ctx context.Context) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.publishPreviewQueueStatus")
	defer span.End()
	previewQueue.Lock()
	status := previewQueue.status
	previewQueue.Unlock()

	common.PublishWS(ctx, "options.previews.queue", map[string]interface{}{
		"running":      status.Running,
		"stopping":     status.Stopping,
		"total":        status.Total,
		"completed":    status.Completed,
		"remaining":    status.Remaining,
		"currentScene": status.CurrentScene,
	})
}

func GeneratePreviews(ctx context.Context, endTime *time.Time) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.GeneratePreviews")
	defer span.End()
	if models.CheckLock(ctx, "previews") {
		return
	}
	models.CreateLock(ctx, "previews")
	defer models.RemoveLock(ctx, "previews")
	previewRunsCounter.Add(ctx, 1)

	// Sweep stale per-render temp directories left behind by crashed renders
	if entries, err := filepath.Glob(filepath.Join(common.VideoPreviewDir, "tmp-*")); err == nil {
		for _, e := range entries {
			os.RemoveAll(e)
		}
	}

	slog.InfoContext(ctx, "Generating previews")
	db, _ := models.GetDB(ctx)

	var scenes []models.Scene
	scenes, _ = gorm.G[models.Scene](db).Where("is_available = ?", true).Where("has_video_preview = ?", false).Order("release_date desc").Find(ctx)

	previewQueue.Lock()
	previewQueue.stop = false
	previewQueue.status = PreviewQueueStatus{
		Running:   true,
		Total:     len(scenes),
		Remaining: len(scenes),
	}
	previewQueue.Unlock()
	publishPreviewQueueStatus(ctx)

	defer func() {
		previewQueue.Lock()
		previewQueue.status.Running = false
		previewQueue.status.Stopping = false
		previewQueue.status.CurrentScene = ""
		previewQueue.Unlock()
		publishPreviewQueueStatus(ctx)
	}()

	for _, scene := range scenes {
		ctx, span := XBVRTrace.Start(ctx, "tasks.generatePreviewScene")
		if previewStopRequested(ctx) {
			span.End()
			slog.InfoContext(ctx, "Preview generation stopped by user")
			break
		}
		files, _ := scene.GetFiles(ctx)
		if len(files) > 0 {
			if endTime != nil && time.Now().After(*endTime) {
				span.End()
				return
			}
			previewQueue.Lock()
			previewQueue.status.CurrentScene = scene.SceneID
			previewQueue.Unlock()
			publishPreviewQueueStatus(ctx)

			i := 0
			for i < len(files) && files[i].Exists(ctx) {
				if previewStopRequested(ctx) {
					break
				}
				if files[i].Type == "video" {
					slog.InfoContext(ctx, "Rendering preview", "scene", scene.SceneID)
					destFile := filepath.Join(common.VideoPreviewDir, scene.SceneID+".mp4")
					err := RenderPreview(
						ctx,
						files[i].GetPath(ctx),
						destFile,
						files[i].VideoProjection,
						config.Config.Library.Preview.StartTime,
						config.Config.Library.Preview.SnippetLength,
						config.Config.Library.Preview.SnippetAmount,
						config.Config.Library.Preview.Resolution,
						config.Config.Library.Preview.ExtraSnippet,
					)
					if err == nil {
						scene.HasVideoPreview = true
						scene.Save(ctx)
						previewGeneratedCounter.Add(ctx, 1)
						break
					} else {
						slog.WarnContext(ctx, "Error rendering preview", "error", err)
						previewFailedCounter.Add(ctx, 1)
					}
				}
				i++
			}
		}

		previewQueue.Lock()
		previewQueue.status.Completed++
		previewQueue.status.Remaining--
		previewQueue.Unlock()
		publishPreviewQueueStatus(ctx)
		span.End()
	}
	slog.InfoContext(ctx, "Previews generated")
}

func RenderPreview(ctx context.Context, inputFile string, destFile string, videoProjection string, startTime int, snippetLength float64, snippetAmount int, resolution int, extraSnippet bool) error {
	ctx, span := XBVRTrace.Start(ctx, "tasks.RenderPreview")
	defer span.End()
	// Use a per-render temp directory: a shared one races when previews are
	// rendered concurrently (e.g. queue worker + test-preview from options).
	if err := os.MkdirAll(common.VideoPreviewDir, os.ModePerm); err != nil {
		return err
	}
	tmpPath, err := os.MkdirTemp(common.VideoPreviewDir, "tmp-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmpPath)

	ffmpegPath, err := resolveBinary(ctx, "ffmpeg")
	if err != nil {
		return err
	}

	// Get video duration
	ffdata, err := ffprobe.GetProbeData(ctx, inputFile, time.Second*10)
	if err != nil {
		return err
	}
	vs := ffdata.GetFirstVideoStream()
	if vs == nil {
		return errors.New("no video stream found")
	}
	dur := ffdata.Format.DurationSeconds

	crop := "iw/2:ih:iw/2:ih" // LR videos
	rect := cropRect{w: vs.Width / 2, h: vs.Height, x: vs.Width / 2, y: 0}
	if vs.Height == vs.Width {
		crop = "iw/2:ih/2:iw/4:ih/2" // TB videos
		rect = cropRect{w: vs.Width / 2, h: vs.Height / 2, x: vs.Width / 4, y: vs.Height / 2}
	}
	flat := videoProjection == "flat"
	if flat {
		crop = "iw:ih:iw:ih" // flat videos
		rect = cropRect{w: vs.Width, h: vs.Height, x: 0, y: 0}
	}
	// Mono 360 crop args: (no way of accurately determining)
	// "iw/2:ih:iw/4:ih"

	transcoder, err := newPreviewTranscoder(
		ctx, ffmpegPath, inputFile, vs.CodecName, vs.PixFmt, vs.Width, vs.Height, flat, crop, rect, resolution, snippetLength, startTime,
	)
	if err != nil {
		return err
	}

	// Prepare snippets
	interval := (dur - float64(startTime)) / float64(snippetAmount)
	for i := 1; i <= snippetAmount; i++ {
		if previewStopRequested(ctx) {
			return errors.New("preview generation stopped")
		}
		start := time.Duration(float64(i)*interval+float64(startTime)) * time.Second
		snippetFile := filepath.Join(tmpPath, fmt.Sprintf("%v.mp4", i))
		if err := transcoder.renderSnippet(ctx, start, snippetFile); err != nil {
			return err
		}
	}

	// Ensure ending is always in preview
	if extraSnippet && dur/float64(snippetAmount) > float64(150) && !previewStopRequested(ctx) {
		snippetAmount = snippetAmount + 1

		start := time.Duration(dur-float64(150)) * time.Second
		snippetFile := filepath.Join(tmpPath, fmt.Sprintf("%v.mp4", snippetAmount))
		if err := transcoder.renderSnippet(ctx, start, snippetFile); err != nil {
			return err
		}
	}

	// Prepare concat file
	concatFile := filepath.Join(tmpPath, "concat.txt")
	f, err := os.Create(concatFile)
	if err != nil {
		return err
	}
	for i := 1; i <= snippetAmount; i++ {
		f.WriteString(fmt.Sprintf("file '%v.mp4'\n", i))
	}
	f.Close()

	// Save result
	if err := os.MkdirAll(filepath.Dir(destFile), os.ModePerm); err != nil {
		return err
	}
	args := []string{
		"-y",
		"-f", "concat",
		"-safe", "0",
		"-i", filepath.ToSlash(concatFile),
		"-c", "copy",
		filepath.ToSlash(destFile),
	}
	if err := runFFmpeg(ctx, ffmpegPath, args...); err != nil {
		return err
	}

	return nil
}
