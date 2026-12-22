// Command xbvr-transcoder pulls library transcode and preview jobs from an
// XBVR server and runs ffmpeg locally. XBVR may auto-launch this binary as a
// detached local child when Options → Transcoding → AutoLaunch is on and no
// worker is connected; it can also be started manually (including remotely).
//
// Configuration is environment variables plus repeatable directory mappings:
//
//	XBVR_URL                    base URL of the XBVR server (required)
//	XBVR_TRANSCODER_TOKEN       bearer token from Options → Authentication
//	XBVR_TRANSCODER_CONCURRENCY parallel ffmpeg processes (default 1)
//	XBVR_TRANSCODER_API_GRACE   keep encoding while XBVR is unreachable for this long before giving up (default 30m)
//	XBVR_TRANSCODER_SCALER      swscale flags name: bilinear, bicubic, lanczos (default lanczos)
//	XBVR_TRANSCODER_CLIENT_ID   name reported to XBVR (default hostname)
//	-directory <dir on xbvr>=<dir on transcoder>
//	    Rewrite payload paths under the XBVR directory to the transcoder
//	    directory, and rewrite paths reported back the other way. Repeat the
//	    flag for each mount. Either side may be a Windows path.
//	-test-scene <scene-id>
//	    Ask XBVR for a source file path of the scene, map it through
//	    -directory, check the mapped file is readable, print the result and
//	    exit (0 = OK). Does not queue any transcode work.
package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	. "github.com/xbapps/xbvr/pkg/otel"
	"github.com/xbapps/xbvr/pkg/transcode"
	"github.com/xbapps/xbvr/pkg/transcoder"
	"github.com/xbapps/xbvr/pkg/version"
)

const (
	// defaultAPIGrace is how long a worker keeps encoding while XBVR is
	// unreachable before it gives up and cancels the job.
	defaultAPIGrace = 30 * time.Minute
	// apiCallTimeout bounds one ordinary API call (claim/progress/complete/
	// fail). Without it a half-open connection blocks a post forever and the
	// grace timer never advances.
	apiCallTimeout = 30 * time.Second
	// failWarnInterval throttles repeated outage warnings for one job.
	failWarnInterval = time.Minute
)

// Timings are variables so tests can shorten them.
var (
	// retryInterval is the pause between retries while within the grace window.
	retryInterval = 2 * time.Second
	// progressInterval is how often progress is posted.
	progressInterval = 15 * time.Second
	// lockedBackoff keeps a worker from hot-looping when another worker holds
	// the output lock.
	lockedBackoff = 15 * time.Second
)

// parseAPIGrace parses XBVR_TRANSCODER_API_GRACE, falling back to
// defaultAPIGrace when unset, invalid, or non-positive.
func parseAPIGrace(ctx context.Context, value string) time.Duration {
	ctx, span := XBVRTrace.Start(ctx, "main.parseAPIGrace")
	defer span.End()
	if value == "" {
		return defaultAPIGrace
	}
	d, err := time.ParseDuration(value)
	if err != nil || d <= 0 {
		slog.WarnContext(ctx, "Invalid XBVR_TRANSCODER_API_GRACE; using default",
			"value", value, "default", defaultAPIGrace.String())
		return defaultAPIGrace
	}
	return d
}

// contactTracker records the last time the API answered for a job. The
// outage grace window is measured from it.
type contactTracker struct {
	mu   sync.Mutex
	last time.Time
}

func newContactTracker() *contactTracker {
	return &contactTracker{last: time.Now()}
}

func (t *contactTracker) mark() {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.last = time.Now()
	t.mu.Unlock()
}

func (t *contactTracker) since() time.Duration {
	if t == nil {
		return 0
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return time.Since(t.last)
}

func main() {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var dirs transcoder.DirectoryMap
	flag.Var(&dirs, "directory", "map <dir on xbvr>=<dir on transcoder> (repeatable; Windows paths allowed on either side)")
	testScene := flag.String("test-scene", "", "ask XBVR for a scene's source file path, map it through -directory and check it is readable, then exit")
	flag.Parse()

	base := strings.TrimRight(os.Getenv("XBVR_URL"), "/")
	token := os.Getenv("XBVR_TRANSCODER_TOKEN")
	if base == "" || token == "" {
		slog.ErrorContext(ctx, "XBVR_URL and XBVR_TRANSCODER_TOKEN are required")
		FatalExit(ctx, 1)
	}
	if *testScene != "" {
		client := &apiClient{base: base, token: token, callTimeout: apiCallTimeout}
		FatalExit(ctx, runSceneTest(ctx, client, dirs, *testScene, os.Stdout))
	}
	scaler := os.Getenv("XBVR_TRANSCODER_SCALER")
	if scaler == "" {
		scaler = "lanczos"
	}
	clientID := os.Getenv("XBVR_TRANSCODER_CLIENT_ID")
	if clientID == "" {
		clientID, _ = os.Hostname()
	}
	if clientID == "" {
		clientID = "xbvr-transcoder"
	}
	// Default 1: one ffmpeg process. A hardware HEVC encoder is typically a
	// single fixed-function engine (one AMD VCN block, one NVENC chip), so
	// extra parallel jobs just split its throughput — measured on a Radeon
	// 890M, two concurrent 8K transcodes each ran at ~0.52x for the same
	// ~1.03x aggregate as one at a time, while making the first result take
	// twice as long. Raise it via XBVR_TRANSCODER_CONCURRENCY on hosts whose
	// encoder services multiple sessions concurrently (Apple VideoToolbox) or
	// when the encode falls back to software libx265 and can use spare cores.
	n := 1
	if v := os.Getenv("XBVR_TRANSCODER_CONCURRENCY"); v != "" {
		if parsed, err := strconv.Atoi(v); err == nil && parsed > 0 {
			n = parsed
		}
	}

	ffmpegPath, err := transcoder.ResolveFFmpeg(ctx)
	if err != nil {
		slog.ErrorContext(ctx, "ffmpeg is required", "error", err)
		FatalExit(ctx, 1)
	}
	apiGrace := parseAPIGrace(ctx, os.Getenv("XBVR_TRANSCODER_API_GRACE"))
	ffmpegVer := ffmpegVersion(ctx, ffmpegPath)
	client := &apiClient{
		base: base, token: token, clientID: clientID, version: version.Version,
		ffmpegPath: ffmpegPath, ffmpegVersion: ffmpegVer,
		callTimeout: apiCallTimeout,
	}

	slog.InfoContext(ctx, "Transcoder starting",
		"version", version.Version, "commit", version.Commit, "branch", version.Branch, "build_date", version.Date,
		"xbvr", base, "client", clientID, "concurrency", n, "scaler", scaler, "api_grace", apiGrace.String(),
		"ffmpeg", ffmpegPath, "ffmpeg_version", ffmpegVer, "directories", dirs.String())

	sigCtx, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	go func() {
		<-sigCtx.Done()
		slog.InfoContext(ctx, "Transcoder shutting down")
		cancel()
	}()

	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			runWorker(ctx, client, scaler, dirs, apiGrace)
		}()
	}
	wg.Wait()
	FatalExit(ctx, 0)
}

func runWorker(ctx context.Context, client *apiClient, scaler string, dirs transcoder.DirectoryMap, grace time.Duration) {
	// No span around this loop: it runs until the process stops.
	for ctx.Err() == nil {
		job, ok, err := client.claim(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			slog.WarnContext(ctx, "Claim failed", "error", err)
			sleep(ctx, 5*time.Second)
			continue
		}
		if !ok {
			sleep(ctx, 2*time.Second)
			continue
		}
		switch job.Kind {
		case "transcode":
			runTranscode(ctx, client, scaler, dirs, job, grace)
		case "preview":
			runPreview(ctx, client, dirs, job, grace)
		default:
			slog.WarnContext(ctx, "Unknown job kind", "kind", job.Kind, "id", job.ID)
			reportFail(ctx, client, job.ID, "unknown job kind", grace, newContactTracker())
		}
	}
}

func runTranscode(ctx context.Context, client *apiClient, scaler string, dirs transcoder.DirectoryMap, job transcode.Job, grace time.Duration) {
	ctx, span := XBVRTrace.Start(ctx, "main.runTranscode")
	defer span.End()
	jobCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	prog := &progressState{}
	contact := newContactTracker()
	var stopped atomic.Int32
	stopWatch := watchCancel(jobCtx, client, job.ID, prog, cancel, &stopped, grace, contact)
	defer stopWatch()

	xbvrSource, xbvrOutput := job.SourcePath, job.OutputPath
	job.SourcePath = dirs.ToLocal(job.SourcePath)
	job.OutputPath = dirs.ToLocal(job.OutputPath)
	transcoder.WarnIfMissing(ctx, "source file", job.SourcePath, xbvrSource)
	if job.OutputPath != "" {
		transcoder.WarnIfMissing(ctx, "output directory", transcoder.Parent(job.OutputPath), transcoder.Parent(xbvrOutput))
	}

	// Cross-host advisory lock on the output path, taken before any work so
	// two workers never encode the same variant into the same .tmp.
	if job.OutputPath != "" {
		outLock, err := transcoder.AcquireOutputLock(jobCtx, job.OutputPath, client.clientID, job.ID)
		if err != nil {
			if errors.Is(err, transcoder.ErrOutputLocked) {
				slog.InfoContext(ctx, "Transcode output locked by another worker",
					"id", job.ID, "path", job.OutputPath, "error", err)
				reportFail(ctx, client, job.ID, "locked: "+err.Error(), grace, contact)
				// Back off so a contended variant does not hot-loop claims.
				sleep(ctx, lockedBackoff)
				return
			}
			slog.ErrorContext(ctx, "Could not acquire output lock", "path", job.OutputPath, "error", err)
			reportFail(ctx, client, job.ID, "output lock: "+err.Error(), grace, contact)
			return
		}
		stopLock := watchOutputLock(jobCtx, outLock, cancel, &stopped)
		defer func() {
			stopLock()
			outLock.Release(ctx)
		}()
	}

	src, err := transcoder.ProbeSource(jobCtx, job.SourcePath)
	if err != nil {
		if jobCtx.Err() != nil {
			finishStopped(ctx, client, job.ID, "", &stopped, grace, contact)
			return
		}
		reportFail(ctx, client, job.ID, err.Error(), grace, contact)
		return
	}
	if !transcode.FilenameAlphaAgrees(job.OutputPath, job.PreserveAlpha) {
		reportFail(ctx, client, job.ID, "output filename does not match preserve_alpha", grace, contact)
		return
	}
	key := transcode.DeviceKey(job.Target, job.Level)
	target, ok := transcode.TargetForDevice(key)
	if !ok {
		reportFail(ctx, client, job.ID, "unknown transcode target "+key, grace, contact)
		return
	}
	plan := target.Plan(src, job.SceneID)
	// XBVR decided alpha (ignore-alpha included) and sent it on the job.
	// The filename was built with the same helper, and already agreed.
	plan.PreserveAlpha = job.PreserveAlpha

	tmp := job.OutputPath + ".tmp"
	err = transcoder.ExecuteTranscode(jobCtx, src, job.SceneID, plan, tmp, scaler, func(outSec float64, speed string) {
		prog.note(outSec, src.VideoDuration, speed)
	})
	if jobCtx.Err() != nil {
		finishStopped(ctx, client, job.ID, tmp, &stopped, grace, contact)
		return
	}
	if err != nil {
		os.Remove(tmp)
		if errors.Is(err, transcoder.ErrSkipped) {
			reportFail(ctx, client, job.ID, "skipped: "+err.Error(), grace, contact)
			return
		}
		reportFail(ctx, client, job.ID, err.Error(), grace, contact)
		return
	}
	if err := os.Rename(tmp, job.OutputPath); err != nil {
		os.Remove(tmp)
		reportFail(ctx, client, job.ID, err.Error(), grace, contact)
		return
	}
	cancelled, err := completeWithRetry(jobCtx, client, job.ID, dirs.ToXBVR(job.OutputPath), grace, contact)
	if cancelled || errors.Is(err, errCancel) || errors.Is(err, errUnknownJob) {
		os.Remove(job.OutputPath)
		return
	}
	if errors.Is(err, errNotOwner) {
		return
	}
	if jobCtx.Err() != nil {
		// watchCancel stopped the job while the completion was retrying.
		switch stopped.Load() {
		case stopUser:
			os.Remove(job.OutputPath)
			reportFail(ctx, client, job.ID, "cancelled", grace, contact)
		case stopGone, stopNotOwner:
			os.Remove(job.OutputPath)
		default:
			// stopLockLost: another worker owns the output now; leave the file
			// alone. stopUnreachable: the encode finished; leave the output on
			// disk so it can still be registered instead of destroying it.
		}
		return
	}
	if err != nil {
		slog.ErrorContext(ctx, "Complete failed", "id", job.ID, "error", err)
		reportFail(ctx, client, job.ID, err.Error(), grace, contact)
	}
}

func runPreview(ctx context.Context, client *apiClient, dirs transcoder.DirectoryMap, job transcode.Job, grace time.Duration) {
	ctx, span := XBVRTrace.Start(ctx, "main.runPreview")
	defer span.End()
	contact := newContactTracker()
	if job.Preview == nil {
		reportFail(ctx, client, job.ID, "preview recipe missing", grace, contact)
		return
	}
	p := job.Preview
	jobCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	prog := &progressState{
		kind:            "preview",
		sceneID:         job.SceneID,
		previewFilename: p.Filename,
	}
	var stopped atomic.Int32
	stopWatch := watchCancel(jobCtx, client, job.ID, prog, cancel, &stopped, grace, contact)
	defer stopWatch()

	xbvrSource := job.SourcePath
	job.SourcePath = dirs.ToLocal(job.SourcePath)
	transcoder.WarnIfMissing(ctx, "source file", job.SourcePath, xbvrSource)

	tmp, err := os.CreateTemp("", "xbvr-preview-*.mp4")
	if err != nil {
		reportFail(ctx, client, job.ID, err.Error(), grace, contact)
		return
	}
	dest := tmp.Name()
	tmp.Close()
	defer os.Remove(dest)

	err = transcoder.RenderPreview(jobCtx, job.SourcePath, dest, job.Projection, p.StartTime, p.SnippetLength, p.SnippetAmount, p.Resolution, p.ExtraSnippet, nil)
	if jobCtx.Err() != nil {
		finishStopped(ctx, client, job.ID, "", &stopped, grace, contact)
		return
	}
	if err != nil {
		reportFail(ctx, client, job.ID, err.Error(), grace, contact)
		return
	}
	for {
		if jobCtx.Err() != nil {
			finishStopped(ctx, client, job.ID, "", &stopped, grace, contact)
			return
		}
		_, err := client.uploadPreview(ctx, job.ID, job, dest)
		if err == nil {
			contact.mark()
			return
		}
		if errors.Is(err, errCancel) || errors.Is(err, errUnknownJob) || errors.Is(err, errNotOwner) || errors.Is(err, errPreviewStored) {
			return
		}
		if !errors.Is(err, errServer) && !errors.Is(err, errTransient) {
			slog.ErrorContext(ctx, "Preview upload failed", "id", job.ID, "error", err)
			reportFail(ctx, client, job.ID, err.Error(), grace, contact)
			return
		}
		if contact.since() > grace {
			slog.ErrorContext(ctx, "Preview upload failed; XBVR unreachable past grace", "id", job.ID, "error", err)
			return
		}
		slog.WarnContext(ctx, "Preview upload rejected, retrying", "id", job.ID, "error", err)
		select {
		case <-jobCtx.Done():
			finishStopped(ctx, client, job.ID, "", &stopped, grace, contact)
			return
		case <-time.After(retryInterval):
		}
	}
}

const (
	stopUser        int32 = 1
	stopGone        int32 = 2
	stopNotOwner    int32 = 3
	stopUnreachable int32 = 4
	stopLockLost    int32 = 5
	stopStored      int32 = 6
)

// setStop records the first stop reason; a later watcher cannot overwrite it.
func setStop(stopped *atomic.Int32, reason int32) {
	stopped.CompareAndSwap(0, reason)
}

// finishStopped runs after progress said this job should end. A user stop
// deletes the temp file and tells XBVR. An unknown id deletes the temp file
// because nothing will register it. Another client's lease is left untouched.
// An unreachable API also discards the temp file (its lease will expire) but
// does not attempt a failure report. A lost output lock leaves the temp file
// alone — another worker owns the path now.
func finishStopped(ctx context.Context, client *apiClient, id, tmp string, stopped *atomic.Int32, grace time.Duration, contact *contactTracker) {
	ctx, span := XBVRTrace.Start(ctx, "main.finishStopped")
	defer span.End()
	switch stopped.Load() {
	case stopNotOwner, stopLockLost:
		return
	case stopGone, stopUnreachable, stopStored:
		if tmp != "" {
			os.Remove(tmp)
		}
		return
	default:
		if tmp != "" {
			os.Remove(tmp)
		}
		reportFail(ctx, client, id, "cancelled", grace, contact)
	}
}

// reportFail delivers a job failure to XBVR, retrying transport/5xx errors
// until the API has been unreachable past grace. A 404/403 means there is
// nothing left to report. Errors are logged, never fatal.
func reportFail(ctx context.Context, client *apiClient, id, msg string, grace time.Duration, contact *contactTracker) {
	var lastWarn time.Time
	for {
		err := client.fail(ctx, id, msg)
		if err == nil {
			contact.mark()
			return
		}
		if errors.Is(err, errUnknownJob) || errors.Is(err, errNotOwner) {
			return
		}
		if contact.since() > grace {
			slog.WarnContext(ctx, "Giving up reporting transcode failure", "id", id, "error", err)
			return
		}
		if lastWarn.IsZero() || time.Since(lastWarn) >= failWarnInterval {
			slog.WarnContext(ctx, "Fail report failed, retrying", "id", id, "error", err)
			lastWarn = time.Now()
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(retryInterval):
		}
	}
}

// completeWithRetry registers the finished output, retrying transport/5xx
// errors until the API has been unreachable past grace. A 404/403 is
// authoritative and returned immediately. The caller still holds the output
// lock while this runs; watchCancel keeps posting progress so a restarted
// server re-adopts the lease.
func completeWithRetry(ctx context.Context, client *apiClient, id, outputPath string, grace time.Duration, contact *contactTracker) (bool, error) {
	var lastWarn time.Time
	for {
		cancelled, err := client.complete(ctx, id, outputPath)
		if err == nil {
			contact.mark()
			return cancelled, nil
		}
		if errors.Is(err, errCancel) || errors.Is(err, errUnknownJob) || errors.Is(err, errNotOwner) {
			return false, err
		}
		if contact.since() > grace {
			return false, err
		}
		if lastWarn.IsZero() || time.Since(lastWarn) >= failWarnInterval {
			slog.WarnContext(ctx, "Complete failed, retrying", "id", id, "error", err)
			lastWarn = time.Now()
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-time.After(retryInterval):
		}
	}
}

// watchCancel posts progress immediately and every 15s. cancel is set when
// the user stopped the job, when the id is unknown or owned by someone else,
// or when XBVR has been unreachable past the grace window. The reason is
// recorded for the caller.
func watchCancel(ctx context.Context, client *apiClient, id string, prog *progressState, cancel context.CancelFunc, stopped *atomic.Int32, grace time.Duration, contact *contactTracker) func() {
	_, span := XBVRTrace.Start(ctx, "main.watchCancel")
	defer span.End()
	done := make(chan struct{})
	go func() {
		var lastWarn time.Time
		post := func() {
			cancelled, err := client.progress(ctx, id, prog)
			switch {
			case errors.Is(err, errUnknownJob):
				setStop(stopped, stopGone)
				cancel()
				return
			case errors.Is(err, errPreviewStored):
				setStop(stopped, stopStored)
				cancel()
				return
			case errors.Is(err, errNotOwner):
				setStop(stopped, stopNotOwner)
				cancel()
				return
			case err != nil:
				// Transport error or 5xx: XBVR may be restarting or briefly
				// unreachable. Keep ffmpeg running until the outage exceeds
				// the grace window.
				if contact.since() > grace {
					slog.ErrorContext(ctx, "XBVR unreachable past grace; abandoning job",
						"id", id, "grace", grace.String(), "error", err)
					setStop(stopped, stopUnreachable)
					cancel()
					return
				}
				if lastWarn.IsZero() || time.Since(lastWarn) >= failWarnInterval {
					slog.WarnContext(ctx, "Progress post failed, continuing while within grace",
						"id", id, "grace", grace.String(), "error", err)
					lastWarn = time.Now()
				}
				return
			case cancelled:
				setStop(stopped, stopUser)
				cancel()
			default:
				lastWarn = time.Time{}
				contact.mark()
			}
		}
		post()
		ticker := time.NewTicker(progressInterval)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case <-ticker.C:
				post()
			}
		}
	}()
	return func() { close(done) }
}

// watchOutputLock keeps the output lock heartbeat fresh. A takeover by another
// worker stops this job instead of letting two encodes race.
func watchOutputLock(ctx context.Context, lock *transcoder.OutputLock, cancel context.CancelFunc, stopped *atomic.Int32) func() {
	_, span := XBVRTrace.Start(ctx, "main.watchOutputLock")
	defer span.End()
	done := make(chan struct{})
	go func() {
		ticker := time.NewTicker(transcoder.OutputLockRefreshInterval)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := lock.Refresh(ctx); err != nil {
					if errors.Is(err, transcoder.ErrOutputLockLost) {
						slog.ErrorContext(ctx, "Transcode output lock lost; stopping job",
							"path", lock.Path(), "error", err)
						setStop(stopped, stopLockLost)
						cancel()
						return
					}
					slog.WarnContext(ctx, "Output lock refresh failed", "path", lock.Path(), "error", err)
				}
			}
		}
	}()
	return func() { close(done) }
}

func ffmpegVersion(ctx context.Context, path string) string {
	ctx, span := XBVRTrace.Start(ctx, "main.ffmpegVersion")
	defer span.End()
	out, err := exec.CommandContext(ctx, path, "-version").Output()
	if err != nil {
		return ""
	}
	line, _, _ := strings.Cut(string(out), "\n")
	return strings.TrimSpace(line)
}

func sleep(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}
