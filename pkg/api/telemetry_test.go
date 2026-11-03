package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"github.com/xbapps/xbvr/pkg/common"
	"github.com/xbapps/xbvr/pkg/models"
)

const (
	testSessionID  = "2774caab-97f3-4852-aedf-bf7aa5f83811"
	testChunk1ID   = "2ed086ee-6f5f-4fcb-832d-26d4be57321e"
	testChunk2ID   = "fd073baa-da26-4590-a498-8b587f393674"
	testPlaybackID = "9f393f5b-c32c-455f-a8ad-a95d6d6d2e9d"
)

func validPlaybackChunk(now time.Time, sequence int, final bool) string {
	origin := now.Add(-time.Minute).UnixMilli()
	chunkID := testChunk1ID
	start, end := 0, 2000
	startsEpoch, endsEpoch := true, false
	endReason, epochReason := "interval", "interval"
	timelineID := "4c91fbe3-173c-4e0b-ae38-1ef01aa235aa"
	timelineSequence := 1
	startReason := "playing"
	if sequence == 2 {
		chunkID = testChunk2ID
		start, end = 2000, 3000
		startsEpoch, endsEpoch = false, true
		endReason, epochReason = "runtime_end", "xr_end"
		timelineID = "e2bdb260-4bee-443e-9e45-2b14e342a5bc"
		timelineSequence = 2
		startReason = "interval_continuation"
	}
	return fmt.Sprintf(`{
  "schemaVersion":2,"sessionId":%q,"chunkId":%q,"sequence":%d,"final":%t,
  "timeOriginUnixMs":%d,"sessionStartOffsetMs":0,"chunkStartOffsetMs":%d,"chunkEndOffsetMs":%d,"sentAtUnixMs":%d,
  "endReason":%q,
  "xr":{"mode":"vr","userAgent":"test","referenceSpace":"local-floor","enabledFeatures":[],"supportedFrameRates":[72]},
  "lifecycle":{"enteredOffsetMs":0,"endRequestedOffsetMs":null,"runtimeEndedOffsetMs":%s,"applicationExitedOffsetMs":null,"disposedOffsetMs":null},
  "mediaEpochs":[{"generation":1,"playbackId":%q,"startOffsetMs":%d,"endOffsetMs":%d,"startsEpoch":%t,"endsEpoch":%t,"endReason":%q,
    "media":{"sceneId":"scene-1","scenePk":1,"fileId":7,"filename":"video.mp4","durationSec":60,"width":1920,"height":1080,"codec":"h264","sourceFps":30,"bitrateBps":1000000,"fileProjection":"180"},
    "timelines":[{"timelineId":%q,"sequence":%d,"kind":"playing","startOffsetMs":%d,"endOffsetMs":%d,"mediaTimeStartSec":%d,"mediaTimeEndSec":%d,"startReason":%q,"endReason":%q,"settings":null,"performance":null,"transfer":null,"samples":[],"droppedSamples":0}]}],
  "seeks":[]
}`, testSessionID, chunkID, sequence, final, origin, start, end, now.UnixMilli(), endReason,
		map[bool]string{true: fmt.Sprint(end), false: "null"}[final], testPlaybackID, start, end, startsEpoch, endsEpoch, epochReason,
		timelineID, timelineSequence, start, end, start/1000, end/1000, startReason, endReason)
}

func validPlaybackChunkV3(now time.Time, sequence int, final bool) string {
	body := validPlaybackChunk(now, sequence, final)
	body = strings.Replace(body, `"schemaVersion":2`, `"schemaVersion":3`, 1)
	start := 0
	if sequence == 2 {
		start = 2000
	}
	performance := `{"xrCallbackCount":72,"xrElapsedMs":1000,"xrCallbackRateHz":72,"xrFrameIntervalSumMs":1000,"xrFrameIntervalMeanMs":13.88888888888889,"xrFrameIntervalP95MsMax":14,"xrFrameIntervalMaxMs":16,"xrExcludedIntervalCount":0,"videoElapsedMs":1000,"videoPresentedFrameCount":60,"videoPresentedFrameRateHz":60,"rvfcCallbackCount":30,"rvfcCallbackRateHz":30,"coalescedCallbackCount":30,"totalVideoFrames":60,"droppedVideoFrames":0,"droppedRatio":0,"decodeProcessingDurationSumMs":1200,"decodeProcessingSampleCount":60,"decodeProcessingDurationMeanMs":20}`
	sample := fmt.Sprintf(`{"windowStartOffsetMs":%d,"windowEndOffsetMs":%d,"partial":false,"xrCallbackCount":72,"xrElapsedMs":1000,"xrCallbackRateHz":72,"xrFrameIntervalSumMs":1000,"xrFrameIntervalMeanMs":13.88888888888889,"xrFrameIntervalP95Ms":14,"xrFrameIntervalMaxMs":16,"xrExcludedIntervalCount":0,"xrWindowContinuous":true,"videoElapsedMs":1000,"videoPresentedFrameCount":60,"videoPresentedFrameRateHz":60,"rvfcCallbackCount":30,"rvfcCallbackRateHz":30,"coalescedCallbackCount":30,"totalVideoFrames":60,"droppedVideoFrames":0,"droppedRatio":0,"playbackQualityAvailable":true,"playbackQualityCounterReset":false,"decodeProcessingDurationSumMs":1200,"decodeProcessingSampleCount":60,"decodeProcessingDurationMeanMs":20}`, start, start+1000)
	body = strings.Replace(body, `"performance":null,"transfer":null,"samples":[]`, `"performance":`+performance+`,"transfer":null,"samples":[`+sample+`]`, 1)
	return body
}

func setupTelemetryTest(t *testing.T) (*gin.Engine, *tracetest.SpanRecorder, time.Time) {
	t.Helper()
	now := time.Date(2026, 9, 18, 12, 0, 0, 0, time.UTC)
	origDir, origNow, origTracer, origCleanup := common.AppDir, playbackNow, playbackTracer, rawCleanupDay
	common.AppDir = t.TempDir()
	playbackNow = func() time.Time { return now }
	rawCleanupDay = ""
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	playbackTracer = provider.Tracer("xbvr.webxr.playback")
	t.Cleanup(func() {
		common.AppDir, playbackNow, playbackTracer, rawCleanupDay = origDir, origNow, origTracer, origCleanup
		_ = provider.Shutdown(context.Background())
	})
	r := gin.New()
	TelemetryResource{}.RegisterRoutes(r.Group("/api/telemetry"))
	return r, recorder, now
}

func putChunk(r http.Handler, chunkID, body, suffix string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPut, "/api/telemetry/playback/"+testSessionID+"/"+chunkID+suffix, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

func finalizeSession(r http.Handler, body, suffix string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/telemetry/playback/"+testSessionID+"/finalize"+suffix, strings.NewReader(body))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

func TestPlaybackTelemetryOutOfOrderFinalizeAndTrace(t *testing.T) {
	r, recorder, now := setupTelemetryTest(t)
	if rec := putChunk(r, testChunk2ID, validPlaybackChunk(now, 2, true), ""); rec.Code != http.StatusCreated {
		t.Fatalf("chunk 2 status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if rec := finalizeSession(r, "", ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("incomplete finalize status = %d", rec.Code)
	}
	if rec := putChunk(r, testChunk1ID, validPlaybackChunk(now, 1, false), "/"); rec.Code != http.StatusCreated {
		t.Fatalf("chunk 1 status = %d, body = %s", rec.Code, rec.Body.String())
	}
	rec := finalizeSession(r, "", "/")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"finalized":true`) {
		t.Fatalf("finalize = %d %s", rec.Code, rec.Body.String())
	}
	path := filepath.Join(playbackSessionDir(testSessionID), "final.json")
	var report playbackFinalReport
	if err := readJSONFile(path, &report); err != nil {
		t.Fatal(err)
	}
	if report.Server.PlayedSeconds != 3 || report.Server.BufferingSeconds != 0 || len(report.MediaEpochs) != 1 || len(report.MediaEpochs[0].Timelines) != 2 {
		t.Fatalf("bad aggregate: %+v", report)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("final mode/error = %v/%v", info, err)
	}
	spans := recorder.Ended()
	var root sdktrace.ReadOnlySpan
	children := 0
	for _, s := range spans {
		if s.Name() == "webxr.playback" {
			root = s
		} else if s.Name() == "webxr.playing" {
			children++
		}
	}
	if root == nil || root.Parent().IsValid() || children != 2 {
		t.Fatalf("root/children = %v/%d", root, children)
	}
	foundScene := false
	for _, attr := range root.Attributes() {
		if string(attr.Key) == "playback.scene_ids" {
			foundScene = true
			if got := attr.Value.AsString(); got != "scene-1" {
				t.Fatalf("playback.scene_ids = %q", got)
			}
		}
	}
	if !foundScene {
		t.Fatal("playback.scene_ids attribute missing")
	}
	if !root.StartTime().Equal(now.Add(-time.Minute)) || !root.EndTime().Equal(now.Add(-57*time.Second)) {
		t.Fatalf("historical root times = %v to %v", root.StartTime(), root.EndTime())
	}
	for _, s := range spans {
		if s.Name() == "webxr.playing" && (s.Parent().SpanID() != root.SpanContext().SpanID() || s.SpanContext().TraceID() != root.SpanContext().TraceID()) {
			t.Fatal("timeline is not a direct child of playback root")
		}
	}
}

func TestPlaybackTelemetryRawArchiveBeforeValidation(t *testing.T) {
	r, recorder, _ := setupTelemetryTest(t)
	cases := []struct {
		name, body, contentType, encoding string
		status                            int
	}{
		{"malformed", `{`, "application/json", "", http.StatusBadRequest},
		{"unknown field", `{"unknown":true}`, "application/json", "", http.StatusBadRequest},
		{"media type", `plain`, "text/plain", "", http.StatusUnsupportedMediaType},
		{"encoding", `compressed`, "application/json", "gzip", http.StatusUnsupportedMediaType},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPut, "/api/telemetry/playback/"+testSessionID+"/"+testChunk1ID, strings.NewReader(tc.body))
			req.Header.Set("Content-Type", tc.contentType)
			if tc.encoding != "" {
				req.Header.Set("Content-Encoding", tc.encoding)
			}
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, req)
			if rec.Code != tc.status {
				t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
			}
		})
	}
	incoming, err := filepath.Glob(filepath.Join(common.AppDir, "telemetry", "playback", "incoming", "2026-09-18", "*.body"))
	if err != nil || len(incoming) != len(cases) {
		t.Fatalf("raw files = %v, err = %v", incoming, err)
	}
	if _, err := os.Stat(playbackSessionDir(testSessionID)); !os.IsNotExist(err) {
		t.Fatal("invalid payload created accepted state")
	}
	for _, s := range recorder.Ended() {
		if s.Name() == "webxr.playback" {
			t.Fatal("invalid chunks reconstructed playback")
		}
	}
}

func TestPlaybackTelemetryStrictValidation(t *testing.T) {
	now := time.Date(2026, 9, 18, 12, 0, 0, 0, time.UTC)
	base := validPlaybackChunk(now, 1, false)
	cases := []struct {
		name, body string
		status     int
	}{
		{"unknown", strings.Replace(base, `"schemaVersion":2`, `"schemaVersion":2,"unknown":true`, 1), http.StatusBadRequest},
		{"null number", strings.Replace(base, `"sequence":1`, `"sequence":null`, 1), http.StatusUnprocessableEntity},
		{"trailing", base + ` {}`, http.StatusBadRequest},
		{"URL mismatch", strings.Replace(base, testSessionID, "1eeb5ac0-b80b-4cb6-9836-ad19965887d7", 1), http.StatusBadRequest},
		{"bad UUID", strings.Replace(base, testSessionID, "not-a-uuid", 1), http.StatusBadRequest},
		{"zero timeline", strings.Replace(base, `"endOffsetMs":2000,"mediaTimeStartSec"`, `"endOffsetMs":0,"mediaTimeStartSec"`, 1), http.StatusUnprocessableEntity},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r, _, _ := setupTelemetryTest(t)
			rec := putChunk(r, testChunk1ID, tc.body, "")
			if rec.Code != tc.status {
				t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
			}
		})
	}
}

func TestPlaybackTelemetryV3PerformanceAndSchemaIsolation(t *testing.T) {
	r, recorder, now := setupTelemetryTest(t)
	v3 := validPlaybackChunkV3(now, 1, false)
	if rec := putChunk(r, testChunk1ID, v3, ""); rec.Code != http.StatusCreated {
		t.Fatalf("V3 status = %d, body = %s", rec.Code, rec.Body.String())
	}
	storedPath := filepath.Join(playbackSessionDir(testSessionID), "chunks", "0001-"+testChunk1ID+".json")
	stored, err := os.ReadFile(storedPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(stored), `"xrCallbackRateHz": 72`) || strings.Contains(string(stored), `"actualFps"`) {
		t.Fatalf("V3 persistence used wrong metric schema: %s", stored)
	}

	for _, tc := range []struct {
		name, body string
		status     int
	}{
		{"V3 rejects V2 metric", strings.Replace(v3, `"xrCallbackRateHz":72`, `"actualFps":72`, 1), http.StatusBadRequest},
		{"V2 rejects V3 metric", strings.Replace(validPlaybackChunk(now, 2, true), `"performance":null`, `"performance":{"xrCallbackRateHz":72}`, 1), http.StatusBadRequest},
		{"rate mismatch", strings.Replace(validPlaybackChunkV3(now, 2, true), `"xrCallbackRateHz":72`, `"xrCallbackRateHz":71`, 1), http.StatusUnprocessableEntity},
		{"window outside timeline", strings.Replace(validPlaybackChunkV3(now, 2, true), `"windowStartOffsetMs":2000`, `"windowStartOffsetMs":1999`, 1), http.StatusUnprocessableEntity},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r2, _, _ := setupTelemetryTest(t)
			chunkID := testChunk2ID
			if strings.Contains(tc.body, `"sequence":1`) {
				chunkID = testChunk1ID
			}
			rec := putChunk(r2, chunkID, tc.body, "")
			if rec.Code != tc.status {
				t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
			}
		})
	}
	_ = recorder
}

func TestPlaybackTelemetryV3OTelAttributes(t *testing.T) {
	r, recorder, now := setupTelemetryTest(t)
	if rec := putChunk(r, testChunk1ID, validPlaybackChunkV3(now, 1, false), ""); rec.Code != http.StatusCreated {
		t.Fatal(rec.Body.String())
	}
	if rec := putChunk(r, testChunk2ID, validPlaybackChunkV3(now, 2, true), ""); rec.Code != http.StatusCreated {
		t.Fatal(rec.Body.String())
	}
	if rec := finalizeSession(r, "", ""); rec.Code != http.StatusOK {
		t.Fatal(rec.Body.String())
	}
	foundRootSchema, foundPresented, foundCallback := false, false, false
	for _, span := range recorder.Ended() {
		for _, attr := range span.Attributes() {
			switch string(attr.Key) {
			case "telemetry.schema_version":
				foundRootSchema = attr.Value.AsInt64() == 3
			case "video.presented_frame_rate_hz":
				foundPresented = attr.Value.AsFloat64() == 60
			case "video.rvfc.callback_rate_hz":
				foundCallback = attr.Value.AsFloat64() == 30
			}
		}
	}
	if !foundRootSchema || !foundPresented || !foundCallback {
		t.Fatalf("missing V3 OTel attrs: schema=%t presented=%t callback=%t", foundRootSchema, foundPresented, foundCallback)
	}
}

func TestPlaybackTelemetryEnrichesMediaEncoding(t *testing.T) {
	db, err := gorm.Open(sqlite.Open("file:" + strings.ReplaceAll(t.Name(), "/", "-") + "?mode=memory&cache=shared"))
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, _ := db.DB()
	sqlDB.SetMaxOpenConns(1)
	if err := db.AutoMigrate(&models.File{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&models.File{
		ID: 7, Type: "video", Filename: "video.mp4",
		VideoProfile: "Main", VideoLevel: 183, VideoBitDepth: 8,
		VideoPixFmt: "yuv420p", VideoColorTransfer: "bt709",
	}).Error; err != nil {
		t.Fatal(err)
	}
	restore := models.SetCommonDBForTests(context.Background(), db)
	t.Cleanup(func() {
		restore()
		_ = sqlDB.Close()
	})

	r, recorder, now := setupTelemetryTest(t)
	if rec := putChunk(r, testChunk1ID, validPlaybackChunkV3(now, 1, false), ""); rec.Code != http.StatusCreated {
		t.Fatal(rec.Body.String())
	}
	if rec := putChunk(r, testChunk2ID, validPlaybackChunkV3(now, 2, true), ""); rec.Code != http.StatusCreated {
		t.Fatal(rec.Body.String())
	}
	if rec := finalizeSession(r, "", ""); rec.Code != http.StatusOK {
		t.Fatal(rec.Body.String())
	}

	// The persisted final report must carry the encoding metrics resolved
	// from the files table by fileId (fileId 7 in the test chunk).
	var report struct {
		MediaEpochs []struct {
			Media struct {
				CodecProfile  string `json:"codecProfile"`
				CodecLevel    int    `json:"codecLevel"`
				BitDepth      int    `json:"bitDepth"`
				PixFmt        string `json:"pixFmt"`
				ColorTransfer string `json:"colorTransfer"`
			} `json:"media"`
		} `json:"mediaEpochs"`
	}
	b, err := os.ReadFile(filepath.Join(common.AppDir, "telemetry", "playback", "sessions", testSessionID, "final.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &report); err != nil {
		t.Fatal(err)
	}
	if len(report.MediaEpochs) != 1 {
		t.Fatalf("expected 1 media epoch, got %d", len(report.MediaEpochs))
	}
	m := report.MediaEpochs[0].Media
	if m.CodecProfile != "Main" || m.CodecLevel != 183 || m.BitDepth != 8 || m.PixFmt != "yuv420p" || m.ColorTransfer != "bt709" {
		t.Fatalf("enriched media = %+v", m)
	}

	foundLevel := false
	for _, span := range recorder.Ended() {
		for _, attr := range span.Attributes() {
			if string(attr.Key) == "video.codec_level" && attr.Value.AsInt64() == 183 {
				foundLevel = true
			}
		}
	}
	if !foundLevel {
		t.Fatal("missing video.codec_level OTel attribute")
	}
}

func TestPlaybackTelemetryIdempotencyAndConflicts(t *testing.T) {
	r, recorder, now := setupTelemetryTest(t)
	body := validPlaybackChunk(now, 1, false)
	if rec := putChunk(r, testChunk1ID, body, ""); rec.Code != http.StatusCreated {
		t.Fatal(rec.Code)
	}
	if rec := putChunk(r, testChunk1ID, body, ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"duplicate":true`) {
		t.Fatalf("duplicate = %d %s", rec.Code, rec.Body.String())
	}
	changed := strings.Replace(body, `"mediaTimeEndSec":2`, `"mediaTimeEndSec":1`, 1)
	if rec := putChunk(r, testChunk1ID, changed, ""); rec.Code != http.StatusConflict {
		t.Fatalf("ID conflict = %d", rec.Code)
	}
	otherID := "03c55a06-9c08-4036-aca4-c8103135171a"
	sequenceConflict := strings.Replace(body, testChunk1ID, otherID, 1)
	if rec := putChunk(r, otherID, sequenceConflict, ""); rec.Code != http.StatusConflict {
		t.Fatalf("sequence conflict = %d", rec.Code)
	}
	if rec := putChunk(r, testChunk2ID, validPlaybackChunk(now, 2, true), ""); rec.Code != http.StatusCreated {
		t.Fatal(rec.Code)
	}
	if rec := finalizeSession(r, "", ""); rec.Code != http.StatusOK {
		t.Fatal(rec.Code)
	}
	before := len(recorder.Ended())
	if rec := finalizeSession(r, "", ""); rec.Code != http.StatusOK {
		t.Fatal(rec.Code)
	}
	if len(recorder.Ended()) != before {
		t.Fatal("idempotent finalize exported another trace")
	}
	newID := "4eb78ff6-1714-4c06-adf9-e7fcddc71a7b"
	newChunk := strings.Replace(strings.Replace(validPlaybackChunk(now, 1, false), testChunk1ID, newID, 1), `"sequence":1`, `"sequence":3`, 1)
	if rec := putChunk(r, newID, newChunk, ""); rec.Code != http.StatusConflict {
		t.Fatalf("post-final chunk = %d", rec.Code)
	}
	if rec := putChunk(r, testChunk1ID, body, ""); rec.Code != http.StatusOK {
		t.Fatalf("known post-final chunk = %d", rec.Code)
	}
}

func TestPlaybackTelemetryConcurrentDuplicate(t *testing.T) {
	r, _, now := setupTelemetryTest(t)
	body := validPlaybackChunk(now, 1, false)
	statuses := make(chan int, 8)
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() { defer wg.Done(); statuses <- putChunk(r, testChunk1ID, body, "").Code }()
	}
	wg.Wait()
	close(statuses)
	created, ok := 0, 0
	for status := range statuses {
		if status == http.StatusCreated {
			created++
		} else if status == http.StatusOK {
			ok++
		} else {
			t.Fatalf("status = %d", status)
		}
	}
	if created != 1 || ok != 7 {
		t.Fatalf("created/duplicates = %d/%d", created, ok)
	}
}

func TestPlaybackTelemetryFinalizeValidation(t *testing.T) {
	t.Run("body rejected", func(t *testing.T) {
		r, _, _ := setupTelemetryTest(t)
		if rec := finalizeSession(r, "{}", ""); rec.Code != http.StatusBadRequest {
			t.Fatal(rec.Code)
		}
	})
	t.Run("no session", func(t *testing.T) {
		r, _, _ := setupTelemetryTest(t)
		if rec := finalizeSession(r, "", ""); rec.Code != http.StatusBadRequest {
			t.Fatal(rec.Code)
		}
	})
	t.Run("metadata mismatch", func(t *testing.T) {
		r, _, now := setupTelemetryTest(t)
		if rec := putChunk(r, testChunk1ID, validPlaybackChunk(now, 1, false), ""); rec.Code != http.StatusCreated {
			t.Fatal(rec.Code)
		}
		bad := strings.Replace(validPlaybackChunk(now, 2, true), `"mode":"vr"`, `"mode":"ar"`, 1)
		if rec := putChunk(r, testChunk2ID, bad, ""); rec.Code != http.StatusCreated {
			t.Fatal(rec.Code)
		}
		if rec := finalizeSession(r, "", ""); rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d body = %s", rec.Code, rec.Body.String())
		}
	})
	t.Run("multiple final chunks", func(t *testing.T) {
		r, _, now := setupTelemetryTest(t)
		firstFinal := strings.Replace(validPlaybackChunk(now, 1, false), `"final":false`, `"final":true`, 1)
		firstFinal = strings.Replace(firstFinal, `"endReason":"interval"`, `"endReason":"pagehide"`, 1)
		if rec := putChunk(r, testChunk1ID, firstFinal, ""); rec.Code != http.StatusCreated {
			t.Fatalf("first final = %d %s", rec.Code, rec.Body.String())
		}
		if rec := putChunk(r, testChunk2ID, validPlaybackChunk(now, 2, true), ""); rec.Code != http.StatusCreated {
			t.Fatalf("second final = %d %s", rec.Code, rec.Body.String())
		}
		if rec := finalizeSession(r, "", ""); rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d body = %s", rec.Code, rec.Body.String())
		}
	})
	t.Run("wall overlap", func(t *testing.T) {
		r, _, now := setupTelemetryTest(t)
		if rec := putChunk(r, testChunk1ID, validPlaybackChunk(now, 1, false), ""); rec.Code != http.StatusCreated {
			t.Fatal(rec.Code)
		}
		bad := strings.Replace(validPlaybackChunk(now, 2, true), `"chunkStartOffsetMs":2000`, `"chunkStartOffsetMs":1000`, 1)
		bad = strings.Replace(bad, `"startOffsetMs":2000`, `"startOffsetMs":1000`, 1)
		if rec := putChunk(r, testChunk2ID, bad, ""); rec.Code != http.StatusCreated {
			t.Fatalf("put = %d %s", rec.Code, rec.Body.String())
		}
		if rec := finalizeSession(r, "", ""); rec.Code != http.StatusBadRequest {
			t.Fatal(rec.Code)
		}
	})
}

func TestPlaybackTelemetryReconcilesOrphanChunk(t *testing.T) {
	r, _, now := setupTelemetryTest(t)
	if rec := putChunk(r, testChunk1ID, validPlaybackChunk(now, 1, false), ""); rec.Code != http.StatusCreated {
		t.Fatal(rec.Code)
	}
	manifestPath := filepath.Join(playbackSessionDir(testSessionID), "manifest.json")
	var manifest playbackManifest
	if err := readJSONFile(manifestPath, &manifest); err != nil {
		t.Fatal(err)
	}
	entry := manifest.ChunksByID[testChunk1ID]
	delete(manifest.ChunksByID, testChunk1ID)
	delete(manifest.ChunksBySequence, 1)
	manifest.AcceptedBytes, manifest.TimelineCount = 0, 0
	if err := writeJSONAtomic(context.Background(), manifestPath, &manifest); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(playbackSessionDir(testSessionID), entry.Path)); err != nil {
		t.Fatal(err)
	}
	if rec := putChunk(r, testChunk1ID, validPlaybackChunk(now, 1, false), ""); rec.Code != http.StatusOK {
		t.Fatalf("reconciled duplicate = %d %s", rec.Code, rec.Body.String())
	}
	if err := readJSONFile(manifestPath, &manifest); err != nil {
		t.Fatal(err)
	}
	if _, ok := manifest.ChunksByID[testChunk1ID]; !ok {
		t.Fatal("orphan chunk was not adopted")
	}
}

func TestPlaybackTelemetryBackwardMediaRangesAllowed(t *testing.T) {
	r, _, now := setupTelemetryTest(t)
	first := strings.Replace(validPlaybackChunk(now, 1, false), `"mediaTimeStartSec":0,"mediaTimeEndSec":2`, `"mediaTimeStartSec":10,"mediaTimeEndSec":2`, 1)
	second := strings.Replace(validPlaybackChunk(now, 2, true), `"mediaTimeStartSec":2,"mediaTimeEndSec":3`, `"mediaTimeStartSec":2,"mediaTimeEndSec":1`, 1)
	if rec := putChunk(r, testChunk1ID, first, ""); rec.Code != http.StatusCreated {
		t.Fatalf("first = %d %s", rec.Code, rec.Body.String())
	}
	if rec := putChunk(r, testChunk2ID, second, ""); rec.Code != http.StatusCreated {
		t.Fatalf("second = %d %s", rec.Code, rec.Body.String())
	}
	if rec := finalizeSession(r, "", ""); rec.Code != http.StatusOK {
		t.Fatalf("finalize = %d %s", rec.Code, rec.Body.String())
	}
}

func TestPlaybackTelemetryRejectsMultipleMediaInOneSession(t *testing.T) {
	r, _, now := setupTelemetryTest(t)
	body := validPlaybackChunk(now, 1, false)
	secondEpoch := `,{"generation":2,"playbackId":"61c9326a-35cb-4228-b532-552774c7c773","startOffsetMs":2000,"endOffsetMs":2000,"startsEpoch":true,"endsEpoch":true,"endReason":"source_change","media":{"sceneId":"scene-2","scenePk":2,"fileId":8,"filename":"other.mp4","durationSec":60,"width":1920,"height":1080,"codec":"h264","sourceFps":30,"bitrateBps":1000000,"fileProjection":"180"},"timelines":[]}`
	body = strings.Replace(body, `}],
  "seeks"`, `}`+secondEpoch+`],
  "seeks"`, 1)
	rec := putChunk(r, testChunk1ID, body, "")
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "multiple media identities") {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
}

func TestPlaybackTelemetryManifestAndChunkPersistence(t *testing.T) {
	r, _, now := setupTelemetryTest(t)
	body := validPlaybackChunk(now, 1, false)
	if rec := putChunk(r, testChunk1ID, body, ""); rec.Code != http.StatusCreated {
		t.Fatal(rec.Code)
	}
	manifestPath := filepath.Join(playbackSessionDir(testSessionID), "manifest.json")
	var m playbackManifest
	if err := readJSONFile(manifestPath, &m); err != nil {
		t.Fatal(err)
	}
	entry := m.ChunksByID[testChunk1ID]
	if entry.Sequence != 1 || entry.Digest == "" {
		t.Fatalf("entry = %+v", entry)
	}
	for _, path := range []string{manifestPath, filepath.Join(playbackSessionDir(testSessionID), entry.Path)} {
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("%s mode/error = %v/%v", path, info, err)
		}
	}
	var stored persistedPlaybackChunk
	if err := readJSONFile(filepath.Join(playbackSessionDir(testSessionID), entry.Path), &stored); err != nil {
		t.Fatal(err)
	}
	if stored.Chunk.ChunkID != testChunk1ID || stored.Server.PayloadDigest != entry.Digest {
		t.Fatal("persisted chunk and manifest differ")
	}
	b, _ := json.Marshal(stored.Chunk)
	if sha256Hex(b) != entry.Digest {
		t.Fatal("canonical digest differs")
	}
}

func TestPlaybackTelemetryRecoversLegacyInternalBufferFields(t *testing.T) {
	r, _, now := setupTelemetryTest(t)
	body := strings.Replace(validPlaybackChunk(now, 1, false), `"droppedSamples":0`, `"droppedSamples":0,"bufferStart":0,"bufferEnd":2`, 1)
	rec := putChunk(r, testChunk1ID, body, "")
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var manifest playbackManifest
	if err := readJSONFile(filepath.Join(playbackSessionDir(testSessionID), "manifest.json"), &manifest); err != nil {
		t.Fatal(err)
	}
	entry := manifest.ChunksByID[testChunk1ID]
	var stored persistedPlaybackChunk
	if err := readJSONFile(filepath.Join(playbackSessionDir(testSessionID), entry.Path), &stored); err != nil {
		t.Fatal(err)
	}
	timeline := stored.Chunk.MediaEpochs[0].Timelines[0]
	if timeline.BufferStart != nil || timeline.BufferEnd != nil {
		t.Fatal("internal buffering fields were persisted")
	}
}
