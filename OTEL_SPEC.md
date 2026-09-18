# WebXR Playback Trace Implementation Specification

> Temporary implementation guide. This file exists only while the feature is
> being implemented and verified. Delete it after the implementation passes all
> automated and MCP-assisted checks. Permanent maintenance notes belong in
> `web/src/components/vr/README.md`.

## Goal

Capture the WebXR player's lifecycle, playback state, buffering, projection and
render settings, and runtime performance as a coherent manual trace that starts
when an immersive XR session enters and stops when that same XR session exits.

The preferred result is an OpenTelemetry trace visible in the configured OTel
backend. The primary requirement, however, is reliable observability of player
signals during development. If faithful OTel reconstruction is impractical or
blocks delivery, the API must persist the validated report as JSON so it can be
inspected and replayed later. JSON persistence is an acceptable first shipping
result; losing the report because OTel export is unavailable is not.

Implementation order is mandatory:

1. Establish exclusive player/session ownership and typed hooks.
2. Verify hook delivery with browser and IWER MCP tools.
3. Build and verify the browser trace state machine.
4. Add bounded API ingestion and durable JSON persistence.
5. Add OTel reconstruction when it can be done correctly.
6. Verify the complete flow and delete this file.

## Scope

- Trace immersive WebXR sessions only. Flat-player playback is out of scope.
- One actual `XRSession` object maps to one logical trace.
- A component may enter multiple XR sessions; each session gets a new trace.
- Scene or file changes during a live XR session create media epochs inside the
  same trace. They do not end the XR trace.
- Player-led and runtime-led exits must both finalize the trace exactly once.
- Performance and buffering measurements are diagnostic, best-effort values.
- No standalone OTel metrics are required.
- Actual played time is derived from validated `playing` wall-clock intervals,
  not from media-position deltas.

## Success Levels

### Required: persisted player report

The browser submits a bounded, versioned JSON report. The API validates,
deduplicates, and persists it atomically. A developer can inspect the report
without requiring an OTel collector.

### Preferred: reconstructed OTel trace

After persistence, the server reconstructs one OTel root span and chronological
child spans using historical timestamps. OTel export is best effort and must not
affect report acceptance or persistence.

### Explicit non-goals

- Generic client-defined OTel ingestion.
- Arbitrary span names, attributes, links, resources, or trace state.
- Exact preservation of client-selected OTel trace/span IDs.
- Guaranteed delivery after browser or headset process crashes.
- Exactly-once delivery to an external OTel collector.
- Treating Resource Timing as exact bytes decoded or consumed.

## Existing Player Constraints

- `WebXRPlayer` owns one stable video element and one A-Frame scene.
- `VIDEO_ID` is global and A-Frame uses `document.querySelector`; concurrent
  WebXR players are unsafe, not merely undesirable.
- `ScenePage` is reused when only `/scenes/:id` changes. Local player state does
  not automatically reset.
- The grid requests an XR session before the player/A-Frame scene is mounted.
- React StrictMode replays effects in development.
- `adoptXRSession` emits `enter-vr` manually and emits `exit-vr` after the
  renderer's `sessionend` cleanup barrier.
- The XR video loops, so `ended` is not a reliable loop boundary.
- Preview and hover videos can coexist with the primary player. Hooks must bind
  only to the exact `videoRef.current` owned by `WebXRPlayer`.

## Phase 1: Ownership and Hook System

Telemetry must not be added until this phase is manually verified.

### Architecture

Use three layers.

#### Per-player event source

Each `WebXRPlayer` owns a typed event source. It converts React, media-element,
A-Frame, and WebXR callbacks into normalized events. It performs no network or
OTel work.

Every event carries:

```ts
interface PlayerEventBase {
  playerId: string
  xrSessionId: string | null
  mediaGeneration: number
  sequence: number
  atOffsetMs: number
}
```

`atOffsetMs` is sampled from `performance.now()`. The controller captures one
`performance.timeOrigin` and never builds trace ordering from repeated
`Date.now()` calls.

#### Exclusive XR coordinator

A module-level coordinator grants one exclusive pending/active WebXR lease:

```ts
interface XRPlayerLease {
  token: string
  playerId: string
  state: 'requesting' | 'granted' | 'adopting' | 'presenting' | 'closing'
  mediaGeneration: number
}
```

Lease acquisition is synchronous. Every asynchronous continuation validates
the lease token, XR session identity, and media generation before mutating state
or emitting an event. A second launch fails closed and ends any newly granted,
unadopted session.

#### Trace controller

Added only after hook verification. It subscribes to one per-player event
source, reconciles state, and builds one logical report per `XRSession`.

### Pending session ownership

The caller of `requestImmersiveSession` retains ownership until the child player
explicitly adopts the session:

```ts
interface PendingXRLaunch {
  id: string
  promise: Promise<XRSession>
  cancelled: boolean
  adopted: boolean
}
```

`ScenesPage.openXR` must set a synchronous `pendingLaunchRef` before calling
`requestImmersiveSession`; React state alone does not prevent rapid double
activation before a render commits.

If the route, overlay, or player disappears before adoption, mark the launch
cancelled and end a session that resolves later:

```ts
void launch.promise.then((session) => {
  if (!launch.adopted) return session.end()
})
```

### Hook catalog

```ts
type PlayerEvent =
  | PlayerMounted
  | PlayerDisposed
  | XRRequestStarted
  | XRRequestGranted
  | XRRequestFailed
  | XRAdoptionStarted
  | XREntered
  | XREndRequested
  | XRVisibilityChanged
  | XRRuntimeEnded
  | XRApplicationExited
  | DocumentVisibilityChanged
  | PageHidden
  | PageShown
  | MediaClosing
  | MediaChanged
  | MediaLoadStarted
  | MediaMetadataLoaded
  | PlayRequested
  | PlayRequestFailed
  | PlaybackPlaying
  | PlaybackPaused
  | PlaybackWaiting
  | PlaybackStalled
  | PlaybackSeeking
  | PlaybackSeeked
  | PlaybackEnded
  | PlaybackError
  | PlaybackLooped
  | PlaybackRateChanged
  | BufferProgress
  | ScrubStarted
  | ScrubCommitted
  | SettingsRequested
  | SettingsEffective
  | PerformanceSample
```

### Exact hook placement

#### Request and grant

- In `ScenesPage.openXR`, emit request started before
  `requestImmersiveSession`; emit grant/failure from that promise while checking
  the pending-launch token.
- In `WebXRPlayer.enterImmersive`, do the same for manual entry.
- Request or grant does not start the trace.

#### Adoption

- Emit adoption started immediately before `adoptXRSession` calls
  `renderer.xr.setSession`.
- Mark the pending launch adopted only when the player assumes responsibility
  for the concrete session.
- Adoption completion does not start the trace.

#### Operational entry

- A-Frame `enter-vr` starts the logical trace.
- Use the concrete `XRSession` object as the in-memory identity and create one
  random `xrSessionId`/`reportId` for the report.
- Reset all session and media performance baselines synchronously here; do not
  share initialization with the delayed placement timer.
- Snapshot effective settings and atomic media identity.
- Call `video.play`, recording its rejection only as a diagnostic. Actual
  played time starts on the video's `playing` event.

#### Exit intent and completion

- `WebXRPlayer.exit()` emits end requested only.
- Renderer/WebXR `sessionend` is the authoritative runtime terminal event.
- A-Frame `exit-vr` is application cleanup completion.
- Component cleanup is a final safety net when no runtime terminal event was
  observed.
- The first terminal condition closes open timelines and marks the report for
  final submission. Later terminal/cleanup signals enrich lifecycle metadata
  but cannot submit a second report.
- Cancel the delayed entry placement/performance timer at exit.

Install XR lifecycle listeners once per A-Frame scene. Read changing callbacks,
files, and settings through refs; do not recreate lifecycle listeners whenever
React props or preferences change.

#### XR and document visibility

- Listen to the concrete `XRSession`'s `visibilitychange` and record
  `visible`, `visible-blurred`, or `hidden`.
- Record document `visibilitychange` independently.
- Neither visibility signal alone means XR exited or media stopped advancing.

#### Media element

Install one stable adapter on the exact XR `videoRef.current` for:

```text
loadstart loadedmetadata durationchange resize play playing pause waiting
stalled seeking seeked ended emptied error abort progress ratechange timeupdate
```

Semantics:

- `play` records intent; `playing` starts actual playback.
- `waiting` starts buffering only when playback is intended and no seek is
  active.
- `stalled` is diagnostic and does not independently start buffering.
- `suspend` is not buffering.
- `canplay` does not end buffering; `playing` does.
- Source replacement can emit `pause`, `abort`, `emptied`, and `loadstart` in
  browser-dependent order. Explicit generation transitions take precedence.
- `pause`, terminal media error, source replacement, and XR terminal signals
  close an active timeline once.
- `timeupdate` is a coarse checkpoint, not a timeline transition.

#### Scrubbing and seeking

Add semantic `scrub_started` and `scrub_committed` callbacks at the seek-widget
boundary. Do not emit one telemetry event for every pointer movement.

Native `seeking`/`seeked` events are authoritative media boundaries. Waiting
during a seek does not create a buffering timeline. After `seeked`, reopen
playing only after `playing` occurs.

#### Looping

Detect loop wrap only when all are true:

- Same session and media generation.
- No active seek.
- Previous position is near duration.
- New position is near zero.
- Playback remains intended.
- The backward jump is larger than a jitter threshold.

A loop splits playing at the same wall-clock instant and records a loop event;
it is not classified as user seeking.

#### Settings

Record requested and effective values separately. A rejected or next-session
setting request does not split the current playing span.

Track:

- File projection, projection override, and effective projection.
- Fisheye FOV and zoom.
- Refresh preference, requested rate, and actual session rate.
- Render scale requested/effective.
- MSAA requested/effective.
- Foveation requested/effective.
- Anisotropy, mipmap, and sharpening.
- AR transparency and effective opacity.
- Playback rate.

When an effective rendering setting changes during actual playback, close the
current playing timeline and open another at exactly the same offset. This
changes immutable span attributes without introducing a false playback gap.
Recenter is an event and does not split playing.

### Media generation and navigation

An atomic media identity is captured when a generation begins:

```ts
interface MediaIdentity {
  sceneId: string | null
  scenePk: number | null
  fileId: number
  filename: string
  playbackId: string
  durationSec: number | null
  width: number | null
  height: number | null
  codec: string
  sourceFps: number | null
  bitrateBps: number | null
  fileProjection: string
}
```

Before telemetry attribution, fix same-route scene navigation so `playFile`,
`showPreview`, and `playerTime` cannot carry from scene A into scene B. Never
combine a newly rendered scene ID with a stale selected file.

Source transition ordering:

1. Reject further old-generation callbacks.
2. Flush the old generation's partial performance sample.
3. Close its active timeline and media epoch.
4. Increment generation.
5. Reset seek, buffering, loop, quality, transfer, and frame baselines.
6. Install the new atomic media identity and unique `playbackId`.
7. Update the source and call `load()`.
8. Open the new epoch on `loadstart`; enrich it on `loadedmetadata`.

The media URL may include a non-secret generation correlation value:

```text
/api/dms/file/{file-id}?dnt=true&playback={playbackId}
```

Do not export the complete URL. Every late promise, frame callback, resource
entry, and media event must check generation before attribution.

### Flat/XR transition

The Flat control must not immediately mount a flat video while XR cleanup is in
progress. Request XR end, await renderer `sessionend` or a bounded cleanup
timeout, dispose resources, release the exclusive lease, and only then notify
`ScenePlayer` to mount the flat player.

### Performance monitor

Extend the existing A-Frame performance monitor with explicit flush/reset
operations. Flush before media replacement and before XR state removal so
sessions shorter than the normal interval produce a `partial: true` sample.

Samples carry session ID and generation. Ignore stale samples.

Aggregate correctly:

- Weight average FPS and processing values by elapsed time or sample count as
  appropriate.
- Calculate dropped ratio as total dropped divided by total frames.
- Do not average p95 values; preserve bounded sample events and record the
  maximum observed p95 as `p95FrameMsMax`.
- Treat lower current quality counters as a source/reset boundary, never a
  negative delta.

### Hook debug surface

During implementation expose:

```ts
window.__XBVR_VR_HOOKS__ = {
  snapshot(): {
    owner: XRPlayerLease | null
    activePlayerCount: number
    presenting: boolean
    xrSessionId: string | null
    mediaGeneration: number
    lastSequence: number
  }
  events(): readonly PlayerEvent[]
  clear(): void
}
```

Keep at most 500 events. Log lifecycle events with `[vr-hooks]`, high-frequency
samples at debug level, and exclusivity violations at error level. Remove or
development-gate this surface after verification.

### Phase 1 acceptance

- Rapid double activation creates at most one session request/lease.
- A session granted after its owner unmounts is ended.
- StrictMode effect replay creates no false XR report.
- Runtime-led and player-led exit both reach one terminal report state.
- Re-entry on the same component creates a new report.
- Scene/file changes create epochs without ending the XR trace.
- Old-generation callbacks cannot affect a new generation.
- No listener gaps occur when callbacks/settings change.
- No two WebXR players or global video IDs overlap.

## Phase 2: Browser Trace State Machine

### States

```text
inactive paused seeking buffering playing terminal
```

At each relevant event, reconcile using the current generation and:

```text
xrPresenting playIntent video.paused video.ended video.seeking
video.readyState video.error
```

Transition priority:

```text
terminal > source replacement > seeking > paused/no intent > buffering > playing
```

Only one `playing` or `buffering` timeline may be open. All close/finalize
operations are idempotent.

Played time is the union of validated playing wall-clock intervals. Media-time
start/end and playback rate are diagnostics; seeks and loops cannot inflate or
subtract wall-clock played time.

## Browser Payload V1

One final report describes one XR session and all media epochs it contained.

```ts
interface PlaybackTraceReportV1 {
  schemaVersion: 1
  reportId: string
  xrSessionId: string

  timeOriginUnixMs: number
  traceStartOffsetMs: number
  traceEndOffsetMs: number
  sentAtUnixMs: number

  completed: boolean
  endReason:
    | 'runtime_end'
    | 'application_exit'
    | 'unmount_timeout'
    | 'pagehide'
    | 'media_error'

  xr: XRContextV1
  lifecycle: XRLifecycleV1
  mediaEpochs: MediaEpochV1[]
}

interface XRContextV1 {
  mode: 'vr' | 'ar'
  userAgent: string
  referenceSpace: string
  enabledFeatures: string[]
  supportedFrameRates: number[]
}

interface XRLifecycleV1 {
  enteredOffsetMs: number
  endRequestedOffsetMs: number | null
  runtimeEndedOffsetMs: number | null
  applicationExitedOffsetMs: number | null
  disposedOffsetMs: number | null
}

interface MediaEpochV1 {
  generation: number
  playbackId: string
  startOffsetMs: number
  endOffsetMs: number
  endReason: 'source_change' | 'xr_end' | 'unmount' | 'media_error'
  media: MediaIdentityV1
  timelines: TimelineV1[]
}

interface MediaIdentityV1 {
  sceneId: string | null
  scenePk: number | null
  fileId: number
  filename: string
  durationSec: number | null
  width: number | null
  height: number | null
  codec: string
  sourceFps: number | null
  bitrateBps: number | null
  fileProjection: string
}

interface TimelineV1 {
  sequence: number
  kind: 'playing' | 'buffering'
  startOffsetMs: number
  endOffsetMs: number
  mediaTimeStartSec: number
  mediaTimeEndSec: number
  startReason: string
  endReason: string
  settings: EffectiveSettingsV1 | null
  performance: PerformanceSummaryV1 | null
  transfer: BufferTransferV1 | null
  samples: TimelineSampleV1[]
  droppedSamples: number
}
```

`EffectiveSettingsV1`, `PerformanceSummaryV1`, `BufferTransferV1`, and sample
types must be fixed typed structs with no arbitrary maps or extension fields.

### Transfer measurement

Report independently:

- Buffering wall duration.
- Buffered-seconds gained.
- Media buffer fill rate.
- Network bytes/rate only when attributable through Resource Timing entries
  carrying the exact `playbackId`.

Transfer data must identify its source and uncertainty:

```ts
interface BufferTransferV1 {
  source: 'resource_timing' | 'buffer_growth' | 'unavailable'
  estimated: boolean
  bytes: number | null
  durationMs: number | null
  bitsPerSecond: number | null
  bufferedGainSec: number
  fillRate: number | null
  requestCount: number
  unavailableReason: string | null
}
```

Do not describe buffered-seconds growth as byte transfer rate.

### Report bounds

- Maximum XR duration: 24 hours.
- Maximum media epochs: 128.
- Maximum timelines: 512.
- Maximum samples per timeline: 64.
- Maximum normal JSON body: 256 KiB.
- Target pagehide body: at most 48 KiB.
- All strings and arrays have explicit server-mirrored byte/count limits.
- All numeric values are checked with `Number.isFinite` before serialization.

When trimming, preserve root metadata, epoch/timeline boundaries and summaries,
then first/last samples. Drop intermediate samples evenly and record the count.

### Submission

Normal terminal submission uses silent same-origin `fetch` and may wait for the
acceptance attempt under a short timeout. It must not wait for OTel export.

`pagehide` uses a compact report and a JSON Blob:

```ts
const body = new Blob([JSON.stringify(report)], { type: 'application/json' })
const queued = navigator.sendBeacon('/api/telemetry/playback', body)
```

If beacon returns false, fall back to `fetch` with `keepalive: true`. Beacon true
means queued, not accepted. `beforeunload`/`unload` are not primary mechanisms.

On `pagehide` with `persisted === true`, checkpoint as incomplete rather than
claiming a clean XR exit. On BFCache `pageshow`, continue only if the same live
session/controller still exists; otherwise wait for a new XR entry. The first
version does not promise crash-proof or cross-process session resumption.

## Phase 3: API Ingestion and Persistence

### Route

Add through `api.RR`:

```text
POST /api/telemetry/playback
POST /api/telemetry/playback/
```

Update the golden route test.

### Body limit and middleware order

The telemetry body must be capped before `apiAuthMiddleware`, because auth
currently performs an unbounded `io.ReadAll`.

Required effective order:

```text
detach request cancellation
otelgin
request header attributes
recovery
telemetry body limit
API authentication
response gzip, if retained
telemetry handler
```

Use `http.MaxBytesReader` with a 256 KiB limit. Update auth buffering to handle
read errors and return 413 for `*http.MaxBytesError`; never silently restore a
partial body. Do not apply this small limit globally to backup/restore routes.

Reject non-empty/non-identity `Content-Encoding` with 415. Existing gzip
middleware does not decompress requests.

### Strict JSON decoding

- Parse `Content-Type` with `mime.ParseMediaType` and require
  `application/json`.
- Use an explicit `json.Decoder` with `DisallowUnknownFields`.
- Decode exactly one object and require `io.EOF` afterward.
- Reject empty bodies, trailing values, null required numbers, NaN/infinity,
  unknown enums, and invalid UTF-8/oversized strings.
- Use typed structs and pointer fields where absent/null differs from zero.
- Do not accept generic attribute maps.

### Semantic validation

Validate the complete report before persistence or OTel creation:

- Version and UUID-format identifiers.
- Finite, non-negative offsets.
- Trace end not before start.
- Epochs inside trace bounds and generation strictly increasing.
- Timeline sequence uniqueness.
- Sort timelines by `(startOffsetMs, sequence)` before validation.
- Timelines inside their epoch and mutually exclusive timelines non-overlapping.
- Samples inside timeline bounds.
- Fixed count/string/body limits.
- Sane resolution, FPS, frame-time, bitrate, media-time, and counter ranges.
- Dropped frames not greater than total frames when both are known.
- No file paths, cookies, headers, tokens, or arbitrary URLs.

Compute played time as the interval union of validated playing timelines. Do
not trust a client-provided total.

### Clock handling

Construct timestamps from `timeOriginUnixMs + offsetMs` with checked arithmetic.

- Maximum duration: 24 hours.
- Maximum future skew: 10 minutes.
- Default maximum report age: 7 days.
- Reject nonsensical or strongly future timestamps.
- Do not silently shift completed traces.
- Mark incomplete reports and end them at the last valid client observation.
- Record observed client/server clock skew in persisted metadata and OTel.

### Persistence is authoritative

Persist the validated, normalized report before attempting OTel reconstruction.
Use an app-data telemetry directory, not `/tmp`, with restrictive permissions.
Recommended layout:

```text
<app-data>/telemetry/playback/YYYY-MM-DD/<report-id>.json
```

Persist atomically:

1. Serialize normalized report plus server metadata to a temporary file in the
   target directory.
2. `fsync`/close as appropriate.
3. Rename to the final report-ID path.
4. Never overwrite a different existing payload.

Server metadata:

```json
{
  "receivedAt": "RFC3339Nano",
  "payloadDigest": "sha256-hex",
  "playedSeconds": 0,
  "bufferingSeconds": 0,
  "clockSkewMs": 0,
  "otel": {
    "attempted": false,
    "traceId": "",
    "error": ""
  }
}
```

Do not place detailed reports into `slog` or the credential-capture auth log.
For this route, auth logging should retain only bounded request metadata such as
report ID/body size/digest, not the body contents.

### Idempotency

The report ID is generated when XR enters and reused for retries.

- Same ID and same digest: return the existing accepted result; do not persist
  or export again.
- Same ID and different digest: return 409 Conflict.
- Persisted files provide restart-safe deduplication without requiring an
  in-memory-only cache.
- Concurrent submissions for the same ID must resolve atomically.

### Response contract

Return 202 after validated JSON has been durably persisted, regardless of
whether OTel is configured or succeeds:

```json
{
  "accepted": true,
  "duplicate": false,
  "reportId": "uuid",
  "persisted": true,
  "otelAttempted": true,
  "traceId": "server-generated-id-or-empty"
}
```

Statuses:

- 202: persisted, including identical duplicate.
- 400: malformed JSON.
- 409: report ID reused with different payload.
- 413: body too large.
- 415: unsupported content type/encoding.
- 422: syntactically valid but semantically invalid report.
- 500/503: persistence failed; never claim acceptance.

`202` never means an external collector confirmed delivery.

## Phase 4: Preferred OTel Reconstruction

OTel is attempted only after persistence. Failure updates persisted server
metadata or logs a bounded diagnostic; it does not turn an accepted report into
an API failure.

### Span topology

```text
webxr.playback
├── webxr.playing
├── webxr.buffering
├── webxr.playing
└── ...
```

Timeline spans are direct root children. Media epoch identity is carried on
each child. Optionally add media-epoch boundary events to the root; do not add
long media parent spans unless they materially improve inspection.

### Context and IDs

Keep the short ingestion request trace separate from the historical playback
trace. Use a dedicated tracer scope and `WithNewRoot`:

```go
playbackTracer := otel.Tracer("xbvr.webxr.playback")

rootCtx, root := playbackTracer.Start(
    context.WithoutCancel(ctx),
    "webxr.playback",
    trace.WithNewRoot(),
    trace.WithTimestamp(traceStart),
)

for _, timeline := range timelines {
    _, child := playbackTracer.Start(
        rootCtx,
        timelineSpanName(timeline.Kind),
        trace.WithTimestamp(timelineStart),
    )
    // Fixed validated attributes and bounded events.
    child.End(trace.WithTimestamp(timelineEnd))
}

root.End(trace.WithTimestamp(traceEnd))
```

This uses the real custom `SpanContext` returned by starting the root to parent
children. Do not fabricate a valid parent `SpanContext` to force a trace ID;
that creates an orphaned parent. Do not create a provider/exporter per request
or force-flush the global provider per report.

The API returns the generated root trace ID for correlation. `reportId` remains
the stable browser/persistence correlation key.

### Root attributes

Use fixed low-cardinality keys:

```text
playback.report_id
playback.xr_session_id
playback.completed
playback.end_reason
playback.played_seconds
playback.buffering_seconds
playback.media_epoch_count
playback.playing_span_count
playback.buffering_span_count
playback.file_ids
playback.scene_ids
xr.mode
xr.reference_space
xr.enabled_features
xr.supported_frame_rates
client.user_agent
telemetry.schema_version
telemetry.client_clock_skew_ms
telemetry.received_at
```

### Timeline attributes

Every child carries its media epoch identity:

```text
playback.media_generation
playback.media_time_start_seconds
playback.media_time_end_seconds
playback.start_reason
playback.end_reason
scene.id
scene.pk
video.file_id
video.filename
video.duration_seconds
video.width
video.height
video.codec
video.source_fps
video.bitrate_bps
video.file_projection
```

Playing spans additionally carry effective settings and aggregate performance.
Buffering spans carry buffering duration/growth and explicitly qualified
transfer measurements. Bounded detailed samples become timestamped span events.

Avoid scene titles and full file paths unless a concrete debugging need proves
they are necessary.

### OTel fallback behavior

If any of these are true, retain JSON and skip OTel without failing ingestion:

- Global tracer provider is no-op or no trace exporter is configured.
- Historical reconstruction cannot preserve required timestamps/topology.
- SDK enqueue/export reports an error.
- Reconstructed span volume would exceed safe limits.
- OTel integration materially complicates player/API correctness.

Persisted JSON is the debugging source of truth and can later be replayed by a
separate development command/tool into OTel.

## Testing

### Frontend state-machine tests

- Exclusive lease and rapid double activation.
- Pending grant after cancellation is ended.
- StrictMode setup/cleanup without real entry creates no report.
- Same component exits and re-enters with distinct report IDs.
- `sessionend`, `exit-vr`, and unmount finalize once.
- Scene/file changes create epochs in one XR report.
- Stale source/session callbacks are ignored.
- Playing → seeking → playing creates two playing intervals.
- Playing → waiting → playing creates playing/buffering/playing.
- Waiting during seek creates no false buffering interval.
- Pause during buffering closes buffering.
- Effective settings split playing at one timestamp without a gap.
- Recenter does not split playing.
- Loop wrap is not misclassified as seek.
- Playback-rate changes retain wall-time accounting.
- Performance flush creates a partial final sample.
- Weighted aggregates and counter resets are correct.
- Trimming preserves boundaries and summaries.

### API tests

- Both trailing-slash forms.
- Body cap runs before auth body buffering.
- Exact limit succeeds; over-limit returns 413.
- Unsupported media type/encoding.
- Unknown fields, null required numbers, trailing JSON, and malformed JSON.
- Invalid and overlapping epochs/timelines export/persist nothing.
- Out-of-order valid timelines normalize deterministically.
- Played time uses interval union.
- Timestamp overflow/future/age checks.
- Atomic persistence and restrictive path handling.
- Identical duplicate returns existing result.
- Conflicting duplicate returns 409.
- Concurrent duplicate submissions create one file/export attempt.
- OTel-disabled and OTel-failure paths still return persisted 202.
- Reconstructed root has no parent.
- Children share root trace ID and parent span ID.
- IDs are valid, nonzero, and unique.
- Historical timestamps and bounded events are preserved.
- Ingestion HTTP span is not the playback root parent.

Run:

```sh
go build ./...
go vet ./...
go test ./pkg/...
```

From `web/`:

```sh
mise x -- yarn typecheck
mise x -- yarn build
```

## MCP Verification

Known capabilities/constraints established during planning:

- IWER reports session offered/active state and can accept an offered session.
- IWER cannot create the page's XR offer; Playwright must trigger the page's
  user-activation entry path first.
- IWER can end a live session to exercise runtime-led exit.
- Playwright console/network tools can inspect hook logs and report POSTs.
- No page WebMCP tools are currently registered.
- otel-gui is reachable at `http://localhost:4318/`, but should be inspected in
  a separate browser session/window when possible because it caused Playwright
  timeouts during planning.

Verification sequence:

1. Start otel-gui before XBVR so the startup OTLP probe enables trace export.
2. Open the local Web UI and clear `__XBVR_VR_HOOKS__`.
3. Trigger Enter XR with Playwright, poll until `sessionOffered`, then call
   `iwer_xr_accept_session`.
4. Assert one owner, one entered event, and one player.
5. Exercise seek/scrub and projection/render controls.
6. End through the player control; verify one finalized report.
7. Repeat and call `iwer_xr_end_session`; verify runtime-led finalization.
8. Navigate between scene details while presenting; verify one trace with a
   closed old epoch and a new atomic media epoch.
9. Switch files; verify the same generation behavior.
10. Rapidly activate grid XR entry; verify at most one request/lease.
11. Inspect network requests: exactly one successful final report per XR
    session, with idempotent retries only when needed.
12. Verify the persisted JSON file, played-time computation, and normalized
    timeline ordering independently of OTel.
13. If OTel reconstruction is enabled, wait beyond the five-second batch
    interval and inspect otel-gui for `webxr.playback`, child spans, media
    identities, settings, and performance events.
14. Replay the same report and verify no duplicate persisted file or OTel trace.

## Completion Criteria

- Exclusive ownership and pending-session cleanup are proven.
- Player-led and runtime-led exit deliver terminal hooks exactly once.
- Scene/file navigation produces correct media epochs without overlapping
  players or misattributed identity.
- Browser state-machine and API tests pass.
- Full Go and web checks pass.
- MCP verifies hooks, submission, persistence, and runtime-led exit.
- Every accepted report is durably available as JSON for development.
- OTel traces are visible when reconstruction is enabled, or the documented
  JSON fallback is verified when it is not practical.
- Permanent invariants are added to the VR README.
- Temporary debug globals are removed or development-gated.
- This `OTEL_SPEC.md` file is deleted.
