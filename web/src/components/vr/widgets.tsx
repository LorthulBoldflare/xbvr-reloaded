import { useEffect, useRef } from 'react'
import { LAYOUT, fmtClock } from './layout'
import { roundedRectSrc, pillSrc, circleSrc, type VrTheme } from './theme'
import { iconSrc } from './icons'

/*
 * Presentational VR widgets. All are plain A-Frame entity trees; interaction
 * arrives as DOM `click`/cursor events (A-Frame maps mouse and controller
 * trigger to the same events). Per-frame sync (seekbar fill, time labels)
 * writes object3D/attributes directly inside VRSeekBar's own rAF loop —
 * never via React re-render.
 */

export interface VRAction {
  (): void
}

function useEntityClick(ref: React.RefObject<any>, onClick: VRAction | undefined, disabled?: boolean) {
  // Latest-callback pattern: re-renders don't churn DOM listeners.
  const cbRef = useRef(onClick)
  cbRef.current = onClick
  useEffect(() => {
    const el = ref.current
    if (!el || disabled) return
    const h = () => cbRef.current?.()
    el.addEventListener('click', h)
    return () => el.removeEventListener('click', h)
  }, [disabled])
}

export function VRButton({
  position,
  icon,
  iconFilled = false,
  iconColor,
  label,
  sublabel,
  onClick,
  theme,
  bg,
  primary = false,
  active = false,
  activeColor,
  disabled = false,
  width,
  height,
  iconSize,
  textScale = 0.18,
  sublabelScale = 0.13
}: {
  position: [number, number, number]
  icon?: string
  iconFilled?: boolean
  iconColor?: string
  label?: string
  sublabel?: string
  onClick?: VRAction
  theme: VrTheme
  bg?: string
  // Primary action: WebUI .btn-gradient styling (purple gradient, white icon)
  primary?: boolean
  active?: boolean
  activeColor?: string
  disabled?: boolean
  width?: number
  height?: number
  iconSize?: number
  textScale?: number
  sublabelScale?: number
}) {
  const ref = useRef<any>(null)
  useEntityClick(ref, onClick, disabled)

  const w = width ?? LAYOUT.btn
  const h = height ?? LAYOUT.btn
  const base = disabled ? theme.surface3 : (bg ?? theme.surface3)
  const iColor = iconColor ?? (active && activeColor ? activeColor : theme.fg)
  const matSrc = pillSrc(w, h)
  const matColor = primary ? theme.accent : base

  return (
    <a-entity
      ref={ref}
      class={disabled ? '' : 'interactive'}
      position={`${position[0]} ${position[1]} ${position[2]}`}
      geometry={`primitive: plane; width: ${w}; height: ${h}`}
      material={`shader: flat; src: ${matSrc}; transparent: true; color: ${matColor}; opacity: ${disabled ? 0.35 : LAYOUT.controlOpacity}`}
      xbvr-hoverable={disabled ? undefined : `color: ${matColor}; hover: ${primary ? theme.accentStrong : theme.accent}`}
    >
      {icon && (
        <a-plane
          width={iconSize ?? Math.min(LAYOUT.btnIcon, h * 0.7)}
          height={iconSize ?? Math.min(LAYOUT.btnIcon, h * 0.7)}
          position="0 0 0.002"
          material={`shader: flat; src: ${iconSrc(icon, iColor, iconFilled || active)}; transparent: true`}
        />
      )}
      {label && (
        <a-text
          value={label}
          align="center"
          anchor="center"
          baseline="center"
          color={active && activeColor ? activeColor : theme.fg}
          scale={`${textScale} ${textScale} ${textScale}`}
          position={`0 ${sublabel ? h * 0.2 : 0} 0.002`}
          font={LAYOUT.font}
        />
      )}
      {sublabel && (
        <a-text
          value={sublabel}
          align="center"
          anchor="center"
          baseline="center"
          color={theme.muted}
          scale={`${sublabelScale} ${sublabelScale} ${sublabelScale}`}
          position={`0 ${-h * 0.24} 0.002`}
          font={LAYOUT.font}
        />
      )}
    </a-entity>
  )
}

// Section header for collapsible panel sections (label left, caret right).
export function SectionHeader({
  position,
  label,
  open,
  onToggle,
  theme,
  width
}: {
  position: [number, number, number]
  label: string
  open: boolean
  onToggle: VRAction
  theme: VrTheme
  width: number
}) {
  const ref = useRef<any>(null)
  useEntityClick(ref, onToggle)
  return (
    <a-entity
      ref={ref}
      class="interactive"
      position={`${position[0]} ${position[1]} ${position[2]}`}
      geometry={`primitive: plane; width: ${width}; height: ${LAYOUT.sectionRowH}`}
      material={`shader: flat; src: ${roundedRectSrc()}; transparent: true; color: ${theme.surface2}; opacity: ${LAYOUT.controlOpacity}`}
      xbvr-hoverable={`color: ${theme.surface2}; hover: ${theme.accent}`}
    >
      <a-text value={label} align="left" anchor="left" baseline="center" color={theme.fg} scale="0.3 0.3 0.3" position={`${-width / 2 + 0.04} 0 0.002`} font={LAYOUT.font} />
      <a-text value={open ? '▾' : '▸'} align="right" anchor="right" baseline="center" color={theme.muted} scale="0.3 0.3 0.3" position={`${width / 2 - 0.04} 0 0.002`} font={LAYOUT.font} />
    </a-entity>
  )
}

export interface VRCuepoint {
  name: string
  time_start: number
}

export function VRSeekBar({
  position,
  video,
  duration,
  cuepoints,
  onSeekTo,
  onScrubStart,
  onScrubCommit,
  theme
}: {
  position: [number, number, number]
  video: React.RefObject<HTMLVideoElement | null>
  duration: number
  cuepoints: VRCuepoint[]
  onSeekTo: (t: number) => void
  onScrubStart: () => void
  onScrubCommit: () => void
  theme: VrTheme
}) {
  const W = LAYOUT.seekW
  const H = LAYOUT.seekBgH
  const fillRef = useRef<any>(null)
  const thumbRef = useRef<any>(null)
  const playedRef = useRef<any>(null)
  const remainRef = useRef<any>(null)
  const hoverRef = useRef<any>(null)
  const hoverBgRef = useRef<any>(null)
  const hitRef = useRef<any>(null)

  // Synchronize from video events rather than window.requestAnimationFrame:
  // window rAF is commonly throttled/stopped while an immersive XRSession is
  // presenting, which froze the bar after its initial display on Quest.
  useEffect(() => {
    let lastPlayed = ''
    let lastRemain = ''
    const sync = () => {
      const v = video.current
      const dur = v && isFinite(v.duration) && v.duration > 0 ? v.duration : duration
      if (!v || !(dur > 0)) return
      const p = Math.max(0, Math.min(1, v.currentTime / dur))
      const fill = fillRef.current
      if (fill) {
        // Width + center are explicit, avoiding hierarchical scale state that
        // A-Frame could overwrite during component updates.
        fill.setAttribute('geometry', 'width', Math.max(W * p, 0.0001))
        fill.object3D.position.x = -W / 2 + (W * p) / 2
      }
      thumbRef.current?.object3D.position.setX(-W / 2 + W * p)
      const played = fmtClock(v.currentTime)
      const remain = '-' + fmtClock(dur - v.currentTime)
      if (played !== lastPlayed && playedRef.current) {
        playedRef.current.setAttribute('value', played)
        lastPlayed = played
      }
      if (remain !== lastRemain && remainRef.current) {
        remainRef.current.setAttribute('value', remain)
        lastRemain = remain
      }
    }
    const v = video.current
    if (!v) return
    sync()
    v.addEventListener('timeupdate', sync)
    v.addEventListener('seeking', sync)
    v.addEventListener('seeked', sync)
    v.addEventListener('durationchange', sync)
    v.addEventListener('loadedmetadata', sync)
    return () => {
      v.removeEventListener('timeupdate', sync)
      v.removeEventListener('seeking', sync)
      v.removeEventListener('seeked', sync)
      v.removeEventListener('durationchange', sync)
      v.removeEventListener('loadedmetadata', sync)
    }
  }, [duration, video])

  // Hover tooltip + click/drag scrubbing on the invisible hit plane.
  useEffect(() => {
    const hit = hitRef.current
    if (!hit) return
    let scrubbing = false
    // Map the intersection to a fraction via LOCAL x on the hit plane —
    // intersection.uv mirrors when the ray hits the tilted plane's back face.
    const fracAtPoint = (point: any): number | null => {
      if (!point) return null
      const local = hit.object3D.worldToLocal(point.clone())
      return Math.max(0, Math.min(1, (local.x + W / 2) / W))
    }
    const fracAt = (e: any): number | null => fracAtPoint(e.detail?.intersection?.point ?? e.detail?.point)
    const timeAt = (e: any): number | null => {
      const f = fracAt(e)
      if (f === null) return null
      const v = video.current
      const dur = v && isFinite(v.duration) && v.duration > 0 ? v.duration : duration
      if (!(dur > 0)) return null
      return f * dur
    }
    const showHover = (e: any) => {
      const f = fracAt(e)
      const t = f === null ? null : timeAt(e)
      const hov = hoverRef.current
      if (f === null || t === null || !hov) return
      hov.object3D.position.x = -W / 2 + f * W
      hov.setAttribute('value', fmtClock(t))
      hov.setAttribute('visible', true)
      if (hoverBgRef.current) {
        hoverBgRef.current.object3D.position.x = -W / 2 + f * W
        hoverBgRef.current.setAttribute('visible', true)
      }
    }
    const onClick = (e: any) => {
      const t = timeAt(e)
      if (t !== null) onSeekTo(t)
    }
    const onDown = (e: any) => {
      scrubbing = true
      onScrubStart()
      const t = timeAt(e)
      if (t !== null) onSeekTo(t)
    }
    const onMove = (e: any) => {
      showHover(e)
      if (scrubbing) {
        const t = timeAt(e)
        if (t !== null) onSeekTo(t)
      }
    }
    const onUp = () => {
      if (scrubbing) onScrubCommit()
      scrubbing = false
    }
    const onLeave = () => {
      if (scrubbing) onScrubCommit()
      scrubbing = false
      hoverRef.current?.setAttribute('visible', false)
      hoverBgRef.current?.setAttribute('visible', false)
    }
    hit.addEventListener('click', onClick)
    hit.addEventListener('mousedown', onDown)
    hit.addEventListener('mousemove', onMove)
    hit.addEventListener('mouseup', onUp)
    hit.addEventListener('mouseleave', onLeave)
    hit.addEventListener('xbvr-seek-hover', onMove)
    hit.addEventListener('xbvr-seek-hover-end', onLeave)
    return () => {
      hit.removeEventListener('click', onClick)
      hit.removeEventListener('mousedown', onDown)
      hit.removeEventListener('mousemove', onMove)
      hit.removeEventListener('mouseup', onUp)
      hit.removeEventListener('mouseleave', onLeave)
      hit.removeEventListener('xbvr-seek-hover', onMove)
      hit.removeEventListener('xbvr-seek-hover-end', onLeave)
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [duration, onScrubCommit, onScrubStart, onSeekTo])

  return (
    <a-entity position={`${position[0]} ${position[1]} ${position[2]}`}>
      {/* background bar */}
      <a-plane
        width={W}
        height={H}
        material={`shader: flat; src: ${roundedRectSrc()}; transparent: true; color: ${theme.surface3}; opacity: ${LAYOUT.controlOpacity}`}
      />
      {/* progress fill, updated from the media element's time events */}
      <a-plane
        ref={fillRef}
        width={0.0001}
        height={H}
        position={`${-W / 2} 0 0.001`}
        material={`shader: flat; color: ${theme.accent}`}
      />
      {/* thumb dot */}
      <a-plane
        ref={thumbRef}
        width={0.028}
        height={0.028}
        position={`${-W / 2} 0 0.002`}
        material={`shader: flat; src: ${circleSrc()}; transparent: true; color: ${theme.accentFg}`}
      />
      {/* cuepoint ticks */}
      {duration > 0 &&
        cuepoints.map((c, i) => (
          <a-plane
            key={i}
            width={0.005}
            height={H + 0.02}
            position={`${-W / 2 + (W * c.time_start) / duration} 0 0.0015`}
            material={`shader: flat; color: ${theme.warn}; opacity: 0.85; transparent: true`}
          />
        ))}
      {/* hover time tooltip (continuously driven by xbvr-seek-hover in XR) */}
      <a-plane
        ref={hoverBgRef}
        visible="false"
        width={0.26}
        height={0.09}
        position={`0 ${H / 2 + 0.075} 0.0025`}
        material={`shader: flat; src: ${roundedRectSrc()}; transparent: true; color: ${theme.surface}; opacity: ${LAYOUT.tooltipOpacity}; depthWrite: false`}
      />
      <a-text
        ref={hoverRef}
        value="--:--"
        visible="false"
        align="center"
        anchor="center"
        baseline="bottom"
        color={theme.fg}
        scale="0.3 0.3 0.3"
        position={`0 ${H / 2 + 0.075} 0.003`}
        font={LAYOUT.font}
      />
      {/* invisible, taller hit target (still raycastable) */}
      <a-plane
        ref={hitRef}
        class="interactive"
        xbvr-seek-hover
        width={W}
        height={LAYOUT.seekHitH}
        position="0 0 0.004"
        material="shader: flat; opacity: 0; transparent: true; depthWrite: false"
      />
      {/* time labels */}
      <a-text ref={playedRef} value="--:--" align="left" anchor="left" baseline="top" color={theme.muted} scale="0.26 0.26 0.26" position={`${-W / 2} ${-H / 2 - 0.025} 0.002`} font={LAYOUT.font} />
      <a-text ref={remainRef} value="--:--" align="right" anchor="right" baseline="top" color={theme.muted} scale="0.26 0.26 0.26" position={`${W / 2} ${-H / 2 - 0.025} 0.002`} font={LAYOUT.font} />
    </a-entity>
  )
}

export function VRStars({
  position,
  rating,
  onRate,
  theme
}: {
  position: [number, number, number]
  rating: number
  onRate: (n: number) => void
  theme: VrTheme
}) {
  const size = 0.085
  const gap = 0.012
  const stars = [1, 2, 3, 4, 5]
  return (
    <a-entity position={`${position[0]} ${position[1]} ${position[2]}`}>
      {stars.map((i) => (
        <VRButton
          key={i}
          position={[(i - 3) * (size + gap), 0, 0]}
          width={size}
          height={size}
          iconSize={size * 0.7}
          icon="star"
          iconFilled={i <= Math.floor(rating)}
          iconColor={i <= Math.floor(rating) ? theme.warn : theme.muted}
          onClick={() => onRate(i === rating ? 0 : i)}
          theme={theme}
        />
      ))}
    </a-entity>
  )
}
