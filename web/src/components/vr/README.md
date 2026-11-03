# WebXR Player

This directory contains the new Web UI's embedded WebXR video player.
It covers immersive video projection, playback controls, controller and mouse
interaction, resume state, and runtime performance diagnostics.

The player is intentionally local to the React Web UI. It does not define
backend media behavior, the flat player, or the external DeoVR and HereSphere
player APIs.

## Further Reading

- [Rendering and projection pipeline](./RENDERING.md)
- [Input and interaction model](./INTERACTIONS.md)
- [Performance design, diagnostics, and known artifacts](./PERFORMANCE.md)

## Architecture At A Glance

`WebXRPlayer` is the React owner and integration boundary. It mounts one HTML
`video` element, lazy-loads A-Frame and Three.js through `loadAFrame`, creates
the A-Frame scene, coordinates application state, and connects scene metadata
mutations to the shared query cache.

The HTML video uses the same XBVR media source used by the regular web player:
`/api/dms/file/{file-id}?dnt=true`. The element remains mounted and rendered
while VR mode is active because the GPU video texture depends on compositor
frame presentation. Do not replace it with a separate decoder or hide it with
`display: none`.

React is responsible for:

- File and scene data integration.
- Coarse UI and projection state.
- Playback actions and lifecycle effects.
- Session entry, exit, placement, and cleanup.
- Resume persistence and scene mutations.
- Rendering declarative A-Frame entity trees.

A-Frame and imperative Three.js code are responsible for:

- Per-frame XR work.
- Dome geometry, UV mapping, eye layers, and materials.
- Raycasting, drag rotation, controller visibility, and hover sampling.
- Camera-relative world placement.
- Video frame upload scheduling and GPU resource disposal.

Avoid driving frame-frequency state through React renders. Hot updates such as
seek progress, ray intersections, drag transforms, and texture promotion are
performed from media events, A-Frame component ticks, or direct object updates.

A-Frame, Three.js, and `aframe-stereo-component` are loaded only when the VR
player first opens. The loader is cached and idempotent so React StrictMode and
later player mounts reuse the same registration work.

Both eyes and all active projection domes acquire one scene-scoped video
resource for the mounted media element. The optimized path stages the newest
immutable `VideoFrame`, uploads into a back texture after rendering, and
promotes it on the next tick before a later render. A normal
`VideoTexture` remains the compatibility fallback. See `PERFORMANCE.md` for
limits, diagnostics, and the status of rare retained frames or grid stripes;
those artifacts must not be treated as solved here.

## File Map

- `README.md`: Short indexed entry point and maintenance checklist.
- `RENDERING.md`: Detailed projection, texture, eye-layer, and frame pipeline.
- `INTERACTIONS.md`: Detailed mouse, controller, panel, drag, and recenter flow.
- `PERFORMANCE.md`: Scheduler rationale, diagnostics, tradeoffs, and known issues.
- `WebXRPlayer.tsx`: Top-level React integration, scene lifecycle, playback,
  metadata mutations, performance sampling, panel state, and A-Frame markup.
- `aframe.ts`: Lazy framework loader, custom A-Frame component registration,
  shared video resources, frame scheduler, interactions, and placement helpers.
- `dome.tsx`: Projection parsing, projection choices, FOV and zoom bounds, and
  declarative per-eye equirectangular or fisheye dome entities.
- `ControlsPanel.tsx`: World-locked panel composition and collapsible sections;
  receives state and actions from `WebXRPlayer` rather than owning behavior.
- `widgets.tsx`: Reusable A-Frame controls, event bindings, seekbar updates,
  cuepoint markers, ratings, and direct imperative synchronization.
- `performance.ts`: React- and A-Frame-independent refresh-rate policy,
  persisted preference, sample types, thresholds, and diagnostic defaults.
- `events.ts`: Typed XR/media lifecycle hooks plus the exclusive WebXR launch
  coordinator and development event inspection surface. High-frequency events
  are only logged when verbose logging is enabled.
- `trace.ts`: XR-session playback state machine and immutable one-minute/final
  V2 chunk production.
- `telemetry.ts`: Backward-compatible V2 and corrected V3 chunk, epoch,
  timeline, seek, and sample contracts.
- `telemetryOutbox.ts`: Process-wide IndexedDB persistence, ownership leases,
  ordered PUT retries, explicit finalization, and recovery after restart.
- `telemetrySerializer.ts` / `telemetrySerializer.worker.ts`: Off-main-thread
  chunk JSON encoding and SHA-256 digesting, with a synchronous inline fallback
  when module workers are unavailable.
- `layout.ts`: Shared world-space dimensions, z layers, opacity values, font,
  panel placement constants, and clock formatting.
- `theme.ts`: Web UI CSS-token bridge and synchronous hidden-canvas textures
  used by A-Frame materials.
- `icons.ts`: Rasterized VR icon definitions derived from the main Web UI icon
  language and registered as hidden canvas material sources.
- `resume.ts`: Best-effort localStorage resume positions, key selection,
  pruning, and resume eligibility rules.

AR-capable devices offer only immersive AR; otherwise VR-capable devices offer
only immersive VR. The AR panel adds a transparency toggle; enabling it reveals
a persisted 10/33/50/75% video-opacity selector. Disabling transparency hides
the selector and restores opaque video. VR mode keeps the video opaque and does
not show either control.

Scene cards show a lower-left immersive play button only when WebXR is
supported and an accessible video file is present. It mounts a full-viewport
`WebXRPlayer`. The card click requests the preferred AR-or-VR session in the
original user-activation stack, and the mounted player adopts that session once
its renderer is ready. On exit, the player waits for Three.js session cleanup,
releases video resources and decoder input, then unmounts. Capability detection
is shared and cached by `capability.ts` so the grid does not probe once per card.

Panel controls follow the WebUI's compact pill language: muted surface pills,
purple selected values, green enabled toggles, consistent internal text scale,
and explicit gaps between hit targets. The rating stars and seek bar retain
their original target sizes. Other controls use approximately half their former
visual area while retaining readable labels and non-overlapping hit targets.

## Maintenance Invariants

- Keep the media element mounted before the A-Frame scene and keep its stable
  `VIDEO_ID`; projection components resolve that selector during setup.
- Keep the media element rendered. Near-transparent dimensions are deliberate;
  `display: none` can stop compositor presentation and texture updates.
- Preserve one shared video resource per scene and media element. Never create
  an independent 8K texture for each eye or projection entity.
- Keep the shared material equivalent to the A-Frame flat video path. Custom
  shader color handling can diverge from the flat player.
- Keep stereo render layers distinct: layer 1 is left eye, layer 2 is right
  eye, and layer 0 is visible to both eyes.
- Keep raycasting off high-triangle video domes. The low-poly invisible proxy
  is the sole `.dome` raycast target.
- Keep per-frame work outside React state updates unless the value is sampled
  diagnostics or otherwise human-scale state.
- Keep `loadAFrame` lazy, cached, idempotent, and the only direct owner of the
  global A-Frame component registration sequence.
- A-Frame loads through its single-Three UMD distribution. Quest may leave a
  Three revision marker without an accessible Three instance; `loadAFrame`
  clears that stale diagnostic marker before initialization to avoid a false
  duplicate-instance warning.
- Preserve the React/imperative boundary: React coordinates lifecycle and
  intent; A-Frame components own frame-loop transforms and renderer resources.
- Keep panel and dome anchoring world-locked after placement. Recenter is an
  explicit operation, not continuous camera following.
- Use the authoritative XR camera pose while presenting and the normal active
  camera outside XR.
- Keep zoom as a child translation (virtual dolly), not dome scaling. Scaling
  an eye-centered sphere does not provide the intended visual zoom.
- Projection changes may remount geometry; fisheye FOV updates rebuild through
  the A-Frame component update path.
- Preserve cleanup for event listeners, timers, `VideoFrame` objects, geometry,
  materials, textures, and the media decoder source.
- Do not dispose the A-Frame renderer from React unmount cleanup without first
  validating React 18 StrictMode remount behavior.
- Keep theme colors sourced from semantic Web UI CSS variables, with hidden
  canvases synchronously ready before A-Frame samples them.
- Treat localStorage resume and refresh preferences as best-effort features;
  storage failures must not break playback.
- Keep playback telemetry isolated from rendering. One durable telemetry session
  owns one media identity. A media change finalizes the old telemetry session
  and starts another even when the concrete XR session remains active;
  stale-generation events must never mutate the current session. Chunks are
  immutable after their session/sequence reservation transaction and all chunks,
  including acknowledged chunks, remain in IndexedDB until matching finalize
  success transactionally removes the session.
- New telemetry sessions use V3 performance fields. Keep V2 upload and restart
  recovery support for already-durable IndexedDB sessions. V3 distinguishes XR
  application callback cadence, video presented-frame throughput, rVFC callback
  cadence, and browser decode/drop counters; callback coalescing is never a drop.
- Performance windows carry explicit start/end offsets and must fit wholly inside
  one timeline. Flush and reset them before playback, seek, effective-settings,
  visibility, chunk, media, and terminal boundaries. Timeline summaries use
  additive count/time weighting and continue accumulating after detailed samples
  reach their bounded retention limit.
- Periodic boundaries are measured from the preceding 60-second boundary, not
  network completion. `pagehide` creates a non-final checkpoint. Startup,
  `online`, BFCache restore, XR entry, chunk persistence, and terminal completion
  trigger outbox delivery to `PUT /api/telemetry/playback/:session/:chunk`, then
  an empty `POST .../:session/finalize`.
- Buffering is user-perceived playback latency: it starts on a play request or
  a seek while playback is intended and ends only on `playing`. Preserve the
  last pre-seek media position from scrub/timeupdate events; native `seeking`
  already exposes the destination and must not overwrite the old endpoint.
- Telemetry chunk JSON encoding and digesting run in the serializer module
  worker. The inline fallback must produce byte-identical bodies and digests,
  and a worker failure must never lose or block a chunk beyond its timeout.
- `[vr-hooks]` logging is quiet by default: `playback_time_updated`,
  `buffer_progress`, and `performance_sample` only log when verbose VR logging
  is enabled via `localStorage['xbvr-vr-debug'] = '1'`,
  `window.__XBVR_VR_HOOKS__.debugLogging(true)`, or the debug flag before load.
- Do not claim rare retained frames or grid-stripe artifacts are fixed without
  device testing and corresponding updates to `PERFORMANCE.md`.

## Verification Checklist

Run frontend yarn commands from `web/` using the mandatory mise convention:

```sh
mise x -- yarn <command>
```

Usual static checks:

```sh
mise x -- yarn typecheck
mise x -- yarn test
mise x -- yarn build
```

For focused development, use the same convention for any available package
script, for example `mise x -- yarn dev` from `web/`.

Before merging VR changes, verify:

- TypeScript checking and the Vite production build pass.
- The flat player still plays the same file source.
- Desktop preview loads, plays, pauses, seeks, drags, and changes projection.
- Entering and exiting immersive VR works without duplicate scenes or audio.
- Left and right eyes receive the correct stereo halves for affected formats.
- Mono, 180, 360, and supported fisheye projections remain oriented correctly.
- Recenter preserves headset yaw, pitch, and roll and cancels active dragging.
- Mouse and both controllers can target the panel and low-poly dome proxy.
- Panel visibility, seek hover, cuepoints, ratings, and flags behave as expected.
- Resume state restores and saves without blocking playback.
- Projection/FOV changes do not leak geometry or video resources.
- The performance panel reports plausible XR and video samples on real hardware.
- Quest-class testing covers sustained playback, frame cadence, and artifacts
  documented in `PERFORMANCE.md`; desktop-only testing is not sufficient.
