import type { File } from '../api/types'

// Quest-target transcode candidate status (mirrors models.TranscodeStatus).
export const TRANSCODE_STATUS = {
  none: 0,
  blue: 1,
  red: 2,
  orange: 3,
  green: 4,
} as const

// Selectable output profiles (mirrors models.TranscodeTargets(), in UI order).
export const TRANSCODE_TARGETS = [
  { id: 'metaquest2_high', label: 'Meta Quest 2 (high, HEVC L6.1)', hint: 'HEVC · L6.1 · keeps resolution' },
  { id: 'metaquest2_medium', label: 'Meta Quest 2 (medium, HEVC L5.2)', hint: 'HEVC · L5.2 · ≤4096 wide' },
  { id: 'metaquest2_low', label: 'Meta Quest 2 (low, HEVC L5.1)', hint: 'HEVC · L5.1 · ≤4096 · may halve fps' },
  { id: 'metaquest3', label: 'Meta Quest 3', hint: 'HEVC · L6.1 · wider limits' },
] as const

// Human label for a target device key (for tooltips), e.g.
// "metaquest2_high" → "Meta Quest 2 (high)".
export function transcodeTargetLabel(id: string): string {
  const t = TRANSCODE_TARGETS.find((t) => t.id === id)
  if (t) return t.label
  // Fallback: humanize the key.
  return id
    .replace(/^metaquest/, 'Meta Quest ')
    .replace(/_high/, ' (high)')
    .replace(/_medium/, ' (medium)')
    .replace(/_low/, ' (low)')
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

// hasTranscodableCandidate reports whether a scene has at least one
// non-transcode red/orange video file (i.e. the "Transcode to Optimize"
// button should be offered).
export function hasTranscodableCandidate(files: File[] | null | undefined): boolean {
  return (files ?? []).some(
    (f) => f.type === 'video' && !f.filename.startsWith('XBVR_transcode_') && (f.transcode_status === 2 || f.transcode_status === 3)
  )
}
