import type { VRMediaIdentity, VRPlayerEvent, VRPlayerEventSource, VRSettingsSnapshot } from './events'
import type { VideoPerformanceSample, XRPerformanceSample } from './performance'

type Sample = {
  atOffsetMs: number
  partial: boolean
  actualFps: number | null
  averageFrameMs: number | null
  p95FrameMs: number | null
  worstFrameMs: number | null
  frameCount: number | null
  elapsedMs: number | null
  presentedFps: number | null
  skippedPresentedFrames: number | null
  droppedFrames: number | null
  totalFrames: number | null
  droppedRatio: number | null
  processingMs: number | null
}

type Timeline = {
  sequence: number
  kind: 'playing' | 'buffering'
  startOffsetMs: number
  endOffsetMs: number
  mediaTimeStartSec: number
  mediaTimeEndSec: number
  startReason: string
  endReason: string
  settings: VRSettingsSnapshot | null
  performance: Record<string, number | null> | null
  transfer: {
    source: 'buffer_growth'
    estimated: true
    bytes: null
    durationMs: number
    bitsPerSecond: null
    bufferedGainSec: number
    fillRate: number | null
    requestCount: 0
    unavailableReason: string
  } | null
  samples: Sample[]
  droppedSamples: number
  bufferStart?: number
  bufferEnd?: number
}

type Epoch = {
  generation: number
  playbackId: string
  startOffsetMs: number
  endOffsetMs: number
  endReason: 'source_change' | 'xr_end' | 'unmount' | 'media_error'
  media: VRMediaIdentity
  timelines: Timeline[]
}

const finite = (value: number | null | undefined): number | null => value != null && Number.isFinite(value) ? value : null

export class PlaybackTraceController {
  private unsubscribe: (() => void) | null
  private report: any = null
  private epoch: Epoch | null = null
  private timeline: Timeline | null = null
  private settings: VRSettingsSnapshot | null = null
  private mediaTime = 0
  private playIntent = false
  private seeking = false
  private terminal = false
  private submitTimer: number | null = null
  private pendingTerminal: { reason: string; completed: boolean; at: number } | null = null
  private lastEventOffsetMs = 0

  constructor(private source: VRPlayerEventSource) {
    this.unsubscribe = source.subscribe((event) => this.onEvent(event))
  }

  dispose() {
    if (this.report && !this.terminal) this.finish('unmount_timeout', false, performance.now())
    this.unsubscribe?.()
    this.unsubscribe = null
  }

  private onEvent(event: VRPlayerEvent) {
    const data: any = event.data
    if (this.epoch && event.type !== 'media_changed' && event.type !== 'xr_entered' && event.mediaGeneration !== this.epoch.generation) return
    this.lastEventOffsetMs = Math.max(this.lastEventOffsetMs, event.atOffsetMs)
    if (this.pendingTerminal) this.pendingTerminal.at = Math.max(this.pendingTerminal.at, event.atOffsetMs)
    if ('mediaTime' in data && Number.isFinite(data.mediaTime)) this.mediaTime = data.mediaTime
    switch (event.type) {
      case 'xr_entered':
        this.start(event)
        break
      case 'media_changed':
        if (this.report) this.changeMedia(event.atOffsetMs, data.media)
        break
      case 'play_requested':
        this.playIntent = true
        break
      case 'playback_playing':
        this.playIntent = true
        this.seeking = false
        this.open('playing', event.atOffsetMs, 'media_playing')
        break
      case 'playback_waiting':
        if (this.playIntent && !this.seeking) this.open('buffering', event.atOffsetMs, 'media_waiting')
        break
      case 'playback_seeking':
        this.seeking = true
        this.close(event.atOffsetMs, 'seeking')
        break
      case 'playback_seeked':
        this.seeking = false
        break
      case 'playback_paused':
        this.playIntent = false
        this.close(event.atOffsetMs, 'paused')
        break
      case 'playback_ended':
        this.playIntent = false
        this.close(event.atOffsetMs, 'ended')
        break
      case 'playback_error':
        this.close(event.atOffsetMs, 'media_error')
        break
      case 'playback_looped':
        if (this.timeline?.kind === 'playing') {
          this.close(event.atOffsetMs, 'loop')
          this.mediaTime = data.to
          this.open('playing', event.atOffsetMs, 'loop')
        }
        break
      case 'buffer_progress':
        if (this.timeline?.kind === 'buffering') this.timeline.bufferEnd = data.bufferedEnd
        break
      case 'settings_effective':
        this.settings = data.settings
        if (this.timeline?.kind === 'playing' && !['recenter', 'msaa-next-session', 'render-scale'].includes(data.reason)) {
          this.close(event.atOffsetMs, `settings:${data.reason}`)
          this.open('playing', event.atOffsetMs, `settings:${data.reason}`)
        }
        break
      case 'performance_sample':
        this.addPerformance(event.atOffsetMs, data.xr, data.video)
        break
      case 'xr_end_requested':
        if (this.report) this.report.lifecycle.endRequestedOffsetMs = event.atOffsetMs
        break
      case 'xr_runtime_ended':
        if (this.report) this.report.lifecycle.runtimeEndedOffsetMs = event.atOffsetMs
        this.scheduleFinish('runtime_end', true, event.atOffsetMs)
        break
      case 'xr_application_exited':
        if (this.report) this.report.lifecycle.applicationExitedOffsetMs = event.atOffsetMs
        if (this.pendingTerminal) this.pendingTerminal.at = Math.max(this.pendingTerminal.at, event.atOffsetMs)
        else this.scheduleFinish('application_exit', true, event.atOffsetMs)
        break
      case 'page_hidden':
        this.finish('pagehide', false, event.atOffsetMs, true)
        break
      case 'player_disposed':
        if (this.report) this.report.lifecycle.disposedOffsetMs = event.atOffsetMs
        if (!this.terminal) this.finish('unmount_timeout', false, event.atOffsetMs)
        break
    }
  }

  private start(event: VRPlayerEvent<'xr_entered'>) {
    if (this.report && !this.terminal) this.finish('unmount_timeout', false, event.atOffsetMs)
    const data = event.data
    this.terminal = false
    this.lastEventOffsetMs = event.atOffsetMs
    this.playIntent = false
    this.seeking = false
    this.settings = data.settings
    this.report = {
      schemaVersion: 1,
      reportId: crypto.randomUUID(),
      xrSessionId: crypto.randomUUID(),
      timeOriginUnixMs: this.source.timeOriginUnixMs,
      traceStartOffsetMs: event.atOffsetMs,
      traceEndOffsetMs: event.atOffsetMs,
      sentAtUnixMs: Date.now(),
      completed: false,
      endReason: 'unmount_timeout',
      xr: {
        mode: data.mode,
        userAgent: navigator.userAgent.slice(0, 2048),
        referenceSpace: 'local-floor',
        enabledFeatures: data.enabledFeatures,
        supportedFrameRates: data.supportedFrameRates
      },
      lifecycle: {
        enteredOffsetMs: event.atOffsetMs,
        endRequestedOffsetMs: null,
        runtimeEndedOffsetMs: null,
        applicationExitedOffsetMs: null,
        disposedOffsetMs: null
      },
      mediaEpochs: [] as Epoch[]
    }
    this.openEpoch(data.media, event.atOffsetMs)
    console.info('[vr-trace] opened report', { reportId: this.report.reportId })
  }

  private openEpoch(media: VRMediaIdentity, at: number) {
    this.epoch = {
      generation: this.source.mediaGeneration,
      playbackId: crypto.randomUUID(),
      startOffsetMs: at,
      endOffsetMs: at,
      endReason: 'xr_end',
      media,
      timelines: []
    }
    this.report.mediaEpochs.push(this.epoch)
  }

  private changeMedia(at: number, media: VRMediaIdentity) {
    this.close(at, 'source_change')
    if (this.epoch) {
      this.epoch.endOffsetMs = at
      this.epoch.endReason = 'source_change'
    }
    this.openEpoch(media, at)
  }

  private open(kind: 'playing' | 'buffering', at: number, reason: string) {
    if (!this.report || this.terminal || !this.epoch) return
    if (this.timeline?.kind === kind) return
    this.close(at, reason)
    this.timeline = {
      sequence: this.report.mediaEpochs.reduce((n: number, epoch: Epoch) => n + epoch.timelines.length, 0) + 1,
      kind,
      startOffsetMs: at,
      endOffsetMs: at,
      mediaTimeStartSec: Math.max(0, this.mediaTime),
      mediaTimeEndSec: Math.max(0, this.mediaTime),
      startReason: reason,
      endReason: '',
      settings: kind === 'playing' ? this.settings : null,
      performance: null,
      transfer: null,
      samples: [],
      droppedSamples: 0,
      bufferStart: kind === 'buffering' ? this.mediaTime : undefined,
      bufferEnd: kind === 'buffering' ? this.mediaTime : undefined
    }
    console.info('[vr-trace] opened timeline', { kind, at })
  }

  private close(at: number, reason: string) {
    const timeline = this.timeline
    if (!timeline || !this.epoch) return
    timeline.endOffsetMs = Math.max(timeline.startOffsetMs, at)
    timeline.mediaTimeEndSec = Math.max(0, this.mediaTime)
    timeline.endReason = reason
    if (timeline.kind === 'buffering') {
      const gain = Math.max(0, (timeline.bufferEnd ?? timeline.mediaTimeEndSec) - (timeline.bufferStart ?? timeline.mediaTimeStartSec))
      const duration = timeline.endOffsetMs - timeline.startOffsetMs
      timeline.transfer = {
        source: 'buffer_growth', estimated: true, bytes: null, durationMs: duration,
        bitsPerSecond: null, bufferedGainSec: gain, fillRate: duration > 0 ? gain / (duration / 1000) : null,
        requestCount: 0, unavailableReason: 'byte timing unavailable'
      }
    }
    this.epoch.timelines.push(timeline)
    this.timeline = null
    console.info('[vr-trace] closed timeline', { kind: timeline.kind, reason, durationMs: timeline.endOffsetMs - timeline.startOffsetMs })
  }

  private addPerformance(at: number, xr: XRPerformanceSample, video: VideoPerformanceSample) {
    if (!this.timeline) return
    const sample: Sample = {
      atOffsetMs: at, partial: false,
      actualFps: finite(xr.actualFps), averageFrameMs: finite(xr.averageFrameMs), p95FrameMs: finite(xr.p95FrameMs),
      worstFrameMs: finite(xr.worstFrameMs), frameCount: finite(xr.frameCount), elapsedMs: finite(xr.elapsedMs),
      presentedFps: finite(video.presentedFps), skippedPresentedFrames: finite(video.skippedPresentedFrames),
      droppedFrames: finite(video.droppedFrames), totalFrames: finite(video.totalFrames), droppedRatio: finite(video.droppedRatio),
      processingMs: finite(video.processingMs)
    }
    if (this.timeline.samples.length < 64) this.timeline.samples.push(sample)
    else this.timeline.droppedSamples += 1
    const samples = this.timeline.samples
    const sum = (key: keyof Sample) => samples.reduce((n, s) => n + (typeof s[key] === 'number' ? s[key] as number : 0), 0)
    const totalFrames = sum('totalFrames')
    const dropped = sum('droppedFrames')
    this.timeline.performance = {
      actualFps: samples.length ? sum('actualFps') / samples.length : null,
      averageFrameMs: samples.length ? sum('averageFrameMs') / samples.length : null,
      p95FrameMsMax: Math.max(...samples.map((s) => s.p95FrameMs ?? 0)),
      worstFrameMs: Math.max(...samples.map((s) => s.worstFrameMs ?? 0)),
      frameCount: sum('frameCount'), elapsedMs: sum('elapsedMs'),
      presentedFps: samples.length ? sum('presentedFps') / samples.length : null,
      skippedPresentedFrames: sum('skippedPresentedFrames'), droppedFrames: dropped,
      totalFrames, droppedRatio: totalFrames > 0 ? dropped / totalFrames : null,
      processingMs: samples.length ? sum('processingMs') / samples.length : null
    }
  }

  private scheduleFinish(reason: string, completed: boolean, at: number) {
    if (this.submitTimer !== null || this.terminal) return
    this.pendingTerminal = { reason, completed, at }
    this.submitTimer = window.setTimeout(() => {
      this.submitTimer = null
      const pending = this.pendingTerminal
      this.pendingTerminal = null
      if (pending) this.finish(pending.reason, pending.completed, pending.at)
    }, 250)
  }

  private finish(reason: string, completed: boolean, at: number, beacon = false) {
    if (!this.report || this.terminal) return
    this.terminal = true
    if (this.submitTimer !== null) window.clearTimeout(this.submitTimer)
    this.submitTimer = null
    this.pendingTerminal = null
    const effectiveEnd = Math.max(at, this.lastEventOffsetMs, this.timeline?.endOffsetMs ?? 0, this.epoch?.endOffsetMs ?? 0)
    this.close(effectiveEnd, reason)
    if (this.epoch) {
      this.epoch.endOffsetMs = Math.max(this.epoch.startOffsetMs, effectiveEnd)
      this.epoch.endReason = reason === 'media_error' ? 'media_error' : reason === 'unmount_timeout' ? 'unmount' : 'xr_end'
    }
    this.report.traceEndOffsetMs = Math.max(this.report.traceStartOffsetMs, effectiveEnd)
    this.report.sentAtUnixMs = Date.now()
    this.report.completed = completed
    this.report.endReason = reason
    const report = this.report
    const body = JSON.stringify(report)
    const timelines = report.mediaEpochs.flatMap((epoch: Epoch) => epoch.timelines)
    const playedMs = timelines.filter((t: Timeline) => t.kind === 'playing').reduce((n: number, t: Timeline) => n + t.endOffsetMs - t.startOffsetMs, 0)
    console.info('[vr-trace] submitting report', { reportId: report.reportId, timelines: timelines.length, playedMs, bytes: body.length })
    this.report = null
    this.epoch = null
    this.timeline = null
    if (beacon && body.length <= 48 * 1024 && navigator.sendBeacon) {
      const queued = navigator.sendBeacon('/api/telemetry/playback', new Blob([body], { type: 'application/json' }))
      if (queued) return
    }
    void fetch('/api/telemetry/playback', {
      method: 'POST', credentials: 'same-origin', keepalive: true,
      headers: { 'Content-Type': 'application/json' }, body
    }).then(async (response) => {
      if (!response.ok) throw new Error(`${response.status} ${await response.text()}`)
      console.info('[vr-trace] report accepted', await response.json())
    }).catch((error) => console.warn('[vr-trace] submission failed', { reportId: report.reportId, error }))
  }
}
