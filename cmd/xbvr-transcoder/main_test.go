package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xbapps/xbvr/pkg/transcode"
	"github.com/xbapps/xbvr/pkg/transcoder"
)

func withFastWorkerTimers(t *testing.T, progress, retry, locked time.Duration) {
	t.Helper()
	prevProgress, prevRetry, prevLocked := progressInterval, retryInterval, lockedBackoff
	progressInterval = progress
	retryInterval = retry
	lockedBackoff = locked
	t.Cleanup(func() {
		progressInterval = prevProgress
		retryInterval = prevRetry
		lockedBackoff = prevLocked
	})
}

func TestParseAPIGrace(t *testing.T) {
	tests := []struct {
		in   string
		want time.Duration
	}{
		{"", defaultAPIGrace},
		{"90s", 90 * time.Second},
		{"2h", 2 * time.Hour},
		{"bogus", defaultAPIGrace},
		{"0", defaultAPIGrace},
		{"-5m", defaultAPIGrace},
	}
	for _, tc := range tests {
		if got := parseAPIGrace(t.Context(), tc.in); got != tc.want {
			t.Errorf("parseAPIGrace(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

func TestWatchCancelToleratesOutageWithinGrace(t *testing.T) {
	withFastWorkerTimers(t, 10*time.Millisecond, 5*time.Millisecond, 5*time.Millisecond)
	var posts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		posts.Add(1)
		http.Error(w, "down for maintenance", http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	client := &apiClient{base: srv.URL, token: "t", clientID: "c", callTimeout: time.Second}
	ctx, cancelJob := context.WithCancel(t.Context())
	var stopped atomic.Int32
	contact := newContactTracker()
	stop := watchCancel(ctx, client, "job-1", nil, cancelJob, &stopped, 80*time.Millisecond, contact)
	defer stop()

	select {
	case <-ctx.Done():
		t.Fatalf("cancelled too early (stopped=%d posts=%d)", stopped.Load(), posts.Load())
	case <-time.After(30 * time.Millisecond):
	}

	select {
	case <-ctx.Done():
	case <-time.After(time.Second):
		t.Fatal("expected cancellation once the grace window expired")
	}
	if got := stopped.Load(); got != stopUnreachable {
		t.Fatalf("stopped = %d, want stopUnreachable", got)
	}
	if posts.Load() < 2 {
		t.Fatalf("expected repeated progress attempts during grace, got %d", posts.Load())
	}
}

func TestWatchCancelSuccessResetsGrace(t *testing.T) {
	withFastWorkerTimers(t, 20*time.Millisecond, 5*time.Millisecond, 5*time.Millisecond)
	var posts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if posts.Add(1) == 1 {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		w.Write([]byte(`{"cancel":false}`))
	}))
	defer srv.Close()
	client := &apiClient{base: srv.URL, token: "t", clientID: "c", callTimeout: time.Second}
	ctx, cancelJob := context.WithCancel(t.Context())
	var stopped atomic.Int32
	contact := newContactTracker()
	stop := watchCancel(ctx, client, "job-1", nil, cancelJob, &stopped, 60*time.Millisecond, contact)
	defer stop()

	time.Sleep(180 * time.Millisecond)
	if ctx.Err() != nil || stopped.Load() != 0 {
		t.Fatalf("successful progress should keep resetting the grace timer: ctxErr=%v stopped=%d", ctx.Err(), stopped.Load())
	}
	if posts.Load() < 3 {
		t.Fatalf("expected several progress posts, got %d", posts.Load())
	}
}

func TestWatchCancelStopsImmediatelyOnUnknownJob(t *testing.T) {
	withFastWorkerTimers(t, 10*time.Millisecond, 5*time.Millisecond, 5*time.Millisecond)
	var posts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		posts.Add(1)
		http.Error(w, "unknown job", http.StatusNotFound)
	}))
	defer srv.Close()
	client := &apiClient{base: srv.URL, token: "t", clientID: "c", callTimeout: time.Second}
	ctx, cancelJob := context.WithCancel(t.Context())
	var stopped atomic.Int32
	contact := newContactTracker()
	// A long grace must not delay an authoritative 404.
	stop := watchCancel(ctx, client, "job-1", nil, cancelJob, &stopped, 30*time.Minute, contact)
	defer stop()

	select {
	case <-ctx.Done():
	case <-time.After(500 * time.Millisecond):
		t.Fatal("404 should cancel immediately regardless of grace")
	}
	if got := stopped.Load(); got != stopGone {
		t.Fatalf("stopped = %d, want stopGone", got)
	}
	if posts.Load() != 1 {
		t.Fatalf("expected a single progress attempt, got %d", posts.Load())
	}
}

func TestWatchCancelStopsImmediatelyWhenPreviewStored(t *testing.T) {
	withFastWorkerTimers(t, 10*time.Millisecond, 5*time.Millisecond, 5*time.Millisecond)
	var posts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		posts.Add(1)
		http.Error(w, "preview already stored", http.StatusConflict)
	}))
	defer srv.Close()
	client := &apiClient{base: srv.URL, token: "t", clientID: "c", callTimeout: time.Second}
	ctx, cancelJob := context.WithCancel(t.Context())
	var stopped atomic.Int32
	contact := newContactTracker()
	stop := watchCancel(ctx, client, "job-1", &progressState{kind: "preview", sceneID: "slr-1", previewFilename: "slr-1.mp4"}, cancelJob, &stopped, 30*time.Minute, contact)
	defer stop()

	select {
	case <-ctx.Done():
	case <-time.After(500 * time.Millisecond):
		t.Fatal("409 should cancel immediately regardless of grace")
	}
	if got := stopped.Load(); got != stopStored {
		t.Fatalf("stopped = %d, want stopStored", got)
	}
	if posts.Load() != 1 {
		t.Fatalf("expected a single progress attempt, got %d", posts.Load())
	}
}

func TestProgressSendsPreviewIdentity(t *testing.T) {
	received := make(chan transcode.Progress, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var p transcode.Progress
		if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		received <- p
		w.Write([]byte(`{"cancel":false}`))
	}))
	defer srv.Close()
	client := &apiClient{base: srv.URL, token: "t", clientID: "worker", callTimeout: time.Second}
	prog := &progressState{kind: "preview", sceneID: "slr-1", previewFilename: "slr-1.mp4"}
	if cancel, err := client.progress(t.Context(), "job-1", prog); err != nil || cancel {
		t.Fatalf("progress failed: cancel=%v err=%v", cancel, err)
	}
	got := <-received
	if got.ClientID != "worker" || got.Kind != "preview" || got.SceneID != "slr-1" || got.PreviewFilename != "slr-1.mp4" {
		t.Fatalf("progress payload = %+v", got)
	}
}

func TestUploadPreviewSendsIdentityAndMapsConflict(t *testing.T) {
	path := filepath.Join(t.TempDir(), "preview.mp4")
	if err := os.WriteFile(path, []byte("preview-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	received := make(chan map[string]string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/transcoder/jobs/job-1/preview" {
			http.NotFound(w, r)
			return
		}
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		received <- map[string]string{
			"client_id":        r.FormValue("client_id"),
			"kind":             r.FormValue("kind"),
			"scene_id":         r.FormValue("scene_id"),
			"preview_filename": r.FormValue("preview_filename"),
		}
		http.Error(w, "preview already stored", http.StatusConflict)
	}))
	defer srv.Close()
	client := &apiClient{base: srv.URL, token: "t", clientID: "worker", callTimeout: time.Second}
	job := transcode.Job{
		ID:      "job-1",
		Kind:    "preview",
		SceneID: "slr-1",
		Preview: &transcode.Preview{Filename: "slr-1.mp4"},
	}
	if _, err := client.uploadPreview(t.Context(), job.ID, job, path); !errors.Is(err, errPreviewStored) {
		t.Fatalf("upload conflict err = %v, want errPreviewStored", err)
	}
	got := <-received
	if got["client_id"] != "worker" || got["kind"] != "preview" || got["scene_id"] != "slr-1" || got["preview_filename"] != "slr-1.mp4" {
		t.Fatalf("upload fields = %+v", got)
	}
}

func TestCompleteWithRetryTransientThenSuccess(t *testing.T) {
	withFastWorkerTimers(t, 10*time.Millisecond, 5*time.Millisecond, 5*time.Millisecond)
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/transcoder/jobs/job-1/complete" {
			http.NotFound(w, r)
			return
		}
		if calls.Add(1) < 3 {
			http.Error(w, "temporarily unavailable", http.StatusServiceUnavailable)
			return
		}
		w.Write([]byte(`{"cancel":false}`))
	}))
	defer srv.Close()
	client := &apiClient{base: srv.URL, token: "t", clientID: "c", callTimeout: time.Second}
	contact := newContactTracker()
	cancelled, err := completeWithRetry(t.Context(), client, "job-1", "/tmp/out.mp4", 500*time.Millisecond, contact)
	if err != nil || cancelled {
		t.Fatalf("eventual success expected: cancelled=%v err=%v", cancelled, err)
	}
	if calls.Load() != 3 {
		t.Fatalf("calls = %d, want 3", calls.Load())
	}
	if contact.since() > 100*time.Millisecond {
		t.Fatalf("success should mark contact: %v", contact.since())
	}
}

func TestCompleteWithRetryGivesUpAfterGrace(t *testing.T) {
	withFastWorkerTimers(t, 10*time.Millisecond, 10*time.Millisecond, 5*time.Millisecond)
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		http.Error(w, "still down", http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	client := &apiClient{base: srv.URL, token: "t", clientID: "c", callTimeout: time.Second}
	contact := newContactTracker()
	_, err := completeWithRetry(t.Context(), client, "job-1", "/tmp/out.mp4", 30*time.Millisecond, contact)
	if err == nil {
		t.Fatal("expected an error once grace expired")
	}
	if errors.Is(err, errUnknownJob) {
		t.Fatalf("503 must not look like an unknown job: %v", err)
	}
	if calls.Load() < 2 {
		t.Fatalf("expected retries before giving up, got %d calls", calls.Load())
	}
}

func TestCompleteWithRetryAuthoritative404(t *testing.T) {
	withFastWorkerTimers(t, 10*time.Millisecond, 5*time.Millisecond, 5*time.Millisecond)
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		http.Error(w, "unknown job", http.StatusNotFound)
	}))
	defer srv.Close()
	client := &apiClient{base: srv.URL, token: "t", clientID: "c", callTimeout: time.Second}
	_, err := completeWithRetry(t.Context(), client, "job-1", "/tmp/out.mp4", 30*time.Minute, newContactTracker())
	if !errors.Is(err, errUnknownJob) {
		t.Fatalf("404 should be authoritative immediately, err=%v", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("404 should not retry, got %d calls", calls.Load())
	}
}

func TestReportFailRetriesThenSucceeds(t *testing.T) {
	withFastWorkerTimers(t, 10*time.Millisecond, 5*time.Millisecond, 5*time.Millisecond)
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) < 2 {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		w.Write([]byte(`{"cancel":false}`))
	}))
	defer srv.Close()
	client := &apiClient{base: srv.URL, token: "t", clientID: "c", callTimeout: time.Second}
	contact := newContactTracker()
	reportFail(t.Context(), client, "job-1", "boom", 500*time.Millisecond, contact)
	if calls.Load() != 2 {
		t.Fatalf("fail calls = %d, want 2", calls.Load())
	}
}

func TestReportFailTreats404AsSettled(t *testing.T) {
	withFastWorkerTimers(t, 10*time.Millisecond, 5*time.Millisecond, 5*time.Millisecond)
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		http.Error(w, "unknown job", http.StatusNotFound)
	}))
	defer srv.Close()
	client := &apiClient{base: srv.URL, token: "t", clientID: "c", callTimeout: time.Second}
	reportFail(t.Context(), client, "job-1", "boom", 30*time.Minute, newContactTracker())
	if calls.Load() != 1 {
		t.Fatalf("404 fail report should not retry, got %d calls", calls.Load())
	}
}

func TestRunSceneTestSuccessAndMapping(t *testing.T) {
	localDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(localDir, "sample.mp4"), []byte("abcd"), 0o644); err != nil {
		t.Fatal(err)
	}
	const xbvrDir = "/xbvr/library/vr"
	var dirs transcoder.DirectoryMap
	if err := dirs.Set(xbvrDir + "=" + localDir); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/transcoder/scene/slr-123/file" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer tok" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(transcode.SceneFile{
			SceneID:  "slr-123",
			FileID:   7,
			Filename: "sample.mp4",
			Path:     xbvrDir + "/sample.mp4",
			Size:     4,
			Width:    4096,
			Height:   2048,
		})
	}))
	defer srv.Close()
	client := &apiClient{base: srv.URL, token: "tok", callTimeout: time.Second}
	var out strings.Builder
	if code := runSceneTest(t.Context(), client, dirs, "slr-123", &out); code != 0 {
		t.Fatalf("runSceneTest exit = %d, output:\n%s", code, out.String())
	}
	report := out.String()
	if !strings.Contains(report, "access: OK") {
		t.Fatalf("missing access OK in report:\n%s", report)
	}
	if !strings.Contains(report, filepath.Join(localDir, "sample.mp4")) {
		t.Fatalf("mapped path missing from report:\n%s", report)
	}
}

func TestRunSceneTestUnmappedAndMissingFile(t *testing.T) {
	t.Run("unmapped path is not accessible", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(transcode.SceneFile{
				SceneID: "slr-1", FileID: 1, Filename: "missing.mp4",
				Path: "/nonexistent-xbvr-vol/missing.mp4", Size: 4,
			})
		}))
		defer srv.Close()
		client := &apiClient{base: srv.URL, token: "tok", callTimeout: time.Second}
		var out strings.Builder
		if code := runSceneTest(t.Context(), client, transcoder.DirectoryMap{}, "slr-1", &out); code != 1 {
			t.Fatalf("exit = %d, want 1; output:\n%s", code, out.String())
		}
		if !strings.Contains(out.String(), "no directory mapping matched") {
			t.Fatalf("expected unmapped note:\n%s", out.String())
		}
		if !strings.Contains(out.String(), "FAIL:") {
			t.Fatalf("expected failure reason:\n%s", out.String())
		}
	})
	t.Run("mapped but missing file", func(t *testing.T) {
		localDir := t.TempDir()
		var dirs transcoder.DirectoryMap
		if err := dirs.Set("/xbvr/vr=" + localDir); err != nil {
			t.Fatal(err)
		}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(transcode.SceneFile{
				SceneID: "slr-2", FileID: 2, Filename: "missing.mp4",
				Path: "/xbvr/vr/missing.mp4", Size: 4,
			})
		}))
		defer srv.Close()
		client := &apiClient{base: srv.URL, token: "tok", callTimeout: time.Second}
		var out strings.Builder
		if code := runSceneTest(t.Context(), client, dirs, "slr-2", &out); code != 1 {
			t.Fatalf("exit = %d, want 1; output:\n%s", code, out.String())
		}
	})
	t.Run("api error", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "scene not found: slr-404", http.StatusNotFound)
		}))
		defer srv.Close()
		client := &apiClient{base: srv.URL, token: "tok", callTimeout: time.Second}
		var out strings.Builder
		if code := runSceneTest(t.Context(), client, transcoder.DirectoryMap{}, "slr-404", &out); code != 1 {
			t.Fatalf("exit = %d, want 1; output:\n%s", code, out.String())
		}
		if !strings.Contains(out.String(), "API lookup") {
			t.Fatalf("expected API lookup failure:\n%s", out.String())
		}
	})
}

func TestRunTranscodeReportsLockedBeforeProbing(t *testing.T) {
	withFastWorkerTimers(t, 10*time.Millisecond, 5*time.Millisecond, 5*time.Millisecond)
	failCh := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/fail"):
			var body transcode.Fail
			_ = json.NewDecoder(r.Body).Decode(&body)
			select {
			case failCh <- body.Error:
			default:
			}
			w.Write([]byte(`{"cancel":false}`))
		case strings.HasSuffix(r.URL.Path, "/progress"):
			w.Write([]byte(`{"cancel":false}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	outPath := filepath.Join(dir, "XBVR_transcode_metaquest3_slr-1_hevc_2048-180_sbs.mp4")
	now := time.Now().UTC()
	lockJSON := map[string]any{
		"hostname": "foreign-host",
		"pid":      999,
		"nonce":    "foreign-nonce",
		"started":  now,
		"updated":  now,
	}
	b, _ := json.Marshal(lockJSON)
	if err := os.WriteFile(outPath+".lock", b, 0o644); err != nil {
		t.Fatal(err)
	}

	client := &apiClient{base: srv.URL, token: "t", clientID: "c", callTimeout: time.Second}
	job := transcode.Job{
		ID:         "job-1",
		Kind:       "transcode",
		SourcePath: filepath.Join(dir, "missing-source.mp4"),
		SceneID:    "slr-1",
		FileID:     1,
		Target:     "metaquest3",
		OutputPath: outPath,
	}
	runTranscode(t.Context(), client, "lanczos", transcoder.DirectoryMap{}, job, 500*time.Millisecond)

	select {
	case msg := <-failCh:
		if !strings.HasPrefix(msg, "locked:") {
			t.Fatalf("fail message = %q, want locked: prefix", msg)
		}
	default:
		t.Fatal("expected a fail report for the locked output")
	}
}
