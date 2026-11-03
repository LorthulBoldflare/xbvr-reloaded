import { useCallback, useEffect, useLayoutEffect, useRef, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { api } from '../../api/client'
import type { File, Scene } from '../../api/types'
import { patchSceneInCaches } from '../../api/sceneCache'
import { useSceneToggle } from '../SceneFlagButtons'
import { GogglesIcon } from '../icons'
import { adoptXRSession, applyVideoAnisotropy, applyVideoMipmap, applyVideoOpacity, applyVideoSharpen, disposeSceneVideoResources, loadAFrame, placePanelAtCamera, recenterDomeAtUser, VIDEO_ID } from './aframe'
import { requestImmersiveSession, type ImmersiveMode } from './capability'
import { vrConfigFor, VrDome, PROJECTION_OPTIONS, FOV_MIN, FOV_MAX, ZOOM_MIN, ZOOM_MAX, ZOOM_STEP, type FisheyeConfig } from './dome'
import { roundedRectSrc, vrTheme } from './theme'
import { LAYOUT } from './layout'
import { ControlsPanel, type PanelActions, type PanelState } from './ControlsPanel'
import { resumeKey, loadResume, saveResume, shouldResume } from './resume'
import { mediaIdentity, releaseXRLaunch, reserveXRLaunch, updateXRLaunch, VRPlayerEventSource, type VRSettingsSnapshot } from './events'
import { PlaybackTraceController } from './trace'
import {
  EMPTY_DIAGNOSTICS,
  loadAnisotropyPreference,
  loadAROpacityPreference,
  loadFoveationPreference,
  loadMipmapPreference,
  loadMsaaPreference,
  loadRenderScalePreference,
  loadRefreshPreference,
  loadSharpenScalePreference,
  normalizeRates,
  ratePerSecond,
  rateBelow,
  saveAnisotropyPreference,
  saveAROpacityPreference,
  saveFoveationPreference,
  saveMipmapPreference,
  saveMsaaPreference,
  saveRenderScalePreference,
  saveRefreshPreference,
  saveSharpenScalePreference,
  unhealthyReason,
  type PerformanceDiagnostics,
  type AROpacity,
  type RenderScale,
  type SharpenScale,
  type RefreshPreference,
  type VideoPerformanceSample,
  type XRPerformanceSample
} from './performance'

/*
 * WebXRPlayer — embedded A-Frame WebXR view of a scene file.
 *
 * Structure: a <video> element (always mounted while VR mode is on, 1x1 and
 * near-transparent but rendered — three.js VideoTexture only receives frames
 * for elements that keep presenting to the compositor), the dome rig
 * (projection domes + drag rotation + zoom dolly), and the world-locked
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
  immersiveMode,
  autoEnter = false,
  unmountOnSessionExit = false,
  sessionPromise,
  launchToken,
  onSessionAdopted,
  onTimeUpdate,
  onExitVRMode
}: {
  file: File | null
  sceneId?: string
  className?: string
  immersiveMode: ImmersiveMode
  autoEnter?: boolean
  unmountOnSessionExit?: boolean
  sessionPromise?: Promise<any>
  launchToken?: string
  onSessionAdopted?: () => void
  onTimeUpdate?: (t: number) => void
  onExitVRMode?: () => void
}) {
  const [ready, setReady] = useState(false)
  const [uiVisible, setUiVisible] = useState(true)
  const [playing, setPlaying] = useState(false)
  const [projOverride, setProjOverride] = useState<string | null>(null)
  const [fov, setFov] = useState<number | null>(null)
  // Zoom as virtual dolly in meters (domes translate toward the viewer —
  // scaling an eye-centered dome is visually a no-op, only its height
  // shifted). See the rig markup below.
  const [zoomDist, setZoomDist] = useState(0)
  const [recenterCountdown, setRecenterCountdown] = useState<number | null>(null)
  const [msaaEnabled, setMsaaEnabled] = useState(loadMsaaPreference)
  const [foveationEnabled, setFoveationEnabled] = useState(loadFoveationPreference)
  const [anisotropyEnabled, setAnisotropyEnabled] = useState(loadAnisotropyPreference)
  const [mipmapEnabled, setMipmapEnabled] = useState(loadMipmapPreference)
  const [presenting, setPresenting] = useState(false)
  const [isARMode, setIsARMode] = useState(false)
  const [transparencyEnabled, setTransparencyEnabled] = useState(false)
  const [arOpacity, setAROpacityState] = useState(loadAROpacityPreference)
  const [renderScale, setRenderScaleState] = useState(loadRenderScalePreference)
  const [sharpenScale, setSharpenScaleState] = useState(loadSharpenScalePreference)
  const [perfDiagnostics, setPerformance] = useState<PerformanceDiagnostics>(() => ({
    ...EMPTY_DIAGNOSTICS,
    preference: loadRefreshPreference(),
    sourceFps: file?.video_avgfps_val ?? 0,
    codec: file?.video_codec_name ?? '',
    msaa: msaaEnabled,
    anisotropy: anisotropyEnabled,
    mipmap: mipmapEnabled,
    renderScale,
    sharpenScale
  }))

  const videoRef = useRef<HTMLVideoElement>(null)
  const eventSourceRef = useRef<VRPlayerEventSource | null>(null)
  if (!eventSourceRef.current) eventSourceRef.current = new VRPlayerEventSource()
  const eventSource = eventSourceRef.current
  const traceControllerRef = useRef<PlaybackTraceController | null>(null)
  const sceneRef = useRef<any>(null)
  const domeRigRef = useRef<any>(null)
  const panelRigRef = useRef<any>(null)
  const rightHandRef = useRef<any>(null)
  const leftHandRef = useRef<any>(null)
  const cursorRef = useRef<any>(null)
  const autoEnterRequestedRef = useRef(false)
  const enteredSessionRef = useRef(false)
  const teardownPromiseRef = useRef<Promise<void> | null>(null)
  const recenterTimerRef = useRef<ReturnType<typeof setInterval> | null>(null)
  const performanceRef = useRef(perfDiagnostics)
  performanceRef.current = perfDiagnostics
  const videoWindowRef = useRef({
    qualityTotal: 0,
    qualityDropped: 0,
    callbackCount: 0,
    presentedBaseline: null as number | null,
    presentedLatest: null as number | null,
    coalescedCallbacks: 0,
    processingTotalMs: 0,
    processingCount: 0,
    startedAt: performance.now()
  })
  const lastPresentedFramesRef = useRef<number | null>(null)
  const performanceSampleSequenceRef = useRef(0)
  const unhealthyWindowsRef = useRef(0)
  const settleUntilRef = useRef(0)
  const appliedRenderScaleRef = useRef(renderScale)
  const settingsRef = useRef<VRSettingsSnapshot | null>(null)
  const presentingRef = useRef(false)
  const sessionEndedRef = useRef(false)
  const activeLaunchTokenRef = useRef<string | null>(launchToken ?? null)
  const previousMediaTimeRef = useRef(0)
  const seekingRef = useRef(false)
  const playbackKey = `${sceneId ?? ''}:${file?.id ?? 0}`
  const playbackRef = useRef({ key: playbackKey, id: crypto.randomUUID() })
  if (playbackRef.current.key !== playbackKey) playbackRef.current = { key: playbackKey, id: crypto.randomUUID() }
  const onExitVRModeRef = useRef(onExitVRMode)
  onExitVRModeRef.current = onExitVRMode

  const queryClient = useQueryClient()

  const resetVideoPerformanceWindow = useCallback((atOffsetMs: number) => {
    const quality = videoRef.current?.getVideoPlaybackQuality?.()
    videoWindowRef.current = {
      qualityTotal: quality?.totalVideoFrames ?? 0,
      qualityDropped: quality?.droppedVideoFrames ?? 0,
      callbackCount: 0,
      presentedBaseline: lastPresentedFramesRef.current,
      presentedLatest: lastPresentedFramesRef.current,
      coalescedCallbacks: 0,
      processingTotalMs: 0,
      processingCount: 0,
      startedAt: atOffsetMs
    }
  }, [])

  const flushPerformanceWindow = useCallback((atOffsetMs = performance.now()) => {
    // The sample handler resets the video window with the sample's own end
    // offset. Only reset here when no sample was emitted (no XR ticks yet, or
    // the scene is not mounted), so boundary flushes do not call
    // getVideoPlaybackQuality() and allocate twice.
    const before = performanceSampleSequenceRef.current
    sceneRef.current?.emit('xbvr-performance-flush', { atOffsetMs })
    if (performanceSampleSequenceRef.current === before) resetVideoPerformanceWindow(atOffsetMs)
    return atOffsetMs
  }, [resetVideoPerformanceWindow])

  const emitBoundary = useCallback(<T extends Parameters<VRPlayerEventSource['emit']>[0]>(type: T, data: any) => {
    const at = flushPerformanceWindow()
    eventSource.emit(type, data, at)
  }, [eventSource, flushPerformanceWindow])

  // Scene metadata (cuepoints, rating, flags) via the shared scene query —
  // same key as the scene page, so caches stay consistent.
  const sceneQuery = useQuery({
    queryKey: ['scene', 'sid', sceneId],
    queryFn: () => api.get<Scene>(`/scene/${encodeURIComponent(sceneId!)}`),
    enabled: !!sceneId
  })
  const scene = sceneQuery.data ?? null
  const currentMediaRef = useRef(file && mediaIdentity(file, scene, sceneId))
  currentMediaRef.current = file ? mediaIdentity(file, scene, sceneId) : null
  activeLaunchTokenRef.current = launchToken ?? activeLaunchTokenRef.current

  useEffect(() => {
    eventSource.mount()
    traceControllerRef.current = new PlaybackTraceController(eventSource, flushPerformanceWindow)
    const onVisibility = () => {
      const at = flushPerformanceWindow()
      eventSource.emit('document_visibility_changed', { visibility: document.visibilityState }, at)
    }
    const onPageHide = (event: PageTransitionEvent) => {
      const at = flushPerformanceWindow()
      eventSource.emit('page_hidden', { persisted: event.persisted }, at)
    }
    document.addEventListener('visibilitychange', onVisibility)
    window.addEventListener('pagehide', onPageHide)
    return () => {
      document.removeEventListener('visibilitychange', onVisibility)
      window.removeEventListener('pagehide', onPageHide)
      const at = flushPerformanceWindow()
      eventSource.emit('player_disposed', { reason: 'unmount' }, at)
      traceControllerRef.current?.dispose()
      traceControllerRef.current = null
      eventSource.dispose('unmount')
      releaseXRLaunch(activeLaunchTokenRef.current)
    }
  }, [eventSource, flushPerformanceWindow])

  const rate = useMutation({
    mutationFn: (rating: number) => api.post<Scene>(`/scene/rate/${scene!.id}`, { rating }),
    onSuccess: (updated) => {
      queryClient.setQueryData(['scene', 'sid', sceneId], updated)
      patchSceneInCaches(queryClient, updated.id, { star_rating: updated.star_rating })
    }
  })
  const toggle = useSceneToggle()

  const requestRefreshRate = useCallback(async (session: any, rate: number, reason = '') => {
    if (!session?.updateTargetFrameRate) return false
    try {
      await session.updateTargetFrameRate(rate)
      settleUntilRef.current = performance.now() + 5000
      unhealthyWindowsRef.current = 0
      setPerformance((p) => ({ ...p, requestedRate: rate, activeRate: session.frameRate ?? null, lastReason: reason || p.lastReason }))
      return true
    } catch {
      return false
    }
  }, [])

  const setRefreshPreference = useCallback((pref: RefreshPreference) => {
    saveRefreshPreference(pref)
    setPerformance((p) => ({ ...p, preference: pref, lastReason: pref === 'auto' ? '' : 'manual override' }))
    const session = sceneRef.current?.xrSession
    if (!session) return
    const rates = performanceRef.current.supportedRates
    const rate = pref === 'auto' ? rates[0] : rates.find((r) => Math.abs(r - pref) < 0.5)
    if (rate) void requestRefreshRate(session, rate, pref === 'auto' ? '' : 'manual override')
    queueMicrotask(() => settingsRef.current && emitBoundary('settings_effective', { settings: settingsRef.current, reason: 'refresh-rate' }))
  }, [emitBoundary, requestRefreshRate])

  const toggleMsaa = useCallback(() => {
    setMsaaEnabled((enabled) => {
      saveMsaaPreference(!enabled)
      return !enabled
    })
    queueMicrotask(() => settingsRef.current && eventSource.emit('settings_effective', { settings: settingsRef.current, reason: 'msaa-next-session' }))
  }, [eventSource])

  const toggleFoveation = useCallback(() => {
    setFoveationEnabled((enabled) => {
      const next = !enabled
      saveFoveationPreference(next)
      const xr = sceneRef.current?.renderer?.xr
      xr?.setFoveation?.(next ? 1 : 0)
      setPerformance((p) => ({ ...p, foveation: xr?.getFoveation?.() ?? (next ? 1 : 0) }))
      queueMicrotask(() => settingsRef.current && emitBoundary('settings_effective', { settings: settingsRef.current, reason: 'foveation' }))
      return next
    })
  }, [emitBoundary])

  const toggleAnisotropy = useCallback(() => {
    setAnisotropyEnabled((enabled) => {
      const next = !enabled
      saveAnisotropyPreference(next)
      applyVideoAnisotropy(sceneRef.current, next)
      setPerformance((p) => ({ ...p, anisotropy: next }))
      queueMicrotask(() => settingsRef.current && emitBoundary('settings_effective', { settings: settingsRef.current, reason: 'anisotropy' }))
      return next
    })
  }, [emitBoundary])

  const toggleMipmap = useCallback(() => {
    setMipmapEnabled((enabled) => {
      const next = !enabled
      saveMipmapPreference(next)
      applyVideoMipmap(sceneRef.current, next)
      setPerformance((p) => ({ ...p, mipmap: next }))
      queueMicrotask(() => settingsRef.current && emitBoundary('settings_effective', { settings: settingsRef.current, reason: 'mipmap' }))
      return next
    })
  }, [emitBoundary])

  const setRenderScale = useCallback((scale: RenderScale) => {
    saveRenderScalePreference(scale)
    setRenderScaleState(scale)
    const xr = sceneRef.current?.renderer?.xr
    if (!xr?.isPresenting) {
      xr?.setFramebufferScaleFactor?.(scale)
      appliedRenderScaleRef.current = scale
      setPerformance((p) => ({ ...p, renderScale: scale }))
    }
    queueMicrotask(() => settingsRef.current && eventSource.emit('settings_effective', { settings: settingsRef.current, reason: 'render-scale' }))
  }, [eventSource])

  const setSharpenScale = useCallback((scale: SharpenScale) => {
    saveSharpenScalePreference(scale)
    setSharpenScaleState(scale)
    applyVideoSharpen(sceneRef.current, scale)
    setPerformance((p) => ({ ...p, sharpenScale: scale }))
    queueMicrotask(() => settingsRef.current && emitBoundary('settings_effective', { settings: settingsRef.current, reason: 'sharpening' }))
  }, [emitBoundary])

  const toggleTransparency = useCallback(() => {
    setTransparencyEnabled((enabled) => {
      const next = !enabled
      applyVideoOpacity(sceneRef.current, next ? arOpacity : 1)
      return next
    })
    queueMicrotask(() => settingsRef.current && emitBoundary('settings_effective', { settings: settingsRef.current, reason: 'ar-transparency' }))
  }, [arOpacity, emitBoundary])

  const setAROpacity = useCallback((opacity: AROpacity) => {
    saveAROpacityPreference(opacity)
    setAROpacityState(opacity)
    if (transparencyEnabled) applyVideoOpacity(sceneRef.current, opacity)
    queueMicrotask(() => settingsRef.current && emitBoundary('settings_effective', { settings: settingsRef.current, reason: 'ar-opacity' }))
  }, [emitBoundary, transparencyEnabled])

  const finiteOrZero = (value: number) => Number.isFinite(value) ? value : 0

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
  const scrubStarted = useCallback(() => {
    const v = videoRef.current
    if (v) eventSource.emit('scrub_started', { mediaTime: v.currentTime })
  }, [eventSource])
  const scrubCommitted = useCallback(() => {
    const v = videoRef.current
    if (v) eventSource.emit('scrub_committed', { mediaTime: v.currentTime })
  }, [eventSource])
  const togglePlay = useCallback(() => {
    const v = videoRef.current
    if (!v) return
    if (v.paused) {
      eventSource.emit('play_requested', { mediaTime: v.currentTime })
      const generation = eventSource.mediaGeneration
      v.play().catch((error) => {
        if (generation === eventSource.mediaGeneration) eventSource.emit('play_request_failed', { mediaTime: v.currentTime, error: String(error) })
      })
    }
    else v.pause()
  }, [eventSource])
  const performRecenter = useCallback(() => {
    // Cancel any in-progress/stuck drag first — its tick() would overwrite
    // the recenter on the next frame.
    domeRigRef.current?.emit('xbvr-drag-cancel')
    // Re-anchor the dome to the headset's full position + orientation
    // (yaw/pitch/roll). This aligns the video's horizon and center with the
    // headset at the instant of recentering; both are world-locked afterwards.
    recenterDomeAtUser(sceneRef.current, domeRigRef.current)
    placePanelAtCamera(panelRigRef.current, sceneRef.current)
    eventSource.emit('recentered', {})
  }, [eventSource])
  const recenter = useCallback(() => {
    if (recenterTimerRef.current) return
    let remaining = 3
    setRecenterCountdown(remaining)
    recenterTimerRef.current = setInterval(() => {
      remaining -= 1
      if (remaining > 0) {
        setRecenterCountdown(remaining)
        return
      }
      if (recenterTimerRef.current) clearInterval(recenterTimerRef.current)
      recenterTimerRef.current = null
      setRecenterCountdown(null)
      performRecenter()
    }, 1000)
  }, [performRecenter])
  const exit = useCallback(() => {
    const s = sceneRef.current
    try {
      eventSource.emit('xr_end_requested', {})
      updateXRLaunch(activeLaunchTokenRef.current, 'closing')
      if (sessionPromise && s?.xrSession) s.xrSession.end().catch(() => {})
      else if (s?.is?.('vr-mode') || s?.is?.('ar-mode')) s.exitVR()
      else onExitVRModeRef.current?.()
    } catch {
      onExitVRModeRef.current?.()
    }
  }, [eventSource, sessionPromise])

  useEffect(() => {
    window.addEventListener('xbvr-exit-xr', exit)
    return () => window.removeEventListener('xbvr-exit-xr', exit)
  }, [exit])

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

  // Framebuffer scale is consumed when three.js creates the XR projection
  // layer, so apply it before the session starts. A pending in-session choice
  // is applied on exit for the next entry.
  useEffect(() => {
    if (!ready) return
    const scene = sceneRef.current
    if (!scene) return
    const apply = () => {
      const xr = scene.renderer?.xr
      if (!xr || xr.isPresenting) return
      xr.setFramebufferScaleFactor?.(renderScale)
      appliedRenderScaleRef.current = renderScale
      setPerformance((p) => ({ ...p, renderScale }))
    }
    if (scene.hasLoaded) apply()
    else scene.addEventListener('renderstart', apply, { once: true })
    return () => scene.removeEventListener('renderstart', apply)
  }, [ready, renderScale])

  useEffect(() => {
    if (!ready || !autoEnter || !sessionPromise) return
    const scene = sceneRef.current
    if (!scene) return
    let cancelled = false
    const enter = async (requestedSession: Promise<any>) => {
      if (autoEnterRequestedRef.current) return
      autoEnterRequestedRef.current = true
      let session: any = null
      try {
        eventSource.emit('xr_request_started', { mode: immersiveMode })
        session = await requestedSession
        eventSource.emit('xr_request_granted', { mode: immersiveMode })
        if (cancelled || !scene.isConnected) {
          await session.end().catch(() => {})
          return
        }
        if (!updateXRLaunch(activeLaunchTokenRef.current, 'adopting', eventSource.playerId)) {
          await session.end().catch(() => {})
          return
        }
        eventSource.emit('xr_adoption_started', { mode: immersiveMode })
        onSessionAdopted?.()
        await adoptXRSession(scene, session, immersiveMode)
      } catch (error) {
        eventSource.emit('xr_request_failed', { mode: immersiveMode, error: String(error) })
        if (session) await session.end().catch(() => {})
        autoEnterRequestedRef.current = false
        if (!cancelled && autoEnter) onExitVRModeRef.current?.()
      }
    }
    const enterRequestedSession = () => void enter(sessionPromise)
    if (scene.hasLoaded && scene.renderer) enterRequestedSession()
    else scene.addEventListener('renderstart', enterRequestedSession, { once: true })
    return () => {
      cancelled = true
      scene.removeEventListener('renderstart', enterRequestedSession)
    }
  }, [ready, autoEnter, eventSource, immersiveMode, sessionPromise, onSessionAdopted])

  const enterImmersive = useCallback(() => {
    const scene = sceneRef.current
    if (!scene?.renderer || autoEnterRequestedRef.current) return
    const token = reserveXRLaunch(eventSource.playerId)
    if (!token) return
    activeLaunchTokenRef.current = token
    autoEnterRequestedRef.current = true
    eventSource.emit('xr_request_started', { mode: immersiveMode })
    let session: any = null
    void requestImmersiveSession(immersiveMode)
      .then(async (requestedSession) => {
        session = requestedSession
        eventSource.emit('xr_request_granted', { mode: immersiveMode })
        if (!scene.isConnected) {
          await session.end().catch(() => {})
          return
        }
        if (!updateXRLaunch(token, 'adopting', eventSource.playerId)) {
          await session.end().catch(() => {})
          return
        }
        eventSource.emit('xr_adoption_started', { mode: immersiveMode })
        await adoptXRSession(scene, session, immersiveMode)
      })
      .catch(async (error) => {
        eventSource.emit('xr_request_failed', { mode: immersiveMode, error: String(error) })
        if (session) await session.end().catch(() => {})
        autoEnterRequestedRef.current = false
        releaseXRLaunch(token)
      })
  }, [eventSource, immersiveMode])

  // ---- video element wiring -------------------------------------------------
  // Reload on file change (the src attribute itself is bound in JSX; same URL
  // as the flat player).
  useEffect(() => {
    if (file) {
      flushPerformanceWindow()
      eventSource.nextMediaGeneration()
      eventSource.emit('media_changed', { media: mediaIdentity(file, scene, sceneId), playbackId: playbackRef.current.id })
      lastPresentedFramesRef.current = null
      resetVideoPerformanceWindow(performance.now())
    }
    videoRef.current?.load()
  }, [eventSource, file?.id, flushPerformanceWindow, resetVideoPerformanceWindow, sceneId])

  useEffect(() => {
    const v = videoRef.current
    if (!v) return
    let lastProgress = 0
    const mediaTime = () => Number.isFinite(v.currentTime) ? Math.max(0, v.currentTime) : 0
    const bufferedEnd = () => {
      for (let i = 0; i < v.buffered.length; i++) {
        if (v.buffered.start(i) <= v.currentTime && v.buffered.end(i) >= v.currentTime) return v.buffered.end(i)
      }
      return mediaTime()
    }
    const handlers: Record<string, EventListener> = {
      loadstart: () => eventSource.emit('media_load_started', { mediaTime: mediaTime() }),
      loadedmetadata: () => eventSource.emit('media_metadata_loaded', { mediaTime: mediaTime(), duration: finiteOrZero(v.duration), width: v.videoWidth, height: v.videoHeight }),
      playing: () => emitBoundary('playback_playing', { mediaTime: mediaTime() }),
      pause: () => emitBoundary('playback_paused', { mediaTime: mediaTime() }),
      waiting: () => emitBoundary('playback_waiting', { mediaTime: mediaTime() }),
      stalled: () => eventSource.emit('playback_stalled', { mediaTime: mediaTime() }),
      seeking: () => { seekingRef.current = true; emitBoundary('playback_seeking', { mediaTime: mediaTime() }) },
      seeked: () => { seekingRef.current = false; eventSource.emit('playback_seeked', { mediaTime: mediaTime() }) },
      ended: () => emitBoundary('playback_ended', { mediaTime: mediaTime() }),
      error: () => emitBoundary('playback_error', { mediaTime: mediaTime(), code: v.error?.code ?? null }),
      ratechange: () => eventSource.emit('playback_rate_changed', { mediaTime: mediaTime(), rate: v.playbackRate }),
      progress: () => {
        const now = performance.now()
        if (now - lastProgress < 1000) return
        lastProgress = now
        const end = bufferedEnd()
        eventSource.emit('buffer_progress', { mediaTime: mediaTime(), bufferedEnd: end, bufferedAhead: Math.max(0, end - mediaTime()) })
      },
      timeupdate: () => {
        const now = mediaTime()
        eventSource.emit('playback_time_updated', { mediaTime: now })
        const duration = v.duration
        if (!seekingRef.current && !v.paused && Number.isFinite(duration) && previousMediaTimeRef.current > duration - 2 && now < 2) {
          emitBoundary('playback_looped', { from: previousMediaTimeRef.current, to: now })
        }
        previousMediaTimeRef.current = now
      }
    }
    for (const [name, handler] of Object.entries(handlers)) v.addEventListener(name, handler)
    return () => { for (const [name, handler] of Object.entries(handlers)) v.removeEventListener(name, handler) }
  }, [emitBoundary, eventSource])

  // Time updates for the cuepoint editor's "current time" button.
  useEffect(() => {
    const v = videoRef.current
    if (!v || !onTimeUpdate) return
    const cb = () => onTimeUpdate(v.currentTime)
    v.addEventListener('timeupdate', cb)
    return () => v.removeEventListener('timeupdate', cb)
  }, [onTimeUpdate])

  // Observe decoded/presented video frames. Metadata collection only: no
  // drawing or copying, so this does not add pressure to the 8K upload path.
  useEffect(() => {
    const v = videoRef.current
    if (!v || !('requestVideoFrameCallback' in v)) return
    let stopped = false
    let id = 0
    const callback = (_now: number, metadata: VideoFrameCallbackMetadata) => {
      if (stopped) return
      const w = videoWindowRef.current
      w.callbackCount += 1
      const lastPresented = lastPresentedFramesRef.current
      if (w.presentedBaseline === null) w.presentedBaseline = lastPresented ?? metadata.presentedFrames - 1
      if (lastPresented !== null && metadata.presentedFrames > lastPresented + 1) {
        w.coalescedCallbacks += metadata.presentedFrames - lastPresented - 1
      }
      lastPresentedFramesRef.current = metadata.presentedFrames
      w.presentedLatest = metadata.presentedFrames
      if (metadata.processingDuration != null) {
        w.processingTotalMs += metadata.processingDuration * 1000
        w.processingCount += 1
      }
      id = v.requestVideoFrameCallback(callback)
    }
    id = v.requestVideoFrameCallback(callback)
    return () => {
      stopped = true
      v.cancelVideoFrameCallback(id)
    }
  }, [file?.id])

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
  const resumeKeyRef = useRef(rk)
  resumeKeyRef.current = rk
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

  // VR session lifecycle.
  useEffect(() => {
    if (!ready) return
    const scene = sceneRef.current
    if (!scene) return
    let placeTimer: ReturnType<typeof setTimeout> | null = null
    let sawSessionEnd = false
    let activeSession: any = null
    const onSessionVisibility = () => eventSource.emit('xr_visibility_changed', { visibility: activeSession?.visibilityState ?? 'unknown' })
    const onSessionEnd = () => {
      sawSessionEnd = true
      sessionEndedRef.current = true
      const at = flushPerformanceWindow()
      eventSource.emit('xr_runtime_ended', {}, at)
    }
    scene.renderer?.xr?.addEventListener('sessionend', onSessionEnd)
    const onEnter = () => {
      enteredSessionRef.current = true
      setPresenting(true)
      presentingRef.current = true
      sessionEndedRef.current = false
      if (!updateXRLaunch(activeLaunchTokenRef.current, 'presenting', eventSource.playerId)) {
        void scene.xrSession?.end?.().catch(() => {})
        return
      }
      // Autoplay: the goggles-button click is a user gesture, so unmuted
      // playback is allowed in its call chain.
      const video = videoRef.current
      if (video) {
        eventSource.emit('play_requested', { mediaTime: video.currentTime })
        const generation = eventSource.mediaGeneration
        video.play().catch((error) => {
          if (generation === eventSource.mediaGeneration) eventSource.emit('play_request_failed', { mediaTime: video.currentTime, error: String(error) })
        })
      }
      // The gaze cursor's raycast interferes with the controller lasers while
      // presenting — disable it (re-enabled on exit for desktop mouse input).
      cursorRef.current?.setAttribute('raycaster', 'enabled', false)
      const inAR = scene.is?.('ar-mode') ?? false
      setIsARMode(inAR)
      setTransparencyEnabled(false)
      applyVideoOpacity(scene, 1)
      const session = scene.xrSession
      const sampleStart = performance.now()
      scene.emit('xbvr-performance-reset', { atOffsetMs: sampleStart })
      resetVideoPerformanceWindow(sampleStart)
      activeSession?.removeEventListener?.('visibilitychange', onSessionVisibility)
      activeSession = session
      const rates = normalizeRates(session?.supportedFrameRates)
      if (currentMediaRef.current && settingsRef.current) {
        eventSource.emit('xr_entered', {
          mode: inAR ? 'ar' : 'vr', media: currentMediaRef.current, settings: settingsRef.current,
          enabledFeatures: [...(session?.enabledFeatures ?? [])].map(String), supportedFrameRates: rates,
          playbackId: playbackRef.current.id
        })
      }
      session?.addEventListener?.('visibilitychange', onSessionVisibility)
      // (Re)anchor once the XR pose has been applied to the camera. Window
      // rAF can be throttled during presentation, so use a plain timer.
      placeTimer = setTimeout(() => {
        recenterDomeAtUser(scene, domeRigRef.current)
        placePanelAtCamera(panelRigRef.current, scene)
        const session = scene.xrSession
        const rates = normalizeRates(session?.supportedFrameRates)
        const persisted = performanceRef.current.preference
        const preference = persisted === 'auto' || rates.some((r) => Math.abs(r - persisted) < 0.5) ? persisted : 'auto'
        const target = preference === 'auto' ? rates[0] : preference
        setPerformance((p) => ({
          ...p,
          supportedRates: rates,
          preference,
          requestedRate: target ?? session?.frameRate ?? null,
          activeRate: session?.frameRate ?? null,
          sourceFps: file?.video_avgfps_val ?? 0,
          codec: file?.video_codec_name ?? '',
          foveation: scene.renderer?.xr?.getFoveation?.() ?? (foveationEnabled ? 1 : 0),
          renderScale: appliedRenderScaleRef.current,
          anisotropy: anisotropyEnabled,
          mipmap: mipmapEnabled,
          sharpenScale,
          lastReason: ''
        }))
        if (target) void requestRefreshRate(session, target)
      }, 100)
    }
    const onExit = () => {
      if (placeTimer) { clearTimeout(placeTimer); placeTimer = null }
      setPresenting(false)
      presentingRef.current = false
      autoEnterRequestedRef.current = false
      cursorRef.current?.setAttribute('raycaster', 'enabled', true)
      scene.renderer?.xr?.setFramebufferScaleFactor?.(renderScale)
      appliedRenderScaleRef.current = renderScale
      setPerformance((p) => ({ ...p, renderScale }))
      videoRef.current?.pause()
      setIsARMode(false)
      setTransparencyEnabled(false)
      applyVideoOpacity(scene, 1)
      eventSource.emit('xr_application_exited', {})
      releaseXRLaunch(activeLaunchTokenRef.current)
      if (unmountOnSessionExit && enteredSessionRef.current && !teardownPromiseRef.current) {
        teardownPromiseRef.current = (async () => {
          const xr = scene.renderer?.xr
          if (!sawSessionEnd && xr) {
            await new Promise<void>((resolve) => {
              const timeout = window.setTimeout(resolve, 3000)
              const done = () => {
                window.clearTimeout(timeout)
                resolve()
              }
              xr.addEventListener('sessionend', done, { once: true })
            })
          }
          disposeSceneVideoResources(scene)
          const video = videoRef.current
          if (video) {
            video.pause()
            video.removeAttribute('src')
            video.load()
          }
          onExitVRModeRef.current?.()
        })()
      }
    }
    scene.addEventListener('enter-vr', onEnter)
    scene.addEventListener('exit-vr', onExit)
    return () => {
      if (placeTimer) clearTimeout(placeTimer)
      activeSession?.removeEventListener?.('visibilitychange', onSessionVisibility)
      scene.renderer?.xr?.removeEventListener('sessionend', onSessionEnd)
      scene.removeEventListener('enter-vr', onEnter)
      scene.removeEventListener('exit-vr', onExit)
    }
  }, [ready, eventSource, flushPerformanceWindow, requestRefreshRate, resetVideoPerformanceWindow, unmountOnSessionExit])

  // Combine XR cadence samples with decode/presentation quality and run the
  // downward-only Auto policy. New sessions restart at the highest rate.
  useEffect(() => {
    if (!ready) return
    const scene = sceneRef.current
    if (!scene) return
    const onSample = (e: any) => {
      const xr = e.detail as XRPerformanceSample
      const v = videoRef.current
      const w = videoWindowRef.current
      const now = xr.windowEndOffsetMs
      const elapsed = Math.max(0, now - w.startedAt)
      const quality = v?.getVideoPlaybackQuality?.()
      const counterReset = quality != null && (quality.totalVideoFrames < w.qualityTotal || quality.droppedVideoFrames < w.qualityDropped)
      const totalFrames = quality && !counterReset ? quality.totalVideoFrames - w.qualityTotal : null
      const droppedFrames = quality && !counterReset ? quality.droppedVideoFrames - w.qualityDropped : null
      const presentedFrames = w.presentedBaseline !== null && w.presentedLatest !== null
        ? Math.max(0, w.presentedLatest - w.presentedBaseline)
        : 0
      const videoSample: VideoPerformanceSample = {
        elapsedMs: elapsed,
        presentedFrameCount: presentedFrames,
        presentedFrameRateHz: ratePerSecond(presentedFrames, elapsed),
        rvfcCallbackCount: w.callbackCount,
        rvfcCallbackRateHz: ratePerSecond(w.callbackCount, elapsed),
        coalescedCallbackCount: w.coalescedCallbacks,
        totalVideoFrames: totalFrames,
        droppedVideoFrames: droppedFrames,
        droppedRatio: totalFrames != null && totalFrames > 0 && droppedFrames != null ? droppedFrames / totalFrames : null,
        playbackQualityAvailable: quality != null,
        playbackQualityCounterReset: counterReset,
        processingDurationSumMs: w.processingTotalMs,
        processingSampleCount: w.processingCount,
        processingDurationMeanMs: w.processingCount > 0 ? w.processingTotalMs / w.processingCount : null
      }
      resetVideoPerformanceWindow(now)
      performanceSampleSequenceRef.current += 1

      const current = performanceRef.current
      const requested = current.requestedRate ?? current.activeRate ?? 0
      const reason = requested > 0 ? unhealthyReason(xr, videoSample, requested) : null
      setPerformance((p) => ({ ...p, xr, video: videoSample, activeRate: scene.xrSession?.frameRate ?? p.activeRate }))
      eventSource.emit('performance_sample', { xr, video: videoSample, diagnostics: { ...current, xr, video: videoSample } }, now)
      if (current.preference !== 'auto' || now < settleUntilRef.current || !reason || requested <= 0) {
        if (!reason) unhealthyWindowsRef.current = 0
        return
      }
      unhealthyWindowsRef.current += 1
      if (unhealthyWindowsRef.current < 2) return
      const lower = rateBelow(current.supportedRates, requested)
      if (lower) void requestRefreshRate(scene.xrSession, lower, reason)
    }
    scene.addEventListener('xbvr-performance-sample', onSample)
    return () => scene.removeEventListener('xbvr-performance-sample', onSample)
  }, [ready, eventSource, requestRefreshRate, resetVideoPerformanceWindow])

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

  // Start controller drag directly from trigger events when the laser is
  // currently intersecting the low-poly dome proxy. This avoids relying on
  // browser/profile-specific triggerdown→mousedown translation.
  useEffect(() => {
    if (!ready) return
    const rig = domeRigRef.current
    if (!rig) return
    const cleanups: (() => void)[] = []
    for (const el of [rightHandRef.current, leftHandRef.current]) {
      if (!el) continue
      const onDown = () => {
        const hit = el.components?.cursor?.intersectedEl
        if (hit?.classList?.contains('dome')) rig.emit('xbvr-controller-drag-start', { cursorEl: el })
      }
      const onUp = () => rig.emit('xbvr-controller-drag-end')
      el.addEventListener('triggerdown', onDown)
      el.addEventListener('triggerup', onUp)
      cleanups.push(() => {
        el.removeEventListener('triggerdown', onDown)
        el.removeEventListener('triggerup', onUp)
      })
    }
    return () => cleanups.forEach((f) => f())
  }, [ready])

  // Anchor the dome at the user's eye position once the camera exists
  // (VR entry and recenter re-anchor it later; see the session handler).
  useLayoutEffect(() => {
    if (!ready) return
    const scene = sceneRef.current
    if (!scene) return
    const place = () => recenterDomeAtUser(scene, domeRigRef.current)
    if (scene.camera) {
      place()
      return
    }
    scene.addEventListener('loaded', place, { once: true })
    return () => scene.removeEventListener('loaded', place)
  }, [ready])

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

  // Capture the initialized scene so teardown does not depend on React refs,
  // which are cleared while the A-Frame DOM is being detached. This effect is
  // installed only after the async A-Frame load, outside StrictMode's initial
  // effect replay, and its layout cleanup runs before route DOM removal.
  useLayoutEffect(() => {
    if (!ready) return
    const scene = sceneRef.current
    const video = videoRef.current
    if (!scene) return

    return () => {
      if (recenterTimerRef.current) {
        clearInterval(recenterTimerRef.current)
        recenterTimerRef.current = null
      }

      if (video) {
        saveResume(resumeKeyRef.current, video.currentTime, video.duration)
        video.pause()
        video.removeAttribute('src')
        video.load()
      }

      scene.pause?.()
      scene.renderer?.setAnimationLoop?.(null)
      disposeSceneVideoResources(scene)

      // A-Frame registers an anonymous global `sessiongranted` listener that
      // cannot be removed. Make any grant delivered after this route unmounts
      // harmless instead of allowing it to enter the detached scene.
      scene.enterVR = () => Promise.resolve()
      scene.enterAR = () => Promise.resolve()

      const session = scene.xrSession
      if (session) {
        // Prevent A-Frame's native end handler from resizing a renderer that
        // React is about to detach and dispose. Three.js keeps its own listener
        // and still completes WebXRManager session cleanup.
        session.removeEventListener?.('end', scene.exitVRBound)
        scene.xrSession = undefined
        void session.end().catch(() => {})
      }
      scene.removeState?.('vr-mode')
      scene.removeState?.('ar-mode')
      scene.removeFullScreenStyles?.()
    }
  }, [ready])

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
    zoomDist,
    msaaEnabled,
    foveationEnabled,
    anisotropyEnabled,
    mipmapEnabled,
    isARMode,
    transparencyEnabled,
    arOpacity,
    renderScale,
    sharpenScale,
    performance: perfDiagnostics
  }
  settingsRef.current = {
    fileProjection: file.projection || '',
    projectionOverride: projOverride,
    effectiveProjection: projOverride ?? (file.projection || '180_sbs'),
    fisheyeFov: cfg.kind === 'fisheye' ? (effectiveFov ?? (cfg as FisheyeConfig).fov) : null,
    zoom: zoomDist,
    refreshPreference: String(perfDiagnostics.preference),
    requestedRate: perfDiagnostics.requestedRate,
    actualSessionRate: perfDiagnostics.activeRate,
    renderScaleRequested: renderScale,
    renderScaleEffective: appliedRenderScaleRef.current,
    msaaRequested: msaaEnabled,
    msaaEffective: perfDiagnostics.msaa,
    foveationRequested: foveationEnabled,
    foveationEffective: perfDiagnostics.foveation,
    anisotropy: anisotropyEnabled,
    mipmap: mipmapEnabled,
    sharpening: sharpenScale,
    arTransparency: transparencyEnabled,
    effectiveOpacity: transparencyEnabled ? arOpacity : 1,
    playbackRate: videoRef.current?.playbackRate ?? 1
  }
  const panelActions: PanelActions = {
    togglePlay,
    seekBy,
    seekTo,
    scrubStarted,
    scrubCommitted,
    recenter,
    exit,
    rate: (n) => scene && rate.mutate(n),
    toggleFlag: (list) => scene && toggle.mutate({ scene, list }),
    setProjection: (v) => {
      setProjOverride(v)
      queueMicrotask(() => settingsRef.current && emitBoundary('settings_effective', { settings: settingsRef.current, reason: 'projection' }))
    },
    fovBy: (d) => {
      if (cfg.kind !== 'fisheye') return
      setFov((f) => Math.min(FOV_MAX, Math.max(FOV_MIN, (f ?? (cfg as FisheyeConfig).fov) + d)))
      queueMicrotask(() => settingsRef.current && emitBoundary('settings_effective', { settings: settingsRef.current, reason: 'fov' }))
    },
    zoomBy: (d) => {
      setZoomDist((z) => Math.min(ZOOM_MAX, Math.max(ZOOM_MIN, z + d * ZOOM_STEP)))
      queueMicrotask(() => settingsRef.current && emitBoundary('settings_effective', { settings: settingsRef.current, reason: 'zoom' }))
    },
    setRefreshPreference,
    toggleMsaa,
    toggleFoveation,
    toggleAnisotropy,
    toggleMipmap,
    toggleTransparency,
    setAROpacity,
    setRenderScale,
    setSharpenScale
  }

  const raycastObjects = uiVisible ? '.interactive, .dome' : '.dome'
  const raycaster = `objects: ${raycastObjects}; far: 30`
  const laserRaycaster = `objects: ${raycastObjects}; far: 30; showLine: true; lineColor: ${theme.accent}; lineOpacity: 0.5`

  return (
    <div className={`relative aspect-video w-full overflow-hidden rounded-xl bg-black ${className}`}>
      {/* Mounted unconditionally while VR mode is on: the dome materials
          reference this element by id, and A-Frame resolves that selector
          once at entity init — it must exist before the scene mounts.
          Never display:none (VideoTexture needs presented frames). */}
      <video
        id={VIDEO_ID}
        ref={videoRef}
        src={`/api/dms/file/${file.id}?dnt=true&playback=${encodeURIComponent(playbackRef.current.id)}`}
        preload="auto"
        loop
        playsInline
        style={{ position: 'absolute', width: 1, height: 1, opacity: 0.01, pointerEvents: 'none' }}
      />
      {!ready && (
        <div className="flex h-full w-full items-center justify-center text-sm text-muted">Loading VR…</div>
      )}
      {/* MSAA is fixed at WebGL context creation. Foveation is also initialized
          here, but can be changed live through renderer.xr.setFoveation(). */}
      {ready && (
        <a-scene
          ref={sceneRef}
          embedded
          xr-mode-ui="enabled: false"
          renderer={`antialias: ${msaaEnabled}; foveationLevel: ${foveationEnabled ? 1 : 0}`}
          xbvr-performance-monitor="interval: 4000"
          xbvr-video-frame-scheduler
        >
          <a-camera position="0 1.6 0" stereocam="eye: left">
            {/* invisible gaze cursor: keeps the desktop mouse-click raycast
                plumbing without rendering an aiming ring. Its raycaster is
                disabled while presenting (see the enter-vr handler) so it
                can't fight the controller lasers. */}
            <a-cursor ref={cursorRef} visible="false" raycaster={raycaster} xbvr-raycast-all-layers />
            {/* Unlike the world-locked controls, the countdown is deliberately
                camera-anchored so it remains centered while the user gets
                into the desired recenter pose. */}
            {recenterCountdown !== null && (
              <a-entity position="0 0 -1.5">
                <a-plane
                  width="0.95"
                  height="0.24"
                  material={`shader: flat; src: ${roundedRectSrc()}; transparent: true; color: ${theme.surface}; opacity: ${LAYOUT.countdownOpacity}`}
                />
                <a-text
                  value={`Recentering in ${recenterCountdown}…`}
                  align="center"
                  anchor="center"
                  baseline="center"
                  color={theme.fg}
                  scale="0.42 0.42 0.42"
                  position="0 0 0.003"
                  font={LAYOUT.font}
                />
              </a-entity>
            )}
          </a-camera>
          <a-entity
            ref={rightHandRef}
            laser-controls="hand: right"
            raycaster={laserRaycaster}
            xbvr-raycast-all-layers
            xbvr-controller-visibility={`uiVisible: ${uiVisible}`}
            xbvr-laser-dot={`color: ${theme.accentFg}`}
          />
          <a-entity
            ref={leftHandRef}
            laser-controls="hand: left"
            raycaster={laserRaycaster}
            xbvr-raycast-all-layers
            xbvr-controller-visibility={`uiVisible: ${uiVisible}`}
            xbvr-laser-dot={`color: ${theme.accentFg}`}
          />
          {/* dome rig: position/rotation = drag/recenter/world-lock anchor */}
          <a-entity ref={domeRigRef} xbvr-drag>
            {/* Invisible low-poly hit proxy — the ONLY `.dome` raycast target.
                A-Frame raycasters test every triangle of every matching mesh
                each frame in JS; against the real domes (tens of thousands of
                tris) that crushed the frame rate on Quest-class hardware. */}
            <a-entity
              class="dome"
              geometry="primitive: sphere; radius: 10; segmentsWidth: 24; segmentsHeight: 12"
              material="shader: flat; side: back; opacity: 0; transparent: true; depthWrite: false"
            />
            {/* zoom = virtual dolly toward the viewer (+Z in rig space) */}
            <a-entity key={cfgKey} position={`0 0 ${zoomDist}`}>
              <VrDome cfg={cfg} fov={effectiveFov} />
            </a-entity>
          </a-entity>
          {/* control panel: world-locked, placed on show/recenter */}
          <a-entity ref={panelRigRef}>
            {uiVisible && <ControlsPanel video={videoRef} scene={scene} duration={file.duration || 0} state={panelState} actions={panelActions} theme={theme} />}
          </a-entity>
        </a-scene>
      )}
      {ready && !autoEnter && !presenting && (
        <button
          type="button"
          onClick={enterImmersive}
          className="absolute bottom-3 right-3 z-10 flex items-center gap-2 rounded-full bg-surface-2/90 px-4 py-2 text-sm font-semibold text-fg shadow-lg ring-1 ring-line-strong backdrop-blur hover:bg-surface-3"
        >
          <GogglesIcon className="h-5 w-5" />
          Enter {immersiveMode.toUpperCase()}
        </button>
      )}
    </div>
  )
}
