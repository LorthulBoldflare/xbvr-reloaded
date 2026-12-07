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
//	XBVR_TRANSCODER_SCALER      swscale flags name: bilinear, bicubic, lanczos (default lanczos)
//	XBVR_TRANSCODER_CLIENT_ID   name reported to XBVR (default hostname)
//	-directory <dir on xbvr>=<dir on transcoder>
//	    Rewrite payload paths under the XBVR directory to the transcoder
//	    directory, and rewrite paths reported back the other way. Repeat the
//	    flag for each mount. Either side may be a Windows path.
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

func main() {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var dirs transcoder.DirectoryMap
	flag.Var(&dirs, "directory", "map <dir on xbvr>=<dir on transcoder> (repeatable; Windows paths allowed on either side)")
	flag.Parse()

	base := strings.TrimRight(os.Getenv("XBVR_URL"), "/")
	token := os.Getenv("XBVR_TRANSCODER_TOKEN")
	if base == "" || token == "" {
		slog.ErrorContext(ctx, "XBVR_URL and XBVR_TRANSCODER_TOKEN are required")
		FatalExit(ctx, 1)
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
	ffmpegVer := ffmpegVersion(ctx, ffmpegPath)
	client := &apiClient{base: base, token: token, clientID: clientID, version: version.Version, ffmpegPath: ffmpegPath, ffmpegVersion: ffmpegVer}

	slog.InfoContext(ctx, "Transcoder starting",
		"version", version.Version, "commit", version.Commit, "branch", version.Branch, "build_date", version.Date,
		"xbvr", base, "client", clientID, "concurrency", n, "scaler", scaler, "ffmpeg", ffmpegPath, "ffmpeg_version", ffmpegVer, "directories", dirs.String())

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
			runWorker(ctx, client, scaler, dirs)
		}()
	}
	wg.Wait()
	FatalExit(ctx, 0)
}

func runWorker(ctx context.Context, client *apiClient, scaler string, dirs transcoder.DirectoryMap) {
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
			runTranscode(ctx, client, scaler, dirs, job)
		case "preview":
			runPreview(ctx, client, dirs, job)
		default:
			slog.WarnContext(ctx, "Unknown job kind", "kind", job.Kind, "id", job.ID)
			client.fail(ctx, job.ID, "unknown job kind")
		}
	}
}

func runTranscode(ctx context.Context, client *apiClient, scaler string, dirs transcoder.DirectoryMap, job transcode.Job) {
	ctx, span := XBVRTrace.Start(ctx, "main.runTranscode")
	defer span.End()
	jobCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	prog := &progressState{}
	var stopped atomic.Int32
	stopWatch := watchCancel(jobCtx, client, job.ID, prog, cancel, &stopped)
	defer stopWatch()

	xbvrSource, xbvrOutput := job.SourcePath, job.OutputPath
	job.SourcePath = dirs.ToLocal(job.SourcePath)
	job.OutputPath = dirs.ToLocal(job.OutputPath)
	transcoder.WarnIfMissing(ctx, "source file", job.SourcePath, xbvrSource)
	if job.OutputPath != "" {
		transcoder.WarnIfMissing(ctx, "output directory", transcoder.Parent(job.OutputPath), transcoder.Parent(xbvrOutput))
	}

	src, err := transcoder.ProbeSource(jobCtx, job.SourcePath)
	if err != nil {
		if jobCtx.Err() != nil {
			finishStopped(ctx, client, job.ID, "", &stopped)
			return
		}
		client.fail(ctx, job.ID, err.Error())
		return
	}
	if !transcode.FilenameAlphaAgrees(job.OutputPath, job.PreserveAlpha) {
		client.fail(ctx, job.ID, "output filename does not match preserve_alpha")
		return
	}
	key := transcode.DeviceKey(job.Target, job.Level)
	target, ok := transcode.TargetForDevice(key)
	if !ok {
		client.fail(ctx, job.ID, "unknown transcode target "+key)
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
		finishStopped(ctx, client, job.ID, tmp, &stopped)
		return
	}
	if err != nil {
		os.Remove(tmp)
		if errors.Is(err, transcoder.ErrSkipped) {
			client.fail(ctx, job.ID, "skipped: "+err.Error())
			return
		}
		client.fail(ctx, job.ID, err.Error())
		return
	}
	if err := os.Rename(tmp, job.OutputPath); err != nil {
		os.Remove(tmp)
		client.fail(ctx, job.ID, err.Error())
		return
	}
	cancelled, err := client.complete(ctx, job.ID, dirs.ToXBVR(job.OutputPath))
	if cancelled || errors.Is(err, errCancel) || errors.Is(err, errUnknownJob) {
		os.Remove(job.OutputPath)
		return
	}
	if errors.Is(err, errNotOwner) {
		return
	}
	if err != nil {
		slog.ErrorContext(ctx, "Complete failed", "id", job.ID, "error", err)
		client.fail(ctx, job.ID, err.Error())
	}
}

func runPreview(ctx context.Context, client *apiClient, dirs transcoder.DirectoryMap, job transcode.Job) {
	ctx, span := XBVRTrace.Start(ctx, "main.runPreview")
	defer span.End()
	if job.Preview == nil {
		client.fail(ctx, job.ID, "preview recipe missing")
		return
	}
	jobCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	var stopped atomic.Int32
	stopWatch := watchCancel(jobCtx, client, job.ID, nil, cancel, &stopped)
	defer stopWatch()

	xbvrSource := job.SourcePath
	job.SourcePath = dirs.ToLocal(job.SourcePath)
	transcoder.WarnIfMissing(ctx, "source file", job.SourcePath, xbvrSource)

	tmp, err := os.CreateTemp("", "xbvr-preview-*.mp4")
	if err != nil {
		client.fail(ctx, job.ID, err.Error())
		return
	}
	dest := tmp.Name()
	tmp.Close()
	defer os.Remove(dest)

	p := job.Preview
	err = transcoder.RenderPreview(jobCtx, job.SourcePath, dest, job.Projection, p.StartTime, p.SnippetLength, p.SnippetAmount, p.Resolution, p.ExtraSnippet, nil)
	if jobCtx.Err() != nil {
		finishStopped(ctx, client, job.ID, "", &stopped)
		return
	}
	if err != nil {
		client.fail(ctx, job.ID, err.Error())
		return
	}
	for {
		if jobCtx.Err() != nil {
			finishStopped(ctx, client, job.ID, "", &stopped)
			return
		}
		_, err := client.uploadPreview(ctx, job.ID, dest)
		if err == nil {
			return
		}
		if errors.Is(err, errCancel) || errors.Is(err, errUnknownJob) || errors.Is(err, errNotOwner) {
			return
		}
		if !errors.Is(err, errServer) {
			slog.ErrorContext(ctx, "Preview upload failed", "id", job.ID, "error", err)
			client.fail(ctx, job.ID, err.Error())
			return
		}
		slog.WarnContext(ctx, "Preview upload rejected, retrying", "id", job.ID, "error", err)
		select {
		case <-jobCtx.Done():
			finishStopped(ctx, client, job.ID, "", &stopped)
			return
		case <-time.After(2 * time.Second):
		}
	}
}

const (
	stopUser     int32 = 1
	stopGone     int32 = 2
	stopNotOwner int32 = 3
)

// finishStopped runs after progress said this job should end. A user stop
// deletes the temp file and tells XBVR. An unknown id deletes the temp file
// because nothing will register it. Another client's lease is left untouched.
func finishStopped(ctx context.Context, client *apiClient, id, tmp string, stopped *atomic.Int32) {
	ctx, span := XBVRTrace.Start(ctx, "main.finishStopped")
	defer span.End()
	switch stopped.Load() {
	case stopNotOwner:
		return
	case stopGone:
		if tmp != "" {
			os.Remove(tmp)
		}
		return
	default:
		if tmp != "" {
			os.Remove(tmp)
		}
		client.fail(ctx, id, "cancelled")
	}
}

// watchCancel posts progress immediately and every 15s. cancel is set only
// when the user stopped the job. An unknown id or a lease owned by someone
// else also stops ffmpeg, and the reason is recorded for the caller.
func watchCancel(ctx context.Context, client *apiClient, id string, prog *progressState, cancel context.CancelFunc, stopped *atomic.Int32) func() {
	_, span := XBVRTrace.Start(ctx, "main.watchCancel")
	defer span.End()
	done := make(chan struct{})
	go func() {
		post := func() {
			cancelled, err := client.progress(ctx, id, prog)
			switch {
			case errors.Is(err, errUnknownJob):
				stopped.Store(stopGone)
				cancel()
				return
			case errors.Is(err, errNotOwner):
				stopped.Store(stopNotOwner)
				cancel()
				return
			case err != nil:
				slog.WarnContext(ctx, "Progress post failed", "id", id, "error", err)
				return
			case cancelled:
				stopped.Store(stopUser)
				cancel()
			}
		}
		post()
		ticker := time.NewTicker(15 * time.Second)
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
