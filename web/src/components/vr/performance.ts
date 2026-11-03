/*
 * Adaptive WebXR refresh policy and diagnostics data. Kept independent of
 * React/A-Frame so the thresholds and state transitions remain easy to audit.
 */
export const REFRESH_PREF_KEY = 'xbvr-vr-refresh-rate'
export const MSAA_PREF_KEY = 'xbvr-vr-msaa'
export const FOVEATION_PREF_KEY = 'xbvr-vr-foveation'
export const ANISOTROPY_PREF_KEY = 'xbvr-vr-anisotropy'
export const MIPMAP_PREF_KEY = 'xbvr-vr-mipmap'
export const RENDER_SCALE_PREF_KEY = 'xbvr-vr-render-scale'
export const SHARPEN_SCALE_PREF_KEY = 'xbvr-vr-sharpen-scale'
export const AR_OPACITY_PREF_KEY = 'xbvr-vr-ar-opacity'

export type RefreshPreference = 'auto' | number
export const RENDER_SCALES = [1, 1.3, 1.5, 2] as const
export const SHARPEN_SCALES = [1, 2, 3, 4] as const
export const AR_OPACITIES = [0.1, 0.33, 0.5, 0.75] as const
export type RenderScale = (typeof RENDER_SCALES)[number]
export type SharpenScale = (typeof SHARPEN_SCALES)[number]
export type AROpacity = (typeof AR_OPACITIES)[number]

export function ratePerSecond(count: number, elapsedMs: number): number | null {
  return elapsedMs > 0 ? count * 1000 / elapsedMs : null
}

export function meanFromTotal(total: number, count: number): number | null {
  return count > 0 ? total / count : null
}

export function nearestRankPercentile(sortedValues: number[], percentile: number): number | null {
  if (sortedValues.length === 0) return null
  const rank = Math.max(1, Math.min(sortedValues.length, Math.ceil(sortedValues.length * percentile)))
  return sortedValues[rank - 1]
}

export interface XRPerformanceSample {
  windowStartOffsetMs: number
  windowEndOffsetMs: number
  partial: boolean
  callbackCount: number
  elapsedMs: number
  callbackRateHz: number
  frameIntervalSumMs: number
  frameIntervalMeanMs: number
  frameIntervalP95Ms: number
  frameIntervalMaxMs: number
  excludedIntervalCount: number
  continuous: boolean
}

export interface VideoPerformanceSample {
  elapsedMs: number
  presentedFrameCount: number
  presentedFrameRateHz: number | null
  rvfcCallbackCount: number
  rvfcCallbackRateHz: number | null
  coalescedCallbackCount: number
  totalVideoFrames: number | null
  droppedVideoFrames: number | null
  droppedRatio: number | null
  playbackQualityAvailable: boolean
  playbackQualityCounterReset: boolean
  processingDurationSumMs: number
  processingSampleCount: number
  processingDurationMeanMs: number | null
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
  msaa: boolean
  anisotropy: boolean
  mipmap: boolean
  renderScale: RenderScale
  sharpenScale: SharpenScale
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

export const loadMsaaPreference = () => loadBooleanPreference(MSAA_PREF_KEY, false)
export const saveMsaaPreference = (enabled: boolean) => saveBooleanPreference(MSAA_PREF_KEY, enabled)
export const loadFoveationPreference = () => loadBooleanPreference(FOVEATION_PREF_KEY, false)
export const saveFoveationPreference = (enabled: boolean) => saveBooleanPreference(FOVEATION_PREF_KEY, enabled)
export const loadAnisotropyPreference = () => loadBooleanPreference(ANISOTROPY_PREF_KEY, true)
export const saveAnisotropyPreference = (enabled: boolean) => saveBooleanPreference(ANISOTROPY_PREF_KEY, enabled)
export const loadMipmapPreference = () => loadBooleanPreference(MIPMAP_PREF_KEY, false)
export const saveMipmapPreference = (enabled: boolean) => saveBooleanPreference(MIPMAP_PREF_KEY, enabled)

function loadScalePreference<T extends number>(key: string, options: readonly T[], defaultValue = options[0]): T {
  try {
    const value = Number(localStorage.getItem(key))
    return options.includes(value as T) ? (value as T) : defaultValue
  } catch {
    return defaultValue
  }
}

function saveScalePreference(key: string, value: number) {
  try {
    localStorage.setItem(key, String(value))
  } catch {
    // private mode/storage-full: preference persistence is best-effort
  }
}

export const loadRenderScalePreference = () => loadScalePreference(RENDER_SCALE_PREF_KEY, RENDER_SCALES)
export const saveRenderScalePreference = (scale: RenderScale) => saveScalePreference(RENDER_SCALE_PREF_KEY, scale)
export const loadSharpenScalePreference = () => loadScalePreference(SHARPEN_SCALE_PREF_KEY, SHARPEN_SCALES)
export const saveSharpenScalePreference = (scale: SharpenScale) => saveScalePreference(SHARPEN_SCALE_PREF_KEY, scale)
export const loadAROpacityPreference = () => loadScalePreference(AR_OPACITY_PREF_KEY, AR_OPACITIES, 0.75)
export const saveAROpacityPreference = (opacity: AROpacity) => saveScalePreference(AR_OPACITY_PREF_KEY, opacity)

export function rateBelow(rates: number[], current: number): number | null {
  const idx = rates.findIndex((r) => Math.abs(r - current) < 0.5)
  return idx >= 0 && idx + 1 < rates.length ? rates[idx + 1] : null
}

export function unhealthyReason(
  xr: XRPerformanceSample,
  video: VideoPerformanceSample,
  requestedRate: number
): string | null {
  if (!xr.continuous) return null
  if (xr.callbackCount >= 30 && xr.callbackRateHz < requestedRate * 0.88) return 'XR cadence'
  if (xr.callbackCount >= 30 && xr.frameIntervalP95Ms > (1000 / requestedRate) * 1.5) return 'frame time'
  if ((video.totalVideoFrames ?? 0) >= 30 && video.droppedRatio !== null && video.droppedRatio > 0.02) return 'video drops'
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
  foveation: null,
  msaa: false,
  anisotropy: true,
  mipmap: false,
  renderScale: 1,
  sharpenScale: 1
}
