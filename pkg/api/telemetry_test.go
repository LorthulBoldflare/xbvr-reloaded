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
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/xbapps/xbvr/pkg/common"
)

func validPlaybackReport(now time.Time) string {
	origin := now.Add(-time.Minute).UnixMilli()
	return `{
  "schemaVersion":1,
  "reportId":"2ed086ee-6f5f-4fcb-832d-26d4be57321e",
  "xrSessionId":"2774caab-97f3-4852-aedf-bf7aa5f83811",
  "timeOriginUnixMs":` + fmt.Sprint(origin) + `,
  "traceStartOffsetMs":0,"traceEndOffsetMs":3000,"sentAtUnixMs":` + fmt.Sprint(now.UnixMilli()) + `,
  "completed":true,"endReason":"runtime_end",
  "xr":{"mode":"vr","userAgent":"test","referenceSpace":"local-floor","enabledFeatures":[],"supportedFrameRates":[72]},
  "lifecycle":{"enteredOffsetMs":0,"endRequestedOffsetMs":null,"runtimeEndedOffsetMs":3000,"applicationExitedOffsetMs":null,"disposedOffsetMs":null},
  "mediaEpochs":[{"generation":1,"playbackId":"9f393f5b-c32c-455f-a8ad-a95d6d6d2e9d","startOffsetMs":0,"endOffsetMs":3000,"endReason":"xr_end",
    "media":{"sceneId":"scene-1","scenePk":1,"fileId":7,"filename":"video.mp4","durationSec":60,"width":1920,"height":1080,"codec":"h264","sourceFps":30,"bitrateBps":1000000,"fileProjection":"180"},
    "timelines":[
      {"sequence":2,"kind":"buffering","startOffsetMs":2000,"endOffsetMs":2500,"mediaTimeStartSec":2,"mediaTimeEndSec":2,"startReason":"waiting","endReason":"playing","settings":null,"performance":null,"transfer":null,"samples":[],"droppedSamples":0},
      {"sequence":1,"kind":"playing","startOffsetMs":0,"endOffsetMs":2000,"mediaTimeStartSec":0,"mediaTimeEndSec":2,"startReason":"playing","endReason":"waiting","settings":null,"performance":null,"transfer":null,"samples":[],"droppedSamples":0}
    ]}]
}`
}

func setupTelemetryTest(t *testing.T) (*gin.Engine, *tracetest.SpanRecorder, time.Time) {
	t.Helper()
	now := time.Date(2026, 9, 18, 12, 0, 0, 0, time.UTC)
	origDir, origNow, origTracer := common.AppDir, playbackNow, playbackTracer
	common.AppDir = t.TempDir()
	playbackNow = func() time.Time { return now }
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	playbackTracer = provider.Tracer("xbvr.webxr.playback")
	t.Cleanup(func() {
		common.AppDir, playbackNow, playbackTracer = origDir, origNow, origTracer
		provider.Shutdown(context.Background())
	})
	r := gin.New()
	TelemetryResource{}.RegisterRoutes(r.Group("/api/telemetry"))
	return r, recorder, now
}

func postPlayback(r http.Handler, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/telemetry/playback", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

func TestPlaybackTelemetryPersistsNormalizesAndReconstructs(t *testing.T) {
	r, recorder, now := setupTelemetryTest(t)
	rec := postPlayback(r, validPlaybackReport(now))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	path := filepath.Join(common.AppDir, "telemetry", "playback", "2026-09-18", "2ed086ee-6f5f-4fcb-832d-26d4be57321e.json")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var stored persistedPlaybackReport
	if err := json.Unmarshal(b, &stored); err != nil {
		t.Fatal(err)
	}
	if stored.Server.PlayedSeconds != 2 || stored.Server.BufferingSeconds != .5 {
		t.Fatalf("durations = %v/%v", stored.Server.PlayedSeconds, stored.Server.BufferingSeconds)
	}
	if stored.Report.MediaEpochs[0].Timelines[0].Sequence == nil || *stored.Report.MediaEpochs[0].Timelines[0].Sequence != 1 {
		t.Fatal("timelines were not normalized")
	}
	info, _ := os.Stat(path)
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("file mode = %o", info.Mode().Perm())
	}
	incoming, err := filepath.Glob(filepath.Join(common.AppDir, "telemetry", "playback", "2026-09-18", "incoming", "*.json"))
	if err != nil || len(incoming) != 1 {
		t.Fatalf("incoming reports = %v, err = %v", incoming, err)
	}
	raw, err := os.ReadFile(incoming[0])
	if err != nil || string(raw) != validPlaybackReport(now) {
		t.Fatalf("raw report was not preserved: err=%v", err)
	}
	spans := recorder.Ended()
	if len(spans) != 3 {
		t.Fatalf("ended spans = %d, want root plus two children", len(spans))
	}
	var root sdktrace.ReadOnlySpan
	for _, span := range spans {
		if span.Name() == "webxr.playback" {
			root = span
		}
	}
	if root == nil || root.Parent().IsValid() {
		t.Fatal("playback root missing or has a parent")
	}
	if !root.StartTime().Equal(now.Add(-time.Minute)) || !root.EndTime().Equal(now.Add(-time.Minute+3*time.Second)) {
		t.Fatalf("root timestamps = %v to %v", root.StartTime(), root.EndTime())
	}
	for _, span := range spans {
		if span.Name() != "webxr.playback" && (span.Parent().SpanID() != root.SpanContext().SpanID() || span.SpanContext().TraceID() != root.SpanContext().TraceID()) {
			t.Fatalf("span %q is not a direct child of playback root", span.Name())
		}
	}
}

func TestPlaybackTelemetryTrailingSlash(t *testing.T) {
	r, _, now := setupTelemetryTest(t)
	req := httptest.NewRequest(http.MethodPost, "/api/telemetry/playback/", strings.NewReader(validPlaybackReport(now)))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
}

func TestPlaybackTelemetryIdempotency(t *testing.T) {
	r, recorder, now := setupTelemetryTest(t)
	if got := postPlayback(r, validPlaybackReport(now)); got.Code != http.StatusAccepted {
		t.Fatal(got.Code)
	}
	before := len(recorder.Ended())
	duplicate := postPlayback(r, validPlaybackReport(now))
	if duplicate.Code != http.StatusAccepted || !strings.Contains(duplicate.Body.String(), `"duplicate":true`) {
		t.Fatalf("duplicate = %d %s", duplicate.Code, duplicate.Body.String())
	}
	if len(recorder.Ended()) != before {
		t.Fatal("duplicate reconstructed another trace")
	}
	conflict := postPlayback(r, strings.Replace(validPlaybackReport(now), `"completed":true`, `"completed":false`, 1))
	if conflict.Code != http.StatusConflict {
		t.Fatalf("conflict status = %d", conflict.Code)
	}
}

func TestPlaybackTelemetryStrictValidation(t *testing.T) {
	now := time.Date(2026, 9, 18, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name, body string
		status     int
	}{
		{"unknown field", strings.Replace(validPlaybackReport(now), `"schemaVersion":1`, `"schemaVersion":1,"extra":true`, 1), http.StatusBadRequest},
		{"null required number", strings.Replace(validPlaybackReport(now), `"traceEndOffsetMs":3000`, `"traceEndOffsetMs":null`, 1), http.StatusUnprocessableEntity},
		{"trailing value", validPlaybackReport(now) + ` {}`, http.StatusBadRequest},
		{"overlapping timelines", strings.Replace(validPlaybackReport(now), `"startOffsetMs":2000,"endOffsetMs":2500`, `"startOffsetMs":1000,"endOffsetMs":2500`, 1), http.StatusUnprocessableEntity},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r, recorder, _ := setupTelemetryTest(t)
			rec := postPlayback(r, tc.body)
			if rec.Code != tc.status {
				t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
			}
			if len(recorder.Ended()) != 0 {
				t.Fatal("invalid report produced reconstructed playback spans")
			}
			incoming, err := filepath.Glob(filepath.Join(common.AppDir, "telemetry", "playback", "2026-09-18", "incoming", "*.json"))
			if err != nil || len(incoming) != 1 {
				t.Fatalf("incoming reports = %v, err = %v", incoming, err)
			}
			raw, err := os.ReadFile(incoming[0])
			if err != nil || string(raw) != tc.body {
				t.Fatalf("raw rejected report was not preserved: err=%v", err)
			}
			accepted, err := filepath.Glob(filepath.Join(common.AppDir, "telemetry", "playback", "2026-09-18", "*.json"))
			if err != nil || len(accepted) != 0 {
				t.Fatalf("validated reports = %v, err = %v", accepted, err)
			}
		})
	}
}

func TestPlaybackTelemetryContentHeaders(t *testing.T) {
	r, _, now := setupTelemetryTest(t)
	for _, tc := range []struct{ contentType, encoding string }{{"text/plain", ""}, {"application/json", "gzip"}} {
		req := httptest.NewRequest(http.MethodPost, "/api/telemetry/playback", strings.NewReader(validPlaybackReport(now)))
		req.Header.Set("Content-Type", tc.contentType)
		if tc.encoding != "" {
			req.Header.Set("Content-Encoding", tc.encoding)
		}
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnsupportedMediaType {
			t.Fatalf("headers %q/%q status = %d", tc.contentType, tc.encoding, rec.Code)
		}
	}
}
