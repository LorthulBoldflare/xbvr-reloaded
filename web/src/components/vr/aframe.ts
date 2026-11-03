/*
 * All A-Frame framework code for the VR player lives in this file:
 * the lazy loader, the custom video-dome components, the
 * drag/click component for the dome rig, hover highlighting, and the
 * camera-relative placement helper. React components never talk to AFRAME
 * globals directly.
 */
import { LAYOUT } from './layout'
import { loadAnisotropyPreference, loadMipmapPreference, loadSharpenScalePreference, nearestRankPercentile, type SharpenScale } from './performance'
import type { ImmersiveMode } from './capability'

export const VIDEO_ID = 'xbvr-vr-video'

type SharedVideoResource = {
  material: any
  refs: number
  promoteReadyFrame: () => void
  submitStagedFrame: () => boolean
  setAnisotropy: (enabled: boolean) => void
  setMipmap: (enabled: boolean) => void
  setSharpen: (scale: SharpenScale) => void
  setOpacity: (opacity: number) => void
  dispose: () => void
}

const sceneVideoResources = new WeakMap<any, Set<SharedVideoResource>>()

export function disposeSceneVideoResources(sceneEl: any) {
  const resources = sceneVideoResources.get(sceneEl)
  if (!resources) return
  resources.forEach((resource) => {
    try {
      resource.dispose()
    } catch {
      // Continue releasing the remaining scene resources before unmount.
    }
  })
}

export function applyVideoAnisotropy(sceneEl: any, enabled: boolean) {
  sceneVideoResources.get(sceneEl)?.forEach((resource) => resource.setAnisotropy(enabled))
}

export function applyVideoMipmap(sceneEl: any, enabled: boolean) {
  sceneVideoResources.get(sceneEl)?.forEach((resource) => resource.setMipmap(enabled))
}

export function applyVideoSharpen(sceneEl: any, scale: SharpenScale) {
  sceneVideoResources.get(sceneEl)?.forEach((resource) => resource.setSharpen(scale))
}

export function applyVideoOpacity(sceneEl: any, opacity: number) {
  sceneVideoResources.get(sceneEl)?.forEach((resource) => resource.setOpacity(opacity))
}

// A-Frame has no public API for adopting a session requested by another UI.
// Keep this sequence aligned with a-scene.enterVR() in the pinned A-Frame.
export async function adoptXRSession(sceneEl: any, session: any, mode: ImmersiveMode) {
  const xr = sceneEl.renderer.xr
  const webxr = sceneEl.systems.webxr
  const rendererSettings = sceneEl.getAttribute('renderer')
  xr.enabled = true
  xr.setReferenceSpaceType(webxr.sessionReferenceSpaceType)
  xr.layersEnabled = session.enabledFeatures ? session.enabledFeatures.includes('layers') : true
  await xr.setSession(session)
  xr.setFoveation(rendererSettings.foveationLevel)
  sceneEl.xrSession = session
  sceneEl.systems.renderer.setWebXRFrameRate(session)
  const resize = sceneEl.resize.bind(sceneEl)
  // Quest's runtime dispatches a window resize while ending an immersive
  // session. A-Frame's anonymous window handler calls scene.resize() before
  // Three has cleared isPresenting, which then calls the forbidden setSize().
  // Guard every resize entry point for this throwaway adopted scene.
  sceneEl.resize = (...args: any[]) => {
    if (xr.isPresenting) return
    return resize(...args)
  }
  // A-Frame installs this global listener during scene initialization. On
  // Quest it can run before Three has cleared `xr.isPresenting`, so resize()
  // calls renderer.setSize() against a live XR target. Adopted temporary scenes
  // are destroyed after this session, so they do not need the listener back.
  window.removeEventListener('sessionend', sceneEl.resize)
  // A-Frame's normal native-session end handler calls resize before Three's
  // WebXRManager has necessarily cleared isPresenting on Quest. For adopted
  // sessions, finalize A-Frame only after Three emits its cleanup barrier.
  xr.addEventListener('sessionend', () => {
    sceneEl.xrSession = undefined
    sceneEl.removeState('vr-mode')
    sceneEl.removeState('ar-mode')
    if (sceneEl.isMobile && screen.orientation && screen.orientation.unlock) screen.orientation.unlock()
    if (sceneEl.hasAttribute('embedded')) sceneEl.removeFullScreenStyles()
    if (!sceneEl.isConnected) return
    sceneEl.resize()
    sceneEl.emit('exit-vr', { target: sceneEl })
  }, { once: true })
  sceneEl.addState(mode === 'ar' ? 'ar-mode' : 'vr-mode')
  sceneEl.emit('enter-vr', { target: sceneEl })
  sceneEl.addFullScreenStyles()
}

/*
 * xbvr-fisheye / xbvr-equirect — video dome geometry backed by one shared,
 * double-buffered video resource.
 *
 * XBVR's fisheye formats (fisheye/fisheye190/rf52/mkx200/mkx220/vrca220) are
 * side-by-side: each eye's frame holds a circular fisheye image centered in
 * its half, diameter = frame height. Equirect domes can't display these, so
 * this component builds a dome spanning the lens FOV and bakes the
 * equidistant-fisheye mapping into the geometry's UVs (radius in the image
 * circle ∝ angle from the view axis). The shared material matches A-Frame's
 * stock flat shader, so both projections
 * keep identical color handling — do not reintroduce a custom ShaderMaterial.
 * Per-eye layering matches aframe-stereo-component (layer 1 = left eye,
 * 2 = right eye), so it works in the flat preview and in the WebXR session.
 * If the image ever appears horizontally mirrored, flip the sign of the
 * `px *` term in the UV loop below.
 */
function registerVideoDomeComponents(AFRAME: any) {
  const THREE = AFRAME.THREE

  const sharedVideoResources = new WeakMap<any, WeakMap<HTMLVideoElement, SharedVideoResource>>()

  const registerSceneResource = (sceneEl: any, resource: SharedVideoResource) => {
    let resources = sceneVideoResources.get(sceneEl)
    if (!resources) {
      resources = new Set()
      sceneVideoResources.set(sceneEl, resources)
    }
    resources.add(resource)
  }

  const unregisterSceneResource = (sceneEl: any, resource: SharedVideoResource) => {
    const resources = sceneVideoResources.get(sceneEl)
    if (!resources) return
    resources.delete(resource)
    if (resources.size === 0) sceneVideoResources.delete(sceneEl)
  }

  const configureTexture = (texture: any, anisotropy: number, mipmap: boolean) => {
    texture.colorSpace = THREE.SRGBColorSpace
    texture.minFilter = mipmap ? THREE.LinearMipmapLinearFilter : THREE.LinearFilter
    texture.magFilter = THREE.LinearFilter
    texture.wrapS = THREE.ClampToEdgeWrapping
    texture.wrapT = THREE.ClampToEdgeWrapping
    texture.generateMipmaps = mipmap
    texture.anisotropy = anisotropy
  }

  const createFlatMaterial = (texture: any, video: HTMLVideoElement, initialOpacity: number) => {
    let sharpenScale = loadSharpenScalePreference()
    const sharpenUniform = { value: (sharpenScale - 1) * 0.5 }
    const sharpenTexelUniform = { value: new THREE.Vector2(1, 1) }
    const updateSharpenTexel = () => {
      sharpenTexelUniform.value.set(1 / Math.max(1, video.videoWidth), 1 / Math.max(1, video.videoHeight))
    }
    updateSharpenTexel()
    video.addEventListener('loadedmetadata', updateSharpenTexel)
    const material = new THREE.MeshBasicMaterial({
      map: texture,
      color: 0xffffff,
      side: THREE.BackSide,
      fog: true,
      toneMapped: true,
      dithering: true,
      transparent: initialOpacity < 1,
      opacity: initialOpacity,
      depthWrite: initialOpacity >= 1
    })
    if (sharpenScale > 1) material.defines = { ...material.defines, XBVR_SHARPEN: '' }
    material.onBeforeCompile = (shader: any) => {
      shader.uniforms.xbvrSharpenAmount = sharpenUniform
      shader.uniforms.xbvrSharpenTexel = sharpenTexelUniform
      shader.fragmentShader = shader.fragmentShader
        .replace('#include <map_pars_fragment>', '#include <map_pars_fragment>\nuniform float xbvrSharpenAmount;\nuniform vec2 xbvrSharpenTexel;')
        .replace(
          '#include <map_fragment>',
          `#include <map_fragment>
#ifdef XBVR_SHARPEN
  vec3 xbvrCenter = sampledDiffuseColor.rgb;
  vec3 xbvrNorth = texture2D(map, vMapUv + vec2(0.0, xbvrSharpenTexel.y)).rgb;
  vec3 xbvrSouth = texture2D(map, vMapUv - vec2(0.0, xbvrSharpenTexel.y)).rgb;
  vec3 xbvrEast = texture2D(map, vMapUv + vec2(xbvrSharpenTexel.x, 0.0)).rgb;
  vec3 xbvrWest = texture2D(map, vMapUv - vec2(xbvrSharpenTexel.x, 0.0)).rgb;
  #ifdef DECODE_VIDEO_TEXTURE
    xbvrNorth = sRGBTransferEOTF(vec4(xbvrNorth, 1.0)).rgb;
    xbvrSouth = sRGBTransferEOTF(vec4(xbvrSouth, 1.0)).rgb;
    xbvrEast = sRGBTransferEOTF(vec4(xbvrEast, 1.0)).rgb;
    xbvrWest = sRGBTransferEOTF(vec4(xbvrWest, 1.0)).rgb;
  #endif
  vec3 xbvrSharpened = xbvrCenter + xbvrSharpenAmount * (4.0 * xbvrCenter - xbvrNorth - xbvrSouth - xbvrEast - xbvrWest);
  diffuseColor.rgb = clamp(xbvrSharpened, 0.0, 1.0);
#endif`
        )
    }
    const setSharpen = (scale: SharpenScale) => {
      const wasEnabled = sharpenScale > 1
      sharpenScale = scale
      sharpenUniform.value = (scale - 1) * 0.5
      const enabled = scale > 1
      if (enabled === wasEnabled) return
      if (enabled) material.defines = { ...material.defines, XBVR_SHARPEN: '' }
      else if (material.defines) delete material.defines.XBVR_SHARPEN
      material.needsUpdate = true
    }
    const setOpacity = (opacity: number) => {
      material.opacity = opacity
      const transparent = opacity < 1
      if (material.transparent !== transparent) {
        material.transparent = transparent
        material.depthWrite = !transparent
        material.needsUpdate = true
      }
    }
    return { material, setSharpen, setOpacity, disposeSharpen: () => video.removeEventListener('loadedmetadata', updateSharpenTexel) }
  }

  const acquireVideoResource = (video: HTMLVideoElement, sceneEl: any): SharedVideoResource => {
    let sceneResources = sharedVideoResources.get(sceneEl)
    if (!sceneResources) {
      sceneResources = new WeakMap()
      sharedVideoResources.set(sceneEl, sceneResources)
    }
    const existing = sceneResources.get(video)
    if (existing) {
      existing.refs += 1
      return existing
    }

    const renderer = sceneEl.renderer
    const gl = renderer?.getContext?.()
    let anisotropy = loadAnisotropyPreference() ? renderer?.capabilities?.getMaxAnisotropy?.() ?? 1 : 1
    let mipmap = loadMipmapPreference()
    const canBuffer =
      typeof globalThis.VideoFrame === 'function' &&
      typeof THREE.VideoFrameTexture === 'function' &&
      typeof video.requestVideoFrameCallback === 'function'

    // The regular VideoTexture remains the compatibility path. The WebGL2
    // path retains the newest immutable VideoFrame, uploads it after render,
    // and swaps it on the next scene tick. Both eyes and every projection
    // therefore keep sampling the same texture during one render.
    if (!canBuffer) {
      const texture = new THREE.VideoTexture(video)
      configureTexture(texture, anisotropy, mipmap)
      const { material, setSharpen, setOpacity, disposeSharpen } = createFlatMaterial(texture, video, 1)
      let disposed = false
      const resource: SharedVideoResource = {
        material,
        refs: 1,
        promoteReadyFrame: () => {},
        submitStagedFrame: () => false,
        setAnisotropy: (enabled) => {
          anisotropy = enabled ? renderer?.capabilities?.getMaxAnisotropy?.() ?? 1 : 1
          texture.anisotropy = anisotropy
          texture.needsUpdate = true
        },
        setMipmap: (enabled) => {
          mipmap = enabled
          texture.minFilter = enabled ? THREE.LinearMipmapLinearFilter : THREE.LinearFilter
          texture.generateMipmaps = enabled
          texture.needsUpdate = true
        },
        setSharpen,
        setOpacity,
        dispose: () => {
          if (disposed) return
          disposed = true
          disposeSharpen()
          material.dispose()
          texture.dispose()
        }
      }
      sceneResources.set(video, resource)
      registerSceneResource(sceneEl, resource)
      return resource
    }

    const textures = [new THREE.VideoFrameTexture(), new THREE.VideoFrameTexture()]
    textures.forEach((texture) => configureTexture(texture, anisotropy, mipmap))
    const { material, setSharpen, setOpacity, disposeSharpen } = createFlatMaterial(textures[0], video, 1)
    let frontIndex = 0
    let staged: VideoFrame | null = null
    let pending: { index: number; frame: VideoFrame } | null = null
    let callbackId = 0
    let stopped = false
    let fallbackTexture: any = null

    const useFallback = () => {
      if (fallbackTexture || stopped) return
      staged?.close()
      staged = null
      if (pending) {
        // Defensive for Quest's hardware-decoder import path: finish before
        // releasing a source that may still be referenced by queued GPU work.
        if (!gl.isContextLost()) gl.finish()
        pending.frame.close()
        pending = null
      }
      if (callbackId) video.cancelVideoFrameCallback(callbackId)
      callbackId = 0
      fallbackTexture = new THREE.VideoTexture(video)
      configureTexture(fallbackTexture, anisotropy, mipmap)
      material.map = fallbackTexture
    }

    const queueNext = () => {
      callbackId = video.requestVideoFrameCallback(() => {
        callbackId = 0
        if (stopped || fallbackTexture) return
        if (video.readyState >= video.HAVE_CURRENT_DATA) {
          let frame: VideoFrame | null = null
          try {
            frame = new VideoFrame(video)
            staged?.close()
            staged = frame
            frame = null
          } catch {
            useFallback()
          } finally {
            frame?.close()
          }
        }
        if (!fallbackTexture) queueNext()
      })
    }
    queueNext()

    const resource: SharedVideoResource = {
      material,
      refs: 1,
      promoteReadyFrame: () => {
        if (!pending || fallbackTexture) return
        pending.frame.close()
        frontIndex = pending.index
        pending = null
        material.map = textures[frontIndex]
      },
      submitStagedFrame: () => {
        if (!staged || pending || fallbackTexture || stopped) return false
        const frame = staged
        staged = null
        const index = frontIndex === 0 ? 1 : 0
        let uploadStarted = false
        try {
          textures[index].setFrame(frame)
          uploadStarted = true
          renderer.initTexture(textures[index])
          textures[index].image = null
          pending = { index, frame }
        } catch {
          textures[index].image = null
          if (uploadStarted && !gl.isContextLost()) gl.finish()
          frame.close()
          useFallback()
        }
        return true
      },
      setAnisotropy: (enabled) => {
        anisotropy = enabled ? renderer?.capabilities?.getMaxAnisotropy?.() ?? 1 : 1
        textures.forEach((texture: any) => {
          texture.anisotropy = anisotropy
          texture.needsUpdate = true
        })
        if (fallbackTexture) {
          fallbackTexture.anisotropy = anisotropy
          fallbackTexture.needsUpdate = true
        }
      },
      setMipmap: (enabled) => {
        mipmap = enabled
        const minFilter = enabled ? THREE.LinearMipmapLinearFilter : THREE.LinearFilter
        textures.forEach((texture: any) => {
          texture.minFilter = minFilter
          texture.generateMipmaps = enabled
          texture.needsUpdate = true
        })
        if (fallbackTexture) {
          fallbackTexture.minFilter = minFilter
          fallbackTexture.generateMipmaps = enabled
          fallbackTexture.needsUpdate = true
        }
      },
      setSharpen,
      setOpacity,
      dispose: () => {
        if (stopped) return
        stopped = true
        if (callbackId) video.cancelVideoFrameCallback(callbackId)
        staged?.close()
        staged = null
        if (pending) {
          pending.frame.close()
          pending = null
        }
        disposeSharpen()
        material.dispose()
        textures.forEach((texture: any) => texture.dispose())
        fallbackTexture?.dispose()
      }
    }
    sceneResources.set(video, resource)
    registerSceneResource(sceneEl, resource)
    return resource
  }

  const releaseVideoResource = (video: HTMLVideoElement, sceneEl: any, resource: SharedVideoResource) => {
    resource.refs -= 1
    if (resource.refs > 0) return
    try {
      resource.dispose()
    } finally {
      sharedVideoResources.get(sceneEl)?.delete(video)
      unregisterSceneResource(sceneEl, resource)
    }
  }

  if (!AFRAME.components['xbvr-video-frame-scheduler']) AFRAME.registerComponent('xbvr-video-frame-scheduler', {
    tick() {
      const resources = sceneVideoResources.get(this.el)
      if (!resources) return
      resources.forEach((resource) => resource.promoteReadyFrame())
    },

    tock() {
      const resources = sceneVideoResources.get(this.el)
      if (!resources) return
      for (const resource of resources) {
        if (resource.submitStagedFrame()) break
      }
    }
  })

  if (!AFRAME.components['xbvr-fisheye']) AFRAME.registerComponent('xbvr-fisheye', {
    schema: {
      eye: { type: 'string', default: 'left' },
      fov: { type: 'number', default: 190 },
      src: { type: 'string', default: `#${VIDEO_ID}` }
    },

    init() {
      this.video = null as HTMLVideoElement | null
      this.applyUVs = null as (() => void) | null
      this.resource = null as SharedVideoResource | null
      this.mesh = null as any
      // The video is mounted before the A-Frame scene. Retrying is defensive
      // for React/A-Frame custom-element initialization order only.
      const tryBuild = () => {
        const video = document.querySelector(this.data.src) as HTMLVideoElement | null
        if (video) {
          this.build(video)
          return true
        }
        return false
      }
      if (tryBuild()) return
      this.iv = setInterval(() => {
        if (tryBuild()) clearInterval(this.iv)
      }, 100)
      this.timeout = setTimeout(() => clearInterval(this.iv), 5000)
    },

    update(oldData: any) {
      if (!oldData || oldData.eye === undefined) return // first post-init call
      if (oldData.eye !== this.data.eye || oldData.fov !== this.data.fov || oldData.src !== this.data.src) {
        this.teardown()
        const video = document.querySelector(this.data.src) as HTMLVideoElement | null
        if (video) this.build(video)
      }
    },

    remove() {
      this.teardown()
    },

    build(video: HTMLVideoElement) {
      const { eye, fov } = this.data
      this.video = video
      this.resource = acquireVideoResource(video, this.el.sceneEl)

      const fovRad = (fov * Math.PI) / 180
      // Dome centered on the -Z axis (camera forward). three.js SphereGeometry
      // phi mapping: phi = -PI/2 → -Z, so azimuth spans -PI/2 ± fov/2.
      // Elevation is capped at 180° (a sphere segment cannot wrap past the
      // poles); vertices beyond the lens FOV clamp to the circle edge.
      const vert = Math.min(fovRad, Math.PI)
      const geo = new THREE.SphereGeometry(10, 128, 64, -Math.PI / 2 - fovRad / 2, fovRad, Math.PI / 2 - vert / 2, vert)

      const maxTheta = fovRad / 2
      const eyeOffsetX = eye === 'right' ? 0.75 : eye === 'both' ? 0.5 : 0.25
      this.applyUVs = () => {
        // SBS frame: per-eye circle centered at x=0.25/0.75, diameter = frame
        // height → UV-x radius = (H/2)/W = aspect/2.
        const aspect = video.videoWidth > 0 ? video.videoHeight / video.videoWidth : 0.5
        const pos = geo.attributes.position
        const uv = geo.attributes.uv
        for (let i = 0; i < pos.count; i++) {
          const inv = 1 / (Math.hypot(pos.getX(i), pos.getY(i), pos.getZ(i)) || 1)
          const x = pos.getX(i) * inv
          const y = pos.getY(i) * inv
          const z = pos.getZ(i) * inv
          const theta = Math.acos(Math.max(-1, Math.min(1, -z))) // angle from -Z (dome axis)
          const r = Math.min(1, theta / maxTheta) // equidistant: radius ∝ θ
          const len = Math.hypot(x, y)
          const px = len > 1e-9 ? x / len : 0
          const py = len > 1e-9 ? y / len : 0
          uv.setXY(i, eyeOffsetX + px * r * 0.5 * aspect, 0.5 + py * r * 0.5)
        }
        uv.needsUpdate = true
      }
      this.applyUVs()
      if (video.readyState < 1) video.addEventListener('loadedmetadata', this.applyUVs)

      const mesh = new THREE.Mesh(geo, this.resource.material)
      this.mesh = mesh
      mesh.frustumCulled = false
      mesh.layers.set(eye === 'right' ? 2 : eye === 'both' ? 0 : 1)
      this.el.setObject3D('mesh', mesh)
    },

    teardown() {
      if (this.iv) clearInterval(this.iv)
      if (this.timeout) clearTimeout(this.timeout)
      if (this.applyUVs && this.video) this.video.removeEventListener('loadedmetadata', this.applyUVs)
      this.applyUVs = null
      if (this.mesh) {
        this.el.removeObject3D('mesh')
        this.mesh.geometry.dispose()
        this.mesh = null
      }
      if (this.video && this.resource) releaseVideoResource(this.video, this.el.sceneEl, this.resource)
      this.resource = null
      this.video = null
    }
  })

  if (!AFRAME.components['xbvr-equirect']) AFRAME.registerComponent('xbvr-equirect', {
    schema: {
      eye: { type: 'string', default: 'both' },
      mode: { type: 'string', default: 'half' },
      split: { type: 'string', default: 'horizontal' },
      src: { type: 'string', default: `#${VIDEO_ID}` }
    },

    init() {
      this.video = null as HTMLVideoElement | null
      this.resource = null as SharedVideoResource | null
      this.mesh = null as any
      const tryBuild = () => {
        const video = document.querySelector(this.data.src) as HTMLVideoElement | null
        if (video) {
          this.build(video)
          return true
        }
        return false
      }
      if (tryBuild()) return
      this.iv = setInterval(() => {
        if (tryBuild()) clearInterval(this.iv)
      }, 100)
      this.timeout = setTimeout(() => clearInterval(this.iv), 5000)
    },

    update(oldData: any) {
      if (!oldData || oldData.eye === undefined) return
      if (oldData.eye !== this.data.eye || oldData.mode !== this.data.mode || oldData.split !== this.data.split || oldData.src !== this.data.src) {
        this.teardown()
        const video = document.querySelector(this.data.src) as HTMLVideoElement | null
        if (video) this.build(video)
      }
    },

    remove() {
      this.teardown()
    },

    build(video: HTMLVideoElement) {
      const { eye, mode, split } = this.data
      this.video = video
      this.resource = acquireVideoResource(video, this.el.sceneEl)

      let geo
      const stereo = eye !== 'both'
      if (stereo) {
        geo = mode === 'half'
          ? new THREE.SphereGeometry(10, 64, 64, Math.PI / 2, Math.PI, 0, Math.PI)
          : new THREE.SphereGeometry(10, 64, 64)
        const uv = geo.attributes.uv
        const horizontal = split === 'horizontal'
        const offsetX = horizontal && eye === 'right' ? 0.5 : 0
        const offsetY = !horizontal && eye === 'left' ? 0.5 : 0
        for (let i = 0; i < uv.count; i++) {
          uv.setXY(i, uv.getX(i) * (horizontal ? 0.5 : 1) + offsetX, uv.getY(i) * (horizontal ? 1 : 0.5) + offsetY)
        }
        uv.needsUpdate = true
      } else {
        geo = mode === 'half'
          ? new THREE.SphereGeometry(10, 64, 64, -Math.PI, Math.PI)
          : new THREE.SphereGeometry(10, 64, 64)
      }

      const mesh = new THREE.Mesh(geo, this.resource.material)
      this.mesh = mesh
      mesh.frustumCulled = false
      if (stereo) mesh.rotation.y = Math.PI / 2
      mesh.layers.set(eye === 'right' ? 2 : eye === 'left' ? 1 : 0)
      this.el.setObject3D('mesh', mesh)
    },

    teardown() {
      if (this.iv) clearInterval(this.iv)
      if (this.timeout) clearTimeout(this.timeout)
      if (this.mesh) {
        this.el.removeObject3D('mesh')
        this.mesh.geometry.dispose()
        this.mesh = null
      }
      if (this.video && this.resource) releaseVideoResource(this.video, this.el.sceneEl, this.resource)
      this.resource = null
      this.video = null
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
 * Drag modes:
 * - Controller (laser-controls): full quaternion transfer — the rig gets the
 *   controller's world-space rotation delta, so yaw, pitch AND ROLL of the
 *   controller rotate the video (roll the controller left → video rolls
 *   left). Rotation pivots about the rig origin, which is anchored at the
 *   user's eye position (see placeDomeAtUser).
 * - Mouse (gaze cursor): ray-direction yaw/pitch deltas (a ray has no roll
 *   axis); pitch is clamped.
 *
 * mouseup/triggerup anywhere ends the drag (window-level listeners). A drag
 * that moved suppresses the following click; a genuine click on a dome emits
 * `domeclick` on the rig (the React side toggles the UI).
 */
function registerDragComponent(AFRAME: any) {
  if (AFRAME.components['xbvr-drag']) return
  const THREE = AFRAME.THREE

  AFRAME.registerComponent('xbvr-drag', {
    schema: {
      // Radians of movement before a press counts as a drag (not a click).
      threshold: { type: 'number', default: 0.03 },
      maxPitch: { type: 'number', default: 0.6 } // mouse path only
    },

    init() {
      this.drag = null as any
      this.suppressClick = false
      // scratch objects for the quaternion path (no per-tick allocation)
      this._q = new THREE.Quaternion()
      this._delta = new THREE.Quaternion()
      this._target = new THREE.Quaternion()

      const rayDir = (cursorEl: any): [number, number] | null => {
        const raycaster = cursorEl?.components?.raycaster?.raycaster
        const dir = raycaster?.ray?.direction
        if (!dir) return null
        return [Math.atan2(dir.x, dir.z), Math.asin(Math.max(-1, Math.min(1, dir.y)))]
      }
      this.rayDir = rayDir

      const startDrag = (e: any) => {
        if (this.drag) return
        const t = e.target
        if (!t || !t.classList || !t.classList.contains('dome')) return
        const cursorEl = e.detail?.cursorEl
        if (!cursorEl) return
        if (cursorEl.hasAttribute('laser-controls')) {
          // Controller: full-axis quaternion drag.
          this.drag = {
            cursorEl,
            quat: true,
            q0: cursorEl.object3D.getWorldQuaternion(new THREE.Quaternion()),
            r0: this.el.object3D.quaternion.clone(),
            moved: false
          }
        } else {
          // Mouse: ray-direction yaw/pitch.
          const yp = rayDir(cursorEl)
          if (!yp) return
          this.drag = {
            cursorEl,
            quat: false,
            startYaw: yp[0],
            startPitch: yp[1],
            startRotY: this.el.object3D.rotation.y,
            startRotX: this.el.object3D.rotation.x,
            moved: false
          }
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
      this.onDown = startDrag
      this.onTriggerDown = startDrag
      this.onControllerStart = (e: any) => {
        const cursorEl = e.detail?.cursorEl
        if (!cursorEl || this.drag) return
        this.drag = {
          cursorEl,
          quat: true,
          q0: cursorEl.object3D.getWorldQuaternion(new THREE.Quaternion()),
          r0: this.el.object3D.quaternion.clone(),
          moved: false
        }
      }
      this.onControllerEnd = () => {
        if (this.drag?.moved) this.suppressClick = true
        this.drag = null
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
      this.el.addEventListener('triggerdown', this.onTriggerDown)
      this.el.addEventListener('xbvr-controller-drag-start', this.onControllerStart)
      this.el.addEventListener('xbvr-controller-drag-end', this.onControllerEnd)
      this.el.addEventListener('click', this.onClick, true)
      // Recenter emits this so an in-progress (or stuck) drag can't override
      // the recenter on the next tick.
      this.onCancel = () => {
        this.drag = null
      }
      this.el.addEventListener('xbvr-drag-cancel', this.onCancel)
    },

    tick() {
      const d = this.drag
      if (!d) return
      if (d.quat) {
        // delta = q * q0⁻¹ (world-space controller rotation since grab)
        d.cursorEl.object3D.getWorldQuaternion(this._q)
        this._delta.copy(d.q0).invert().premultiply(this._q)
        const angle = 2 * Math.acos(Math.min(1, Math.abs(this._delta.w)))
        if (angle > this.data.threshold) d.moved = true
        // rig = delta * r0
        this.el.object3D.quaternion.copy(this._target.copy(this._delta).multiply(d.r0))
      } else {
        const yp = this.rayDir(d.cursorEl)
        if (!yp) return
        const dy = yp[0] - d.startYaw
        const dp = yp[1] - d.startPitch
        if (Math.abs(dy) + Math.abs(dp) > this.data.threshold) d.moved = true
        this.el.object3D.rotation.y = d.startRotY + dy
        this.el.object3D.rotation.x = Math.max(-this.data.maxPitch, Math.min(this.data.maxPitch, d.startRotX + dp))
      }
    },

    remove() {
      this.el.removeEventListener('mousedown', this.onDown)
      this.el.removeEventListener('triggerdown', this.onTriggerDown)
      this.el.removeEventListener('xbvr-controller-drag-start', this.onControllerStart)
      this.el.removeEventListener('xbvr-controller-drag-end', this.onControllerEnd)
      this.el.removeEventListener('click', this.onClick, true)
      this.el.removeEventListener('xbvr-drag-cancel', this.onCancel)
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

/*
 * xbvr-controller-visibility — model, laser, and endpoint cursor share one
 * visibility state. They are visible while the panel is open or any button is
 * held. tick() reapplies model visibility because Meta Touch controls may
 * restore it during controller-presence updates.
 */
function registerControllerVisibilityComponent(AFRAME: any) {
  if (AFRAME.components['xbvr-controller-visibility']) return
  AFRAME.registerComponent('xbvr-controller-visibility', {
    schema: { uiVisible: { type: 'boolean', default: true } },
    init() {
      this.pressed = new Set<number>()
      this.onDown = (e: any) => this.pressed.add(e.detail?.id ?? -1)
      this.onUp = (e: any) => this.pressed.delete(e.detail?.id ?? -1)
      this.el.addEventListener('buttondown', this.onDown)
      this.el.addEventListener('buttonup', this.onUp)
    },
    isVisible() {
      return this.data.uiVisible || this.pressed.size > 0
    },
    tick() {
      const visible = this.isVisible()
      const model = this.el.getObject3D('mesh')
      if (model) model.visible = visible
      const line = this.el.getObject3D('line')
      if (line) line.visible = visible
      const dot = this.el.getObject3D('xbvr-laser-dot')
      if (dot && !visible) dot.visible = false
    },
    remove() {
      this.el.removeEventListener('buttondown', this.onDown)
      this.el.removeEventListener('buttonup', this.onUp)
    }
  })
}

/*
 * xbvr-laser-dot — a high-contrast marker at the nearest ray intersection.
 * It is attached to the controller but positioned in controller-local space;
 * depth testing is disabled so the marker remains readable over UI planes.
 */
function registerLaserDotComponent(AFRAME: any) {
  if (AFRAME.components['xbvr-laser-dot']) return
  const THREE = AFRAME.THREE
  AFRAME.registerComponent('xbvr-laser-dot', {
    schema: { color: { type: 'color', default: '#ffffff' } },
    init() {
      this.localPoint = new THREE.Vector3()
      const material = new THREE.MeshBasicMaterial({
        color: this.data.color,
        depthTest: false,
        depthWrite: false,
        toneMapped: false
      })
      this.dot = new THREE.Mesh(new THREE.SphereGeometry(1, 12, 8), material)
      this.dot.visible = false
      this.dot.renderOrder = 10000
      this.el.setObject3D('xbvr-laser-dot', this.dot)
    },
    update() {
      this.dot?.material.color.set(this.data.color)
    },
    tick() {
      const visibility = this.el.components?.['xbvr-controller-visibility']
      if (visibility && !visibility.isVisible()) {
        this.dot.visible = false
        return
      }
      const rc = this.el.components?.raycaster
      const intersection = rc?.intersections?.[0]
      if (!intersection) {
        this.dot.visible = false
        return
      }
      this.localPoint.copy(intersection.point)
      this.el.object3D.worldToLocal(this.localPoint)
      this.dot.position.copy(this.localPoint)
      const radius = Math.max(0.012, Math.min(0.05, intersection.distance * 0.004))
      this.dot.scale.setScalar(radius)
      this.dot.visible = true
    },
    remove() {
      this.el.removeObject3D('xbvr-laser-dot')
      this.dot.geometry.dispose()
      this.dot.material.dispose()
    }
  })
}

/*
 * xbvr-seek-hover — controller raycasters don't emit DOM mousemove while
 * hovering. The target receives raycaster-intersected events; this component
 * tracks those raycasters and emits a fresh world intersection point every
 * A-Frame tick, plus an end event once no ray remains over the seekbar.
 */
function registerSeekHoverComponent(AFRAME: any) {
  if (AFRAME.components['xbvr-seek-hover']) return
  AFRAME.registerComponent('xbvr-seek-hover', {
    init() {
      this.rays = new Set<any>()
      this.wasHovering = false
      this.onIntersected = (e: any) => {
        if (e.detail?.el) this.rays.add(e.detail.el)
      }
      this.onCleared = (e: any) => {
        if (e.detail?.el) this.rays.delete(e.detail.el)
      }
      this.el.addEventListener('raycaster-intersected', this.onIntersected)
      this.el.addEventListener('raycaster-intersected-cleared', this.onCleared)
    },
    tick() {
      let nearest: any = null
      for (const rayEl of this.rays) {
        const hit = rayEl.components?.raycaster?.getIntersection(this.el)
        if (hit && (!nearest || hit.distance < nearest.distance)) nearest = hit
      }
      if (nearest) {
        this.wasHovering = true
        this.el.emit('xbvr-seek-hover', { point: nearest.point })
      } else if (this.wasHovering) {
        this.wasHovering = false
        this.el.emit('xbvr-seek-hover-end')
      }
    },
    remove() {
      this.el.removeEventListener('raycaster-intersected', this.onIntersected)
      this.el.removeEventListener('raycaster-intersected-cleared', this.onCleared)
    }
  })
}

/* XR application callback cadence, sampled from A-Frame's XR-driven tick loop. */
function registerPerformanceMonitorComponent(AFRAME: any) {
  if (AFRAME.components['xbvr-performance-monitor']) return
  AFRAME.registerComponent('xbvr-performance-monitor', {
    schema: { interval: { type: 'number', default: 4000 } },
    init() {
      this.startedAt = null as number | null
      this.deltas = [] as number[]
      this.excludedIntervals = 0
      this.continuous = true
      this.onFlush = (event: any) => this.flush(event.detail?.atOffsetMs ?? performance.now(), true)
      this.onReset = (event: any) => this.reset(event.detail?.atOffsetMs ?? performance.now())
      this.el.addEventListener('xbvr-performance-flush', this.onFlush)
      this.el.addEventListener('xbvr-performance-reset', this.onReset)
    },
    reset(atOffsetMs: number) {
      this.startedAt = atOffsetMs
      this.deltas.length = 0
      this.excludedIntervals = 0
      this.continuous = true
    },
    flush(atOffsetMs: number, partial: boolean) {
      if (this.startedAt === null || this.deltas.length === 0 || atOffsetMs <= this.startedAt) {
        this.reset(atOffsetMs)
        return
      }
      const sorted = this.deltas.slice().sort((a: number, b: number) => a - b)
      const sum = this.deltas.reduce((a: number, b: number) => a + b, 0)
      const elapsed = atOffsetMs - this.startedAt
      this.el.emit('xbvr-performance-sample', {
        windowStartOffsetMs: this.startedAt,
        windowEndOffsetMs: atOffsetMs,
        partial,
        callbackCount: this.deltas.length,
        elapsedMs: elapsed,
        callbackRateHz: (this.deltas.length * 1000) / elapsed,
        frameIntervalSumMs: sum,
        frameIntervalMeanMs: sum / this.deltas.length,
        frameIntervalP95Ms: nearestRankPercentile(sorted, 0.95),
        frameIntervalMaxMs: sorted[sorted.length - 1],
        excludedIntervalCount: this.excludedIntervals,
        continuous: this.continuous
      })
      this.reset(atOffsetMs)
    },
    tick(time: number, delta: number) {
      if (!this.el.is('vr-mode') && !this.el.is('ar-mode')) {
        this.startedAt = null
        this.deltas.length = 0
        this.excludedIntervals = 0
        this.continuous = true
        return
      }
      const now = performance.now()
      if (this.startedAt === null) {
        this.reset(now)
        return
      }
      if (delta > 0 && delta < 500) this.deltas.push(delta)
      else if (delta > 0) {
        this.excludedIntervals += 1
        this.continuous = false
      }
      if (now - this.startedAt >= this.data.interval) this.flush(now, false)
    },
    remove() {
      this.el.removeEventListener('xbvr-performance-flush', this.onFlush)
      this.el.removeEventListener('xbvr-performance-reset', this.onReset)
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
      // A-Frame's ESM distribution currently bundles a second Three core in
      // addition to its `three` import, which triggers Three's global-instance
      // guard when this lazy chunk evaluates. The UMD distribution owns one
      // internal Three instance and exposes it through AFRAME.THREE.
      //
      // Quest's injected immersive runtime can also leave only Three's
      // diagnostic revision marker in the page realm. There is no reusable
      // global THREE object in that case, so preserve neither the stale marker
      // nor its false "multiple instances" warning when A-Frame initializes.
      if (typeof window !== 'undefined' && (window as any).__THREE__ && !(globalThis as any).THREE) {
        delete (window as any).__THREE__
      }
      const mod: any = await import('xbvr-aframe-umd')
      const AFRAME = mod.default ?? mod
      if (!(globalThis as any).THREE) (globalThis as any).THREE = AFRAME.THREE
      const stereoMod: any = await import('aframe-stereo-component')
      const comps = stereoMod.default ?? stereoMod
      if (!AFRAME.components.stereo) AFRAME.registerComponent('stereo', comps.stereo_component)
      if (!AFRAME.components.stereocam) AFRAME.registerComponent('stereocam', comps.stereocam_component)
      registerVideoDomeComponents(AFRAME)
      registerDragComponent(AFRAME)
      registerHoverableComponent(AFRAME)
      registerRaycastAllLayersComponent(AFRAME)
      registerControllerVisibilityComponent(AFRAME)
      registerLaserDotComponent(AFRAME)
      registerSeekHoverComponent(AFRAME)
      registerPerformanceMonitorComponent(AFRAME)
      return AFRAME
    })()
  }
  return aframeReady
}

/*
 * Camera-relative placement (used on UI show and on recenter): puts `el`
 * LAYOUT.distance ahead of the camera, LAYOUT.drop below eye level, tilted up
 * toward the eyes, yaw-facing the user, and aligned to the headset's roll.
 * World-locked afterwards.
 *
 * Reads the camera's matrixWorld directly (no THREE import needed):
 * position = (e12,e13,e14), forward = -(e8,e9,e10). Works for the WebXR
 * pose-driven camera and the desktop look-controls camera alike.
 */
// In immersive mode the XR ArrayCamera is the authoritative headset pose.
// A-Frame's regular camera hierarchy is synchronized during rendering, but
// can differ for tilted poses at input-event time (yaw looked correct while
// pitch/roll did not). Outside XR, use the normal active camera.
function activePoseCamera(sceneEl: any): any {
  const xr = sceneEl?.renderer?.xr
  if (xr?.isPresenting) return xr.getCamera()
  return sceneEl?.camera
}

function activePoseMatrix(sceneEl: any): any | null {
  const cam = activePoseCamera(sceneEl)
  if (!cam) return null
  if (!sceneEl?.renderer?.xr?.isPresenting) cam.updateWorldMatrix(true, false)
  return cam.matrixWorld
}

export function placePanelAtCamera(panelEl: any, sceneEl: any) {
  if (!panelEl) return
  const matrix = activePoseMatrix(sceneEl)
  if (!matrix) return
  const e = matrix.elements
  const px = e[12]
  const py = e[13]
  const pz = e[14]
  let dx = -e[8]
  let dz = -e[10]
  const len = Math.hypot(dx, dz) || 1
  dx /= len
  dz /= len
  const yaw = Math.atan2(-dx, -dz)
  // YXZ isolates camera roll while preserving the panel's established
  // horizon-relative yaw and fixed readability tilt. Copying the full camera
  // quaternion would also make the panel follow head pitch.
  panelEl.object3D.rotation.setFromRotationMatrix(matrix, 'YXZ')
  const roll = panelEl.object3D.rotation.z
  panelEl.object3D.position.set(px + dx * LAYOUT.distance, py - LAYOUT.drop, pz + dz * LAYOUT.distance)
  panelEl.object3D.rotation.set((LAYOUT.tiltDeg * Math.PI) / 180, yaw, roll, 'YXZ')
}

/*
 * World-lock anchor for the video dome: moves the dome rig to the camera's
 * current position (x/y/z — EYE height, so the dome is centered on the eyes
 * and zoom/drag pivot about the view point; anchoring at floor level would
 * make rig scaling move the dome vertically instead of zooming). The rig is
 * left there afterwards — the camera then translates relative to a fixed
 * dome (lean forward = get closer to the video). Called on scene load, on
 * VR entry, and on recenter. Caveats: stereo pairing is only correct near
 * the dome center (inherent to 180° domes), and the approach effect is
 * stronger at higher zoom (smaller effective radius).
 */
export function recenterDomeAtUser(sceneEl: any, rigEl: any) {
  if (!rigEl) return
  const matrix = activePoseMatrix(sceneEl)
  if (!matrix) return
  // Decompose the authoritative pose matrix directly. This preserves the
  // complete headset orientation (especially large roll angles); rebuilding
  // a quaternion from a matrix-like wrapper could under-report roll on the XR
  // ArrayCamera. The dome's native forward is -Z, matching the camera.
  matrix.decompose(rigEl.object3D.position, rigEl.object3D.quaternion, rigEl.object3D.scale)
  // Zoom is a child translation, so the rig itself must stay unit scale.
  rigEl.object3D.scale.set(1, 1, 1)
}
