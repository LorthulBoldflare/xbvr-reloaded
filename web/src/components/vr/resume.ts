/*
 * Resume-position persistence for the VR player, stored in localStorage.
 * Keyed by scene_id when the file is matched to a scene, else by file id.
 * (DeoVR/HereSphere keep progress client-side too; this mirrors that.)
 */
const KEY = 'xbvr-vr-resume'
const MAX_ENTRIES = 200

export interface ResumeEntry {
  position: number
  duration: number
  updated: number
}

export function resumeKey(sceneId: string | undefined, fileId: number): string {
  return sceneId && sceneId.length > 0 ? sceneId : `file-${fileId}`
}

function readMap(): Record<string, ResumeEntry> {
  try {
    const raw = localStorage.getItem(KEY)
    if (!raw) return {}
    const parsed = JSON.parse(raw)
    return parsed && typeof parsed === 'object' ? parsed : {}
  } catch {
    return {}
  }
}

function writeMap(map: Record<string, ResumeEntry>) {
  try {
    // Prune to the newest MAX_ENTRIES.
    const keys = Object.keys(map)
    if (keys.length > MAX_ENTRIES) {
      keys
        .sort((a, b) => (map[a].updated || 0) - (map[b].updated || 0))
        .slice(0, keys.length - MAX_ENTRIES)
        .forEach((k) => delete map[k])
    }
    localStorage.setItem(KEY, JSON.stringify(map))
  } catch {
    // storage full / private mode — resume is best-effort
  }
}

export function loadResume(key: string): ResumeEntry | null {
  return readMap()[key] ?? null
}

export function saveResume(key: string, position: number, duration: number) {
  if (!isFinite(position) || position <= 0) return
  const map = readMap()
  map[key] = { position, duration, updated: Date.now() }
  writeMap(map)
}

// A position is worth restoring when it is meaningfully into the video and
// not (near) the end.
export function shouldResume(e: ResumeEntry | null, duration: number): e is ResumeEntry {
  if (!e) return false
  const d = duration > 0 ? duration : e.duration
  return e.position > 10 && (d <= 0 || e.position < d - 15)
}
