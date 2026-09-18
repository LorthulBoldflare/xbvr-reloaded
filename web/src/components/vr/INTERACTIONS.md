# WebXR Player Interactions

This document describes the lifecycle, ownership, spatial model, and input
behavior of XBVR's embedded WebXR player.

Start with the [VR player README](./README.md) for the file map and invariants.
See [rendering and projection](./RENDERING.md) for dome and video texture
details, and [performance](./PERFORMANCE.md) for frame scheduling and device
diagnostics. The repository [README](../../../../README.md) covers XBVR's other
playback surfaces.

## Integration Lifecycle

`ScenePlayer` is the page-facing seam. Routes pass it a `File`, optional poster,
optional string `sceneId`, and optional time callback. Callers do not load
A-Frame or manage XR sessions.

Normally `ScenePlayer` renders a flat browser `video`. Its VR button changes
local state and swaps that element for `WebXRPlayer` without changing the
caller's API. On browsers reporting `immersive-vr` support, it selects the
embedded view automatically. That does not enter XR, force fullscreen, or
autoplay. XBVR's explicit enter button requests the session in its click stack
and the mounted A-Frame scene adopts it. A-Frame's `xr-mode-ui` stays disabled
because its automatic `offerSession()` prompt can outlive a route unmount.

First-open order is significant:

1. `ScenePlayer` mounts `WebXRPlayer`.
2. `WebXRPlayer` mounts the HTML video.
3. `loadAFrame()` dynamically imports A-Frame.
4. It exposes A-Frame's Three.js instance for the stereo plugin.
5. It imports `aframe-stereo-component` and registers missing components.
6. React marks the loader ready and mounts the A-Frame scene.
7. Dome components resolve the existing video by stable `VIDEO_ID`.
8. The scene runs as a desktop preview or enters immersive XR.

`loadAFrame()` caches one module-level promise. Loading and registration are
lazy, idempotent, and safe across React 18 StrictMode effect replay. Do not
eagerly import A-Frame from routes or `ScenePlayer`: that penalizes flat-player
users and spreads global registration ordering beyond `aframe.ts`.

## Video Element

Flat and WebXR playback use the same same-origin source:

```text
/api/dms/file/{file-id}?dnt=true
```

Same-origin media avoids a second decoder and cross-origin texture restrictions
while preserving XBVR's normal media routing and range serving.

The WebXR video mounts before the scene and stays mounted for the VR view's
entire lifetime. Dome materials resolve `#xbvr-vr-video` during initialization;
replacing that source under initialized entities is unsupported.

The element is absolutely positioned at 1 by 1 CSS pixels, near-transparent,
and pointer-inert, but it remains rendered. Never use `display: none`, `hidden`,
or detach it. Browsers may stop compositor presentation for hidden media,
starving or destabilizing Three.js video texture updates.

Rejected approaches:

- A second XR decoder duplicates decode and playback state.
- Canvas copying adds major work for high-resolution video.
- `display: none` can stop frame presentation.
- Mounting media after A-Frame races selector-based material setup.

## Entry And Exit

Opening the embedded view is distinct from entering immersive VR. The same
A-Frame scene provides a desktop mouse preview and the headset experience.

On `enter-vr`, `WebXRPlayer`:

- Starts playback on a best-effort basis.
- Disables the camera cursor raycaster to avoid fighting controller lasers.
- Waits briefly for the XR headset pose to be applied.
- Recenters the dome and places the panel from that pose.
- Initializes refresh-rate and performance state.

Placement uses a timer because window `requestAnimationFrame` may be throttled
during immersive presentation.

On `exit-vr`, playback pauses and the camera cursor raycaster is restored for
desktop input. The panel `EXIT` action exits a live XR session first. Outside
XR it calls `onExitVRMode`, returning `ScenePlayer` to its flat video. Errors
also fall back to that callback so the embedded view cannot trap the user.

## React And Imperative Work

React owns coarse state and integration:

- Framework readiness and panel visibility.
- Playing icon state.
- Projection, fisheye FOV, and zoom intent.
- Recenter countdown and lifecycle timers.
- Scene queries, ratings, flags, and cache updates.
- Sampled diagnostics and session event wiring.

A-Frame components, media events, and direct object writes own hot work:

- Per-frame drag transforms and ray intersections.
- Controller model, laser, endpoint, and seek hover updates.
- Seek fill, thumb, and clock synchronization.
- Video frame texture upload and promotion.

Do not drive frame-frequency values through React state. Reconciliation and
A-Frame attribute updates consume the headset's render budget. Use A-Frame
`tick`/`tock`, media events, refs, and `object3D` writes. React remains correct
for human-rate intent that changes layout or entity structure.

## Dome Rig And Recenter

The dome rig owns projection orientation and world placement. The rendered
domes and low-poly hit proxy are children, so visuals and interaction rotate
together.

On scene load, XR entry, and recenter, the rig is decomposed from the active
camera world matrix. This copies full position and quaternion, including yaw,
pitch, and roll, then restores unit scale.

While presenting, `renderer.xr.getCamera()` returns the authoritative XR
`ArrayCamera`. The normal A-Frame camera can lag or differ for tilted poses at
input time. Outside XR, the normal active camera is authoritative and its world
matrix is updated before reading.

Yaw-only recenter was rejected because reclined, pitched, and rolled poses were
wrong. Rebuilding orientation through an intermediate matrix wrapper was also
rejected after under-reporting large XR roll. The authoritative matrix is
decomposed directly.

The dome and panel are world-locked after placement; they do not follow the
headset continuously. Leaning therefore moves relative to the fixed scene.
Recenter explicitly chooses a new anchor. Panel placement keeps its fixed
readability tilt and horizon-relative yaw, but copies the headset's roll so the
controls remain aligned with a reclined or sideways view instead of being
forced level with the horizon.

Before recenter, React emits `xbvr-drag-cancel`; otherwise a stale drag tick
could immediately overwrite the new pose. A three-second camera-anchored
countdown lets the user settle, then places dome and panel together.

## Virtual Dolly Zoom

Zoom translates the rendered dome child along local Z while the parent rig
retains the authoritative pose and unit scale. The displayed multiplier derives
from distance to the radius-10 dome.

This is a virtual dolly, not scaling. Scaling an eye-centered sphere does not
change angular coverage, and scaling around a displaced origin adds unwanted
motion. Child translation changes the effective viewpoint-to-surface distance
without corrupting world-lock or the drag pivot. Bounds live in `dome.tsx`.

## Dome Drag

`xbvr-drag` sits on the rig and delegates descendant events, so projection
remounts do not require new drag wiring.

Controller drag transfers a full quaternion:

- Capture initial controller world quaternion and rig quaternion.
- Compute controller world-space delta each tick.
- Premultiply that delta onto the initial rig orientation.
- Preserve intentional wrist yaw, pitch, and roll.

Mouse drag uses cursor-ray yaw and pitch deltas and clamps pitch. A ray has no
roll axis, so synthesizing a mouse quaternion would be arbitrary. Reducing a
tracked controller to ray yaw and pitch would discard wrist roll; the paths
therefore intentionally use different math.

Movement must cross a threshold before a press becomes a drag. A moved drag
suppresses the following synthetic click. A genuine dome click emits
`domeclick`, which toggles panel visibility.

Window `mouseup` and controller `triggerup` end dragging even after the pointer
leaves the dome, preventing a stuck grab.

## Raycasting

High-detail video domes are never raycast targets. Intersecting their tens of
thousands of triangles from multiple controllers crushed Quest-class frame
rates. One invisible 24 x 12 sphere with class `.dome` is the sole low-poly hit
proxy. It shares the rig but remains independent of projection remounts.

Stereo meshes render on Three.js layers 1 and 2 while UI uses layer 0.
`xbvr-raycast-all-layers` enables every raycaster layer, retrying briefly while
`laser-controls` installs its raycaster. Hit-test layers do not alter stereo
render layers.

The raycaster interval intentionally remains A-Frame's default of zero, meaning
enabled raycasters test every frame. This was left unchanged to preserve pointer
and drag responsiveness; optimize target geometry and selectors before adding
latency through interval throttling.

Object selectors depend on panel visibility:

```text
visible: .interactive, .dome
hidden:  .dome
```

The hidden UI selector intentionally excludes `.interactive` but keeps `.dome`.
Hidden widgets must not receive hits, while dome click and drag must survive so
the user can reopen the panel and preserve drag behavior.

## Controller Input

Both hands use `laser-controls`, the shared selector, all-layer raycasting,
visibility management, and a custom endpoint dot. Normal mapped cursor clicks
activate panel widgets.

Raw trigger events additionally drive dome drag. On `triggerdown`, React checks
the controller cursor's current hit and starts drag only for `.dome`.
`triggerup` ends it. This avoids browser/profile differences in translating
trigger events to A-Frame mouse events.

Right-controller bindings are:

- A shows the panel.
- B hides the panel.
- Thumbstick right seeks forward 10 seconds.
- Thumbstick left seeks backward 10 seconds.

Thumbstick seek uses a 0.6 dead zone and 300 ms repeat cooldown.

`xbvr-controller-visibility` treats model, laser, and endpoint as one system.
They show while the panel is open or a button is held. Its tick reapplies model
visibility because Meta Touch presence updates may restore it independently.

The laser dot uses the nearest hit, converts it to controller-local space,
scales with distance, and disables depth testing for readability. It hides when
there is no hit or controller visibility is false.

The camera cursor is invisible but preserves desktop mouse ray plumbing. It is
disabled in immersive XR and re-enabled on exit. Simultaneous gaze and hand
raycasters were rejected because they contend for hover and click state.

## Seek Hover And Scrubbing

The seekbar has a transparent hit plane taller than its visible track.
Desktop `mousemove` carries intersections, but controller raycasters do not.
`xbvr-seek-hover` tracks intersecting raycasters, samples their current hits on
each A-Frame tick, and emits the nearest point plus an end event.

The widget converts world position to hit-plane local X. Intersection UVs were
rejected because they can mirror on the tilted plane's back face. Local X maps
consistently to a clamped duration fraction.

Hover updates only the time tooltip. Click seeks once; press and movement scrub
until release or leave. Playback progress follows video media events rather
than React or window animation frames, which may stop during immersive XR.

## Panel, Theme, And Widgets

`ControlsPanel` owns declarative layout, not actions. It receives `PanelState`
and callbacks, composes rows, and delegates controls to `widgets.tsx`.

Rows are assembled top-down from `LAYOUT`; visible rows determine panel height.
World dimensions, opacity, depth layers, distance, drop, tilt, and font belong
in `layout.ts`, not scattered constants.

The panel is placed from the active camera when ready, when shown, and on
recenter, then remains world-locked. Its `.interactive` backdrop absorbs gaps
so clicks do not pass through as dome clicks.

`vrTheme()` reads semantic web UI CSS variables. Colors flow into A-Frame
materials; rounded surfaces and icons use synchronously painted hidden canvas
textures. Those canvases stay rendered so A-Frame can sample them reliably.

Widgets keep stable DOM listeners with latest-callback refs. Hover uses
`xbvr-hoverable`; frequent progress and tooltip changes write imperatively.

## Playback And Metadata

All transport controls operate on the single video: play/pause, clamped
absolute or relative seek, progress, remaining time, and cuepoint seeks.
Media events update the coarse play icon and forward `onTimeUpdate` to page
features such as the cuepoint editor.

With `sceneId`, the player uses the scene page's TanStack Query key and exposes
cuepoints, rating, favourite, and watchlist. Rating mutations use the numeric
scene primary key, then update detail and list caches. Flags use the shared
scene-toggle mutation.

Without `sceneId`, the file is unmatched. Transport, projection, recenter,
zoom, diagnostics, and resume still work, but scene query, cuepoints, rating,
and flags are absent. Do not fabricate scene data for `FilePage`.

## Resume

Best-effort state is stored under `xbvr-vr-resume`. Matched playback uses string
`scene_id`; unmatched playback uses `file-{id}`.

Restore waits for `loadedmetadata` and accepts positions more than 10 seconds
from the start and 15 seconds from the end. This avoids edge resumes. Save is
throttled to five seconds during playback and also runs on pause and unmount.
The newest 200 entries are retained. Parse, quota, and private-mode failures
must never block playback.

## Cleanup And StrictMode

Effects remove every media, scene, controller, window, and custom listener.
They cancel placement timers, recenter intervals, video callbacks, and retry
timers. Route unmount captures the initialized scene before React clears its
ref, then pauses playback and the A-Frame scene, stops the renderer animation
loop, releases the media decoder and video resources, and ends any active XR
session before DOM removal.

A-Frame component removal disposes geometry, shared resource references,
textures, retained `VideoFrame`s, laser-dot resources, and timers.

React cleanup deliberately does not dispose the A-Frame renderer. StrictMode's
development mount-cleanup-remount cycle may reuse the scene element, and early
renderer disposal can invalidate it. Any change here must prove StrictMode,
production unmount, and repeated session entry/exit. Cached loading and guarded
component registration are also required for StrictMode safety.

## Maintenance And Testing

Preserve these invariants when changing interactions:

- Keep lazy loading, video-before-scene order, and the rendered source video.
- Keep hot work imperative and coarse intent in React.
- Keep authoritative XR camera recenter and post-placement world-lock.
- Keep virtual dolly translation, split mouse/controller drag math, the
  low-poly proxy, all-layer raycasting, and the default raycaster interval.
- Keep `.dome` raycastable while hidden `.interactive` controls are excluded.
- Keep raw trigger support, media-event seek sync, and scene ID semantics.
- Pair every listener, timer, frame, sync object, and GPU resource with cleanup.

Run checks from `web/`:

```sh
mise x -- yarn typecheck
mise x -- yarn build
```

Desktop testing must cover lazy and repeat opens, flat/VR swaps, transport,
seek hover and scrub, click-versus-drag, projection/FOV/zoom, recenter, panel
hide/reopen, both themes, scene actions, unmatched files, and resume.

Real-headset testing must cover repeated entry/exit; recenter while upright,
reclined, pitched, and rolled; both controller rays; wrist-roll drag and release
off-dome; A/B and thumbstick behavior; hidden-panel drag; laser visibility;
seek hover; stereo formats; and navigation cleanup.

Quest-class hardware is the raycast and high-resolution video baseline.
Desktop-only tests cannot validate compositor behavior, XR camera authority,
controller event mapping, or the raycaster interval tradeoff. Regression
reports should include device, browser, projection, resolution, refresh rate,
and controller profile.
