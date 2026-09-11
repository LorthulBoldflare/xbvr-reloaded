/*
 * Adaptive WebXR refresh policy and diagnostics data. Kept independent of
 * React/A-Frame so the thresholds and state transitions remain easy to audit.
 */
export const REFRESH_PREF_KEY = 'xbvr-vr-refresh-rate'
export const MSAA_PREF_KEY = 'xbvr-vr-msaa'
export const FOVEATION_PREF_KEY = 'xbvr-vr-foveation'
export const ANISOTROPY_PREF_KEY = 'xbvr-vr-anisotropy'

export type RefreshPreference = 'auto' | number

export interface XRPerformanceSample {
  actualFps: number
  averageFrameMs: number
  p95FrameMs: number
  worstFrameMs: number
  frameCount: number
  elapsedMs: number
}

export interface VideoPerformanceSample {
  presentedFps: number | null
  skippedPresentedFrames: number
  droppedFrames: number
  totalFrames: number
  droppedRatio: number | null
  processingMs: number | null
}

export interface PerformanceDiagnostics {
  xr: XRPerformanceSample | null
  video: VideoPerformanceSample | null
  supportedRates: number[]
  requestedRate: number | null
  activeRate: number | null
  preference: RefreshPreference
  lastReason: string
  sourceFps: number
  codec: string
  foveation: number | null
}

export function normalizeRates(values: unknown): number[] {
  if (!values || typeof (values as any)[Symbol.iterator] !== 'function') return []
  return [...(values as Iterable<number>)]
    .map(Number)
    .filter((v) => isFinite(v) && v > 0)
    .sort((a, b) => b - a)
}

export function loadRefreshPreference(): RefreshPreference {
  try {
    const raw = localStorage.getItem(REFRESH_PREF_KEY)
    if (!raw || raw === 'auto') return 'auto'
    const rate = Number(raw)
    return isFinite(rate) && rate > 0 ? rate : 'auto'
  } catch {
    return 'auto'
  }
}

export function saveRefreshPreference(pref: RefreshPreference) {
  try {
    localStorage.setItem(REFRESH_PREF_KEY, String(pref))
  } catch {
    // private mode/storage-full: preference persistence is best-effort
  }
}

function loadBooleanPreference(key: string, defaultValue: boolean): boolean {
  try {
    const raw = localStorage.getItem(key)
    return raw === null ? defaultValue : raw === 'true'
  } catch {
    return defaultValue
  }
}

function saveBooleanPreference(key: string, value: boolean) {
  try {
    localStorage.setItem(key, String(value))
  } catch {
    // private mode/storage-full: preference persistence is best-effort
  }
}

export const loadMsaaPreference = () => loadBooleanPreference(MSAA_PREF_KEY, true)
export const saveMsaaPreference = (enabled: boolean) => saveBooleanPreference(MSAA_PREF_KEY, enabled)
export const loadFoveationPreference = () => loadBooleanPreference(FOVEATION_PREF_KEY, false)
export const saveFoveationPreference = (enabled: boolean) => saveBooleanPreference(FOVEATION_PREF_KEY, enabled)
export const loadAnisotropyPreference = () => loadBooleanPreference(ANISOTROPY_PREF_KEY, true)
export const saveAnisotropyPreference = (enabled: boolean) => saveBooleanPreference(ANISOTROPY_PREF_KEY, enabled)

export function rateBelow(rates: number[], current: number): number | null {
  const idx = rates.findIndex((r) => Math.abs(r - current) < 0.5)
  return idx >= 0 && idx + 1 < rates.length ? rates[idx + 1] : null
}

export function unhealthyReason(
  xr: XRPerformanceSample,
  video: VideoPerformanceSample,
  requestedRate: number
): string | null {
  if (xr.frameCount >= 30 && xr.actualFps < requestedRate * 0.88) return 'XR cadence'
  if (xr.frameCount >= 30 && xr.p95FrameMs > (1000 / requestedRate) * 1.5) return 'frame time'
  if (video.totalFrames >= 30 && video.droppedRatio !== null && video.droppedRatio > 0.02) return 'video drops'
  return null
}

export const EMPTY_DIAGNOSTICS: PerformanceDiagnostics = {
  xr: null,
  video: null,
  supportedRates: [],
  requestedRate: null,
  activeRate: null,
  preference: 'auto',
  lastReason: '',
  sourceFps: 0,
  codec: '',
  foveation: null
}
