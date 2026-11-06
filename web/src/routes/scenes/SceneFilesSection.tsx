import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useState } from 'react'
import { api } from '../../api/client'
import type { File, Scene, TranscodeQueueItem, TranscodeSceneResponse } from '../../api/types'
import { useOptionsState, useTranscodeTargets } from '../../api/hooks'
import { useToastStore } from '../../store/toasts'
import { formatDate, humanizeSeconds, prettyBytes } from '../../lib/format'
import { TRANSCODE_STATUS_META, transcodeTargetLabel } from '../../lib/transcode'
import { useUIStore } from '../../store/ui'
import { BoltIcon, ExternalLinkIcon, GogglesIcon, PlayIcon, PulseIcon, SubtitlesIcon, TrashIcon } from '../../components/icons'

// Mirrors the server's codecLevelLabel (HEVC packs 6.1 as 183, H.264 as 61).
function codecLevelLabel(codec: string, level: number): string {
  const c = codec.toLowerCase()
  if (c === 'hevc' || c === 'h265') return `L${Math.floor(level / 30)}.${Math.floor((level % 30) / 3)}`
  if (c === 'h264' || c === 'avc') return `L${Math.floor(level / 10)}.${level % 10}`
  return `L${level}`
}

// Files section of the scene page: video/script/subtitle/hsp rows with
// metadata; play/transcode/raw always available; select-script, unmatch and
// delete only in edit mode. The transcode action lives on the largest
// transcodable source file's row (the file it converts); one variant per
// quality level can be queued at a time.
export function SceneFilesSection({
  scene,
  editMode,
  onPlay
}: {
  scene: Scene
  editMode: boolean
  onPlay: (file: File) => void
}) {
  const queryClient = useQueryClient()
  const askConfirm = useUIStore((s) => s.askConfirm)
  const toast = useToastStore.getState()
  const { data: state } = useOptionsState()
  const configDevice = state?.config?.library?.transcoding?.targetDevice
  const targets = useTranscodeTargets()
  const [menuOpen, setMenuOpen] = useState(false)
  const files = [...(scene.file ?? [])].sort((a, b) => (a.type === 'video' ? -1 : b.type === 'video' ? 1 : 0))

  // The manual transcode source: the largest red/orange video that is not
  // itself a transcoded variant.
  const transcodeTarget = files
    .filter((f) => f.type === 'video' && !f.filename.startsWith('XBVR_transcode_') && (f.transcode_status === 2 || f.transcode_status === 3))
    .sort((a, b) => b.size - a.size)[0]

  // Queued / in-flight variants, for the per-quality markers in the menu.
  const { data: queueItems } = useQuery({
    queryKey: ['transcodeQueue'],
    queryFn: () => api.get<TranscodeQueueItem[]>('/task/transcode/queue'),
    staleTime: 2000,
    refetchInterval: menuOpen ? 3000 : false
  })

  const invalidate = () => {
    queryClient.invalidateQueries({ queryKey: ['scene'] })
    queryClient.invalidateQueries({ queryKey: ['sceneList'] })
    queryClient.invalidateQueries({ queryKey: ['transcodeQueue'] })
  }

  const selectScript = useMutation({
    mutationFn: (fileId: number) => api.post(`/scene/selectscript/${scene.id}`, { file_id: fileId }),
    onSuccess: invalidate
  })
  const unmatch = useMutation({
    mutationFn: (fileId: number) => api.post('/files/unmatch', { file_id: fileId }),
    onSuccess: invalidate
  })
  const deleteFile = useMutation({
    mutationFn: (fileId: number) => api.delete(`/files/file/${fileId}`),
    onSuccess: invalidate
  })
  const transcodeScene = useMutation({
    mutationFn: (device: string) => api.get<TranscodeSceneResponse>(`/task/transcode/scene/${scene.scene_id}?device=${device}`),
    onSuccess: (body, device) => {
      toast.success(`Queued transcode (${targets.find((t) => t.device === device)?.label ?? transcodeTargetLabel(device)}) → ${body?.output_filename ?? ''}`)
      invalidate()
    }
  })

  if (files.length === 0) {
    return <div className="text-sm text-muted">No files matched to this scene.</div>
  }

  return (
    <div className="space-y-1">
      {files.map((f) => (
        <div key={f.id} className="flex flex-wrap items-center gap-2 rounded-lg border border-line bg-surface-2 px-3 py-2">
          <span className="flex items-center gap-1 text-xs font-semibold uppercase text-muted">
            {f.type === 'video' && <PlayIcon />}
            {f.type === 'script' && <PulseIcon />}
            {f.type === 'hsp' && <GogglesIcon />}
            {f.type === 'subtitles' && <SubtitlesIcon />}
            {f.type}
          </span>
          {f.type === 'video' && f.transcode_status > 1 && TRANSCODE_STATUS_META[f.transcode_status] && (
            <span
              title={`Playback on ${configDevice ? transcodeTargetLabel(configDevice) : 'target'}: ${TRANSCODE_STATUS_META[f.transcode_status].label}`}
              className={`flex items-center gap-1 text-[11px] font-semibold ${TRANSCODE_STATUS_META[f.transcode_status].chip}`}
            >
              <span className={`inline-block h-2 w-2 rounded-full ${TRANSCODE_STATUS_META[f.transcode_status].dot}`} />
              {f.display_name && <span className="text-muted">{f.display_name}</span>}
            </span>
          )}
          <span className="min-w-0 flex-1">
            <span className="block truncate font-mono text-xs">{f.filename}</span>
            <span className="block truncate text-[11px] text-muted">{f.path}</span>
          </span>
          <span className="text-right text-[11px] text-muted">
            {prettyBytes(f.size)}
            {f.video_bitrate > 0 && ` @ ${(f.video_bitrate / 1e6).toFixed(1)} Mb/s`}
            {f.video_width > 0 && (
              <>
                {` · ${f.video_width}×${f.video_height}`}
                {f.video_codec_name && ` ${f.video_codec_name.toUpperCase()}`}
                {f.video_profile && ` ${f.video_profile}`}
                {f.video_level > 0 && ` · ${codecLevelLabel(f.video_codec_name, f.video_level)}`}
                {f.video_bit_depth > 0 && ` · ${f.video_bit_depth}-bit`}
                {f.video_color_transfer && ` · ${f.video_color_transfer}`}
                {f.video_avgfps_val > 0 && ` · ${f.video_avgfps_val.toFixed(0)} fps`}
              </>
            )}
            {f.projection && ` · ${f.projection}`}
            {f.duration > 0 && ` · ${humanizeSeconds(f.duration)}`}
            {` · ${formatDate(f.created_time)}`}
          </span>
          {transcodeTarget?.id === f.id && (
            <div className="relative">
              <button
                onClick={() => setMenuOpen((v) => !v)}
                disabled={transcodeScene.isPending}
                title="Transcode this file into a Quest-optimized variant"
                className="flex items-center gap-1 rounded-full border border-line px-2.5 py-1 text-xs font-semibold text-muted transition-colors hover:border-accent hover:text-accent"
              >
                <BoltIcon className="h-3.5 w-3.5" />
                Transcode▾
              </button>
              {menuOpen && (
                <>
                  <div className="fixed inset-0 z-10" onClick={() => setMenuOpen(false)} />
                  <div className="absolute right-0 top-full z-20 mt-1 w-64 rounded-xl border border-line bg-surface p-1 shadow-2xl">
                    {targets.map((t) => {
                      const queued = queueItems?.find((q) => q.fileId === f.id && q.device === t.device)
                      const exists = (scene.file ?? []).some((o) => o.filename.startsWith(`XBVR_transcode_${t.device}_`))
                      const blocked = !!queued || exists || transcodeScene.isPending
                      return (
                        <button
                          key={t.device}
                          disabled={blocked}
                          onClick={async () => {
                            setMenuOpen(false)
                            if (
                              await askConfirm({
                                title: `Transcode to ${t.label}?`,
                                message: `Converts ${f.filename} to ${t.hint}. The output is written next to the source.`,
                                confirmLabel: 'Transcode'
                              })
                            )
                              transcodeScene.mutate(t.device)
                          }}
                          className={`flex w-full items-center justify-between gap-2 rounded-lg px-2 py-1.5 text-left text-xs ${blocked ? 'cursor-not-allowed opacity-60' : 'hover:bg-surface-3'}`}
                        >
                          <span>
                            <span className={t.device === configDevice ? 'text-accent' : 'text-fg'}>{t.label}</span>
                            <span className="block text-[10px] text-muted">{t.hint}</span>
                          </span>
                          <span className="shrink-0 text-[10px] font-semibold">
                            {queued ? (
                              <span className="text-warn">{queued.inFlight ? 'running' : 'queued'}</span>
                            ) : exists ? (
                              <span className="text-ok">exists</span>
                            ) : null}
                          </span>
                        </button>
                      )
                    })}
                  </div>
                </>
              )}
            </div>
          )}
          {f.type === 'video' && (
            <button
              onClick={() => onPlay(f)}
              className="rounded-lg bg-accent px-2.5 py-1 text-xs font-semibold text-white"
            >
              Play
            </button>
          )}
          <a
            href={`/api/dms/file/${f.id}/${encodeURIComponent(f.filename)}`}
            target="_blank"
            rel="noreferrer"
            title="Open raw file (for external players)"
            className="flex items-center gap-1 rounded-lg border border-line px-2 py-1 text-xs text-muted hover:text-fg"
          >
            <ExternalLinkIcon />
            raw
          </a>
          {f.type === 'script' && (
            <button
              onClick={() => selectScript.mutate(f.id)}
              title="Select as the script for this scene"
              className={`rounded-lg border px-2 py-1 text-xs ${
                f.is_selected_script ? 'border-ok bg-ok/10 text-ok' : 'border-line text-muted hover:text-fg'
              }`}
            >
              {f.is_selected_script ? 'selected' : 'select script'}
            </button>
          )}
          {f.has_heatmap && (
            <img src={`/api/dms/heatmap/${f.id}`} alt="heatmap" className="h-4 w-24 rounded-full border border-line-strong" />
          )}
          {editMode && (
            <>
              <button
                onClick={async () => {
                  if (await askConfirm({ title: `Unmatch ${f.filename}?` })) unmatch.mutate(f.id)
                }}
                className="rounded-lg border border-line px-2 py-1 text-xs text-muted hover:text-fg"
              >
                unmatch
              </button>
              <button
                onClick={async () => {
                  if (
                    await askConfirm({
                      title: `Delete ${f.filename} from disk?`,
                      message: 'This removes the file from storage. This cannot be undone.',
                      danger: true
                    })
                  )
                    deleteFile.mutate(f.id)
                }}
                className="rounded-lg border border-line px-2 py-1 text-xs text-muted hover:text-danger"
                title="Delete from disk"
              >
                <TrashIcon />
              </button>
            </>
          )}
        </div>
      ))}
    </div>
  )
}
