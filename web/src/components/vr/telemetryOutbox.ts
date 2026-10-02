import type { PlaybackTelemetryChunkV2, TelemetryRecoveryContext } from './telemetry'

const DB_NAME = 'xbvr-telemetry'
const LEASE_MS = 15_000
const MAX_LEASE_MS = 60_000
const RETRY_MAX_MS = 60_000
const ownerInstanceId = crypto.randomUUID()

type SessionState = 'active' | 'final-pending' | 'finalizing' | 'blocked'

interface StoredTelemetrySession {
  sessionId: string
  createdAtUnixMs: number
  nextChunkSequence: number
  state: SessionState
  finalChunkId: string | null
  ownerInstanceId: string
  ownerLeaseExpiresUnixMs: number
  lastDurableOffsetMs: number
  lastAttemptUnixMs: number | null
  finalizeReplayAttempted: boolean
  recovery: TelemetryRecoveryContext
}

interface StoredTelemetryChunk {
  chunkId: string
  sessionId: string
  sequence: number
  final: boolean
  body: string
  digest: string
  acknowledged: boolean
  lastAttemptUnixMs: number | null
}

interface UploadLease { name: string; ownerInstanceId: string; expiresUnixMs: number }

let dbPromise: Promise<IDBDatabase> | null = null
let initialized = false
let uploadPromise: Promise<void> | null = null
let retryTimer: number | null = null
let recoveryTimer: number | null = null
let retryAttempt = 0
const liveSessions = new Set<string>()
const leaseTimers = new Map<string, number>()

const requestResult = <T>(request: IDBRequest<T>) => new Promise<T>((resolve, reject) => {
  request.onsuccess = () => resolve(request.result)
  request.onerror = () => reject(request.error)
})

const transactionDone = (tx: IDBTransaction) => new Promise<void>((resolve, reject) => {
  tx.oncomplete = () => resolve()
  tx.onerror = () => reject(tx.error)
  tx.onabort = () => reject(tx.error ?? new Error('IndexedDB transaction aborted'))
})

function openDatabase(): Promise<IDBDatabase> {
  if (dbPromise) return dbPromise
  const opening = new Promise<IDBDatabase>((resolve, reject) => {
    const request = indexedDB.open(DB_NAME, 1)
    request.onupgradeneeded = () => {
      const db = request.result
      const sessions = db.createObjectStore('sessions', { keyPath: 'sessionId' })
      sessions.createIndex('createdAtUnixMs', 'createdAtUnixMs')
      const chunks = db.createObjectStore('chunks', { keyPath: 'chunkId' })
      chunks.createIndex('sessionId', 'sessionId')
      chunks.createIndex('sessionSequence', ['sessionId', 'sequence'], { unique: true })
      db.createObjectStore('leases', { keyPath: 'name' })
    }
    request.onsuccess = () => resolve(request.result)
    request.onerror = () => reject(request.error)
    request.onblocked = () => console.warn('[vr-telemetry] IndexedDB upgrade blocked')
  })
  dbPromise = opening.catch((error): never => {
    dbPromise = null
    throw error
  })
  return dbPromise
}

async function digest(body: string): Promise<string> {
  const bytes = new TextEncoder().encode(body)
  const hash = await crypto.subtle.digest('SHA-256', bytes)
  return [...new Uint8Array(hash)].map((value) => value.toString(16).padStart(2, '0')).join('')
}

export async function createTelemetrySession(sessionId: string, recovery: TelemetryRecoveryContext): Promise<void> {
  const db = await openDatabase()
  const tx = db.transaction('sessions', 'readwrite')
  const store = tx.objectStore('sessions')
  const existing = await requestResult(store.get(sessionId)) as StoredTelemetrySession | undefined
  if (!existing) {
    store.add({
      sessionId, createdAtUnixMs: Date.now(), nextChunkSequence: 1, state: 'active', finalChunkId: null,
      ownerInstanceId, ownerLeaseExpiresUnixMs: Date.now() + LEASE_MS, lastDurableOffsetMs: recovery.sessionStartOffsetMs,
      lastAttemptUnixMs: null, finalizeReplayAttempted: false, recovery
    } satisfies StoredTelemetrySession)
  }
  await transactionDone(tx)
  liveSessions.add(sessionId)
  refreshOwnership(sessionId)
  triggerTelemetryUpload()
}

function refreshOwnership(sessionId: string) {
  const previous = leaseTimers.get(sessionId)
  if (previous !== undefined) window.clearTimeout(previous)
  const update = async () => {
    if (!liveSessions.has(sessionId)) return
    try {
      const db = await openDatabase()
      const tx = db.transaction('sessions', 'readwrite')
      const store = tx.objectStore('sessions')
      const session = await requestResult(store.get(sessionId)) as StoredTelemetrySession | undefined
      if (session?.state === 'active') store.put({ ...session, ownerInstanceId, ownerLeaseExpiresUnixMs: Date.now() + LEASE_MS })
      await transactionDone(tx)
    } catch (error) {
      console.warn('[vr-telemetry] ownership lease refresh failed', error)
    }
    if (liveSessions.has(sessionId)) leaseTimers.set(sessionId, window.setTimeout(update, LEASE_MS / 3))
  }
  leaseTimers.set(sessionId, window.setTimeout(update, LEASE_MS / 3))
}

export function releaseTelemetrySession(sessionId: string) {
  liveSessions.delete(sessionId)
  const timer = leaseTimers.get(sessionId)
  if (timer !== undefined) window.clearTimeout(timer)
  leaseTimers.delete(sessionId)
}

export async function persistTelemetryChunk(chunk: PlaybackTelemetryChunkV2): Promise<void> {
  const body = JSON.stringify(chunk)
  if (new TextEncoder().encode(body).byteLength > 256 * 1024) throw new Error('telemetry chunk exceeds 256 KiB')
  const bodyDigest = await digest(body)
  const db = await openDatabase()
  const tx = db.transaction(['sessions', 'chunks'], 'readwrite')
  const sessions = tx.objectStore('sessions')
  const chunks = tx.objectStore('chunks')
  const session = await requestResult(sessions.get(chunk.sessionId)) as StoredTelemetrySession | undefined
  if (!session) throw new Error('telemetry session is not durable')
  if (session.nextChunkSequence !== chunk.sequence) throw new Error(`telemetry sequence ${chunk.sequence} does not match ${session.nextChunkSequence}`)
  chunks.add({ chunkId: chunk.chunkId, sessionId: chunk.sessionId, sequence: chunk.sequence, final: chunk.final, body, digest: bodyDigest, acknowledged: false, lastAttemptUnixMs: null } satisfies StoredTelemetryChunk)
  sessions.put({
    ...session,
    nextChunkSequence: chunk.sequence + 1,
    state: chunk.final ? 'final-pending' : session.state,
    finalChunkId: chunk.final ? chunk.chunkId : session.finalChunkId,
    lastDurableOffsetMs: chunk.chunkEndOffsetMs,
    ownerLeaseExpiresUnixMs: chunk.final ? 0 : Date.now() + LEASE_MS,
    recovery: { ...session.recovery, lifecycle: chunk.lifecycle }
  })
  await transactionDone(tx)
  if (chunk.final) releaseTelemetrySession(chunk.sessionId)
  triggerTelemetryUpload()
}

async function listSessions(): Promise<StoredTelemetrySession[]> {
  const db = await openDatabase()
  const tx = db.transaction('sessions', 'readonly')
  const sessions = await requestResult(tx.objectStore('sessions').index('createdAtUnixMs').getAll()) as StoredTelemetrySession[]
  await transactionDone(tx)
  return sessions
}

async function sessionChunks(sessionId: string): Promise<StoredTelemetryChunk[]> {
  const db = await openDatabase()
  const tx = db.transaction('chunks', 'readonly')
  const chunks = await requestResult(tx.objectStore('chunks').index('sessionId').getAll(sessionId)) as StoredTelemetryChunk[]
  await transactionDone(tx)
  return chunks.sort((a, b) => a.sequence - b.sequence)
}

async function patchSession(sessionId: string, patch: Partial<StoredTelemetrySession>) {
  const db = await openDatabase()
  const tx = db.transaction('sessions', 'readwrite')
  const store = tx.objectStore('sessions')
  const session = await requestResult(store.get(sessionId)) as StoredTelemetrySession | undefined
  if (session) store.put({ ...session, ...patch })
  await transactionDone(tx)
}

async function patchChunk(chunkId: string, patch: Partial<StoredTelemetryChunk>) {
  const db = await openDatabase()
  const tx = db.transaction('chunks', 'readwrite')
  const store = tx.objectStore('chunks')
  const chunk = await requestResult(store.get(chunkId)) as StoredTelemetryChunk | undefined
  if (chunk) store.put({ ...chunk, ...patch })
  await transactionDone(tx)
}

async function removeSession(sessionId: string) {
  const db = await openDatabase()
  const tx = db.transaction(['sessions', 'chunks'], 'readwrite')
  const chunks = tx.objectStore('chunks')
  const keys = await requestResult(chunks.index('sessionId').getAllKeys(sessionId))
  for (const key of keys) chunks.delete(key)
  tx.objectStore('sessions').delete(sessionId)
  await transactionDone(tx)
}

async function clearAcknowledgements(sessionId: string) {
  const chunks = await sessionChunks(sessionId)
  const db = await openDatabase()
  const tx = db.transaction('chunks', 'readwrite')
  for (const chunk of chunks) tx.objectStore('chunks').put({ ...chunk, acknowledged: false })
  await transactionDone(tx)
}

async function recoverExpiredSessions() {
  const now = Date.now()
  let nextExpiry: number | null = null
  for (const session of await listSessions()) {
    const leaseValid = session.ownerLeaseExpiresUnixMs >= now && session.ownerLeaseExpiresUnixMs <= now + MAX_LEASE_MS
    if (session.state === 'active' && !liveSessions.has(session.sessionId) && leaseValid) {
      nextExpiry = nextExpiry === null ? session.ownerLeaseExpiresUnixMs : Math.min(nextExpiry, session.ownerLeaseExpiresUnixMs)
    }
    if (session.state !== 'active' || liveSessions.has(session.sessionId) || leaseValid) continue
    const sequence = session.nextChunkSequence
    const startsEpoch = sequence === 1
    const chunk: PlaybackTelemetryChunkV2 = {
      schemaVersion: 2, sessionId: session.sessionId, chunkId: crypto.randomUUID(), sequence, final: true,
      timeOriginUnixMs: session.recovery.timeOriginUnixMs, sessionStartOffsetMs: session.recovery.sessionStartOffsetMs,
      chunkStartOffsetMs: session.lastDurableOffsetMs, chunkEndOffsetMs: session.lastDurableOffsetMs, sentAtUnixMs: now,
      endReason: 'recovered_after_restart', xr: session.recovery.xr, lifecycle: session.recovery.lifecycle,
      mediaEpochs: [{
        generation: session.recovery.generation, playbackId: session.recovery.playbackId,
        startOffsetMs: session.lastDurableOffsetMs, endOffsetMs: session.lastDurableOffsetMs,
        startsEpoch, endsEpoch: true, endReason: 'unmount', media: session.recovery.media, timelines: []
      }],
      seeks: []
    }
    try { await persistTelemetryChunk(chunk) } catch (error) { console.warn('[vr-telemetry] recovery final failed', error) }
  }
  if (recoveryTimer !== null) window.clearTimeout(recoveryTimer)
  recoveryTimer = nextExpiry === null ? null : window.setTimeout(() => {
    recoveryTimer = null
    triggerTelemetryUpload()
  }, Math.max(0, nextExpiry - Date.now() + 1))
}

function successfulChunkResponse(value: unknown, chunk: StoredTelemetryChunk): boolean {
  const response = value as Record<string, unknown>
  return response?.accepted === true && response.persisted === true && response.sessionId === chunk.sessionId && response.chunkId === chunk.chunkId && response.sequence === chunk.sequence
}

async function uploadSession(session: StoredTelemetrySession): Promise<boolean> {
  if (session.state === 'blocked') return true
  let chunks = await sessionChunks(session.sessionId)
  const replayAll = session.state === 'final-pending'
  if (replayAll) await patchSession(session.sessionId, { state: 'finalizing' })
  for (const chunk of chunks) {
    if (!replayAll && chunk.acknowledged) continue
    await patchChunk(chunk.chunkId, { lastAttemptUnixMs: Date.now() })
    const response = await fetch(`/api/telemetry/playback/${encodeURIComponent(chunk.sessionId)}/${encodeURIComponent(chunk.chunkId)}`, {
      method: 'PUT', credentials: 'same-origin', headers: { 'Content-Type': 'application/json' }, body: chunk.body
    })
    if (response.status === 401 || response.status === 403) return true
    if ([409, 413, 415, 422].includes(response.status)) {
      await patchSession(session.sessionId, { state: 'blocked', lastAttemptUnixMs: Date.now() })
      console.warn('[vr-telemetry] session blocked by chunk response', { sessionId: session.sessionId, status: response.status })
      return true
    }
    if (!response.ok) return false
    let result: unknown
    try { result = await response.json() } catch { return false }
    if (!successfulChunkResponse(result, chunk)) return false
    await patchChunk(chunk.chunkId, { acknowledged: true, lastAttemptUnixMs: Date.now() })
  }
  chunks = await sessionChunks(session.sessionId)
  if (session.state === 'active' || !session.finalChunkId || chunks.some((chunk) => !chunk.acknowledged)) return true
  const response = await fetch(`/api/telemetry/playback/${encodeURIComponent(session.sessionId)}/finalize`, {
    method: 'POST', credentials: 'same-origin'
  })
  if (response.status === 400 && !session.finalizeReplayAttempted) {
    await clearAcknowledgements(session.sessionId)
    await patchSession(session.sessionId, { state: 'final-pending', finalizeReplayAttempted: true })
    return false
  }
  if (response.status === 400) {
    await patchSession(session.sessionId, { state: 'blocked' })
    return true
  }
  if (response.status === 401 || response.status === 403) return true
  if (!response.ok) return false
  let result: Record<string, unknown>
  try { result = await response.json() } catch { return false }
  if (result.sessionId !== session.sessionId || result.finalized !== true) return false
  await removeSession(session.sessionId)
  console.info('[vr-telemetry] session finalized', { sessionId: session.sessionId })
  return true
}

async function acquireFallbackLease(): Promise<boolean> {
  const db = await openDatabase()
  const tx = db.transaction('leases', 'readwrite')
  const store = tx.objectStore('leases')
  const current = await requestResult(store.get('uploader')) as UploadLease | undefined
  const now = Date.now()
  if (current && current.ownerInstanceId !== ownerInstanceId && current.expiresUnixMs > now && current.expiresUnixMs < now + MAX_LEASE_MS) {
    tx.abort()
    return false
  }
  store.put({ name: 'uploader', ownerInstanceId, expiresUnixMs: now + LEASE_MS } satisfies UploadLease)
  await transactionDone(tx)
  return true
}

async function uploadAll() {
  await recoverExpiredSessions()
  for (const session of await listSessions()) {
    if (!await uploadSession(session)) throw new Error('retryable telemetry upload failure')
  }
}

function scheduleRetry() {
  if (retryTimer !== null) return
  const delay = Math.min(RETRY_MAX_MS, 1000 * 2 ** Math.min(retryAttempt++, 6)) * (0.75 + Math.random() * 0.5)
  retryTimer = window.setTimeout(() => { retryTimer = null; triggerTelemetryUpload() }, delay)
}

export function triggerTelemetryUpload() {
  if (uploadPromise || !navigator.onLine) return
  uploadPromise = (async () => {
    try {
      const locks = navigator.locks
      if (locks) await locks.request('xbvr-telemetry-uploader', { ifAvailable: true }, async (lock) => { if (lock) await uploadAll() })
      else if (await acquireFallbackLease()) await uploadAll()
      retryAttempt = 0
    } catch (error) {
      console.warn('[vr-telemetry] upload deferred', error)
      scheduleRetry()
    } finally {
      uploadPromise = null
    }
  })()
}

export function initializeTelemetryOutbox() {
  if (initialized) return
  initialized = true
  window.addEventListener('online', triggerTelemetryUpload)
  window.addEventListener('pageshow', () => {
    for (const sessionId of liveSessions) refreshOwnership(sessionId)
    triggerTelemetryUpload()
  })
  void openDatabase().then(() => triggerTelemetryUpload()).catch((error) => console.warn('[vr-telemetry] durable storage unavailable', error))
}
