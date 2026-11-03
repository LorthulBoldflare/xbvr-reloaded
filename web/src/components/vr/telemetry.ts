import type { VRMediaIdentity, VRSettingsSnapshot } from './events'

export type TelemetryEndReason = 'interval' | 'runtime_end' | 'application_exit' | 'unmount_timeout' | 'pagehide' | 'media_error' | 'media_change' | 'recovered_after_restart'

export interface TimelineSampleV1 {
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

export interface PerformanceSummaryV1 {
  actualFps: number | null
  averageFrameMs: number | null
  p95FrameMsMax: number | null
  worstFrameMs: number | null
  frameCount: number
  elapsedMs: number
  presentedFps: number | null
  skippedPresentedFrames: number
  droppedFrames: number
  totalFrames: number
  droppedRatio: number | null
  processingMs: number | null
}

export interface TimelineSampleV3 {
  windowStartOffsetMs: number
  windowEndOffsetMs: number
  partial: boolean
  xrCallbackCount: number
  xrElapsedMs: number
  xrCallbackRateHz: number
  xrFrameIntervalSumMs: number
  xrFrameIntervalMeanMs: number
  xrFrameIntervalP95Ms: number
  xrFrameIntervalMaxMs: number
  xrExcludedIntervalCount: number
  xrWindowContinuous: boolean
  videoElapsedMs: number
  videoPresentedFrameCount: number
  videoPresentedFrameRateHz: number | null
  rvfcCallbackCount: number
  rvfcCallbackRateHz: number | null
  coalescedCallbackCount: number
  totalVideoFrames: number | null
  droppedVideoFrames: number | null
  droppedRatio: number | null
  playbackQualityAvailable: boolean
  playbackQualityCounterReset: boolean
  decodeProcessingDurationSumMs: number
  decodeProcessingSampleCount: number
  decodeProcessingDurationMeanMs: number | null
}

export interface PerformanceSummaryV3 {
  xrCallbackCount: number
  xrElapsedMs: number
  xrCallbackRateHz: number | null
  xrFrameIntervalSumMs: number
  xrFrameIntervalMeanMs: number | null
  xrFrameIntervalP95MsMax: number | null
  xrFrameIntervalMaxMs: number | null
  xrExcludedIntervalCount: number
  videoElapsedMs: number
  videoPresentedFrameCount: number
  videoPresentedFrameRateHz: number | null
  rvfcCallbackCount: number
  rvfcCallbackRateHz: number | null
  coalescedCallbackCount: number
  totalVideoFrames: number | null
  droppedVideoFrames: number | null
  droppedRatio: number | null
  decodeProcessingDurationSumMs: number
  decodeProcessingSampleCount: number
  decodeProcessingDurationMeanMs: number | null
}

export interface BufferTransferV1 {
  source: 'resource_timing' | 'buffer_growth' | 'unavailable'
  estimated: boolean
  bytes: number | null
  durationMs: number | null
  bitsPerSecond: number | null
  bufferedGainSec: number
  fillRate: number | null
  requestCount: number
  unavailableReason: string | null
}

export interface TimelineV1 {
  timelineId: string
  sequence: number
  kind: 'playing' | 'buffering'
  startOffsetMs: number
  endOffsetMs: number
  mediaTimeStartSec: number
  mediaTimeEndSec: number
  startReason: string
  endReason: string
  settings: VRSettingsSnapshot | null
  performance: PerformanceSummaryV1 | null
  transfer: BufferTransferV1 | null
  samples: TimelineSampleV1[]
  droppedSamples: number
}

export interface TimelineV3 extends Omit<TimelineV1, 'performance' | 'samples'> {
  performance: PerformanceSummaryV3 | null
  samples: TimelineSampleV3[]
}

export interface MediaEpochFragmentV2 {
  generation: number
  playbackId: string
  startOffsetMs: number
  endOffsetMs: number
  startsEpoch: boolean
  endsEpoch: boolean
  endReason: 'interval' | 'source_change' | 'xr_end' | 'unmount' | 'media_error'
  media: VRMediaIdentity
  timelines: TimelineV1[]
}

export interface MediaEpochFragmentV3 extends Omit<MediaEpochFragmentV2, 'timelines'> {
  timelines: TimelineV3[]
}

export interface SeekEventV2 {
  seekId: string
  generation: number
  atOffsetMs: number
  fromMediaTimeSec: number
  toMediaTimeSec: number
  direction: 'forward' | 'backward' | 'none'
  distanceSec: number
}

export interface XRContextV2 {
  mode: 'vr' | 'ar'
  userAgent: string
  referenceSpace: string
  enabledFeatures: string[]
  supportedFrameRates: number[]
}

export interface XRLifecycleV2 {
  enteredOffsetMs: number
  endRequestedOffsetMs: number | null
  runtimeEndedOffsetMs: number | null
  applicationExitedOffsetMs: number | null
  disposedOffsetMs: number | null
}

export interface PlaybackTelemetryChunkV2 {
  schemaVersion: 2
  sessionId: string
  chunkId: string
  sequence: number
  final: boolean
  timeOriginUnixMs: number
  sessionStartOffsetMs: number
  chunkStartOffsetMs: number
  chunkEndOffsetMs: number
  sentAtUnixMs: number
  endReason: TelemetryEndReason
  xr: XRContextV2
  lifecycle: XRLifecycleV2
  mediaEpochs: MediaEpochFragmentV2[]
  seeks: SeekEventV2[]
}

export interface PlaybackTelemetryChunkV3 extends Omit<PlaybackTelemetryChunkV2, 'schemaVersion' | 'mediaEpochs'> {
  schemaVersion: 3
  mediaEpochs: MediaEpochFragmentV3[]
}

export type PlaybackTelemetryChunk = PlaybackTelemetryChunkV2 | PlaybackTelemetryChunkV3

export interface TelemetryRecoveryContext {
  schemaVersion: 2 | 3
  timeOriginUnixMs: number
  sessionStartOffsetMs: number
  xr: XRContextV2
  lifecycle: XRLifecycleV2
  generation: number
  playbackId: string
  media: VRMediaIdentity
}
