import type { File, Scene } from '../../api/types'
import type { PerformanceDiagnostics, VideoPerformanceSample, XRPerformanceSample } from './performance'
import type { ImmersiveMode } from './capability'

export type VRMediaIdentity = {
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

export type VRSettingsSnapshot = {
  fileProjection: string
  projectionOverride: string | null
  effectiveProjection: string
  fisheyeFov: number | null
  zoom: number
  refreshPreference: string
  requestedRate: number | null
  actualSessionRate: number | null
  renderScaleRequested: number
  renderScaleEffective: number
  msaaRequested: boolean
  msaaEffective: boolean
  foveationRequested: boolean
  foveationEffective: number | null
  anisotropy: boolean
  mipmap: boolean
  sharpening: number
  arTransparency: boolean
  effectiveOpacity: number
  playbackRate: number
}

type EventData = {
  player_mounted: Record<string, never>
  player_disposed: { reason: string }
  xr_request_started: { mode: ImmersiveMode }
  xr_request_granted: { mode: ImmersiveMode }
  xr_request_failed: { mode: ImmersiveMode; error: string }
  xr_adoption_started: { mode: ImmersiveMode }
  xr_entered: {
    mode: ImmersiveMode
    media: VRMediaIdentity
    settings: VRSettingsSnapshot
    enabledFeatures: string[]
    supportedFrameRates: number[]
    playbackId: string
  }
  xr_end_requested: Record<string, never>
  xr_visibility_changed: { visibility: string }
  xr_runtime_ended: Record<string, never>
  xr_application_exited: Record<string, never>
  document_visibility_changed: { visibility: DocumentVisibilityState }
  page_hidden: { persisted: boolean }
  media_changed: { media: VRMediaIdentity; playbackId: string }
  media_load_started: { mediaTime: number }
  media_metadata_loaded: { mediaTime: number; duration: number; width: number; height: number }
  play_requested: { mediaTime: number }
  play_request_failed: { mediaTime: number; error: string }
  playback_playing: { mediaTime: number }
  playback_paused: { mediaTime: number }
  playback_waiting: { mediaTime: number }
  playback_stalled: { mediaTime: number }
  playback_seeking: { mediaTime: number }
  playback_seeked: { mediaTime: number }
  playback_time_updated: { mediaTime: number }
  scrub_started: { mediaTime: number }
  scrub_committed: { mediaTime: number }
  playback_ended: { mediaTime: number }
  playback_error: { mediaTime: number; code: number | null }
  playback_looped: { from: number; to: number }
  playback_rate_changed: { mediaTime: number; rate: number }
  buffer_progress: { mediaTime: number; bufferedEnd: number; bufferedAhead: number }
  settings_effective: { settings: VRSettingsSnapshot; reason: string }
  recentered: Record<string, never>
  performance_sample: { xr: XRPerformanceSample; video: VideoPerformanceSample; diagnostics: PerformanceDiagnostics }
}

export type VRPlayerEventType = keyof EventData
export type VRPlayerEvent<T extends VRPlayerEventType = VRPlayerEventType> = T extends VRPlayerEventType ? {
  type: T
  playerId: string
  mediaGeneration: number
  sequence: number
  atOffsetMs: number
  data: EventData[T]
} : never

type Listener = (event: VRPlayerEvent) => void

const HIGH_FREQUENCY_EVENTS = new Set<VRPlayerEventType>(['performance_sample', 'buffer_progress', 'playback_time_updated'])
const readDebugLogging = () => {
  try {
    return localStorage.getItem('xbvr-vr-debug') === '1'
  } catch {
    return false
  }
}
let debugLogging = readDebugLogging()

export function setVRDebugLogging(enabled: boolean) {
  debugLogging = enabled
}

const randomID = () => crypto.randomUUID()
let mountedPlayers = 0
let owner: { token: string; playerId: string; state: 'requesting' | 'granted' | 'adopting' | 'presenting' | 'closing' } | null = null
const debugEvents: VRPlayerEvent[] = []
let lastSource: VRPlayerEventSource | null = null

export function reserveXRLaunch(playerId: string): string | null {
  if (owner && owner.playerId !== playerId) {
    console.error('[vr-hooks] exclusive player violation', { owner, requestedBy: playerId })
    return null
  }
  const token = owner?.token ?? randomID()
  owner = { token, playerId, state: 'requesting' }
  return token
}

export function updateXRLaunch(token: string | null | undefined, state: NonNullable<typeof owner>['state'], playerId?: string): boolean {
  if (!token || owner?.token !== token) return false
  owner = { ...owner, playerId: playerId ?? owner.playerId, state }
  return true
}

export function releaseXRLaunch(token: string | null | undefined) {
  if (token && owner?.token === token) owner = null
}

export class VRPlayerEventSource {
  readonly playerId = randomID()
  readonly timeOriginUnixMs = performance.timeOrigin
  private listeners = new Set<Listener>()
  private sequence = 0
  private generation = 0
  private mounted = false
  private mountVersion = 0

  mount() {
    if (this.mounted) return
    this.mounted = true
    const version = ++this.mountVersion
    mountedPlayers += 1
    lastSource = this
    if (mountedPlayers > 1) console.error('[vr-hooks] multiple WebXR players mounted', { mountedPlayers })
    queueMicrotask(() => this.mounted && version === this.mountVersion && this.emit('player_mounted', {}))
  }

  dispose(reason: string) {
    if (!this.mounted) return
    this.mounted = false
    this.mountVersion += 1
    mountedPlayers = Math.max(0, mountedPlayers - 1)
    this.listeners.clear()
  }

  nextMediaGeneration() {
    this.generation += 1
    return this.generation
  }

  get mediaGeneration() {
    return this.generation
  }

  subscribe(listener: Listener) {
    this.listeners.add(listener)
    return () => this.listeners.delete(listener)
  }

  emit<T extends VRPlayerEventType>(type: T, data: EventData[T], atOffsetMs = performance.now()) {
    const event = {
      type,
      playerId: this.playerId,
      mediaGeneration: this.generation,
      sequence: ++this.sequence,
      atOffsetMs,
      data
    } as VRPlayerEvent<T>
    debugEvents.push(event)
    if (debugEvents.length > 500) debugEvents.splice(0, debugEvents.length - 500)
    if (debugLogging) console.debug('[vr-hooks]', type, event)
    else if (!HIGH_FREQUENCY_EVENTS.has(type)) console.info('[vr-hooks]', type, event)
    for (const listener of this.listeners) listener(event)
  }
}

export function mediaIdentity(file: File, scene: Scene | null, sceneId?: string): VRMediaIdentity {
  return {
    sceneId: sceneId ?? null,
    scenePk: scene?.id ?? (file.scene_id > 0 ? file.scene_id : null),
    fileId: file.id,
    filename: file.filename.split(/[\\/]/).pop() ?? `file-${file.id}`,
    durationSec: Number.isFinite(file.duration) ? file.duration : null,
    width: file.video_width || null,
    height: file.video_height || null,
    codec: file.video_codec_name || '',
    sourceFps: Number.isFinite(file.video_avgfps_val) ? file.video_avgfps_val : null,
    bitrateBps: Number.isFinite(file.video_bitrate) ? file.video_bitrate : null,
    fileProjection: file.projection || ''
  }
}

declare global {
  interface Window {
    __XBVR_VR_HOOKS__?: {
      snapshot: () => unknown
      events: () => readonly VRPlayerEvent[]
      clear: () => void
      debugLogging: (enabled?: boolean) => boolean
    }
  }
}

window.__XBVR_VR_HOOKS__ = {
  snapshot: () => ({ owner, activePlayerCount: mountedPlayers, playerId: lastSource?.playerId ?? null, mediaGeneration: lastSource?.mediaGeneration ?? 0 }),
  events: () => debugEvents.slice(),
  clear: () => { debugEvents.length = 0 },
  debugLogging: (enabled?: boolean) => {
    if (enabled !== undefined) setVRDebugLogging(enabled)
    return debugLogging
  }
}
