/*
 * VR icon textures. Path data mirrors web/src/components/icons.tsx (Feather
 * style, 24x24, stroke currentColor) — the 2D icon set is the source of
 * truth; these copies exist because A-Frame materials need raster textures.
 * Icons are drawn synchronously into hidden canvases via Path2D (no async
 * SVG/Image decoding race with A-Frame's first texture read) and referenced
 * as `src: #canvas-id`.
 *
 * `filled` icons (play/pause/star/heart/bookmark active states) fill instead
 * of stroke.
 */
import { registerCanvas } from './theme'

type IconPart = { path: string } | { circle: [number, number, number] }

const ICONS: Record<string, IconPart[]> = {
  play: [{ path: 'M8 5v14l11-7z' }],
  pause: [{ path: 'M6 4h4v16H6zM14 4h4v16h-4z' }],
  exit: [{ path: 'M18 6 6 18M6 6l12 12' }],
  recenter: [{ circle: [12, 12, 7] }, { path: 'M12 1v4M12 19v4M1 12h4M19 12h4' }],
  zoomIn: [{ circle: [11, 11, 8] }, { path: 'm21 21-4.35-4.35M11 8v6M8 11h6' }],
  zoomOut: [{ circle: [11, 11, 8] }, { path: 'm21 21-4.35-4.35M8 11h6' }],
  star: [{ path: 'M12 17.27 18.18 21l-1.64-7.03L22 9.24l-7.19-.61L12 2 9.19 8.63 2 9.24l5.46 4.73L5.82 21z' }],
  heart: [{ path: 'M20.84 4.61a5.5 5.5 0 0 0-7.78 0L12 5.67l-1.06-1.06a5.5 5.5 0 0 0-7.78 7.78l1.06 1.06L12 21.23l7.78-7.78 1.06-1.06a5.5 5.5 0 0 0 0-7.78z' }],
  bookmark: [{ path: 'M19 21l-7-5-7 5V5a2 2 0 0 1 2-2h10a2 2 0 0 1 2 2z' }],
  up: [{ path: 'M18 15l-6-6-6 6' }],
  down: [{ path: 'M6 9l6 6 6-6' }],
  minus: [{ path: 'M5 12h14' }],
  plus: [{ path: 'M12 5v14M5 12h14' }]
}

/*
 * Returns `#canvas-id` for use as an A-Frame material src. The canvas is
 * created and painted on first call; later calls reuse it.
 */
export function iconSrc(icon: keyof typeof ICONS, color: string, filled = false): string {
  const safeColor = color.replace(/[^a-zA-Z0-9]/g, '')
  const id = `xbvr-vr-icon-${icon}-${filled ? 'f' : 's'}-${safeColor}`

  return registerCanvas(id, 128, 128, (ctx) => {
    const s = 128 / 24
    ctx.lineCap = 'round'
    ctx.lineJoin = 'round'
    ctx.lineWidth = 2 * s
    ctx.strokeStyle = color
    ctx.fillStyle = color

    for (const part of ICONS[icon]) {
      let p: Path2D
      if ('path' in part) {
        p = new Path2D(part.path)
      } else {
        p = new Path2D()
        p.arc(part.circle[0], part.circle[1], part.circle[2], 0, Math.PI * 2)
      }
      const scaled = new Path2D()
      scaled.addPath(p, new DOMMatrix([s, 0, 0, s, 0, 0]))
      if (filled) ctx.fill(scaled)
      else ctx.stroke(scaled)
    }
  })
}
