# WebXR Performance
This document describes the WebXR player's timing model, adaptive refresh
policy, diagnostics, rendering history, known artifacts, and validation rules.
It documents the current implementation, not an idealized browser pipeline.

An 8K player crosses several independent schedulers. A healthy decoder does
not imply a healthy XR renderer, and a headset compositor can keep head motion
responsive while the application misses frames.

Quest 2 can expose 120 Hz, but 120 Hz may not be achievable for every 8K source
on Quest 2. Codec profile, bitrate, source cadence, decoder output, texture
import, thermals, browser version, and rendering load all matter.

## Links
- [`performance.ts`](./performance.ts): metric types and refresh policy.
- [`WebXRPlayer.tsx`](./WebXRPlayer.tsx): sampling and policy integration.
- [`aframe.ts`](./aframe.ts): resources, scheduler, geometry, and XR sampling.
- [`dome.tsx`](./dome.tsx): projection geometry and eye entities.
- [`ControlsPanel.tsx`](./ControlsPanel.tsx): displayed diagnostics.
- [`README.md`](./README.md): component architecture and invariants.
- [WebXR Device API](https://www.w3.org/TR/webxr/)
- [XRSession.requestAnimationFrame](https://developer.mozilla.org/en-US/docs/Web/API/XRSession/requestAnimationFrame)
- [XRSession frame-rate APIs](https://developer.mozilla.org/en-US/docs/Web/API/XRSession/updateTargetFrameRate)
- [requestVideoFrameCallback](https://developer.mozilla.org/en-US/docs/Web/API/HTMLVideoElement/requestVideoFrameCallback)
- [getVideoPlaybackQuality](https://developer.mozilla.org/en-US/docs/Web/API/HTMLVideoElement/getVideoPlaybackQuality)
- [WebXR Layers API](https://www.w3.org/TR/webxrlayers-1/)

## Frame Budgets

| Refresh rate | Period per XR frame |
| --- | ---: |
| 120 Hz | 8.333 ms |
| 90 Hz | 11.111 ms |
| 72 Hz | 13.889 ms |

These are display periods, not pure JavaScript budgets. Simulation, A-Frame
ticks, raycasting, Three.js rendering, command submission, and synchronous
driver work must finish before the runtime's submission deadline. Browser and
compositor overhead consume part of the period. An 8.333 ms callback is already
too late for a 120 Hz deadline.

Video upload can have work on both sides of the API boundary. A JavaScript call
may return before the GPU copy finishes, while import, conversion,
synchronization, or driver bookkeeping can still block or complete too late.

## Distinct Cadences

### Source cadence

`sourceFps` is file metadata (`video_avgfps_val`). It describes average encoded
rate, not decoder throughput or headset output. A 60 fps source in a 120 Hz
session normally repeats each source image for about two XR periods. That is
expected and is not itself a dropped frame. Variable-rate streams, difficult
keyframes, bitrate bursts, and decoder limits are not represented by the
average.

### Video decode and presentation cadence

`requestVideoFrameCallback` (rVFC) runs when a new video frame is submitted for
composition by the media element. XBVR uses it for metadata and to capture the
newest immutable `VideoFrame`. rVFC follows video presentation, not headset
refresh. Its callback can be late, and its count does not prove that a frame was
uploaded into the XR texture before the next deadline.

`getVideoPlaybackQuality()` describes the browser media boundary. It does not
observe Three.js upload, WebGL rendering, XR submission, runtime reprojection,
or the physical display.

### Application XR cadence

Immersive Three.js and A-Frame rendering is driven by the XR session's
`requestAnimationFrame`, not ordinary window rAF. The runtime schedules it
around predicted display times and supplies the `XRFrame` used for poses.

`xbvr-performance-monitor` samples A-Frame `tick(time, delta)` while in VR. It
measures observed application loop cadence. It is closer to XR health than
video counters, but does not directly measure GPU completion or final output.

`window.requestAnimationFrame` can be throttled during presentation. Do not use
it to infer immersive cadence or schedule deadline-sensitive XR work.

### Display and compositor cadence

The compositor is downstream from the application. On Quest, asynchronous
TimeWarp or related reprojection can apply a newer head pose to the most recent
completed application image when a fresh image misses its deadline.

Reprojection is not application rendering. It does not decode a source frame,
upload XBVR's texture, or prove that the app met its deadline. It can keep head
rotation responsive while reusing a stale, retained, or corrupted image. The
current diagnostics have no TimeWarp, compositor-miss, application-to-display
latency, or physical-display telemetry.

## Frame Pipeline

Both eyes and all active projections share one scene-scoped video resource,
preventing independent per-eye 8K textures and duplicate uploads.

The optimized WebGL2 path is:

1. rVFC observes a presented video frame.
2. A new immutable `VideoFrame` replaces `staged`; the old staged frame closes.
3. A-Frame scheduler `tock()` runs after the current render.
4. `tock()` submits at most one frame to the back `VideoFrameTexture`.
5. The source `VideoFrame` stays alive while the upload is pending.
6. The next scheduler `tick()` promotes the back texture and closes the frame.
7. The previous front remains visible until that promotion.

This is one-frame-delayed ping-pong: two GPU textures, at most one staged source frame,
and at most one pending upload. While upload is pending, newer source frames may
replace `staged`, but no second upload starts.

Retaining the pending `VideoFrame` through next-tick promotion is deliberate.
Hardware-decoder-backed imports may retain the source after the upload call.

Temporary Scene List players wait for Three.js `sessionend` before releasing
their video resources and unmounting the A-Frame scene. Normal disposal closes
pending frames without a synchronous `gl.finish`; blocking completion remains
restricted to exceptional upload/fallback paths.

If required APIs are absent or upload fails, the resource falls back to
a normal Three.js `VideoTexture`. That compatibility path lacks the same
explicit GPU-completion guarantees.

## Upload Scheduling

Upload previously started in rVFC, allowing a media callback to initiate heavy
texture work at an arbitrary point in the XR render. This could collide with the
short 120 Hz critical path.

rVFC now captures only the newest staged frame. Upload submission moved into
scheduler `tock()` after rendering. This does not make upload free, but moves its
start away from the current render and protects the front texture. `tick()`
promotes the previous frame's queued work before a later render.

## Adaptive Refresh

The preference is stored under localStorage key `xbvr-vr-refresh-rate` as
`auto` or a numeric rate.

On XR entry:

- `supportedFrameRates` values become finite positive numbers sorted descending.
- A saved manual rate is valid when within 0.5 Hz of a supported rate.
- An unsupported saved rate becomes Auto for that session.
- Auto requests the highest supported rate.
- Manual requests its matching supported rate.
- Each new Auto session starts at the highest rate; old downgrades do not carry.

Samples are nominally four seconds because the monitor interval is 4000 ms.
Playback, seek, settings, visibility, chunk, media, and terminal boundaries flush
a shorter partial window first so one sample never intentionally crosses states.
The first tick after every reset establishes a baseline and is not counted.
Samples are attached only to playing timelines: a window that ends while the
timeline is buffering is flushed for diagnostics but is not stored in the
telemetry chunk, so buffering spans cannot consume the detail-sample budget.

Exact unhealthy checks, in priority order:

1. At least 30 continuous XR callbacks and
   `callbackRateHz < requestedRate * 0.88`: `XR cadence`.
2. At least 30 XR frames and
   `frameIntervalP95Ms > (1000 / requestedRate) * 1.5`: `frame time`.
3. At least 30 browser-reported video frames and `droppedRatio > 0.02`:
   `video drops`.

Comparisons are strict. Exactly 88 percent cadence, 1.5 times budget, or 2
percent drops does not trigger.

| Requested | Cadence unhealthy below | p95 unhealthy above |
| --- | ---: | ---: |
| 120 Hz | 105.6 fps | 12.500 ms |
| 90 Hz | 79.2 fps | 16.667 ms |
| 72 Hz | 63.36 fps | 20.833 ms |

Auto requires two consecutive unhealthy sample windows, then steps down one
entry in the supported-rate list. Reasons may differ between the two windows.
A healthy window resets the count. A successful rate change resets the count
and suppresses adaptation for 5000 ms.

Auto is downward-only within a session and does nothing below the lowest rate.
Manual still samples but never adapts. Selecting Auto again immediately requests
the highest supported rate and starts the 5000 ms settling period.

If `updateTargetFrameRate` is absent or rejects, the request fails without a
settling period or requested-rate update.

## Metric Definitions

All values are estimates, not a profiler trace.

### XR sample

- `callbackRateHz`: accepted A-Frame callback count times 1000 divided by the
  explicit window duration. This is XR application-loop cadence, not video,
  compositor, or physical-display FPS.
- `frameIntervalMeanMs`: accepted interval sum divided by callback count.
- `frameIntervalP95Ms`: nearest-rank p95 (`ceil(count * 0.95) - 1`).
- `frameIntervalMaxMs`: largest accepted interval.
- `excludedIntervalCount`: intervals outside the accepted `(0, 500)` ms range.
- `continuous`: false when the window contains an excluded long interval. Such
  windows remain diagnostic but cannot drive automatic refresh changes.
- `windowStartOffsetMs` and `windowEndOffsetMs`: the complete attribution range.
  The server rejects a sample whose range does not fit its timeline.

### Video sample

- `presentedFrameRateHz`: delta of rVFC metadata `presentedFrames` divided by
  video window duration. It describes the media element's presented-frame
  throughput, not XR texture promotion or headset display FPS.
- `rvfcCallbackRateHz`: actual rVFC callback delivery cadence. Browsers may
  coalesce callbacks, so this can be much lower than presented-frame throughput.
- `coalescedCallbackCount`: frames represented by cumulative metadata without a
  separate callback. These are not classified as dropped frames.
- `totalVideoFrames` and `droppedVideoFrames`: deltas from
  `getVideoPlaybackQuality()`. Both are null when unavailable or reset.
- `droppedRatio`: browser-reported dropped divided by total when total is
  positive; otherwise null. No callback-gap fallback is used.
- `processingDurationMeanMs`: weighted mean rVFC `processingDuration`, converted
  from seconds. It is encoded-packet-to-decoded-frame-ready duration, not callback
  duration, upload duration, GPU render time, or end-to-end delay.

### Session and source values

- `supportedRates`: positive finite session rates sorted high to low. Empty can
  mean the optional API is unavailable.
- `requestedRate`: last target accepted by the helper, or initial session value.
  It is policy state, not proof of display cadence.
- `activeRate`: latest `XRSession.frameRate` where available. It remains null
  when the runtime does not report a value; a requested target is never used as
  a substitute.
- `preference`: persisted Auto or manual selection.
- `lastReason`: reason attached to the last successful automatic downgrade, or
  `manual override`. It is not a live diagnosis. Panel text `stable` only means
  this string is empty.
- `sourceFps`: average fps from XBVR file metadata, not live throughput.
- `codec`: metadata codec name, without all profile, bit-depth, level, bitrate,
  or decoder-path details needed for capacity analysis.
- `foveation`: `renderer.xr.getFoveation()` sampled on session entry and updated
  when the Performance toggle changes. It does not measure GPU savings.
- The Performance section persists MSAA, foveation, anisotropy, mipmap,
  render-scale, and sharpening controls. MSAA applies on the next player open;
  an in-session render-scale selection applies on the next XR entry; the other
  settings apply live. MSAA and mipmaps default off.
- The `Render` diagnostics line reports effective settings for the current
  context/session. It deliberately keeps showing the old MSAA or render scale
  while a pending selection waits for the next player open or XR entry.
- `videoWidth` and `videoHeight`: current HTML video intrinsic dimensions. Zero
  usually means metadata is not ready.

## Limitations

Zero dropped video frames does not prove XR health. It only says the media
counters did not classify frames as dropped. The app can still miss XR
deadlines, repeat a texture, wait on driver work, retain a whole frame, or have
the runtime reproject old output.

Good XR application callback cadence also does not prove artifact-free output. A bad texture can be
rendered on schedule, and downstream compositor behavior remains invisible.

Current instrumentation cannot distinguish:

- Main-thread application or framework CPU time.
- Media-thread and decoder behavior.
- GPU shader, raster, texture, or bandwidth saturation.
- Synchronous or deferred graphics driver work.
- Decoder-to-WebGL import or conversion.
- XR runtime queueing and missed deadlines.
- Compositor reprojection or misses.
- Thermal throttling and operating-system scheduling.

There are no CPU/GPU timestamp queries, component timings, long-task records,
upload timers, runtime frame-state counters, or compositor telemetry. CPU, GPU,
driver, and compositor attribution remains a hypothesis until isolated.

## Optimization Chronology

1. High-poly video domes were raycast every XR frame in JavaScript. This was a
   confirmed CPU cost and crushed Quest-class cadence. An invisible 24 x 12
   proxy became the only `.dome` raycast target.
2. Fisheye used a custom shader whose color path differed from flat rendering.
   Fisheye mapping moved to CPU-generated geometry UVs and rendering moved to
   `MeshBasicMaterial`, fixing color parity without per-frame CPU UV work.
3. Independent per-eye 8K textures were consolidated into one shared material
   and video resource. Eye crop remains in UVs and camera layers.
4. Black rectangular regions were eliminated by no-mipmap fenced ping-pong:
   upload into a back texture and promote only after completion. That fence was
   later removed in step 9 after synchronization overhead became the priority.
5. Pending `VideoFrame` lifetime was retained through fence completion, with
   defensive completion before release on failure and teardown paths. It is now
   retained through next-tick promotion instead.
6. Upload scheduling moved from rVFC into scheduler `tock()`; `tick()` promotes.
7. Fisheye geometry was reduced from 192 x 96 to 128 x 64 segments.
8. Hidden panel selectors were optimized: hidden controls are removed from
   raycaster candidates, leaving only `.dome`.
9. Per-frame `gl.getError`, fence creation/flushing, and fence polling were
   removed. Double-buffering remains, but the previous `tock` upload now
   promotes on the next `tick`, trading completion guarantees for lower CPU and
   driver synchronization overhead.
10. Chunk JSON serialization, UTF-8 encoding, and SHA-256 digesting moved to a
    module worker. The main thread now only takes the structured snapshot,
    performs the IndexedDB transaction, and uploads the serialized body.

Still unresolved:

- Rare whole-frame retention, where an old complete frame persists too long.
- Intermittent black grid-like stripes.

Do not claim either is fixed. Grid-like stripes are distinct from the eliminated
black rectangles unless on-device evidence demonstrates a common cause.

## CPU Hypothesis

The high-poly raycast was a real CPU bottleneck and is fixed by the proxy. It is
not accurate to conclude that remaining artifacts are CPU-bound. The scene has
limited geometry, configurable MSAA and foveation, shared textures, and reduced
tessellation, but app CPU work has not been profiled away.

A-Frame ticks, proxy raycasters, browser callbacks, and driver calls that block
the main thread remain possible CPU contributors. GPU bandwidth, decoder
imports, driver synchronization, and compositor behavior are equally plausible
for stripes or retention.

- Bad XR cadence with healthy video counters places the problem downstream of,
  or independent from, media frame dropping.
- Healthy XR cadence with an artifact means deadline misses alone are
  insufficient to explain it.
- Bad video and XR values together do not identify which failed first.

The current metrics cannot attribute CPU versus GPU versus driver versus
compositor. Stronger claims require controlled modes or external profiling.

## Rejected Or Deferred

### Fisheye shader offload

Deferred. Fisheye UV generation happens on build or metadata change, not every
frame. Shader offload would not remove a current hot loop and would reintroduce
color-pipeline risk. Reconsider only for a measured geometry problem with a
color-equivalent material path.

This does not prohibit the optional sharpening experiment. Sharpening augments
the stock `MeshBasicMaterial` color path after video decode and leaves fisheye
projection in geometry UVs.

### Multiview

Deferred. Layers 1 and 2 select different eye meshes and UV regions. A multiview
path must preserve that per-eye selection while rendering both views in one
pass. Current integration does not prove compatibility; eye-layer conflict can
produce incorrect stereo. This requires a separately validated architecture.

### WebXR media layers

Deferred for the full projection set. Media layers can bypass parts of WebGL for
supported shapes, but provide no arbitrary fisheye-to-dome projection matching
XBVR's equidistant mapping. A path would need projection capability checks and a
WebGL fallback; media layers cannot replace current fisheye rendering.

### Raycaster interval

Not changed. The dominant cost was high-poly intersections, fixed directly by
the proxy. Lower frequency would add pointer and drag latency. Hidden selectors
were narrowed instead. Revisit only if profiling shows proxy raycasts matter.

## Diagnostic Playbook

Record headset, OS, browser, projection, codec, dimensions, bitrate if known,
source fps, selected refresh, thermal state, panel visibility, and time to
artifact. Omit credentials, tokens, cookies, and private media URLs.

### Fixed-rate testing

Auto changes the independent variable. Test manual 72, 90, and 120 Hz separately
where exposed.

1. Start cool and close unrelated applications.
2. Use the same source and projection for every rate.
3. Select manual rate and wait at least 5 seconds.
4. Run long enough to cover the rare artifact, not one four-second window.
5. Repeat with controls visible and hidden.
6. Capture several windows before, during, and after the symptom.
7. Repeat in Auto only after fixed-rate behavior is understood.

Interpretation:

- Healthy at 72/90 but persistently below target at 120 suggests the 120 Hz
  end-to-end budget is too tight for that source/device combination.
- Similar stripes at every fixed rate weaken, but do not eliminate, a pure XR
  deadline explanation.
- A symptom after sustained playback may correlate with thermals, lifetime,
  queueing, or a rare driver path.
- `video drops` and `XR cadence` identify the first policy condition, not root
  cause. `XR cadence` with zero media drops is valid evidence that zero drops did
  not prove XR health.

### Proposed isolation modes

These modes are proposed and NOT IMPLEMENTED. There are no current controls or
configuration flags for them.

- `normal`: current capture, `tock()` upload, next-`tick()` promotion, and XR
  rendering.
- `hold-front`: freeze promotion on a known-good front while XR rendering, head
  tracking, and preferably staging continue. If stripes affect a never-changing
  texture, source/promotion causes weaken and downstream causes strengthen.
- `hold-all`: stop capture, upload, promotion, and texture changes while XR
  rendering continues. Persistence weakens the dynamic media path hypothesis;
  disappearance requires narrower capture/upload/promotion tests.

Implement modes explicitly with visible labels and complete cleanup. Do not
simulate them by leaking frames, abandoning syncs, or pausing in a debugger.

### Source-UV versus screen-space test

When an artifact appears, move the head and rotate or drag the dome if possible.

- Artifact attached to video content and moving with the dome is source-UV
  space. Decoder output, texture content, upload, UVs, and sampling strengthen.
- Artifact fixed relative to the headset while content moves is screen space.
  XR targets, composition, reprojection, and display paths strengthen.
- An old image that moves correctly with pose suggests video retention while XR
  rendering remains live.
- A world image that stops responding to pose suggests app frame starvation or
  compositor behavior rather than video-only retention.
- Record each eye. One-eye artifacts can implicate eye layers, per-view render,
  or a view-specific downstream surface despite a shared source texture.

This narrows coordinate space, not hardware ownership. A driver defect can
manifest in either space.

## Maintenance Checklist

- Keep one shared resource per scene and HTML video element.
- Keep both eyes sampling the same front texture.
- Keep eye crop and fisheye mapping in geometry UVs unless measured otherwise.
- Keep material behavior aligned with `MeshBasicMaterial` and flat video.
- Keep mipmaps off, linear filtering, and clamp wrapping explicit.
- Retain pending `VideoFrame` objects until next-tick promotion.
- Close replaced staged frames immediately.
- Close every frame on promotion, failure, and disposal.
- Keep upload in scheduler `tock()` and promotion in `tick()`.
- Do not put `gl.finish()` on every XR frame; current use is defensive only.
- Keep at most one pending upload per resource.
- Keep video meshes out of raycaster selectors and preserve the proxy.
- Keep hidden controls out of selectors while the panel is hidden.
- Keep window rAF out of immersive cadence measurements.
- Synchronize this document with policy thresholds, 4000 ms windows, buffering
  depth, geometry segments, and scheduler phases.
- Do not infer compositor health from media counters.
- Preserve and test the compatibility fallback.
- Do not close artifact issues from desktop testing alone.

## On-Device Checklist

- Test Quest 2 and record headset OS and browser versions.
- Treat other Quest generations as separate devices.
- Compare a known 8K source with a lower-resolution control.
- Cover representative codecs, source rates, and bitrates.
- Verify panel dimensions and codec before comparing results.
- Test manual 72, 90, and 120 Hz where supported.
- Confirm `activeRate` reaches the request before timing.
- Verify fresh Auto starts at the highest rate.
- Verify two unhealthy windows cause one downward step.
- Verify a healthy window resets the unhealthy count.
- Verify the 5-second settling interval and downward-only behavior.
- Verify manual mode never automatically steps down.
- Compare controls visible and hidden.
- Exercise both controllers, seek, drag, and recenter.
- Test equirect stereo, mono, and fisheye; verify both eye regions.
- Look separately for eliminated rectangles and unresolved grid-like stripes.
- Run sustained playback to look for rare whole-frame retention.
- Perform the source-UV/screen-space test and record each eye.
- Capture XR actual/average/p95/max, video present/drops/processing, active rate,
  and last reason around each event.
- Treat zero decode drops as one data point, never an XR pass.
- Repeat warm to expose thermal sensitivity.
- Exit/re-enter XR and change projection/FOV to exercise cleanup.
- Seek and pause/resume to exercise frame replacement.
- Verify a browser without the optimized path still renders via fallback.
- Keep reports free of credentials, auth headers, cookies, tokens, and private
  URLs.
- Require real on-device evidence before resolving retention or grid stripes.
