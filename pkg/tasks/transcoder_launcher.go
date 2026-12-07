package tasks

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/xbapps/xbvr/pkg/config"
	. "github.com/xbapps/xbvr/pkg/otel"
	"github.com/xbapps/xbvr/pkg/transcoder"
)

const (
	localTranscoderClientID = "xbvr-local"
	// localTranscoderStartupGrace is how long a freshly spawned child may take
	// to appear in ListConnectedWorkers before we treat it as stale.
	localTranscoderStartupGrace = 45 * time.Second
	localTranscoderTick         = 5 * time.Second
	localTranscoderMinBackoff   = 5 * time.Second
	localTranscoderMaxBackoff   = time.Minute
)

var localTranscoder = struct {
	sync.Mutex
	cmd       *exec.Cmd
	spawnedAt time.Time
	nextTry   time.Time
	backoff   time.Duration
}{backoff: localTranscoderMinBackoff}

// EnsureLocalTranscoder periodically starts a detached xbvr-transcoder when
// AutoLaunch is on and no worker is connected. A live child that never
// claims (missed heartbeats) is killed and restarted. Idle ticks are
// span-free, matching RunWorkSweeper.
func EnsureLocalTranscoder(ctx context.Context) {
	ticker := time.NewTicker(localTranscoderTick)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			ensureLocalTranscoderTick(ctx)
		}
	}
}

func ensureLocalTranscoderTick(ctx context.Context) {
	if !config.Config.Library.Transcoding.AutoLaunch {
		return
	}
	if len(ListConnectedWorkers(ctx)) > 0 {
		return
	}

	localTranscoder.Lock()
	defer localTranscoder.Unlock()

	now := time.Now()
	if now.Before(localTranscoder.nextTry) {
		return
	}

	if childAliveLocked() {
		if now.Sub(localTranscoder.spawnedAt) < localTranscoderStartupGrace {
			return
		}
	}

	ctx, span := XBVRTrace.Start(ctx, "tasks.ensureLocalTranscoderTick")
	defer span.End()

	if childAliveLocked() {
		killLocalTranscoderLocked(ctx)
	}

	if err := spawnLocalTranscoderLocked(ctx); err != nil {
		slog.ErrorContext(ctx, "Failed to launch local transcoder", "error", err)
		localTranscoder.nextTry = now.Add(localTranscoder.backoff)
		localTranscoder.backoff *= 2
		if localTranscoder.backoff > localTranscoderMaxBackoff {
			localTranscoder.backoff = localTranscoderMaxBackoff
		}
		return
	}
	localTranscoder.backoff = localTranscoderMinBackoff
	localTranscoder.nextTry = time.Time{}
}

// KillLocalTranscoder stops the integrated child if XBVR started it. Used
// after token regeneration so the next AutoLaunch tick respawns with the
// new env. No-op when no child is tracked.
func KillLocalTranscoder(ctx context.Context) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.KillLocalTranscoder")
	defer span.End()
	localTranscoder.Lock()
	defer localTranscoder.Unlock()
	killLocalTranscoderLocked(ctx)
}

func killLocalTranscoderLocked(ctx context.Context) {
	if localTranscoder.cmd == nil || localTranscoder.cmd.Process == nil {
		localTranscoder.cmd = nil
		localTranscoder.spawnedAt = time.Time{}
		return
	}
	pid := localTranscoder.cmd.Process.Pid
	slog.InfoContext(ctx, "Killing local transcoder", "pid", pid)
	_ = localTranscoder.cmd.Process.Kill()
	localTranscoder.cmd = nil
	localTranscoder.spawnedAt = time.Time{}
}

func childAliveLocked() bool {
	return localTranscoder.cmd != nil && localTranscoder.cmd.Process != nil
}

func spawnLocalTranscoderLocked(ctx context.Context) error {
	ctx, span := XBVRTrace.Start(ctx, "tasks.spawnLocalTranscoder")
	defer span.End()

	bin, err := resolveLocalTranscoderBinary()
	if err != nil {
		return err
	}
	token := config.TranscoderToken(ctx)
	if token == "" {
		return fmt.Errorf("transcoder token is empty")
	}
	baseURL := fmt.Sprintf("http://127.0.0.1:%d", config.Config.Server.Port)
	concurrency := config.Config.Library.Transcoding.Concurrency
	if concurrency < 1 {
		// Mirrors the transcoder's own default (see cmd/xbvr-transcoder) so a
		// zero-valued or unset config behaves identically to launching the
		// binary by hand.
		concurrency = 1
	}
	scaler := transcoder.NormalizeScaler(config.Config.Library.Transcoding.Scaler)

	cmd := exec.Command(bin)
	applyDetachedProcAttr(cmd)
	cmd.Env = mergeEnv(os.Environ(), map[string]string{
		"XBVR_URL":                    baseURL,
		"XBVR_TRANSCODER_TOKEN":       token,
		"XBVR_TRANSCODER_CLIENT_ID":   localTranscoderClientID,
		"XBVR_TRANSCODER_CONCURRENCY": strconv.Itoa(concurrency),
		"XBVR_TRANSCODER_SCALER":      scaler,
	})
	cmd.Stdout = nil
	cmd.Stderr = nil

	if err := cmd.Start(); err != nil {
		return err
	}
	localTranscoder.cmd = cmd
	localTranscoder.spawnedAt = time.Now()
	slog.InfoContext(ctx, "Launched local transcoder", "pid", cmd.Process.Pid, "bin", bin, "url", baseURL)

	go func(c *exec.Cmd) {
		_ = c.Wait()
		localTranscoder.Lock()
		defer localTranscoder.Unlock()
		if localTranscoder.cmd == c {
			localTranscoder.cmd = nil
			localTranscoder.spawnedAt = time.Time{}
		}
	}(cmd)
	return nil
}

// resolveLocalTranscoderBinary finds xbvr-transcoder next to the running xbvr
// binary (same layout as mise run build → bin/).
func resolveLocalTranscoderBinary() (string, error) {
	dir, err := executableDir()
	if err != nil {
		return "", err
	}
	name := "xbvr-transcoder"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	path := filepath.Join(dir, name)
	if st, err := os.Stat(path); err != nil || st.IsDir() {
		return "", fmt.Errorf("%s not found next to xbvr (looked for %s)", name, path)
	}
	return path, nil
}

// executableDir is the directory of this process. Tests may replace it.
var executableDir = func() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	return filepath.Dir(exe), nil
}

// mergeEnv returns base with keys from overlay set (replacing any prior value).
func mergeEnv(base []string, overlay map[string]string) []string {
	out := make([]string, 0, len(base)+len(overlay))
	seen := make(map[string]struct{}, len(overlay))
	for _, kv := range base {
		key, _, ok := strings.Cut(kv, "=")
		if !ok {
			out = append(out, kv)
			continue
		}
		if _, replace := overlay[key]; replace {
			continue
		}
		out = append(out, kv)
	}
	for k, v := range overlay {
		if _, dup := seen[k]; dup {
			continue
		}
		seen[k] = struct{}{}
		out = append(out, k+"="+v)
	}
	return out
}
