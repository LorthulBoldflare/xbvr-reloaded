package tasks

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/xbapps/xbvr/pkg/config"
)

func TestMergeEnvOverrides(t *testing.T) {
	out := mergeEnv([]string{"FOO=1", "XBVR_URL=old", "BAR=2"}, map[string]string{
		"XBVR_URL": "http://127.0.0.1:9999",
		"NEW":      "x",
	})
	got := map[string]string{}
	for _, kv := range out {
		k, v, ok := splitEnv(kv)
		if !ok {
			continue
		}
		got[k] = v
	}
	if got["FOO"] != "1" || got["BAR"] != "2" {
		t.Fatalf("lost base env: %#v", got)
	}
	if got["XBVR_URL"] != "http://127.0.0.1:9999" {
		t.Fatalf("XBVR_URL = %q", got["XBVR_URL"])
	}
	if got["NEW"] != "x" {
		t.Fatalf("NEW = %q", got["NEW"])
	}
}

func splitEnv(kv string) (string, string, bool) {
	for i := 0; i < len(kv); i++ {
		if kv[i] == '=' {
			return kv[:i], kv[i+1:], true
		}
	}
	return "", "", false
}

func TestResolveLocalTranscoderBinary(t *testing.T) {
	dir := t.TempDir()
	name := "xbvr-transcoder"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	orig := executableDir
	executableDir = func() (string, error) { return dir, nil }
	t.Cleanup(func() { executableDir = orig })

	got, err := resolveLocalTranscoderBinary()
	if err != nil {
		t.Fatal(err)
	}
	if got != path {
		t.Fatalf("got %q want %q", got, path)
	}
}

func TestEnsureLocalTranscoderTickSkipsWhenDisabled(t *testing.T) {
	orig := config.Config.Library.Transcoding.AutoLaunch
	t.Cleanup(func() { config.Config.Library.Transcoding.AutoLaunch = orig })
	config.Config.Library.Transcoding.AutoLaunch = false

	localTranscoder.Lock()
	localTranscoder.cmd = nil
	localTranscoder.Unlock()

	ensureLocalTranscoderTick(context.Background())

	localTranscoder.Lock()
	defer localTranscoder.Unlock()
	if localTranscoder.cmd != nil {
		t.Fatal("spawned while AutoLaunch off")
	}
}

func TestEnsureLocalTranscoderTickSkipsWhenWorkersPresent(t *testing.T) {
	orig := config.Config.Library.Transcoding.AutoLaunch
	t.Cleanup(func() { config.Config.Library.Transcoding.AutoLaunch = orig })
	config.Config.Library.Transcoding.AutoLaunch = true

	noteWorker("remote-1", "abc1234", "ffmpeg", "/bin/ffmpeg", 0)
	t.Cleanup(func() {
		transcoderClients.Lock()
		delete(transcoderClients.byID, "remote-1")
		transcoderClients.Unlock()
	})

	localTranscoder.Lock()
	localTranscoder.cmd = nil
	localTranscoder.Unlock()

	ensureLocalTranscoderTick(context.Background())

	localTranscoder.Lock()
	defer localTranscoder.Unlock()
	if localTranscoder.cmd != nil {
		t.Fatal("spawned while a worker is connected")
	}
}

func TestKillLocalTranscoderClearsChild(t *testing.T) {
	cmd := exec.Command("sleep", "30")
	if runtime.GOOS == "windows" {
		cmd = exec.Command("timeout", "/t", "30", "/nobreak")
	}
	if err := cmd.Start(); err != nil {
		t.Skipf("cannot start sleep process: %v", err)
	}
	localTranscoder.Lock()
	localTranscoder.cmd = cmd
	localTranscoder.spawnedAt = time.Now()
	localTranscoder.Unlock()

	KillLocalTranscoder(context.Background())

	localTranscoder.Lock()
	defer localTranscoder.Unlock()
	if localTranscoder.cmd != nil {
		t.Fatal("child not cleared after kill")
	}
	// Reap to avoid zombies if Kill raced.
	_ = cmd.Wait()
}

func TestEnsureLocalTranscoderKillsStaleChild(t *testing.T) {
	origAuto := config.Config.Library.Transcoding.AutoLaunch
	origToken := config.Config.Security.TranscoderToken
	origPort := config.Config.Server.Port
	t.Cleanup(func() {
		config.Config.Library.Transcoding.AutoLaunch = origAuto
		config.Config.Security.TranscoderToken = origToken
		config.Config.Server.Port = origPort
	})
	config.Config.Library.Transcoding.AutoLaunch = true
	config.Config.Security.TranscoderToken = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	config.Config.Server.Port = 9999

	dir := t.TempDir()
	name := "xbvr-transcoder"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	// A non-executable placeholder makes spawn fail after kill — enough to
	// assert the stale child was cleared without needing a real worker binary.
	binPath := filepath.Join(dir, name)
	if err := os.WriteFile(binPath, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	origDir := executableDir
	executableDir = func() (string, error) { return dir, nil }
	t.Cleanup(func() { executableDir = origDir })

	stale := exec.Command("sleep", "60")
	if runtime.GOOS == "windows" {
		stale = exec.Command("timeout", "/t", "60", "/nobreak")
	}
	if err := stale.Start(); err != nil {
		t.Skipf("cannot start sleep: %v", err)
	}
	t.Cleanup(func() {
		_ = stale.Process.Kill()
		_ = stale.Wait()
	})

	localTranscoder.Lock()
	localTranscoder.cmd = stale
	localTranscoder.spawnedAt = time.Now().Add(-2 * localTranscoderStartupGrace)
	localTranscoder.nextTry = time.Time{}
	localTranscoder.backoff = localTranscoderMinBackoff
	localTranscoder.Unlock()

	ensureLocalTranscoderTick(context.Background())

	localTranscoder.Lock()
	defer localTranscoder.Unlock()
	// Stale handle must be gone (either cleared after failed respawn Wait, or
	// replaced). The original sleep process must not still be our tracked cmd.
	if localTranscoder.cmd == stale {
		t.Fatal("stale child still tracked")
	}
}
