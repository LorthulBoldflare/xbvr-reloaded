# VR Rendering and Projection

This is the authoritative description of the current VR video rendering path.
It documents implemented behavior, including current working-tree changes, not
a proposed future design.

Relevant files:

- [`WebXRPlayer.tsx`](./WebXRPlayer.tsx): React owner, video element, A-Frame scene, dome rig, and scheduler attachment.
- [`dome.tsx`](./dome.tsx): projection normalization and declarative dome entities.
- [`aframe.ts`](./aframe.ts): geometry, UVs, eye layers, shared material, textures, frame scheduler, and cleanup.
- [`performance.ts`](./performance.ts): XR/video diagnostics and refresh-rate policy, not texture scheduling.
- [`README.md`](./README.md): directory overview and maintenance invariants.

## Core invariants

- One HTML `video` element is the decoded media source.
- One scene/video resource is shared by every dome using that element.
- Stereo uses separate meshes and render layers, not separate source textures.
- Equirectangular and fisheye domes use geometry UVs and the same flat material.
- The optimized path renders only a texture whose upload fence has completed.
- The newest staged decoded frame wins; stale staged frames are closed.
- At most one resource upload is submitted in one scene `tock`.
- A pending source `VideoFrame` stays open until its GPU fence completes.
- A normal `THREE.VideoTexture` is the compatibility and failure fallback.

## Scene and dome architecture

`WebXRPlayer` mounts the video before the A-Frame scene. Projection components
resolve it through the stable `VIDEO_ID` selector exported by `aframe.ts`. The
source is `/api/dms/file/{file-id}?dnt=true`.

The video remains mounted as a 1 by 1 pixel, nearly transparent element. It
must not use `display: none`: browser presentation and Three.js video updates
can stop if the media element is removed from rendering.

The scene is conceptually:

```text
a-scene [xbvr-video-frame-scheduler]
  a-camera [stereocam]
  dome rig [xbvr-drag]
    invisible 24x12-segment raycast sphere [.dome]
    Z-translated zoom child
      mono dome, or left and right projection domes
  world-locked controls
```

The rig owns recenter orientation, drag rotation, and its world anchor. Zoom is
a child translation toward the viewer, not sphere scaling.

Visible video meshes are not raycast targets. The low-poly proxy in
`WebXRPlayer.tsx` is the only `.dome` target because JavaScript raycasting the
high-resolution dome geometry each frame was too expensive on Quest hardware.

`vrConfigFor` in `dome.tsx` maps source labels as follows:

- `180_sbs`: stereo half sphere, horizontal split (also the default).
- `180_tb`: stereo half sphere, vertical/top-bottom split.
- `360_sbs`: stereo full sphere, horizontal split.
- `360_tb`: stereo full sphere, vertical/top-bottom split.
- `180_mono`, `flat`, `mono`: mono half sphere.
- `360_mono`: mono full sphere.
- `fisheye`: 180 degree equidistant fisheye.
- `fisheye190`, `rf52`: 190 degree equidistant fisheye.
- `mkx200`: 200 degree equidistant fisheye.
- `mkx220`, `vrca220`: 220 degree equidistant fisheye.

## Eye layers

Stereo follows `aframe-stereo-component` layer conventions:

- Layer 0 is shared by both eyes and holds a mono dome.
- Layer 1 holds the left-eye mesh.
- Layer 2 holds the right-eye mesh.

The camera uses `stereocam="eye: left"`; the plugin configures XR eye cameras
to see the shared layer plus the appropriate eye layer. Desktop and XR use the
same meshes. `xbvr-raycast-all-layers` keeps hit testing independent of render
layers.

Left and right meshes share one material. Changing the shared `material.map`
promotes the same completed packed frame for both eyes. Per-eye geometry UVs
select the appropriate region, so stereo cannot mix two source frame times.

## Equirectangular mapping

`xbvr-equirect` uses standard `THREE.SphereGeometry` UVs. There is no custom
longitude/latitude shader.

- Stereo half: radius 10, 64x64 segments, 180 degrees of azimuth.
- Stereo full: radius 10, 64x64 segments, complete sphere.
- Mono half: radius 10, 64x64 segments, 180 degrees of azimuth.
- Mono full: radius 10, 64x64 segments, complete sphere.

Stereo geometry rotates 90 degrees around Y. Equirect entities use
`scale="-1 1 1"`, and the material renders `BackSide`, placing the viewer
inside the sphere.

For original sphere UV `(u0, v0)`, side-by-side stereo uses:

```text
left:  u = 0.5*u0,       v = v0
right: u = 0.5*u0 + 0.5, v = v0
```

Top-bottom stereo (`split: vertical`) uses:

```text
left:  u = u0, v = 0.5*v0 + 0.5
right: u = u0, v = 0.5*v0
```

Left occupies the top source half and right the bottom. Mono leaves UVs
unchanged. This UV work happens when geometry is built, not per frame.

## Fisheye assumptions

All current fisheye labels use one source layout and lens model; only FOV varies:

- Side-by-side stereo with one circular image per eye.
- Left and right circle centers are `(0.25, 0.5)` and `(0.75, 0.5)` in full-frame UV space.
- Each circle diameter equals the source frame height.
- The projection is equidistant: source radius is proportional to angle from the optical axis.
- The optical axis is dome direction `-Z` before rig rotation.
- There is no crop, center-offset, tangential, polynomial, or per-camera calibration.

## Fisheye geometry and UV formula

`xbvr-fisheye` creates one radius 10 sphere segment per eye. The current geometry
uses **128 width segments by 64 height segments**:

```text
SphereGeometry(
  10, 128, 64,
  -PI/2 - fov/2, fov,
  PI/2 - min(fov, PI)/2, min(fov, PI)
)
```

`fov` is in radians here. Azimuth is centered on `-Z`. Vertical coverage is
capped at 180 degrees because sphere latitude cannot continue past both poles.
The grid has `(128+1)*(64+1) = 8,385` nominal vertices and 16,128 rendered
triangles after the two pole rows omit degenerate triangles. Density matters
because non-linear UVs interpolate per triangle.

For geometry position `P = (X,Y,Z)`, normalize it:

```text
(x,y,z) = P / max(length(P), epsilon)
```

Find angle from the `-Z` optical axis and equidistant radius:

```text
theta    = acos(clamp(-z, -1, 1))
thetaMax = fov / 2
r        = min(1, theta / thetaMax)
```

Find radial direction in the lens plane:

```text
len = sqrt(x*x + y*y)
px  = len > epsilon ? x/len : 0
py  = len > epsilon ? y/len : 0
```

With `aspect = videoHeight/videoWidth` and `centerU` equal to 0.25 for left,
0.75 for right, or 0.5 for `both`, final UVs are:

```text
u = centerU + px*r*0.5*aspect
v = 0.5     + py*r*0.5
```

Before metadata, aspect defaults to 0.5. Vertical radius is 0.5 because circle
diameter equals frame height. Horizontal radius is `videoHeight/(2*videoWidth)`.
For a 2:1 SBS frame it is 0.25, exactly one source half. The axis maps to the
circle center; angles outside lens FOV clamp to its edge.

The `px` sign controls horizontal orientation. If verified source media is
mirrored, investigate that sign rather than applying a shared texture flip.

UVs are generated at build time and regenerated on `loadedmetadata` if dimensions
were unavailable. **The CPU-baked fisheye UV work is not per frame.** Playback
only samples the finished UV attribute with the normal material.

## Shared texture and material

`acquireVideoResource(video, sceneEl)` uses nested weak maps keyed by scene and
video. Reference counting lets both eyes and projection transitions share one
resource and dispose it after the final release.

All optimized and fallback textures use:

```text
colorSpace      = THREE.SRGBColorSpace
minFilter       = THREE.LinearFilter, or LinearMipmapLinearFilter
magFilter       = THREE.LinearFilter
anisotropy      = maximum supported, or 1 when disabled
wrapS, wrapT    = THREE.ClampToEdgeWrapping
generateMipmaps = opt-in (off by default)
```

The shared material starts as:

```text
THREE.MeshBasicMaterial({
  map: texture,
  color: 0xffffff,
  side: THREE.BackSide,
  fog: true,
  toneMapped: true,
  dithering: true
})
```

White avoids tinting; linear filtering avoids blocks; anisotropy can sharpen
oblique dome sampling; clamp wrapping avoids edge bleed. One material path keeps
color behavior identical across projections. Anisotropy is enabled by default
and can be toggled live from the Performance section.

Mipmaps remain off by default because of their GPU cost and historical Quest
artifacts, but can be enabled live as an experiment. On the optimized path,
mipmaps are generated while uploading the back texture; the existing GPU fence
must complete before that texture is promoted for sampling. This keeps partial
mipmap chains away from the visible front texture and makes anisotropic
filtering useful during minification.

MSAA is disabled by default and its persisted toggle applies the next time the
player opens because antialiasing is fixed when the WebGL context is created.
Foveation defaults off and can be toggled live between levels 0 and 1.

XR framebuffer scale is selectable at 1.0x, 1.3x, 1.5x, or 2.0x. Three.js
consumes it when creating the projection layer, so an in-session selection is
persisted and applies on the next XR entry. The diagnostics report the scale
used by the active session rather than a pending selection.

Optional video sharpening augments `MeshBasicMaterial` through
`onBeforeCompile`; it does not replace the stock material or its color pipeline.
The four-tap Laplacian samples adjacent source-video texels and operates after
the stock video sRGB decode. 1x disables the shader branch; 2x, 3x, and 4x
increase its strength and apply live.

## Optimized frame pipeline

Optimization requires `VideoFrame`, `THREE.VideoFrameTexture`, rVFC
(`requestVideoFrameCallback`), `fenceSync`, and `clientWaitSync`. Otherwise the
resource starts with one shared `VideoTexture`.

The optimized resource owns two configured `VideoFrameTexture`s and three states:

```text
front:   completed texture currently sampled by material.map
staged:  newest immutable VideoFrame not submitted
pending: back texture index + WebGL fence + retained VideoFrame
```

Pipeline ordering is:

```text
rVFC -> newest decoded frame becomes staged
tick -> completed pending upload becomes front
render -> both eye passes sample front
tock -> staged frame uploads to back and becomes pending
```

Detailed behavior:

1. rVFC fires after a decoded frame is presented by the media element.
2. If current data exists, it creates `new VideoFrame(video)`.
3. That immutable frame replaces `staged`; any stale staged frame is immediately closed.
4. rVFC queues itself again. This is a latest-frame slot, not a frame queue.
5. Before render, scene scheduler `tick` polls `pending.sync` with zero timeout.
6. A non-signaled fence leaves the old completed front texture in use.
7. A signaled fence is deleted, its held frame is closed, its texture index becomes front, and `material.map` changes.
8. `WAIT_FAILED` defensively finishes pending work, releases it, and activates fallback.
9. A-Frame renders both eye passes from the same completed front texture.
10. After render, scheduler `tock` calls `submitStagedFrame`.
11. Submission is skipped if staged is empty, pending exists, fallback is active, or the resource stopped.
12. It selects the texture opposite `frontIndex` and removes the staged frame.
13. `setFrame(frame)` binds the immutable frame to that back texture.
14. `renderer.initTexture(texture)` forces upload after render, not lazily during an eye draw.
15. `texture.image` is cleared to avoid retaining the source through that property.
16. WebGL errors are checked; a `SYNC_GPU_COMMANDS_COMPLETE` fence is inserted and `gl.flush()` submits work.
17. Back index, fence, and source frame become `pending`.
18. The frame stays open until a later `tick` sees fence completion.

The scheduler breaks after the first successful resource submission, so one
`tock` submits at most one upload even if multiple resources temporarily exist.
While one upload is pending, repeated rVFC callbacks replace and close staged
frames. Once pending promotes, the newest staged frame can submit after render.
This bounds backlog and latency while avoiding mutation of the sampled texture.

`WebXRPlayer.tsx` has a separate rVFC observer for diagnostics. It reads timing
metadata only; it does not draw, copy, stage, or upload video pixels.

## Fallback and cleanup

Any optimized-path failure permanently switches that resource to a configured,
shared `THREE.VideoTexture(video)`. Triggers include `VideoFrame` construction,
texture initialization/upload, WebGL error, fence creation, or fence wait failure.

Fallback transition closes staged, cancels rVFC, and handles pending work. If a
pending upload may consume a decoder surface, it calls `gl.finish()` unless the
context is lost, deletes the sync, then closes the frame. This blocking finish
is deliberately restricted to failure/disposal safety paths.

On final release, cleanup cancels rVFC, closes staged, safely finishes and closes
pending, deletes its sync, and disposes the material, both frame textures, and
fallback texture. Components remove listeners/timers and dispose geometry.

## 8192x4096 memory and bandwidth

An 8192x4096 frame has 33,554,432 pixels. One RGBA8 texture is:

```text
8192 * 4096 * 4 = 134,217,728 bytes = 128 MiB
```

Two front/back textures are nominally 256 MiB. Mipmaps are disabled; a complete
mip chain would add about one third. Total playback memory is higher due to
decoder references/output surfaces, HTML video presentation, one pending and
one staged frame, driver conversion intermediates, XR swapchain/depth images,
geometry, UI, and application memory.

A nominal 8-bit 4:2:0 decoded image is about 48 MiB before alignment and driver
overhead. `VideoFrame` may reference rather than duplicate such a surface.

If a full 128 MiB RGBA-equivalent copy occurred per frame, scale would be about
3.75 GiB/s at 30 fps or 7.50 GiB/s at 60 fps. These are not measured bus rates;
hardware import and conversion change where bytes move. The design performs at
most one packed-frame upload per selected frame, not one per eye. Frame
replacement prevents obsolete uploads but does not shrink an uploaded 8K frame.

## Rejected and deferred designs

### Separate per-eye textures

Rejected for packed stereo. Straightforward versions duplicate large texture
storage/upload/synchronization and can show different frame times per eye.
Cropping eyes requires another GPU or canvas copy. Shared packed texture plus
per-eye UVs is smaller, simpler, and frame-coherent.

### One mutable texture

Rejected for the optimized path; retained only as fallback. Updating the sampled
texture leaves timing across asynchronous upload and two XR eye draws implicit.
Front/back textures cost another 128 MiB at 8K but preserve a completed front
while back changes.

### Canvas video copies

Rejected. Per-frame canvas drawing can force readback/color conversion, huge
backing stores, and a second texture upload. The small hidden canvases in
[`theme.ts`](./theme.ts) and [`icons.ts`](./icons.ts) are static UI assets and
are unrelated to video transfer.

### Custom fisheye fragment shader

Rejected currently. Equidistant math is CPU-baked once into dense geometry, not
performed per frame or fragment. `MeshBasicMaterial` also preserves shared color
behavior. A shader is justified only if calibrated distortions cannot be
represented adequately by mesh UVs.

### WebXR media layers

Deferred. On supporting runtimes, media layers can efficiently cover
equirectangular video. **Media layers cover equirectangular projection but not
XBVR's custom equidistant fisheye geometry/UV mapping, so they cannot be a
universal renderer.** Adoption would require separate media-layer and WebGL
paths, support detection, stereo validation, controls composition, lifecycle,
and diagnostics.

### Multiview

Deferred. Multiview could reduce stereo draw submission, but not decode or the
packed 8K upload. Distinct meshes/layers/UV regions and A-Frame/Three.js XR
render-target ownership make integration invasive. Require headset measurements
and a maintainable framework integration before adopting it.

## Technical challenges and solutions

- Stereo consistency: immutable staged frames, back upload, GPU fence, pre-render promotion, and one shared material map.
- Decode outrunning upload: one staged latest-frame slot, one pending upload, stale-frame closure, and one submission per `tock`.
- Decoder-surface lifetime: retain pending `VideoFrame` until fence; defensively finish in failure/disposal paths.
- Fisheye correction: 128x64 sphere grid with equidistant UVs baked at construction/metadata time.
- Color consistency: one texture configuration and one `MeshBasicMaterial` path for all projections and fallbacks.
- Raycast CPU cost: detailed render domes plus a separate invisible 24x12 hit proxy.
- Browser/device diversity: complete capability gate and permanent per-resource `VideoTexture` fallback on errors.

## Current risks

- Three.js upgrades may change `VideoFrameTexture.setFrame`, `renderer.initTexture`, or `texture.image` ownership semantics.
- Fence polling can add XR ticks of latency; this trades latency for completed-frame safety.
- Fallback lacks explicit double-buffer and source-lifetime guarantees and may retain tearing, frame, or grid/stripe artifacts.
- Rare retained-frame and grid/stripe artifacts are not proven fixed without sustained affected-device testing.
- `gl.getError()` may report delayed/unrelated renderer errors, causing conservative fallback.
- Context loss is handled defensively, not as seamless texture restoration.
- The first front texture is empty until the first upload fences and promotes.
- Two 8K textures plus decoder and XR surfaces may exceed constrained memory budgets; no dynamic resolution exists here.
- Latest-frame replacement intentionally drops intermediates under load to bound latency.
- Zero-copy, conversion path, and actual memory are browser/driver dependent.
- Fisheye assumes exact equidistant SBS circles; no calibration or lens coefficients exist. (See: http://www.paulbourke.net/dome/fisheyecorrect/)
- Vertex interpolation is an approximation; 128x64 limits but does not remove mapping error.
- FOV above 180 degrees has vertical coverage capped to 180 degrees by sphere geometry.
- Eye behavior depends on `aframe-stereo-component` retaining layers 1/2 conventions.
- Hiding/detaching the video or changing `VIDEO_ID` can silently stop frame delivery.
- Capability is decided at first resource acquisition; fallback does not later auto-upgrade.
- Desktop tests do not cover headset decoder imports, compositor timing, thermal throttling, or memory pressure.

## Change checklist

- Preserve one shared resource/material and layer 0/1/2 semantics.
- Verify SBS/top-bottom ordering and mono, 180, 360, and all fisheye FOVs.
- Keep source assumptions explicit when adding a fisheye format.
- Never move UV generation into a per-frame callback.
- Never close pending `VideoFrame` before fence completion.
- Preserve post-render upload, stale staged closure, and complete cleanup.
- Quantify 8K memory before adding textures, canvases, or intermediate targets.
- Test optimized and fallback color/orientation, projection switching, and leaks.
- Test sustained playback on representative Quest hardware, not desktop alone.
- Update this document whenever geometry, formulas, ordering, texture settings,
  source assumptions, or fallback behavior changes.
