package transcoder

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func testLockSelf(host string) outputLockInfo {
	now := time.Now().UTC()
	return outputLockInfo{
		Hostname: host,
		PID:      12345,
		ClientID: "c",
		JobID:    "j",
		Nonce:    newLockNonce(),
		Started:  now,
		Updated:  now,
	}
}

func writeTestLock(t *testing.T, path string, info outputLockInfo, mtime *time.Time) {
	t.Helper()
	data, err := json.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	if mtime != nil {
		if err := os.Chtimes(path, *mtime, *mtime); err != nil {
			t.Fatal(err)
		}
	}
}

func deadPid(t *testing.T) int {
	t.Helper()
	cmd := exec.Command("true") //nolint:gosec // constant test command
	if err := cmd.Run(); err != nil {
		t.Skipf("cannot spawn helper process: %v", err)
	}
	pid := cmd.Process.Pid
	if processAlive(pid) {
		t.Skip("helper pid is already reused")
	}
	return pid
}

func TestOutputLockExclusiveCreate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "out.mp4.lock")
	self := testLockSelf("host-a")
	lock, err := acquireOutputLockAt(t.Context(), path, self, OutputLockStaleAfter)
	if err != nil {
		t.Fatalf("first acquire: %v", err)
	}
	defer lock.Release(t.Context())

	other := testLockSelf("host-b")
	if _, err := acquireOutputLockAt(t.Context(), path, other, OutputLockStaleAfter); !errors.Is(err, ErrOutputLocked) {
		t.Fatalf("second acquire should be locked, err=%v", err)
	}
}

func TestOutputLockConcurrentAcquireExactlyOne(t *testing.T) {
	path := filepath.Join(t.TempDir(), "out.mp4.lock")
	const n = 10
	start := make(chan struct{})
	var wins atomic.Int32
	var wg sync.WaitGroup
	locks := make(chan *OutputLock, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			self := testLockSelf("host-" + string(rune('a'+i)))
			if lock, err := acquireOutputLockAt(t.Context(), path, self, OutputLockStaleAfter); err == nil {
				wins.Add(1)
				locks <- lock
			}
		}(i)
	}
	close(start)
	wg.Wait()
	close(locks)
	for lock := range locks {
		lock.Release(t.Context())
	}
	if wins.Load() != 1 {
		t.Fatalf("exclusive create must have exactly one winner, got %d", wins.Load())
	}
}

func TestOutputLockStaleForeignTakenOver(t *testing.T) {
	path := filepath.Join(t.TempDir(), "out.mp4.lock")
	stale := time.Now().UTC().Add(-5 * time.Minute)
	writeTestLock(t, path, outputLockInfo{
		Hostname: "foreign", PID: 999, Nonce: "old-nonce", Updated: stale, Started: stale,
	}, nil)

	self := testLockSelf("host-a")
	lock, err := acquireOutputLockAt(t.Context(), path, self, time.Minute)
	if err != nil {
		t.Fatalf("stale foreign lock should be taken over: %v", err)
	}
	defer lock.Release(t.Context())
	cur, ok, _ := readOutputLock(path)
	if !ok || cur.Nonce != self.Nonce || cur.Hostname != "host-a" {
		t.Fatalf("lock not replaced with ours: %+v ok=%v", cur, ok)
	}
}

func TestOutputLockFreshForeignLeftAlone(t *testing.T) {
	path := filepath.Join(t.TempDir(), "out.mp4.lock")
	fresh := time.Now().UTC()
	writeTestLock(t, path, outputLockInfo{
		Hostname: "foreign", PID: 999, Nonce: "old-nonce", Updated: fresh, Started: fresh,
	}, nil)
	if _, err := acquireOutputLockAt(t.Context(), path, testLockSelf("host-a"), time.Minute); !errors.Is(err, ErrOutputLocked) {
		t.Fatalf("fresh foreign lock must be respected, err=%v", err)
	}
}

func TestOutputLockFutureTimestampNotStolen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "out.mp4.lock")
	future := time.Now().UTC().Add(time.Hour)
	writeTestLock(t, path, outputLockInfo{
		Hostname: "foreign", PID: 999, Nonce: "old-nonce", Updated: future, Started: future,
	}, nil)
	if _, err := acquireOutputLockAt(t.Context(), path, testLockSelf("host-a"), time.Minute); !errors.Is(err, ErrOutputLocked) {
		t.Fatalf("future-dated lock must be treated as fresh, err=%v", err)
	}
}

func TestOutputLockSameHostDeadPidTakenOverImmediately(t *testing.T) {
	path := filepath.Join(t.TempDir(), "out.mp4.lock")
	now := time.Now().UTC()
	writeTestLock(t, path, outputLockInfo{
		Hostname: "host-a", PID: deadPid(t), Nonce: "dead-nonce", Updated: now, Started: now,
	}, nil)
	self := testLockSelf("host-a")
	self.PID = os.Getpid()
	lock, err := acquireOutputLockAt(t.Context(), path, self, time.Hour)
	if err != nil {
		t.Fatalf("same-host dead pid should be taken over: %v", err)
	}
	defer lock.Release(t.Context())
	cur, _, _ := readOutputLock(path)
	if cur.Nonce != self.Nonce {
		t.Fatalf("lock not replaced: %+v", cur)
	}
}

func TestOutputLockSameHostLivePidLeftAlone(t *testing.T) {
	path := filepath.Join(t.TempDir(), "out.mp4.lock")
	now := time.Now().UTC()
	self := testLockSelf("host-a")
	self.PID = os.Getpid()
	writeTestLock(t, path, outputLockInfo{
		Hostname: "host-a", PID: os.Getpid(), Nonce: "live-nonce", Updated: now, Started: now,
	}, nil)
	if _, err := acquireOutputLockAt(t.Context(), path, self, time.Hour); !errors.Is(err, ErrOutputLocked) {
		t.Fatalf("same-host live pid must be respected, err=%v", err)
	}
}

func TestOutputLockStaleTimestampBeatsRecycledPid(t *testing.T) {
	path := filepath.Join(t.TempDir(), "out.mp4.lock")
	old := time.Now().UTC().Add(-5 * time.Minute)
	self := testLockSelf("host-a")
	self.PID = os.Getpid()
	writeTestLock(t, path, outputLockInfo{
		Hostname: "host-a", PID: os.Getpid(), Nonce: "recycled-nonce", Updated: old, Started: old,
	}, nil)
	lock, err := acquireOutputLockAt(t.Context(), path, self, time.Minute)
	if err != nil {
		t.Fatalf("stale timestamp must recover even from a live pid: %v", err)
	}
	lock.Release(t.Context())
}

func TestOutputLockCorruptHandling(t *testing.T) {
	t.Run("fresh corrupt is left alone", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "out.mp4.lock")
		if err := os.WriteFile(path, []byte("{not json"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := acquireOutputLockAt(t.Context(), path, testLockSelf("host-a"), time.Minute); !errors.Is(err, ErrOutputLocked) {
			t.Fatalf("fresh corrupt lock should be respected, err=%v", err)
		}
	})
	t.Run("old corrupt is taken over", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "out.mp4.lock")
		if err := os.WriteFile(path, []byte("{not json"), 0o644); err != nil {
			t.Fatal(err)
		}
		old := time.Now().Add(-time.Minute)
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
		lock, err := acquireOutputLockAt(t.Context(), path, testLockSelf("host-a"), time.Minute)
		if err != nil {
			t.Fatalf("old corrupt lock should be taken over: %v", err)
		}
		lock.Release(t.Context())
	})
}

func TestOutputLockRefreshAndReleaseOwnership(t *testing.T) {
	path := filepath.Join(t.TempDir(), "out.mp4.lock")
	self := testLockSelf("host-a")
	lock, err := acquireOutputLockAt(t.Context(), path, self, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	before, ok, _ := readOutputLock(path)
	if !ok {
		t.Fatal("lock missing")
	}
	time.Sleep(5 * time.Millisecond)
	if err := lock.Refresh(t.Context()); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	after, ok, _ := readOutputLock(path)
	if !ok || !after.Updated.After(before.Updated) {
		t.Fatalf("refresh did not advance timestamp: before=%v after=%v", before.Updated, after.Updated)
	}

	// Another worker takes the lock over (simulate via stale takeover).
	other := testLockSelf("host-b")
	takeover, err := acquireOutputLockAt(t.Context(), path, other, time.Nanosecond)
	if err != nil {
		t.Fatalf("takeover: %v", err)
	}
	if err := lock.Refresh(t.Context()); !errors.Is(err, ErrOutputLockLost) {
		t.Fatalf("refresh should report lost lock, err=%v", err)
	}
	lock.Release(t.Context())
	cur, ok, _ := readOutputLock(path)
	if !ok || cur.Nonce != other.Nonce {
		t.Fatalf("stale owner release must not remove the new lock: %+v ok=%v", cur, ok)
	}
	takeover.Release(t.Context())
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("release should remove the lock, stat err=%v", err)
	}
}
