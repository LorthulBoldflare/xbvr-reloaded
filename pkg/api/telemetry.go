package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/xbapps/xbvr/pkg/common"
	. "github.com/xbapps/xbvr/pkg/otel"
)

const (
	maxPlaybackDurationMs = 24 * 60 * 60 * 1000
	maxPlaybackEpochs     = 128
	maxPlaybackTimelines  = 512
	maxTimelineSamples    = 64
	maxPlaybackString     = 2048
	maxPlaybackShort      = 128
)

var (
	playbackPersistMu sync.Mutex
	playbackTracer    = otel.Tracer("xbvr.webxr.playback")
	playbackNow       = time.Now
)

type TelemetryResource struct{}

func (TelemetryResource) RegisterRoutes(g *gin.RouterGroup) {
	RR{G: g}.POST("/playback", receivePlaybackTelemetry)
}

type PlaybackTraceReportV1 struct {
	SchemaVersion      *int           `json:"schemaVersion"`
	ReportID           string         `json:"reportId"`
	XRSessionID        string         `json:"xrSessionId"`
	TimeOriginUnixMs   *float64       `json:"timeOriginUnixMs"`
	TraceStartOffsetMs *float64       `json:"traceStartOffsetMs"`
	TraceEndOffsetMs   *float64       `json:"traceEndOffsetMs"`
	SentAtUnixMs       *float64       `json:"sentAtUnixMs"`
	Completed          *bool          `json:"completed"`
	EndReason          string         `json:"endReason"`
	XR                 *XRContextV1   `json:"xr"`
	Lifecycle          *XRLifecycleV1 `json:"lifecycle"`
	MediaEpochs        []MediaEpochV1 `json:"mediaEpochs"`
}

type XRContextV1 struct {
	Mode                string    `json:"mode"`
	UserAgent           string    `json:"userAgent"`
	ReferenceSpace      string    `json:"referenceSpace"`
	EnabledFeatures     []string  `json:"enabledFeatures"`
	SupportedFrameRates []float64 `json:"supportedFrameRates"`
}

type XRLifecycleV1 struct {
	EnteredOffsetMs           *float64 `json:"enteredOffsetMs"`
	EndRequestedOffsetMs      *float64 `json:"endRequestedOffsetMs"`
	RuntimeEndedOffsetMs      *float64 `json:"runtimeEndedOffsetMs"`
	ApplicationExitedOffsetMs *float64 `json:"applicationExitedOffsetMs"`
	DisposedOffsetMs          *float64 `json:"disposedOffsetMs"`
}

type MediaEpochV1 struct {
	Generation    *int             `json:"generation"`
	PlaybackID    string           `json:"playbackId"`
	StartOffsetMs *float64         `json:"startOffsetMs"`
	EndOffsetMs   *float64         `json:"endOffsetMs"`
	EndReason     string           `json:"endReason"`
	Media         *MediaIdentityV1 `json:"media"`
	Timelines     []TimelineV1     `json:"timelines"`
}

type MediaIdentityV1 struct {
	SceneID        *string  `json:"sceneId"`
	ScenePK        *int64   `json:"scenePk"`
	FileID         *int64   `json:"fileId"`
	Filename       string   `json:"filename"`
	DurationSec    *float64 `json:"durationSec"`
	Width          *int     `json:"width"`
	Height         *int     `json:"height"`
	Codec          string   `json:"codec"`
	SourceFPS      *float64 `json:"sourceFps"`
	BitrateBPS     *int64   `json:"bitrateBps"`
	FileProjection string   `json:"fileProjection"`
}

type TimelineV1 struct {
	Sequence          *int                  `json:"sequence"`
	Kind              string                `json:"kind"`
	StartOffsetMs     *float64              `json:"startOffsetMs"`
	EndOffsetMs       *float64              `json:"endOffsetMs"`
	MediaTimeStartSec *float64              `json:"mediaTimeStartSec"`
	MediaTimeEndSec   *float64              `json:"mediaTimeEndSec"`
	StartReason       string                `json:"startReason"`
	EndReason         string                `json:"endReason"`
	Settings          *EffectiveSettingsV1  `json:"settings"`
	Performance       *PerformanceSummaryV1 `json:"performance"`
	Transfer          *BufferTransferV1     `json:"transfer"`
	Samples           []TimelineSampleV1    `json:"samples"`
	DroppedSamples    *int                  `json:"droppedSamples"`
}

// EffectiveSettingsV1 is deliberately closed: clients cannot inject arbitrary
// span attributes. Nullable values represent settings unavailable at runtime.
type EffectiveSettingsV1 struct {
	FileProjection       string   `json:"fileProjection"`
	ProjectionOverride   *string  `json:"projectionOverride"`
	EffectiveProjection  string   `json:"effectiveProjection"`
	FisheyeFOV           *float64 `json:"fisheyeFov"`
	Zoom                 *float64 `json:"zoom"`
	RefreshPreference    string   `json:"refreshPreference"`
	RequestedRate        *float64 `json:"requestedRate"`
	ActualSessionRate    *float64 `json:"actualSessionRate"`
	RenderScaleRequested *float64 `json:"renderScaleRequested"`
	RenderScaleEffective *float64 `json:"renderScaleEffective"`
	MSAARequested        *bool    `json:"msaaRequested"`
	MSAAEffective        *bool    `json:"msaaEffective"`
	FoveationRequested   *bool    `json:"foveationRequested"`
	FoveationEffective   *float64 `json:"foveationEffective"`
	Anisotropy           *bool    `json:"anisotropy"`
	Mipmap               *bool    `json:"mipmap"`
	Sharpening           *float64 `json:"sharpening"`
	ARTransparency       *bool    `json:"arTransparency"`
	EffectiveOpacity     *float64 `json:"effectiveOpacity"`
	PlaybackRate         *float64 `json:"playbackRate"`
}

type PerformanceSummaryV1 struct {
	ActualFPS              *float64 `json:"actualFps"`
	AverageFrameMs         *float64 `json:"averageFrameMs"`
	P95FrameMsMax          *float64 `json:"p95FrameMsMax"`
	WorstFrameMs           *float64 `json:"worstFrameMs"`
	FrameCount             *int64   `json:"frameCount"`
	ElapsedMs              *float64 `json:"elapsedMs"`
	PresentedFPS           *float64 `json:"presentedFps"`
	SkippedPresentedFrames *int64   `json:"skippedPresentedFrames"`
	DroppedFrames          *int64   `json:"droppedFrames"`
	TotalFrames            *int64   `json:"totalFrames"`
	DroppedRatio           *float64 `json:"droppedRatio"`
	ProcessingMs           *float64 `json:"processingMs"`
}

type BufferTransferV1 struct {
	Source            string   `json:"source"`
	Estimated         *bool    `json:"estimated"`
	Bytes             *int64   `json:"bytes"`
	DurationMs        *float64 `json:"durationMs"`
	BitsPerSecond     *float64 `json:"bitsPerSecond"`
	BufferedGainSec   *float64 `json:"bufferedGainSec"`
	FillRate          *float64 `json:"fillRate"`
	RequestCount      *int     `json:"requestCount"`
	UnavailableReason *string  `json:"unavailableReason"`
}

type TimelineSampleV1 struct {
	AtOffsetMs             *float64 `json:"atOffsetMs"`
	Partial                *bool    `json:"partial"`
	ActualFPS              *float64 `json:"actualFps"`
	AverageFrameMs         *float64 `json:"averageFrameMs"`
	P95FrameMs             *float64 `json:"p95FrameMs"`
	WorstFrameMs           *float64 `json:"worstFrameMs"`
	FrameCount             *int64   `json:"frameCount"`
	ElapsedMs              *float64 `json:"elapsedMs"`
	PresentedFPS           *float64 `json:"presentedFps"`
	SkippedPresentedFrames *int64   `json:"skippedPresentedFrames"`
	DroppedFrames          *int64   `json:"droppedFrames"`
	TotalFrames            *int64   `json:"totalFrames"`
	DroppedRatio           *float64 `json:"droppedRatio"`
	ProcessingMs           *float64 `json:"processingMs"`
}

type playbackServerMetadata struct {
	ReceivedAt       time.Time            `json:"receivedAt"`
	PayloadDigest    string               `json:"payloadDigest"`
	PlayedSeconds    float64              `json:"playedSeconds"`
	BufferingSeconds float64              `json:"bufferingSeconds"`
	ClockSkewMs      float64              `json:"clockSkewMs"`
	OTel             playbackOTelMetadata `json:"otel"`
}

type playbackOTelMetadata struct {
	Attempted bool   `json:"attempted"`
	TraceID   string `json:"traceId"`
	Error     string `json:"error"`
}

type persistedPlaybackReport struct {
	Report PlaybackTraceReportV1  `json:"report"`
	Server playbackServerMetadata `json:"server"`
}

type playbackAcceptance struct {
	Accepted      bool   `json:"accepted"`
	Duplicate     bool   `json:"duplicate"`
	ReportID      string `json:"reportId"`
	Persisted     bool   `json:"persisted"`
	OTelAttempted bool   `json:"otelAttempted"`
	TraceID       string `json:"traceId"`
}

type playbackPayloadSummary struct {
	Epochs, Timelines, Playing, Buffering, Samples int
	FileIDs                                        []int64
	SceneIDs                                       []string
}

func receivePlaybackTelemetry(c *gin.Context) {
	ctx := c.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.receivePlaybackTelemetry")
	defer span.End()
	span.SetAttributes(attribute.String("telemetry.ingestion.stage", "headers"))

	span.SetAttributes(attribute.String("telemetry.ingestion.stage", "body_read"))
	rawBody, err := io.ReadAll(c.Request.Body)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			APIError(c, http.StatusRequestEntityTooLarge, errors.New("telemetry report exceeds 256 KiB"))
			return
		}
		APIError(c, http.StatusBadRequest, fmt.Errorf("failed to read request body: %w", err))
		return
	}
	receivedAt := playbackNow().UTC()
	rawDigestBytes := sha256.Sum256(rawBody)
	rawDigest := hex.EncodeToString(rawDigestBytes[:])
	span.SetAttributes(
		attribute.String("telemetry.ingestion.stage", "raw_archive"),
		attribute.Int("telemetry.payload.bytes", len(rawBody)),
		attribute.String("telemetry.payload.sha256", rawDigest),
		attribute.String("telemetry.received_at", receivedAt.Format(time.RFC3339Nano)),
	)
	rawPath, err := persistRawPlaybackPayload(ctx, receivedAt, rawDigest, rawBody)
	if err != nil {
		span.SetAttributes(attribute.Bool("telemetry.raw.persisted", false), attribute.String("telemetry.raw.persistence_error", boundedError(err)))
		slog.ErrorContext(ctx, "Failed to archive raw playback telemetry", "payload_sha256", rawDigest, "error", err)
		APIError(c, http.StatusInternalServerError, errors.New("failed to archive raw telemetry report"))
		return
	}
	span.SetAttributes(attribute.Bool("telemetry.raw.persisted", true), attribute.String("telemetry.raw.path", rawPath))
	if enc := strings.TrimSpace(c.GetHeader("Content-Encoding")); enc != "" && !strings.EqualFold(enc, "identity") {
		span.SetAttributes(attribute.String("telemetry.rejection.reason", "unsupported_content_encoding"), attribute.String("http.request.content_encoding", enc))
		APIError(c, http.StatusUnsupportedMediaType, errors.New("unsupported Content-Encoding"))
		return
	}
	mediaType, _, err := mime.ParseMediaType(c.GetHeader("Content-Type"))
	if err != nil || !strings.EqualFold(mediaType, "application/json") {
		span.SetAttributes(attribute.String("telemetry.rejection.reason", "unsupported_content_type"), attribute.String("http.request.content_type", c.GetHeader("Content-Type")))
		APIError(c, http.StatusUnsupportedMediaType, errors.New("Content-Type must be application/json"))
		return
	}
	if !utf8.Valid(rawBody) {
		span.SetAttributes(attribute.String("telemetry.rejection.reason", "invalid_utf8"))
		APIError(c, http.StatusBadRequest, errors.New("request body is not valid UTF-8"))
		return
	}
	var report PlaybackTraceReportV1
	span.SetAttributes(attribute.String("telemetry.ingestion.stage", "json_decode"))
	dec := json.NewDecoder(bytes.NewReader(rawBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&report); err != nil {
		span.SetAttributes(attribute.Bool("telemetry.json.decoded", false), attribute.String("telemetry.rejection.reason", "invalid_json"), attribute.String("telemetry.validation.error", boundedError(err)))
		APIError(c, http.StatusBadRequest, fmt.Errorf("invalid JSON: %w", err))
		return
	}
	if err := requireJSONEOF(dec); err != nil {
		span.SetAttributes(attribute.Bool("telemetry.json.decoded", false), attribute.String("telemetry.rejection.reason", "trailing_json"), attribute.String("telemetry.validation.error", boundedError(err)))
		APIError(c, http.StatusBadRequest, err)
		return
	}
	span.SetAttributes(attribute.Bool("telemetry.json.decoded", true), attribute.String("telemetry.ingestion.stage", "semantic_validation"))
	setPlaybackReportAttributes(span, &report)
	computed, err := validatePlaybackReport(&report, receivedAt)
	if err != nil {
		span.SetAttributes(attribute.Bool("telemetry.validation.passed", false), attribute.String("telemetry.rejection.reason", "semantic_validation"), attribute.String("telemetry.validation.error", boundedError(err)))
		APIError(c, http.StatusUnprocessableEntity, err)
		return
	}
	span.SetAttributes(
		attribute.Bool("telemetry.validation.passed", true),
		attribute.String("telemetry.ingestion.stage", "validated_persistence"),
		attribute.Float64("playback.played_seconds", computed.playedSeconds),
		attribute.Float64("playback.buffering_seconds", computed.bufferingSeconds),
	)

	canonical, err := json.Marshal(report)
	if err != nil {
		APIError(c, http.StatusInternalServerError, err)
		return
	}
	digestBytes := sha256.Sum256(canonical)
	digest := hex.EncodeToString(digestBytes[:])
	stored := persistedPlaybackReport{
		Report: report,
		Server: playbackServerMetadata{
			ReceivedAt: receivedAt, PayloadDigest: digest,
			PlayedSeconds: computed.playedSeconds, BufferingSeconds: computed.bufferingSeconds,
			ClockSkewMs: float64(receivedAt.UnixMilli()) - *report.SentAtUnixMs,
		},
	}

	path, duplicate, existing, err := persistPlaybackReport(ctx, &stored)
	if err != nil {
		if errors.Is(err, errPlaybackDigestConflict) {
			APIError(c, http.StatusConflict, err)
			return
		}
		slog.ErrorContext(ctx, "Failed to persist playback telemetry", "report_id", report.ReportID, "error", err)
		APIError(c, http.StatusInternalServerError, errors.New("failed to persist telemetry report"))
		return
	}
	span.SetAttributes(attribute.Bool("telemetry.report.persisted", true), attribute.Bool("telemetry.report.duplicate", duplicate), attribute.String("telemetry.report.path", path))
	if duplicate {
		span.SetAttributes(attribute.String("telemetry.ingestion.stage", "complete"), attribute.Bool("telemetry.accepted", true), attribute.String("telemetry.otel.trace_id", existing.Server.OTel.TraceID))
		c.JSON(http.StatusAccepted, playbackAcceptance{true, true, report.ReportID, true, existing.Server.OTel.Attempted, existing.Server.OTel.TraceID})
		return
	}

	traceID, otelErr := reconstructPlaybackTrace(ctx, &stored)
	otelAttempted := traceID != "" || otelErr != nil
	stored.Server.OTel = playbackOTelMetadata{Attempted: otelAttempted, TraceID: traceID}
	if otelErr != nil {
		stored.Server.OTel.Error = boundedError(otelErr)
		slog.WarnContext(ctx, "Playback telemetry trace reconstruction failed", "report_id", report.ReportID, "error", otelErr)
	}
	if err := replacePlaybackReport(ctx, path, &stored); err != nil {
		// The authoritative pre-OTel report is already durable. Metadata update
		// failure cannot turn acceptance into failure or trigger another export.
		slog.WarnContext(ctx, "Failed to update playback telemetry OTel metadata", "report_id", report.ReportID, "error", err)
	}
	span.SetAttributes(
		attribute.String("telemetry.ingestion.stage", "complete"), attribute.Bool("telemetry.accepted", true),
		attribute.Bool("telemetry.otel.attempted", otelAttempted), attribute.String("telemetry.otel.trace_id", traceID),
	)
	if otelErr != nil {
		span.SetAttributes(attribute.String("telemetry.otel.error", boundedError(otelErr)))
	}
	c.JSON(http.StatusAccepted, playbackAcceptance{true, false, report.ReportID, true, otelAttempted, traceID})
}

func setPlaybackReportAttributes(span trace.Span, report *PlaybackTraceReportV1) {
	attrs := []attribute.KeyValue{
		attribute.String("telemetry.report_id", report.ReportID), attribute.String("telemetry.xr_session_id", report.XRSessionID),
		attribute.String("playback.end_reason", report.EndReason), attribute.Int("playback.media_epoch_count", len(report.MediaEpochs)),
	}
	if report.SchemaVersion != nil {
		attrs = append(attrs, attribute.Int("telemetry.schema_version", *report.SchemaVersion))
	}
	if report.Completed != nil {
		attrs = append(attrs, attribute.Bool("playback.completed", *report.Completed))
	}
	attrs = appendOptionalFloat(attrs, "telemetry.time_origin_unix_ms", report.TimeOriginUnixMs)
	attrs = appendOptionalFloat(attrs, "telemetry.trace_start_offset_ms", report.TraceStartOffsetMs)
	attrs = appendOptionalFloat(attrs, "telemetry.trace_end_offset_ms", report.TraceEndOffsetMs)
	attrs = appendOptionalFloat(attrs, "telemetry.sent_at_unix_ms", report.SentAtUnixMs)
	if report.XR != nil {
		attrs = append(attrs,
			attribute.String("xr.mode", report.XR.Mode), attribute.String("xr.reference_space", report.XR.ReferenceSpace),
			attribute.StringSlice("xr.enabled_features", report.XR.EnabledFeatures), attribute.Float64Slice("xr.supported_frame_rates", report.XR.SupportedFrameRates),
			attribute.String("client.user_agent", report.XR.UserAgent),
		)
	}
	if report.Lifecycle != nil {
		attrs = appendOptionalFloat(attrs, "xr.entered_offset_ms", report.Lifecycle.EnteredOffsetMs)
		attrs = appendOptionalFloat(attrs, "xr.end_requested_offset_ms", report.Lifecycle.EndRequestedOffsetMs)
		attrs = appendOptionalFloat(attrs, "xr.runtime_ended_offset_ms", report.Lifecycle.RuntimeEndedOffsetMs)
		attrs = appendOptionalFloat(attrs, "xr.application_exited_offset_ms", report.Lifecycle.ApplicationExitedOffsetMs)
		attrs = appendOptionalFloat(attrs, "xr.disposed_offset_ms", report.Lifecycle.DisposedOffsetMs)
	}
	summary := summarizePlaybackPayload(report)
	attrs = append(attrs,
		attribute.Int("playback.timeline_count", summary.Timelines), attribute.Int("playback.playing_timeline_count", summary.Playing),
		attribute.Int("playback.buffering_timeline_count", summary.Buffering), attribute.Int("playback.performance_sample_count", summary.Samples),
		attribute.Int64Slice("playback.file_ids", summary.FileIDs), attribute.StringSlice("playback.scene_ids", summary.SceneIDs),
	)
	span.SetAttributes(attrs...)
}

func summarizePlaybackPayload(report *PlaybackTraceReportV1) playbackPayloadSummary {
	summary := playbackPayloadSummary{Epochs: len(report.MediaEpochs)}
	files := map[int64]struct{}{}
	scenes := map[string]struct{}{}
	for _, epoch := range report.MediaEpochs {
		if epoch.Media != nil {
			if epoch.Media.FileID != nil {
				files[*epoch.Media.FileID] = struct{}{}
			}
			if epoch.Media.SceneID != nil {
				scenes[*epoch.Media.SceneID] = struct{}{}
			}
		}
		for _, timeline := range epoch.Timelines {
			summary.Timelines++
			summary.Samples += len(timeline.Samples)
			switch timeline.Kind {
			case "playing":
				summary.Playing++
			case "buffering":
				summary.Buffering++
			}
		}
	}
	for id := range files {
		summary.FileIDs = append(summary.FileIDs, id)
	}
	for id := range scenes {
		summary.SceneIDs = append(summary.SceneIDs, id)
	}
	slices.Sort(summary.FileIDs)
	slices.Sort(summary.SceneIDs)
	return summary
}

func persistRawPlaybackPayload(ctx context.Context, receivedAt time.Time, digest string, raw []byte) (string, error) {
	_, span := XBVRTrace.Start(ctx, "api.persistRawPlaybackPayload")
	defer span.End()
	playbackPersistMu.Lock()
	defer playbackPersistMu.Unlock()
	dir := filepath.Join(common.AppDir, "telemetry", "playback", receivedAt.Format("2006-01-02"), "incoming")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return "", err
	}
	name := fmt.Sprintf("%s-%s.json", receivedAt.Format("150405.000000000"), digest[:16])
	path := filepath.Join(dir, name)
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, os.ErrExist) {
		return path, nil
	}
	if err != nil {
		return "", err
	}
	if _, err := file.Write(raw); err != nil {
		file.Close()
		os.Remove(path)
		return "", err
	}
	if err := file.Sync(); err != nil {
		file.Close()
		os.Remove(path)
		return "", err
	}
	if err := file.Close(); err != nil {
		os.Remove(path)
		return "", err
	}
	d, err := os.Open(dir)
	if err != nil {
		return "", err
	}
	defer d.Close()
	if err := d.Sync(); err != nil {
		return "", err
	}
	return path, nil
}

func requireJSONEOF(dec *json.Decoder) error {
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		if err == nil {
			return errors.New("invalid JSON: trailing value")
		}
		return fmt.Errorf("invalid JSON: %w", err)
	}
	return nil
}

type playbackComputed struct {
	traceStart, traceEnd            time.Time
	playedSeconds, bufferingSeconds float64
}

func validatePlaybackReport(report *PlaybackTraceReportV1, now time.Time) (playbackComputed, error) {
	var out playbackComputed
	if report.SchemaVersion == nil || *report.SchemaVersion != 1 {
		return out, errors.New("schemaVersion must be 1")
	}
	if !canonicalUUID(report.ReportID) || !canonicalUUID(report.XRSessionID) {
		return out, errors.New("reportId and xrSessionId must be UUIDs")
	}
	if report.Completed == nil || report.TimeOriginUnixMs == nil || report.TraceStartOffsetMs == nil || report.TraceEndOffsetMs == nil || report.SentAtUnixMs == nil {
		return out, errors.New("required report fields cannot be null or absent")
	}
	if !oneOf(report.EndReason, "runtime_end", "application_exit", "unmount_timeout", "pagehide", "media_error") {
		return out, errors.New("invalid endReason")
	}
	if report.XR == nil || report.Lifecycle == nil || report.MediaEpochs == nil {
		return out, errors.New("xr, lifecycle, and mediaEpochs are required")
	}
	if err := validOffset(*report.TraceStartOffsetMs); err != nil {
		return out, fmt.Errorf("traceStartOffsetMs: %w", err)
	}
	if err := validOffset(*report.TraceEndOffsetMs); err != nil {
		return out, fmt.Errorf("traceEndOffsetMs: %w", err)
	}
	if *report.TraceEndOffsetMs < *report.TraceStartOffsetMs || *report.TraceEndOffsetMs-*report.TraceStartOffsetMs > maxPlaybackDurationMs {
		return out, errors.New("trace duration is invalid or exceeds 24 hours")
	}
	start, err := timestampFromOffset(*report.TimeOriginUnixMs, *report.TraceStartOffsetMs)
	if err != nil {
		return out, fmt.Errorf("trace start: %w", err)
	}
	end, err := timestampFromOffset(*report.TimeOriginUnixMs, *report.TraceEndOffsetMs)
	if err != nil {
		return out, fmt.Errorf("trace end: %w", err)
	}
	sentAt, err := timestampFromOffset(*report.SentAtUnixMs, 0)
	if err != nil || end.After(now.Add(10*time.Minute)) || sentAt.After(now.Add(10*time.Minute)) || start.Before(now.Add(-7*24*time.Hour)) {
		return out, errors.New("report timestamp is outside the accepted clock window")
	}
	out.traceStart, out.traceEnd = start, end
	if err := validateXR(report.XR); err != nil {
		return out, err
	}
	if err := validateLifecycle(report.Lifecycle, *report.TraceStartOffsetMs, *report.TraceEndOffsetMs); err != nil {
		return out, err
	}
	if len(report.MediaEpochs) > maxPlaybackEpochs {
		return out, errors.New("too many media epochs")
	}

	totalTimelines := 0
	lastGeneration := math.MinInt
	previousEpochEnd := *report.TraceStartOffsetMs
	sequences := map[int]struct{}{}
	for i := range report.MediaEpochs {
		epoch := &report.MediaEpochs[i]
		if epoch.Generation == nil || *epoch.Generation <= lastGeneration {
			return out, errors.New("media generations must be present and strictly increasing")
		}
		lastGeneration = *epoch.Generation
		if epoch.StartOffsetMs == nil || epoch.EndOffsetMs == nil || *epoch.StartOffsetMs < *report.TraceStartOffsetMs || *epoch.StartOffsetMs < previousEpochEnd || *epoch.EndOffsetMs > *report.TraceEndOffsetMs || *epoch.EndOffsetMs < *epoch.StartOffsetMs {
			return out, errors.New("media epoch is outside trace bounds")
		}
		previousEpochEnd = *epoch.EndOffsetMs
		if !canonicalUUID(epoch.PlaybackID) {
			return out, errors.New("playbackId must be a UUID")
		}
		if !oneOf(epoch.EndReason, "source_change", "xr_end", "unmount", "media_error") {
			return out, errors.New("invalid media epoch endReason")
		}
		if err := validateMedia(epoch.Media); err != nil {
			return out, err
		}
		totalTimelines += len(epoch.Timelines)
		if totalTimelines > maxPlaybackTimelines {
			return out, errors.New("too many timelines")
		}
		slices.SortFunc(epoch.Timelines, func(a, b TimelineV1) int {
			if a.StartOffsetMs == nil || b.StartOffsetMs == nil {
				return 0
			}
			if c := cmpFloat(*a.StartOffsetMs, *b.StartOffsetMs); c != 0 {
				return c
			}
			if a.Sequence == nil || b.Sequence == nil {
				return 0
			}
			return *a.Sequence - *b.Sequence
		})
		previousEnd := *epoch.StartOffsetMs
		for j := range epoch.Timelines {
			timeline := &epoch.Timelines[j]
			if timeline.Sequence == nil {
				return out, errors.New("timeline sequence is required")
			}
			if _, exists := sequences[*timeline.Sequence]; exists {
				return out, errors.New("timeline sequences must be unique")
			}
			sequences[*timeline.Sequence] = struct{}{}
			if err := validateTimeline(timeline, *epoch.StartOffsetMs, *epoch.EndOffsetMs, previousEnd); err != nil {
				return out, err
			}
			previousEnd = *timeline.EndOffsetMs
			duration := (*timeline.EndOffsetMs - *timeline.StartOffsetMs) / 1000
			if timeline.Kind == "playing" {
				out.playedSeconds += duration
			} else {
				out.bufferingSeconds += duration
			}
		}
	}
	return out, nil
}

func validateXR(xr *XRContextV1) error {
	if !oneOf(xr.Mode, "vr", "ar") || !validString(xr.UserAgent, maxPlaybackString) || !validString(xr.ReferenceSpace, maxPlaybackShort) {
		return errors.New("invalid XR context")
	}
	if xr.EnabledFeatures == nil || xr.SupportedFrameRates == nil {
		return errors.New("XR arrays are required")
	}
	if len(xr.EnabledFeatures) > 64 || len(xr.SupportedFrameRates) > 32 {
		return errors.New("XR arrays exceed limits")
	}
	for _, s := range xr.EnabledFeatures {
		if !validString(s, maxPlaybackShort) {
			return errors.New("invalid XR feature")
		}
	}
	for _, n := range xr.SupportedFrameRates {
		if !inRange(n, 1, 1000) {
			return errors.New("invalid supported frame rate")
		}
	}
	return nil
}

func validateLifecycle(l *XRLifecycleV1, start, end float64) error {
	if l.EnteredOffsetMs == nil {
		return errors.New("lifecycle enteredOffsetMs is required")
	}
	for _, value := range []*float64{l.EnteredOffsetMs, l.EndRequestedOffsetMs, l.RuntimeEndedOffsetMs, l.ApplicationExitedOffsetMs, l.DisposedOffsetMs} {
		if value != nil && (!finite(*value) || *value < start || *value > end) {
			return errors.New("lifecycle offset is outside trace bounds")
		}
	}
	return nil
}

func validateMedia(m *MediaIdentityV1) error {
	if m == nil || m.FileID == nil || *m.FileID <= 0 || !validString(m.Filename, 512) || strings.ContainsAny(m.Filename, `/\\`) || strings.Contains(m.Filename, "://") {
		return errors.New("invalid media identity or filename")
	}
	if m.SceneID != nil && !validString(*m.SceneID, maxPlaybackShort) {
		return errors.New("invalid sceneId")
	}
	if m.ScenePK != nil && *m.ScenePK <= 0 {
		return errors.New("invalid scenePk")
	}
	if m.DurationSec != nil && !inRange(*m.DurationSec, 0, 7*24*60*60) {
		return errors.New("invalid media duration")
	}
	if (m.Width != nil && (*m.Width <= 0 || *m.Width > 32768)) || (m.Height != nil && (*m.Height <= 0 || *m.Height > 32768)) {
		return errors.New("invalid media resolution")
	}
	if !validString(m.Codec, maxPlaybackShort) || !validString(m.FileProjection, maxPlaybackShort) {
		return errors.New("invalid media strings")
	}
	if m.SourceFPS != nil && !inRange(*m.SourceFPS, 0, 1000) {
		return errors.New("invalid source FPS")
	}
	if m.BitrateBPS != nil && (*m.BitrateBPS < 0 || *m.BitrateBPS > 10_000_000_000) {
		return errors.New("invalid bitrate")
	}
	return nil
}

func validateTimeline(t *TimelineV1, epochStart, epochEnd, previousEnd float64) error {
	if !oneOf(t.Kind, "playing", "buffering") || t.StartOffsetMs == nil || t.EndOffsetMs == nil || t.MediaTimeStartSec == nil || t.MediaTimeEndSec == nil || t.DroppedSamples == nil {
		return errors.New("timeline required fields are missing")
	}
	if *t.StartOffsetMs < epochStart || *t.EndOffsetMs > epochEnd || *t.EndOffsetMs < *t.StartOffsetMs || *t.StartOffsetMs < previousEnd {
		return errors.New("timelines overlap or are outside epoch bounds")
	}
	if !inRange(*t.MediaTimeStartSec, 0, 7*24*60*60) || !inRange(*t.MediaTimeEndSec, 0, 7*24*60*60) || *t.DroppedSamples < 0 {
		return errors.New("invalid timeline counters or media time")
	}
	if !validString(t.StartReason, maxPlaybackShort) || !validString(t.EndReason, maxPlaybackShort) {
		return errors.New("invalid timeline reason")
	}
	if len(t.Samples) > maxTimelineSamples {
		return errors.New("too many timeline samples")
	}
	if t.Kind == "playing" && t.Transfer != nil {
		return errors.New("playing timeline cannot have transfer data")
	}
	if t.Kind == "buffering" && t.Settings != nil {
		return errors.New("buffering timeline cannot have effective settings")
	}
	if err := validateSettings(t.Settings); err != nil {
		return err
	}
	if err := validatePerformance(t.Performance); err != nil {
		return err
	}
	if err := validateTransfer(t.Transfer); err != nil {
		return err
	}
	for i := range t.Samples {
		if err := validateSample(&t.Samples[i], *t.StartOffsetMs, *t.EndOffsetMs); err != nil {
			return err
		}
	}
	return nil
}

func validateSettings(s *EffectiveSettingsV1) error {
	if s == nil {
		return nil
	}
	if s.Zoom == nil || s.RenderScaleRequested == nil || s.RenderScaleEffective == nil || s.MSAARequested == nil || s.MSAAEffective == nil || s.FoveationRequested == nil || s.Anisotropy == nil || s.Mipmap == nil || s.Sharpening == nil || s.ARTransparency == nil || s.EffectiveOpacity == nil || s.PlaybackRate == nil {
		return errors.New("effective setting fields cannot be null or absent")
	}
	for _, value := range []string{s.FileProjection, s.EffectiveProjection, s.RefreshPreference} {
		if !validString(value, maxPlaybackShort) {
			return errors.New("invalid effective setting string")
		}
	}
	if s.ProjectionOverride != nil && !validString(*s.ProjectionOverride, maxPlaybackShort) {
		return errors.New("invalid projection override")
	}
	if s.Zoom != nil && !inRange(*s.Zoom, -1000, 1000) {
		return errors.New("invalid zoom setting")
	}
	for _, value := range []*float64{s.FisheyeFOV, s.RequestedRate, s.ActualSessionRate, s.RenderScaleRequested, s.RenderScaleEffective, s.FoveationEffective, s.Sharpening, s.PlaybackRate} {
		if value != nil && !inRange(*value, 0, 1000) {
			return errors.New("invalid effective numeric setting")
		}
	}
	if s.EffectiveOpacity != nil && !inRange(*s.EffectiveOpacity, 0, 1) {
		return errors.New("invalid effective opacity")
	}
	return nil
}

func validatePerformance(p *PerformanceSummaryV1) error {
	if p == nil {
		return nil
	}
	for _, value := range []*float64{p.ActualFPS, p.AverageFrameMs, p.P95FrameMsMax, p.WorstFrameMs, p.ElapsedMs, p.PresentedFPS, p.ProcessingMs} {
		if value != nil && !inRange(*value, 0, maxPlaybackDurationMs) {
			return errors.New("invalid performance value")
		}
	}
	for _, value := range []*int64{p.FrameCount, p.SkippedPresentedFrames, p.DroppedFrames, p.TotalFrames} {
		if value != nil && (*value < 0 || *value > 1_000_000_000) {
			return errors.New("invalid frame counter")
		}
	}
	if p.DroppedRatio != nil && !inRange(*p.DroppedRatio, 0, 1) {
		return errors.New("invalid dropped ratio")
	}
	if p.DroppedFrames != nil && p.TotalFrames != nil && *p.DroppedFrames > *p.TotalFrames {
		return errors.New("dropped frames exceed total frames")
	}
	return nil
}

func validateTransfer(t *BufferTransferV1) error {
	if t == nil {
		return nil
	}
	if !oneOf(t.Source, "resource_timing", "buffer_growth", "unavailable") || t.Estimated == nil || t.BufferedGainSec == nil || t.RequestCount == nil {
		return errors.New("invalid transfer data")
	}
	if t.Bytes != nil && (*t.Bytes < 0 || *t.Bytes > 1<<50) {
		return errors.New("invalid transfer bytes")
	}
	for _, value := range []*float64{t.DurationMs, t.BitsPerSecond, t.BufferedGainSec, t.FillRate} {
		if value != nil && !inRange(*value, 0, 1e15) {
			return errors.New("invalid transfer value")
		}
	}
	if *t.RequestCount < 0 || *t.RequestCount > 100000 {
		return errors.New("invalid transfer request count")
	}
	if t.UnavailableReason != nil && !validString(*t.UnavailableReason, maxPlaybackShort) {
		return errors.New("invalid unavailable reason")
	}
	return nil
}

func validateSample(s *TimelineSampleV1, start, end float64) error {
	if s.AtOffsetMs == nil || s.Partial == nil || *s.AtOffsetMs < start || *s.AtOffsetMs > end {
		return errors.New("sample is outside timeline bounds")
	}
	p := PerformanceSummaryV1{ActualFPS: s.ActualFPS, AverageFrameMs: s.AverageFrameMs, P95FrameMsMax: s.P95FrameMs, WorstFrameMs: s.WorstFrameMs, FrameCount: s.FrameCount, ElapsedMs: s.ElapsedMs, PresentedFPS: s.PresentedFPS, SkippedPresentedFrames: s.SkippedPresentedFrames, DroppedFrames: s.DroppedFrames, TotalFrames: s.TotalFrames, DroppedRatio: s.DroppedRatio, ProcessingMs: s.ProcessingMs}
	return validatePerformance(&p)
}

var errPlaybackDigestConflict = errors.New("reportId already exists with a different payload")

func persistPlaybackReport(ctx context.Context, report *persistedPlaybackReport) (string, bool, persistedPlaybackReport, error) {
	ctx, span := XBVRTrace.Start(ctx, "api.persistPlaybackReport")
	defer span.End()
	playbackPersistMu.Lock()
	defer playbackPersistMu.Unlock()
	dir := filepath.Join(common.AppDir, "telemetry", "playback", report.Server.ReceivedAt.Format("2006-01-02"))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", false, persistedPlaybackReport{}, err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return "", false, persistedPlaybackReport{}, err
	}
	path := filepath.Join(dir, report.Report.ReportID+".json")
	if existing, found, err := findPlaybackReport(ctx, report.Report.ReportID); err != nil {
		return "", false, persistedPlaybackReport{}, err
	} else if found {
		if existing.Server.PayloadDigest != report.Server.PayloadDigest {
			return "", false, existing, errPlaybackDigestConflict
		}
		return playbackReportPath(existing), true, existing, nil
	}
	if err := writePlaybackFile(ctx, path, report, false); err != nil {
		if errors.Is(err, os.ErrExist) {
			existing, found, readErr := findPlaybackReport(ctx, report.Report.ReportID)
			if readErr != nil || !found {
				return "", false, persistedPlaybackReport{}, readErr
			}
			if existing.Server.PayloadDigest != report.Server.PayloadDigest {
				return "", false, existing, errPlaybackDigestConflict
			}
			return path, true, existing, nil
		}
		return "", false, persistedPlaybackReport{}, err
	}
	return path, false, persistedPlaybackReport{}, nil
}

func findPlaybackReport(ctx context.Context, reportID string) (persistedPlaybackReport, bool, error) {
	ctx, span := XBVRTrace.Start(ctx, "api.findPlaybackReport")
	defer span.End()
	var out persistedPlaybackReport
	pattern := filepath.Join(common.AppDir, "telemetry", "playback", "*", reportID+".json")
	matches, err := filepath.Glob(pattern)
	if err != nil || len(matches) == 0 {
		return out, false, err
	}
	if len(matches) != 1 {
		return out, false, errors.New("duplicate persisted report paths")
	}
	b, err := os.ReadFile(matches[0])
	if err != nil {
		return out, false, err
	}
	if err := json.Unmarshal(b, &out); err != nil {
		return out, false, err
	}
	return out, true, nil
}

func replacePlaybackReport(ctx context.Context, path string, report *persistedPlaybackReport) error {
	ctx, span := XBVRTrace.Start(ctx, "api.replacePlaybackReport")
	defer span.End()
	playbackPersistMu.Lock()
	defer playbackPersistMu.Unlock()
	return writePlaybackFile(ctx, path, report, true)
}

func writePlaybackFile(ctx context.Context, path string, report *persistedPlaybackReport, replace bool) error {
	_, span := XBVRTrace.Start(ctx, "api.writePlaybackFile")
	defer span.End()
	b, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	tmp, err := os.CreateTemp(filepath.Dir(path), ".playback-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if replace {
		if err := os.Rename(tmpName, path); err != nil {
			return err
		}
	} else {
		if err := os.Rename(tmpName, path); err != nil {
			return err
		}
	}
	d, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

func reconstructPlaybackTrace(ctx context.Context, stored *persistedPlaybackReport) (traceID string, err error) {
	// This intentionally does not use XBVRTrace: it is a separate historical
	// trace and must not parent to the ingestion request.
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("OTel reconstruction panic: %v", recovered)
		}
	}()
	report := &stored.Report
	start, _ := timestampFromOffset(*report.TimeOriginUnixMs, *report.TraceStartOffsetMs)
	end, _ := timestampFromOffset(*report.TimeOriginUnixMs, *report.TraceEndOffsetMs)
	rootCtx, root := playbackTracer.Start(context.WithoutCancel(ctx), "webxr.playback", trace.WithNewRoot(), trace.WithTimestamp(start))
	sc := root.SpanContext()
	if !sc.IsValid() || !root.IsRecording() {
		root.End(trace.WithTimestamp(end))
		return "", nil
	}
	traceID = sc.TraceID().String()
	fileIDs, sceneIDs := playbackIDs(report)
	playingCount, bufferingCount := 0, 0
	for _, epoch := range report.MediaEpochs {
		for _, timeline := range epoch.Timelines {
			if timeline.Kind == "playing" {
				playingCount++
			} else {
				bufferingCount++
			}
		}
	}
	root.SetAttributes(
		attribute.String("playback.report_id", report.ReportID), attribute.String("playback.xr_session_id", report.XRSessionID),
		attribute.Bool("playback.completed", *report.Completed), attribute.String("playback.end_reason", report.EndReason),
		attribute.Float64("playback.played_seconds", stored.Server.PlayedSeconds), attribute.Float64("playback.buffering_seconds", stored.Server.BufferingSeconds),
		attribute.Int("playback.media_epoch_count", len(report.MediaEpochs)), attribute.Int("playback.playing_span_count", playingCount), attribute.Int("playback.buffering_span_count", bufferingCount),
		attribute.Int64Slice("playback.file_ids", fileIDs), attribute.StringSlice("playback.scene_ids", sceneIDs),
		attribute.String("xr.mode", report.XR.Mode), attribute.String("xr.reference_space", report.XR.ReferenceSpace), attribute.StringSlice("xr.enabled_features", report.XR.EnabledFeatures),
		attribute.Float64Slice("xr.supported_frame_rates", report.XR.SupportedFrameRates), attribute.String("client.user_agent", report.XR.UserAgent),
		attribute.Int("telemetry.schema_version", *report.SchemaVersion), attribute.Float64("telemetry.client_clock_skew_ms", stored.Server.ClockSkewMs), attribute.String("telemetry.received_at", stored.Server.ReceivedAt.Format(time.RFC3339Nano)),
	)
	for _, epoch := range report.MediaEpochs {
		for _, timeline := range epoch.Timelines {
			timelineStart, _ := timestampFromOffset(*report.TimeOriginUnixMs, *timeline.StartOffsetMs)
			timelineEnd, _ := timestampFromOffset(*report.TimeOriginUnixMs, *timeline.EndOffsetMs)
			_, child := playbackTracer.Start(rootCtx, "webxr."+timeline.Kind, trace.WithTimestamp(timelineStart))
			child.SetAttributes(timelineAttributes(&epoch, &timeline)...)
			for _, sample := range timeline.Samples {
				at, _ := timestampFromOffset(*report.TimeOriginUnixMs, *sample.AtOffsetMs)
				child.AddEvent("webxr.performance_sample", trace.WithTimestamp(at), trace.WithAttributes(sampleAttributes(&sample)...))
			}
			child.End(trace.WithTimestamp(timelineEnd))
		}
	}
	root.End(trace.WithTimestamp(end))
	return traceID, nil
}

func playbackIDs(report *PlaybackTraceReportV1) ([]int64, []string) {
	files := map[int64]struct{}{}
	scenes := map[string]struct{}{}
	for _, e := range report.MediaEpochs {
		files[*e.Media.FileID] = struct{}{}
		if e.Media.SceneID != nil {
			scenes[*e.Media.SceneID] = struct{}{}
		}
	}
	fileIDs := make([]int64, 0, len(files))
	for id := range files {
		fileIDs = append(fileIDs, id)
	}
	slices.Sort(fileIDs)
	sceneIDs := make([]string, 0, len(scenes))
	for id := range scenes {
		sceneIDs = append(sceneIDs, id)
	}
	slices.Sort(sceneIDs)
	return fileIDs, sceneIDs
}

func timelineAttributes(epoch *MediaEpochV1, t *TimelineV1) []attribute.KeyValue {
	m := epoch.Media
	attrs := []attribute.KeyValue{
		attribute.Int("playback.media_generation", *epoch.Generation), attribute.Float64("playback.media_time_start_seconds", *t.MediaTimeStartSec), attribute.Float64("playback.media_time_end_seconds", *t.MediaTimeEndSec),
		attribute.String("playback.start_reason", t.StartReason), attribute.String("playback.end_reason", t.EndReason), attribute.Int64("video.file_id", *m.FileID),
		attribute.String("video.filename", m.Filename), attribute.String("video.codec", m.Codec), attribute.String("video.file_projection", m.FileProjection),
	}
	if m.SceneID != nil {
		attrs = append(attrs, attribute.String("scene.id", *m.SceneID))
	}
	if m.ScenePK != nil {
		attrs = append(attrs, attribute.Int64("scene.pk", *m.ScenePK))
	}
	if m.DurationSec != nil {
		attrs = append(attrs, attribute.Float64("video.duration_seconds", *m.DurationSec))
	}
	if m.Width != nil {
		attrs = append(attrs, attribute.Int("video.width", *m.Width))
	}
	if m.Height != nil {
		attrs = append(attrs, attribute.Int("video.height", *m.Height))
	}
	if m.SourceFPS != nil {
		attrs = append(attrs, attribute.Float64("video.source_fps", *m.SourceFPS))
	}
	if m.BitrateBPS != nil {
		attrs = append(attrs, attribute.Int64("video.bitrate_bps", *m.BitrateBPS))
	}
	if t.Performance != nil {
		p := t.Performance
		attrs = appendOptionalFloat(attrs, "playback.performance.actual_fps", p.ActualFPS)
		attrs = appendOptionalFloat(attrs, "playback.performance.average_frame_ms", p.AverageFrameMs)
		attrs = appendOptionalFloat(attrs, "playback.performance.p95_frame_ms_max", p.P95FrameMsMax)
		attrs = appendOptionalFloat(attrs, "playback.performance.worst_frame_ms", p.WorstFrameMs)
		attrs = appendOptionalInt(attrs, "playback.performance.frame_count", p.FrameCount)
		attrs = appendOptionalFloat(attrs, "playback.performance.elapsed_ms", p.ElapsedMs)
		attrs = appendOptionalFloat(attrs, "playback.performance.presented_fps", p.PresentedFPS)
		attrs = appendOptionalInt(attrs, "playback.performance.skipped_presented_frames", p.SkippedPresentedFrames)
		attrs = appendOptionalInt(attrs, "playback.performance.dropped_frames", p.DroppedFrames)
		attrs = appendOptionalInt(attrs, "playback.performance.total_frames", p.TotalFrames)
		attrs = appendOptionalFloat(attrs, "playback.performance.dropped_ratio", p.DroppedRatio)
		attrs = appendOptionalFloat(attrs, "playback.performance.processing_ms", p.ProcessingMs)
	}
	if t.Settings != nil {
		s := t.Settings
		attrs = append(attrs,
			attribute.String("video.projection", s.EffectiveProjection), attribute.String("video.file_projection", s.FileProjection),
			attribute.Float64("video.zoom", *s.Zoom), attribute.String("xr.refresh_preference", s.RefreshPreference),
			attribute.Float64("render.scale_requested", *s.RenderScaleRequested), attribute.Float64("render.scale_effective", *s.RenderScaleEffective),
			attribute.Bool("render.msaa_requested", *s.MSAARequested), attribute.Bool("render.msaa_effective", *s.MSAAEffective),
			attribute.Bool("render.foveation_requested", *s.FoveationRequested), attribute.Bool("render.anisotropy", *s.Anisotropy),
			attribute.Bool("render.mipmap", *s.Mipmap), attribute.Float64("render.sharpening", *s.Sharpening),
			attribute.Bool("render.ar_transparency", *s.ARTransparency), attribute.Float64("render.effective_opacity", *s.EffectiveOpacity),
			attribute.Float64("video.playback_rate", *s.PlaybackRate),
		)
		if s.ProjectionOverride != nil {
			attrs = append(attrs, attribute.String("video.projection_override", *s.ProjectionOverride))
		}
		attrs = appendOptionalFloat(attrs, "video.fisheye_fov", s.FisheyeFOV)
		attrs = appendOptionalFloat(attrs, "xr.refresh_requested", s.RequestedRate)
		attrs = appendOptionalFloat(attrs, "xr.refresh_active", s.ActualSessionRate)
		attrs = appendOptionalFloat(attrs, "render.foveation_effective", s.FoveationEffective)
	}
	if t.Transfer != nil {
		tr := t.Transfer
		attrs = append(attrs, attribute.String("playback.transfer.source", tr.Source), attribute.Bool("playback.transfer.estimated", *tr.Estimated), attribute.Float64("playback.buffered_gain_seconds", *tr.BufferedGainSec), attribute.Int("playback.transfer.request_count", *tr.RequestCount))
		attrs = appendOptionalInt(attrs, "playback.transfer.bytes", tr.Bytes)
		attrs = appendOptionalFloat(attrs, "playback.transfer.duration_ms", tr.DurationMs)
		attrs = appendOptionalFloat(attrs, "playback.transfer.bits_per_second", tr.BitsPerSecond)
		attrs = appendOptionalFloat(attrs, "playback.buffer_fill_rate", tr.FillRate)
		if tr.UnavailableReason != nil {
			attrs = append(attrs, attribute.String("playback.transfer.unavailable_reason", *tr.UnavailableReason))
		}
	}
	return attrs
}

func sampleAttributes(s *TimelineSampleV1) []attribute.KeyValue {
	attrs := []attribute.KeyValue{attribute.Bool("partial", *s.Partial)}
	attrs = appendOptionalFloat(attrs, "actual_fps", s.ActualFPS)
	attrs = appendOptionalFloat(attrs, "average_frame_ms", s.AverageFrameMs)
	attrs = appendOptionalFloat(attrs, "p95_frame_ms", s.P95FrameMs)
	attrs = appendOptionalFloat(attrs, "worst_frame_ms", s.WorstFrameMs)
	attrs = appendOptionalInt(attrs, "frame_count", s.FrameCount)
	attrs = appendOptionalFloat(attrs, "elapsed_ms", s.ElapsedMs)
	attrs = appendOptionalFloat(attrs, "presented_fps", s.PresentedFPS)
	attrs = appendOptionalInt(attrs, "skipped_presented_frames", s.SkippedPresentedFrames)
	attrs = appendOptionalInt(attrs, "dropped_frames", s.DroppedFrames)
	attrs = appendOptionalInt(attrs, "total_frames", s.TotalFrames)
	attrs = appendOptionalFloat(attrs, "dropped_ratio", s.DroppedRatio)
	attrs = appendOptionalFloat(attrs, "processing_ms", s.ProcessingMs)
	return attrs
}

func appendOptionalFloat(attrs []attribute.KeyValue, key string, value *float64) []attribute.KeyValue {
	if value != nil {
		return append(attrs, attribute.Float64(key, *value))
	}
	return attrs
}
func appendOptionalInt(attrs []attribute.KeyValue, key string, value *int64) []attribute.KeyValue {
	if value != nil {
		return append(attrs, attribute.Int64(key, *value))
	}
	return attrs
}
func boundedError(err error) string {
	s := err.Error()
	if len(s) > 512 {
		return s[:512]
	}
	return s
}
func playbackReportPath(report persistedPlaybackReport) string {
	return filepath.Join(common.AppDir, "telemetry", "playback", report.Server.ReceivedAt.Format("2006-01-02"), report.Report.ReportID+".json")
}
func finite(n float64) bool            { return !math.IsNaN(n) && !math.IsInf(n, 0) }
func inRange(n, min, max float64) bool { return finite(n) && n >= min && n <= max }
func validOffset(n float64) error {
	if !finite(n) || n < 0 {
		return errors.New("must be finite and non-negative")
	}
	return nil
}
func validString(s string, max int) bool    { return utf8.ValidString(s) && len(s) <= max }
func oneOf(s string, values ...string) bool { return slices.Contains(values, s) }
func canonicalUUID(s string) bool {
	id, err := uuid.Parse(s)
	return err == nil && id.String() == strings.ToLower(s)
}
func cmpFloat(a, b float64) int {
	if a < b {
		return -1
	}
	if a > b {
		return 1
	}
	return 0
}

func timestampFromOffset(originMs, offsetMs float64) (time.Time, error) {
	if !finite(originMs) || !finite(offsetMs) || originMs < 0 || offsetMs < 0 || originMs > float64(math.MaxInt64)/1e6-offsetMs {
		return time.Time{}, errors.New("timestamp overflow")
	}
	totalNs := (originMs + offsetMs) * 1e6
	if !finite(totalNs) || totalNs > float64(math.MaxInt64) {
		return time.Time{}, errors.New("timestamp overflow")
	}
	return time.Unix(0, int64(math.Round(totalNs))).UTC(), nil
}
