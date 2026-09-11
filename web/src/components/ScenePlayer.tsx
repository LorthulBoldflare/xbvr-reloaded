import { useEffect, useRef, useState } from 'react'
import type { File } from '../api/types'
import { getImageURL } from '../lib/image'
import { WebXRPlayer } from './vr/WebXRPlayer'
import { GogglesIcon } from './icons'

/*
 * ScenePlayer — flat <video> playback of a scene file, with an optional
 * in-component VR (WebXR) toggle that swaps the flat player for the embedded
 * A-Frame WebXRPlayer view.
 *
 * REPLACEABLE SEAM: this component owns the actual media element. Callers
 * only pass a file + optional poster and receive time updates. The VR view is
 * an internal swap (WebXRPlayer) keeping the props interface unchanged — no
 * caller changes needed.
 */
export function ScenePlayer({
  file,
  poster,
  posterContext = 'scene-0',
  onTimeUpdate,
  className = '',
  sceneId
}: {
  file: File | null
  poster?: string
  // image proxy context for the poster, e.g. sceneContext(scene.scene_id)
  posterContext?: string
  className?: string
  // Called with the current playback position (seconds); used by the
  // cuepoint editor's "current time" button.
  onTimeUpdate?: (t: number) => void
  // String scene_id — enables scene-bound VR controls (cuepoints, rating,
  // flags) and scene-keyed resume. Omit on the file page (unmatched files).
  sceneId?: string
}) {
  const videoRef = useRef<HTMLVideoElement>(null)
  const [lastSkip, setLastSkip] = useState<number | null>(null)
  const [immersiveMode, setImmersiveMode] = useState<'ar' | 'vr' | null>(null)
  const [immersivePlayer, setImmersivePlayer] = useState(false)

  // Prefer camera passthrough when available. A device gets exactly one entry
  // mode: AR if supported, otherwise VR. Either immersive capability opens the
  // embedded XR player instead of the flat player on scene load.
  useEffect(() => {
    const xr = (navigator as any).xr
    if (!xr?.isSessionSupported) return
    let cancelled = false
    Promise.all([
      xr.isSessionSupported('immersive-ar').catch(() => false),
      xr.isSessionSupported('immersive-vr').catch(() => false)
    ]).then(([ar, vr]: boolean[]) => {
      if (cancelled) return
      const mode = ar ? 'ar' : vr ? 'vr' : null
      setImmersiveMode(mode)
      if (mode) setImmersivePlayer(true)
    })
    return () => {
      cancelled = true
    }
  }, [])

  useEffect(() => {
    // Load a new source when the file changes.
    videoRef.current?.load()
  }, [file?.id])

  useEffect(() => {
    const v = videoRef.current
    if (!v || !onTimeUpdate) return
    const cb = () => onTimeUpdate(v.currentTime)
    v.addEventListener('timeupdate', cb)
    return () => v.removeEventListener('timeupdate', cb)
  }, [onTimeUpdate])

  const skip = (secs: number) => {
    const v = videoRef.current
    if (!v) return
    v.currentTime = Math.max(0, Math.min(v.duration || Infinity, v.currentTime + secs))
    setLastSkip(secs)
  }

  if (!file) return null

  const SKIPS = [-300, -120, -60, -30, -10, -5, 5, 10, 30, 60, 120, 300]

  return (
    <div className={className}>
      {immersivePlayer && immersiveMode ? (
        <WebXRPlayer file={file} sceneId={sceneId} immersiveMode={immersiveMode} onTimeUpdate={onTimeUpdate} onExitVRMode={() => setImmersivePlayer(false)} />
      ) : (
        <video
          ref={videoRef}
          controls
          playsInline
          poster={poster ? getImageURL(poster, '700,fit', posterContext) : undefined}
          className="w-full rounded-xl bg-black"
        >
          <source src={`/api/dms/file/${file.id}?dnt=true`} />
        </video>
      )}
      <div className="mt-1.5 flex flex-wrap justify-center gap-1">
        {!immersivePlayer &&
          SKIPS.map((s) => (
            <button
              key={s}
              onClick={() => skip(s)}
              className={`rounded px-1.5 py-0.5 font-mono text-[11px] ${
                lastSkip === s ? 'bg-accent text-white' : 'bg-surface-3 text-muted hover:text-fg'
              }`}
            >
              {s > 0 ? `+${s}` : s}
            </button>
          ))}
        <button
          onClick={() => immersiveMode && setImmersivePlayer((v) => !v)}
          disabled={!immersiveMode}
          className={`flex items-center gap-1 rounded px-1.5 py-0.5 font-mono text-[11px] ${
            immersivePlayer ? 'bg-accent text-white' : 'bg-surface-3 text-muted hover:text-fg'
          }`}
          title={immersivePlayer ? 'Back to flat player' : immersiveMode ? `View in ${immersiveMode.toUpperCase()} (WebXR)` : 'WebXR unavailable'}
        >
          <GogglesIcon className="h-3.5 w-3.5" />
          {immersivePlayer ? 'Flat' : immersiveMode?.toUpperCase() ?? 'XR'}
        </button>
      </div>
    </div>
  )
}
