package tasks

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/xbapps/xbvr/pkg/config"
	"github.com/xbapps/xbvr/pkg/ffprobe"
	"github.com/xbapps/xbvr/pkg/models"
	. "github.com/xbapps/xbvr/pkg/otel"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"gorm.io/gorm"
)

var (
	transcodeRunsCounter, _      = Meter().Int64Counter("xbvr.tasks.transcode.runs", metric.WithDescription("Number of transcode queue runs"))
	transcodeGeneratedCounter, _ = Meter().Int64Counter("xbvr.tasks.transcode.generated", metric.WithDescription("Number of videos successfully transcoded"))
	transcodeFailedCounter, _    = Meter().Int64Counter("xbvr.tasks.transcode.failed", metric.WithDescription("Number of videos that failed to transcode"))
)

// TranscodeOutputPrefix marks transcoded variants on disk; such files are
// never themselves transcode candidates.
const TranscodeOutputPrefix = "XBVR_transcode_"

// transcodeTimeout bounds a single transcode. Full-library transcodes can be
// long, so this is far more generous than the preview snippet timeout.
const transcodeTimeout = 8 * time.Hour

// TranscodeQueueStatus describes the state of the transcode queue and is
// polled by the UI via GET /api/task/transcode/status.
type TranscodeQueueStatus struct {
	Running      bool   `json:"running"`
	Stopping     bool   `json:"stopping"`
	Total        int    `json:"total"`
	Completed    int    `json:"completed"`
	Remaining    int    `json:"remaining"`
	CurrentScene string `json:"currentScene"`
}

type transcodeItem struct {
	scene   models.Scene
	file    models.File
	plan    models.TranscodePlan
	manual  bool // manually queued (front of queue) vs cron/auto
	endTime *time.Time
}

var transcodeQueue = struct {
	sync.Mutex
	items      []transcodeItem // index 0 = front; manual items inserted here
	worker     bool            // a worker goroutine is running
	inFlight   int             // goroutines currently running or queued on the semaphore
	stop       bool
	// processAll: when true (an auto/cron batch is enqueued), the worker
	// processes every queued item. When false (run started by a manual
	// trigger), only manual items are processed; non-manual batch items stay
	// queued untouched for the next auto run.
	processAll bool
	queued     map[string]bool // variant (fileID:device) queued or in flight (dedup)
	inFlightItems map[string]transcodeItem // variants currently being processed
	progressByVariant map[string]transcodeProgress // per-variant live progress (in-memory only)
	status     TranscodeQueueStatus
}{
	queued:        make(map[string]bool),
	inFlightItems: make(map[string]transcodeItem),
	progressByVariant: make(map[string]transcodeProgress),
}

// transcodeProgress is the live progress of one in-flight transcode, parsed
// from ffmpeg's `-progress pipe:2` output. In-memory only — never persisted.
type transcodeProgress struct {
	OutSeconds float64 // output runtime written so far
	Duration   float64 // source runtime
	Percent    float64 // OutSeconds/Duration*100 (capped at 100)
	Speed      string  // ffmpeg's speed report, e.g. "1.3x"
}

// variantKey identifies one transcode variant (source file × target device).
// The same source file may hold one queue item per quality level.
func variantKey(it transcodeItem) string {
	return fmt.Sprintf("%d:%s", it.file.ID, it.plan.Device)
}

// setTranscodeProgress updates the live progress of one in-flight variant
// from a parsed ffmpeg `out_time`/`speed` line. outSec < 0 means "only the
// speed changed — keep the accumulated runtime".
func setTranscodeProgress(key string, duration, outSec float64, speed string) {
	transcodeQueue.Lock()
	defer transcodeQueue.Unlock()
	p := transcodeQueue.progressByVariant[key]
	p.Duration = duration
	if outSec >= 0 {
		p.OutSeconds = outSec
		if duration > 0 {
			p.Percent = outSec / duration * 100
			if p.Percent > 100 {
				p.Percent = 100
			}
			if p.Percent < 0 {
				p.Percent = 0
			}
		}
	}
	if speed != "" {
		p.Speed = speed
	}
	transcodeQueue.progressByVariant[key] = p
}

// GetTranscodeQueueStatus returns a snapshot of the transcode queue.
func GetTranscodeQueueStatus(ctx context.Context) TranscodeQueueStatus {
	ctx, span := XBVRTrace.Start(ctx, "tasks.GetTranscodeQueueStatus")
	defer span.End()
	transcodeQueue.Lock()
	defer transcodeQueue.Unlock()
	return transcodeQueue.status
}

// TranscodeQueueItem describes one queued or in-flight transcode variant,
// returned by GET /api/task/transcode/queue for the UI's per-variant markers
// and live progress.
type TranscodeQueueItem struct {
	SceneID     string `json:"sceneId"`
	ScenePK     uint   `json:"scenePk"`
	FileID      uint   `json:"fileId"`
	Device      string `json:"device"`
	Label       string `json:"label"`
	OutFilename string `json:"outFilename"`
	Manual      bool   `json:"manual"`
	InFlight    bool   `json:"inFlight"`
	// Live progress (in-flight only; zero for queued items).
	Percent    float64 `json:"percent"`
	Speed      string  `json:"speed"`
	OutSeconds float64 `json:"outSeconds"`
	Duration   float64 `json:"duration"`
}

// GetTranscodeQueueItems returns a snapshot of the queued and in-flight
// transcode variants.
func GetTranscodeQueueItems(ctx context.Context) []TranscodeQueueItem {
	ctx, span := XBVRTrace.Start(ctx, "tasks.GetTranscodeQueueItems")
	defer span.End()
	transcodeQueue.Lock()
	defer transcodeQueue.Unlock()
	out := make([]TranscodeQueueItem, 0, len(transcodeQueue.items)+transcodeQueue.inFlight)
	toItem := func(it transcodeItem, inFlight bool) TranscodeQueueItem {
		qi := TranscodeQueueItem{
			SceneID:     it.scene.SceneID,
			ScenePK:     it.scene.ID,
			FileID:      it.file.ID,
			Device:      it.plan.Device,
			Label:       it.plan.Label,
			OutFilename: it.plan.OutFilename,
			Manual:      it.manual,
			InFlight:    inFlight,
			Duration:    it.file.VideoDuration,
		}
		if inFlight {
			if p, ok := transcodeQueue.progressByVariant[variantKey(it)]; ok {
				qi.Percent = p.Percent
				qi.Speed = p.Speed
				qi.OutSeconds = p.OutSeconds
				if p.Duration > 0 {
					qi.Duration = p.Duration
				}
			}
		}
		return qi
	}
	for _, it := range transcodeQueue.items {
		out = append(out, toItem(it, false))
	}
	for _, it := range transcodeQueue.inFlightItems {
		out = append(out, toItem(it, true))
	}
	return out
}

// StopTranscodeGeneration requests the queue to stop after the current file.
func StopTranscodeGeneration(ctx context.Context) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.StopTranscodeGeneration")
	defer span.End()
	transcodeQueue.Lock()
	if transcodeQueue.worker {
		transcodeQueue.stop = true
		transcodeQueue.status.Stopping = true
	}
	transcodeQueue.Unlock()
}

func transcodeStopRequested() bool {
	transcodeQueue.Lock()
	defer transcodeQueue.Unlock()
	return transcodeQueue.stop
}

// enqueueTranscodes appends items to the queue (front=true inserts at the
// head so manually-triggered transcodes jump ahead of an in-flight cron
// batch) and starts the worker if it is idle. front=true items are manual;
// front=false is the auto/cron batch. It is safe to call from many
// goroutines. Duplicates (the same variant = file × device already queued or
// in flight) are skipped; the same source file may hold one item per quality
// level. Returns the number of items actually queued.
func enqueueTranscodes(items []transcodeItem, front bool) int {
	if len(items) == 0 {
		return 0
	}
	transcodeQueue.Lock()
	// Manual trigger for a variant that's already queued as a batch item:
	// promote it — remove the batch entry so it can be re-inserted at the
	// front as a manual item (the user wants this one NOW, alone).
	if front {
		kept := transcodeQueue.items[:0]
		for _, ex := range transcodeQueue.items {
			isDup := false
			for _, it := range items {
				if !ex.manual && variantKey(ex) == variantKey(it) {
					isDup = true
					break
				}
			}
			if !isDup {
				kept = append(kept, ex)
			} else {
				delete(transcodeQueue.queued, variantKey(ex))
				transcodeQueue.status.Total--
				transcodeQueue.status.Remaining--
				if transcodeQueue.status.Remaining < 0 {
					transcodeQueue.status.Remaining = 0
				}
			}
		}
		transcodeQueue.items = kept
	}
	add := make([]transcodeItem, 0, len(items))
	for _, it := range items {
		if !transcodeQueue.queued[variantKey(it)] {
			transcodeQueue.queued[variantKey(it)] = true
			add = append(add, it)
		}
	}
	if len(add) == 0 {
		transcodeQueue.Unlock()
		return 0
	}
	if front {
		transcodeQueue.items = append(add, transcodeQueue.items...)
	} else {
		transcodeQueue.items = append(transcodeQueue.items, add...)
		transcodeQueue.processAll = true // an auto batch upgrades any active run
	}
	if !transcodeQueue.worker {
		// Starting a fresh run: a manual run processes only manual items; an
		// auto run processes everything.
		transcodeQueue.processAll = !front
		// Counters reflect the queue contents for the new run.
		transcodeQueue.status.Total = len(transcodeQueue.items)
		transcodeQueue.status.Completed = 0
		transcodeQueue.status.Remaining = len(transcodeQueue.items)
		transcodeQueue.status.CurrentScene = ""
		transcodeQueue.worker = true
		transcodeQueue.status.Running = true
		transcodeQueue.status.Stopping = false
		transcodeQueue.stop = false
		go runTranscodeWorker()
	} else {
		transcodeQueue.status.Total += len(add)
		transcodeQueue.status.Remaining += len(add)
	}
	transcodeQueue.Unlock()
	return len(add)
}

// runTranscodeWorker drains the queue, dispatching up to
// config.Config.Library.Transcoding.Concurrency transcodes in parallel.
// Items are processed front-first; manual items always run. When the current
// run was started by a manual-only trigger (processAll=false), non-manual
// batch items are NOT picked up — they stay queued untouched for the next
// auto run, and the worker idles once no manual items remain. It holds the
// "transcode" KV lock for its whole run so the cron and manual triggers
// share one execution stream.
func runTranscodeWorker() {
	ctx, span := XBVRTrace.Start(context.Background(), "tasks.runTranscodeWorker")
	defer span.End()
	if models.CheckLock(ctx, "transcode") {
		// Another worker beat us to it (or another XBVR process holds the
		// lock); bail — the next enqueue will try again.
		transcodeQueue.Lock()
		transcodeQueue.worker = false
		transcodeQueue.Unlock()
		return
	}
	models.CreateLock(ctx, "transcode")
	defer func() {
		models.RemoveLock(ctx, "transcode")
		transcodeQueue.Lock()
		defer transcodeQueue.Unlock()
		transcodeQueue.worker = false
		transcodeQueue.stop = false
		transcodeQueue.processAll = false
		transcodeQueue.status.Running = false
		transcodeQueue.status.Stopping = false
		// Counters reflect what stays queued for the next run; when the queue
		// drained fully the UI shows a clean "Not running" state.
		if len(transcodeQueue.items) > 0 {
			transcodeQueue.status.Total = len(transcodeQueue.items) + transcodeQueue.inFlight
			transcodeQueue.status.Remaining = len(transcodeQueue.items)
		} else {
			transcodeQueue.status.Total = 0
			transcodeQueue.status.Completed = 0
			transcodeQueue.status.Remaining = 0
		}
		transcodeQueue.status.CurrentScene = ""
	}()

	concurrency := config.Config.Library.Transcoding.Concurrency
	if concurrency < 1 {
		concurrency = 1
	}
	sem := make(chan struct{}, concurrency)
	var wg sync.WaitGroup

	for {
		// Acquire a concurrency slot BEFORE popping: at most `concurrency`
		// items are ever in flight; the rest stay queued (so "stop" and the
		// manual-only gating leave untouched items in the queue).
		sem <- struct{}{}
		transcodeQueue.Lock()
		if transcodeQueue.stop {
			transcodeQueue.Unlock()
			<-sem
			break
		}
		if len(transcodeQueue.items) == 0 {
			// Queue empty: idle once in-flight work is done.
			transcodeQueue.Unlock()
			<-sem
			if transcodeQueue.inFlight == 0 {
				return
			}
			wg.Wait()
			continue
		}
		item := transcodeQueue.items[0]
		if !item.manual && !transcodeQueue.processAll {
			// Manual-only run: leave non-manual batch items queued, untouched.
			transcodeQueue.Unlock()
			<-sem
			if transcodeQueue.inFlight == 0 {
				return
			}
			wg.Wait()
			continue
		}
		transcodeQueue.items = transcodeQueue.items[1:]
		transcodeQueue.inFlight++
		transcodeQueue.inFlightItems[variantKey(item)] = item
		transcodeQueue.status.CurrentScene = item.scene.SceneID
		transcodeQueue.Unlock()

		wg.Add(1)
		go func(it transcodeItem) {
			defer wg.Done()
			defer func() { <-sem }() // release the concurrency slot
			defer func() {
				transcodeQueue.Lock()
				delete(transcodeQueue.queued, variantKey(it))
				delete(transcodeQueue.inFlightItems, variantKey(it))
				delete(transcodeQueue.progressByVariant, variantKey(it))
				transcodeQueue.inFlight--
				transcodeQueue.status.Completed++
				transcodeQueue.status.Remaining--
				if transcodeQueue.status.Remaining < 0 {
					transcodeQueue.status.Remaining = 0
				}
				transcodeQueue.Unlock()
			}()

			cctx, cspan := XBVRTrace.Start(ctx, "tasks.transcodeFile")
			defer cspan.End()
			if transcodeStopRequested() || (it.endTime != nil && time.Now().After(*it.endTime)) {
				transcodeQueue.Lock()
				transcodeQueue.stop = true
				transcodeQueue.Unlock()
				return
			}
			if err := executeTranscodePlan(cctx, it); err != nil {
				if errors.Is(err, errTranscodeSkipped) {
					slog.InfoContext(cctx, "Transcode skipped", "file", it.file.Filename, "reason", err)
				} else {
					transcodeFailedCounter.Add(cctx, 1)
					slog.ErrorContext(cctx, "Transcode failed", "file", it.file.Filename, "error", err)
				}
			}
		}(item)
	}
	// On stop: let in-flight goroutines finish (the stop watcher cancels
	// their ffmpeg processes) before releasing the lock.
	wg.Wait()
}

// GenerateTranscodes is the cron/auto entry point: it collects the single
// largest non-transcode red/orange candidate per scene for the configured
// target device and appends them to the back of the queue. If a manual run
// inserted items at the front, those still run first.
func GenerateTranscodes(ctx context.Context, endTime *time.Time) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.GenerateTranscodes")
	defer span.End()
	transcodeRunsCounter.Add(ctx, 1)
	target, _ := models.TranscodeTargetForDevice(config.Config.Library.Transcoding.TargetDevice)

	cands := transcodeCandidates(ctx, nil)
	items := make([]transcodeItem, 0, len(cands))
	for _, c := range cands {
		plan := target.PlanTranscode(c.file, c.scene.SceneID)
		items = append(items, transcodeItem{scene: c.scene, file: c.file, plan: plan, endTime: endTime})
	}
	added := enqueueTranscodes(items, false)
	slog.InfoContext(ctx, "Enqueued transcode batch", "candidates", len(cands), "queued", added, "device", target.Device)
}

// EnqueueSceneTranscode queues a single scene's best candidate for an
// explicit target device (manual trigger — never reads config) and inserts
// it at the FRONT of the queue so it runs ahead of any in-flight auto batch.
// Returns the chosen file and plan for the API response.
func EnqueueSceneTranscode(ctx context.Context, scene models.Scene, device string) (models.File, models.TranscodePlan, error) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.EnqueueSceneTranscode")
	defer span.End()
	target, ok := models.TranscodeTargetForDevice(device)
	if !ok {
		return models.File{}, models.TranscodePlan{}, fmt.Errorf("unknown target device %q", device)
	}

	cands := transcodeCandidates(ctx, &scene.ID)
	if len(cands) == 0 {
		return models.File{}, models.TranscodePlan{}, errors.New("no transcodable candidate (no red/orange file, or already transcoded)")
	}
	f := cands[0].file
	plan := target.PlanTranscode(f, scene.SceneID)
	added := enqueueTranscodes([]transcodeItem{{scene: scene, file: f, plan: plan, manual: true}}, true)
	if added == 0 {
		return f, plan, fmt.Errorf("already queued for %s", target.Label)
	}
	return f, plan, nil
}

// EnqueueTranscodeOnMatch enqueues a transcode for a freshly-matched file
// when "Transcode on Match" is enabled and the file is a red/orange
// candidate. Duplicate transcodes are skipped by the output-exists check in
// the executor, so this is safe to call on every match.
func EnqueueTranscodeOnMatch(ctx context.Context, scene models.Scene, file models.File) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.EnqueueTranscodeOnMatch")
	defer span.End()
	if !config.Config.Library.Transcoding.TranscodeOnMatch {
		return
	}
	if file.Type != "video" || strings.HasPrefix(file.Filename, TranscodeOutputPrefix) {
		return
	}
	status := models.TranscodeStatus(file.TranscodeStatus)
	if status != models.TranscodeStatusRed && status != models.TranscodeStatusOrange {
		return
	}
	target, _ := models.TranscodeTargetForDevice(config.Config.Library.Transcoding.TargetDevice)
	plan := target.PlanTranscode(file, scene.SceneID)
	enqueueTranscodes([]transcodeItem{{scene: scene, file: file, plan: plan, manual: true}}, true)
	slog.InfoContext(ctx, "Enqueued transcode on match", "file", file.Filename, "device", target.Device)
}

type transcodeCandidate struct {
	scene models.Scene
	file  models.File
}

// transcodeCandidates collects the largest non-transcode red/orange video
// file per scene (or just for one scene when scenePK is set). Transcoded
// outputs and unmatched files are excluded.
func transcodeCandidates(ctx context.Context, scenePK *uint) []transcodeCandidate {
	ctx, span := XBVRTrace.Start(ctx, "tasks.transcodeCandidates")
	defer span.End()
	db, _ := models.GetDB(ctx)

	query := gorm.G[models.File](db).
		Where("type = ?", "video").
		Where("scene_id IS NOT NULL AND scene_id != 0").
		Where("transcode_status IN ?", []int{int(models.TranscodeStatusRed), int(models.TranscodeStatusOrange)}).
		Where("filename NOT LIKE ?", TranscodeOutputPrefix+"%")
	if scenePK != nil {
		query = query.Where("scene_id = ?", *scenePK)
	}
	files, err := query.Find(ctx)
	if err != nil {
		slog.ErrorContext(ctx, "Failed to query transcode candidates", "error", err)
		return nil
	}

	best := map[uint]models.File{}
	for _, f := range files {
		if cur, ok := best[f.SceneID]; !ok || f.Size > cur.Size {
			best[f.SceneID] = f
		}
	}

	sceneIDs := make([]uint, 0, len(best))
	for id := range best {
		sceneIDs = append(sceneIDs, id)
	}
	var scenes []models.Scene
	if len(sceneIDs) > 0 {
		scenes, err = gorm.G[models.Scene](db).Where("id IN ?", sceneIDs).Find(ctx)
		if err != nil {
			slog.ErrorContext(ctx, "Failed to load candidate scenes", "error", err)
			return nil
		}
	}

	out := make([]transcodeCandidate, 0, len(scenes))
	for _, s := range scenes {
		out = append(out, transcodeCandidate{scene: s, file: best[s.ID]})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].file.Size > out[j].file.Size })
	return out
}

var errTranscodeSkipped = errors.New("transcode skipped")

// executeTranscodePlan runs one plan: skip when NoOp or when the same-named
// output already exists on disk ("assume transcoded"); otherwise hand off
// to the ffmpeg executor and, on success, register the output as a new file.
func executeTranscodePlan(ctx context.Context, item transcodeItem) error {
	ctx, span := XBVRTrace.Start(ctx, "tasks.executeTranscodePlan")
	defer span.End()
	plan := item.plan
	if plan.NoOp {
		return fmt.Errorf("%w: %s", errTranscodeSkipped, plan.Reason)
	}
	outPath := filepath.Join(plan.OutDir, plan.OutFilename)
	if _, err := os.Stat(outPath); err == nil {
		return fmt.Errorf("%w: output already exists (%s)", errTranscodeSkipped, plan.OutFilename)
	}
	tmpPath := outPath + ".tmp"
	// A stale temp from a killed process blocks nothing (-y would overwrite)
	// but wastes disk — sweep it before starting.
	_ = os.Remove(tmpPath)
	if err := runTranscode(ctx, item.file, item.scene, plan, tmpPath); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, outPath); err != nil {
		return fmt.Errorf("rename output: %w", err)
	}
	if err := registerTranscodeOutput(ctx, item, outPath); err != nil {
		slog.ErrorContext(ctx, "Failed to register transcode output", "file", plan.OutFilename, "error", err)
	}
	transcodeGeneratedCounter.Add(ctx, 1)
	return nil
}

// registerTranscodeOutput ffprobes the freshly written file and inserts a new
// files row so the variant appears in scene file lists and DeoVR/Heresphere
// sources, with DisplayName set to the plan's quality label.
func registerTranscodeOutput(ctx context.Context, item transcodeItem, outPath string) error {
	ctx, span := XBVRTrace.Start(ctx, "tasks.registerTranscodeOutput")
	defer span.End()
	plan := item.plan
	src := item.file

	probe, err := ffprobe.GetProbeData(ctx, outPath, 30*time.Second)
	var (
		w, h       int
		codec      string
		prof       string
		level      int
		depth      int
		pixFmt     string
		colorTrx   string
		bitrate    int
		dur        float64
		fpsStr     string
		fpsVal     float64
	)
	if err == nil && probe != nil {
		if vs := probe.GetFirstVideoStream(); vs != nil {
			w, h = vs.Width, vs.Height
			codec = vs.CodecName
			prof = vs.Profile
			level = vs.Level
			depth = vs.BitDepth()
			pixFmt = vs.PixFmt
			colorTrx = vs.ColorTransfer
			if vs.BitRate != "" {
				bitrate, _ = strconv.Atoi(vs.BitRate)
			}
			fpsStr = vs.AvgFrameRate
			if d, err := strconv.ParseFloat(vs.Duration, 64); err == nil {
				dur = d
			} else if probe.Format.DurationSeconds > 0 {
				dur = probe.Format.DurationSeconds
			}
		}
	}

	out := models.File{
		VolumeID:            src.VolumeID,
		Path:                plan.OutDir,
		Filename:            plan.OutFilename,
		Size:                fileSize(outPath),
		Type:                "video",
		SceneID:             item.scene.ID,
		VideoWidth:          w,
		VideoHeight:         h,
		VideoBitRate:        bitrate,
		VideoAvgFrameRate:   fpsStr,
		VideoCodecName:       codec,
		VideoProfile:         prof,
		VideoLevel:           level,
		VideoBitDepth:        depth,
		VideoPixFmt:          pixFmt,
		VideoColorTransfer:   colorTrx,
		VideoDuration:        dur,
		VideoProjection:      src.VideoProjection,
		HasAlpha:             plan.PreserveAlpha && src.HasAlpha,
		DisplayName:          plan.Label,
		TranscodeStatus:      int(models.TranscodeStatusGreen),
		CreatedTime:          time.Now(),
		UpdatedTime:          time.Now(),
	}
	out.VideoAvgFrameRateVal = fpsVal
	// Recompute fps val like CalculateFramerate does (ceil(num/den)).
	if i := strings.IndexByte(out.VideoAvgFrameRate, '/'); i > 0 {
		num, e1 := strconv.ParseFloat(out.VideoAvgFrameRate[:i], 64)
		den, e2 := strconv.ParseFloat(out.VideoAvgFrameRate[i+1:], 64)
		if e1 == nil && e2 == nil && den > 0 {
			out.VideoAvgFrameRateVal = num / den
			if frac := out.VideoAvgFrameRateVal - float64(int(out.VideoAvgFrameRateVal)); frac > 0 {
				out.VideoAvgFrameRateVal = float64(int(out.VideoAvgFrameRateVal) + 1)
			}
		}
	}
	if err := out.Save(ctx); err != nil {
		return err
	}
	// Refresh scene availability so the new variant counts.
	item.scene.UpdateStatus(ctx)
	return nil
}

func fileSize(path string) int64 {
	if st, err := os.Stat(path); err == nil {
		return st.Size()
	}
	return 0
}

// runTranscode executes one conversion with ffmpeg.
//
// Pipeline selection (verified against ffmpeg 9.0.2 on macOS):
//   - When a VideoToolbox HEVC encoder is available (macOS), decode is also
//     offloaded (-hwaccel videotoolbox) and the pixel format is the
//     HW-native one (nv12 / p010le / bgra). HW-accelled HEVC decode is the
//     dominant win; the software `scale` on the already-decoded frames is
//     cheap (verified ~1.09× realtime). scale_vt / hwupload does NOT
//     interoperate with hevc_videotoolbox in this build (encoder rejects
//     its frames), so the scale filter stays software.
//   - On other platforms the regular planar formats (yuv420p / yuv420p10le)
//     are used with whatever hardware/software HEVC encoder is present.
func runTranscode(ctx context.Context, src models.File, scene models.Scene, plan models.TranscodePlan, outPath string) error {
	ctx, span := XBVRTrace.Start(ctx, "tasks.runTranscode")
	defer span.End()
	ffmpegPath, err := resolveBinary(ctx, "ffmpeg")
	if err != nil {
		return fmt.Errorf("ffmpeg not available: %w", err)
	}

	needAlpha := src.HasAlpha && !config.Config.Library.Transcoding.IgnoreAlpha
	encoder, encoderArgs, encPixFmt, encProfile, hwDecode, err := pickEncoder(ctx, ffmpegPath, needAlpha, src)
	if err != nil {
		return err
	}

	// -nostats silences the \r frame chatter; -progress pipe:2 emits machine
	// progress lines we parse for per-variant percent + speed.
	args := []string{"-y", "-nostats", "-progress", "pipe:2"}
	if hwDecode != "" {
		args = append(args, "-hwaccel", hwDecode)
	}
	args = append(args, "-i", src.GetPath(ctx))

	// Video filter chain: optional downscale (lanczos), fps halving for
	// level-driven tradeoffs, and the pixel format.
	var vf []string
	if plan.Downscale {
		vf = append(vf, fmt.Sprintf("scale=%d:%d:flags=lanczos", plan.Width, plan.Height))
	}
	if plan.FPSHalved {
		vf = append(vf, "framestep=2")
	}
	vf = append(vf, "format="+encPixFmt)
	args = append(args, "-vf", strings.Join(vf, ","))

	// Encoder + its quality args (preset/crf for libx265, encoder-specific
	// quality for HW), then the profile / pixel format / level applied
	// uniformly so HW encoders get the same targeting as libx265.
	args = append(args, "-c:v", encoder)
	args = append(args, encoderArgs...)
	args = append(args, "-profile:v", encProfile, "-pix_fmt", encPixFmt)
	level := hevcLevelToDecimal(plan)
	if encoder == "libx265" {
		args = append(args, "-x265-params", fmt.Sprintf("level-idc=%.1f", level))
	} else {
		args = append(args, "-level", fmt.Sprintf("%.1f", level))
	}

	// Audio: pass through when already AAC, otherwise transcode to AAC 256k.
	audioCodec := sourceAudioCodec(ctx, src.GetPath(ctx))
	if audioCodec == "aac" {
		args = append(args, "-c:a", "copy")
	} else {
		args = append(args, "-c:a", "aac", "-b:a", "256k")
	}

	args = append(args,
		"-f", "mp4",
		"-movflags", "+faststart",
		"-metadata", "target_device="+plan.Device,
		"-metadata", "xbvr_scene_id="+scene.SceneID,
	)
	args = append(args, outPath)

	slog.InfoContext(ctx, "Starting transcode",
		"source", src.Filename, "output", plan.OutFilename,
		"encoder", encoder, "hwDecode", hwDecode, "pix_fmt", encPixFmt, "profile", encProfile,
		"width", plan.Width, "height", plan.Height,
		"fps", plan.FPS, "device", plan.Device, "alpha", needAlpha)

	key := fmt.Sprintf("%d:%s", src.ID, plan.Device)
	return runTranscodeFFmpeg(ctx, key, src.VideoDuration, ffmpegPath, args...)
}

// pickEncoder selects the HEVC encoder and the pixel format/profile for a
// transcode.
//
//   - When the target output needs an alpha channel (source has alpha AND the
//     plan preserves it — i.e. IgnoreAlpha is false), the bgra pixel format
//     is used to attempt alpha preservation. A hardware encoder that can
//     ingest bgra is preferred; libx265 is the fallback (HEVC cannot truly
//     encode alpha in mainstream builds, so this is best-effort).
//   - When no alpha is needed, the first available hardware HEVC encoder is
//     always picked. The pixel format is the HW-native one for the source
//     class: nv12 for 8-bit SDR, p010le for 10-bit / HDR — both avoid the
//     CPU format-conversion cost of yuv420p10le. libx265 (yuv420p10le) is the
//     fallback only when no HW encoder is available.
//
// profile (main for 8-bit, main10 for 10-bit), pixel format and level are
// applied uniformly by the caller.
//
// hwDecode is non-empty when the chosen encoder is VideoToolbox and the
// source is not alpha: the caller adds `-hwaccel videotoolbox` before the
// input so HEVC decode is offloaded too. Alpha sources use software decode
// (the bgra conversion needs software frames).
func pickEncoder(ctx context.Context, ffmpegPath string, needAlpha bool, src models.File) (encoder string, args []string, pixFmt string, profile string, hwDecode string, err error) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.pickEncoder")
	defer span.End()
	tenBit := src.VideoBitDepth >= 10 || isHDR(src)
	hw, hasHW := hwHevcEncoder(ctx, ffmpegPath, needAlpha)
	isVT := hasHW && hw.encoder == "hevc_videotoolbox"

	if needAlpha {
		// Alpha path: bgra. Prefer a HW encoder that ingests bgra; libx265
		// cannot encode HEVC alpha, so it is only a notional fallback.
		if hasHW {
			return hw.encoder, hw.args, "bgra", "main", "", nil
		}
		return "libx265", []string{"-preset", "slow", "-crf", "21"}, "yuva420p10le", "main10", "", nil
	}

	if hasHW {
		if isVT {
			// VideoToolbox: HW-native pixel formats + HW-accelerated decode.
			// nv12 for 8-bit SDR, p010le for 10-bit / HDR.
			if tenBit {
				return hw.encoder, hw.args, "p010le", "main10", "videotoolbox", nil
			}
			return hw.encoder, hw.args, "nv12", "main", "videotoolbox", nil
		}
		// Other HW encoders (NVENC/QSV/AMF/...): regular planar formats.
		if tenBit {
			return hw.encoder, hw.args, "yuv420p10le", "main10", "", nil
		}
		return hw.encoder, hw.args, "yuv420p", "main", "", nil
	}

	// Software fallback: libx265 with the generic planar format.
	if tenBit {
		return "libx265", []string{"-preset", "slow", "-crf", "21"}, "yuv420p10le", "main10", "", nil
	}
	return "libx265", []string{"-preset", "slow", "-crf", "21"}, "yuv420p", "main", "", nil
}

// isHDR reports whether the source carries an HDR transfer (PQ / HLG).
func isHDR(src models.File) bool {
	switch src.VideoColorTransfer {
	case "smpte2084", "arib-std-b67":
		return true
	}
	return false
}

type hwEncoder struct {
	encoder       string
	args          []string // encoder-specific quality options (no profile/pix_fmt/level — applied uniformly)
	supportsAlpha bool     // can encode yuva420p10le (HEVC with alpha plane)
}

// hwHevcEncoder returns the first available hardware HEVC encoder. When
// needAlpha is true it is restricted to encoders that support alpha; when
// false it returns the first available in preference order.
//
// Preference order: VideoToolbox (macOS), NVENC, QSV, AMF, VAAPI, Vulkan.
// No current mainstream HW HEVC encoder encodes the alpha plane, so every
// candidate has supportsAlpha=false; when alpha is required the caller falls
// back to libx265. Set supportsAlpha=true for an encoder once one is added.
func hwHevcEncoder(ctx context.Context, ffmpegPath string, needAlpha bool) (hwEncoder, bool) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.hwHevcEncoder")
	defer span.End()
	caps, err := detectFFmpegCapabilities(ctx, ffmpegPath)
	if err != nil {
		return hwEncoder{}, false
	}
	candidates := []hwEncoder{
		{encoder: "hevc_videotoolbox", args: []string{"-q:v", "65"}},
		{encoder: "hevc_nvenc", args: []string{"-rc", "vbr", "-cq", "21", "-preset", "p6", "-tune", "hq"}},
		{encoder: "hevc_qsv", args: []string{"-global_quality", "21", "-preset", "slow"}},
		{encoder: "hevc_amf", args: []string{"-quality", "balanced"}},
		{encoder: "hevc_vaapi", args: []string{}},
		{encoder: "hevc_vulkan", args: []string{}},
	}
	for _, c := range candidates {
		if needAlpha && !c.supportsAlpha {
			continue
		}
		if caps.hasEncoder(ctx, c.encoder) {
			return c, true
		}
	}
	return hwEncoder{}, false
}

// hevcLevelToDecimal returns the HEVC level for the plan's device as a decimal
// (5.1 / 5.2 / 6.1) — x265's level-idc parameter expects that form.
func hevcLevelToDecimal(plan models.TranscodePlan) float64 {
	switch plan.Device {
	case "metaquest2_medium":
		return 5.2
	case "metaquest2_low":
		return 5.1
	default: // quest2_high, quest3
		return 6.1
	}
}

// sourceAudioCodec ffprobes the source and returns the first audio stream's
// codec name ("" on any failure — the caller then transcodes to AAC).
func sourceAudioCodec(ctx context.Context, path string) string {
	ctx, span := XBVRTrace.Start(ctx, "tasks.sourceAudioCodec")
	defer span.End()
	probe, err := ffprobe.GetProbeData(ctx, path, 30*time.Second)
	if err != nil || probe == nil {
		return ""
	}
	for _, s := range probe.Streams {
		if s.CodecType == "audio" {
			return s.CodecName
		}
	}
	return ""
}

// runTranscodeFFmpeg runs ffmpeg at lowered priority with a generous timeout
// and a stop-request watcher. It feeds ffmpeg `-nostats -progress pipe:2` and
// scans stderr for out_time/speed key=value lines, updating the in-memory
// per-variant progress (converted runtime as a percentage of the source
// runtime, plus ffmpeg's speed report). Mirrors runFFmpeg from
// preview_transcode.go but with transcodeTimeout and the transcode stop flag.
func runTranscodeFFmpeg(ctx context.Context, key string, durationSeconds float64, path string, args ...string) (retErr error) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.runTranscodeFFmpeg")
	defer span.End()
	defer func() {
		if retErr != nil {
			span.RecordError(retErr)
			span.SetStatus(codes.Error, "error")
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, transcodeTimeout)
	defer cancel()

	stopWatch := make(chan struct{})
	defer close(stopWatch)
	go func() {
		ticker := time.NewTicker(500 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stopWatch:
				return
			case <-ctx.Done():
				return
			case <-ticker.C:
				if transcodeStopRequested() {
					cancel()
					return
				}
			}
		}
	}()

	cmd := buildCmdContext(ctx, path, args...)
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		return fmt.Errorf("ffmpeg stderr pipe: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("ffmpeg failed to start: %w", err)
	}
	lowerProcessPriority(ctx, cmd)

	// Scan stderr: -nostats keeps the frame-line chatter out, so what's left
	// are -progress key=value lines and real diagnostics. out_time keys come
	// in three forms: out_time_us (µs), out_time_ms (also µs), and
	// out_time (HH:MM:SS.ffffff). Non-progress lines are kept as a bounded
	// error tail.
	scanDone := make(chan struct{})
	var errLines []string
	go func() {
		defer close(scanDone)
		scanner := bufio.NewScanner(stderrPipe)
		for scanner.Scan() {
			l := strings.TrimSpace(scanner.Text())
			switch {
			case strings.HasPrefix(l, "out_time_us=") || strings.HasPrefix(l, "out_time_ms="):
				v := l[strings.Index(l, "=")+1:]
				if us, err := strconv.ParseFloat(v, 64); err == nil {
					setTranscodeProgress(key, durationSeconds, us/1e6, "")
				}
			case strings.HasPrefix(l, "out_time="):
				if secs, err := parseProgressTime(l[strings.Index(l, "=")+1:]); err == nil {
					setTranscodeProgress(key, durationSeconds, secs, "")
				}
			case strings.HasPrefix(l, "speed="):
				speed := strings.TrimSpace(strings.TrimSuffix(l[strings.Index(l, "=")+1:], "x"))
				if speed != "" {
					setTranscodeProgress(key, durationSeconds, -1, speed+"x")
				}
			case l != "" && !strings.Contains(l, "="):
				errLines = append(errLines, l)
				if len(errLines) > 20 {
					errLines = errLines[1:]
				}
			}
		}
	}()

	if err := cmd.Wait(); err != nil {
		<-scanDone
		tail := strings.Join(errLines, "\n")
		if len(tail) > 500 {
			tail = "..." + tail[len(tail)-500:]
		}
		if ctx.Err() == context.DeadlineExceeded {
			return fmt.Errorf("ffmpeg timed out after %v: %s", transcodeTimeout, tail)
		}
		if ctx.Err() == context.Canceled {
			return fmt.Errorf("ffmpeg stopped by user request")
		}
		return fmt.Errorf("ffmpeg failed: %w: %s", err, tail)
	}
	<-scanDone
	return nil
}

// parseProgressTime parses ffmpeg's out_time value ("HH:MM:SS.ffffff") into
// seconds.
func parseProgressTime(s string) (float64, error) {
	parts := strings.SplitN(strings.TrimSpace(s), ":", 3)
	if len(parts) != 3 {
		return 0, fmt.Errorf("bad out_time %q", s)
	}
	h, err1 := strconv.Atoi(parts[0])
	m, err2 := strconv.Atoi(parts[1])
	sec, err3 := strconv.ParseFloat(parts[2], 64)
	if err1 != nil || err2 != nil || err3 != nil {
		return 0, fmt.Errorf("bad out_time %q", s)
	}
	return float64(h*3600+m*60) + sec, nil
}

// FFmpegInfo describes the ffmpeg binary used for transcoding, returned by
// GET /api/options/transcoding/ffmpeg-info for the settings UI.
// FFmpegInfo describes the ffmpeg binary used for transcoding, returned by
// GET /api/options/transcoding/ffmpeg-info for the settings UI.
type FFmpegInfo struct {
	Path      string   `json:"path"`
	Version   string   `json:"version"`
	Encoders  []string `json:"encoders"`
	HwOffload string   `json:"hwOffload"`
	// HwDecode is the `-hwaccel` value used to offload HEVC decoding (e.g.
	// "videotoolbox" on macOS), empty when decode stays on the CPU.
	HwDecode  string `json:"hwDecode"`
	Available bool   `json:"available"`
	// PixelFormats reports the pixel format chosen per source class. On
	// VideoToolbox (macOS) these are the HW-native formats (nv12 / p010le /
	// bgra) that keep the filter graph off the CPU conversion path; elsewhere
	// (and for the software fallback) they are the regular planar formats.
	PixelFormats map[string]string `json:"pixelFormats"`
}

// GetFFmpegInfo resolves and probes the ffmpeg binary once, returning the
// path, version banner, available HEVC encoders, and the chosen hardware
// offload (if any).
func GetFFmpegInfo(ctx context.Context) FFmpegInfo {
	ctx, span := XBVRTrace.Start(ctx, "tasks.GetFFmpegInfo")
	defer span.End()
	info := FFmpegInfo{}
	path, err := resolveBinary(ctx, "ffmpeg")
	if err != nil {
		info.Available = false
		return info
	}
	info.Path = path
	info.Available = true

	if out, err := queryFFmpeg(ctx, path, "-hide_banner", "-version"); err == nil {
		// First line: "ffmpeg version 6.0 ...".
		if line := strings.SplitN(out, "\n", 2)[0]; line != "" {
			fields := strings.Fields(line)
			if len(fields) >= 3 && fields[0] == "ffmpeg" && fields[1] == "version" {
				info.Version = fields[2]
			} else {
				info.Version = strings.TrimSpace(line)
			}
		}
	}

	caps, err := detectFFmpegCapabilities(ctx, path)
	if err == nil && caps != nil {
		all := []string{"libx265", "hevc_videotoolbox", "hevc_nvenc", "hevc_qsv", "hevc_amf", "hevc_vaapi", "hevc_vulkan"}
		for _, enc := range all {
			if caps.hasEncoder(ctx, enc) {
				info.Encoders = append(info.Encoders, enc)
			}
		}
		if hw, ok := hwHevcEncoder(ctx, path, false); ok {
			info.HwOffload = hw.encoder
			if hw.encoder == "hevc_videotoolbox" {
				info.HwDecode = "videotoolbox"
				// VideoToolbox-native formats (no CPU format-conversion
				// cost): nv12 for SDR 8-bit, p010le for 10-bit / HDR, bgra
				// for alpha sources (best-effort).
				info.PixelFormats = map[string]string{
					"sdr":   "nv12",
					"hdr":   "p010le",
					"alpha": "bgra",
				}
			} else {
				info.PixelFormats = map[string]string{
					"sdr":   "yuv420p",
					"hdr":   "yuv420p10le",
					"alpha": "yuva420p10le",
				}
			}
		}
	}
	if info.HwOffload == "" {
		info.HwOffload = "none (software libx265)"
	}
	if info.PixelFormats == nil {
		// Software fallback uses the generic planar formats.
		info.PixelFormats = map[string]string{
			"sdr":   "yuv420p",
			"hdr":   "yuv420p10le",
			"alpha": "yuva420p10le",
		}
	}
	return info
}

// ReclassifyTranscodeStatuses recomputes the stored candidate status of every
// video file against the currently configured target device. Called
// (detached) when the target device setting changes.
func ReclassifyTranscodeStatuses(ctx context.Context) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.ReclassifyTranscodeStatuses")
	defer span.End()
	target, _ := models.TranscodeTargetForDevice(config.Config.Library.Transcoding.TargetDevice)
	db, _ := models.GetDB(ctx)

	files, err := gorm.G[models.File](db).Where("type = ?", "video").Find(ctx)
	if err != nil {
		slog.ErrorContext(ctx, "Failed to load files for reclassification", "error", err)
		return
	}
	changed := 0
	for _, f := range files {
		s := int(models.ClassifyFile(f, target))
		if s != f.TranscodeStatus {
			if _, err := gorm.G[models.File](db).Where("id = ?", f.ID).Update(ctx, "transcode_status", s); err != nil {
				slog.ErrorContext(ctx, "Failed to update transcode status", "file", f.Filename, "error", err)
				continue
			}
			changed++
		}
	}
	slog.InfoContext(ctx, "Reclassified transcode statuses", "device", target.Device, "files", len(files), "changed", changed)
}

// IsTranscodeOutput reports whether a filename belongs to a transcoded
// variant (used to keep transcodes out of the candidate pool).
func IsTranscodeOutput(filename string) bool {
	return strings.HasPrefix(filename, TranscodeOutputPrefix)
}
