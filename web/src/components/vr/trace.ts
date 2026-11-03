import type { VRMediaIdentity, VRPlayerEvent, VRPlayerEventSource, VRSettingsSnapshot } from './events'
import { meanFromTotal, ratePerSecond, type VideoPerformanceSample, type XRPerformanceSample } from './performance'
import { createTelemetrySession, persistTelemetryChunk, releaseTelemetrySession, triggerTelemetryUpload } from './telemetryOutbox'
import type { MediaEpochFragmentV3, PerformanceSummaryV3, PlaybackTelemetryChunkV3, SeekEventV2, TelemetryEndReason, TimelineSampleV3, TimelineV3, XRLifecycleV2 } from './telemetry'

const CHUNK_INTERVAL_MS = 60_000
const TERMINAL_COALESCE_MS = 250

type OpenTimeline = TimelineV3 & { bufferStart?: number; bufferEnd?: number }
type EpochState = {
  generation: number
  playbackId: string
  media: VRMediaIdentity
  fragmentStartOffsetMs: number
  startsEpoch: boolean
  pendingTimelines: TimelineV3[]
}

const finite = (value: number | null | undefined): number | null => value != null && Number.isFinite(value) ? value : null
const safeMediaTime = (value: number) => Number.isFinite(value) ? Math.max(0, value) : 0

export class PlaybackTraceController {
  private unsubscribe: (() => void) | null
  private queue = Promise.resolve()
  private sessionId: string | null = null
  private sessionStartOffsetMs = 0
  private chunkStartOffsetMs = 0
  private nextChunkSequence = 1
  private nextTimelineSequence = 1
  private epoch: EpochState | null = null
  private timeline: OpenTimeline | null = null
  private pendingSeeks: SeekEventV2[] = []
  private seekStart: { at: number; mediaTime: number } | null = null
  private settings: VRSettingsSnapshot | null = null
  private mediaTime = 0
  private playIntent = false
  private seeking = false
  private terminal = false
  private terminalRequested = false
  private dirtyLifecycle = false
  private intervalTimer: number | null = null
  private terminalTimer: number | null = null
  private pendingTerminal: { reason: TelemetryEndReason; at: number } | null = null
  private pendingChunk: PlaybackTelemetryChunkV3 | null = null
  private pendingContinuation: { kind: 'playing' | 'buffering'; at: number } | null = null
  private lastEventOffsetMs = 0
  private xr: PlaybackTelemetryChunkV3['xr'] | null = null
  private lifecycle: XRLifecycleV2 | null = null

  constructor(private source: VRPlayerEventSource, private flushPerformance?: () => number) {
    this.unsubscribe = source.subscribe((event) => {
      if (event.type === 'xr_runtime_ended' || event.type === 'xr_application_exited' || event.type === 'player_disposed') {
        this.terminalRequested = true
        if (this.intervalTimer !== null) window.clearTimeout(this.intervalTimer)
        this.intervalTimer = null
      }
      this.enqueue(() => this.onEvent(event))
    })
  }

  dispose() {
    if (this.sessionId && !this.terminal) {
      this.terminalRequested = true
      this.enqueue(() => this.scheduleFinish('unmount_timeout', performance.now()))
    }
    this.unsubscribe?.()
    this.unsubscribe = null
  }

  private enqueue(operation: () => void | Promise<void>) {
    this.queue = this.queue.then(operation).catch((error) => console.warn('[vr-telemetry] controller operation failed', error))
  }

  private async onEvent(event: VRPlayerEvent) {
    const data: any = event.data
    if (this.epoch && event.type !== 'media_changed' && event.type !== 'xr_entered' && event.mediaGeneration !== this.epoch.generation) return
    this.lastEventOffsetMs = Math.max(this.lastEventOffsetMs, event.atOffsetMs)
    if (this.pendingTerminal) this.pendingTerminal.at = Math.max(this.pendingTerminal.at, event.atOffsetMs)
    const previousMediaTime = this.mediaTime
    if (event.type !== 'playback_seeking' && 'mediaTime' in data && Number.isFinite(data.mediaTime)) this.mediaTime = data.mediaTime
    switch (event.type) {
      case 'xr_entered': await this.start(event); break
      case 'media_changed': if (this.sessionId && !this.terminal) await this.changeMedia(event.atOffsetMs, data.media, data.playbackId); break
      case 'play_requested':
        this.playIntent = true
        if (!this.timeline) this.open('buffering', event.atOffsetMs, 'play_requested')
        break
      case 'play_request_failed':
        this.playIntent = false
        this.close(event.atOffsetMs, 'play_request_failed')
        break
      case 'playback_playing': this.playIntent = true; this.seeking = false; this.open('playing', event.atOffsetMs, 'media_playing'); break
      case 'playback_waiting': if (this.playIntent && !this.seeking) this.open('buffering', event.atOffsetMs, 'media_waiting'); break
      case 'playback_seeking':
        this.seeking = true
        this.seekStart ??= { at: event.atOffsetMs, mediaTime: safeMediaTime(previousMediaTime) }
        this.close(event.atOffsetMs, 'seeking')
        this.mediaTime = safeMediaTime(data.mediaTime)
        if (this.playIntent) this.open('buffering', event.atOffsetMs, 'media_seeking')
        break
      case 'playback_seeked': this.completeSeek(event.atOffsetMs, data.mediaTime); this.seeking = false; break
      case 'playback_time_updated': break
      case 'scrub_started':
        this.seekStart = { at: event.atOffsetMs, mediaTime: safeMediaTime(data.mediaTime) }
        break
      case 'scrub_committed': break
      case 'playback_paused': this.playIntent = false; this.close(event.atOffsetMs, 'paused'); break
      case 'playback_ended': this.playIntent = false; this.close(event.atOffsetMs, 'ended'); break
      case 'playback_error': this.close(event.atOffsetMs, 'media_error'); this.scheduleFinish('media_error', event.atOffsetMs); break
      case 'playback_looped':
        if (this.timeline?.kind === 'playing') { this.close(event.atOffsetMs, 'loop'); this.mediaTime = data.to; this.open('playing', event.atOffsetMs, 'loop') }
        break
      case 'buffer_progress': if (this.timeline?.kind === 'buffering') this.timeline.bufferEnd = data.bufferedEnd; break
      case 'settings_effective':
        this.settings = data.settings
        if (this.timeline?.kind === 'playing' && !['recenter', 'msaa-next-session', 'render-scale'].includes(data.reason)) {
          this.close(event.atOffsetMs, `settings:${data.reason}`)
          this.open('playing', event.atOffsetMs, `settings:${data.reason}`)
        }
        break
      case 'performance_sample': this.addPerformance(event.atOffsetMs, data.xr, data.video); break
      case 'xr_end_requested': if (this.lifecycle) { this.lifecycle.endRequestedOffsetMs = event.atOffsetMs; this.dirtyLifecycle = true }; break
      case 'xr_runtime_ended':
        if (this.lifecycle) { this.lifecycle.runtimeEndedOffsetMs = event.atOffsetMs; this.dirtyLifecycle = true }
        this.scheduleFinish('runtime_end', event.atOffsetMs)
        break
      case 'xr_application_exited':
        if (this.lifecycle) { this.lifecycle.applicationExitedOffsetMs = event.atOffsetMs; this.dirtyLifecycle = true }
        this.scheduleFinish(this.pendingTerminal?.reason ?? 'application_exit', event.atOffsetMs)
        break
      case 'page_hidden': await this.checkpoint(event.atOffsetMs); break
      case 'player_disposed':
        if (this.lifecycle) { this.lifecycle.disposedOffsetMs = event.atOffsetMs; this.dirtyLifecycle = true }
        this.scheduleFinish(this.pendingTerminal?.reason ?? 'unmount_timeout', event.atOffsetMs)
        break
    }
  }

  private async start(event: VRPlayerEvent<'xr_entered'>) {
    if (this.sessionId && !this.terminal) await this.finish('unmount_timeout', event.atOffsetMs)
    const xr: PlaybackTelemetryChunkV3['xr'] = {
      mode: event.data.mode, userAgent: navigator.userAgent.slice(0, 2048), referenceSpace: 'local-floor',
      enabledFeatures: event.data.enabledFeatures.slice(0, 64), supportedFrameRates: event.data.supportedFrameRates.filter(Number.isFinite).slice(0, 32)
    }
    await this.startSession(event.atOffsetMs, event.data.media, event.data.playbackId, xr, event.data.settings, true)
  }

  private scheduleInterval() {
    if (this.intervalTimer !== null) window.clearTimeout(this.intervalTimer)
    if (!this.sessionId || this.terminalRequested) return
    const boundary = this.chunkStartOffsetMs + CHUNK_INTERVAL_MS
    if (this.pendingChunk) {
      this.intervalTimer = window.setTimeout(() => {
        this.intervalTimer = null
        const actualBoundary = this.flushPerformance?.() ?? performance.now()
        this.enqueue(async () => { try { await this.flush(actualBoundary, 'interval', false) } finally { this.scheduleInterval() } })
      }, 1000)
      return
    }
    this.intervalTimer = window.setTimeout(() => {
      this.intervalTimer = null
      if (this.terminalRequested) return
      const actualBoundary = this.flushPerformance?.() ?? performance.now()
      this.enqueue(async () => {
        if (this.terminalRequested) return
        try { await this.flush(actualBoundary, 'interval', false) } finally { this.scheduleInterval() }
      })
    }, Math.max(0, boundary - performance.now()))
  }

  private openEpoch(media: VRMediaIdentity, playbackId: string, at: number) {
    this.epoch = { generation: this.source.mediaGeneration, playbackId, media: { ...media }, fragmentStartOffsetMs: at, startsEpoch: true, pendingTimelines: [] }
  }

  private async changeMedia(at: number, media: VRMediaIdentity, playbackId: string) {
    const xr = this.xr
    const settings = this.settings
    const expectsPlayback = this.playIntent
    if (!xr || !settings) return
    await this.finish('media_change', at)
    await this.startSession(at, media, playbackId, xr, settings, expectsPlayback)
  }

  private open(kind: 'playing' | 'buffering', at: number, reason: string) {
    if (!this.sessionId || this.terminal || !this.epoch) return
    if (this.timeline?.kind === kind) return
    this.close(at, reason)
    this.timeline = {
      timelineId: crypto.randomUUID(), sequence: this.nextTimelineSequence++, kind, startOffsetMs: at, endOffsetMs: at,
      mediaTimeStartSec: safeMediaTime(this.mediaTime), mediaTimeEndSec: safeMediaTime(this.mediaTime), startReason: reason, endReason: '',
      settings: kind === 'playing' && this.settings ? { ...this.settings } : null, performance: null, transfer: null, samples: [], droppedSamples: 0,
      bufferStart: kind === 'buffering' ? this.mediaTime : undefined, bufferEnd: kind === 'buffering' ? this.mediaTime : undefined
    }
  }

  private close(at: number, reason: string) {
    const timeline = this.timeline
    if (!timeline || !this.epoch) return
    timeline.endOffsetMs = Math.max(timeline.startOffsetMs, at)
    timeline.mediaTimeEndSec = safeMediaTime(this.mediaTime)
    timeline.endReason = reason
    if (timeline.kind === 'buffering') {
      const gain = Math.max(0, (timeline.bufferEnd ?? timeline.mediaTimeEndSec) - (timeline.bufferStart ?? timeline.mediaTimeStartSec))
      const duration = timeline.endOffsetMs - timeline.startOffsetMs
      timeline.transfer = { source: 'buffer_growth', estimated: true, bytes: null, durationMs: duration, bitsPerSecond: null, bufferedGainSec: gain, fillRate: duration > 0 ? gain / (duration / 1000) : null, requestCount: 0, unavailableReason: 'resource timing unavailable' }
    }
    if (timeline.endOffsetMs > timeline.startOffsetMs) {
      const { bufferStart: _bufferStart, bufferEnd: _bufferEnd, ...persisted } = timeline
      this.epoch.pendingTimelines.push(persisted)
    }
    this.timeline = null
  }

  private completeSeek(at: number, destination: number) {
    if (!this.seekStart || !this.epoch) return
    const from = this.seekStart.mediaTime
    const to = safeMediaTime(destination)
    const delta = to - from
    this.pendingSeeks.push({ seekId: crypto.randomUUID(), generation: this.epoch.generation, atOffsetMs: at, fromMediaTimeSec: from, toMediaTimeSec: to, direction: delta > 0 ? 'forward' : delta < 0 ? 'backward' : 'none', distanceSec: Math.abs(delta) })
    this.seekStart = null
  }

  private addPerformance(at: number, xr: XRPerformanceSample, video: VideoPerformanceSample) {
    // Only playing spans describe playback health. Buffering windows are
    // flushed at boundaries but discarded here so they neither pollute the
    // 64-sample detail budget nor emit webxr.performance_sample events under
    // webxr.buffering spans.
    if (this.timeline?.kind !== 'playing') return
    if (xr.windowStartOffsetMs < this.timeline.startOffsetMs || (xr.windowEndOffsetMs > this.timeline.endOffsetMs && this.timeline.endOffsetMs > this.timeline.startOffsetMs)) return
    const sample: TimelineSampleV3 = {
      windowStartOffsetMs: xr.windowStartOffsetMs, windowEndOffsetMs: xr.windowEndOffsetMs, partial: xr.partial,
      xrCallbackCount: xr.callbackCount, xrElapsedMs: xr.elapsedMs, xrCallbackRateHz: xr.callbackRateHz,
      xrFrameIntervalSumMs: xr.frameIntervalSumMs, xrFrameIntervalMeanMs: xr.frameIntervalMeanMs,
      xrFrameIntervalP95Ms: xr.frameIntervalP95Ms, xrFrameIntervalMaxMs: xr.frameIntervalMaxMs,
      xrExcludedIntervalCount: xr.excludedIntervalCount, xrWindowContinuous: xr.continuous,
      videoElapsedMs: video.elapsedMs, videoPresentedFrameCount: video.presentedFrameCount,
      videoPresentedFrameRateHz: finite(video.presentedFrameRateHz), rvfcCallbackCount: video.rvfcCallbackCount,
      rvfcCallbackRateHz: finite(video.rvfcCallbackRateHz), coalescedCallbackCount: video.coalescedCallbackCount,
      totalVideoFrames: finite(video.totalVideoFrames), droppedVideoFrames: finite(video.droppedVideoFrames),
      droppedRatio: finite(video.droppedRatio), playbackQualityAvailable: video.playbackQualityAvailable,
      playbackQualityCounterReset: video.playbackQualityCounterReset,
      decodeProcessingDurationSumMs: video.processingDurationSumMs, decodeProcessingSampleCount: video.processingSampleCount,
      decodeProcessingDurationMeanMs: finite(video.processingDurationMeanMs)
    }
    if (this.timeline.samples.length < 64) this.timeline.samples.push(sample)
    else this.timeline.droppedSamples += 1
    const p = this.timeline.performance ?? {
      xrCallbackCount: 0, xrElapsedMs: 0, xrCallbackRateHz: null, xrFrameIntervalSumMs: 0, xrFrameIntervalMeanMs: null,
      xrFrameIntervalP95MsMax: null, xrFrameIntervalMaxMs: null, xrExcludedIntervalCount: 0,
      videoElapsedMs: 0, videoPresentedFrameCount: 0, videoPresentedFrameRateHz: null, rvfcCallbackCount: 0,
      rvfcCallbackRateHz: null, coalescedCallbackCount: 0, totalVideoFrames: 0, droppedVideoFrames: 0,
      droppedRatio: null, decodeProcessingDurationSumMs: 0, decodeProcessingSampleCount: 0, decodeProcessingDurationMeanMs: null
    } satisfies PerformanceSummaryV3
    p.xrCallbackCount += sample.xrCallbackCount
    p.xrElapsedMs += sample.xrElapsedMs
    p.xrFrameIntervalSumMs += sample.xrFrameIntervalSumMs
    p.xrExcludedIntervalCount += sample.xrExcludedIntervalCount
    p.xrFrameIntervalP95MsMax = Math.max(p.xrFrameIntervalP95MsMax ?? 0, sample.xrFrameIntervalP95Ms)
    p.xrFrameIntervalMaxMs = Math.max(p.xrFrameIntervalMaxMs ?? 0, sample.xrFrameIntervalMaxMs)
    p.videoElapsedMs += sample.videoElapsedMs
    p.videoPresentedFrameCount += sample.videoPresentedFrameCount
    p.rvfcCallbackCount += sample.rvfcCallbackCount
    p.coalescedCallbackCount += sample.coalescedCallbackCount
    p.totalVideoFrames = sample.totalVideoFrames == null || p.totalVideoFrames == null ? null : p.totalVideoFrames + sample.totalVideoFrames
    p.droppedVideoFrames = sample.droppedVideoFrames == null || p.droppedVideoFrames == null ? null : p.droppedVideoFrames + sample.droppedVideoFrames
    p.decodeProcessingDurationSumMs += sample.decodeProcessingDurationSumMs
    p.decodeProcessingSampleCount += sample.decodeProcessingSampleCount
    p.xrCallbackRateHz = ratePerSecond(p.xrCallbackCount, p.xrElapsedMs)
    p.xrFrameIntervalMeanMs = meanFromTotal(p.xrFrameIntervalSumMs, p.xrCallbackCount)
    p.videoPresentedFrameRateHz = ratePerSecond(p.videoPresentedFrameCount, p.videoElapsedMs)
    p.rvfcCallbackRateHz = ratePerSecond(p.rvfcCallbackCount, p.videoElapsedMs)
    p.droppedRatio = p.totalVideoFrames != null && p.totalVideoFrames > 0 && p.droppedVideoFrames != null ? p.droppedVideoFrames / p.totalVideoFrames : null
    p.decodeProcessingDurationMeanMs = meanFromTotal(p.decodeProcessingDurationSumMs, p.decodeProcessingSampleCount)
    this.timeline.performance = p
  }

  private pendingFragments: MediaEpochFragmentV3[] = []

  private commitEpochFragment(at: number, endsEpoch: boolean, endReason: MediaEpochFragmentV3['endReason']) {
    if (!this.epoch) return
    const hasData = this.epoch.pendingTimelines.length > 0 || this.epoch.startsEpoch || endsEpoch
    if (hasData) this.pendingFragments.push({
      generation: this.epoch.generation, playbackId: this.epoch.playbackId, startOffsetMs: this.epoch.fragmentStartOffsetMs,
      endOffsetMs: Math.max(this.epoch.fragmentStartOffsetMs, at), startsEpoch: this.epoch.startsEpoch, endsEpoch, endReason,
      media: { ...this.epoch.media }, timelines: this.epoch.pendingTimelines
    })
    this.epoch.pendingTimelines = []
    this.epoch.startsEpoch = false
    this.epoch.fragmentStartOffsetMs = at
  }

  private async checkpoint(at: number) {
    if (!this.sessionId || this.terminal || this.pendingTerminal) return
    await this.flush(at, 'pagehide', false, true)
  }

  private async flush(at: number, reason: TelemetryEndReason, final: boolean, force = false) {
    if (!this.sessionId || !this.xr || !this.lifecycle || (this.terminal && !final)) return
    if (this.pendingChunk) {
      const pendingWasFinal = this.pendingChunk.final
      await persistTelemetryChunk(this.pendingChunk)
      this.commitPersistedChunk(this.pendingChunk)
      if (!final || pendingWasFinal) return
    }
    const continuation = this.timeline ? { kind: this.timeline.kind, reason: 'interval_continuation' } as const : null
    if (this.timeline) this.close(at, final ? reason : 'interval')
    this.commitEpochFragment(at, final, final ? (reason === 'media_error' ? 'media_error' : reason === 'unmount_timeout' ? 'unmount' : reason === 'media_change' ? 'source_change' : 'xr_end') : 'interval')
    const hasData = this.pendingFragments.length > 0 || this.pendingSeeks.length > 0 || this.dirtyLifecycle
    if (!final && !force && !hasData) {
      this.chunkStartOffsetMs = at
      if (continuation) this.open(continuation.kind, at, continuation.reason)
      return
    }
    const chunk = Object.freeze(structuredClone({
      schemaVersion: 3, sessionId: this.sessionId, chunkId: crypto.randomUUID(), sequence: this.nextChunkSequence, final,
      timeOriginUnixMs: this.source.timeOriginUnixMs, sessionStartOffsetMs: this.sessionStartOffsetMs,
      chunkStartOffsetMs: this.chunkStartOffsetMs, chunkEndOffsetMs: Math.max(this.chunkStartOffsetMs, at), sentAtUnixMs: Date.now(),
      endReason: reason, xr: this.xr, lifecycle: { ...this.lifecycle }, mediaEpochs: this.pendingFragments, seeks: this.pendingSeeks
    } satisfies PlaybackTelemetryChunkV3))
    this.pendingChunk = chunk
    this.pendingContinuation = !final && continuation ? { kind: continuation.kind, at } : null
    try {
      await persistTelemetryChunk(chunk)
    } catch (error) {
      if (this.pendingContinuation) {
        this.open(this.pendingContinuation.kind, this.pendingContinuation.at, 'interval_continuation')
        this.pendingContinuation = null
      }
      throw error
    }
    this.commitPersistedChunk(chunk)
  }

  private commitPersistedChunk(chunk: PlaybackTelemetryChunkV3) {
    this.nextChunkSequence += 1
    this.pendingFragments = []
    this.pendingSeeks = []
    this.dirtyLifecycle = false
    this.chunkStartOffsetMs = chunk.chunkEndOffsetMs
    this.pendingChunk = null
    const continuation = this.pendingContinuation
    this.pendingContinuation = null
    if (continuation) this.open(continuation.kind, continuation.at, 'interval_continuation')
  }

  private scheduleFinish(reason: TelemetryEndReason, at: number) {
    if (!this.sessionId || this.terminal) return
    if (this.pendingTerminal) {
      this.pendingTerminal.at = Math.max(this.pendingTerminal.at, at)
      if (this.pendingTerminal.reason === 'application_exit' && reason === 'runtime_end') this.pendingTerminal.reason = reason
      return
    }
    this.terminalRequested = true
    this.pendingTerminal = { reason, at }
    this.terminalTimer = window.setTimeout(() => {
      this.terminalTimer = null
      this.enqueue(async () => {
        const pending = this.pendingTerminal
        this.pendingTerminal = null
        if (pending) await this.finish(pending.reason, pending.at)
      })
    }, TERMINAL_COALESCE_MS)
  }

  private async finish(reason: TelemetryEndReason, at: number) {
    if (!this.sessionId || this.terminal) return
    this.terminal = true
    if (this.intervalTimer !== null) window.clearTimeout(this.intervalTimer)
    if (this.terminalTimer !== null) window.clearTimeout(this.terminalTimer)
    this.intervalTimer = null
    this.terminalTimer = null
    const effectiveEnd = Math.max(at, this.lastEventOffsetMs, this.timeline?.startOffsetMs ?? 0, this.epoch?.fragmentStartOffsetMs ?? 0)
    try {
      await this.flush(effectiveEnd, reason, true, true)
      console.info('[vr-telemetry] final chunk durable', { sessionId: this.sessionId })
    } catch (error) {
      this.terminal = false
      this.terminalRequested = true
      console.warn('[vr-telemetry] final chunk persistence failed; retrying', error)
      this.terminalTimer = window.setTimeout(() => this.enqueue(() => this.finish(reason, effectiveEnd)), 1000)
      return
    }
    releaseTelemetrySession(this.sessionId)
    triggerTelemetryUpload()
    this.sessionId = null
    this.epoch = null
    this.timeline = null
  }

  private async startSession(
    at: number,
    media: VRMediaIdentity,
    playbackId: string,
    xr: PlaybackTelemetryChunkV3['xr'],
    settings: VRSettingsSnapshot,
    expectsPlayback: boolean
  ) {
    const sessionId = crypto.randomUUID()
    this.sessionId = sessionId
    this.sessionStartOffsetMs = at
    this.chunkStartOffsetMs = at
    this.nextChunkSequence = 1
    this.nextTimelineSequence = 1
    this.terminal = false
    this.terminalRequested = false
    this.playIntent = expectsPlayback
    this.seeking = false
    this.seekStart = null
    this.pendingSeeks = []
    this.pendingFragments = []
    this.pendingChunk = null
    this.pendingContinuation = null
    this.settings = settings
    this.lastEventOffsetMs = at
    this.xr = structuredClone(xr)
    this.lifecycle = { enteredOffsetMs: at, endRequestedOffsetMs: null, runtimeEndedOffsetMs: null, applicationExitedOffsetMs: null, disposedOffsetMs: null }
    this.dirtyLifecycle = true
    this.openEpoch(media, playbackId, at)
    if (expectsPlayback) this.open('buffering', at, 'playback_starting')
    await createTelemetrySession(sessionId, {
      schemaVersion: 3, timeOriginUnixMs: this.source.timeOriginUnixMs, sessionStartOffsetMs: at, xr: this.xr, lifecycle: { ...this.lifecycle },
      generation: this.source.mediaGeneration, playbackId, media: { ...media }
    })
    triggerTelemetryUpload()
    this.scheduleInterval()
    console.info('[vr-telemetry] session opened', { sessionId })
  }
}
