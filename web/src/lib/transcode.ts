import type { File } from '../api/types'

// Quest-target transcode candidate status (mirrors models.TranscodeStatus).
export const TRANSCODE_STATUS = {
  none: 0,
  blue: 1,
  red: 2,
  orange: 3,
  green: 4,
} as const

// The selectable output profiles (tiers) are NOT duplicated here — they are
// fetched from the backend (GET /options/transcoding/ffmpeg-info → targets),
// which owns the authoritative Y-axis height / target fps per tier.

// Fallback human label for a target device key, used only for tooltips when
// the authoritative backend list is unavailable (e.g. "metaquest2_high" →
// "Meta Quest 2 - High"). The authoritative label should come from the
// backend's targets payload.
export function transcodeTargetLabel(id: string): string {
  const family = id.startsWith('metaquest3') ? 'Meta Quest 3' : 'Meta Quest 2'
  const tier = id.replace(/^metaquest[23]_?/, '').replace(/_/g, ' ')
  if (!tier) return family
  return `${family} - ${tier.replace(/^./, (c) => c.toUpperCase())}`
}

// Per-status presentation metadata (semantic color tokens; blue has no
// dedicated token so it uses a fixed sky tone — the only raw color in the
// app, justified because "blue" is a distinct semantic status).
export const TRANSCODE_STATUS_META: Record<number, { label: string; dot: string; chip: string }> = {
  1: { label: 'Non-VR (2:1 mismatch)', dot: 'bg-sky-500', chip: 'text-sky-400' },
  2: { label: 'Needs transcode', dot: 'bg-danger', chip: 'text-danger' },
  3: { label: 'Transcode recommended', dot: 'bg-warn', chip: 'text-warn' },
  4: { label: 'Optimized', dot: 'bg-ok', chip: 'text-ok' },
}

// sceneTranscodeStatus returns the "best available" candidate color across a
// scene's video files (the least-severe status wins: a playable variant
// beats a problematic one). Returns 0 (none) when nothing is classified.
export function sceneTranscodeStatus(files: File[] | null | undefined): number {
  let best = 0
  for (const f of files ?? []) {
    if (f.type !== 'video') continue
    const s = f.transcode_status ?? 0
    if (s > best) best = s
  }
  return best
}

// formatEta renders the server-derived projected completion time (etaSeconds
// from /task/transcode/queue; 0/unknown → empty string) as a human remaining
// duration, e.g. "45s", "3m 20s", "1h 04m".
export function formatEta(seconds: number): string {
  if (!seconds || seconds <= 0) return ''
  const s = Math.round(seconds)
  if (s < 60) return `${s}s`
  const m = Math.floor(s / 60)
  if (m < 60) return `${m}m ${String(s % 60).padStart(2, '0')}s`
  const h = Math.floor(m / 60)
  return `${h}h ${String(m % 60).padStart(2, '0')}m`
}

// hasTranscodableCandidate reports whether a scene has at least one
// non-transcode red/orange video file (i.e. the "Transcode to Optimize"
// button should be offered).
export function hasTranscodableCandidate(files: File[] | null | undefined): boolean {
  return (files ?? []).some(
    (f) => f.type === 'video' && !f.filename.startsWith('XBVR_transcode_') && (f.transcode_status === 2 || f.transcode_status === 3)
  )
}
