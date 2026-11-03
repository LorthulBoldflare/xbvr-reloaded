import type { PlaybackTelemetryChunk } from './telemetry'

type SerializeRequest = { id: number; chunk: PlaybackTelemetryChunk }

type SerializeResponse =
  | { id: number; body: string; digest: string; bytes: number }
  | { id: number; error: string }

const scope = self as unknown as {
  onmessage: ((event: MessageEvent<SerializeRequest>) => void) | null
  postMessage: (message: SerializeResponse) => void
}

function toHex(hash: ArrayBuffer): string {
  const bytes = new Uint8Array(hash)
  let out = ''
  for (let i = 0; i < bytes.length; i++) out += bytes[i].toString(16).padStart(2, '0')
  return out
}

scope.onmessage = (event) => {
  const { id, chunk } = event.data
  try {
    const body = JSON.stringify(chunk)
    const bytes = new TextEncoder().encode(body)
    crypto.subtle.digest('SHA-256', bytes).then(
      (hash) => scope.postMessage({ id, body, digest: toHex(hash), bytes: bytes.byteLength }),
      (error) => scope.postMessage({ id, error: String(error) })
    )
  } catch (error) {
    scope.postMessage({ id, error: String(error) })
  }
}
