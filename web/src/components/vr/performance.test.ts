import { describe, expect, it } from 'vitest'
import { meanFromTotal, nearestRankPercentile, ratePerSecond, unhealthyReason, type VideoPerformanceSample, type XRPerformanceSample } from './performance'

const video: VideoPerformanceSample = {
  elapsedMs: 4000,
  presentedFrameCount: 240,
  presentedFrameRateHz: 60,
  rvfcCallbackCount: 120,
  rvfcCallbackRateHz: 30,
  coalescedCallbackCount: 120,
  totalVideoFrames: 240,
  droppedVideoFrames: 0,
  droppedRatio: 0,
  playbackQualityAvailable: true,
  playbackQualityCounterReset: false,
  processingDurationSumMs: 1200,
  processingSampleCount: 120,
  processingDurationMeanMs: 10
}

const xr: XRPerformanceSample = {
  windowStartOffsetMs: 1000,
  windowEndOffsetMs: 5000,
  partial: false,
  callbackCount: 288,
  elapsedMs: 4000,
  callbackRateHz: 72,
  frameIntervalSumMs: 4000,
  frameIntervalMeanMs: 4000 / 288,
  frameIntervalP95Ms: 14,
  frameIntervalMaxMs: 16,
  excludedIntervalCount: 0,
  continuous: true
}

describe('WebXR performance calculations', () => {
  it('weights rates from total counts and elapsed time', () => {
    expect(ratePerSecond(500, 6000)).toBeCloseTo(83.333333)
    expect(ratePerSecond(0, 0)).toBeNull()
  })

  it('weights means from additive totals', () => {
    expect(meanFromTotal(1200, 60)).toBe(20)
    expect(meanFromTotal(0, 0)).toBeNull()
  })

  it('uses nearest-rank percentiles', () => {
    expect(nearestRankPercentile([1, 2, 3, 4, 5, 6, 7, 8, 9, 10], 0.95)).toBe(10)
    expect(nearestRankPercentile([], 0.95)).toBeNull()
  })

  it('does not treat callback coalescing as video drops', () => {
    expect(unhealthyReason(xr, video, 72)).toBeNull()
  })

  it('does not adapt from discontinuous XR windows', () => {
    expect(unhealthyReason({ ...xr, callbackRateHz: 20, continuous: false }, video, 72)).toBeNull()
  })
})
