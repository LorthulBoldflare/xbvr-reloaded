/*
 * World-space measurements for the VR player UI (meters / degrees).
 * Single source of truth — tweak here, not in the components.
 */
export const LAYOUT = {
  // Panel placement relative to the headset, applied on show + recenter.
  distance: 2.0, // horizontal distance from the camera
  drop: 0.5, // below eye level
  tiltDeg: -15, // tilted up toward the eyes

  panelWidth: 1.9,
  // Layered translucency: video remains visible through the panel while
  // denser controls and tooltips retain enough contrast for comfortable use.
  panelOpacity: 0.72,
  controlOpacity: 0.88,
  tooltipOpacity: 0.88,
  countdownOpacity: 0.8,
  pad: 0.07,
  rowGap: 0.018,

  headerRowH: 0.13,
  opacityRowH: 0.09,
  seekRowH: 0.16,
  transportRowH: 0.11,
  sectionRowH: 0.085,
  cueGridH: 0.2, // 2 rows of cuepoint chips
  projGridH: 0.2, // 2 rows of projection option chips
  fovZoomRowH: 0.095,
  refreshRowH: 0.09,
  renderToggleRowH: 0.09,
  qualityScaleRowH: 0.09,
  diagnosticsH: 0.34,

  // Compact controls are about half the original visual area, rather than half
  // each dimension. This keeps WebUI-like pill labels readable in a headset.
  btn: 0.075,
  btnIcon: 0.045,
  textBtnW: 0.22,
  textBtnH: 0.07,

  seekW: 1.7,
  seekBgH: 0.045,
  seekHitH: 0.12, // invisible hit target is taller than the bar

  chipW: 0.34,
  chipH: 0.075,
  chipGap: 0.025,

  // z layering inside the panel (avoid z-fighting)
  zBg: 0,
  zRow: 0.004,
  zWidget: 0.006,
  zText: 0.008,

  font: '/web/fonts/Roboto-msdf.json'
} as const

// mm:ss (or h:mm:ss) clock formatting for the seekbar / cuepoints.
export function fmtClock(seconds: number): string {
  if (!isFinite(seconds) || seconds < 0) return '--:--'
  const s = Math.floor(seconds)
  const h = Math.floor(s / 3600)
  const m = Math.floor((s % 3600) / 60)
  const r = s % 60
  const mm = h > 0 ? String(m) : String(m).padStart(2, '0')
  return (h > 0 ? `${h}:` : '') + `${mm}:${String(r).padStart(2, '0')}`
}
