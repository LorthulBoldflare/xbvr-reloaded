import { useCallback, useEffect, useLayoutEffect, useRef, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { api } from '../../api/client'
import type { File, Scene } from '../../api/types'
import { patchSceneInCaches } from '../../api/sceneCache'
import { useSceneToggle } from '../SceneFlagButtons'
import { loadAFrame, placePanelAtCamera, cameraYaw, VIDEO_ID } from './aframe'
import { vrConfigFor, VrDome, PROJECTION_OPTIONS, FOV_MIN, FOV_MAX, ZOOM_MIN, ZOOM_MAX, ZOOM_STEP, type FisheyeConfig } from './dome'
import { vrTheme } from './theme'
import { ControlsPanel, type PanelActions, type PanelState } from './ControlsPanel'
import { resumeKey, loadResume, saveResume, shouldResume } from './resume'

/*
 * WebXRPlayer — embedded A-Frame WebXR view of a scene file.
 *
 * Structure: a <video> element (always mounted while VR mode is on, 1x1 and
 * near-transparent but rendered — three.js VideoTexture only receives frames
 * for elements that keep presenting to the compositor), the dome rig
 * (projection domes + drag rotation + zoom scale), and the world-locked
 * control panel (placed relative to the headset on show/recenter, then left
 * alone in 3D space). Scene metadata (cuepoints, rating, flags) is fetched
 * via the shared scene query; resume position lives in localStorage.
 *
 * A-Frame + components load lazily (separate Vite chunk) on first open.
 */
export function WebXRPlayer({
  file,
  sceneId,
  className = '',
  onTimeUpdate,
  onExitVRMode
}: {
  file: File | null
  sceneId?: string
  className?: string
  onTimeUpdate?: (t: number) => void
  onExitVRMode?: () => void
}) {
  const [ready, setReady] = useState(false)
  const [uiVisible, setUiVisible] = useState(true)
  const [playing, setPlaying] = useState(false)
  const [projOverride, setProjOverride] = useState<string | null>(null)
  const [fov, setFov] = useState<number | null>(null)
  const [zoom, setZoom] = useState(1)

  const videoRef = useRef<HTMLVideoElement>(null)
  const sceneRef = useRef<any>(null)
  const domeRigRef = useRef<any>(null)
  const panelRigRef = useRef<any>(null)
  const rightHandRef = useRef<any>(null)

  const queryClient = useQueryClient()

  // Scene metadata (cuepoints, rating, flags) via the shared scene query —
  // same key as the scene page, so caches stay consistent.
  const sceneQuery = useQuery({
    queryKey: ['scene', 'sid', sceneId],
    queryFn: () => api.get<Scene>(`/scene/${encodeURIComponent(sceneId!)}`),
    enabled: !!sceneId
  })
  const scene = sceneQuery.data ?? null

  const rate = useMutation({
    mutationFn: (rating: number) => api.post<Scene>(`/scene/rate/${scene!.id}`, { rating }),
    onSuccess: (updated) => {
      queryClient.setQueryData(['scene', 'sid', sceneId], updated)
      patchSceneInCaches(queryClient, updated.id, { star_rating: updated.star_rating })
    }
  })
  const toggle = useSceneToggle()

  // ---- playback actions ----------------------------------------------------
  const seekTo = useCallback((t: number) => {
    const v = videoRef.current
    if (!v) return
    const dur = isFinite(v.duration) && v.duration > 0 ? v.duration : Infinity
    v.currentTime = Math.max(0, Math.min(dur, t))
  }, [])
  const seekBy = useCallback((d: number) => {
    const v = videoRef.current
    if (v) seekTo(v.currentTime + d)
  }, [seekTo])
  const togglePlay = useCallback(() => {
    const v = videoRef.current
    if (!v) return
    if (v.paused) v.play().catch(() => {})
    else v.pause()
  }, [])
  const recenter = useCallback(() => {
    const yaw = cameraYaw(sceneRef.current)
    domeRigRef.current?.object3D.rotation.set(0, yaw, 0)
    placePanelAtCamera(panelRigRef.current, sceneRef.current)
  }, [])
  const exit = useCallback(() => {
    const s = sceneRef.current
    try {
      if (s?.is?.('vr-mode')) s.exitVR()
      else onExitVRMode?.()
    } catch {
      onExitVRMode?.()
    }
  }, [onExitVRMode])

  // ---- A-Frame loading -----------------------------------------------------
  useEffect(() => {
    let cancelled = false
    loadAFrame().then(() => {
      if (!cancelled) setReady(true)
    })
    return () => {
      cancelled = true
    }
  }, [])

  // ---- video element wiring -------------------------------------------------
  // Reload on file change (the src attribute itself is bound in JSX; same URL
  // as the flat player).
  useEffect(() => {
    videoRef.current?.load()
  }, [file?.id])

  // Time updates for the cuepoint editor's "current time" button.
  useEffect(() => {
    const v = videoRef.current
    if (!v || !onTimeUpdate) return
    const cb = () => onTimeUpdate(v.currentTime)
    v.addEventListener('timeupdate', cb)
    return () => v.removeEventListener('timeupdate', cb)
  }, [onTimeUpdate])

  // Playing state for the panel's play/pause icon.
  useEffect(() => {
    const v = videoRef.current
    if (!v) return
    const onPlay = () => setPlaying(true)
    const onPause = () => setPlaying(false)
    v.addEventListener('play', onPlay)
    v.addEventListener('pause', onPause)
    return () => {
      v.removeEventListener('play', onPlay)
      v.removeEventListener('pause', onPause)
    }
  }, [])

  // Resume position: restore once metadata is known; save while playing,
  // on pause, and on unmount.
  const rk = resumeKey(sceneId, file?.id ?? 0)
  useEffect(() => {
    const v = videoRef.current
    if (!v) return
    const onMeta = () => {
      const e = loadResume(rk)
      if (shouldResume(e, v.duration)) v.currentTime = e.position
    }
    let lastSave = 0
    const onTime = () => {
      const now = Date.now()
      if (now - lastSave > 5000) {
        lastSave = now
        saveResume(rk, v.currentTime, v.duration)
      }
    }
    const onPauseSave = () => saveResume(rk, v.currentTime, v.duration)
    v.addEventListener('loadedmetadata', onMeta)
    v.addEventListener('timeupdate', onTime)
    v.addEventListener('pause', onPauseSave)
    return () => {
      v.removeEventListener('loadedmetadata', onMeta)
      v.removeEventListener('timeupdate', onTime)
      v.removeEventListener('pause', onPauseSave)
      saveResume(rk, v.currentTime, v.duration)
    }
  }, [rk])

  // Autoplay when entering VR: A-Frame's goggles-button click is a user
  // gesture, so unmuted playback is allowed in its call chain.
  useEffect(() => {
    if (!ready) return
    const scene = sceneRef.current
    const v = videoRef.current
    if (!scene || !v) return
    const onEnter = () => v.play().catch(() => {})
    scene.addEventListener('enter-vr', onEnter)
    return () => scene.removeEventListener('enter-vr', onEnter)
  }, [ready])

  // Dome click toggles the panel (drags are swallowed inside xbvr-drag).
  useEffect(() => {
    if (!ready) return
    const rig = domeRigRef.current
    if (!rig) return
    const h = () => setUiVisible((v) => !v)
    rig.addEventListener('domeclick', h)
    return () => rig.removeEventListener('domeclick', h)
  }, [ready])

  // Right controller stick: left/right = seek ∓/±10s (cooldown repeats).
  useEffect(() => {
    if (!ready) return
    const el = rightHandRef.current
    if (!el) return
    let last = 0
    const onMove = (e: any) => {
      const x = e.detail?.x ?? 0
      const now = performance.now()
      if (Math.abs(x) > 0.6 && now - last > 300) {
        last = now
        seekBy(x > 0 ? 10 : -10)
      }
    }
    el.addEventListener('thumbstickmoved', onMove)
    return () => el.removeEventListener('thumbstickmoved', onMove)
  }, [ready, seekBy])

  // Panel placement: in front of the current view whenever it is shown, and
  // once when the scene becomes ready. World-locked afterwards. The camera
  // exists only after the scene has loaded, so retry on 'loaded' if needed.
  useLayoutEffect(() => {
    if (!ready || !uiVisible) return
    const scene = sceneRef.current
    if (!scene) return
    const place = () => placePanelAtCamera(panelRigRef.current, scene)
    if (scene.camera) {
      place()
      return
    }
    scene.addEventListener('loaded', place, { once: true })
    return () => scene.removeEventListener('loaded', place)
  }, [ready, uiVisible])

  // Quest right controller: A shows the UI, B hides it (complements the
  // click-to-toggle path; A/B button events only exist while presenting).
  useEffect(() => {
    if (!ready) return
    const el = rightHandRef.current
    if (!el) return
    const show = () => setUiVisible(true)
    const hide = () => setUiVisible(false)
    el.addEventListener('abuttondown', show)
    el.addEventListener('bbuttondown', hide)
    return () => {
      el.removeEventListener('abuttondown', show)
      el.removeEventListener('bbuttondown', hide)
    }
  }, [ready])

  // Cleanup on unmount: pause + save position + exit any active session.
  // Deliberately does NOT dispose the renderer (React 18 StrictMode keeps the
  // scene element alive across the dev double-mount; detached canvases are
  // reclaimed by GC).
  useEffect(
    () => () => {
      const v = videoRef.current
      if (v) {
        saveResume(rk, v.currentTime, v.duration)
        v.pause()
      }
      try {
        sceneRef.current?.exitVR?.()
      } catch {
        // best-effort
      }
    },
    // eslint-disable-next-line react-hooks/exhaustive-deps
    []
  )

  if (!file) return null

  const theme = vrTheme()

  // Effective projection config (manual override wins over the file's).
  const cfg = vrConfigFor(projOverride ?? (file.projection || '180_sbs'))
  const effectiveFov = cfg.kind === 'fisheye' ? (fov ?? cfg.fov) : undefined
  // Remount domes on structural changes (stereo split/mode happen in init());
  // fov is excluded — xbvr-fisheye rebuilds on update().
  const cfgKey = JSON.stringify({ k: cfg.kind, ...(cfg.kind === 'equirect' ? { m: cfg.mode, s: cfg.split, st: cfg.stereo } : { f: cfg.fov }) })

  const projectionLabel =
    projOverride === null
      ? `auto · ${file.projection || '180_sbs'}`
      : (PROJECTION_OPTIONS.find((o) => o.value === projOverride)?.label ?? projOverride)

  const panelState: PanelState = {
    playing,
    projOverride,
    projectionLabel,
    isFisheye: cfg.kind === 'fisheye',
    fov: cfg.kind === 'fisheye' ? (effectiveFov ?? (cfg as FisheyeConfig).fov) : 0,
    zoom
  }
  const panelActions: PanelActions = {
    togglePlay,
    seekBy,
    seekTo,
    recenter,
    exit,
    rate: (n) => scene && rate.mutate(n),
    toggleFlag: (list) => scene && toggle.mutate({ scene, list }),
    setProjection: (v) => setProjOverride(v),
    fovBy: (d) => {
      if (cfg.kind !== 'fisheye') return
      setFov((f) => Math.min(FOV_MAX, Math.max(FOV_MIN, (f ?? (cfg as FisheyeConfig).fov) + d)))
    },
    zoomBy: (d) => setZoom((z) => Math.min(ZOOM_MAX, Math.max(ZOOM_MIN, Math.round((z + d * ZOOM_STEP) * 10) / 10)))
  }

  const raycaster = `objects: .interactive, .dome; far: 30`
  const laserRaycaster = `objects: .interactive, .dome; far: 30; showLine: true; lineColor: ${theme.accent}; lineOpacity: 0.5`

  return (
    <div className={`relative aspect-video w-full overflow-hidden rounded-xl bg-black ${className}`}>
      {/* Mounted unconditionally while VR mode is on: the dome materials
          reference this element by id, and A-Frame resolves that selector
          once at entity init — it must exist before the scene mounts.
          Never display:none (VideoTexture needs presented frames). */}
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
            {/* invisible gaze cursor: keeps the desktop mouse-click raycast
                plumbing without rendering an aiming ring */}
            <a-cursor visible="false" raycaster={raycaster} xbvr-raycast-all-layers />
          </a-camera>
          <a-entity ref={rightHandRef} laser-controls="hand: right" raycaster={laserRaycaster} xbvr-raycast-all-layers />
          <a-entity laser-controls="hand: left" raycaster={laserRaycaster} xbvr-raycast-all-layers />
          {/* dome rig: rotation = drag/recenter, scale = zoom */}
          <a-entity ref={domeRigRef} xbvr-drag scale={`${zoom} ${zoom} ${zoom}`}>
            <a-entity key={cfgKey}>
              <VrDome cfg={cfg} fov={effectiveFov} />
            </a-entity>
          </a-entity>
          {/* control panel: world-locked, placed on show/recenter */}
          <a-entity ref={panelRigRef}>
            {uiVisible && <ControlsPanel video={videoRef} scene={scene} duration={file.duration || 0} state={panelState} actions={panelActions} theme={theme} />}
          </a-entity>
        </a-scene>
      )}
    </div>
  )
}
