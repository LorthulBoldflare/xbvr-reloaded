package tasks

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/xbapps/xbvr/pkg/models"
	. "github.com/xbapps/xbvr/pkg/otel"
	"github.com/xbapps/xbvr/pkg/transcode"
	"go.opentelemetry.io/otel/metric"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// transcodeQueueKVKey is the kvs row that holds the persisted transcode queue.
// The queue is small (one entry per variant) and only changes on state
// transitions — never on the 15s progress heartbeat — so a whole-blob JSON
// rewrite is cheaper than a dedicated table and needs no migration.
//
// Only actual transcode jobs are persisted here. The preview queue is
// memory-only and is never written to this blob or any other disk queue.
const transcodeQueueKVKey = "transcode_queue"

// persistedQueueVersion is the schema version of the JSON blob. Bump it
// whenever persistedItem changes incompatibly; LoadTranscodeQueue discards a
// blob of an unknown version rather than guessing at its shape.
const persistedQueueVersion = 1

const (
	queueStateQueued   = "queued"
	queueStateInFlight = "inflight"
	queueStateParked   = "parked"
)

var (
	transcodeQueueDepthGauge, _ = Meter().Int64Gauge("xbvr.tasks.transcode.queue_depth",
		metric.WithDescription("Number of transcode variants queued or in flight"))
)

// persistedQueue is the whole transcode queue serialized into one kvs row.
//
// rev and pending are in-memory only: rev is a monotonic snapshot revision so
// concurrent flushes cannot write an older snapshot over a newer one, and
// pending is the number of queued + in-flight variants for the depth gauge.
type persistedQueue struct {
	Version int             `json:"version"`
	Items   []persistedItem `json:"items"`

	rev     uint64
	pending int
}

// persistedItem is one queued, in-flight or parked variant. Only identity and
// bookkeeping are stored: scene/file rows are reloaded by primary key, and the
// plan and expected bitrate are re-derived from the current configuration so a
// stale plan can never outlive a config change or a re-probe.
type persistedItem struct {
	// Kind is always "transcode". Older blobs omit it; LoadTranscodeQueue
	// accepts an empty kind for backward compatibility and rejects anything
	// else so a non-transcode entry can never be restored as a transcode.
	Kind          string     `json:"kind,omitempty"`
	FileID        uint       `json:"file_id"`
	Device        string     `json:"device"`
	State         string     `json:"state"` // queued | inflight | parked
	Manual        bool       `json:"manual"`
	ExplicitFails int        `json:"explicit_fails,omitempty"`
	OutputPath    string     `json:"output_path,omitempty"`
	EndTime       *time.Time `json:"end_time,omitempty"`
	// LeaseID / ClientID are set for in-flight entries so a restarted server
	// recognizes the live worker's job UUID and re-adopts its lease.
	LeaseID  string `json:"lease_id,omitempty"`
	ClientID string `json:"client_id,omitempty"`
}

// queuePersist serializes blob writes and rejects out-of-order snapshots.
var queuePersist = struct {
	sync.Mutex
	highestRev uint64
}{}

// snapshotQueueLocked builds a persistable snapshot of the current queue
// state. Caller holds transcodeQueue.Lock.
func snapshotQueueLocked() *persistedQueue {
	transcodeQueue.persistRev++
	snap := &persistedQueue{
		Version: persistedQueueVersion,
		Items:   make([]persistedItem, 0),
		rev:     transcodeQueue.persistRev,
	}
	leaseByVariant := make(map[string]*workLease, len(transcodeQueue.leases))
	for _, lease := range transcodeQueue.leases {
		// Defensive: only transcode leases belong in the persisted queue.
		if lease == nil || lease.Kind != jobKindTranscode {
			continue
		}
		leaseByVariant[variantKey(lease.Transcode)] = lease
	}
	seen := make(map[string]bool)
	add := func(it transcodeItem, state string) {
		key := variantKey(it)
		if seen[key] {
			return
		}
		seen[key] = true
		pi := persistedItem{
			Kind:          jobKindTranscode,
			FileID:        it.file.ID,
			Device:        it.plan.Device,
			State:         state,
			Manual:        it.manual,
			ExplicitFails: it.explicitFails,
			OutputPath:    it.outputPath,
		}
		if it.endTime != nil {
			t := *it.endTime
			pi.EndTime = &t
		}
		if lease := leaseByVariant[key]; lease != nil {
			pi.LeaseID = lease.ID
			pi.ClientID = lease.ClientID
		}
		snap.Items = append(snap.Items, pi)
		if state != queueStateParked {
			snap.pending++
		}
	}
	for _, it := range transcodeQueue.items {
		add(it, queueStateQueued)
	}
	for _, it := range transcodeQueue.inFlightItems {
		add(it, queueStateInFlight)
	}
	for _, it := range transcodeQueue.parked {
		add(it, queueStateParked)
	}
	return snap
}

// persistenceDisabled reports the test-only noPersist switch (under the queue
// lock so tests can toggle it safely).
func persistenceDisabled() bool {
	transcodeQueue.Lock()
	defer transcodeQueue.Unlock()
	return transcodeQueue.noPersist
}

// persistTranscodeQueue writes snap to the kvs table. Writes are serialized
// and monotonic in rev: a snapshot older than one already handled is dropped,
// so two goroutines flushing concurrently can never land in reverse order.
// Errors are logged, never fatal — queue persistence must not kill the server.
func persistTranscodeQueue(ctx context.Context, snap *persistedQueue) {
	if snap == nil || persistenceDisabled() {
		return
	}
	ctx, span := XBVRTrace.Start(ctx, "tasks.persistTranscodeQueue")
	defer span.End()

	queuePersist.Lock()
	defer queuePersist.Unlock()
	if snap.rev <= queuePersist.highestRev {
		return
	}
	queuePersist.highestRev = snap.rev

	data, err := json.Marshal(snap)
	if err != nil {
		slog.ErrorContext(ctx, "Failed to serialize transcode queue", "error", err)
		return
	}
	if err := saveTranscodeQueueBlob(ctx, string(data)); err != nil {
		slog.ErrorContext(ctx, "Failed to persist transcode queue", "error", err)
		return
	}
	transcodeQueueDepthGauge.Record(ctx, int64(snap.pending))
}

func saveTranscodeQueueBlob(ctx context.Context, value string) error {
	ctx, span := XBVRTrace.Start(ctx, "tasks.saveTranscodeQueueBlob")
	defer span.End()
	db, err := models.GetDB(ctx)
	if err != nil {
		return err
	}
	obj := models.KV{Key: transcodeQueueKVKey, Value: value}
	return gorm.G[models.KV](db, clause.OnConflict{UpdateAll: true}).Create(ctx, &obj)
}

func loadTranscodeQueueBlob(ctx context.Context) (string, bool, error) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.loadTranscodeQueueBlob")
	defer span.End()
	db, err := models.GetDB(ctx)
	if err != nil {
		return "", false, err
	}
	row, err := gorm.G[models.KV](db).Where("`key` = ?", transcodeQueueKVKey).First(ctx)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return row.Value, true, nil
}

// LoadTranscodeQueue restores the persisted transcode queue from the kvs row
// at server startup. It reconciles every entry against the database and disk,
// dropping anything that no longer makes sense (file or scene deleted, target
// device removed, output already present, cron batch window expired), and
// rebuilds derived state (sort order, counters, processAll). In-flight leases
// are restored with a fresh heartbeat so the still-running worker can re-adopt
// them on its next progress post.
func LoadTranscodeQueue(ctx context.Context) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.LoadTranscodeQueue")
	defer span.End()
	if persistenceDisabled() {
		return
	}

	raw, ok, err := loadTranscodeQueueBlob(ctx)
	if err != nil {
		slog.ErrorContext(ctx, "Failed to load persisted transcode queue", "error", err)
		return
	}
	if !ok || strings.TrimSpace(raw) == "" || strings.TrimSpace(raw) == "null" {
		// No saved queue (fresh install) or a literal null JSON value.
		recordTranscodeQueueDepth(ctx)
		return
	}

	var pq persistedQueue
	if err := json.Unmarshal([]byte(raw), &pq); err != nil {
		slog.WarnContext(ctx, "Discarding unreadable persisted transcode queue", "error", err)
		persistEmptyQueueBlob(ctx)
		return
	}
	if pq.Version != persistedQueueVersion {
		slog.WarnContext(ctx, "Discarding persisted transcode queue with unknown version",
			"version", pq.Version, "expected", persistedQueueVersion)
		persistEmptyQueueBlob(ctx)
		return
	}

	db, err := models.GetDB(ctx)
	if err != nil {
		slog.ErrorContext(ctx, "Failed to open database for transcode queue restore", "error", err)
		return
	}

	now := nowFunc()
	changed := false

	transcodeQueue.Lock()
	// The queue is empty at startup; clear maps so repeated calls in tests
	// still behave as a fresh load.
	transcodeQueue.items = nil
	transcodeQueue.queued = make(map[string]bool)
	transcodeQueue.inFlightItems = make(map[string]transcodeItem)
	transcodeQueue.progressByVariant = make(map[string]transcodeProgress)
	transcodeQueue.leases = make(map[string]*workLease)
	transcodeQueue.parked = make(map[string]transcodeItem)
	transcodeQueue.stop = false
	transcodeQueue.processAll = false
	transcodeQueue.status = TranscodeQueueStatus{}

	anyNonManual := false
	for _, pi := range pq.Items {
		if pi.Kind != "" && pi.Kind != jobKindTranscode {
			slog.WarnContext(ctx, "Dropping persisted non-transcode queue entry", "kind", pi.Kind, "file_id", pi.FileID)
			changed = true
			continue
		}
		file, err := gorm.G[models.File](db).Where("id = ?", pi.FileID).First(ctx)
		if err != nil {
			if !errors.Is(err, gorm.ErrRecordNotFound) {
				slog.WarnContext(ctx, "Failed to load file for persisted transcode", "file_id", pi.FileID, "error", err)
			}
			changed = true
			continue
		}
		if file.Type != "video" {
			changed = true
			continue
		}
		scene, err := gorm.G[models.Scene](db).Where("id = ?", file.SceneID).First(ctx)
		if err != nil {
			if !errors.Is(err, gorm.ErrRecordNotFound) {
				slog.WarnContext(ctx, "Failed to load scene for persisted transcode", "scene_id", file.SceneID, "error", err)
			}
			changed = true
			continue
		}
		target, ok := models.TranscodeTargetForDevice(pi.Device)
		if !ok {
			slog.WarnContext(ctx, "Dropping persisted transcode for unknown device", "device", pi.Device, "file", file.Filename)
			changed = true
			continue
		}
		plan := models.PlanTranscode(target, file, scene.SceneID)
		applyIgnoreAlpha(&plan, file)
		if plan.NoOp {
			slog.InfoContext(ctx, "Dropping persisted transcode whose plan is now a no-op", "file", file.Filename, "device", pi.Device, "reason", plan.Reason)
			changed = true
			continue
		}

		it := transcodeItem{
			scene:         scene,
			file:          file,
			plan:          plan,
			manual:        pi.Manual,
			explicitFails: pi.ExplicitFails,
		}
		if pi.EndTime != nil {
			t := *pi.EndTime
			it.endTime = &t
		}
		if pi.State == queueStateInFlight && pi.OutputPath != "" {
			// In-flight: the stored output path is the contract with the
			// still-running worker (CompleteTranscode compares it verbatim),
			// so rebuild the plan's filename fields from it rather than from
			// the possibly-changed current config.
			it.outputPath = pi.OutputPath
			it.plan.OutDir = filepath.Dir(pi.OutputPath)
			it.plan.OutFilename = filepath.Base(pi.OutputPath)
			it.plan.PreserveAlpha = transcode.OutputKeepsAlpha(pi.OutputPath)
		} else {
			it.outputPath = filepath.Join(it.plan.OutDir, it.plan.OutFilename)
		}
		if it.endTime != nil && now.After(*it.endTime) && !it.manual {
			slog.InfoContext(ctx, "Dropping expired batch transcode", "file", file.Filename, "device", pi.Device)
			changed = true
			continue
		}
		if transcodeOutputReady(it) {
			changed = true
			continue
		}
		it.expectedBitrate = itemTargetBitrate(it)
		key := variantKey(it)

		switch pi.State {
		case queueStateInFlight:
			leaseID := pi.LeaseID
			if leaseID == "" {
				leaseID = newJobID()
				changed = true
			} else if _, exists := transcodeQueue.leases[leaseID]; exists {
				leaseID = newJobID()
				changed = true
			}
			transcodeQueue.leases[leaseID] = &workLease{
				ID:        leaseID,
				ClientID:  pi.ClientID,
				Kind:      jobKindTranscode,
				Last:      now, // restart grace: full leaseTimeout from load
				Transcode: it,
			}
			transcodeQueue.inFlightItems[key] = it
			transcodeQueue.queued[key] = true
			if !it.manual {
				anyNonManual = true
			}
		case queueStateParked:
			transcodeQueue.parked[key] = it
		default: // queued
			transcodeQueue.queued[key] = true
			transcodeQueue.items = append(transcodeQueue.items, it)
			if !it.manual {
				anyNonManual = true
			}
		}
	}

	sortTranscodeItems(transcodeQueue.items)
	pending := len(transcodeQueue.items) + len(transcodeQueue.inFlightItems)
	// processAll: any non-manual entry means a cron batch must resume. Without
	// this a reloaded batch would sit in the queue unclaimable.
	transcodeQueue.processAll = anyNonManual
	transcodeQueue.status = TranscodeQueueStatus{
		Running:      pending > 0,
		Total:        pending,
		Remaining:    pending,
		CurrentScene: currentSceneFromLeasesLocked(),
	}
	var snap *persistedQueue
	if changed {
		snap = snapshotQueueLocked()
	}
	queuedCount := len(transcodeQueue.items)
	inFlightCount := len(transcodeQueue.inFlightItems)
	parkedCount := len(transcodeQueue.parked)
	transcodeQueue.Unlock()

	if snap != nil {
		persistTranscodeQueue(ctx, snap)
	}
	transcodeQueueDepthGauge.Record(ctx, int64(pending))
	slog.InfoContext(ctx, "Restored transcode queue", "queued", queuedCount, "in_flight", inFlightCount, "parked", parkedCount)
}

func persistEmptyQueueBlob(ctx context.Context) {
	transcodeQueue.Lock()
	transcodeQueue.persistRev++
	snap := &persistedQueue{
		Version: persistedQueueVersion,
		Items:   make([]persistedItem, 0),
		rev:     transcodeQueue.persistRev,
	}
	transcodeQueue.Unlock()
	persistTranscodeQueue(ctx, snap)
}

func currentSceneFromLeasesLocked() string {
	for _, lease := range transcodeQueue.leases {
		if lease.Kind == jobKindTranscode && lease.Transcode.scene.SceneID != "" {
			return lease.Transcode.scene.SceneID
		}
	}
	return ""
}

func recordTranscodeQueueDepth(ctx context.Context) {
	transcodeQueue.Lock()
	depth := len(transcodeQueue.items) + len(transcodeQueue.inFlightItems)
	transcodeQueue.Unlock()
	transcodeQueueDepthGauge.Record(ctx, int64(depth))
}

// resetQueuePersistForTest clears the write-order guard between tests.
func resetQueuePersistForTest() {
	queuePersist.Lock()
	queuePersist.highestRev = 0
	queuePersist.Unlock()
}
