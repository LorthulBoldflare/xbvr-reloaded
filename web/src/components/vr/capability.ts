import { useEffect, useState } from 'react'

export type ImmersiveMode = 'ar' | 'vr'

export const XR_SESSION_INIT = {
  requiredFeatures: ['local-floor'],
  optionalFeatures: ['bounded-floor']
}

let preferredModePromise: Promise<ImmersiveMode | null> | null = null

export function preferredImmersiveMode(): Promise<ImmersiveMode | null> {
  if (!preferredModePromise) {
    const xr = (navigator as any).xr
    preferredModePromise = xr?.isSessionSupported
      ? Promise.all([
          xr.isSessionSupported('immersive-ar').catch(() => false),
          xr.isSessionSupported('immersive-vr').catch(() => false)
        ]).then(([ar, vr]) => (ar ? 'ar' : vr ? 'vr' : null))
      : Promise.resolve(null)
  }
  return preferredModePromise
}

export function usePreferredImmersiveMode(): ImmersiveMode | null {
  const [mode, setMode] = useState<ImmersiveMode | null>(null)

  useEffect(() => {
    let cancelled = false
    preferredImmersiveMode().then((value) => {
      if (!cancelled) setMode(value)
    })
    return () => {
      cancelled = true
    }
  }, [])

  return mode
}

export function requestImmersiveSession(mode: ImmersiveMode): Promise<any> {
  return (navigator as any).xr.requestSession(`immersive-${mode}`, XR_SESSION_INIT)
}
