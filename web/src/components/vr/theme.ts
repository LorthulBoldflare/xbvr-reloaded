/*
 * VR theming: reads the WebUI's live CSS custom properties so the 3D UI uses
 * the exact same palette as the page (light/dark). Hex fallbacks = dark theme.
 *
 * Also owns a small registry of hidden <canvas> elements used as A-Frame
 * material sources (rounded-rect panel/button backgrounds, icons). A-Frame
 * accepts a canvas element as `material="src: #id"` (schema 'asset' type
 * passes CANVAS elements through, texture system wraps it in a CanvasTexture).
 * Canvases are drawn synchronously at registration, so there is no async race
 * with A-Frame's first texture read.
 */
export interface VrTheme {
  surface: string
  surface2: string
  surface3: string
  accent: string
  accentStrong: string
  accentFg: string
  fg: string
  muted: string
  ok: string
  warn: string
  danger: string
}

export function vrTheme(): VrTheme {
  const cs = getComputedStyle(document.documentElement)
  const get = (name: string, fallback: string) => cs.getPropertyValue(name).trim() || fallback
  return {
    surface: get('--surface', '#131722'),
    surface2: get('--surface-2', '#1a1f2e'),
    surface3: get('--surface-3', '#222839'),
    accent: get('--accent', '#a78bfa'),
    accentStrong: get('--accent-strong', '#c4b5fd'),
    accentFg: get('--accent-fg', '#ffffff'),
    fg: get('--text', '#eceef4'),
    muted: get('--text-muted', '#98a0b5'),
    ok: get('--ok', '#34d399'),
    warn: get('--warn', '#fbbf24'),
    danger: get('--danger', '#f87171')
  }
}

let canvasHost: HTMLDivElement | null = null

function host(): HTMLDivElement {
  if (!canvasHost) {
    canvasHost = document.createElement('div')
    // Invisible but rendered — the canvas must stay in the render tree for
    // A-Frame to sample it (same rule as the WebXRPlayer video element).
    canvasHost.style.cssText = 'position:absolute;width:0;height:0;overflow:hidden;opacity:0.01;pointer-events:none'
    document.body.appendChild(canvasHost)
  }
  return canvasHost
}

/*
 * Create (or return the existing) hidden <canvas id> painted by `draw` and
 * reference it as an A-Frame material src (`#id`). Drawing happens
 * synchronously, before A-Frame can first read the texture.
 */
export function registerCanvas(id: string, w: number, h: number, draw: (ctx: CanvasRenderingContext2D) => void): string {
  if (document.getElementById(id)) return '#' + id
  const c = document.createElement('canvas')
  c.id = id
  c.width = w
  c.height = h
  draw(c.getContext('2d')!)
  host().appendChild(c)
  return '#' + id
}

/* White rounded-rect texture with transparent corners. The theme color comes
   from material.color (multiplied), so one canvas serves every button. */
export function roundedRectSrc(): string {
  return registerCanvas('xbvr-vr-rounded-white-v2', 256, 128, (ctx) => {
    // Moderate rounded corners match the page controls without the stretched
    // capsule distortion the previous pill texture caused on wide buttons.
    ctx.fillStyle = '#ffffff'
    ctx.beginPath()
    ctx.roundRect(3, 3, 250, 122, 22)
    ctx.fill()
  })
}

// Aspect-aware capsule texture for WebUI-style rounded-full controls. A unique
// canvas per aspect ratio preserves circular end caps instead of stretching one
// rounded rectangle across every button shape.
export function pillSrc(width: number, height: number): string {
  const ratio = Math.max(1, width / height)
  const canvasW = 256
  const canvasH = Math.max(24, Math.round(canvasW / ratio))
  const id = `xbvr-vr-pill-${canvasW}-${canvasH}`
  return registerCanvas(id, canvasW, canvasH, (ctx) => {
    const inset = 3
    ctx.fillStyle = '#ffffff'
    ctx.beginPath()
    ctx.roundRect(inset, inset, canvasW - inset * 2, canvasH - inset * 2, (canvasH - inset * 2) / 2)
    ctx.fill()
  })
}

// White circle texture (seekbar thumb / small dots).
export function circleSrc(): string {
  return registerCanvas('xbvr-vr-circle-white', 64, 64, (ctx) => {
    ctx.fillStyle = '#ffffff'
    ctx.beginPath()
    ctx.arc(32, 32, 30, 0, Math.PI * 2)
    ctx.fill()
  })
}
