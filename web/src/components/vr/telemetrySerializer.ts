import type { PlaybackTelemetryChunk } from './telemetry'

export interface SerializedTelemetryChunk {
  body: string
  digest: string
  bytes: number
}

type SerializeResponse =
  | { id: number; body: string; digest: string; bytes: number }
  | { id: number; error: string }

type PendingRequest = {
  resolve: (value: SerializedTelemetryChunk) => void
  reject: (reason: Error) => void
  timer: number
}

const WORKER_TIMEOUT_MS = 10_000
const MAX_WORKER_FAILURES = 2

let worker: Worker | null = null
let workerFailures = 0
let nextRequestId = 1
const pending = new Map<number, PendingRequest>()

function toHex(hash: ArrayBuffer): string {
  const bytes = new Uint8Array(hash)
  let out = ''
  for (let i = 0; i < bytes.length; i++) out += bytes[i].toString(16).padStart(2, '0')
  return out
}

async function serializeInline(chunk: PlaybackTelemetryChunk): Promise<SerializedTelemetryChunk> {
  const body = JSON.stringify(chunk)
  const bytes = new TextEncoder().encode(body)
  const hash = await crypto.subtle.digest('SHA-256', bytes)
  return { body, digest: toHex(hash), bytes: bytes.byteLength }
}

function failPending(reason: Error) {
  for (const [id, request] of pending) {
    window.clearTimeout(request.timer)
    request.reject(reason)
    pending.delete(id)
  }
}

function discardWorker(failed: Worker, reason: Error) {
  failed.terminate()
  if (worker === failed) worker = null
  workerFailures += 1
  failPending(reason)
}

function getWorker(): Worker | null {
  if (worker) return worker
  if (workerFailures >= MAX_WORKER_FAILURES || typeof Worker === 'undefined') return null
  try {
    const created = new Worker(new URL('./telemetrySerializer.worker.ts', import.meta.url), { type: 'module' })
    created.onmessage = (event: MessageEvent<SerializeResponse>) => {
      const request = pending.get(event.data.id)
      if (!request) return
      pending.delete(event.data.id)
      window.clearTimeout(request.timer)
      if ('error' in event.data) request.reject(new Error(event.data.error))
      else request.resolve({ body: event.data.body, digest: event.data.digest, bytes: event.data.bytes })
    }
    created.onmessageerror = () => discardWorker(created, new Error('telemetry serializer worker returned an unreadable message'))
    created.onerror = (event) => {
      event.preventDefault?.()
      discardWorker(created, new Error('telemetry serializer worker failed'))
    }
    worker = created
    return created
  } catch {
    workerFailures += 1
    return null
  }
}

export async function serializeTelemetryChunk(chunk: PlaybackTelemetryChunk): Promise<SerializedTelemetryChunk> {
  const active = getWorker()
  if (!active) return serializeInline(chunk)
  try {
    return await new Promise<SerializedTelemetryChunk>((resolve, reject) => {
      const id = nextRequestId++
      const timer = window.setTimeout(() => {
        pending.delete(id)
        reject(new Error('telemetry serialization timed out'))
      }, WORKER_TIMEOUT_MS)
      pending.set(id, { resolve, reject, timer })
      try {
        active.postMessage({ id, chunk })
      } catch (error) {
        window.clearTimeout(timer)
        pending.delete(id)
        reject(error instanceof Error ? error : new Error(String(error)))
      }
    })
  } catch {
    return serializeInline(chunk)
  }
}
