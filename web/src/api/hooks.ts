import { useQuery } from '@tanstack/react-query'
import { api } from '../api/client'
import type { ActivityResponse, FFmpegInfo, GetStateResponse, GetStorageResponse, TranscodeQueueStatus, TranscodeTargetInfo, WebOptions } from '../api/types'

// Global server state (config + runtime state). Used by options pages,
// card-appearance settings, feature gates, etc.
export function useOptionsState() {
  return useQuery({
    queryKey: ['optionsState'],
    queryFn: ({ signal }) => api.get<GetStateResponse>('/options/state', { signal }),
    staleTime: 60_000
  })
}

export function useWebOptions(): WebOptions | undefined {
  return useOptionsState().data?.config?.web
}

export function useOptionsStorage() {
  return useQuery({
    queryKey: ['optionsStorage'],
    queryFn: () => api.get<GetStorageResponse>('/options/storage'),
    staleTime: 30_000
  })
}

// Selectable transcode output profiles (tiers), fetched from the backend so
// the height/fps data stays authoritative (no frontend copy).
export function useTranscodeTargets(): TranscodeTargetInfo[] {
  const { data } = useQuery({
    queryKey: ['transcodeTargets'],
    queryFn: () => api.get<FFmpegInfo>('/options/transcoding/ffmpeg-info'),
    staleTime: Infinity
  })
  return data?.targets ?? []
}

export function useVersionCheck() {
  return useQuery({
    queryKey: ['versionCheck'],
    queryFn: () => api.get<{ current_version: string; latest_version: string; update_notify: boolean }>(
      '/options/version-check',
      { toastOnError: false }
    ),
    staleTime: 6 * 60 * 60_000
  })
}

// Polled scrape/rescan activity (replaces the websocket service.log push):
// running scrapers, last status messages, and the scrape/rescan locks.
export function useActivity() {
  return useQuery({
    queryKey: ['activity'],
    queryFn: () => api.get<ActivityResponse>('/options/state/activity', { toastOnError: false }),
    refetchInterval: 2000,
    refetchIntervalInBackground: true
  })
}

// Polled transcode queue activity, driven by the existing transcode status
// endpoint (same shape the Transcoding section uses). Polls fast only while a
// run is active; when idle the sidebar dot merely needs to notice the next
// cron/manual run within a coarse tick, so 2s background polling is wasted.
export function useTranscodeActivity() {
  return useQuery({
    queryKey: ['transcodeStatus'],
    queryFn: () => api.get<TranscodeQueueStatus>('/task/transcode/status', { toastOnError: false }),
    refetchInterval: (query) => (query.state.data?.running ? 2000 : 30_000),
    refetchIntervalInBackground: true
  })
}
