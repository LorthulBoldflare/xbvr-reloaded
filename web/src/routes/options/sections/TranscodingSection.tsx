import { useEffect, useState } from 'react'
import { useMutation, useQuery } from '@tanstack/react-query'
import { api } from '../../../api/client'
import type { ConnectedWorker, FFmpegInfo, TranscodeQueueItem, TranscodeQueueStatus } from '../../../api/types'
import { useOptionsState } from '../../../api/hooks'
import { useToastStore } from '../../../store/toasts'
import { Toggle } from '../../../components/Toggle'
import { formatEta } from '../../../lib/transcode'
import { SectionCard, Field, SaveButton, btnCls, inputCls } from '../common'

// Transcoding settings + ffmpeg info + queue control. Transcoding is always
// enabled (classification + manual transcodes work regardless); this selects
// the default target device, the on-match auto-enqueue toggle, and exposes
// the cron schedule under Task Schedules.
export function TranscodingSection() {
  const { data: state } = useOptionsState()
  const toast = useToastStore.getState()

  const { data: status } = useQuery({
    queryKey: ['transcodeStatus'],
    queryFn: () => api.get<TranscodeQueueStatus>('/task/transcode/status'),
    refetchInterval: (query) => ((query.state.data as TranscodeQueueStatus | undefined)?.running ?? false) ? 2000 : false
  })
  const q = status

  // Per-variant items with live progress; polled while the queue is busy.
  // Retained-but-idle items (queued after a stop) cannot change until the
  // next run starts, and the run state is tracked by the status query —
  // so a non-empty idle queue does not need its own 2s poll.
  const { data: queueItems } = useQuery({
    queryKey: ['transcodeQueue'],
    queryFn: () => api.get<TranscodeQueueItem[]>('/task/transcode/queue'),
    refetchInterval: (query) => {
      const s = status
      const items = (query.state.data as TranscodeQueueItem[] | undefined) ?? []
      if (s?.running || s?.stopping || items.some((i) => i.inFlight)) return 2000
      return false
    }
  })

  const { data: ffmpeg } = useQuery({
    queryKey: ['transcodeFfmpegInfo'],
    queryFn: () => api.get<FFmpegInfo>('/options/transcoding/ffmpeg-info'),
    staleTime: 60 * 1000
  })

  const [form, setForm] = useState({
    targetDevice: 'metaquest3',
    transcodeOnMatch: true,
    ignoreAlpha: false,
    autoLaunch: true
  })

  useEffect(() => {
    const t = state?.config?.library?.transcoding
    if (t) {
      setForm({
        targetDevice: t.targetDevice,
        transcodeOnMatch: t.transcodeOnMatch,
        ignoreAlpha: t.ignoreAlpha,
        autoLaunch: t.autoLaunch ?? true
      })
    }
  }, [state?.config?.library?.transcoding])

  const { data: workers } = useQuery({
    queryKey: ['transcodeWorkers'],
    queryFn: () => api.get<ConnectedWorker[]>('/task/transcode/workers'),
    refetchInterval: 5000
  })

  const save = useMutation({
    mutationFn: () => api.put('/options/transcoding', form),
    onSuccess: () => toast.success('Transcoding settings saved — a restart is required for schedule changes to take effect')
  })

  const targets = ffmpeg?.targets ?? []

  const selected = targets.find((t) => t.device === form.targetDevice)

  return (
    <div className="space-y-4">
      <SectionCard title="Transcoding">
        <div className="grid max-w-lg grid-cols-1 gap-3">
          <Field label="Default target device">
            <select
              value={form.targetDevice}
              onChange={(e) => setForm({ ...form, targetDevice: e.target.value })}
              className={inputCls}
            >
              {targets.map((t) => (
                <option key={t.device} value={t.device}>
                  {t.label}
                </option>
              ))}
            </select>
            <p className="mt-1 text-xs text-muted">
              {selected?.hint}
            </p>
          </Field>
          <Toggle
            checked={form.transcodeOnMatch}
            onChange={(v) => setForm({ ...form, transcodeOnMatch: v })}
            label="Transcode on Match — enqueue a transcode when a file is matched to a scene (if it is a red/orange candidate)"
          />
          <Toggle
            checked={form.ignoreAlpha}
            onChange={(v) => setForm({ ...form, ignoreAlpha: v })}
            label="Ignore alpha on transcodes — drop alpha planes (ffprobe yuva* streams; treat them as opaque on the fast nv12/p010le path). Packed-alpha sources (SLR passthrough/mkx) keep their alpha in-frame either way; with this off, yuva streams need an alpha-capable HEVC encoder (no mainstream build has one) or they are skipped."
          />
          <Toggle
            checked={form.autoLaunch}
            onChange={(v) => setForm({ ...form, autoLaunch: v })}
            label="Launch local transcoder when none is connected — start xbvr-transcoder next to this binary with localhost URL and the transcoder token"
          />
          <p className="text-xs text-muted">
            Files are classified (red / orange / green) against this device. Encoding runs on a connected transcoder,
            which chooses the scaler and how many jobs to run at once. Manual transcodes pick their own device at the
            button; the cron schedule lives in <em>Task Schedules</em>.
          </p>
        </div>
        <div className="mt-3">
          <SaveButton onClick={() => save.mutate()} pending={save.isPending} />
        </div>
      </SectionCard>

      <SectionCard title="Transcoders">
        {(workers ?? []).length === 0 ? (
          <p className="text-xs text-muted">
            {form.autoLaunch ? (
              <>
                No transcoder connected yet. With auto-launch enabled, XBVR starts{' '}
                <code className="font-mono">xbvr-transcoder</code> locally when none is attached.
              </>
            ) : (
              <>
                No transcoder connected. Start <code className="font-mono">xbvr-transcoder</code> with{' '}
                <code className="font-mono">XBVR_URL</code> and{' '}
                <code className="font-mono">XBVR_TRANSCODER_TOKEN</code> (shown under Authentication).
              </>
            )}{' '}
            For a remote worker whose library folder is mounted elsewhere, pass{' '}
            <code className="font-mono">-directory &lt;dir on xbvr&gt;=&lt;dir on transcoder&gt;</code> once per mount.
            Windows paths work on either side.
          </p>
        ) : (
          <div className="space-y-2">
            {(workers ?? []).map((w) => (
              <div key={w.clientId} className="rounded-lg border border-line bg-surface-2 px-3 py-2 text-xs">
                <div className="font-medium text-fg">
                  {w.clientId}
                  {w.version ? <span className="ml-2 font-mono font-normal text-muted">{w.version}</span> : null}
                </div>
                <div className="text-muted">
                  {w.activeJobs} active · seen {new Date(w.lastSeen).toLocaleTimeString()}
                </div>
                {w.ffmpegVersion && <div className="mt-1 font-mono text-muted">{w.ffmpegVersion}</div>}
                {w.ffmpegPath && <div className="font-mono text-muted">{w.ffmpegPath}</div>}
              </div>
            ))}
          </div>
        )}
      </SectionCard>

      <SectionCard title="Target output profile">
        {selected && (
          <div className="space-y-1 text-xs text-muted">
            <div className="text-fg font-medium">{selected.label}</div>
            <div>{selected.hint}</div>
            <div className="mt-1 border-t border-line pt-1">
              <span className="text-fg">Max height (Y-axis):</span> {selected.maxHeight}px
            </div>
            <div>
              <span className="text-fg">Target framerate:</span> {selected.targetFps} fps
            </div>
            <div><span className="text-fg">Codec:</span> H.265/HEVC, Main (8-bit) / Main 10 (10-bit)</div>
            <div>
              <span className="text-fg">Pixel formats:</span>{' '}
              {ffmpeg?.pixelFormats ? `SDR ${ffmpeg.pixelFormats.sdr}, HDR ${ffmpeg.pixelFormats.hdr}, alpha ${ffmpeg.pixelFormats.alpha}` : 'yuv420p / yuv420p10le'}
            </div>
            <div><span className="text-fg">Rate control:</span> ABR — target/ceiling/buffer scaled from the source pixel-rate (libx265 and HW encoders)</div>
            <div>
              <span className="text-fg">Alpha:</span>{' '}
              {form.ignoreAlpha
                ? 'alpha planes dropped (ignore alpha on); packed in-frame alpha is always kept'
                : 'packed in-frame alpha (passthrough/mkx) scales along inside the picture; yuva stream alpha is kept only with an alpha-capable encoder, else the transcode is skipped'}
            </div>
            <div><span className="text-fg">Audio:</span> AAC passthrough when already AAC, else AAC 256 kb/s</div>
          </div>
        )}
      </SectionCard>

      <SectionCard title="Queue">
        <div className="flex items-center gap-2">
          <button
            onClick={() => api.get('/task/transcode/run').then(() => toast.info('Transcode queue started'))}
            className={btnCls}
          >
            Start
          </button>
          <button
            onClick={() => api.get('/task/transcode/stop').then(() => toast.info('Stopping…'))}
            className={btnCls}
          >
            Stop
          </button>
          {q && (
            <span className="text-sm text-muted">
              {q.running
                ? `Running: ${q.completed}/${q.total} (${q.currentScene})`
                : q.stopping
                  ? 'Stopping…'
                  : 'Not running'}
            </span>
          )}
        </div>
        {q && q.total > 0 && (
          <div className="mt-2 h-2 max-w-md overflow-hidden rounded-full bg-surface-3">
            <div className="h-full bg-accent transition-all" style={{ width: `${(q.completed / q.total) * 100}%` }} />
          </div>
        )}
        {(queueItems ?? []).length > 0 && (
          <div className="mt-3 max-w-lg space-y-1.5">
            {(queueItems ?? []).map((it) => (
              <div
                key={`${it.fileId}:${it.device}`}
                className="rounded-lg border border-line bg-surface-2 px-3 py-2"
              >
                <div className="flex items-center justify-between gap-2 text-xs">
                  <span className="min-w-0 truncate font-medium text-fg">
                    {it.sceneId} → {it.label}
                  </span>
                  <span className="shrink-0 text-muted">
                    {it.failed
                      ? 'failed'
                      : it.inFlight
                        ? `${it.percent.toFixed(0)}%${it.speed ? ` · ${it.speed}` : ''}${formatEta(it.etaSeconds) ? ` · ${formatEta(it.etaSeconds)} left` : ''}`
                        : 'queued'}
                  </span>
                </div>
                {it.inFlight && (
                  <div className="mt-1.5 h-1 overflow-hidden rounded-full bg-surface-3">
                    <div
                      className="h-full bg-accent transition-all"
                      style={{ width: `${Math.min(100, Math.max(0, it.percent))}%` }}
                    />
                  </div>
                )}
              </div>
            ))}
          </div>
        )}
      </SectionCard>
    </div>
  )
}
