package tasks

import (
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
	"github.com/xbapps/xbvr/pkg/transcode"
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
const TranscodeOutputPrefix = transcode.OutputPrefix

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
	outputPath      string // absolute path XBVR expects the transcoder to produce
	manual          bool   // manually queued (front of queue) vs cron/auto
	endTime         *time.Time
	expectedBitrate int // predicted output bitrate (bps); used to order the queue (lower first)
	explicitFails   int // hard ffmpeg failures; parked at 3. Timeouts do not increment this.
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
	leases            map[string]*workLease        // job UUID → leased transcode
	parked            map[string]transcodeItem     // variant key → failed out after 3 hard errors
	status            TranscodeQueueStatus
	// persistRev is the monotonic snapshot revision used by the KV write
	// guard (see snapshotQueueLocked).
	persistRev uint64
	// noDispatch is a test-only switch: when set, dispatchTranscodes never
	// spawns a worker, so tests can exercise queue bookkeeping/ordering
	// without touching the DB or ffmpeg.
	noDispatch bool
	// noPersist is a test-only switch: when set, queue mutations do not write
	// the kvs blob. Existing queue tests run without a migrated database.
	noPersist bool
}{
	queued:            make(map[string]bool),
	inFlightItems:     make(map[string]transcodeItem),
	progressByVariant: make(map[string]transcodeProgress),
	leases:            make(map[string]*workLease),
	parked:            make(map[string]transcodeItem),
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
	Failed      bool   `json:"failed"`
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
	for _, it := range transcodeQueue.parked {
		item := toItem(it, false)
		item.Failed = true
		out = append(out, item)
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
	stopTranscodesLocked()
	snap := snapshotQueueLocked()
	transcodeQueue.Unlock()
	persistTranscodeQueue(ctx, snap)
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
		key := variantKey(it)
		if it.manual {
			delete(transcodeQueue.parked, key)
		} else if _, parked := transcodeQueue.parked[key]; parked {
			continue
		}
		if it.outputPath == "" && it.plan.OutDir != "" && it.plan.OutFilename != "" {
			it.outputPath = filepath.Join(it.plan.OutDir, it.plan.OutFilename)
		}
		if transcodeOutputReady(it) {
			continue
		}
		if !transcodeQueue.queued[key] {
			it.expectedBitrate = itemTargetBitrate(it)
			transcodeQueue.queued[key] = true
			add = append(add, it)
		}
	}
	if len(add) == 0 {
		snap := snapshotQueueLocked()
		transcodeQueue.Unlock()
		persistTranscodeQueue(ctx, snap)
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
	fresh := len(transcodeQueue.inFlightItems) == 0 && len(transcodeQueue.leases) == 0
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
	snap := snapshotQueueLocked()
	transcodeQueue.Unlock()
	persistTranscodeQueue(ctx, snap)

	// Try to start work immediately; in-flight completions also re-dispatch.
	dispatchTranscodes(ctx)
	return len(add)
}

// dispatchTranscodes is a no-op. Encoding runs in external transcoder
// processes, which pull jobs through ClaimWork. The queue, ordering, and
// stop rules stay here; nothing in this process starts ffmpeg.
func dispatchTranscodes(ctx context.Context) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.dispatchTranscodes")
	defer span.End()
}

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
		snap := snapshotQueueLocked()
		transcodeQueue.Unlock()
		persistTranscodeQueue(ctx, snap)

		// Free the concurrency slot…
		transcodeActiveMu.Lock()
		activeTranscodes--
		transcodeActiveMu.Unlock()

		// …and kick off the next transcode (refills the freed slot)…
		dispatchTranscodes(ctx)

		// …then close out the run if this was the last worker of it.
		finishTranscodeRunIfIdle(ctx)
	}()

	_, cspan := XBVRTrace.Start(ctx, "tasks.transcodeFile")
	defer cspan.End()
	if transcodeStopRequested() || (it.endTime != nil && time.Now().After(*it.endTime)) {
		transcodeQueue.Lock()
		transcodeQueue.stop = true
		transcodeQueue.Unlock()
		return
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
	finishTranscodeRunIfIdleLocked()
}

// finishTranscodeRunIfIdleLocked is finishTranscodeRunIfIdle without the lock.
func finishTranscodeRunIfIdleLocked() {
	if len(transcodeQueue.inFlightItems) > 0 || len(transcodeQueue.leases) > 0 {
		return
	}
	// A live run with claimable items stays open so the next transcoder
	// claim can take them. Stop and a drained queue close the run.
	if transcodeQueue.status.Running && !transcodeQueue.stop {
		for _, it := range transcodeQueue.items {
			if it.manual || transcodeQueue.processAll {
				return
			}
		}
	}
	transcodeQueue.stop = false
	transcodeQueue.processAll = false
	transcodeQueue.status.Running = false
	transcodeQueue.status.Stopping = false
	transcodeQueue.status.CurrentScene = ""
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

	clearTranscodeParks(ctx)
	cands := transcodeCandidates(ctx, nil)
	items := make([]transcodeItem, 0, len(cands))
	for _, c := range cands {
		plan := models.PlanTranscode(target, c.file, c.scene.SceneID)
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
	plan := models.PlanTranscode(target, f, scene.SceneID)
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
	plan := models.PlanTranscode(target, file, scene.SceneID)
	applyIgnoreAlpha(&plan, file)
	enqueueTranscodes(ctx, []transcodeItem{{scene: scene, file: file, plan: plan, manual: true}}, true)
	slog.InfoContext(ctx, "Enqueued transcode on match", "file", file.Filename, "device", target.Device)
}

type transcodeCandidate struct {
	scene models.Scene
	file  models.File
}

// SceneTranscodeSource returns the file a transcode job for the scene would
// be given: the largest non-transcode video file, falling back to the largest
// video file when the scene only has transcoded variants. Used by the
// transcoder's -test-scene diagnostic to verify path mapping and file access
// without queueing work.
func SceneTranscodeSource(ctx context.Context, scene models.Scene) (models.File, error) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.SceneTranscodeSource")
	defer span.End()
	db, _ := models.GetDB(ctx)
	files, err := gorm.G[models.File](db).
		Where("scene_id = ? AND type = ?", scene.ID, "video").
		Order("size DESC").
		Find(ctx)
	if err != nil {
		return models.File{}, err
	}
	var fallback *models.File
	for i := range files {
		if !strings.HasPrefix(files[i].Filename, TranscodeOutputPrefix) {
			return files[i], nil
		}
		if fallback == nil {
			fallback = &files[i]
		}
	}
	if fallback != nil {
		return *fallback, nil
	}
	return models.File{}, fmt.Errorf("scene %s has no video files", scene.SceneID)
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

// registerTranscodeOutput ffprobes the freshly written file and inserts a new
// files row so the variant appears in scene file lists and DeoVR/Heresphere
// sources, with DisplayName set to the plan's quality label.
func registerTranscodeOutput(ctx context.Context, item transcodeItem, outPath string) error {
	ctx, span := XBVRTrace.Start(ctx, "tasks.registerTranscodeOutput")
	defer span.End()
	plan := item.plan
	src := item.file

	probe, err := ffprobe.GetProbeData(ctx, outPath, 30*time.Second)
	if err != nil || probe == nil || probe.GetFirstVideoStream() == nil {
		return fmt.Errorf("%w: ffprobe: %v", transcode.ErrOutputMismatch, err)
	}
	vs := probe.GetFirstVideoStream()
	w, h := vs.Width, vs.Height
	codec := vs.CodecName
	prof := vs.Profile
	level := vs.Level
	depth := vs.BitDepth()
	pixFmt := vs.PixFmt
	colorTrx := vs.ColorTransfer
	var bitrate int
	if vs.BitRate != "" {
		bitrate, _ = strconv.Atoi(vs.BitRate)
	}
	fpsStr := vs.AvgFrameRate
	var dur float64
	if d, err := strconv.ParseFloat(vs.Duration, 64); err == nil {
		dur = d
	} else if probe.Format.DurationSeconds > 0 {
		dur = probe.Format.DurationSeconds
	}
	fps := transcode.FrameRate(fpsStr)
	if !transcode.FilenameAlphaAgrees(outPath, plan.PreserveAlpha) {
		return fmt.Errorf("%w: filename alpha token does not match preserve_alpha", transcode.ErrOutputMismatch)
	}
	if err := transcode.AssertOutput(plan, src.VideoPixFmt, w, h, codec, fps, pixFmt); err != nil {
		return err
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
	if !config.Config.Library.Transcoding.IgnoreAlpha || !transcode.HasStreamAlpha(src.VideoPixFmt) || !plan.PreserveAlpha {
		return
	}
	plan.PreserveAlpha = false
	plan.OutFilename = transcode.SetPreserveAlpha(plan.OutFilename, false)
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

// GetFFmpegInfo returns the selectable output profiles. Encoder discovery
// happens on the external transcoder; this process no longer probes ffmpeg
// for library transcodes.
func GetFFmpegInfo(ctx context.Context) FFmpegInfo {
	ctx, span := XBVRTrace.Start(ctx, "tasks.GetFFmpegInfo")
	defer span.End()
	info := FFmpegInfo{Targets: transcodeTargetInfos()}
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
