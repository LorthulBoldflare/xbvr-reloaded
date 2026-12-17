package transcoder

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	. "github.com/xbapps/xbvr/pkg/otel"
)

const (
	// OutputLockRefreshInterval is how often a live worker rewrites its lock
	// heartbeat. It keeps working through an XBVR outage (it is the shared
	// filesystem, not the API).
	OutputLockRefreshInterval = 15 * time.Second
	// OutputLockStaleAfter is how old a lock heartbeat may be before another
	// worker may take it over: eight refresh intervals, so ordinary scheduling
	// jitter never looks stale. This is the universal backstop: a crashed
	// foreign host (whose pid cannot be checked) is reclaimed after this
	// window, and so is a recycled pid that looks alive.
	OutputLockStaleAfter = 2 * time.Minute
	// corruptLockGrace: a lock file that exists but does not parse may have
	// been caught between create and write by its creator. Only treat it as
	// stale once its mtime is older than this.
	corruptLockGrace = 10 * time.Second
)

var (
	// ErrOutputLocked means another live worker owns the output.
	ErrOutputLocked = errors.New("output is locked by another worker")
	// ErrOutputLockLost means a lock we held was replaced by another worker.
	ErrOutputLockLost = errors.New("output lock was taken over by another worker")
)

type outputLockInfo struct {
	Hostname string    `json:"hostname"`
	PID      int       `json:"pid"`
	ClientID string    `json:"client_id,omitempty"`
	JobID    string    `json:"job_id,omitempty"`
	Nonce    string    `json:"nonce"`
	Started  time.Time `json:"started"`
	Updated  time.Time `json:"updated"`
}

// OutputLock is an advisory cross-host lock on one transcode output path,
// stored as a JSON sidecar next to the output (<output>.lock). It protects
// against two workers encoding the same variant on a shared filesystem when
// the server has assigned it twice (lease expiry + requeue, a server restart,
// or two servers on the same library). The server-side claim mutex already
// makes double assignment nearly impossible; this closes the remaining gap.
type OutputLock struct {
	mu   sync.Mutex
	path string
	info outputLockInfo
}

// AcquireOutputLock takes the advisory lock for outputPath. It returns
// ErrOutputLocked (wrapped) when a live foreign worker, or a live process on
// this host, owns the lock; a stale lock (old heartbeat, or same-host dead pid)
// is taken over. The lock is created with O_EXCL (NFSv3 exclusive create works
// even with the nolock mount option, where flock would silently do nothing).
func AcquireOutputLock(ctx context.Context, outputPath, clientID, jobID string) (*OutputLock, error) {
	ctx, span := XBVRTrace.Start(ctx, "transcoder.AcquireOutputLock")
	defer span.End()
	host, _ := os.Hostname()
	now := time.Now().UTC()
	info := outputLockInfo{
		Hostname: host,
		PID:      os.Getpid(),
		ClientID: clientID,
		JobID:    jobID,
		Nonce:    newLockNonce(),
		Started:  now,
		Updated:  now,
	}
	return acquireOutputLockAt(ctx, outputPath+".lock", info, OutputLockStaleAfter)
}

// acquireOutputLockAt is AcquireOutputLock with the self identity and stale
// window injectable for tests.
func acquireOutputLockAt(ctx context.Context, path string, self outputLockInfo, staleAfter time.Duration) (*OutputLock, error) {
	ctx, span := XBVRTrace.Start(ctx, "transcoder.acquireOutputLockAt")
	defer span.End()
	if staleAfter <= 0 {
		staleAfter = OutputLockStaleAfter
	}
	data, err := json.Marshal(self)
	if err != nil {
		return nil, err
	}

	// Fast path: exclusive create.
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err == nil {
		if _, werr := f.Write(data); werr != nil {
			f.Close()
			os.Remove(path)
			return nil, werr
		}
		if cerr := f.Close(); cerr != nil {
			os.Remove(path)
			return nil, cerr
		}
		return &OutputLock{path: path, info: self}, nil
	}
	if !errors.Is(err, fs.ErrExist) {
		return nil, err
	}

	existing, ok, mtime := readOutputLock(path)
	now := time.Now()
	takeover := false
	switch {
	case !ok:
		// Unparseable: a fresh mtime could be a creator mid-write.
		takeover = now.Sub(mtime) > corruptLockGrace
		if !takeover {
			return nil, fmt.Errorf("%w: unreadable lock at %s", ErrOutputLocked, path)
		}
	case existing.Updated.IsZero() || now.Sub(existing.Updated) > staleAfter:
		// Includes crashed foreign hosts and pid reuse; a future-dated
		// timestamp yields a negative age and is treated as fresh.
		takeover = true
	case existing.Hostname == self.Hostname && existing.Hostname != "" && !processAlive(existing.PID):
		// Same host, dead pid: reclaim immediately instead of waiting for the
		// stale window.
		takeover = true
	default:
		return nil, fmt.Errorf("%w by %s (pid %d)", ErrOutputLocked, existing.Hostname, existing.PID)
	}
	if !takeover {
		return nil, fmt.Errorf("%w by %s (pid %d)", ErrOutputLocked, existing.Hostname, existing.PID)
	}

	// Take over atomically: write a temp file in the same directory and
	// rename over the stale lock, then re-read to confirm we won the race.
	if err := writeOutputLockAtomic(path, self); err != nil {
		return nil, err
	}
	cur, ok, _ := readOutputLock(path)
	if !ok || cur.Nonce != self.Nonce {
		return nil, fmt.Errorf("%w: lost takeover race for %s", ErrOutputLocked, path)
	}
	slog.WarnContext(ctx, "Took over stale transcode output lock",
		"path", path, "previous_host", existing.Hostname, "previous_pid", existing.PID, "previous_updated", existing.Updated)
	return &OutputLock{path: path, info: self}, nil
}

// Refresh updates the lock heartbeat. It fails with ErrOutputLockLost if
// another worker replaced the lock.
func (l *OutputLock) Refresh(ctx context.Context) error {
	ctx, span := XBVRTrace.Start(ctx, "transcoder.OutputLock.Refresh")
	defer span.End()
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	cur, ok, _ := readOutputLock(l.path)
	if !ok || cur.Nonce != l.info.Nonce {
		return ErrOutputLockLost
	}
	l.info.Updated = time.Now().UTC()
	if err := writeOutputLockAtomic(l.path, l.info); err != nil {
		return err
	}
	after, ok, _ := readOutputLock(l.path)
	if !ok || after.Nonce != l.info.Nonce {
		return ErrOutputLockLost
	}
	return nil
}

// Release removes the lock if it still holds our nonce. A lock that another
// worker took over is left alone.
func (l *OutputLock) Release(ctx context.Context) {
	ctx, span := XBVRTrace.Start(ctx, "transcoder.OutputLock.Release")
	defer span.End()
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	cur, ok, _ := readOutputLock(l.path)
	if !ok || cur.Nonce != l.info.Nonce {
		return
	}
	if err := os.Remove(l.path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		slog.WarnContext(ctx, "Failed to remove transcode output lock", "path", l.path, "error", err)
	}
}

// Path returns the lock file path (empty for a nil lock).
func (l *OutputLock) Path() string {
	if l == nil {
		return ""
	}
	return l.path
}

func readOutputLock(path string) (outputLockInfo, bool, time.Time) {
	st, err := os.Stat(path)
	if err != nil {
		return outputLockInfo{}, false, time.Time{}
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return outputLockInfo{}, false, st.ModTime()
	}
	var info outputLockInfo
	if err := json.Unmarshal(b, &info); err != nil {
		return outputLockInfo{}, false, st.ModTime()
	}
	return info, true, st.ModTime()
}

func writeOutputLockAtomic(path string, info outputLockInfo) error {
	data, err := json.Marshal(info)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".xbvr-lock-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := func() {
		if tmpName != "" {
			os.Remove(tmpName)
		}
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Chmod(0o644); err != nil {
		tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		cleanup()
		return err
	}
	tmpName = ""
	return nil
}

func newLockNonce() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%d-%d", os.Getpid(), time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}
