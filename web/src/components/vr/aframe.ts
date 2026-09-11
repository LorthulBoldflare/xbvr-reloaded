/*
 * All A-Frame framework code for the VR player lives in this file:
 * the lazy loader, the custom fisheye-dome shader component, the
 * drag/click component for the dome rig, hover highlighting, and the
 * camera-relative placement helper. React components never talk to AFRAME
 * globals directly.
 */
import { LAYOUT } from './layout'

export const VIDEO_ID = 'xbvr-vr-video'

/*
 * xbvr-fisheye — stereoscopic fisheye dome.
 *
 * XBVR's fisheye formats (fisheye/fisheye190/rf52/mkx200/mkx220/vrca220) are
 * side-by-side: each eye's frame holds a circular fisheye image centered in
 * its half, diameter = frame height. Equirect domes can't display these, so
 * this builds a dome spanning the lens FOV and samples it with an equidistant
 * fisheye shader (radius in the image circle ∝ angle from the view axis).
 * Uses the same three.js layers mechanism as aframe-stereo-component
 * (layer 1 = left eye, 2 = right eye), so it works in the flat preview and
 * in the WebXR session. If the image ever appears horizontally mirrored, the
 * fix is flipping the sign of circ.x in the fragment shader below.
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
      // is capped at 180° (a sphere segment cannot wrap past the poles).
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
            float theta = acos(clamp(-d.z, -1.0, 1.0));   // angle from -Z (dome axis)
            if (theta > maxTheta) discard;               // circular fisheye vignette
            vec2 p = d.xy / max(length(d.xy), 1e-6);     // unit direction in the circle
            float r = theta / maxTheta;                  // equidistant: radius ∝ θ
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

/*
 * xbvr-drag — drag-to-rotate for the dome rig + click-to-toggle plumbing.
 *
 * Attached to the dome rig entity; listens via event delegation on the rig
 * (DOM events bubble, so projection changes that remount the dome entities
 * are a non-issue). A-Frame's cursor maps mouse AND controller trigger to
 * mousedown/mouseup/click on raycasted entities, so one path covers both.
 *
 * - mousedown on a `.dome` entity starts a drag, tracking the cursor's ray
 *   direction; tick() applies yaw/pitch deltas to the rig rotation.
 * - mouseup/triggerup anywhere ends the drag (window-level listeners).
 * - A drag that moved suppresses the following click; a genuine click on a
 *   dome emits `domeclick` on the rig (the React side toggles the UI).
 */
function registerDragComponent(AFRAME: any) {
  if (AFRAME.components['xbvr-drag']) return

  AFRAME.registerComponent('xbvr-drag', {
    schema: {
      // Radians of ray movement before a press counts as a drag (not a click).
      threshold: { type: 'number', default: 0.03 },
      maxPitch: { type: 'number', default: 0.6 }
    },

    init() {
      this.drag = null as any
      this.suppressClick = false

      const rayDir = (cursorEl: any): [number, number] | null => {
        const raycaster = cursorEl?.components?.raycaster?.raycaster
        const dir = raycaster?.ray?.direction
        if (!dir) return null
        return [Math.atan2(dir.x, dir.z), Math.asin(Math.max(-1, Math.min(1, dir.y)))]
      }
      this.rayDir = rayDir

      this.onDown = (e: any) => {
        const t = e.target
        if (!t || !t.classList || !t.classList.contains('dome')) return
        const cursorEl = e.detail?.cursorEl
        const yp = rayDir(cursorEl)
        if (!yp) return
        this.drag = {
          cursorEl,
          startYaw: yp[0],
          startPitch: yp[1],
          startRotY: this.el.object3D.rotation.y,
          startRotX: this.el.object3D.rotation.x,
          moved: false
        }
        // End the drag even if the pointer/controller leaves the dome.
        const end = () => {
          if (this.drag?.moved) this.suppressClick = true
          this.drag = null
        }
        this.endDrag = end
        window.addEventListener('mouseup', end, { once: true })
        cursorEl.addEventListener('triggerup', end, { once: true })
      }

      // Click handling on the rig (capture phase): swallow post-drag clicks,
      // otherwise re-emit genuine dome clicks as `domeclick`.
      this.onClick = (e: any) => {
        if (this.suppressClick) {
          this.suppressClick = false
          e.stopPropagation()
          return
        }
        const t = e.target
        if (t && t.classList && t.classList.contains('dome')) {
          this.el.emit('domeclick')
        }
      }

      this.el.addEventListener('mousedown', this.onDown)
      this.el.addEventListener('click', this.onClick, true)
    },

    tick() {
      const d = this.drag
      if (!d) return
      const yp = this.rayDir(d.cursorEl)
      if (!yp) return
      const dy = yp[0] - d.startYaw
      const dp = yp[1] - d.startPitch
      if (Math.abs(dy) + Math.abs(dp) > this.data.threshold) d.moved = true
      this.el.object3D.rotation.y = d.startRotY + dy
      this.el.object3D.rotation.x = Math.max(-this.data.maxPitch, Math.min(this.data.maxPitch, d.startRotX + dp))
    },

    remove() {
      this.el.removeEventListener('mousedown', this.onDown)
      this.el.removeEventListener('click', this.onClick, true)
      if (this.endDrag) {
        window.removeEventListener('mouseup', this.endDrag)
      }
    }
  })
}

/*
 * xbvr-raycast-all-layers — lets the entity's raycaster hit-test the dome.
 * The stereo/fisheye dome meshes live on three.js layers 1/2 (per-eye
 * rendering), but THREE.Raycaster only tests its own layers (default: 0) —
 * without this, cursor/laser clicks on the video dome never intersect, so
 * click-to-toggle and drag never fire. Hit-test layers are independent of
 * render layers, so stereo rendering is unaffected.
 */
function registerRaycastAllLayersComponent(AFRAME: any) {
  if (AFRAME.components['xbvr-raycast-all-layers']) return
  AFRAME.registerComponent('xbvr-raycast-all-layers', {
    init() {
      const apply = () => {
        const rc = this.el.components?.raycaster?.raycaster
        if (rc) {
          rc.layers.enableAll()
          return true
        }
        return false
      }
      // laser-controls installs its raycaster asynchronously during scene
      // setup — retry briefly until it exists.
      if (apply()) return
      this.iv = setInterval(() => {
        if (apply()) clearInterval(this.iv)
      }, 100)
      this.timeout = setTimeout(() => clearInterval(this.iv), 5000)
    },
    remove() {
      if (this.iv) clearInterval(this.iv)
      if (this.timeout) clearTimeout(this.timeout)
    }
  })
}

// Hover highlight: swaps the entity's material color while raycast-hovered.
function registerHoverableComponent(AFRAME: any) {
  if (AFRAME.components['xbvr-hoverable']) return
  AFRAME.registerComponent('xbvr-hoverable', {
    schema: { color: { type: 'string' }, hover: { type: 'string' } },
    init() {
      this.onEnter = () => this.el.setAttribute('material', 'color', this.data.hover)
      this.onLeave = () => this.el.setAttribute('material', 'color', this.data.color)
      this.el.addEventListener('mouseenter', this.onEnter)
      this.el.addEventListener('mouseleave', this.onLeave)
    },
    remove() {
      this.el.removeEventListener('mouseenter', this.onEnter)
      this.el.removeEventListener('mouseleave', this.onLeave)
    }
  })
}

let aframeReady: Promise<any> | null = null

// Lazy, idempotent loader (StrictMode-safe). aframe loads first: it sets
// globalThis.THREE (src/lib/three.js side effect), which the CJS stereo
// component references as a bare global.
export function loadAFrame(): Promise<any> {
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
      registerDragComponent(AFRAME)
      registerHoverableComponent(AFRAME)
      registerRaycastAllLayersComponent(AFRAME)
      return AFRAME
    })()
  }
  return aframeReady
}

/*
 * Camera-relative placement (used on UI show and on recenter): puts `el`
 * LAYOUT.distance ahead of the camera, LAYOUT.drop below eye level, tilted up
 * toward the eyes, yaw-facing the user. World-locked afterwards.
 *
 * Reads the camera's matrixWorld directly (no THREE import needed):
 * position = (e12,e13,e14), forward = -(e8,e9,e10). Works for the WebXR
 * pose-driven camera and the desktop look-controls camera alike.
 */
export function cameraYaw(sceneEl: any): number {
  const cam = sceneEl?.camera
  if (!cam) return 0
  const e = cam.matrixWorld.elements
  const dx = -e[8]
  const dz = -e[10]
  return Math.atan2(-dx, -dz)
}

export function placePanelAtCamera(panelEl: any, sceneEl: any) {
  const cam = sceneEl?.camera
  if (!cam || !panelEl) return
  const e = cam.matrixWorld.elements
  const px = e[12]
  const py = e[13]
  const pz = e[14]
  let dx = -e[8]
  let dz = -e[10]
  const len = Math.hypot(dx, dz) || 1
  dx /= len
  dz /= len
  const yaw = Math.atan2(-dx, -dz)
  panelEl.object3D.position.set(px + dx * LAYOUT.distance, py - LAYOUT.drop, pz + dz * LAYOUT.distance)
  panelEl.object3D.rotation.set((LAYOUT.tiltDeg * Math.PI) / 180, yaw, 0)
}
