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
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	"github.com/xbapps/xbvr/pkg/common"
	. "github.com/xbapps/xbvr/pkg/otel"

	"github.com/xbapps/xbvr/pkg/models"
	"gorm.io/gorm"
)

const (
	maxPlaybackDurationMs       = 24 * 60 * 60 * 1000
	maxPlaybackEpochs           = 128
	maxChunkTimelines           = 512
	maxChunkSeeks               = 4096
	maxSessionTimelines         = 100000
	maxSessionSamples           = 500000
	maxSessionChunks            = 1500
	maxSessionBytes             = 64 << 20
	maxTimelineSamples          = 64
	maxPlaybackString           = 2048
	maxPlaybackShort            = 128
	maxRawArchiveBytes    int64 = 1 << 30
)

var (
	playbackPersistMu  sync.Mutex
	playbackTracer     = otel.Tracer("xbvr.webxr.playback")
	playbackNow        = time.Now
	rawCleanupDay      string
	rawDeletedFiles, _ = Meter().Int64Counter("xbvr.telemetry.raw.deleted_files", metric.WithDescription("Number of expired or quota-pruned raw telemetry captures"))
	rawDeletedBytes, _ = Meter().Int64Counter("xbvr.telemetry.raw.deleted_bytes", metric.WithDescription("Bytes removed from the raw telemetry inbox"))
)

type TelemetryResource struct{}

func (TelemetryResource) RegisterRoutes(g *gin.RouterGroup) {
	r := RR{G: g}
	r.PUT("/playback/:session-id/:chunk-id", receivePlaybackTelemetryChunk)
	r.POST("/playback/:session-id/finalize", finalizePlaybackTelemetry)
}

func CleanupPlaybackTelemetry(ctx context.Context) {
	ctx, span := XBVRTrace.Start(ctx, "api.CleanupPlaybackTelemetry")
	defer span.End()
	playbackPersistMu.Lock()
	defer playbackPersistMu.Unlock()
	now := playbackNow().UTC()
	files, bytes, err := cleanupRawPlaybackPayloads(ctx, now)
	if err != nil {
		slog.WarnContext(ctx, "Failed to clean raw telemetry inbox", "error", err)
		return
	}
	rawCleanupDay = now.Format("2006-01-02")
	if files > 0 {
		slog.InfoContext(ctx, "Cleaned raw telemetry inbox", "files", files, "bytes", bytes)
		rawDeletedFiles.Add(ctx, int64(files))
		rawDeletedBytes.Add(ctx, bytes)
	}
}

type PlaybackTelemetryChunkV2 struct {
	SchemaVersion        *int                   `json:"schemaVersion"`
	SessionID            string                 `json:"sessionId"`
	ChunkID              string                 `json:"chunkId"`
	Sequence             *int                   `json:"sequence"`
	Final                *bool                  `json:"final"`
	TimeOriginUnixMs     *float64               `json:"timeOriginUnixMs"`
	SessionStartOffsetMs *float64               `json:"sessionStartOffsetMs"`
	ChunkStartOffsetMs   *float64               `json:"chunkStartOffsetMs"`
	ChunkEndOffsetMs     *float64               `json:"chunkEndOffsetMs"`
	SentAtUnixMs         *float64               `json:"sentAtUnixMs"`
	EndReason            string                 `json:"endReason"`
	XR                   *XRContextV2           `json:"xr"`
	Lifecycle            *XRLifecycleV2         `json:"lifecycle"`
	MediaEpochs          []MediaEpochFragmentV2 `json:"mediaEpochs"`
	Seeks                []SeekEventV2          `json:"seeks"`
}

type PlaybackTelemetryChunkV3 struct {
	SchemaVersion        *int                   `json:"schemaVersion"`
	SessionID            string                 `json:"sessionId"`
	ChunkID              string                 `json:"chunkId"`
	Sequence             *int                   `json:"sequence"`
	Final                *bool                  `json:"final"`
	TimeOriginUnixMs     *float64               `json:"timeOriginUnixMs"`
	SessionStartOffsetMs *float64               `json:"sessionStartOffsetMs"`
	ChunkStartOffsetMs   *float64               `json:"chunkStartOffsetMs"`
	ChunkEndOffsetMs     *float64               `json:"chunkEndOffsetMs"`
	SentAtUnixMs         *float64               `json:"sentAtUnixMs"`
	EndReason            string                 `json:"endReason"`
	XR                   *XRContextV2           `json:"xr"`
	Lifecycle            *XRLifecycleV2         `json:"lifecycle"`
	MediaEpochs          []MediaEpochFragmentV3 `json:"mediaEpochs"`
	Seeks                []SeekEventV2          `json:"seeks"`
}

type XRContextV2 struct {
	Mode                string    `json:"mode"`
	UserAgent           string    `json:"userAgent"`
	ReferenceSpace      string    `json:"referenceSpace"`
	EnabledFeatures     []string  `json:"enabledFeatures"`
	SupportedFrameRates []float64 `json:"supportedFrameRates"`
}

type XRLifecycleV2 struct {
	EnteredOffsetMs           *float64 `json:"enteredOffsetMs"`
	EndRequestedOffsetMs      *float64 `json:"endRequestedOffsetMs"`
	RuntimeEndedOffsetMs      *float64 `json:"runtimeEndedOffsetMs"`
	ApplicationExitedOffsetMs *float64 `json:"applicationExitedOffsetMs"`
	DisposedOffsetMs          *float64 `json:"disposedOffsetMs"`
}

type MediaEpochFragmentV2 struct {
	Generation    *int             `json:"generation"`
	PlaybackID    string           `json:"playbackId"`
	StartOffsetMs *float64         `json:"startOffsetMs"`
	EndOffsetMs   *float64         `json:"endOffsetMs"`
	StartsEpoch   *bool            `json:"startsEpoch"`
	EndsEpoch     *bool            `json:"endsEpoch"`
	EndReason     string           `json:"endReason"`
	Media         *MediaIdentityV1 `json:"media"`
	Timelines     []TimelineV1     `json:"timelines"`
}

type MediaEpochFragmentV3 struct {
	Generation    *int             `json:"generation"`
	PlaybackID    string           `json:"playbackId"`
	StartOffsetMs *float64         `json:"startOffsetMs"`
	EndOffsetMs   *float64         `json:"endOffsetMs"`
	StartsEpoch   *bool            `json:"startsEpoch"`
	EndsEpoch     *bool            `json:"endsEpoch"`
	EndReason     string           `json:"endReason"`
	Media         *MediaIdentityV1 `json:"media"`
	Timelines     []TimelineV3     `json:"timelines"`
}

type SeekEventV2 struct {
	SeekID           string   `json:"seekId"`
	Generation       *int     `json:"generation"`
	AtOffsetMs       *float64 `json:"atOffsetMs"`
	FromMediaTimeSec *float64 `json:"fromMediaTimeSec"`
	ToMediaTimeSec   *float64 `json:"toMediaTimeSec"`
	Direction        string   `json:"direction"`
	DistanceSec      *float64 `json:"distanceSec"`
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
	// Encoding-level metrics resolved server-side from the files table at
	// finalize time; clients do not send these.
	CodecProfile  string `json:"codecProfile"`
	CodecLevel    int    `json:"codecLevel"`
	BitDepth      int    `json:"bitDepth"`
	PixFmt        string `json:"pixFmt"`
	ColorTransfer string `json:"colorTransfer"`
}

type TimelineV1 struct {
	TimelineID        string                `json:"timelineId"`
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
	PerformanceV3     *PerformanceSummaryV3 `json:"-"`
	SamplesV3         []TimelineSampleV3    `json:"-"`
	DroppedSamples    *int                  `json:"droppedSamples"`
	// Accepted temporarily so chunks queued by the first V2 client can be
	// recovered. These client-internal values are removed before persistence.
	BufferStart *float64 `json:"bufferStart,omitempty"`
	BufferEnd   *float64 `json:"bufferEnd,omitempty"`
}

type TimelineV3 struct {
	TimelineID        string                `json:"timelineId"`
	Sequence          *int                  `json:"sequence"`
	Kind              string                `json:"kind"`
	StartOffsetMs     *float64              `json:"startOffsetMs"`
	EndOffsetMs       *float64              `json:"endOffsetMs"`
	MediaTimeStartSec *float64              `json:"mediaTimeStartSec"`
	MediaTimeEndSec   *float64              `json:"mediaTimeEndSec"`
	StartReason       string                `json:"startReason"`
	EndReason         string                `json:"endReason"`
	Settings          *EffectiveSettingsV1  `json:"settings"`
	Performance       *PerformanceSummaryV3 `json:"performance"`
	Transfer          *BufferTransferV1     `json:"transfer"`
	Samples           []TimelineSampleV3    `json:"samples"`
	DroppedSamples    *int                  `json:"droppedSamples"`
}

func (t TimelineV1) MarshalJSON() ([]byte, error) {
	if t.PerformanceV3 != nil || t.SamplesV3 != nil {
		return json.Marshal(TimelineV3{TimelineID: t.TimelineID, Sequence: t.Sequence, Kind: t.Kind, StartOffsetMs: t.StartOffsetMs, EndOffsetMs: t.EndOffsetMs, MediaTimeStartSec: t.MediaTimeStartSec, MediaTimeEndSec: t.MediaTimeEndSec, StartReason: t.StartReason, EndReason: t.EndReason, Settings: t.Settings, Performance: t.PerformanceV3, Transfer: t.Transfer, Samples: t.SamplesV3, DroppedSamples: t.DroppedSamples})
	}
	type plain TimelineV1
	return json.Marshal(plain(t))
}

func (t *TimelineV1) UnmarshalJSON(raw []byte) error {
	var discriminator struct {
		Performance json.RawMessage `json:"performance"`
		Samples     json.RawMessage `json:"samples"`
	}
	if err := json.Unmarshal(raw, &discriminator); err != nil {
		return err
	}
	if bytes.Contains(discriminator.Performance, []byte(`"xrCallbackCount"`)) || bytes.Contains(discriminator.Samples, []byte(`"xrCallbackCount"`)) {
		var v3 TimelineV3
		if err := decodeStrictJSON(raw, &v3); err != nil {
			return err
		}
		*t = TimelineV1{TimelineID: v3.TimelineID, Sequence: v3.Sequence, Kind: v3.Kind, StartOffsetMs: v3.StartOffsetMs, EndOffsetMs: v3.EndOffsetMs, MediaTimeStartSec: v3.MediaTimeStartSec, MediaTimeEndSec: v3.MediaTimeEndSec, StartReason: v3.StartReason, EndReason: v3.EndReason, Settings: v3.Settings, PerformanceV3: v3.Performance, Transfer: v3.Transfer, SamplesV3: v3.Samples, DroppedSamples: v3.DroppedSamples}
		return nil
	}
	type plain TimelineV1
	return decodeStrictJSON(raw, (*plain)(t))
}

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

type PerformanceSummaryV3 struct {
	XRCallbackCount                *int64   `json:"xrCallbackCount"`
	XRElapsedMs                    *float64 `json:"xrElapsedMs"`
	XRCallbackRateHz               *float64 `json:"xrCallbackRateHz"`
	XRFrameIntervalSumMs           *float64 `json:"xrFrameIntervalSumMs"`
	XRFrameIntervalMeanMs          *float64 `json:"xrFrameIntervalMeanMs"`
	XRFrameIntervalP95MsMax        *float64 `json:"xrFrameIntervalP95MsMax"`
	XRFrameIntervalMaxMs           *float64 `json:"xrFrameIntervalMaxMs"`
	XRExcludedIntervalCount        *int64   `json:"xrExcludedIntervalCount"`
	VideoElapsedMs                 *float64 `json:"videoElapsedMs"`
	VideoPresentedFrameCount       *int64   `json:"videoPresentedFrameCount"`
	VideoPresentedFrameRateHz      *float64 `json:"videoPresentedFrameRateHz"`
	RVFCCallbackCount              *int64   `json:"rvfcCallbackCount"`
	RVFCCallbackRateHz             *float64 `json:"rvfcCallbackRateHz"`
	CoalescedCallbackCount         *int64   `json:"coalescedCallbackCount"`
	TotalVideoFrames               *int64   `json:"totalVideoFrames"`
	DroppedVideoFrames             *int64   `json:"droppedVideoFrames"`
	DroppedRatio                   *float64 `json:"droppedRatio"`
	DecodeProcessingDurationSumMs  *float64 `json:"decodeProcessingDurationSumMs"`
	DecodeProcessingSampleCount    *int64   `json:"decodeProcessingSampleCount"`
	DecodeProcessingDurationMeanMs *float64 `json:"decodeProcessingDurationMeanMs"`
}

type TimelineSampleV3 struct {
	WindowStartOffsetMs            *float64 `json:"windowStartOffsetMs"`
	WindowEndOffsetMs              *float64 `json:"windowEndOffsetMs"`
	Partial                        *bool    `json:"partial"`
	XRCallbackCount                *int64   `json:"xrCallbackCount"`
	XRElapsedMs                    *float64 `json:"xrElapsedMs"`
	XRCallbackRateHz               *float64 `json:"xrCallbackRateHz"`
	XRFrameIntervalSumMs           *float64 `json:"xrFrameIntervalSumMs"`
	XRFrameIntervalMeanMs          *float64 `json:"xrFrameIntervalMeanMs"`
	XRFrameIntervalP95Ms           *float64 `json:"xrFrameIntervalP95Ms"`
	XRFrameIntervalMaxMs           *float64 `json:"xrFrameIntervalMaxMs"`
	XRExcludedIntervalCount        *int64   `json:"xrExcludedIntervalCount"`
	XRWindowContinuous             *bool    `json:"xrWindowContinuous"`
	VideoElapsedMs                 *float64 `json:"videoElapsedMs"`
	VideoPresentedFrameCount       *int64   `json:"videoPresentedFrameCount"`
	VideoPresentedFrameRateHz      *float64 `json:"videoPresentedFrameRateHz"`
	RVFCCallbackCount              *int64   `json:"rvfcCallbackCount"`
	RVFCCallbackRateHz             *float64 `json:"rvfcCallbackRateHz"`
	CoalescedCallbackCount         *int64   `json:"coalescedCallbackCount"`
	TotalVideoFrames               *int64   `json:"totalVideoFrames"`
	DroppedVideoFrames             *int64   `json:"droppedVideoFrames"`
	DroppedRatio                   *float64 `json:"droppedRatio"`
	PlaybackQualityAvailable       *bool    `json:"playbackQualityAvailable"`
	PlaybackQualityCounterReset    *bool    `json:"playbackQualityCounterReset"`
	DecodeProcessingDurationSumMs  *float64 `json:"decodeProcessingDurationSumMs"`
	DecodeProcessingSampleCount    *int64   `json:"decodeProcessingSampleCount"`
	DecodeProcessingDurationMeanMs *float64 `json:"decodeProcessingDurationMeanMs"`
}

func normalizePlaybackChunkV3(v3 *PlaybackTelemetryChunkV3) PlaybackTelemetryChunkV2 {
	out := PlaybackTelemetryChunkV2{
		SchemaVersion: v3.SchemaVersion, SessionID: v3.SessionID, ChunkID: v3.ChunkID, Sequence: v3.Sequence,
		Final: v3.Final, TimeOriginUnixMs: v3.TimeOriginUnixMs, SessionStartOffsetMs: v3.SessionStartOffsetMs,
		ChunkStartOffsetMs: v3.ChunkStartOffsetMs, ChunkEndOffsetMs: v3.ChunkEndOffsetMs, SentAtUnixMs: v3.SentAtUnixMs,
		EndReason: v3.EndReason, XR: v3.XR, Lifecycle: v3.Lifecycle, Seeks: v3.Seeks,
	}
	if v3.MediaEpochs != nil {
		out.MediaEpochs = make([]MediaEpochFragmentV2, len(v3.MediaEpochs))
		for i, e := range v3.MediaEpochs {
			out.MediaEpochs[i] = MediaEpochFragmentV2{Generation: e.Generation, PlaybackID: e.PlaybackID, StartOffsetMs: e.StartOffsetMs, EndOffsetMs: e.EndOffsetMs, StartsEpoch: e.StartsEpoch, EndsEpoch: e.EndsEpoch, EndReason: e.EndReason, Media: e.Media}
			if e.Timelines != nil {
				out.MediaEpochs[i].Timelines = make([]TimelineV1, len(e.Timelines))
				for j, t := range e.Timelines {
					out.MediaEpochs[i].Timelines[j] = TimelineV1{TimelineID: t.TimelineID, Sequence: t.Sequence, Kind: t.Kind, StartOffsetMs: t.StartOffsetMs, EndOffsetMs: t.EndOffsetMs, MediaTimeStartSec: t.MediaTimeStartSec, MediaTimeEndSec: t.MediaTimeEndSec, StartReason: t.StartReason, EndReason: t.EndReason, Settings: t.Settings, PerformanceV3: t.Performance, Transfer: t.Transfer, SamplesV3: t.Samples, DroppedSamples: t.DroppedSamples}
				}
			}
		}
	}
	return out
}

func denormalizePlaybackChunkV3(c *PlaybackTelemetryChunkV2) PlaybackTelemetryChunkV3 {
	out := PlaybackTelemetryChunkV3{SchemaVersion: c.SchemaVersion, SessionID: c.SessionID, ChunkID: c.ChunkID, Sequence: c.Sequence, Final: c.Final, TimeOriginUnixMs: c.TimeOriginUnixMs, SessionStartOffsetMs: c.SessionStartOffsetMs, ChunkStartOffsetMs: c.ChunkStartOffsetMs, ChunkEndOffsetMs: c.ChunkEndOffsetMs, SentAtUnixMs: c.SentAtUnixMs, EndReason: c.EndReason, XR: c.XR, Lifecycle: c.Lifecycle, Seeks: c.Seeks}
	if c.MediaEpochs != nil {
		out.MediaEpochs = make([]MediaEpochFragmentV3, len(c.MediaEpochs))
		for i, e := range c.MediaEpochs {
			out.MediaEpochs[i] = MediaEpochFragmentV3{Generation: e.Generation, PlaybackID: e.PlaybackID, StartOffsetMs: e.StartOffsetMs, EndOffsetMs: e.EndOffsetMs, StartsEpoch: e.StartsEpoch, EndsEpoch: e.EndsEpoch, EndReason: e.EndReason, Media: e.Media}
			if e.Timelines != nil {
				out.MediaEpochs[i].Timelines = make([]TimelineV3, len(e.Timelines))
				for j, t := range e.Timelines {
					out.MediaEpochs[i].Timelines[j] = TimelineV3{TimelineID: t.TimelineID, Sequence: t.Sequence, Kind: t.Kind, StartOffsetMs: t.StartOffsetMs, EndOffsetMs: t.EndOffsetMs, MediaTimeStartSec: t.MediaTimeStartSec, MediaTimeEndSec: t.MediaTimeEndSec, StartReason: t.StartReason, EndReason: t.EndReason, Settings: t.Settings, Performance: t.PerformanceV3, Transfer: t.Transfer, Samples: t.SamplesV3, DroppedSamples: t.DroppedSamples}
				}
			}
		}
	}
	return out
}

func (c PlaybackTelemetryChunkV2) MarshalJSON() ([]byte, error) {
	if c.SchemaVersion != nil && *c.SchemaVersion == 3 {
		return json.Marshal(denormalizePlaybackChunkV3(&c))
	}
	type plain PlaybackTelemetryChunkV2
	return json.Marshal(plain(c))
}

func (c *PlaybackTelemetryChunkV2) UnmarshalJSON(raw []byte) error {
	var envelope struct {
		SchemaVersion *int `json:"schemaVersion"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return err
	}
	if envelope.SchemaVersion != nil && *envelope.SchemaVersion == 3 {
		var v3 PlaybackTelemetryChunkV3
		if err := json.Unmarshal(raw, &v3); err != nil {
			return err
		}
		*c = normalizePlaybackChunkV3(&v3)
		return nil
	}
	type plain PlaybackTelemetryChunkV2
	return json.Unmarshal(raw, (*plain)(c))
}

type playbackChunkMetadata struct {
	FirstReceivedAt  time.Time `json:"firstReceivedAt"`
	LastReceivedAt   time.Time `json:"lastReceivedAt"`
	PayloadDigest    string    `json:"payloadDigest"`
	PayloadBytes     int       `json:"payloadBytes"`
	PlayedSeconds    float64   `json:"playedSeconds"`
	BufferingSeconds float64   `json:"bufferingSeconds"`
	ClockSkewMs      float64   `json:"clockSkewMs"`
}

type persistedPlaybackChunk struct {
	Chunk  PlaybackTelemetryChunkV2 `json:"chunk"`
	Server playbackChunkMetadata    `json:"server"`
}

type playbackManifestEntry struct {
	ChunkID  string `json:"chunkId"`
	Sequence int    `json:"sequence"`
	Digest   string `json:"digest"`
	Path     string `json:"path"`
	Bytes    int    `json:"bytes"`
	Final    bool   `json:"final"`
}

type playbackOTelMetadata struct {
	State     string `json:"state"`
	Attempted bool   `json:"attempted"`
	TraceID   string `json:"traceId"`
	Error     string `json:"error"`
}

type playbackFinalizeResponse struct {
	SessionID     string `json:"sessionId"`
	Finalized     bool   `json:"finalized"`
	ChunkCount    int    `json:"chunkCount"`
	OTelAttempted bool   `json:"otelAttempted"`
	TraceID       string `json:"traceId"`
}

type playbackManifest struct {
	SchemaVersion        int                              `json:"schemaVersion"`
	PayloadSchemaVersion int                              `json:"payloadSchemaVersion,omitempty"`
	SessionID            string                           `json:"sessionId"`
	ChunksByID           map[string]playbackManifestEntry `json:"chunksById"`
	ChunksBySequence     map[int]playbackManifestEntry    `json:"chunksBySequence"`
	FinalChunkID         string                           `json:"finalChunkId"`
	AcceptedBytes        int64                            `json:"acceptedBytes"`
	TimelineCount        int                              `json:"timelineCount"`
	SampleCount          int                              `json:"sampleCount"`
	Finalized            bool                             `json:"finalized"`
	OTel                 playbackOTelMetadata             `json:"otel"`
	Response             *playbackFinalizeResponse        `json:"response,omitempty"`
}

type assembledMediaEpoch struct {
	Generation    int             `json:"generation"`
	PlaybackID    string          `json:"playbackId"`
	StartOffsetMs float64         `json:"startOffsetMs"`
	EndOffsetMs   float64         `json:"endOffsetMs"`
	EndReason     string          `json:"endReason"`
	Media         MediaIdentityV1 `json:"media"`
	Timelines     []TimelineV1    `json:"timelines"`
}

type playbackFinalReport struct {
	SchemaVersion        int                     `json:"schemaVersion"`
	SessionID            string                  `json:"sessionId"`
	TimeOriginUnixMs     float64                 `json:"timeOriginUnixMs"`
	SessionStartOffsetMs float64                 `json:"sessionStartOffsetMs"`
	SessionEndOffsetMs   float64                 `json:"sessionEndOffsetMs"`
	EndReason            string                  `json:"endReason"`
	XR                   XRContextV2             `json:"xr"`
	Lifecycle            XRLifecycleV2           `json:"lifecycle"`
	MediaEpochs          []assembledMediaEpoch   `json:"mediaEpochs"`
	Seeks                []SeekEventV2           `json:"seeks"`
	ContributingChunks   []playbackManifestEntry `json:"contributingChunks"`
	Server               playbackFinalMetadata   `json:"server"`
}

type playbackFinalMetadata struct {
	FirstReceivedAt  time.Time            `json:"firstReceivedAt"`
	LastReceivedAt   time.Time            `json:"lastReceivedAt"`
	PlayedSeconds    float64              `json:"playedSeconds"`
	BufferingSeconds float64              `json:"bufferingSeconds"`
	ClockSkewMs      float64              `json:"clockSkewMs"`
	OTel             playbackOTelMetadata `json:"otel"`
}

type chunkComputed struct {
	played, buffering  float64
	timelines, samples int
}

var (
	errChunkIDConflict       = errors.New("chunk ID already exists with a different payload or sequence")
	errChunkSequenceConflict = errors.New("chunk sequence already exists with a different chunk ID")
	errSessionFinalized      = errors.New("session is already finalized")
	errSessionLimits         = errors.New("session aggregate limits exceeded")
)

func receivePlaybackTelemetryChunk(c *gin.Context) {
	ctx := c.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.receivePlaybackTelemetryChunk")
	defer span.End()
	sessionID, chunkID := c.Param("session-id"), c.Param("chunk-id")
	span.SetAttributes(attribute.String("telemetry.session_id", sessionID), attribute.String("telemetry.chunk_id", chunkID), attribute.String("telemetry.ingestion.stage", "body_read"))
	raw, err := io.ReadAll(c.Request.Body)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			span.SetAttributes(attribute.Bool("telemetry.raw.complete", false), attribute.String("telemetry.rejection.reason", "body_too_large"))
			APIError(c, http.StatusRequestEntityTooLarge, errors.New("telemetry chunk exceeds 256 KiB"))
			return
		}
		APIError(c, http.StatusBadRequest, fmt.Errorf("failed to read request body: %w", err))
		return
	}
	receivedAt := playbackNow().UTC()
	digest := sha256Hex(raw)
	rawPath, err := persistRawPlaybackPayload(ctx, receivedAt, digest, raw)
	span.SetAttributes(attribute.Int("telemetry.payload.bytes", len(raw)), attribute.String("telemetry.payload.sha256", digest), attribute.String("telemetry.received_at", receivedAt.Format(time.RFC3339Nano)))
	if err != nil {
		span.SetAttributes(attribute.Bool("telemetry.raw.persisted", false), attribute.String("telemetry.persistence.error", boundedError(err)))
		slog.ErrorContext(ctx, "Failed to archive raw playback telemetry", "session_id", sessionID, "chunk_id", chunkID, "error", err)
		APIError(c, http.StatusInternalServerError, errors.New("failed to archive raw telemetry chunk"))
		return
	}
	span.SetAttributes(attribute.Bool("telemetry.raw.persisted", true), attribute.Bool("telemetry.raw.complete", true), attribute.String("telemetry.raw.path", rawPath))
	if err := validateChunkHeaders(c); err != nil {
		span.SetAttributes(attribute.String("telemetry.rejection.reason", boundedError(err)))
		APIError(c, http.StatusUnsupportedMediaType, err)
		return
	}
	if !utf8.Valid(raw) {
		APIError(c, http.StatusBadRequest, errors.New("request body is not valid UTF-8"))
		return
	}
	var envelope struct {
		SchemaVersion *int `json:"schemaVersion"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		APIError(c, http.StatusBadRequest, fmt.Errorf("invalid JSON: %w", err))
		return
	}
	var chunk PlaybackTelemetryChunkV2
	var decodeErr error
	if envelope.SchemaVersion != nil && *envelope.SchemaVersion == 3 {
		var v3 PlaybackTelemetryChunkV3
		decodeErr = decodeStrictJSON(raw, &v3)
		chunk = normalizePlaybackChunkV3(&v3)
	} else {
		type strictV2 PlaybackTelemetryChunkV2
		var v2 strictV2
		decodeErr = decodeStrictJSON(raw, &v2)
		chunk = PlaybackTelemetryChunkV2(v2)
	}
	if decodeErr != nil {
		span.SetAttributes(attribute.String("telemetry.validation.stage", "json"), attribute.String("telemetry.validation.error", boundedError(decodeErr)))
		APIError(c, http.StatusBadRequest, decodeErr)
		return
	}
	setChunkAttributes(span, &chunk)
	if !canonicalUUID(sessionID) || !canonicalUUID(chunkID) {
		span.SetAttributes(attribute.String("telemetry.rejection.reason", "invalid_url_identity"))
		APIError(c, http.StatusBadRequest, errors.New("URL session ID and chunk ID must be canonical UUIDs"))
		return
	}
	if chunk.SessionID != sessionID || chunk.ChunkID != chunkID {
		span.SetAttributes(attribute.String("telemetry.rejection.reason", "url_body_identity_mismatch"))
		APIError(c, http.StatusBadRequest, errors.New("URL and body sessionId/chunkId must match exactly"))
		return
	}
	computed, err := validatePlaybackChunk(&chunk, receivedAt)
	if err != nil {
		span.SetAttributes(attribute.Bool("telemetry.validation.passed", false), attribute.String("telemetry.validation.error", boundedError(err)))
		APIError(c, http.StatusUnprocessableEntity, err)
		return
	}
	stripInternalTimelineFields(&chunk)
	canonical, err := json.Marshal(chunk)
	if err != nil {
		APIError(c, http.StatusInternalServerError, err)
		return
	}
	canonicalDigest := sha256Hex(canonical)
	stored := persistedPlaybackChunk{Chunk: chunk, Server: playbackChunkMetadata{
		FirstReceivedAt: receivedAt, LastReceivedAt: receivedAt, PayloadDigest: canonicalDigest, PayloadBytes: len(canonical),
		PlayedSeconds: computed.played, BufferingSeconds: computed.buffering, ClockSkewMs: float64(receivedAt.UnixMilli()) - *chunk.SentAtUnixMs,
	}}
	path, duplicate, err := persistPlaybackChunk(ctx, &stored, computed)
	if err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, errChunkIDConflict) || errors.Is(err, errChunkSequenceConflict) || errors.Is(err, errSessionFinalized) {
			status = http.StatusConflict
		} else if errors.Is(err, errSessionLimits) {
			status = http.StatusUnprocessableEntity
		}
		span.SetAttributes(attribute.String("telemetry.persistence.error", boundedError(err)), attribute.Bool("telemetry.chunk.conflict", status == http.StatusConflict))
		APIError(c, status, err)
		return
	}
	span.SetAttributes(attribute.Bool("telemetry.validation.passed", true), attribute.Bool("telemetry.chunk.duplicate", duplicate), attribute.String("telemetry.accepted.path", path), attribute.Float64("playback.played_seconds", computed.played), attribute.Float64("playback.buffering_seconds", computed.buffering))
	status := http.StatusCreated
	if duplicate {
		status = http.StatusOK
	}
	c.JSON(status, gin.H{"accepted": true, "duplicate": duplicate, "sessionId": sessionID, "chunkId": chunkID, "sequence": *chunk.Sequence, "persisted": true})
}

func stripInternalTimelineFields(chunk *PlaybackTelemetryChunkV2) {
	for i := range chunk.MediaEpochs {
		for j := range chunk.MediaEpochs[i].Timelines {
			chunk.MediaEpochs[i].Timelines[j].BufferStart = nil
			chunk.MediaEpochs[i].Timelines[j].BufferEnd = nil
		}
	}
}

func finalizePlaybackTelemetry(c *gin.Context) {
	ctx := c.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.finalizePlaybackTelemetry")
	defer span.End()
	sessionID := c.Param("session-id")
	span.SetAttributes(attribute.String("telemetry.session_id", sessionID))
	if !canonicalUUID(sessionID) {
		APIError(c, http.StatusBadRequest, errors.New("session ID must be a canonical UUID"))
		return
	}
	if enc := strings.TrimSpace(c.GetHeader("Content-Encoding")); enc != "" && !strings.EqualFold(enc, "identity") {
		APIError(c, http.StatusUnsupportedMediaType, errors.New("unsupported Content-Encoding"))
		return
	}
	body, err := io.ReadAll(c.Request.Body)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			APIError(c, http.StatusRequestEntityTooLarge, errors.New("finalize body is too large"))
			return
		}
		APIError(c, http.StatusBadRequest, err)
		return
	}
	if len(body) != 0 {
		APIError(c, http.StatusBadRequest, errors.New("finalize request body must be empty"))
		return
	}

	playbackPersistMu.Lock()
	defer playbackPersistMu.Unlock()
	manifest, err := readManifest(ctx, sessionID)
	if err != nil {
		APIError(c, http.StatusBadRequest, errors.New("session has no accepted chunks"))
		return
	}
	if manifest.Finalized && manifest.Response != nil {
		span.SetAttributes(attribute.Bool("telemetry.finalize.idempotent", true), attribute.String("telemetry.otel.trace_id", manifest.Response.TraceID))
		c.JSON(http.StatusOK, manifest.Response)
		return
	}
	if manifest.OTel.State == "exporting" {
		manifest.OTel = playbackOTelMetadata{State: "indeterminate", Attempted: true, Error: "process interrupted during OTel reconstruction"}
		if err := finishInterruptedFinalization(ctx, &manifest); err != nil {
			APIError(c, http.StatusInternalServerError, err)
			return
		}
		c.JSON(http.StatusOK, manifest.Response)
		return
	}
	report, err := assemblePlaybackSession(ctx, &manifest)
	if err != nil {
		span.SetAttributes(attribute.String("telemetry.finalize.error", boundedError(err)))
		APIError(c, http.StatusBadRequest, err)
		return
	}
	span.SetAttributes(attribute.Int("telemetry.chunk_count", len(manifest.ChunksBySequence)), attribute.Int("playback.media_epoch_count", len(report.MediaEpochs)), attribute.Float64("playback.played_seconds", report.Server.PlayedSeconds), attribute.Float64("playback.buffering_seconds", report.Server.BufferingSeconds))
	manifest.OTel = playbackOTelMetadata{State: "pending"}
	report.Server.OTel = manifest.OTel
	finalPath := filepath.Join(playbackSessionDir(sessionID), "final.json")
	if err := writeJSONAtomic(ctx, finalPath, report); err != nil {
		APIError(c, http.StatusInternalServerError, errors.New("failed to persist final telemetry report"))
		return
	}
	manifestPath := filepath.Join(playbackSessionDir(sessionID), "manifest.json")
	if err := writeJSONAtomic(ctx, manifestPath, &manifest); err != nil {
		APIError(c, http.StatusInternalServerError, errors.New("failed to persist finalize state"))
		return
	}
	manifest.OTel = playbackOTelMetadata{State: "exporting", Attempted: true}
	report.Server.OTel = manifest.OTel
	if err := writeJSONAtomic(ctx, manifestPath, &manifest); err != nil {
		APIError(c, http.StatusInternalServerError, err)
		return
	}
	if err := writeJSONAtomic(ctx, finalPath, report); err != nil {
		APIError(c, http.StatusInternalServerError, err)
		return
	}
	traceID, otelErr := reconstructPlaybackTrace(ctx, report)
	manifest.OTel = playbackOTelMetadata{State: "succeeded", Attempted: traceID != "" || otelErr != nil, TraceID: traceID}
	if traceID == "" && otelErr == nil {
		manifest.OTel.State = "disabled"
	}
	if otelErr != nil {
		manifest.OTel.State = "failed"
		manifest.OTel.Error = boundedError(otelErr)
		slog.WarnContext(ctx, "Playback telemetry trace reconstruction failed", "session_id", sessionID, "error", otelErr)
	}
	manifest.Response = &playbackFinalizeResponse{SessionID: sessionID, Finalized: true, ChunkCount: len(manifest.ChunksBySequence), OTelAttempted: manifest.OTel.Attempted, TraceID: traceID}
	manifest.Finalized = true
	report.Server.OTel = manifest.OTel
	if err := writeJSONAtomic(ctx, finalPath, report); err != nil {
		APIError(c, http.StatusInternalServerError, err)
		return
	}
	if err := writeJSONAtomic(ctx, manifestPath, &manifest); err != nil {
		APIError(c, http.StatusInternalServerError, err)
		return
	}
	span.SetAttributes(attribute.String("telemetry.final.path", finalPath), attribute.Bool("telemetry.otel.attempted", manifest.OTel.Attempted), attribute.String("telemetry.otel.trace_id", traceID), attribute.String("telemetry.otel.error", manifest.OTel.Error))
	c.JSON(http.StatusOK, manifest.Response)
}

func finishInterruptedFinalization(ctx context.Context, manifest *playbackManifest) error {
	ctx, span := XBVRTrace.Start(ctx, "api.finishInterruptedFinalization")
	defer span.End()
	path := filepath.Join(playbackSessionDir(manifest.SessionID), "final.json")
	var report playbackFinalReport
	if err := readJSONFile(path, &report); err != nil {
		return err
	}
	report.Server.OTel = manifest.OTel
	manifest.Finalized = true
	manifest.Response = &playbackFinalizeResponse{SessionID: manifest.SessionID, Finalized: true, ChunkCount: len(manifest.ChunksBySequence), OTelAttempted: true}
	if err := writeJSONAtomic(ctx, path, &report); err != nil {
		return err
	}
	return writeJSONAtomic(ctx, filepath.Join(playbackSessionDir(manifest.SessionID), "manifest.json"), manifest)
}

func validateChunkHeaders(c *gin.Context) error {
	if enc := strings.TrimSpace(c.GetHeader("Content-Encoding")); enc != "" && !strings.EqualFold(enc, "identity") {
		return errors.New("unsupported Content-Encoding")
	}
	mediaType, _, err := mime.ParseMediaType(c.GetHeader("Content-Type"))
	if err != nil || !strings.EqualFold(mediaType, "application/json") {
		return errors.New("Content-Type must be application/json")
	}
	return nil
}

func decodeStrictJSON(raw []byte, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("invalid JSON: %w", err)
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		if err == nil {
			return errors.New("invalid JSON: trailing value")
		}
		return fmt.Errorf("invalid JSON: %w", err)
	}
	return nil
}

func validatePlaybackChunk(chunk *PlaybackTelemetryChunkV2, now time.Time) (chunkComputed, error) {
	var out chunkComputed
	if chunk.SchemaVersion == nil || (*chunk.SchemaVersion != 2 && *chunk.SchemaVersion != 3) {
		return out, errors.New("schemaVersion must be 2 or 3")
	}
	if !canonicalUUID(chunk.SessionID) || !canonicalUUID(chunk.ChunkID) {
		return out, errors.New("sessionId and chunkId must be canonical UUIDs")
	}
	if chunk.Sequence == nil || *chunk.Sequence < 1 || *chunk.Sequence > maxSessionChunks || chunk.Final == nil {
		return out, errors.New("invalid sequence or final flag")
	}
	if chunk.TimeOriginUnixMs == nil || chunk.SessionStartOffsetMs == nil || chunk.ChunkStartOffsetMs == nil || chunk.ChunkEndOffsetMs == nil || chunk.SentAtUnixMs == nil {
		return out, errors.New("required numeric fields cannot be null or absent")
	}
	for _, n := range []*float64{chunk.TimeOriginUnixMs, chunk.SessionStartOffsetMs, chunk.ChunkStartOffsetMs, chunk.ChunkEndOffsetMs, chunk.SentAtUnixMs} {
		if !finite(*n) || *n < 0 {
			return out, errors.New("timestamps and offsets must be finite and non-negative")
		}
	}
	if *chunk.ChunkStartOffsetMs < *chunk.SessionStartOffsetMs || *chunk.ChunkEndOffsetMs < *chunk.ChunkStartOffsetMs || *chunk.ChunkEndOffsetMs-*chunk.SessionStartOffsetMs > maxPlaybackDurationMs {
		return out, errors.New("chunk bounds are invalid or exceed 24 hours")
	}
	if !oneOf(chunk.EndReason, "interval", "runtime_end", "application_exit", "unmount_timeout", "pagehide", "media_error", "media_change", "recovered_after_restart") || (*chunk.Final != (chunk.EndReason != "interval")) {
		return out, errors.New("final flag does not agree with endReason")
	}
	end, err := timestampFromOffset(*chunk.TimeOriginUnixMs, *chunk.ChunkEndOffsetMs)
	if err != nil || end.After(now.Add(10*time.Minute)) {
		return out, errors.New("chunk timestamp is invalid or too far in the future")
	}
	if sent, err := timestampFromOffset(*chunk.SentAtUnixMs, 0); err != nil || sent.After(now.Add(10*time.Minute)) {
		return out, errors.New("sentAtUnixMs is invalid or too far in the future")
	}
	if chunk.XR == nil || chunk.Lifecycle == nil || chunk.MediaEpochs == nil || chunk.Seeks == nil {
		return out, errors.New("xr, lifecycle, mediaEpochs, and seeks are required")
	}
	if err := validateXR(chunk.XR); err != nil {
		return out, err
	}
	if err := validateLifecycle(chunk.Lifecycle, *chunk.SessionStartOffsetMs, *chunk.ChunkEndOffsetMs); err != nil {
		return out, err
	}
	if len(chunk.MediaEpochs) > maxPlaybackEpochs {
		return out, errors.New("too many media epoch fragments")
	}
	if len(chunk.Seeks) > maxChunkSeeks {
		return out, errors.New("too many seek events")
	}
	timelineIDs := map[string]bool{}
	timelineSeqs := map[int]bool{}
	allTimelines := make([]TimelineV1, 0)
	lastGeneration := math.MinInt
	var sessionPlaybackID string
	var sessionMedia *MediaIdentityV1
	for i := range chunk.MediaEpochs {
		e := &chunk.MediaEpochs[i]
		if e.Generation == nil || *e.Generation < lastGeneration || e.StartOffsetMs == nil || e.EndOffsetMs == nil || e.StartsEpoch == nil || e.EndsEpoch == nil {
			return out, errors.New("invalid epoch fragment required fields")
		}
		lastGeneration = *e.Generation
		if !canonicalUUID(e.PlaybackID) || *e.StartOffsetMs < *chunk.ChunkStartOffsetMs || *e.EndOffsetMs > *chunk.ChunkEndOffsetMs || *e.EndOffsetMs < *e.StartOffsetMs || !oneOf(e.EndReason, "interval", "source_change", "xr_end", "unmount", "media_error") {
			return out, errors.New("invalid epoch fragment")
		}
		if err := validateMedia(e.Media); err != nil {
			return out, err
		}
		if sessionPlaybackID == "" {
			sessionPlaybackID, sessionMedia = e.PlaybackID, e.Media
		} else if e.PlaybackID != sessionPlaybackID || !equalJSON(sessionMedia, e.Media) {
			return out, errors.New("a playback session cannot contain multiple media identities")
		}
		out.timelines += len(e.Timelines)
		if out.timelines > maxChunkTimelines {
			return out, errors.New("too many timelines")
		}
		slices.SortFunc(e.Timelines, compareTimelines)
		previousEnd := *e.StartOffsetMs
		for j := range e.Timelines {
			t := &e.Timelines[j]
			if !canonicalUUID(t.TimelineID) || timelineIDs[t.TimelineID] || t.Sequence == nil || *t.Sequence < 1 || timelineSeqs[*t.Sequence] {
				return out, errors.New("timeline IDs and sequences must be valid and unique")
			}
			timelineIDs[t.TimelineID], timelineSeqs[*t.Sequence] = true, true
			if err := validateTimeline(t, *chunk.SchemaVersion, *e.StartOffsetMs, *e.EndOffsetMs, previousEnd); err != nil {
				return out, err
			}
			previousEnd = *t.EndOffsetMs
			allTimelines = append(allTimelines, *t)
			if *chunk.SchemaVersion == 3 {
				out.samples += len(t.SamplesV3)
			} else {
				out.samples += len(t.Samples)
			}
			d := (*t.EndOffsetMs - *t.StartOffsetMs) / 1000
			if t.Kind == "playing" {
				out.played += d
			} else {
				out.buffering += d
			}
		}
	}
	slices.SortFunc(allTimelines, compareTimelines)
	previousEnd := *chunk.ChunkStartOffsetMs
	for i := range allTimelines {
		if *allTimelines[i].StartOffsetMs < previousEnd {
			return out, errors.New("wall-clock timelines overlap across epoch fragments")
		}
		previousEnd = *allTimelines[i].EndOffsetMs
	}
	seekIDs := map[string]bool{}
	for i := range chunk.Seeks {
		if err := validateSeek(&chunk.Seeks[i], *chunk.ChunkStartOffsetMs, *chunk.ChunkEndOffsetMs, seekIDs); err != nil {
			return out, err
		}
	}
	return out, nil
}

func validateXR(xr *XRContextV2) error {
	if !oneOf(xr.Mode, "vr", "ar") || !validString(xr.UserAgent, maxPlaybackString) || !validString(xr.ReferenceSpace, maxPlaybackShort) || xr.EnabledFeatures == nil || xr.SupportedFrameRates == nil || len(xr.EnabledFeatures) > 64 || len(xr.SupportedFrameRates) > 32 {
		return errors.New("invalid XR context")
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

func validateLifecycle(l *XRLifecycleV2, start, end float64) error {
	if l.EnteredOffsetMs == nil {
		return errors.New("lifecycle enteredOffsetMs is required")
	}
	for _, v := range []*float64{l.EnteredOffsetMs, l.EndRequestedOffsetMs, l.RuntimeEndedOffsetMs, l.ApplicationExitedOffsetMs, l.DisposedOffsetMs} {
		if v != nil && (!finite(*v) || *v < start || *v > end) {
			return errors.New("lifecycle offset is outside session bounds")
		}
	}
	for _, v := range []*float64{l.EndRequestedOffsetMs, l.RuntimeEndedOffsetMs, l.ApplicationExitedOffsetMs, l.DisposedOffsetMs} {
		if v != nil && *v < *l.EnteredOffsetMs {
			return errors.New("lifecycle terminal offsets precede entry")
		}
	}
	if l.RuntimeEndedOffsetMs != nil && l.ApplicationExitedOffsetMs != nil && *l.ApplicationExitedOffsetMs < *l.RuntimeEndedOffsetMs {
		return errors.New("application exit precedes runtime end")
	}
	if l.ApplicationExitedOffsetMs != nil && l.DisposedOffsetMs != nil && *l.DisposedOffsetMs < *l.ApplicationExitedOffsetMs {
		return errors.New("dispose precedes application exit")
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
	if m.Width != nil && (*m.Width <= 0 || *m.Width > 32768) || m.Height != nil && (*m.Height <= 0 || *m.Height > 32768) {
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

func validateTimeline(t *TimelineV1, schemaVersion int, epochStart, epochEnd, previousEnd float64) error {
	if !oneOf(t.Kind, "playing", "buffering") || t.StartOffsetMs == nil || t.EndOffsetMs == nil || t.MediaTimeStartSec == nil || t.MediaTimeEndSec == nil || t.DroppedSamples == nil || schemaVersion == 2 && t.Samples == nil || schemaVersion == 3 && t.SamplesV3 == nil {
		return errors.New("timeline required fields are missing")
	}
	if !finite(*t.StartOffsetMs) || !finite(*t.EndOffsetMs) || *t.StartOffsetMs < epochStart || *t.EndOffsetMs > epochEnd || *t.EndOffsetMs <= *t.StartOffsetMs || *t.StartOffsetMs < previousEnd {
		return errors.New("timelines overlap, have zero duration, or are outside epoch bounds")
	}
	sampleCount := len(t.Samples)
	if schemaVersion == 3 {
		sampleCount = len(t.SamplesV3)
	}
	if !inRange(*t.MediaTimeStartSec, 0, 7*24*60*60) || !inRange(*t.MediaTimeEndSec, 0, 7*24*60*60) || *t.DroppedSamples < 0 || !validString(t.StartReason, maxPlaybackShort) || !validString(t.EndReason, maxPlaybackShort) || sampleCount > maxTimelineSamples {
		return errors.New("invalid timeline values")
	}
	if t.Kind == "playing" && t.Transfer != nil || t.Kind == "buffering" && t.Settings != nil {
		return errors.New("timeline data does not match its kind")
	}
	if err := validateSettings(t.Settings); err != nil {
		return err
	}
	if schemaVersion == 2 {
		if err := validatePerformance(t.Performance); err != nil {
			return err
		}
	} else if err := validatePerformanceV3(t.PerformanceV3); err != nil {
		return err
	}
	if err := validateTransfer(t.Transfer); err != nil {
		return err
	}
	if schemaVersion == 2 {
		for i := range t.Samples {
			if err := validateSample(&t.Samples[i], *t.StartOffsetMs, *t.EndOffsetMs); err != nil {
				return err
			}
		}
	} else {
		for i := range t.SamplesV3 {
			if err := validateSampleV3(&t.SamplesV3[i], *t.StartOffsetMs, *t.EndOffsetMs); err != nil {
				return err
			}
		}
	}
	return nil
}

func validatePerformanceV3(p *PerformanceSummaryV3) error {
	if p == nil {
		return nil
	}
	floats := []*float64{p.XRElapsedMs, p.XRCallbackRateHz, p.XRFrameIntervalSumMs, p.XRFrameIntervalMeanMs, p.XRFrameIntervalP95MsMax, p.XRFrameIntervalMaxMs, p.VideoElapsedMs, p.VideoPresentedFrameRateHz, p.RVFCCallbackRateHz, p.DroppedRatio, p.DecodeProcessingDurationSumMs, p.DecodeProcessingDurationMeanMs}
	for _, v := range floats {
		if v != nil && !inRange(*v, 0, maxPlaybackDurationMs) {
			return errors.New("invalid V3 performance value")
		}
	}
	counts := []*int64{p.XRCallbackCount, p.XRExcludedIntervalCount, p.VideoPresentedFrameCount, p.RVFCCallbackCount, p.CoalescedCallbackCount, p.DecodeProcessingSampleCount}
	for _, v := range counts {
		if v == nil || *v < 0 || *v > 1_000_000_000 {
			return errors.New("invalid V3 performance counter")
		}
	}
	for _, v := range []*int64{p.TotalVideoFrames, p.DroppedVideoFrames} {
		if v != nil && (*v < 0 || *v > 1_000_000_000) {
			return errors.New("invalid V3 video counter")
		}
	}
	if p.XRElapsedMs == nil || p.XRFrameIntervalSumMs == nil || p.VideoElapsedMs == nil || p.DecodeProcessingDurationSumMs == nil {
		return errors.New("required V3 performance fields are missing")
	}
	if (p.TotalVideoFrames == nil) != (p.DroppedVideoFrames == nil) {
		return errors.New("V3 video quality counters must both be available or unavailable")
	}
	if p.DroppedVideoFrames != nil && p.TotalVideoFrames != nil && *p.DroppedVideoFrames > *p.TotalVideoFrames {
		return errors.New("invalid V3 dropped frame values")
	}
	if p.DroppedRatio != nil && !inRange(*p.DroppedRatio, 0, 1) {
		return errors.New("invalid V3 dropped ratio")
	}
	if !rateMatches(p.XRCallbackRateHz, *p.XRCallbackCount, *p.XRElapsedMs) || !rateMatches(p.VideoPresentedFrameRateHz, *p.VideoPresentedFrameCount, *p.VideoElapsedMs) || !rateMatches(p.RVFCCallbackRateHz, *p.RVFCCallbackCount, *p.VideoElapsedMs) {
		return errors.New("V3 performance rate does not match counters")
	}
	if !meanMatches(p.XRFrameIntervalMeanMs, *p.XRCallbackCount, *p.XRFrameIntervalSumMs) || !meanMatches(p.DecodeProcessingDurationMeanMs, *p.DecodeProcessingSampleCount, *p.DecodeProcessingDurationSumMs) {
		return errors.New("V3 performance mean does not match counters")
	}
	if p.DroppedRatio != nil && (p.TotalVideoFrames == nil || *p.TotalVideoFrames == 0 || math.Abs(*p.DroppedRatio-float64(*p.DroppedVideoFrames)/float64(*p.TotalVideoFrames)) > 1e-6) {
		return errors.New("V3 dropped ratio does not match counters")
	}
	return nil
}

func rateMatches(rate *float64, count int64, elapsedMs float64) bool {
	if elapsedMs == 0 {
		return rate == nil || count == 0 && math.Abs(*rate) < 1e-6
	}
	return rate != nil && math.Abs(*rate-float64(count)*1000/elapsedMs) < 1e-6
}

func meanMatches(mean *float64, count int64, sum float64) bool {
	if count == 0 {
		return mean == nil || math.Abs(*mean) < 1e-6
	}
	return mean != nil && math.Abs(*mean-sum/float64(count)) < 1e-6
}

func validateSampleV3(s *TimelineSampleV3, start, end float64) error {
	if s.WindowStartOffsetMs == nil || s.WindowEndOffsetMs == nil || s.Partial == nil || *s.WindowStartOffsetMs < start || *s.WindowEndOffsetMs > end || *s.WindowEndOffsetMs <= *s.WindowStartOffsetMs || s.XRWindowContinuous == nil || s.PlaybackQualityAvailable == nil || s.PlaybackQualityCounterReset == nil {
		return errors.New("V3 sample window is outside timeline bounds")
	}
	p := &PerformanceSummaryV3{XRCallbackCount: s.XRCallbackCount, XRElapsedMs: s.XRElapsedMs, XRCallbackRateHz: s.XRCallbackRateHz, XRFrameIntervalSumMs: s.XRFrameIntervalSumMs, XRFrameIntervalMeanMs: s.XRFrameIntervalMeanMs, XRFrameIntervalP95MsMax: s.XRFrameIntervalP95Ms, XRFrameIntervalMaxMs: s.XRFrameIntervalMaxMs, XRExcludedIntervalCount: s.XRExcludedIntervalCount, VideoElapsedMs: s.VideoElapsedMs, VideoPresentedFrameCount: s.VideoPresentedFrameCount, VideoPresentedFrameRateHz: s.VideoPresentedFrameRateHz, RVFCCallbackCount: s.RVFCCallbackCount, RVFCCallbackRateHz: s.RVFCCallbackRateHz, CoalescedCallbackCount: s.CoalescedCallbackCount, TotalVideoFrames: s.TotalVideoFrames, DroppedVideoFrames: s.DroppedVideoFrames, DroppedRatio: s.DroppedRatio, DecodeProcessingDurationSumMs: s.DecodeProcessingDurationSumMs, DecodeProcessingSampleCount: s.DecodeProcessingSampleCount, DecodeProcessingDurationMeanMs: s.DecodeProcessingDurationMeanMs}
	if err := validatePerformanceV3(p); err != nil {
		return err
	}
	if math.Abs(*s.XRElapsedMs-(*s.WindowEndOffsetMs-*s.WindowStartOffsetMs)) > 1e-3 {
		return errors.New("V3 XR elapsed time does not match window")
	}
	if s.XRFrameIntervalMeanMs != nil && *s.XRCallbackCount > 0 && math.Abs(*s.XRFrameIntervalMeanMs-*s.XRFrameIntervalSumMs/float64(*s.XRCallbackCount)) > 1e-6 {
		return errors.New("V3 XR mean does not match counters")
	}
	if s.XRFrameIntervalMeanMs != nil && s.XRFrameIntervalP95Ms != nil && s.XRFrameIntervalMaxMs != nil && (*s.XRFrameIntervalMeanMs > *s.XRFrameIntervalP95Ms || *s.XRFrameIntervalP95Ms > *s.XRFrameIntervalMaxMs) {
		return errors.New("V3 XR interval ordering is invalid")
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
	for _, v := range []string{s.FileProjection, s.EffectiveProjection, s.RefreshPreference} {
		if !validString(v, maxPlaybackShort) {
			return errors.New("invalid effective setting string")
		}
	}
	if s.ProjectionOverride != nil && !validString(*s.ProjectionOverride, maxPlaybackShort) {
		return errors.New("invalid projection override")
	}
	if !inRange(*s.Zoom, -1000, 1000) || !inRange(*s.EffectiveOpacity, 0, 1) {
		return errors.New("invalid effective setting")
	}
	for _, v := range []*float64{s.FisheyeFOV, s.RequestedRate, s.ActualSessionRate, s.RenderScaleRequested, s.RenderScaleEffective, s.FoveationEffective, s.Sharpening, s.PlaybackRate} {
		if v != nil && !inRange(*v, 0, 1000) {
			return errors.New("invalid effective numeric setting")
		}
	}
	return nil
}

func validatePerformance(p *PerformanceSummaryV1) error {
	if p == nil {
		return nil
	}
	for _, v := range []*float64{p.ActualFPS, p.AverageFrameMs, p.P95FrameMsMax, p.WorstFrameMs, p.ElapsedMs, p.PresentedFPS, p.ProcessingMs} {
		if v != nil && !inRange(*v, 0, maxPlaybackDurationMs) {
			return errors.New("invalid performance value")
		}
	}
	for _, v := range []*int64{p.FrameCount, p.SkippedPresentedFrames, p.DroppedFrames, p.TotalFrames} {
		if v != nil && (*v < 0 || *v > 1_000_000_000) {
			return errors.New("invalid frame counter")
		}
	}
	if p.DroppedRatio != nil && !inRange(*p.DroppedRatio, 0, 1) || p.DroppedFrames != nil && p.TotalFrames != nil && *p.DroppedFrames > *p.TotalFrames {
		return errors.New("invalid dropped frame values")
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
	if t.Bytes != nil && (*t.Bytes < 0 || *t.Bytes > 1<<50) || *t.RequestCount < 0 || *t.RequestCount > 100000 {
		return errors.New("invalid transfer counters")
	}
	for _, v := range []*float64{t.DurationMs, t.BitsPerSecond, t.BufferedGainSec, t.FillRate} {
		if v != nil && !inRange(*v, 0, 1e15) {
			return errors.New("invalid transfer value")
		}
	}
	if t.UnavailableReason != nil && !validString(*t.UnavailableReason, maxPlaybackShort) {
		return errors.New("invalid unavailable reason")
	}
	return nil
}

func validateSample(s *TimelineSampleV1, start, end float64) error {
	if s.AtOffsetMs == nil || s.Partial == nil || !finite(*s.AtOffsetMs) || *s.AtOffsetMs < start || *s.AtOffsetMs > end {
		return errors.New("sample is outside timeline bounds")
	}
	p := PerformanceSummaryV1{ActualFPS: s.ActualFPS, AverageFrameMs: s.AverageFrameMs, P95FrameMsMax: s.P95FrameMs, WorstFrameMs: s.WorstFrameMs, FrameCount: s.FrameCount, ElapsedMs: s.ElapsedMs, PresentedFPS: s.PresentedFPS, SkippedPresentedFrames: s.SkippedPresentedFrames, DroppedFrames: s.DroppedFrames, TotalFrames: s.TotalFrames, DroppedRatio: s.DroppedRatio, ProcessingMs: s.ProcessingMs}
	return validatePerformance(&p)
}

func validateSeek(s *SeekEventV2, start, end float64, ids map[string]bool) error {
	if !canonicalUUID(s.SeekID) || ids[s.SeekID] || s.Generation == nil || s.AtOffsetMs == nil || s.FromMediaTimeSec == nil || s.ToMediaTimeSec == nil || s.DistanceSec == nil {
		return errors.New("invalid seek required fields")
	}
	ids[s.SeekID] = true
	if !inRange(*s.AtOffsetMs, start, end) || !inRange(*s.FromMediaTimeSec, 0, 7*24*60*60) || !inRange(*s.ToMediaTimeSec, 0, 7*24*60*60) || !finite(*s.DistanceSec) || *s.DistanceSec < 0 {
		return errors.New("invalid seek values")
	}
	delta := *s.ToMediaTimeSec - *s.FromMediaTimeSec
	direction := "none"
	if delta > 1e-6 {
		direction = "forward"
	} else if delta < -1e-6 {
		direction = "backward"
	}
	if s.Direction != direction || math.Abs(*s.DistanceSec-math.Abs(delta)) > 1e-3 {
		return errors.New("seek direction or distance is inconsistent")
	}
	return nil
}

func persistPlaybackChunk(ctx context.Context, stored *persistedPlaybackChunk, computed chunkComputed) (string, bool, error) {
	ctx, span := XBVRTrace.Start(ctx, "api.persistPlaybackChunk")
	defer span.End()
	playbackPersistMu.Lock()
	defer playbackPersistMu.Unlock()
	sessionID := stored.Chunk.SessionID
	dir := playbackSessionDir(sessionID)
	if err := os.MkdirAll(filepath.Join(dir, "chunks"), 0o700); err != nil {
		return "", false, err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return "", false, err
	}
	manifest, err := readManifest(ctx, sessionID)
	if errors.Is(err, os.ErrNotExist) {
		manifest = playbackManifest{SchemaVersion: 2, PayloadSchemaVersion: *stored.Chunk.SchemaVersion, SessionID: sessionID, ChunksByID: map[string]playbackManifestEntry{}, ChunksBySequence: map[int]playbackManifestEntry{}, OTel: playbackOTelMetadata{State: "none"}}
		if err := reconcilePlaybackManifest(ctx, &manifest); err != nil {
			return "", false, err
		}
	} else if err != nil {
		return "", false, err
	}
	if manifest.PayloadSchemaVersion == 0 {
		manifest.PayloadSchemaVersion = *stored.Chunk.SchemaVersion
	}
	if manifest.PayloadSchemaVersion != *stored.Chunk.SchemaVersion {
		return "", false, errChunkSequenceConflict
	}
	if owner, found, err := findChunkOwner(ctx, stored.Chunk.ChunkID); err != nil {
		return "", false, err
	} else if found && owner != sessionID {
		return "", false, errChunkIDConflict
	}
	if existing, ok := manifest.ChunksByID[stored.Chunk.ChunkID]; ok {
		if existing.Digest != stored.Server.PayloadDigest || existing.Sequence != *stored.Chunk.Sequence {
			return "", false, errChunkIDConflict
		}
		return filepath.Join(dir, existing.Path), true, nil
	}
	if existing, ok := manifest.ChunksBySequence[*stored.Chunk.Sequence]; ok && existing.ChunkID != stored.Chunk.ChunkID {
		return "", false, errChunkSequenceConflict
	}
	if manifest.Finalized {
		return "", false, errSessionFinalized
	}
	if manifest.AcceptedBytes+int64(stored.Server.PayloadBytes) > maxSessionBytes || manifest.TimelineCount+computed.timelines > maxSessionTimelines || manifest.SampleCount+computed.samples > maxSessionSamples || len(manifest.ChunksByID) >= maxSessionChunks {
		return "", false, errSessionLimits
	}
	rel := filepath.Join("chunks", fmt.Sprintf("%04d-%s.json", *stored.Chunk.Sequence, stored.Chunk.ChunkID))
	path := filepath.Join(dir, rel)
	if err := writeJSONExclusive(ctx, path, stored); err != nil {
		return "", false, err
	}
	entry := playbackManifestEntry{ChunkID: stored.Chunk.ChunkID, Sequence: *stored.Chunk.Sequence, Digest: stored.Server.PayloadDigest, Path: rel, Bytes: stored.Server.PayloadBytes, Final: *stored.Chunk.Final}
	manifest.ChunksByID[entry.ChunkID] = entry
	manifest.ChunksBySequence[entry.Sequence] = entry
	manifest.AcceptedBytes += int64(entry.Bytes)
	manifest.TimelineCount += computed.timelines
	manifest.SampleCount += computed.samples
	if entry.Final {
		if manifest.FinalChunkID == "" {
			manifest.FinalChunkID = entry.ChunkID
		}
	}
	if err := writeJSONAtomic(ctx, filepath.Join(dir, "manifest.json"), &manifest); err != nil {
		if removeErr := os.Remove(path); removeErr != nil {
			slog.WarnContext(ctx, "Failed to remove uncommitted telemetry chunk", "path", path, "error", removeErr)
		} else if syncErr := syncDir(filepath.Dir(path)); syncErr != nil {
			slog.WarnContext(ctx, "Failed to sync telemetry chunk rollback", "path", path, "error", syncErr)
		}
		return "", false, err
	}
	return path, false, nil
}

func assemblePlaybackSession(ctx context.Context, manifest *playbackManifest) (*playbackFinalReport, error) {
	ctx, span := XBVRTrace.Start(ctx, "api.assemblePlaybackSession")
	defer span.End()
	if manifest.FinalChunkID == "" || len(manifest.ChunksBySequence) == 0 {
		return nil, errors.New("session has no final chunk")
	}
	entries := make([]playbackManifestEntry, 0, len(manifest.ChunksBySequence))
	for _, e := range manifest.ChunksBySequence {
		entries = append(entries, e)
	}
	slices.SortFunc(entries, func(a, b playbackManifestEntry) int { return a.Sequence - b.Sequence })
	for i, e := range entries {
		if e.Sequence != i+1 {
			return nil, fmt.Errorf("missing chunk sequence %d", i+1)
		}
		if e.Final != (i == len(entries)-1) {
			return nil, errors.New("exactly one final chunk must have the highest sequence")
		}
	}
	finalCount := 0
	for _, e := range entries {
		if e.Final {
			finalCount++
		}
	}
	if finalCount != 1 {
		return nil, errors.New("session must contain exactly one final chunk")
	}
	chunks := make([]persistedPlaybackChunk, len(entries))
	for i, e := range entries {
		if err := readJSONFile(filepath.Join(playbackSessionDir(manifest.SessionID), e.Path), &chunks[i]); err != nil {
			return nil, fmt.Errorf("chunk %d is missing or corrupt: %w", e.Sequence, err)
		}
		canonical, _ := json.Marshal(chunks[i].Chunk)
		if sha256Hex(canonical) != e.Digest {
			return nil, fmt.Errorf("chunk %d digest mismatch", e.Sequence)
		}
	}
	first, last := &chunks[0], &chunks[len(chunks)-1]
	report := &playbackFinalReport{SchemaVersion: *first.Chunk.SchemaVersion, SessionID: manifest.SessionID, TimeOriginUnixMs: *first.Chunk.TimeOriginUnixMs, SessionStartOffsetMs: *first.Chunk.SessionStartOffsetMs, SessionEndOffsetMs: *last.Chunk.ChunkEndOffsetMs, EndReason: last.Chunk.EndReason, XR: *first.Chunk.XR, Lifecycle: *last.Chunk.Lifecycle, MediaEpochs: []assembledMediaEpoch{}, Seeks: []SeekEventV2{}, ContributingChunks: entries}
	var sessionPlaybackID string
	var sessionMedia *MediaIdentityV1
	for i := range chunks {
		for j := range chunks[i].Chunk.MediaEpochs {
			fragment := &chunks[i].Chunk.MediaEpochs[j]
			if sessionPlaybackID == "" {
				sessionPlaybackID, sessionMedia = fragment.PlaybackID, fragment.Media
			} else if fragment.PlaybackID != sessionPlaybackID || !equalJSON(sessionMedia, fragment.Media) {
				return nil, errors.New("a playback session cannot contain multiple media identities")
			}
		}
	}
	if sessionPlaybackID == "" {
		return nil, errors.New("a finalized playback session must identify its media")
	}
	report.Server.FirstReceivedAt, report.Server.LastReceivedAt = first.Server.FirstReceivedAt, first.Server.LastReceivedAt
	timelineIDs := map[string]bool{}
	seekIDs := map[string]bool{}
	epochs := map[string]int{}
	generationOwners := map[int]string{}
	closed := map[string]bool{}
	lastTimelineSeq := 0
	lastGeneration := math.MinInt
	previousChunkEnd := *first.Chunk.ChunkStartOffsetMs
	previousTimelineEnd := *first.Chunk.SessionStartOffsetMs
	previousFragmentEnd := *first.Chunk.SessionStartOffsetMs
	for ci := range chunks {
		ch := &chunks[ci]
		if ch.Chunk.SchemaVersion == nil || *ch.Chunk.SchemaVersion != report.SchemaVersion {
			return nil, errors.New("mixed payload schema versions")
		}
		if *ch.Chunk.TimeOriginUnixMs != report.TimeOriginUnixMs || *ch.Chunk.SessionStartOffsetMs != report.SessionStartOffsetMs || !equalJSON(ch.Chunk.XR, &report.XR) {
			return nil, errors.New("incompatible session or XR metadata across chunks")
		}
		if *ch.Chunk.ChunkStartOffsetMs < previousChunkEnd {
			return nil, errors.New("chunk ranges overlap")
		}
		if *ch.Chunk.Lifecycle.EnteredOffsetMs != *first.Chunk.Lifecycle.EnteredOffsetMs {
			return nil, errors.New("lifecycle entry changed across chunks")
		}
		if !lifecycleSnapshotCompatible(ch.Chunk.Lifecycle, last.Chunk.Lifecycle) {
			return nil, errors.New("lifecycle snapshot changed incompatibly across chunks")
		}
		previousChunkEnd = *ch.Chunk.ChunkEndOffsetMs
		if ch.Server.FirstReceivedAt.Before(report.Server.FirstReceivedAt) {
			report.Server.FirstReceivedAt = ch.Server.FirstReceivedAt
		}
		if ch.Server.LastReceivedAt.After(report.Server.LastReceivedAt) {
			report.Server.LastReceivedAt = ch.Server.LastReceivedAt
		}
		for fi := range ch.Chunk.MediaEpochs {
			f := &ch.Chunk.MediaEpochs[fi]
			if *f.Generation < lastGeneration || *f.StartOffsetMs < previousFragmentEnd {
				return nil, errors.New("epoch fragments overlap or a generation reappears after a newer generation")
			}
			lastGeneration = *f.Generation
			previousFragmentEnd = *f.EndOffsetMs
			if owner, ok := generationOwners[*f.Generation]; ok && owner != f.PlaybackID {
				return nil, errors.New("media generation maps to multiple playback IDs")
			}
			generationOwners[*f.Generation] = f.PlaybackID
			epochIndex, exists := epochs[f.PlaybackID]
			if !exists {
				if !*f.StartsEpoch {
					return nil, errors.New("first epoch fragment does not start epoch")
				}
				report.MediaEpochs = append(report.MediaEpochs, assembledMediaEpoch{Generation: *f.Generation, PlaybackID: f.PlaybackID, StartOffsetMs: *f.StartOffsetMs, Media: *f.Media, Timelines: []TimelineV1{}})
				epochIndex = len(report.MediaEpochs) - 1
				epochs[f.PlaybackID] = epochIndex
			}
			e := &report.MediaEpochs[epochIndex]
			if exists {
				if *f.StartsEpoch || closed[f.PlaybackID] || e.Generation != *f.Generation || !equalJSON(&e.Media, f.Media) || *f.StartOffsetMs < e.EndOffsetMs {
					return nil, errors.New("incompatible epoch fragments")
				}
			}
			e.EndOffsetMs = *f.EndOffsetMs
			e.EndReason = f.EndReason
			if *f.EndsEpoch {
				closed[f.PlaybackID] = true
			}
			for ti := range f.Timelines {
				t := f.Timelines[ti]
				if timelineIDs[t.TimelineID] || *t.Sequence <= lastTimelineSeq || *t.StartOffsetMs < previousTimelineEnd {
					return nil, errors.New("timeline IDs/sequences are not globally unique and ordered, or timelines overlap")
				}
				timelineIDs[t.TimelineID] = true
				lastTimelineSeq = *t.Sequence
				previousTimelineEnd = *t.EndOffsetMs
				e.Timelines = append(e.Timelines, t)
				d := (*t.EndOffsetMs - *t.StartOffsetMs) / 1000
				if t.Kind == "playing" {
					report.Server.PlayedSeconds += d
				} else {
					report.Server.BufferingSeconds += d
				}
			}
		}
		for _, s := range ch.Chunk.Seeks {
			if seekIDs[s.SeekID] {
				return nil, errors.New("seek IDs must be globally unique")
			}
			seekIDs[s.SeekID] = true
			report.Seeks = append(report.Seeks, s)
		}
	}
	if len(report.MediaEpochs) > maxPlaybackEpochs || len(timelineIDs) > maxSessionTimelines {
		return nil, errors.New("assembled report exceeds limits")
	}
	for i := 1; i < len(report.MediaEpochs); i++ {
		if report.MediaEpochs[i].Generation <= report.MediaEpochs[i-1].Generation {
			return nil, errors.New("media generations must be strictly increasing")
		}
	}
	if err := validateLifecycle(&report.Lifecycle, report.SessionStartOffsetMs, report.SessionEndOffsetMs); err != nil {
		return nil, err
	}
	if len(report.MediaEpochs) != 1 {
		return nil, errors.New("a finalized playback session must contain exactly one media identity")
	}
	if report.Lifecycle.RuntimeEndedOffsetMs == nil && report.Lifecycle.ApplicationExitedOffsetMs == nil && report.Lifecycle.DisposedOffsetMs == nil && report.EndReason != "recovered_after_restart" && report.EndReason != "pagehide" && report.EndReason != "media_change" {
		return nil, errors.New("final lifecycle has no terminal signal")
	}
	report.Server.ClockSkewMs = float64(report.Server.LastReceivedAt.UnixMilli()) - *last.Chunk.SentAtUnixMs
	enrichReportMediaEncoding(ctx, report)
	return report, nil
}

// enrichReportMediaEncoding resolves encoding-level metrics (codec profile,
// level, bit depth, pixel format, colour transfer) from the files table for
// every media identity in the report. It runs at finalize time so the
// persisted final report and its reconstructed trace carry the exact encoding
// of the played file, independent of what the client could observe.
func enrichReportMediaEncoding(ctx context.Context, report *playbackFinalReport) {
	fileIDs := make([]int64, 0, len(report.MediaEpochs))
	seen := map[int64]bool{}
	for i := range report.MediaEpochs {
		if id := report.MediaEpochs[i].Media.FileID; id != nil && *id > 0 && !seen[*id] {
			seen[*id] = true
			fileIDs = append(fileIDs, *id)
		}
	}
	if len(fileIDs) == 0 {
		return
	}
	db, _ := models.GetDB(ctx)
	files, err := gorm.G[models.File](db).Where("id IN ?", fileIDs).Find(ctx)
	if err != nil {
		slog.DebugContext(ctx, "Failed to resolve file encoding metrics for telemetry report", "error", err)
		return
	}
	byID := make(map[int64]models.File, len(files))
	for i := range files {
		byID[int64(files[i].ID)] = files[i]
	}
	for i := range report.MediaEpochs {
		m := &report.MediaEpochs[i].Media
		if m.FileID == nil {
			continue
		}
		f, ok := byID[*m.FileID]
		if !ok {
			continue
		}
		m.CodecProfile = f.VideoProfile
		m.CodecLevel = f.VideoLevel
		m.BitDepth = f.VideoBitDepth
		m.PixFmt = f.VideoPixFmt
		m.ColorTransfer = f.VideoColorTransfer
	}
}

func reconstructPlaybackTrace(ctx context.Context, report *playbackFinalReport) (traceID string, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("OTel reconstruction panic: %v", recovered)
		}
	}()
	start, e := timestampFromOffset(report.TimeOriginUnixMs, report.SessionStartOffsetMs)
	if e != nil {
		return "", e
	}
	end, e := timestampFromOffset(report.TimeOriginUnixMs, report.SessionEndOffsetMs)
	if e != nil {
		return "", e
	}
	rootCtx, root := playbackTracer.Start(context.WithoutCancel(ctx), "webxr.playback", trace.WithNewRoot(), trace.WithTimestamp(start))
	sc := root.SpanContext()
	if !sc.IsValid() || !root.IsRecording() {
		root.End(trace.WithTimestamp(end))
		return "", nil
	}
	traceID = sc.TraceID().String()
	files := map[int64]bool{}
	playing, buffering := 0, 0
	for ei := range report.MediaEpochs {
		e := &report.MediaEpochs[ei]
		files[*e.Media.FileID] = true
		for ti := range e.Timelines {
			if e.Timelines[ti].Kind == "playing" {
				playing++
			} else {
				buffering++
			}
		}
	}
	fileIDs := make([]int64, 0, len(files))
	for id := range files {
		fileIDs = append(fileIDs, id)
	}
	slices.Sort(fileIDs)
	rootAttrs := []attribute.KeyValue{attribute.String("playback.session_id", report.SessionID), attribute.Bool("playback.completed", true), attribute.String("playback.end_reason", report.EndReason), attribute.Float64("playback.played_seconds", report.Server.PlayedSeconds), attribute.Float64("playback.buffering_seconds", report.Server.BufferingSeconds), attribute.Int("playback.media_epoch_count", len(report.MediaEpochs)), attribute.Int("playback.playing_span_count", playing), attribute.Int("playback.buffering_span_count", buffering), attribute.Int64Slice("playback.file_ids", fileIDs), attribute.String("xr.mode", report.XR.Mode), attribute.String("xr.reference_space", report.XR.ReferenceSpace), attribute.StringSlice("xr.enabled_features", report.XR.EnabledFeatures), attribute.Float64Slice("xr.supported_frame_rates", report.XR.SupportedFrameRates), attribute.String("client.user_agent", report.XR.UserAgent), attribute.Int("telemetry.schema_version", report.SchemaVersion), attribute.Float64("telemetry.client_clock_skew_ms", report.Server.ClockSkewMs), attribute.String("telemetry.received_at", report.Server.LastReceivedAt.Format(time.RFC3339Nano)), attribute.Int("telemetry.chunk_count", len(report.ContributingChunks))}
	if report.MediaEpochs[0].Media.SceneID != nil {
		rootAttrs = append(rootAttrs, attribute.String("playback.scene_ids", *report.MediaEpochs[0].Media.SceneID))
	}
	root.SetAttributes(rootAttrs...)
	for ei := range report.MediaEpochs {
		e := &report.MediaEpochs[ei]
		for ti := range e.Timelines {
			t := &e.Timelines[ti]
			ts, _ := timestampFromOffset(report.TimeOriginUnixMs, *t.StartOffsetMs)
			te, _ := timestampFromOffset(report.TimeOriginUnixMs, *t.EndOffsetMs)
			_, child := playbackTracer.Start(rootCtx, "webxr."+t.Kind, trace.WithTimestamp(ts))
			child.SetAttributes(timelineAttributes(report.SchemaVersion, e, t)...)
			if report.SchemaVersion == 3 {
				for si := range t.SamplesV3 {
					s := &t.SamplesV3[si]
					at, _ := timestampFromOffset(report.TimeOriginUnixMs, *s.WindowEndOffsetMs)
					child.AddEvent("webxr.performance_sample", trace.WithTimestamp(at), trace.WithAttributes(sampleAttributesV3(s)...))
				}
			} else {
				for si := range t.Samples {
					s := &t.Samples[si]
					at, _ := timestampFromOffset(report.TimeOriginUnixMs, *s.AtOffsetMs)
					child.AddEvent("webxr.performance_sample", trace.WithTimestamp(at), trace.WithAttributes(sampleAttributes(s)...))
				}
			}
			child.End(trace.WithTimestamp(te))
		}
	}
	root.End(trace.WithTimestamp(end))
	return traceID, nil
}

func timelineAttributes(schemaVersion int, e *assembledMediaEpoch, t *TimelineV1) []attribute.KeyValue {
	m := &e.Media
	a := []attribute.KeyValue{attribute.Int("playback.media_generation", e.Generation), attribute.Float64("playback.media_time_start_seconds", *t.MediaTimeStartSec), attribute.Float64("playback.media_time_end_seconds", *t.MediaTimeEndSec), attribute.String("playback.start_reason", t.StartReason), attribute.String("playback.end_reason", t.EndReason), attribute.Int64("video.file_id", *m.FileID), attribute.String("video.filename", m.Filename), attribute.String("video.codec", m.Codec), attribute.String("video.file_projection", m.FileProjection)}
	if m.SceneID != nil {
		a = append(a, attribute.String("scene.id", *m.SceneID))
	}
	if m.ScenePK != nil {
		a = append(a, attribute.Int64("scene.pk", *m.ScenePK))
	}
	if m.DurationSec != nil {
		a = append(a, attribute.Float64("video.duration_seconds", *m.DurationSec))
	}
	if m.Width != nil {
		a = append(a, attribute.Int("video.width", *m.Width))
	}
	if m.Height != nil {
		a = append(a, attribute.Int("video.height", *m.Height))
	}
	if m.SourceFPS != nil {
		a = append(a, attribute.Float64("video.source_fps", *m.SourceFPS))
	}
	if m.BitrateBPS != nil {
		a = append(a, attribute.Int64("video.bitrate_bps", *m.BitrateBPS))
	}
	if m.CodecProfile != "" {
		a = append(a, attribute.String("video.codec_profile", m.CodecProfile))
	}
	if m.CodecLevel != 0 {
		a = append(a, attribute.Int("video.codec_level", m.CodecLevel))
	}
	if m.BitDepth != 0 {
		a = append(a, attribute.Int("video.bit_depth", m.BitDepth))
	}
	if m.PixFmt != "" {
		a = append(a, attribute.String("video.pix_fmt", m.PixFmt))
	}
	if m.ColorTransfer != "" {
		a = append(a, attribute.String("video.color_transfer", m.ColorTransfer))
	}
	if t.Performance != nil {
		p := t.Performance
		a = appendOptionalFloat(a, "playback.performance.actual_fps", p.ActualFPS)
		a = appendOptionalFloat(a, "playback.performance.average_frame_ms", p.AverageFrameMs)
		a = appendOptionalFloat(a, "playback.performance.p95_frame_ms_max", p.P95FrameMsMax)
		a = appendOptionalFloat(a, "playback.performance.worst_frame_ms", p.WorstFrameMs)
		a = appendOptionalInt(a, "playback.performance.frame_count", p.FrameCount)
		a = appendOptionalFloat(a, "playback.performance.elapsed_ms", p.ElapsedMs)
		a = appendOptionalInt(a, "playback.performance.dropped_frames", p.DroppedFrames)
		a = appendOptionalInt(a, "playback.performance.total_frames", p.TotalFrames)
		a = appendOptionalFloat(a, "playback.performance.dropped_ratio", p.DroppedRatio)
	}
	if schemaVersion == 3 && t.PerformanceV3 != nil {
		p := t.PerformanceV3
		a = appendOptionalFloat(a, "xr.app_frame_rate_hz", p.XRCallbackRateHz)
		a = appendOptionalInt(a, "xr.app_frame_count", p.XRCallbackCount)
		a = appendOptionalFloat(a, "xr.measurement_window_ms", p.XRElapsedMs)
		a = appendOptionalFloat(a, "xr.frame_interval.mean_ms", p.XRFrameIntervalMeanMs)
		a = appendOptionalFloat(a, "xr.frame_interval.p95_ms_max", p.XRFrameIntervalP95MsMax)
		a = appendOptionalFloat(a, "xr.frame_interval.max_ms", p.XRFrameIntervalMaxMs)
		a = appendOptionalFloat(a, "video.presented_frame_rate_hz", p.VideoPresentedFrameRateHz)
		a = appendOptionalInt(a, "video.presented_frame_count", p.VideoPresentedFrameCount)
		a = appendOptionalFloat(a, "video.measurement_window_ms", p.VideoElapsedMs)
		a = appendOptionalFloat(a, "video.rvfc.callback_rate_hz", p.RVFCCallbackRateHz)
		a = appendOptionalInt(a, "video.rvfc.callback_count", p.RVFCCallbackCount)
		a = appendOptionalInt(a, "video.rvfc.coalesced_callback_count", p.CoalescedCallbackCount)
		a = appendOptionalInt(a, "video.decode.total_frame_count", p.TotalVideoFrames)
		a = appendOptionalInt(a, "video.decode.dropped_frame_count", p.DroppedVideoFrames)
		a = appendOptionalFloat(a, "video.decode.dropped_frame_ratio", p.DroppedRatio)
		a = appendOptionalFloat(a, "video.decode.processing_duration.mean_ms", p.DecodeProcessingDurationMeanMs)
		a = appendOptionalInt(a, "video.decode.processing_duration.sample_count", p.DecodeProcessingSampleCount)
	}
	if t.Settings != nil {
		s := t.Settings
		a = append(a, attribute.String("video.projection", s.EffectiveProjection), attribute.Float64("video.zoom", *s.Zoom), attribute.String("xr.refresh_preference", s.RefreshPreference), attribute.Float64("render.scale_requested", *s.RenderScaleRequested), attribute.Float64("render.scale_effective", *s.RenderScaleEffective), attribute.Bool("render.msaa_requested", *s.MSAARequested), attribute.Bool("render.msaa_effective", *s.MSAAEffective), attribute.Bool("render.foveation_requested", *s.FoveationRequested), attribute.Bool("render.anisotropy", *s.Anisotropy), attribute.Bool("render.mipmap", *s.Mipmap), attribute.Float64("render.sharpening", *s.Sharpening), attribute.Bool("render.ar_transparency", *s.ARTransparency), attribute.Float64("render.effective_opacity", *s.EffectiveOpacity), attribute.Float64("video.playback_rate", *s.PlaybackRate))
		if s.ProjectionOverride != nil {
			a = append(a, attribute.String("video.projection_override", *s.ProjectionOverride))
		}
		a = appendOptionalFloat(a, "video.fisheye_fov", s.FisheyeFOV)
		a = appendOptionalFloat(a, "xr.refresh_requested", s.RequestedRate)
		a = appendOptionalFloat(a, "xr.refresh_active", s.ActualSessionRate)
		a = appendOptionalFloat(a, "render.foveation_effective", s.FoveationEffective)
	}
	if t.Transfer != nil {
		v := t.Transfer
		a = append(a, attribute.String("playback.transfer.source", v.Source), attribute.Bool("playback.transfer.estimated", *v.Estimated), attribute.Float64("playback.buffered_gain_seconds", *v.BufferedGainSec), attribute.Int("playback.transfer.request_count", *v.RequestCount))
		a = appendOptionalInt(a, "playback.transfer.bytes", v.Bytes)
		a = appendOptionalFloat(a, "playback.transfer.duration_ms", v.DurationMs)
		a = appendOptionalFloat(a, "playback.transfer.bits_per_second", v.BitsPerSecond)
		a = appendOptionalFloat(a, "playback.buffer_fill_rate", v.FillRate)
		if v.UnavailableReason != nil {
			a = append(a, attribute.String("playback.transfer.unavailable_reason", *v.UnavailableReason))
		}
	}
	return a
}

func sampleAttributesV3(s *TimelineSampleV3) []attribute.KeyValue {
	a := []attribute.KeyValue{attribute.Bool("partial", *s.Partial), attribute.Bool("xr.window_continuous", *s.XRWindowContinuous), attribute.Bool("video.playback_quality_available", *s.PlaybackQualityAvailable), attribute.Bool("video.playback_quality_counter_reset", *s.PlaybackQualityCounterReset)}
	a = appendOptionalFloat(a, "window.start_offset_ms", s.WindowStartOffsetMs)
	a = appendOptionalFloat(a, "window.end_offset_ms", s.WindowEndOffsetMs)
	a = appendOptionalFloat(a, "xr.app_frame_rate_hz", s.XRCallbackRateHz)
	a = appendOptionalInt(a, "xr.app_frame_count", s.XRCallbackCount)
	a = appendOptionalFloat(a, "xr.frame_interval.mean_ms", s.XRFrameIntervalMeanMs)
	a = appendOptionalFloat(a, "xr.frame_interval.p95_ms", s.XRFrameIntervalP95Ms)
	a = appendOptionalFloat(a, "xr.frame_interval.max_ms", s.XRFrameIntervalMaxMs)
	a = appendOptionalFloat(a, "video.presented_frame_rate_hz", s.VideoPresentedFrameRateHz)
	a = appendOptionalInt(a, "video.presented_frame_count", s.VideoPresentedFrameCount)
	a = appendOptionalFloat(a, "video.rvfc.callback_rate_hz", s.RVFCCallbackRateHz)
	a = appendOptionalInt(a, "video.rvfc.callback_count", s.RVFCCallbackCount)
	a = appendOptionalInt(a, "video.rvfc.coalesced_callback_count", s.CoalescedCallbackCount)
	a = appendOptionalInt(a, "video.decode.total_frame_count", s.TotalVideoFrames)
	a = appendOptionalInt(a, "video.decode.dropped_frame_count", s.DroppedVideoFrames)
	a = appendOptionalFloat(a, "video.decode.dropped_frame_ratio", s.DroppedRatio)
	a = appendOptionalFloat(a, "video.decode.processing_duration.mean_ms", s.DecodeProcessingDurationMeanMs)
	return a
}

func sampleAttributes(s *TimelineSampleV1) []attribute.KeyValue {
	a := []attribute.KeyValue{attribute.Bool("partial", *s.Partial)}
	a = appendOptionalFloat(a, "actual_fps", s.ActualFPS)
	a = appendOptionalFloat(a, "average_frame_ms", s.AverageFrameMs)
	a = appendOptionalFloat(a, "p95_frame_ms", s.P95FrameMs)
	a = appendOptionalFloat(a, "worst_frame_ms", s.WorstFrameMs)
	a = appendOptionalInt(a, "frame_count", s.FrameCount)
	a = appendOptionalFloat(a, "elapsed_ms", s.ElapsedMs)
	a = appendOptionalFloat(a, "presented_fps", s.PresentedFPS)
	a = appendOptionalInt(a, "skipped_presented_frames", s.SkippedPresentedFrames)
	a = appendOptionalInt(a, "dropped_frames", s.DroppedFrames)
	a = appendOptionalInt(a, "total_frames", s.TotalFrames)
	a = appendOptionalFloat(a, "dropped_ratio", s.DroppedRatio)
	a = appendOptionalFloat(a, "processing_ms", s.ProcessingMs)
	return a
}

func persistRawPlaybackPayload(ctx context.Context, receivedAt time.Time, digest string, raw []byte) (string, error) {
	ctx, span := XBVRTrace.Start(ctx, "api.persistRawPlaybackPayload")
	defer span.End()
	playbackPersistMu.Lock()
	defer playbackPersistMu.Unlock()
	dir := filepath.Join(common.AppDir, "telemetry", "playback", "incoming", receivedAt.Format("2006-01-02"))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return "", err
	}
	var path string
	created := false
	for i := 0; i < 100; i++ {
		path = filepath.Join(dir, fmt.Sprintf("%d-%s.body", receivedAt.UnixNano()+int64(i), digest[:16]))
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		if _, err = f.Write(raw); err == nil {
			err = f.Sync()
		}
		closeErr := f.Close()
		if err == nil {
			err = closeErr
		}
		if err != nil {
			os.Remove(path)
			return "", err
		}
		created = true
		break
	}
	if !created {
		return "", errors.New("unable to allocate raw capture path")
	}
	if err := syncDir(filepath.Dir(path)); err != nil {
		return "", err
	}
	day := receivedAt.Format("2006-01-02")
	if rawCleanupDay != day {
		rawCleanupDay = day
		if files, bytes, err := cleanupRawPlaybackPayloads(ctx, receivedAt); err != nil {
			slog.WarnContext(ctx, "Failed to clean raw telemetry inbox", "error", err)
		} else if files > 0 {
			slog.InfoContext(ctx, "Cleaned raw telemetry inbox", "files", files, "bytes", bytes)
			rawDeletedFiles.Add(ctx, int64(files))
			rawDeletedBytes.Add(ctx, bytes)
		}
	}
	return path, nil
}

type rawCaptureInfo struct {
	path string
	size int64
	mod  time.Time
}

func cleanupRawPlaybackPayloads(ctx context.Context, now time.Time) (int, int64, error) {
	ctx, span := XBVRTrace.Start(ctx, "api.cleanupRawPlaybackPayloads")
	defer span.End()
	root := filepath.Join(common.AppDir, "telemetry", "playback", "incoming")
	var files []rawCaptureInfo
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		info, e := d.Info()
		if e != nil {
			return e
		}
		files = append(files, rawCaptureInfo{path, info.Size(), info.ModTime()})
		return nil
	})
	if err != nil {
		return 0, 0, err
	}
	slices.SortFunc(files, func(a, b rawCaptureInfo) int { return a.mod.Compare(b.mod) })
	total := int64(0)
	for _, f := range files {
		total += f.size
	}
	deleted := 0
	deletedBytes := int64(0)
	cutoff := now.Add(-30 * 24 * time.Hour)
	for _, f := range files {
		if !f.mod.Before(cutoff) && total <= maxRawArchiveBytes {
			continue
		}
		if err := os.Remove(f.path); err != nil {
			return deleted, deletedBytes, err
		}
		deleted++
		deletedBytes += f.size
		total -= f.size
	}
	return deleted, deletedBytes, nil
}

func readManifest(ctx context.Context, sessionID string) (playbackManifest, error) {
	ctx, span := XBVRTrace.Start(ctx, "api.readManifest")
	defer span.End()
	var m playbackManifest
	err := readJSONFile(filepath.Join(playbackSessionDir(sessionID), "manifest.json"), &m)
	if m.ChunksByID == nil {
		m.ChunksByID = map[string]playbackManifestEntry{}
	}
	if m.ChunksBySequence == nil {
		m.ChunksBySequence = map[int]playbackManifestEntry{}
	}
	if err == nil {
		if reconcileErr := reconcilePlaybackManifest(ctx, &m); reconcileErr != nil {
			return m, reconcileErr
		}
	}
	return m, err
}

func reconcilePlaybackManifest(ctx context.Context, manifest *playbackManifest) error {
	ctx, span := XBVRTrace.Start(ctx, "api.reconcilePlaybackManifest")
	defer span.End()
	dir := filepath.Join(playbackSessionDir(manifest.SessionID), "chunks")
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	changed := false
	for _, file := range entries {
		if file.IsDir() || !strings.HasSuffix(file.Name(), ".json") {
			continue
		}
		rel := filepath.Join("chunks", file.Name())
		var stored persistedPlaybackChunk
		if err := readJSONFile(filepath.Join(playbackSessionDir(manifest.SessionID), rel), &stored); err != nil {
			return fmt.Errorf("corrupt orphan chunk %s: %w", file.Name(), err)
		}
		if stored.Chunk.SessionID != manifest.SessionID || stored.Chunk.Sequence == nil || stored.Chunk.Final == nil || !canonicalUUID(stored.Chunk.ChunkID) {
			return fmt.Errorf("invalid orphan chunk %s", file.Name())
		}
		if stored.Chunk.SchemaVersion == nil || manifest.PayloadSchemaVersion != 0 && manifest.PayloadSchemaVersion != *stored.Chunk.SchemaVersion {
			return fmt.Errorf("orphan chunk %s has an incompatible payload schema", file.Name())
		}
		if manifest.PayloadSchemaVersion == 0 {
			manifest.PayloadSchemaVersion = *stored.Chunk.SchemaVersion
			changed = true
		}
		canonical, err := json.Marshal(stored.Chunk)
		if err != nil || sha256Hex(canonical) != stored.Server.PayloadDigest {
			return fmt.Errorf("orphan chunk %s has an invalid digest", file.Name())
		}
		if known, ok := manifest.ChunksByID[stored.Chunk.ChunkID]; ok {
			if known.Digest != stored.Server.PayloadDigest || known.Sequence != *stored.Chunk.Sequence || known.Path != rel {
				return fmt.Errorf("manifest conflicts with chunk %s", file.Name())
			}
			continue
		}
		if known, ok := manifest.ChunksBySequence[*stored.Chunk.Sequence]; ok && known.ChunkID != stored.Chunk.ChunkID {
			return fmt.Errorf("orphan chunk %s conflicts with sequence %d", file.Name(), *stored.Chunk.Sequence)
		}
		computed, err := validatePlaybackChunk(&stored.Chunk, playbackNow().UTC())
		if err != nil {
			return fmt.Errorf("invalid orphan chunk %s: %w", file.Name(), err)
		}
		entry := playbackManifestEntry{ChunkID: stored.Chunk.ChunkID, Sequence: *stored.Chunk.Sequence, Digest: stored.Server.PayloadDigest, Path: rel, Bytes: stored.Server.PayloadBytes, Final: *stored.Chunk.Final}
		manifest.ChunksByID[entry.ChunkID] = entry
		manifest.ChunksBySequence[entry.Sequence] = entry
		manifest.AcceptedBytes += int64(entry.Bytes)
		manifest.TimelineCount += computed.timelines
		manifest.SampleCount += computed.samples
		if entry.Final && manifest.FinalChunkID == "" {
			manifest.FinalChunkID = entry.ChunkID
		}
		changed = true
	}
	if changed {
		return writeJSONAtomic(ctx, filepath.Join(playbackSessionDir(manifest.SessionID), "manifest.json"), manifest)
	}
	return nil
}

func findChunkOwner(ctx context.Context, chunkID string) (string, bool, error) {
	ctx, span := XBVRTrace.Start(ctx, "api.findChunkOwner")
	defer span.End()
	root := filepath.Join(common.AppDir, "telemetry", "playback", "sessions")
	dirs, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	for _, dir := range dirs {
		if !dir.IsDir() || !canonicalUUID(dir.Name()) {
			continue
		}
		var manifest playbackManifest
		if err := readJSONFile(filepath.Join(root, dir.Name(), "manifest.json"), &manifest); errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			return "", false, err
		}
		if _, ok := manifest.ChunksByID[chunkID]; ok {
			return dir.Name(), true, nil
		}
	}
	return "", false, nil
}
func readJSONFile(path string, dst any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, dst)
}
func writeJSONExclusive(ctx context.Context, path string, value any) error {
	ctx, span := XBVRTrace.Start(ctx, "api.writeJSONExclusive")
	defer span.End()
	b, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	tmp, err := os.CreateTemp(filepath.Dir(path), ".chunk-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if err = tmp.Chmod(0o600); err == nil {
		_, err = tmp.Write(b)
	}
	if err == nil {
		err = tmp.Sync()
	}
	closeErr := tmp.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err := os.Link(tmpPath, path); err != nil {
		return err
	}
	return syncDir(filepath.Dir(path))
}
func writeJSONAtomic(ctx context.Context, path string, value any) error {
	ctx, span := XBVRTrace.Start(ctx, "api.writeJSONAtomic")
	defer span.End()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	tmp, err := os.CreateTemp(filepath.Dir(path), ".telemetry-*.tmp")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err = tmp.Chmod(0o600); err == nil {
		_, err = tmp.Write(b)
	}
	if err == nil {
		err = tmp.Sync()
	}
	closeErr := tmp.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err = os.Rename(name, path); err != nil {
		return err
	}
	return syncDir(filepath.Dir(path))
}
func syncDir(path string) error {
	d, err := os.Open(path)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

func setChunkAttributes(span trace.Span, c *PlaybackTelemetryChunkV2) {
	a := []attribute.KeyValue{attribute.String("telemetry.decoded.session_id", c.SessionID), attribute.String("telemetry.decoded.chunk_id", c.ChunkID), attribute.String("playback.end_reason", c.EndReason), attribute.Int("playback.epoch_fragment_count", len(c.MediaEpochs)), attribute.Int("playback.seek_count", len(c.Seeks))}
	if c.SchemaVersion != nil {
		a = append(a, attribute.Int("telemetry.schema_version", *c.SchemaVersion))
	}
	if c.Sequence != nil {
		a = append(a, attribute.Int("telemetry.chunk_sequence", *c.Sequence))
	}
	if c.Final != nil {
		a = append(a, attribute.Bool("telemetry.chunk_final", *c.Final))
	}
	files := map[int64]bool{}
	var sceneID string
	timelines, samples := 0, 0
	for _, e := range c.MediaEpochs {
		if e.Media != nil && e.Media.FileID != nil {
			files[*e.Media.FileID] = true
		}
		if e.Media != nil && e.Media.SceneID != nil {
			sceneID = *e.Media.SceneID
		}
		timelines += len(e.Timelines)
		for _, t := range e.Timelines {
			samples += len(t.Samples)
		}
	}
	fileIDs := make([]int64, 0, len(files))
	for id := range files {
		fileIDs = append(fileIDs, id)
	}
	slices.Sort(fileIDs)
	a = append(a, attribute.Int("playback.timeline_count", timelines), attribute.Int("playback.performance_sample_count", samples), attribute.Int64Slice("playback.file_ids", fileIDs))
	if sceneID != "" {
		a = append(a, attribute.String("playback.scene_ids", sceneID))
	}
	span.SetAttributes(a...)
}
func compareTimelines(a, b TimelineV1) int {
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
}
func equalJSON(a, b any) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return bytes.Equal(x, y)
}

func lifecycleSnapshotCompatible(current, final *XRLifecycleV2) bool {
	pairs := [][2]*float64{
		{current.EndRequestedOffsetMs, final.EndRequestedOffsetMs},
		{current.RuntimeEndedOffsetMs, final.RuntimeEndedOffsetMs},
		{current.ApplicationExitedOffsetMs, final.ApplicationExitedOffsetMs},
		{current.DisposedOffsetMs, final.DisposedOffsetMs},
	}
	for _, pair := range pairs {
		if pair[0] != nil && (pair[1] == nil || *pair[0] != *pair[1]) {
			return false
		}
	}
	return true
}
func appendOptionalFloat(a []attribute.KeyValue, k string, v *float64) []attribute.KeyValue {
	if v != nil {
		return append(a, attribute.Float64(k, *v))
	}
	return a
}
func appendOptionalInt(a []attribute.KeyValue, k string, v *int64) []attribute.KeyValue {
	if v != nil {
		return append(a, attribute.Int64(k, *v))
	}
	return a
}
func boundedError(err error) string {
	s := err.Error()
	if len(s) > 512 {
		return s[:512]
	}
	return s
}
func playbackSessionDir(id string) string {
	return filepath.Join(common.AppDir, "telemetry", "playback", "sessions", id)
}
func sha256Hex(b []byte) string          { d := sha256.Sum256(b); return hex.EncodeToString(d[:]) }
func finite(n float64) bool              { return !math.IsNaN(n) && !math.IsInf(n, 0) }
func inRange(n, min, max float64) bool   { return finite(n) && n >= min && n <= max }
func validString(s string, max int) bool { return utf8.ValidString(s) && len(s) <= max }
func oneOf(s string, v ...string) bool   { return slices.Contains(v, s) }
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
	ns := (originMs + offsetMs) * 1e6
	if !finite(ns) || ns > float64(math.MaxInt64) {
		return time.Time{}, errors.New("timestamp overflow")
	}
	return time.Unix(0, int64(math.Round(ns))).UTC(), nil
}
