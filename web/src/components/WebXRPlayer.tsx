import { useEffect, useRef, useState } from 'react'
import type { File } from '../api/types'

/*
 * WebXRPlayer — A-Frame WebXR view of a scene file, embedded in the page.
 *
 * Renders an <a-scene> (embedded, not fullscreen) with a stereo 3D video dome
 * whose projection is derived from `file.projection`. A-Frame's own goggles
 * button (bottom-right) starts the immersive WebXR session on a headset.
 * A-Frame + the stereo component are loaded lazily via dynamic import (Vite
 * splits a separate chunk that only loads the first time VR mode is opened).
 *
 * The video source URL is identical to the flat ScenePlayer:
 *   /api/dms/file/<id>?dnt=true
 *
 * Usage: <WebXRPlayer file={file} onTimeUpdate={...} />
 */

type EquirectConfig = { kind: 'equirect'; mode: 'half' | 'full'; split: 'horizontal' | 'vertical'; stereo: boolean }
type FisheyeConfig = { kind: 'fisheye'; fov: number }
type VrConfig = EquirectConfig | FisheyeConfig

function vrConfigFor(projection: string): VrConfig {
  switch (projection) {
    case '180_tb':
      return { kind: 'equirect', mode: 'half', split: 'vertical', stereo: true }
    case '360_tb':
      return { kind: 'equirect', mode: 'full', split: 'vertical', stereo: true }
    case '360_sbs':
      return { kind: 'equirect', mode: 'full', split: 'horizontal', stereo: true }
    case '360_mono':
      return { kind: 'equirect', mode: 'full', split: 'horizontal', stereo: false }
    case '180_mono':
    case 'flat':
    case 'mono':
      return { kind: 'equirect', mode: 'half', split: 'horizontal', stereo: false }
    case 'fisheye':
      return { kind: 'fisheye', fov: 180 }
    case 'fisheye190':
    case 'rf52':
      return { kind: 'fisheye', fov: 190 }
    case 'mkx200':
      return { kind: 'fisheye', fov: 200 }
    case 'mkx220':
    case 'vrca220':
      return { kind: 'fisheye', fov: 220 }
    case '180_sbs':
    default:
      return { kind: 'equirect', mode: 'half', split: 'horizontal', stereo: true }
  }
}

const VIDEO_ID = 'xbvr-vr-video'

/*
 * Custom A-Frame component rendering a fisheye-projected stereo dome.
 *
 * XBVR's fisheye formats (fisheye/fisheye190/rf52/mkx200/mkx220/vrca220) are
 * side-by-side: each eye's frame holds a circular fisheye image centered in its
 * half, diameter = frame height. Equirectangular domes can't display these, so
 * we build a dome spanning the lens FOV and sample it with an equidistant
 * fisheye shader (radius in the image circle is proportional to the angle from
 * the view axis). Uses the same three.js layers mechanism as the stereo
 * component (layer 1 = left eye, layer 2 = right eye), so it works identically
 * in the flat preview and in the WebXR session.
 */
function registerFisheyeComponent(AFRAME: any) {
  if (AFRAME.components['xbvr-fisheye']) return
  const THREE = AFRAME.THREE

  AFRAME.registerComponent('xbvr-fisheye', {
    schema: {
      eye: { type: 'string', default: 'left' },
      fov: { type: 'number', default: 190 },
      src: { type: 'string', default: `#${VIDEO_ID}` }
    },

    init() {
      this.video = null as HTMLVideoElement | null
      this.onMeta = null as (() => void) | null
      this.build()
    },

    update(oldData: any) {
      if (!oldData || oldData.eye === undefined) return // first post-init call
      if (oldData.eye !== this.data.eye || oldData.fov !== this.data.fov || oldData.src !== this.data.src) {
        this.teardown()
        this.build()
      }
    },

    remove() {
      this.teardown()
    },

    build() {
      const { eye, fov, src } = this.data
      const video = document.querySelector(src) as HTMLVideoElement | null
      if (!video) return
      this.video = video

      const fovRad = (fov * Math.PI) / 180
      // Dome centered on the -Z axis (camera forward). three.js SphereGeometry
      // phi mapping: phi = -PI/2 → -Z, so azimuth spans -PI/2 ± fov/2. Elevation
      // is capped at 180° (a sphere segment cannot wrap past the poles; the
      // missing degrees of >180° formats are imperceptible lens-edge content).
      const vert = Math.min(fovRad, Math.PI)
      const geo = new THREE.SphereGeometry(10, 128, 64, -Math.PI / 2 - fovRad / 2, fovRad, Math.PI / 2 - vert / 2, vert)

      const tex = new THREE.VideoTexture(video)
      tex.colorSpace = THREE.SRGBColorSpace
      tex.minFilter = THREE.LinearFilter
      tex.generateMipmaps = false

      const material = new THREE.ShaderMaterial({
        side: THREE.BackSide,
        uniforms: {
          map: { value: tex },
          maxTheta: { value: fovRad / 2 },
          // SBS frame: per-eye circle centered at x=0.25 (left) / 0.75 (right);
          // UV-x radius = (H/2)/W = aspect/2, so the x term is circ.x * aspect.
          eyeOffsetX: { value: eye === 'right' ? 0.75 : eye === 'both' ? 0.5 : 0.25 },
          aspect: { value: 0.5 }
        },
        vertexShader: `
          varying vec3 vDir;
          void main() {
            vDir = position;
            gl_Position = projectionMatrix * modelViewMatrix * vec4(position, 1.0);
          }
        `,
        fragmentShader: `
          uniform sampler2D map;
          uniform float maxTheta;
          uniform float eyeOffsetX;
          uniform float aspect;
          varying vec3 vDir;
          void main() {
            vec3 d = normalize(vDir);
            // angle from the dome axis (-Z)
            float theta = acos(clamp(-d.z, -1.0, 1.0));
            // circular fisheye vignette: nothing beyond the lens FOV
            if (theta > maxTheta) discard;
            // unit direction within the image circle (equidistant: radius ∝ θ)
            vec2 p = d.xy / max(length(d.xy), 1e-6);
            float r = theta / maxTheta;
            vec2 circ = p * r * 0.5;
            vec2 uv = vec2(eyeOffsetX + circ.x * aspect, 0.5 + circ.y);
            gl_FragColor = texture2D(map, uv);
            #include <colorspace_fragment>
          }
        `
      })

      const onMeta = () => {
        material.uniforms.aspect.value = video.videoHeight / video.videoWidth
      }
      this.onMeta = onMeta
      if (video.readyState >= 1) onMeta()
      else video.addEventListener('loadedmetadata', onMeta)

      const mesh = new THREE.Mesh(geo, material)
      mesh.frustumCulled = false
      mesh.layers.set(eye === 'right' ? 2 : eye === 'both' ? 0 : 1)
      this.el.setObject3D('mesh', mesh)
    },

    teardown() {
      if (this.onMeta && this.video) this.video.removeEventListener('loadedmetadata', this.onMeta)
      this.onMeta = null
      this.video = null
      const mesh = this.el.getObject3D('mesh')
      if (mesh) {
        this.el.removeObject3D('mesh')
        mesh.geometry.dispose()
        mesh.material.uniforms.map.value.dispose()
        mesh.material.dispose()
      }
    }
  })
}

let aframeReady: Promise<any> | null = null

// Lazy, idempotent loader (StrictMode-safe). aframe must load first: it sets
// globalThis.THREE (src/lib/three.js side effect), which the CJS stereo
// component references as a bare global.
function loadAFrame(): Promise<any> {
  if (!aframeReady) {
    aframeReady = (async () => {
      const mod: any = await import('aframe')
      const AFRAME = mod.default ?? mod
      if (!(globalThis as any).THREE) (globalThis as any).THREE = AFRAME.THREE
      const stereoMod: any = await import('aframe-stereo-component')
      const comps = stereoMod.default ?? stereoMod
      if (!AFRAME.components.stereo) AFRAME.registerComponent('stereo', comps.stereo_component)
      if (!AFRAME.components.stereocam) AFRAME.registerComponent('stereocam', comps.stereocam_component)
      registerFisheyeComponent(AFRAME)
      return AFRAME
    })()
  }
  return aframeReady
}

export function WebXRPlayer({
  file,
  className = '',
  onTimeUpdate
}: {
  file: File | null
  className?: string
  onTimeUpdate?: (t: number) => void
}) {
  const [ready, setReady] = useState(false)
  const videoRef = useRef<HTMLVideoElement>(null)
  const sceneRef = useRef<any>(null)
  const playRef = useRef<any>(null)
  const pauseRef = useRef<any>(null)

  useEffect(() => {
    let cancelled = false
    loadAFrame().then(() => {
      if (!cancelled) setReady(true)
    })
    return () => {
      cancelled = true
    }
  }, [])

  // Reload when the file changes (the src attribute itself is bound in JSX;
  // same URL as the flat player).
  useEffect(() => {
    videoRef.current?.load()
  }, [file?.id, ready])

  // Time updates for the cuepoint editor's "current time" button.
  useEffect(() => {
    const v = videoRef.current
    if (!v || !onTimeUpdate) return
    const cb = () => onTimeUpdate(v.currentTime)
    v.addEventListener('timeupdate', cb)
    return () => v.removeEventListener('timeupdate', cb)
  }, [onTimeUpdate, ready])

  // In-scene PLAY / PAUSE boxes (driven by the A-Frame cursor / mouse click).
  useEffect(() => {
    if (!ready) return
    const play = playRef.current
    const pause = pauseRef.current
    const v = videoRef.current
    if (!play || !pause || !v) return
    const onPlay = () => v.play().catch(() => {})
    const onPause = () => v.pause()
    play.addEventListener('click', onPlay)
    pause.addEventListener('click', onPause)
    return () => {
      play.removeEventListener('click', onPlay)
      pause.removeEventListener('click', onPause)
    }
  }, [ready])

  // Autoplay when entering VR: A-Frame's goggles-button click is a user
  // gesture, so unmuted playback is allowed in its call chain. The in-scene
  // PLAY box remains as fallback.
  useEffect(() => {
    if (!ready) return
    const scene = sceneRef.current
    const v = videoRef.current
    if (!scene || !v) return
    const onEnter = () => v.play().catch(() => {})
    scene.addEventListener('enter-vr', onEnter)
    return () => scene.removeEventListener('enter-vr', onEnter)
  }, [ready])

  // Cleanup on unmount: pause + exit any active session. Deliberately does NOT
  // dispose the renderer (A-Frame keeps the element alive under React 18
  // StrictMode double-mount; detached canvases are reclaimed by GC).
  useEffect(
    () => () => {
      videoRef.current?.pause()
      try {
        sceneRef.current?.exitVR?.()
      } catch {
        // best-effort
      }
    },
    []
  )

  if (!file) return null

  const cfg = vrConfigFor(file.projection)

  const equirectEntity = (eye: string) => {
    const e = cfg as EquirectConfig
    return e.stereo ? (
      <a-entity
        key={eye}
        geometry="primitive: sphere; radius: 10; segmentsWidth: 64; segmentsHeight: 64"
        material={`shader: flat; src: #${VIDEO_ID}; side: back`}
        scale="-1 1 1"
        stereo={`eye: ${eye}; split: ${e.split}; mode: ${e.mode}`}
      />
    ) : (
      <a-entity
        key={eye}
        geometry={`primitive: sphere; radius: 10; segmentsWidth: 64; segmentsHeight: 64${e.mode === 'half' ? '; phiStart: -180; phiLength: 180' : ''}`}
        material={`shader: flat; src: #${VIDEO_ID}; side: back`}
        scale="-1 1 1"
      />
    )
  }

  const domeEntities =
    cfg.kind === 'fisheye'
      ? [
          <a-entity key="fl" xbvr-fisheye={`eye: left; fov: ${cfg.fov}; src: #${VIDEO_ID}`} />,
          <a-entity key="fr" xbvr-fisheye={`eye: right; fov: ${cfg.fov}; src: #${VIDEO_ID}`} />
        ]
      : cfg.stereo
        ? [equirectEntity('left'), equirectEntity('right')]
        : [equirectEntity('both')]

  const FONT = '/web/fonts/Roboto-msdf.json'

  return (
    <div className={`relative aspect-video w-full overflow-hidden rounded-xl bg-black ${className}`}>
      {/* The video element must exist in the document BEFORE the A-Frame scene
          mounts: the dome materials reference it via `src: #<id>`, and A-Frame
          resolves that selector exactly once when each entity initializes — a
          failed lookup leaves material.map null and the domes render solid
          white. Mounting it above the `ready` gate (while the A-Frame chunk is
          still loading) guarantees the lookup succeeds. Two more rules:
          - it lives OUTSIDE <a-scene> (A-Frame's asset-load gate would fire on
            preload; the stereo component detects video materials regardless);
          - never `display: none`: three.js VideoTexture updates frames only
            via requestVideoFrameCallback, which requires the element to keep
            presenting frames to the compositor. */}
      <video
        id={VIDEO_ID}
        ref={videoRef}
        src={`/api/dms/file/${file.id}?dnt=true`}
        preload="auto"
        loop
        playsInline
        style={{ position: 'absolute', width: 1, height: 1, opacity: 0.01, pointerEvents: 'none' }}
      />
      {!ready && (
        <div className="flex h-full w-full items-center justify-center text-sm text-muted">Loading VR…</div>
      )}
      {ready && (
      <a-scene ref={sceneRef} embedded xr-mode-ui="enabled: true" renderer="antialias: true">
        <a-camera position="0 1.6 0" stereocam="eye: left">
          <a-cursor color="#fff" material="transparent: true; opacity: 0.5" raycaster="objects: .interactive" />
        </a-camera>
        {domeEntities}
        <a-entity position="0 1.25 -1.8">
          <a-plane width="1.6" height="0.5" color="#222" material="opacity: 0.8; transparent: true" />
          <a-box ref={playRef} class="interactive" position="-0.4 0 0.02" width="0.5" height="0.25" depth="0.05" color="#22C55E">
            <a-text value="PLAY" align="center" position="0 0 0.03" scale="0.4 0.4 0.4" color="white" font={FONT} />
          </a-box>
          <a-box ref={pauseRef} class="interactive" position="0.4 0 0.02" width="0.5" height="0.25" depth="0.05" color="#EF4444">
            <a-text value="PAUSE" align="center" position="0 0 0.03" scale="0.4 0.4 0.4" color="white" font={FONT} />
          </a-box>
        </a-entity>
      </a-scene>
      )}
    </div>
  )
}
