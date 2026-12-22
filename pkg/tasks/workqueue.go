package tasks

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/xbapps/xbvr/pkg/common"
	"github.com/xbapps/xbvr/pkg/models"
	. "github.com/xbapps/xbvr/pkg/otel"
	"github.com/xbapps/xbvr/pkg/transcode"
	"gorm.io/gorm"
)

const (
	jobKindTranscode = "transcode"
	jobKindPreview   = "preview"
	// leaseTimeout is how long a job may go without a progress post before it
	// is treated as failed and requeued under a new id.
	leaseTimeout = time.Minute
	// failParkAfter parks a job after this many explicit ffmpeg failures.
	// A silent timeout does not count: that is a lost worker, not a bad file.
	failParkAfter = 3
)

// ErrUnknownJob means this process has no lease for the id. The worker stops
// and deletes its output. ErrNotJobOwner means the id is live for someone
// else; the caller stops without touching that lease or its file.
// ErrPreviewStored means the preview output already exists on disk; the worker
// drops the preview job.
var (
	ErrUnknownJob    = errors.New("unknown job")
	ErrNotJobOwner   = errors.New("job belongs to another client")
	ErrPreviewStored = errors.New("preview already stored")
)

// nowFunc is the clock the lease layer reads, so tests can expire a lease
// without sleeping.
var nowFunc = time.Now

// workLease is one job currently held by a transcoder client.
type workLease struct {
	ID         string
	ClientID   string
	Kind       string
	Last       time.Time
	Cancel     bool
	Completing bool
	Transcode  transcodeItem
	Preview    previewJob
}

// The job wire types live in pkg/transcode. These names are the same types.
type (
	WorkClient   = transcode.Claim
	WorkProgress = transcode.Progress
	WorkPreview  = transcode.Preview
	WorkJob      = transcode.Job
)

// ConnectedWorker is a transcoder that has claimed or reported progress recently.
type ConnectedWorker struct {
	ClientID      string    `json:"clientId"`
	LastSeen      time.Time `json:"lastSeen"`
	Version       string    `json:"version"`
	FFmpegVersion string    `json:"ffmpegVersion"`
	FFmpegPath    string    `json:"ffmpegPath"`
	ActiveJobs    int       `json:"activeJobs"`
}

var transcoderClients = struct {
	sync.Mutex
	byID map[string]*ConnectedWorker
}{byID: map[string]*ConnectedWorker{}}

func newJobID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		// A timestamp still won't collide with a previous process's UUID.
		return fmt.Sprintf("fallback-%d", time.Now().UnixNano())
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

func noteWorker(id, buildVersion, ffmpegVersion, path string, active int) {
	if id == "" {
		return
	}
	transcoderClients.Lock()
	defer transcoderClients.Unlock()
	w := transcoderClients.byID[id]
	if w == nil {
		w = &ConnectedWorker{ClientID: id}
		transcoderClients.byID[id] = w
	}
	w.LastSeen = nowFunc()
	if buildVersion != "" {
		w.Version = buildVersion
	}
	if ffmpegVersion != "" {
		w.FFmpegVersion = ffmpegVersion
	}
	if path != "" {
		w.FFmpegPath = path
	}
	w.ActiveJobs = active
}

// ListConnectedWorkers returns transcoders heard from within the lease window.
func ListConnectedWorkers(ctx context.Context) []ConnectedWorker {
	ctx, span := XBVRTrace.Start(ctx, "tasks.ListConnectedWorkers")
	defer span.End()
	transcoderClients.Lock()
	defer transcoderClients.Unlock()
	out := make([]ConnectedWorker, 0, len(transcoderClients.byID))
	cutoff := nowFunc().Add(-leaseTimeout)
	for id, w := range transcoderClients.byID {
		if w.LastSeen.Before(cutoff) {
			delete(transcoderClients.byID, id)
			continue
		}
		out = append(out, *w)
	}
	return out
}

// countClientJobsLocked counts leases for clientID. Caller holds both queue locks.
func countClientJobsLocked(clientID string) int {
	n := 0
	for _, lease := range transcodeQueue.leases {
		if lease.ClientID == clientID {
			n++
		}
	}
	for _, lease := range previewQueue.leases {
		if lease.ClientID == clientID {
			n++
		}
	}
	return n
}

// ClaimWork leases the next job to client. The boolean is false when there
// is nothing to do. Each claim mints a new UUID.
func ClaimWork(ctx context.Context, client WorkClient) (WorkJob, bool) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.ClaimWork")
	defer span.End()
	transcodeQueue.Lock()
	previewQueue.Lock()

	changed := expireTranscodesLocked() > 0

	finish := func(job WorkJob, ok bool, changed bool) (WorkJob, bool) {
		var snap *persistedQueue
		if changed {
			snap = snapshotQueueLocked()
		}
		previewQueue.Unlock()
		transcodeQueue.Unlock()
		if snap != nil {
			persistTranscodeQueue(ctx, snap)
		}
		return job, ok
	}

	if job, ok := takeTranscodeLocked(ctx, client.ClientID); ok {
		changed = true
		noteWorker(client.ClientID, client.Version, client.FFmpegVersion, client.FFmpegPath, countClientJobsLocked(client.ClientID))
		return finish(job, true, changed)
	}
	if job, ok := takePreviewLocked(client.ClientID); ok {
		noteWorker(client.ClientID, client.Version, client.FFmpegVersion, client.FFmpegPath, countClientJobsLocked(client.ClientID))
		return finish(job, true, changed)
	}
	noteWorker(client.ClientID, client.Version, client.FFmpegVersion, client.FFmpegPath, countClientJobsLocked(client.ClientID))
	return finish(WorkJob{}, false, changed)
}

// ReportProgress refreshes the lease and stores the latest percent. cancel
// is true only when the user stopped this job. An id this process does not
// know is ErrUnknownJob, except for a preview progress payload carrying the
// preview identity: after a restart the memory-only preview queue is gone,
// so an unknown preview heartbeat is accepted while the preview is not stored
// and answered with ErrPreviewStored once the preview file exists. A different
// client is ErrNotJobOwner and does not change the lease.
func ReportProgress(ctx context.Context, id string, p WorkProgress) (bool, error) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.ReportProgress")
	defer span.End()
	transcodeQueue.Lock()
	if lease, ok := transcodeQueue.leases[id]; ok {
		cancel, err := progressTranscodeLocked(lease, p)
		var n int
		if err == nil && !cancel {
			previewQueue.Lock()
			n = countClientJobsLocked(p.ClientID)
			previewQueue.Unlock()
		}
		transcodeQueue.Unlock()
		if err == nil && !cancel {
			noteWorker(p.ClientID, "", "", "", n)
		}
		return cancel, err
	}
	transcodeQueue.Unlock()

	previewQueue.Lock()
	lease, ok := previewQueue.leases[id]
	if !ok {
		previewQueue.Unlock()
		if _, isPreview := previewHintFilename(p.Kind, p.PreviewFilename); isPreview {
			if previewStored(p.PreviewFilename) {
				return false, ErrPreviewStored
			}
			return false, nil
		}
		return false, ErrUnknownJob
	}
	cancel, err := progressPreviewLocked(lease, p)
	previewQueue.Unlock()
	if err == nil && !cancel {
		transcodeQueue.Lock()
		previewQueue.Lock()
		n := countClientJobsLocked(p.ClientID)
		previewQueue.Unlock()
		transcodeQueue.Unlock()
		noteWorker(p.ClientID, "", "", "", n)
	}
	return cancel, err
}

// CompleteTranscode registers the file the worker renamed into outputPath.
// cancel is true only when the user stopped the job; the worker deletes the
// file and does not leave it registered. An unknown id is ErrUnknownJob.
func CompleteTranscode(ctx context.Context, id, clientID, outputPath string) (bool, error) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.CompleteTranscode")
	defer span.End()
	transcodeQueue.Lock()
	lease, ok := transcodeQueue.leases[id]
	if !ok {
		transcodeQueue.Unlock()
		return false, ErrUnknownJob
	}
	if lease.ClientID != clientID {
		transcodeQueue.Unlock()
		return false, ErrNotJobOwner
	}
	if lease.Cancel {
		delete(transcodeQueue.leases, id)
		abortTranscodeLocked(lease.Transcode)
		snap := snapshotQueueLocked()
		transcodeQueue.Unlock()
		persistTranscodeQueue(ctx, snap)
		return true, nil
	}
	if lease.Completing {
		transcodeQueue.Unlock()
		return false, nil
	}
	if filepath.Clean(outputPath) != filepath.Clean(lease.Transcode.outputPath) {
		transcodeQueue.Unlock()
		return false, fmt.Errorf("output path does not match the assigned target")
	}
	lease.Completing = true
	item := lease.Transcode
	transcodeQueue.Unlock()

	if _, err := os.Stat(outputPath); err != nil {
		transcodeQueue.Lock()
		if cur, ok := transcodeQueue.leases[id]; ok {
			cur.Completing = false
		}
		transcodeQueue.Unlock()
		return false, fmt.Errorf("output file is missing: %w", err)
	}
	if err := registerTranscodeOutput(ctx, item, outputPath); err != nil {
		if errors.Is(err, transcode.ErrOutputMismatch) {
			transcodeQueue.Lock()
			changed := false
			if _, ok := transcodeQueue.leases[id]; ok {
				delete(transcodeQueue.leases, id)
				// A newer attempt may already own this path if the lease expired
				// during the probe, so only delete while this lease still holds it.
				os.Remove(outputPath)
				slog.ErrorContext(ctx, "Transcode output rejected", "file", item.plan.OutFilename, "error", err)
				failTranscodeLocked(item)
				changed = true
			}
			var snap *persistedQueue
			if changed {
				snap = snapshotQueueLocked()
			}
			transcodeQueue.Unlock()
			if snap != nil {
				persistTranscodeQueue(ctx, snap)
			}
			return false, err
		}
		slog.ErrorContext(ctx, "Failed to register transcode output", "file", item.plan.OutFilename, "error", err)
	}
	transcodeGeneratedCounter.Add(ctx, 1)

	transcodeQueue.Lock()
	changed := false
	if _, ok := transcodeQueue.leases[id]; ok {
		delete(transcodeQueue.leases, id)
		doneTranscodeLocked(item)
		changed = true
	}
	var snap *persistedQueue
	if changed {
		snap = snapshotQueueLocked()
	}
	transcodeQueue.Unlock()
	if snap != nil {
		persistTranscodeQueue(ctx, snap)
	}
	return false, nil
}

// FailWork records an explicit failure, a skip, or a worker honouring a user
// stop. "cancelled" settles a stopped job (manual work is requeued, batch
// work is dropped) without counting toward the park limit. "skipped:"
// completes the job with no output file. Any other error requeues under a
// future new UUID and parks the variant after failParkAfter attempts.
func FailWork(ctx context.Context, id, clientID, errMsg string) error {
	ctx, span := XBVRTrace.Start(ctx, "tasks.FailWork")
	defer span.End()
	transcodeQueue.Lock()
	if lease, ok := transcodeQueue.leases[id]; ok {
		if lease.ClientID != clientID {
			transcodeQueue.Unlock()
			return ErrNotJobOwner
		}
		delete(transcodeQueue.leases, id)
		switch {
		case errMsg == "cancelled" || lease.Cancel:
			abortTranscodeLocked(lease.Transcode)
		case strings.HasPrefix(errMsg, "skipped:"):
			slog.InfoContext(ctx, "Transcode skipped", "file", lease.Transcode.file.Filename, "reason", errMsg)
			doneTranscodeLocked(lease.Transcode)
		case strings.HasPrefix(errMsg, "locked:"):
			// Output is locked by another worker (or a crashed owner's lock
			// has not gone stale yet). Requeue without counting a hard
			// failure — the variant is fine, it is just busy.
			slog.InfoContext(ctx, "Transcode output locked, requeueing", "file", lease.Transcode.file.Filename, "reason", errMsg)
			requeueTranscodeLocked(lease.Transcode)
		default:
			transcodeFailedCounter.Add(ctx, 1)
			slog.ErrorContext(ctx, "Transcode failed", "file", lease.Transcode.file.Filename, "error", errMsg)
			failTranscodeLocked(lease.Transcode)
		}
		snap := snapshotQueueLocked()
		transcodeQueue.Unlock()
		persistTranscodeQueue(ctx, snap)
		return nil
	}
	transcodeQueue.Unlock()

	previewQueue.Lock()
	defer previewQueue.Unlock()
	lease, ok := previewQueue.leases[id]
	if !ok {
		return ErrUnknownJob
	}
	if lease.ClientID != clientID {
		return ErrNotJobOwner
	}
	delete(previewQueue.leases, id)
	switch {
	case errMsg == "cancelled" || lease.Cancel:
		abortPreviewLocked(lease.Preview)
	case strings.HasPrefix(errMsg, "skipped:"):
		donePreviewLocked(lease.Preview)
	default:
		previewFailedCounter.Add(ctx, 1)
		slog.WarnContext(ctx, "Preview failed", "scene", lease.Preview.scene.SceneID, "error", errMsg)
		failPreviewLocked(lease.Preview)
	}
	return nil
}

// PreviewUpload carries the preview identity a transcoder sends with an
// upload. It is only used when the server no longer has the in-memory lease
// (e.g. the server restarted while the worker was rendering the preview).
type PreviewUpload struct {
	ClientID string
	Kind     string
	SceneID  string
	Filename string
}

// SavePreview writes the uploaded preview into the preview directory and,
// for a scene preview, sets has_video_preview. If the preview is already
// stored it returns ErrPreviewStored instead of overwriting it. A known lease
// is authoritative; for an unknown job id, the upload hint lets an in-flight
// preview finish after a server restart as long as its output is not stored.
func SavePreview(ctx context.Context, id string, upload PreviewUpload, r io.Reader) (bool, error) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.SavePreview")
	defer span.End()
	previewQueue.Lock()
	lease, ok := previewQueue.leases[id]
	if !ok {
		previewQueue.Unlock()
		return saveLeaseLessPreviewUpload(ctx, upload, r)
	}
	if lease.ClientID != upload.ClientID {
		previewQueue.Unlock()
		return false, ErrNotJobOwner
	}
	if lease.Cancel {
		delete(previewQueue.leases, id)
		abortPreviewLocked(lease.Preview)
		previewQueue.Unlock()
		return true, nil
	}
	job := lease.Preview
	if previewStored(job.outputName) {
		delete(previewQueue.leases, id)
		donePreviewLocked(job)
		previewQueue.Unlock()
		return false, ErrPreviewStored
	}
	if lease.Completing {
		previewQueue.Unlock()
		return false, nil
	}
	lease.Completing = true
	previewQueue.Unlock()

	if err := writePreviewFile(job.outputName, r); err != nil {
		resumePreviewLease(id)
		return false, err
	}
	if !job.test && job.scene.ID != 0 {
		db, _ := models.GetDB(ctx)
		if _, err := gorm.G[models.Scene](db).Where("id = ?", job.scene.ID).Update(ctx, "has_video_preview", true); err != nil {
			slog.ErrorContext(ctx, "Failed to flag preview", "scene", job.scene.SceneID, "error", err)
		}
	}
	previewGeneratedCounter.Add(ctx, 1)

	previewQueue.Lock()
	defer previewQueue.Unlock()
	if _, ok := previewQueue.leases[id]; ok {
		delete(previewQueue.leases, id)
		donePreviewLocked(job)
	}
	return false, nil
}

// saveLeaseLessPreviewUpload finishes a preview upload whose lease is no
// longer in memory (server restarted). It relies on the worker-supplied
// preview filename and scene id, accepts the upload only when no preview is
// stored yet, and returns ErrPreviewStored when one already exists.
func saveLeaseLessPreviewUpload(ctx context.Context, upload PreviewUpload, r io.Reader) (bool, error) {
	_, isPreview := previewHintFilename(upload.Kind, upload.Filename)
	if !isPreview {
		return false, ErrUnknownJob
	}
	if previewStored(upload.Filename) {
		return false, ErrPreviewStored
	}
	if err := writePreviewFile(upload.Filename, r); err != nil {
		return false, err
	}
	if strings.TrimSpace(upload.SceneID) != "" {
		db, _ := models.GetDB(ctx)
		if _, err := gorm.G[models.Scene](db).Where("scene_id = ?", upload.SceneID).Update(ctx, "has_video_preview", true); err != nil {
			slog.ErrorContext(ctx, "Failed to flag preview", "scene", upload.SceneID, "error", err)
		}
	}
	previewGeneratedCounter.Add(ctx, 1)
	return false, nil
}

func writePreviewFile(outputName string, r io.Reader) error {
	name, ok := safePreviewName(outputName)
	if !ok {
		return fmt.Errorf("invalid preview filename %q", outputName)
	}
	if err := os.MkdirAll(common.VideoPreviewDir, os.ModePerm); err != nil {
		return err
	}
	dest := filepath.Join(common.VideoPreviewDir, name)
	tmp := dest + ".upload"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, r); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, dest); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

func previewHintFilename(kind, filename string) (string, bool) {
	if kind != jobKindPreview {
		return "", false
	}
	return safePreviewName(filename)
}

func safePreviewName(outputName string) (string, bool) {
	name := filepath.Base(strings.TrimSpace(outputName))
	if name == "" || name == "." || name == string(filepath.Separator) {
		return "", false
	}
	return name, true
}

func previewStored(outputName string) bool {
	name, ok := safePreviewName(outputName)
	if !ok {
		return false
	}
	_, err := os.Stat(filepath.Join(common.VideoPreviewDir, name))
	return err == nil
}

// resumePreviewLease clears the completing flag after a failed upload so the
// job is in progress again and the worker can retry.
func resumePreviewLease(id string) {
	previewQueue.Lock()
	defer previewQueue.Unlock()
	lease, ok := previewQueue.leases[id]
	if !ok {
		return
	}
	lease.Completing = false
	lease.Last = nowFunc()
}

// RunWorkSweeper requeues transcode leases that have gone a minute without
// progress. Preview leases are not expired. It does not start a span on an
// idle tick.
func RunWorkSweeper(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if !leasesOutstanding() {
				continue
			}
			if !leasesExpired() {
				continue
			}
			// SweepExpiredWork owns the span. Keep the parent ctx so ticks
			// do not nest under each other.
			SweepExpiredWork(ctx)
		}
	}
}

func leasesOutstanding() bool {
	transcodeQueue.Lock()
	n := len(transcodeQueue.leases)
	transcodeQueue.Unlock()
	return n > 0
}

func leasesExpired() bool {
	cutoff := nowFunc().Add(-leaseTimeout)
	transcodeQueue.Lock()
	for _, lease := range transcodeQueue.leases {
		if !lease.Completing && lease.Last.Before(cutoff) {
			transcodeQueue.Unlock()
			return true
		}
	}
	transcodeQueue.Unlock()
	return false
}

// SweepExpiredWork requeues transcode leases past the timeout. Preview leases
// stay until the worker finishes or the user stops them. Tests call it directly.
func SweepExpiredWork(ctx context.Context) int {
	ctx, span := XBVRTrace.Start(ctx, "tasks.SweepExpiredWork")
	defer span.End()
	transcodeQueue.Lock()
	n := expireTranscodesLocked()
	var snap *persistedQueue
	if n > 0 {
		snap = snapshotQueueLocked()
	}
	transcodeQueue.Unlock()
	if snap != nil {
		persistTranscodeQueue(ctx, snap)
	}
	return n
}

func expireTranscodesLocked() int {
	cutoff := nowFunc().Add(-leaseTimeout)
	n := 0
	for id, lease := range transcodeQueue.leases {
		if lease.Completing || !lease.Last.Before(cutoff) {
			continue
		}
		delete(transcodeQueue.leases, id)
		if lease.Cancel {
			abortTranscodeLocked(lease.Transcode)
		} else {
			requeueTranscodeLocked(lease.Transcode)
		}
		n++
	}
	return n
}

func takeTranscodeLocked(ctx context.Context, clientID string) (WorkJob, bool) {
	if !transcodeQueue.status.Running || transcodeQueue.stop {
		return WorkJob{}, false
	}
	for len(transcodeQueue.items) > 0 {
		it := transcodeQueue.items[0]
		if !it.manual && !transcodeQueue.processAll {
			return WorkJob{}, false
		}
		if it.endTime != nil && nowFunc().After(*it.endTime) && !it.manual {
			stopTranscodesLocked()
			return WorkJob{}, false
		}
		transcodeQueue.items = transcodeQueue.items[1:]
		if transcodeOutputReady(it) {
			doneTranscodeLocked(it)
			continue
		}
		id := newJobID()
		transcodeQueue.leases[id] = &workLease{
			ID:        id,
			ClientID:  clientID,
			Kind:      jobKindTranscode,
			Last:      nowFunc(),
			Transcode: it,
		}
		transcodeQueue.inFlightItems[variantKey(it)] = it
		transcodeQueue.status.CurrentScene = it.scene.SceneID
		transcodeQueue.status.Running = true
		return transcodeJob(ctx, id, it), true
	}
	return WorkJob{}, false
}

func takePreviewLocked(clientID string) (WorkJob, bool) {
	if previewQueue.stop || !previewQueue.status.Running {
		return WorkJob{}, false
	}
	for len(previewQueue.items) > 0 {
		it := previewQueue.items[0]
		previewQueue.items = previewQueue.items[1:]
		id := newJobID()
		previewQueue.leases[id] = &workLease{
			ID:       id,
			ClientID: clientID,
			Kind:     jobKindPreview,
			Last:     nowFunc(),
			Preview:  it,
		}
		if it.scene.SceneID != "" {
			previewQueue.status.CurrentScene = it.scene.SceneID
		}
		return previewJobPayload(id, it), true
	}
	return WorkJob{}, false
}

func transcodeJob(ctx context.Context, id string, it transcodeItem) WorkJob {
	target, level := transcode.SplitDevice(it.plan.Device)
	return WorkJob{
		ID:            id,
		Kind:          jobKindTranscode,
		SourcePath:    it.file.GetPath(ctx),
		SceneID:       it.scene.SceneID,
		FileID:        it.file.ID,
		Target:        target,
		Level:         level,
		OutputPath:    it.outputPath,
		PreserveAlpha: it.plan.PreserveAlpha,
	}
}

func previewJobPayload(id string, it previewJob) WorkJob {
	return WorkJob{
		ID:         id,
		Kind:       jobKindPreview,
		SourcePath: it.sourcePath,
		SceneID:    it.scene.SceneID,
		Projection: it.projection,
		Preview: &WorkPreview{
			StartTime:     it.startTime,
			SnippetLength: it.snippetLength,
			SnippetAmount: it.snippetAmount,
			Resolution:    it.resolution,
			ExtraSnippet:  it.extraSnippet,
			Filename:      it.outputName,
		},
	}
}

func progressTranscodeLocked(lease *workLease, p WorkProgress) (bool, error) {
	if lease.ClientID != p.ClientID {
		return false, ErrNotJobOwner
	}
	if lease.Cancel {
		return true, nil
	}
	lease.Last = nowFunc()
	applyProgressLocked(variantKey(lease.Transcode), p)
	return false, nil
}

func progressPreviewLocked(lease *workLease, p WorkProgress) (bool, error) {
	if lease.ClientID != p.ClientID {
		return false, ErrNotJobOwner
	}
	if lease.Cancel {
		return true, nil
	}
	if previewStored(lease.Preview.outputName) {
		delete(previewQueue.leases, lease.ID)
		donePreviewLocked(lease.Preview)
		return false, ErrPreviewStored
	}
	lease.Last = nowFunc()
	return false, nil
}

func applyProgressLocked(key string, p WorkProgress) {
	cur := transcodeQueue.progressByVariant[key]
	if p.Duration > 0 {
		cur.Duration = p.Duration
	}
	if p.OutSeconds >= 0 {
		cur.OutSeconds = p.OutSeconds
		if cur.Duration > 0 {
			cur.Percent = p.OutSeconds / cur.Duration * 100
			if cur.Percent > 100 {
				cur.Percent = 100
			}
			if cur.Percent < 0 {
				cur.Percent = 0
			}
		}
	}
	if p.Percent > 0 && p.OutSeconds < 0 && cur.Percent == 0 {
		cur.Percent = p.Percent
	}
	if p.Speed != "" {
		cur.Speed = p.Speed
		if v, err := parseSpeed(p.Speed); err == nil && v > 0 {
			cur.SpeedX = v
		}
	}
	transcodeQueue.progressByVariant[key] = cur
}

func parseSpeed(speed string) (float64, error) {
	return strconv.ParseFloat(strings.TrimSuffix(speed, "x"), 64)
}

func doneTranscodeLocked(it transcodeItem) {
	key := variantKey(it)
	delete(transcodeQueue.queued, key)
	delete(transcodeQueue.inFlightItems, key)
	delete(transcodeQueue.progressByVariant, key)
	transcodeQueue.status.Completed++
	transcodeQueue.status.Remaining--
	if transcodeQueue.status.Remaining < 0 {
		transcodeQueue.status.Remaining = 0
	}
	finishTranscodeRunIfIdleLocked()
}

func requeueTranscodeLocked(it transcodeItem) {
	key := variantKey(it)
	delete(transcodeQueue.inFlightItems, key)
	delete(transcodeQueue.progressByVariant, key)
	it.expectedBitrate = itemTargetBitrate(it)
	transcodeQueue.queued[key] = true
	transcodeQueue.items = append(transcodeQueue.items, it)
	sortTranscodeItems(transcodeQueue.items)
}

func abortTranscodeLocked(it transcodeItem) {
	key := variantKey(it)
	delete(transcodeQueue.inFlightItems, key)
	delete(transcodeQueue.progressByVariant, key)
	if it.manual {
		requeueTranscodeLocked(it)
		finishTranscodeRunIfIdleLocked()
		return
	}
	delete(transcodeQueue.queued, key)
	transcodeQueue.status.Total--
	transcodeQueue.status.Remaining--
	if transcodeQueue.status.Remaining < 0 {
		transcodeQueue.status.Remaining = 0
	}
	if transcodeQueue.status.Total < 0 {
		transcodeQueue.status.Total = 0
	}
	finishTranscodeRunIfIdleLocked()
}

func failTranscodeLocked(it transcodeItem) {
	it.explicitFails++
	if it.explicitFails >= failParkAfter {
		key := variantKey(it)
		delete(transcodeQueue.queued, key)
		delete(transcodeQueue.inFlightItems, key)
		delete(transcodeQueue.progressByVariant, key)
		transcodeQueue.parked[key] = it
		transcodeQueue.status.Total--
		transcodeQueue.status.Remaining--
		if transcodeQueue.status.Remaining < 0 {
			transcodeQueue.status.Remaining = 0
		}
		finishTranscodeRunIfIdleLocked()
		return
	}
	requeueTranscodeLocked(it)
}

func donePreviewLocked(it previewJob) {
	delete(previewQueue.queued, it.key)
	previewQueue.status.Completed++
	previewQueue.status.Remaining--
	if previewQueue.status.Remaining < 0 {
		previewQueue.status.Remaining = 0
	}
	if len(previewQueue.leases) == 0 && len(previewQueue.items) == 0 {
		finishPreviewLocked()
	}
}

func requeuePreviewLocked(it previewJob) {
	previewQueue.queued[it.key] = true
	previewQueue.items = append(previewQueue.items, it)
}

func abortPreviewLocked(it previewJob) {
	delete(previewQueue.queued, it.key)
	previewQueue.status.Total--
	previewQueue.status.Remaining--
	if previewQueue.status.Remaining < 0 {
		previewQueue.status.Remaining = 0
	}
	if len(previewQueue.leases) == 0 && len(previewQueue.items) == 0 {
		finishPreviewLocked()
	}
}

func failPreviewLocked(it previewJob) {
	it.explicitFails++
	if it.explicitFails >= failParkAfter {
		delete(previewQueue.queued, it.key)
		previewQueue.status.Total--
		previewQueue.status.Remaining--
		if previewQueue.status.Remaining < 0 {
			previewQueue.status.Remaining = 0
		}
		if len(previewQueue.leases) == 0 && len(previewQueue.items) == 0 {
			finishPreviewLocked()
		}
		return
	}
	requeuePreviewLocked(it)
}

func stopTranscodesLocked() {
	transcodeQueue.stop = true
	transcodeQueue.status.Stopping = true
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
	for _, lease := range transcodeQueue.leases {
		lease.Cancel = true
	}
}

func clearTranscodeParks(ctx context.Context) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.clearTranscodeParks")
	defer span.End()
	transcodeQueue.Lock()
	transcodeQueue.parked = make(map[string]transcodeItem)
	snap := snapshotQueueLocked()
	transcodeQueue.Unlock()
	persistTranscodeQueue(ctx, snap)
}

func transcodeOutputReady(it transcodeItem) bool {
	path := it.outputPath
	if path == "" && it.plan.OutDir != "" && it.plan.OutFilename != "" {
		path = filepath.Join(it.plan.OutDir, it.plan.OutFilename)
	}
	// An in-progress encode is the planned name plus .tmp. A different height
	// or a leftover file for the same scene is not this output.
	if path == "" || strings.HasSuffix(path, ".tmp") {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}
