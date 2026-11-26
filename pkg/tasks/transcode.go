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

// transcodeFilterThreads returns the value for ffmpeg's -filter_threads option,
// which parallelizes the software scale filter across CPU cores. Measured on an
// Apple M4: 1→4 threads is a ~2.5x speedup on the downscale step, saturating at
// 4 for 8K→4K. It currently returns a fixed constant, but is intentionally a
// function so it can later become load-dependent. Do NOT inline or constant-fold
// this value into the arg assembly — the intent is that it may adapt to system
// load in the future.
func transcodeFilterThreads() int {
	return 4
}

// transcodeExtraHWFrames returns the value for ffmpeg's -extra_hw_frames option.
// Extra hardware frames let the decode→scale→encode conversion pipeline buffer
// without stalling on frame-buffer pressure when hardware frames are in play
// (VideoToolbox / Vulkan). Do NOT fold this in; it may be tuned per device.
func transcodeExtraHWFrames() int {
	return 4
}

// transcodeScaler describes one selectable software downscale filter. Value is
// the literal libswscale `flags=` name handed to ffmpeg; Display is the human
// text shown in the settings dropdown (name + brief trade-off).
type transcodeScaler struct {
	Value   string
	Display string
}

// transcodeScalers lists the selectable downscale filters in UI order. The
// value is what goes into `scale=W:H:flags=<value>`; the display text explains
// the speed/quality trade-off so the user can choose knowingly.
func transcodeScalers() []transcodeScaler {
	return []transcodeScaler{
		{Value: "bilinear", Display: "Bilinear — fastest, softest edges"},
		{Value: "bicubic", Display: "Bicubic — sharp, balanced speed/quality"},
		{Value: "lanczos", Display: "Lanczos — sharpest, slowest (default)"},
	}
}

// IsValidTranscodeScaler reports whether a scaler value is one the transcoder
// knows how to emit. Used by the API to reject an unknown setting.
func IsValidTranscodeScaler(value string) bool {
	for _, s := range transcodeScalers() {
		if s.Value == value {
			return true
		}
	}
	return false
}

// GetTranscodeScalers returns the selectable scalers (value for the dropdown,
// display text). Exposed to the settings UI. The active choice lives in
// config.Config.Library.Transcoding.Scaler (default "lanczos").
func GetTranscodeScalers() []transcodeScaler {
	return transcodeScalers()
}

// effectiveTranscodeScaler returns the configured scaler value, falling back to
// "lanczos" when unset or unknown.
func effectiveTranscodeScaler() string {
	v := config.Config.Library.Transcoding.Scaler
	if v == "" || !IsValidTranscodeScaler(v) {
		return "lanczos"
	}
	return v
}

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
	scene           models.Scene
	file            models.File
	plan            models.TranscodePlan
	manual          bool // manually queued (front of queue) vs cron/auto
	endTime         *time.Time
	expectedBitrate int // predicted output bitrate (bps); used to order the queue (lower first)
}

// itemTargetBitrate predicts the output bitrate for an item, mirroring the
// `target` math in hevcRateControlArgs: the source bitrate scaled by the
// pixel·fps factor between the output and the source. It is a pure
// approximation (no disk/ffprobe) so the queue can be sorted by the quality
// the encoder will actually produce; 0 is returned when the source bitrate,
// resolution or frame rate is unknown (such items sort first).
// rateControl holds the unified encode bitrates in bps for an output plan.
type rateControl struct {
	target  float64 // scaled source bitrate
	ceiling float64 // never exceed the source
	bufsize float64 // ceiling * 1.5, so rate control can breathe
}

// computeRateControl derives target/ceiling/bufsize for a transcode plan from
// the source, following the unified math shared by both encoders.
// ok is false when the source bitrate,
// resolution or frame rate is unknown (so the encoder gets no rate-control
// flags). Adjust the levers here to tune encode size globally.
func computeRateControl(srcBps int, srcW, srcH int, srcFPS float64, plan models.TranscodePlan) (rc rateControl, ok bool) {
	if srcBps <= 0 || srcW <= 0 || srcH <= 0 || srcFPS <= 0 {
		return rateControl{}, false
	}
	outFPS := plan.FPS
	if outFPS <= 0 {
		outFPS = srcFPS
	}
	if plan.Width <= 0 || plan.Height <= 0 || outFPS <= 0 {
		return rateControl{}, false
	}
	factor := (float64(plan.Width) * float64(plan.Height) * outFPS) /
		(float64(srcW) * float64(srcH) * srcFPS)
	target := min(float64(srcBps)*factor*2, float64(srcBps))
	ceiling := min(target*2, float64(srcBps))
	return rateControl{target: target, ceiling: ceiling, bufsize: ceiling * 1.5}, true
}

func itemTargetBitrate(it transcodeItem) int {
	rc, ok := computeRateControl(it.file.VideoBitRate, it.file.VideoWidth, it.file.VideoHeight, it.file.VideoAvgFrameRateVal, it.plan)
	if !ok {
		return 0
	}
	return int(rc.target)
}

// sortTranscodeItems orders queued items: manual items always first, then by
// predicted bitrate ascending within each manual/auto group (lower-quality
// encodes run first).
func sortTranscodeItems(items []transcodeItem) {
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].manual != items[j].manual {
			return items[i].manual
		}
		return items[i].expectedBitrate < items[j].expectedBitrate
	})
}

var transcodeQueue = struct {
	sync.Mutex
	items []transcodeItem // index 0 = front; manual items inserted here
	stop  bool
	// processAll: when true (an auto/cron batch is enqueued), the dispatcher
	// processes every queued item. When false (run started by a manual
	// trigger), only manual items are processed; non-manual batch items stay
	// queued untouched for the next auto run.
	processAll        bool
	queued            map[string]bool              // variant (fileID:device) queued or in flight (dedup)
	inFlightItems     map[string]transcodeItem     // variants currently being processed
	progressByVariant map[string]transcodeProgress // per-variant live progress (in-memory only)
	status            TranscodeQueueStatus
	// noDispatch is a test-only switch: when set, dispatchTranscodes never
	// spawns a worker, so tests can exercise queue bookkeeping/ordering
	// without touching the DB or ffmpeg.
	noDispatch bool
}{
	queued:            make(map[string]bool),
	inFlightItems:     make(map[string]transcodeItem),
	progressByVariant: make(map[string]transcodeProgress),
}

// activeTranscodes is the concurrency gate: the number of transcode goroutines
// currently running. guarded by transcodeActiveMu — RLock to read, Lock to
// mutate (compare-and-increment is done atomically under the write lock).
var (
	transcodeActiveMu sync.RWMutex
	activeTranscodes  int
)

// transcodeProgress is the live progress of one in-flight transcode, parsed
// from ffmpeg's `-progress pipe:2` output. In-memory only — never persisted.
type transcodeProgress struct {
	OutSeconds float64 // output runtime written so far
	Duration   float64 // source runtime
	Percent    float64 // OutSeconds/Duration*100 (capped at 100)
	Speed      string  // ffmpeg's speed report, e.g. "1.3x"
	SpeedX     float64 // parsed speed multiplier (0 when unknown, e.g. "N/A")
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
		// Keep the numeric multiplier alongside the display string so the
		// ETA can be derived without re-parsing (0 when unparseable, e.g.
		// ffmpeg's initial "N/A").
		if v, perr := strconv.ParseFloat(strings.TrimSuffix(speed, "x"), 64); perr == nil && v > 0 {
			p.SpeedX = v
		}
	}
	transcodeQueue.progressByVariant[key] = p
}

// transcodeEta projects the remaining wall time of an in-flight transcode
// from ffmpeg's speed report (cumulative output-time / wall-time since the
// encode started): remaining-source-seconds / multiplier. 0 means unknown
// (speed not reported yet, or duration unknown).
func transcodeEta(p transcodeProgress) float64 {
	if p.SpeedX <= 0 || p.Duration <= 0 {
		return 0
	}
	eta := (p.Duration - p.OutSeconds) / p.SpeedX
	if eta < 0 {
		return 0
	}
	return eta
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
	// Projected wall-time seconds until this variant finishes (0 = unknown;
	// derived from ffmpeg's speed report).
	EtaSeconds float64 `json:"etaSeconds"`
}

// GetTranscodeQueueItems returns a snapshot of the queued and in-flight
// transcode variants.
func GetTranscodeQueueItems(ctx context.Context) []TranscodeQueueItem {
	ctx, span := XBVRTrace.Start(ctx, "tasks.GetTranscodeQueueItems")
	defer span.End()
	transcodeQueue.Lock()
	defer transcodeQueue.Unlock()
	out := make([]TranscodeQueueItem, 0, len(transcodeQueue.items)+len(transcodeQueue.inFlightItems))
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
				qi.EtaSeconds = transcodeEta(p)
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
// Non-manual (auto/cron batch) queued items are dropped; manual items remain
// queued so they run on the next transcode run. The in-flight item aborted by
// the stop is requeued in transcodeOne if it was manual. Once the run goes
// idle, finishTranscodeRunIfIdle releases the stop latch so the next enqueue
// (cron batch, Transcode on Match, or a manual trigger) starts a fresh run
// that picks the retained items up.
func StopTranscodeGeneration(ctx context.Context) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.StopTranscodeGeneration")
	defer span.End()
	transcodeQueue.Lock()
	transcodeQueue.stop = true
	transcodeQueue.status.Stopping = true
	// Drop every non-manual queued item; manual ones stay for the next run.
	kept := transcodeQueue.items[:0]
	for _, it := range transcodeQueue.items {
		if it.manual {
			kept = append(kept, it)
			continue
		}
		delete(transcodeQueue.queued, variantKey(it))
		transcodeQueue.status.Total--
		transcodeQueue.status.Remaining--
		if transcodeQueue.status.Remaining < 0 {
			transcodeQueue.status.Remaining = 0
		}
	}
	transcodeQueue.items = kept
	transcodeQueue.Unlock()
}

func transcodeStopRequested() bool {
	transcodeQueue.Lock()
	defer transcodeQueue.Unlock()
	return transcodeQueue.stop
}

// enqueueTranscodes appends items to the queue (front=true inserts at the
// head so manually-triggered transcodes jump ahead of an in-flight cron
// batch) and starts dispatching if slots are free. front=true items are
// manual; front=false is the auto/cron batch. It is safe to call from many
// goroutines. Duplicates (the same variant = file × device already queued or
// in flight) are skipped; the same source file may hold one item per quality
// level. Returns the number of items actually queued.
func enqueueTranscodes(ctx context.Context, items []transcodeItem, front bool) int {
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
			it.expectedBitrate = itemTargetBitrate(it)
			transcodeQueue.queued[variantKey(it)] = true
			add = append(add, it)
		}
	}
	if len(add) == 0 {
		transcodeQueue.Unlock()
		return 0
	}
	transcodeQueue.items = append(transcodeQueue.items, add...)
	if !front {
		transcodeQueue.processAll = true // an auto batch upgrades any active run
	}
	// Keep the queue sorted: manual items first, then by predicted bitrate
	// ascending within each group (lower-quality encodes run first).
	sortTranscodeItems(transcodeQueue.items)

	// A run is in progress exactly when something is in flight — the async
	// successor of the single-worker design's `!worker` check (c122b98):
	// items are registered in inFlightItems under the queue lock before
	// their goroutine starts and removed only at completion, so an enqueue
	// onto an idle queue starts a fresh run even when items survived a user
	// stop / batch deadline (they are counted and run by this new run).
	fresh := len(transcodeQueue.inFlightItems) == 0
	if fresh {
		// Starting a fresh run: a manual run processes only manual items; an
		// auto run processes everything. Counters reflect the queue contents.
		transcodeQueue.processAll = !front
		transcodeQueue.status.Total = len(transcodeQueue.items)
		transcodeQueue.status.Completed = 0
		transcodeQueue.status.Remaining = len(transcodeQueue.items)
		transcodeQueue.status.CurrentScene = ""
		transcodeQueue.status.Running = true
		transcodeQueue.status.Stopping = false
		transcodeQueue.stop = false
	} else {
		transcodeQueue.status.Total += len(add)
		transcodeQueue.status.Remaining += len(add)
		transcodeQueue.status.Running = true
	}
	transcodeQueue.Unlock()

	// Try to start work immediately; in-flight completions also re-dispatch.
	dispatchTranscodes(ctx)
	return len(add)
}

// dispatchTranscodes starts transcode goroutines to fill free concurrency
// slots, in parallel up to config.Config.Library.Transcoding.Concurrency. It
// peeks the queue front-first; manual items always run, and in a manual-only
// run (processAll=false) non-manual batch items are left queued untouched for
// the next auto run. It is called on every enqueue and again whenever a
// transcode goroutine finishes (to refill the freed slot). It holds the write
// lock for the active>=concurrency comparison AND the increment so the slot
// reservation is atomic, and never holds the queue lock alongside the counter
// lock in inverted order.
func dispatchTranscodes(ctx context.Context) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.dispatchTranscodes")
	defer span.End()

	// Test hook: never spawn a real worker (see transcodeQueue.noDispatch).
	transcodeQueue.Lock()
	noDispatch := transcodeQueue.noDispatch
	transcodeQueue.Unlock()
	if noDispatch {
		return
	}

	concurrency := config.Config.Library.Transcoding.Concurrency
	if concurrency < 1 {
		concurrency = 1
	}

	for {
		transcodeActiveMu.Lock()
		if activeTranscodes >= concurrency {
			// All slots full; a completing goroutine will re-dispatch.
			transcodeActiveMu.Unlock()
			return
		}

		transcodeQueue.Lock()
		if transcodeQueue.stop || len(transcodeQueue.items) == 0 {
			transcodeQueue.Unlock()
			transcodeActiveMu.Unlock()
			return
		}
		item := transcodeQueue.items[0]
		if !item.manual && !transcodeQueue.processAll {
			// Manual-only run: leave batch items queued, untouched.
			transcodeQueue.Unlock()
			transcodeActiveMu.Unlock()
			return
		}
		transcodeQueue.items = transcodeQueue.items[1:]
		transcodeQueue.inFlightItems[variantKey(item)] = item
		transcodeQueue.status.CurrentScene = item.scene.SceneID
		// A worker exists again — undo a run-end finalization that raced with
		// this take (finishTranscodeRunIfIdle runs outside the counter lock).
		transcodeQueue.status.Running = true
		transcodeQueue.Unlock()

		activeTranscodes++
		transcodeActiveMu.Unlock()

		go transcodeOne(ctx, item)
	}
}

// transcodePlanExec runs the actual ffmpeg conversion for a queued item. It is
// a package var so tests can override it to avoid touching the DB/ffmpeg.
var transcodePlanExec = executeTranscodePlan

// transcodeOne runs one queued transcode and, on completion, releases its
// concurrency slot and re-dispatches so the next item can start immediately.
func transcodeOne(ctx context.Context, it transcodeItem) {
	defer func() {
		// Bookkeeping under the queue lock (released before touching the
		// counter lock, keeping lock ordering consistent).
		transcodeQueue.Lock()
		delete(transcodeQueue.queued, variantKey(it))
		delete(transcodeQueue.inFlightItems, variantKey(it))
		delete(transcodeQueue.progressByVariant, variantKey(it))
		switch {
		case transcodeQueue.status.Stopping && it.manual:
			// A user stop aborted this manual item mid-flight: requeue it so
			// it isn't lost — it runs on the next transcode run. Counters are
			// untouched (the item is still pending work).
			it.expectedBitrate = itemTargetBitrate(it)
			transcodeQueue.queued[variantKey(it)] = true
			transcodeQueue.items = append(transcodeQueue.items, it)
			sortTranscodeItems(transcodeQueue.items)
		case transcodeQueue.status.Stopping && !it.manual:
			// A user stop aborted this non-manual item: drop it from the run.
			transcodeQueue.status.Total--
			transcodeQueue.status.Remaining--
			if transcodeQueue.status.Remaining < 0 {
				transcodeQueue.status.Remaining = 0
			}
		default:
			// Normal completion (or skipped / batch deadline): count as done.
			transcodeQueue.status.Completed++
			transcodeQueue.status.Remaining--
			if transcodeQueue.status.Remaining < 0 {
				transcodeQueue.status.Remaining = 0
			}
		}
		transcodeQueue.Unlock()

		// Free the concurrency slot…
		transcodeActiveMu.Lock()
		activeTranscodes--
		transcodeActiveMu.Unlock()

		// …and kick off the next transcode (refills the freed slot)…
		dispatchTranscodes(ctx)

		// …then close out the run if this was the last worker of it.
		finishTranscodeRunIfIdle(ctx)
	}()

	cctx, cspan := XBVRTrace.Start(ctx, "tasks.transcodeFile")
	defer cspan.End()
	if transcodeStopRequested() || (it.endTime != nil && time.Now().After(*it.endTime)) {
		transcodeQueue.Lock()
		transcodeQueue.stop = true
		transcodeQueue.Unlock()
		return
	}
	if err := transcodePlanExec(cctx, it); err != nil {
		if errors.Is(err, errTranscodeSkipped) {
			slog.InfoContext(cctx, "Transcode skipped", "file", it.file.Filename, "reason", err)
		} else {
			transcodeFailedCounter.Add(cctx, 1)
			slog.ErrorContext(cctx, "Transcode failed", "file", it.file.Filename, "error", err)
		}
	}
}

// finishTranscodeRunIfIdle closes out a transcode run once nothing is in
// flight anymore: it releases the stop latch (set by StopTranscodeGeneration
// and by the cron batch deadline) and resets the run status, so the next
// enqueue starts a fresh run instead of piling onto a queue no dispatcher
// will ever drain again. This is the end-of-run defer of the single-worker
// design (c122b98) ported to the per-item dispatch model — that refactor
// dropped it, leaving Running/Stopping/stop latched forever after a stop.
// Called from transcodeOne's defer after the slot release and re-dispatch;
// it must NOT touch transcodeActiveMu (lock ordering with
// dispatchTranscodes). inFlightItems is the safe idle test: workers are
// registered there under the queue lock before starting and removed from it
// as the first step of their own completion, and any concurrent take sets
// Running back to true (see dispatchTranscodes).
func finishTranscodeRunIfIdle(ctx context.Context) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.finishTranscodeRunIfIdle")
	defer span.End()
	transcodeQueue.Lock()
	defer transcodeQueue.Unlock()
	if len(transcodeQueue.inFlightItems) > 0 {
		return // other workers still running; the run continues
	}
	transcodeQueue.stop = false
	transcodeQueue.processAll = false
	transcodeQueue.status.Running = false
	transcodeQueue.status.Stopping = false
	transcodeQueue.status.CurrentScene = ""
	// Counters reflect what stays queued for the next run (retained manual
	// items after a stop, or batch items left by a manual-only run); when the
	// queue drained fully the UI shows a clean "Not running" state.
	transcodeQueue.status.Total = len(transcodeQueue.items)
	transcodeQueue.status.Completed = 0
	transcodeQueue.status.Remaining = len(transcodeQueue.items)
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
		applyIgnoreAlpha(&plan, c.file)
		items = append(items, transcodeItem{scene: c.scene, file: c.file, plan: plan, endTime: endTime})
	}
	added := enqueueTranscodes(ctx, items, false)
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
	applyIgnoreAlpha(&plan, f)
	added := enqueueTranscodes(ctx, []transcodeItem{{scene: scene, file: f, plan: plan, manual: true}}, true)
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
	applyIgnoreAlpha(&plan, file)
	enqueueTranscodes(ctx, []transcodeItem{{scene: scene, file: file, plan: plan, manual: true}}, true)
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
		w, h     int
		codec    string
		prof     string
		level    int
		depth    int
		pixFmt   string
		colorTrx string
		bitrate int
		dur     float64
		fpsStr  string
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
		VolumeID:           src.VolumeID,
		Path:               plan.OutDir,
		Filename:           plan.OutFilename,
		Size:               fileSize(outPath),
		Type:               "video",
		SceneID:            item.scene.ID,
		VideoWidth:         w,
		VideoHeight:        h,
		VideoBitRate:       bitrate,
		VideoAvgFrameRate:  fpsStr,
		VideoCodecName:     codec,
		VideoProfile:       prof,
		VideoLevel:         level,
		VideoBitDepth:      depth,
		VideoPixFmt:        pixFmt,
		VideoColorTransfer: colorTrx,
		VideoDuration:      dur,
		VideoProjection:    src.VideoProjection,
		HasAlpha:           plan.PreserveAlpha && src.HasAlpha,
		DisplayName:        plan.Label,
		CreatedTime:        time.Now(),
		UpdatedTime:        time.Now(),
	}
	// Parse the fps value like CalculateFramerate does (ceil(num/den));
	// ffprobe always reports "num/den".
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
	// Classify the freshly probed output against the configured family (not
	// hardcoded green — a very-high 8192-wide output is legitimately red on a
	// Quest 2).
	fam := models.TranscodeFamilyForDevice(config.Config.Library.Transcoding.TargetDevice)
	out.TranscodeStatus = int(models.ClassifyFile(out, fam))
	// Insert via the generics API rather than File.Save: Save FatalExits on
	// failure, and a background transcode worker must not kill the process
	// over one failed variant registration (the caller logs and moves on).
	db, _ := models.GetDB(ctx)
	if err := gorm.G[models.File](db).Create(ctx, &out); err != nil {
		return fmt.Errorf("insert transcode output row: %w", err)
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

// applyIgnoreAlpha clears plan.PreserveAlpha (and the _alpha filename token)
// when the user opted to drop alpha PLANES (IgnoreAlpha) on a yuva* source.
// Packed-alpha sources (SLR passthrough/mkx — alpha inside the frame of an
// ordinary yuv420p stream) are unaffected: their alpha is part of the pixels
// and always survives the scaler.
func applyIgnoreAlpha(plan *models.TranscodePlan, src models.File) {
	if !config.Config.Library.Transcoding.IgnoreAlpha || !streamHasAlphaPlane(src) || !plan.PreserveAlpha {
		return
	}
	plan.PreserveAlpha = false
	if strings.HasSuffix(plan.OutFilename, "_alpha.mp4") {
		plan.OutFilename = strings.TrimSuffix(plan.OutFilename, "_alpha.mp4") + ".mp4"
	}
}

// streamHasAlphaPlane reports whether the source stream itself carries an
// alpha PLANE (ffprobe pix_fmt yuva*). SLR "passthrough"/mkx ALPHA sources
// are flagged HasAlpha from the filename but store the alpha PACKED INSIDE
// the frame pixels of a plain yuv420p stream; a uniform scale keeps color
// and packed alpha together, so those encode on the normal path. Only a
// genuine yuva stream needs the (currently encoder-unsupported) alpha path.
func streamHasAlphaPlane(src models.File) bool {
	return strings.Contains(src.VideoPixFmt, "yuva")
}

// runTranscode executes one conversion with ffmpeg.
//
// Pipeline selection (verified against ffmpeg 9.0.2 on macOS):
//   - When a VideoToolbox HEVC encoder is available (macOS), decode is also
//     offloaded (-hwaccel videotoolbox) and the pixel format is the
//     HW-native one (nv12 / p010le). HW-accelled HEVC decode is the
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

	needAlpha := streamHasAlphaPlane(src) && !config.Config.Library.Transcoding.IgnoreAlpha
	enc, err := selectEncoder(ctx, ffmpegPath, needAlpha, src, plan)
	if err != nil {
		return err
	}

	// -nostats silences the \r frame chatter; -progress pipe:2 emits machine
	// progress lines we parse for per-variant percent + speed.
	args := []string{"-y", "-nostats", "-progress", "pipe:2"}
	args = append(args, "-filter_threads", strconv.Itoa(transcodeFilterThreads()))
	if enc.hwDecode != "" {
		args = append(args, "-hwaccel", enc.hwDecode)
		// Extra HW frames keep the decode→scale→encode pipe from stalling on
		// hardware-frame-buffer pressure. Only relevant when we HW-decode.
		args = append(args, "-extra_hw_frames", strconv.Itoa(transcodeExtraHWFrames()))
	}
	args = append(args, "-i", src.GetPath(ctx))

	// Video filter chain (software scaler) + the encoder's target pixel format.
	args = append(args, "-vf", scalerFilterArgs(plan, enc.pixFmt))

	// Encoder: codec, quality/rate args, profile, pixel format, level.
	args = append(args, "-c:v", enc.codec)
	args = append(args, enc.args...)
	args = append(args, "-profile:v", enc.profile, "-pix_fmt", enc.pixFmt)
	level := float64(plan.LevelIDC) / 30.0
	args = append(args, enc.levelArgs(level)...)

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
		"encoder", enc.codec, "hwDecode", enc.hwDecode, "pix_fmt", enc.pixFmt, "profile", enc.profile,
		"scaler", effectiveTranscodeScaler(),
		"width", plan.Width, "height", plan.Height,
		"fps", plan.FPS, "device", plan.Device, "alpha", needAlpha)

	key := fmt.Sprintf("%d:%s", src.ID, plan.Device)
	return runTranscodeFFmpeg(ctx, key, src.VideoDuration, ffmpegPath, args...)
}

// encoderSel is the outcome of selectEncoder: everything the encoder contributes
// to the command line, grouped so the assembler needs no per-encoder branches.
type encoderSel struct {
	codec    string   // `-c:v` value
	args     []string // encoder quality/rate args (preset, -b:v/-maxrate/-bufsize, ...)
	profile  string   // HEVC profile tag (main / main10)
	pixFmt   string   // pixel format the encoder consumes AND the scaler must emit
	hwDecode string   // `-hwaccel` value (e.g. videotoolbox) or "" for software decode
	// levelArgs returns the level-control args for a given HEVC level idc
	// (x265 uses -x265-params; every other encoder uses -level).
	levelArgs func(level float64) []string
}

// scalerFilterArgs builds the `-vf` chain: an optional software downscale
// (using the configured scaler), the plan's fps adjustment, and finally the
// pixel format the encoder expects. It is shared by every encoder/decoder combo,
// since the target encoder always consumes software frames here.
func scalerFilterArgs(plan models.TranscodePlan, pixFmt string) string {
	var vf []string
	if plan.Downscale {
		vf = append(vf, fmt.Sprintf("scale=%d:%d:flags=%s", plan.Width, plan.Height, effectiveTranscodeScaler()))
	}
	if plan.FPSFilter != "" {
		vf = append(vf, plan.FPSFilter)
	}
	vf = append(vf, "format="+pixFmt)
	return strings.Join(vf, ",")
}

// selectEncoder determines the HEVC encoder plus its quality args, profile,
// pixel format, and whether HW decode is used (A: VideoToolbox primary; E:
// libx265 fallback). It is compartmentalized from the decoder/scaler so the
// caller just appends enc.args / enc.levelArgs() and never branches per encoder.
//
//   - When the SOURCE STREAM carries an alpha plane (pix_fmt yuva* — see
//     streamHasAlphaPlane) and IgnoreAlpha is false, an encoder that can
//     encode the alpha plane is required. No mainstream HEVC build does
//     (libx265 only with a non-default alpha build; VideoToolbox/NVENC/...
//     never), so the transcode is skipped with a clear reason instead of
//     running a guaranteed-failing encode. Sources with alpha PACKED INSIDE
//     the frame (SLR passthrough/mkx filenames over plain yuv420p streams)
//     are NOT alpha here — they take the normal path and the packed alpha
//     scales along with the picture.
//   - When no alpha plane is needed, the first available hardware HEVC
//     encoder is always picked. The pixel format is the HW-native one for
//     the source class: nv12 for 8-bit SDR, p010le for 10-bit / HDR — both
//     avoid the CPU format-conversion cost of yuv420p10le. libx265
//     (yuv420p10le) is the fallback only when no HW encoder is available.
//
// profile (main for 8-bit, main10 for 10-bit), pixel format and level are
// carried on the returned encoderSel. hwDecode is non-empty when the encoder is
// VideoToolbox and no alpha plane is carried (so HW decode is offloaded); a
// stream-alpha encode stays on software decode end to end.
//
// Both VideoToolbox and libx265 receive the shared ABR rate control (see
// hevcRateControlArgs): VideoToolbox has no CRF, and libx265 runs in ABR mode so
// the two encoders behave consistently.
func selectEncoder(ctx context.Context, ffmpegPath string, needAlpha bool, src models.File, plan models.TranscodePlan) (encoderSel, error) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.selectEncoder")
	defer span.End()
	tenBit := src.VideoBitDepth >= 10 || isHDR(src)
	hw, hasHW := hwHevcEncoder(ctx, ffmpegPath, needAlpha)
	isVT := hasHW && hw.encoder == "hevc_videotoolbox"
	codec := "libx265"
	if hasHW {
		codec = hw.encoder
	}
	hwDecode := ""
	if hasHW && isVT && !needAlpha {
		hwDecode = "videotoolbox"
	}
	rc := func(extra []string) encoderSel {
		// Both encoders share the unified ABR rate control; it is appended to
		// any encoder-specific quality args (libx265's preset).
		args := append(append([]string{}, extra...), hevcRateControlArgs(ctx, src, plan)...)
		return encoderSel{
			codec:    codec,
			args:     args,
			hwDecode: hwDecode,
			levelArgs: func(level float64) []string {
				if codec == "libx265" {
					return []string{"-x265-params", fmt.Sprintf("level-idc=%.1f", level)}
				}
				return []string{"-level", fmt.Sprintf("%.1f", level)}
			},
		}
	}

	if needAlpha {
		// Stream-alpha path: only an encoder explicitly declared
		// supportsAlpha may take it (hwHevcEncoder filters the rest). The
		// former libx265 yuva420p10le "notional fallback" is gone: standard
		// libx265 builds reject alpha at encoder open ("does not support
		// alpha layer encoding"), so the attempt only ever wasted queue
		// slots — skip with a clear reason instead.
		if hasHW {
			e := rc(hw.args)
			e.profile, e.pixFmt = "main10", "yuva420p10le"
			return e, nil
		}
		return encoderSel{}, fmt.Errorf("%w: no alpha-capable HEVC encoder for source pix_fmt %s (enable IgnoreAlpha to encode it opaque)", errTranscodeSkipped, src.VideoPixFmt)
	}

	if hasHW {
		e := rc(hw.args)
		if isVT {
			// VideoToolbox: HW-native pixel formats + HW-accelerated decode.
			// nv12 for 8-bit SDR, p010le for 10-bit / HDR.
			if tenBit {
				e.profile, e.pixFmt = "main10", "p010le"
			} else {
				e.profile, e.pixFmt = "main", "nv12"
			}
		} else {
			// Other HW encoders (NVENC/QSV/AMF/...): regular planar formats.
			if tenBit {
				e.profile, e.pixFmt = "main10", "yuv420p10le"
			} else {
				e.profile, e.pixFmt = "main", "yuv420p"
			}
		}
		return e, nil
	}

	// Software fallback: libx265 with the generic planar format.
	e := rc([]string{"-preset", "slow"})
	if tenBit {
		e.profile, e.pixFmt = "main10", "yuv420p10le"
	} else {
		e.profile, e.pixFmt = "main", "yuv420p"
	}
	return e, nil
}

// hevcRateControlArgs computes the -b:v / -maxrate / -bufsize flags for an HEVC
// transcode from the source's probed stream data and the transcode plan. It is
// shared by the VideoToolbox encoder (which has no CRF — rate control is its
// only size lever) and libx265 (which we run in ABR mode so both encoders are
// unified). It returns nil when the source bit rate is unknown, in which case
// the encoder runs with its default (no explicit rate control).
//
// Rationale: VideoToolbox has no CRF-like constant-quality mode — its only
// reliable size control is rate control. Rather than a fixed, coarse -q:v, we
// derive a target bit rate by scaling the source bit rate by the ratio of
// pixels-per-second between the output and the source. This keeps the effective
// per-pixel bit budget constant as resolution and/or frame rate change, which
// is the natural invariant for transcoding VR video for a headset. The scaled
// budget is then doubled: a strict per-pixel scale produced unsatisfactory
// blocking and artifacts on large downscales, so rescaled transcodes get up to
// twice the source's per-pixel rate (still capped at the source bitrate). The
// same values are fed to libx265 as ABR (rate-control) mode so the two
// encoders behave consistently:
//
//	factor  = (outW * outH * outFPS) / (srcW * srcH * srcFPS)
//	target  = min(srcBitrate * factor * 2, srcBitrate)  // scaled budget ×2, never above the source
//	ceiling = min(target * 2, srcBitrate)  // the cap; never exceed the source
//	bufsize = ceiling * 1.5              // 1.5-2x the ceiling for rate control to breathe
//
// Examples:
//
//	1024x512@120 at 60 Mbps -> 1024x512@60 : factor 0.5 → target 60M, ceiling 60M, bufsize 90M
//	8192x4096@60  at 83 Mbps -> 4096x2048@60: factor 0.25 → target ~41.5M, ceiling 83M, bufsize 124.5M
func hevcRateControlArgs(ctx context.Context, src models.File, plan models.TranscodePlan) []string {
	ctx, span := XBVRTrace.Start(ctx, "tasks.hevcRateControlArgs")
	defer span.End()

	rc, ok := computeRateControl(src.VideoBitRate, src.VideoWidth, src.VideoHeight, src.VideoAvgFrameRateVal, plan)
	if !ok {
		return nil
	}

	kbps := func(bps float64) string {
		return fmt.Sprintf("%dK", int(bps/1000+0.5))
	}

	args := []string{
		"-b:v", kbps(rc.target),
		"-maxrate", kbps(rc.ceiling),
		"-bufsize", kbps(rc.bufsize),
	}
	slog.InfoContext(ctx, "Computed rate control",
		"srcBitrate", src.VideoBitRate,
		"target", kbps(rc.target), "ceiling", kbps(rc.ceiling), "bufsize", kbps(rc.bufsize))
	return args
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
// candidate has supportsAlpha=false; a stream-alpha source then finds no
// encoder and selectEncoder skips it. Set supportsAlpha=true for an encoder
// once one is added.
func hwHevcEncoder(ctx context.Context, ffmpegPath string, needAlpha bool) (hwEncoder, bool) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.hwHevcEncoder")
	defer span.End()
	caps, err := detectFFmpegCapabilities(ctx, ffmpegPath)
	if err != nil {
		return hwEncoder{}, false
	}
	candidates := []hwEncoder{
		// VideoToolbox has no CRF: its size is controlled via rate control, so
		// it takes no fixed -q:v here — runTranscode supplies -b:v/-maxrate/
		// -bufsize computed from the source (see hevcRateControlArgs).
		{encoder: "hevc_videotoolbox", args: nil},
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
		// A scan error (e.g. one line over bufio's 64KB limit) stops progress
		// parsing for the rest of the run — surface it instead of silently
		// freezing the percent readout.
		if serr := scanner.Err(); serr != nil {
			slog.WarnContext(ctx, "ffmpeg progress scan stopped early", "key", key, "error", serr)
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
	// VideoToolbox (macOS) these are the HW-native formats (nv12 / p010le)
	// that keep the filter graph off the CPU conversion path; elsewhere (and
	// for the software fallback) they are the regular planar formats. Alpha
	// sources are packed in-frame: they encode with the SDR/HDR format and
	// the alpha travels inside the picture.
	PixelFormats map[string]string `json:"pixelFormats"`
	// Scalers lists the selectable downscale filters (value = libswscale
	// `flags=` name, Display = UI text) for the transcoding settings dropdown.
	Scalers []ScalerInfo `json:"scalers"`
	// Targets lists the selectable output profiles (tiers) with their
	// authoritative Y-axis height / target fps. Populated regardless of
	// ffmpeg availability (it is static config).
	Targets []TranscodeTargetInfo `json:"targets"`
}

// ScalerInfo describes one selectable downscale filter for the settings UI.
type ScalerInfo struct {
	Value   string `json:"value"`
	Display string `json:"display"`
}

// TranscodeTargetInfo describes one selectable output profile (tier) for the
// UI. MaxHeight is the Y-axis (height) pixel count — NOT width.
type TranscodeTargetInfo struct {
	Device    string `json:"device"`
	Family    string `json:"family"`
	Tier      string `json:"tier"`
	Label     string `json:"label"`
	Hint      string `json:"hint"`
	MaxHeight int    `json:"maxHeight"`
	TargetFps int    `json:"targetFps"`
	HevcLevel string `json:"hevcLevel"`
}

// transcodeTargetInfos builds the selectable output profiles from the
// authoritative models data (display name composed from derived height/fps).
func transcodeTargetInfos() []TranscodeTargetInfo {
	targets := models.TranscodeTargets()
	out := make([]TranscodeTargetInfo, 0, len(targets))
	for _, t := range targets {
		out = append(out, TranscodeTargetInfo{
			Device:    t.Device,
			Family:    t.FamilyLabel(),
			Tier:      t.TierLabel,
			Label:     t.DisplayName(),
			Hint:      t.Hint,
			MaxHeight: t.MaxHeight(),
			TargetFps: int(t.TargetFPS()),
			HevcLevel: t.HevcLevelLabel(),
		})
	}
	return out
}

// GetFFmpegInfo resolves and probes the ffmpeg binary once, returning the
// path, version banner, available HEVC encoders, and the chosen hardware
// offload (if any).
func GetFFmpegInfo(ctx context.Context) FFmpegInfo {
	ctx, span := XBVRTrace.Start(ctx, "tasks.GetFFmpegInfo")
	defer span.End()
	info := FFmpegInfo{}
	info.Targets = transcodeTargetInfos()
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
				// cost): nv12 for SDR 8-bit, p010le for 10-bit / HDR. Alpha
				// sources are packed in-frame (passthrough/mkx): they encode
				// with the SDR/HDR format and the alpha travels inside the
				// picture; a true yuva stream is skipped (no alpha-capable
				// HEVC encoder here).
				info.PixelFormats = map[string]string{
					"sdr":   "nv12",
					"hdr":   "p010le",
					"alpha": "packed in-frame (nv12/p010le)",
				}
			} else {
				info.PixelFormats = map[string]string{
					"sdr":   "yuv420p",
					"hdr":   "yuv420p10le",
					"alpha": "packed in-frame (yuv420p/yuv420p10le)",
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
			"alpha": "packed in-frame (yuv420p/yuv420p10le)",
		}
	}
	for _, s := range transcodeScalers() {
		info.Scalers = append(info.Scalers, ScalerInfo{Value: s.Value, Display: s.Display})
	}
	return info
}

// ReclassifyTranscodeStatuses recomputes the stored candidate status of every
// video file against the currently configured target device. Called
// (detached) when the target device setting changes.
func ReclassifyTranscodeStatuses(ctx context.Context) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.ReclassifyTranscodeStatuses")
	defer span.End()
	fam := models.TranscodeFamilyForDevice(config.Config.Library.Transcoding.TargetDevice)
	db, _ := models.GetDB(ctx)

	files, err := gorm.G[models.File](db).Where("type = ?", "video").Find(ctx)
	if err != nil {
		slog.ErrorContext(ctx, "Failed to load files for reclassification", "error", err)
		return
	}
	changed := 0
	for _, f := range files {
		s := int(models.ClassifyFile(f, fam))
		if s != f.TranscodeStatus {
			if _, err := gorm.G[models.File](db).Where("id = ?", f.ID).Update(ctx, "transcode_status", s); err != nil {
				slog.ErrorContext(ctx, "Failed to update transcode status", "file", f.Filename, "error", err)
				continue
			}
			changed++
		}
	}
	slog.InfoContext(ctx, "Reclassified transcode statuses", "device", fam.Device, "files", len(files), "changed", changed)
}

// IsTranscodeOutput reports whether a filename belongs to a transcoded
// variant (used to keep transcodes out of the candidate pool).
func IsTranscodeOutput(filename string) bool {
	return strings.HasPrefix(filename, TranscodeOutputPrefix)
}
