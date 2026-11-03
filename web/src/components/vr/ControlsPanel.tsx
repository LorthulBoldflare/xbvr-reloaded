import { useState } from 'react'
import type { Scene } from '../../api/types'
import { LAYOUT, fmtClock } from './layout'
import type { VrTheme } from './theme'
import { roundedRectSrc } from './theme'
import { VRButton, SectionHeader, VRSeekBar, VRStars, type VRCuepoint } from './widgets'
import { PROJECTION_OPTIONS } from './dome'
import { AR_OPACITIES, RENDER_SCALES, SHARPEN_SCALES, type AROpacity, type PerformanceDiagnostics, type RefreshPreference, type RenderScale, type SharpenScale } from './performance'

/*
 * ControlsPanel — the world-locked 3D control panel. Pure layout: it renders
 * rows top-down from LAYOUT constants and computes its own backdrop height
 * from the visible rows (collapsible sections change it). All behavior lives
 * in the `actions` callbacks supplied by WebXRPlayer.
 */

export interface PanelState {
  playing: boolean
  projOverride: string | null
  projectionLabel: string // effective projection, for the section header
  isFisheye: boolean
  fov: number
  zoomDist: number // virtual dolly in meters (negative = zoom out)
  msaaEnabled: boolean
  foveationEnabled: boolean
  anisotropyEnabled: boolean
  mipmapEnabled: boolean
  isARMode: boolean
  transparencyEnabled: boolean
  arOpacity: AROpacity
  renderScale: RenderScale
  sharpenScale: SharpenScale
  performance: PerformanceDiagnostics
}

export interface PanelActions {
  togglePlay(): void
  seekBy(d: number): void
  seekTo(t: number): void
  scrubStarted(): void
  scrubCommitted(): void
  recenter(): void
  exit(): void
  rate(n: number): void
  toggleFlag(list: 'favourite' | 'watchlist'): void
  setProjection(v: string | null): void
  fovBy(d: number): void
  zoomBy(d: number): void
  setRefreshPreference(v: RefreshPreference): void
  toggleMsaa(): void
  toggleFoveation(): void
  toggleAnisotropy(): void
  toggleMipmap(): void
  toggleTransparency(): void
  setAROpacity(v: AROpacity): void
  setRenderScale(v: RenderScale): void
  setSharpenScale(v: SharpenScale): void
}

const CUE_PAGE = 8 // 4 x 2 grid

export function ControlsPanel({
  video,
  scene,
  duration,
  state,
  actions,
  theme
}: {
  video: React.RefObject<HTMLVideoElement | null>
  scene: Scene | null
  duration: number
  state: PanelState
  actions: PanelActions
  theme: VrTheme
}) {
  const [cueOpen, setCueOpen] = useState(false)
  const [cuePage, setCuePage] = useState(0)
  const [projOpen, setProjOpen] = useState(false)
  const [perfOpen, setPerfOpen] = useState(false)

  const contentW = LAYOUT.panelWidth - 2 * LAYOUT.pad
  const pillH = 0.07
  const pillGap = 0.035
  const cuepoints: VRCuepoint[] = (scene?.cuepoints ?? []).map((c) => ({ name: c.name, time_start: c.time_start }))
  const cuePages = Math.max(1, Math.ceil(cuepoints.length / CUE_PAGE))
  const cuePageClamped = Math.min(cuePage, cuePages - 1)
  const visibleCues = cuepoints.slice(cuePageClamped * CUE_PAGE, cuePageClamped * CUE_PAGE + CUE_PAGE)

  // --- header row: stars + flags left, EXIT right
  const headerRow = (
    <>
      {scene && (
        <>
          <VRStars position={[-contentW / 2 + 0.25, 0, LAYOUT.zWidget]} rating={scene.star_rating} onRate={actions.rate} theme={theme} />
          <VRButton
            position={[-contentW / 2 + 0.57, 0, LAYOUT.zWidget]}
            icon="heart"
            active={scene.favourite}
            activeColor={theme.danger}
            iconColor={theme.muted}
            onClick={() => actions.toggleFlag('favourite')}
            theme={theme}
          />
          <VRButton
            position={[-contentW / 2 + 0.68, 0, LAYOUT.zWidget]}
            icon="bookmark"
            active={scene.watchlist}
            activeColor={theme.ok}
            iconColor={theme.muted}
            onClick={() => actions.toggleFlag('watchlist')}
            theme={theme}
          />
        </>
      )}
      {state.isARMode && (
        <VRButton
          position={[contentW / 2 - 0.4, 0, LAYOUT.zWidget]}
          width={0.38}
          height={pillH}
          label={state.transparencyEnabled ? 'TRANSPARENCY ON' : 'TRANSPARENCY'}
          active={state.transparencyEnabled}
          activeColor={theme.ok}
          onClick={actions.toggleTransparency}
          theme={theme}
        />
      )}
      <VRButton
        position={[contentW / 2 - 0.1, 0, LAYOUT.zWidget]}
        width={0.18}
        height={pillH}
        label="✕ EXIT"
        onClick={actions.exit}
        theme={theme}
        bg={theme.surface2}
        activeColor={theme.danger}
      />
    </>
  )

  // --- seek bar row
  const seekRow = (
    <VRSeekBar position={[0, 0, LAYOUT.zRow]} video={video} duration={duration} cuepoints={cuepoints} onSeekTo={actions.seekTo} onScrubStart={actions.scrubStarted} onScrubCommit={actions.scrubCommitted} theme={theme} />
  )

  const opacityPillW = 0.2
  const opacityGroupW = AR_OPACITIES.length * opacityPillW + (AR_OPACITIES.length - 1) * pillGap
  const opacityRow = (
    <>
      <a-text value="VIDEO OPACITY" align="left" anchor="left" baseline="center" color={theme.muted} scale="0.2 0.2 0.2" position={`${-contentW / 2 + 0.04} 0 ${LAYOUT.zText}`} font={LAYOUT.font} />
      {AR_OPACITIES.map((opacity, i) => {
        const active = state.arOpacity === opacity
        return (
          <VRButton
            key={opacity}
            position={[contentW / 2 - opacityGroupW + opacityPillW / 2 + i * (opacityPillW + pillGap), 0, LAYOUT.zWidget]}
            width={opacityPillW}
            height={pillH}
            label={`${Math.round(opacity * 100)}%`}
            active={active}
            bg={active ? theme.accent : undefined}
            activeColor={theme.accentFg}
            onClick={() => actions.setAROpacity(opacity)}
            theme={theme}
          />
        )
      })}
    </>
  )

  // --- transport row: compact, centered WebUI-style pills
  const tb = 0.22
  const playSize = 0.09
  const transportGap = 0.035
  const transportItems = [tb, playSize, tb, LAYOUT.btn]
  const transportW = transportItems.reduce((sum, w) => sum + w, 0) + transportGap * (transportItems.length - 1)
  const transportCenters: number[] = []
  let transportX = -transportW / 2
  for (const width of transportItems) {
    transportCenters.push(transportX + width / 2)
    transportX += width + transportGap
  }
  const transportRow = (
    <>
      <VRButton position={[transportCenters[0], 0, LAYOUT.zWidget]} width={tb} height={pillH} label="-10s" onClick={() => actions.seekBy(-10)} theme={theme} />
      <VRButton
        position={[transportCenters[1], 0, LAYOUT.zWidget]}
        width={playSize}
        height={playSize}
        icon={state.playing ? 'pause' : 'play'}
        iconFilled
        iconColor={theme.accentFg}
        primary
        onClick={actions.togglePlay}
        theme={theme}
      />
      <VRButton position={[transportCenters[2], 0, LAYOUT.zWidget]} width={tb} height={pillH} label="+10s" onClick={() => actions.seekBy(10)} theme={theme} />
      <VRButton position={[transportCenters[3], 0, LAYOUT.zWidget]} icon="recenter" onClick={actions.recenter} theme={theme} />
    </>
  )

  // --- cuepoints section (collapsible, paged 4x2)
  const cueHeader = (
    <SectionHeader
      position={[0, 0, LAYOUT.zRow]}
      label={`Cuepoints (${cuepoints.length})`}
      open={cueOpen}
      onToggle={() => setCueOpen((o) => !o)}
      theme={theme}
      width={contentW}
    />
  )
  const chipW = 0.34
  const chipGap = 0.035
  const gridW = 4 * chipW + 3 * chipGap
  const cueGrid = (
    <>
      {visibleCues.map((c, i) => {
        const col = i % 4
        const row = Math.floor(i / 4)
        return (
          <VRButton
            key={cuePageClamped * CUE_PAGE + i}
            position={[-gridW / 2 + chipW / 2 + col * (chipW + chipGap) - 0.06, LAYOUT.cueGridH / 2 - LAYOUT.chipH / 2 - row * (LAYOUT.chipH + 0.035), LAYOUT.zWidget]}
            width={chipW}
            height={LAYOUT.chipH}
            label={c.name.length > 14 ? c.name.slice(0, 13) + '…' : c.name}
            sublabel={fmtClock(c.time_start)}
            onClick={() => actions.seekTo(c.time_start)}
            theme={theme}
          />
        )
      })}
      {cuePages > 1 && (
        <>
          <VRButton
            position={[contentW / 2 - 0.055, LAYOUT.cueGridH / 2 - 0.055, LAYOUT.zWidget]}
            width={LAYOUT.btn}
            height={LAYOUT.btn}
            icon="up"
            disabled={cuePageClamped === 0}
            onClick={() => setCuePage((p) => Math.max(0, p - 1))}
            theme={theme}
          />
          <VRButton
            position={[contentW / 2 - 0.055, -LAYOUT.cueGridH / 2 + 0.055, LAYOUT.zWidget]}
            width={LAYOUT.btn}
            height={LAYOUT.btn}
            icon="down"
            disabled={cuePageClamped >= cuePages - 1}
            onClick={() => setCuePage((p) => Math.min(cuePages - 1, p + 1))}
            theme={theme}
          />
          <a-text
            value={`${cuePageClamped + 1}/${cuePages}`}
            align="center"
            anchor="center"
            baseline="center"
            color={theme.muted}
            scale="0.22 0.22 0.22"
            position={`${contentW / 2 - 0.055} 0 ${LAYOUT.zText}`}
            font={LAYOUT.font}
          />
        </>
      )}
    </>
  )

  // --- projection section (collapsible)
  const projHeader = (
    <SectionHeader
      position={[0, 0, LAYOUT.zRow]}
      label={`Projection: ${state.projectionLabel}`}
      open={projOpen}
      onToggle={() => setProjOpen((o) => !o)}
      theme={theme}
      width={contentW}
    />
  )
  const projGrid = (
    <>
      {PROJECTION_OPTIONS.map((opt, i) => {
        const col = i % 4
        const row = Math.floor(i / 4)
        const active = state.projOverride === opt.value
        return (
          <VRButton
            key={opt.label}
            position={[-gridW / 2 + chipW / 2 + col * (chipW + chipGap), LAYOUT.projGridH / 2 - LAYOUT.chipH / 2 - row * (LAYOUT.chipH + 0.035), LAYOUT.zWidget]}
            width={chipW}
            height={LAYOUT.chipH}
            label={opt.label}
            active={active}
            bg={active ? theme.accent : undefined}
            activeColor={theme.accentFg}
            iconColor={active ? theme.accentFg : undefined}
            onClick={() => actions.setProjection(opt.value)}
            theme={theme}
          />
        )
      })}
    </>
  )
  const fovZoomRow = (
    <>
      <a-text value="FOV" align="right" anchor="right" baseline="center" color={theme.muted} scale="0.26 0.26 0.26" position={`-0.63 0 ${LAYOUT.zText}`} font={LAYOUT.font} />
      <VRButton position={[-0.5, 0, LAYOUT.zWidget]} icon="minus" disabled={!state.isFisheye} onClick={() => actions.fovBy(-10)} theme={theme} />
      <a-text
        value={state.isFisheye ? `${Math.round(state.fov)}°` : '—'}
        align="center"
        anchor="center"
        baseline="center"
        color={theme.fg}
        scale="0.28 0.28 0.28"
        position={`-0.32 0 ${LAYOUT.zText}`}
        font={LAYOUT.font}
      />
      <VRButton position={[-0.14, 0, LAYOUT.zWidget]} icon="plus" disabled={!state.isFisheye} onClick={() => actions.fovBy(10)} theme={theme} />
      <a-text value="ZOOM" align="right" anchor="right" baseline="center" color={theme.muted} scale="0.26 0.26 0.26" position={`0.14 0 ${LAYOUT.zText}`} font={LAYOUT.font} />
      <VRButton position={[0.27, 0, LAYOUT.zWidget]} icon="minus" onClick={() => actions.zoomBy(-1)} theme={theme} />
      <a-text
        value={`×${(10 / (10 - state.zoomDist)).toFixed(1)}`}
        align="center"
        anchor="center"
        baseline="center"
        color={theme.fg}
        scale="0.28 0.28 0.28"
        position={`0.45 0 ${LAYOUT.zText}`}
        font={LAYOUT.font}
      />
      <VRButton position={[0.63, 0, LAYOUT.zWidget]} icon="plus" onClick={() => actions.zoomBy(1)} theme={theme} />
    </>
  )

  const perf = state.performance
  const refreshOptions: RefreshPreference[] = ['auto', ...perf.supportedRates]
  const refreshWidths = refreshOptions.map((rate) => (rate === 'auto' ? 0.28 : 0.2))
  const refreshTotalW = refreshWidths.reduce((sum, width) => sum + width, 0) + pillGap * Math.max(0, refreshWidths.length - 1)
  const refreshRow = (
    <>
      <a-text value="REFRESH" align="left" anchor="left" baseline="center" color={theme.muted} scale="0.2 0.2 0.2" position={`${-contentW / 2 + 0.04} 0 ${LAYOUT.zText}`} font={LAYOUT.font} />
      {refreshOptions.map((rate, i) => {
        const selected = perf.preference === rate
        const label = rate === 'auto' ? `Auto · ${Math.round(perf.activeRate ?? 0) || '—'}` : `${rate} Hz`
        const w = refreshWidths[i]
        const priorWidth = refreshWidths.slice(0, i).reduce((sum, width) => sum + width + pillGap, 0)
        return (
          <VRButton
            key={String(rate)}
            position={[contentW / 2 - refreshTotalW + priorWidth + w / 2, 0, LAYOUT.zWidget]}
            width={w}
            height={pillH}
            label={label}
            active={selected}
            bg={selected ? theme.accent : undefined}
            onClick={() => actions.setRefreshPreference(rate)}
            theme={theme}
          />
        )
      })}
    </>
  )

  const perfHeader = (
    <SectionHeader
      position={[0, 0, LAYOUT.zRow]}
      label="Performance"
      open={perfOpen}
      onToggle={() => setPerfOpen((o) => !o)}
      theme={theme}
      width={contentW}
    />
  )
  const renderToggles = [
    { label: 'MSAA', active: state.msaaEnabled, toggle: actions.toggleMsaa, sublabel: 'next open' },
    { label: 'FOVEAT', active: state.foveationEnabled, toggle: actions.toggleFoveation },
    { label: 'ANISO', active: state.anisotropyEnabled, toggle: actions.toggleAnisotropy },
    { label: 'MIPMAP', active: state.mipmapEnabled, toggle: actions.toggleMipmap }
  ]
  const renderToggleW = 0.36
  const renderToggleGap = 0.05
  const renderToggleTotal = renderToggles.length * renderToggleW + (renderToggles.length - 1) * renderToggleGap
  const renderToggleRow = (
    <>
      {renderToggles.map((toggle, i) => (
        <VRButton
          key={toggle.label}
          position={[-renderToggleTotal / 2 + renderToggleW / 2 + i * (renderToggleW + renderToggleGap), 0, LAYOUT.zWidget]}
          width={renderToggleW}
          height={pillH}
          label={toggle.label}
          sublabel={toggle.sublabel}
          active={toggle.active}
          activeColor={theme.accentFg}
          bg={toggle.active ? theme.ok : undefined}
          onClick={toggle.toggle}
          theme={theme}
        />
      ))}
    </>
  )
  const qualityScaleRow = <T extends number>(label: string, options: readonly T[], selected: T, setValue: (scale: T) => void, digits: number) => {
    const optionW = 0.22
    const groupW = options.length * optionW + (options.length - 1) * pillGap
    return (
    <>
      <a-text value={label} align="left" anchor="left" baseline="center" color={theme.muted} scale="0.2 0.2 0.2" position={`${-contentW / 2 + 0.04} 0 ${LAYOUT.zText}`} font={LAYOUT.font} />
      {options.map((scale, i) => {
        const active = selected === scale
        return (
          <VRButton
            key={scale}
            position={[contentW / 2 - groupW + optionW / 2 + i * (optionW + pillGap), 0, LAYOUT.zWidget]}
            width={optionW}
            height={pillH}
            label={`${scale.toFixed(digits)}x`}
            active={active}
            bg={active ? theme.accent : undefined}
            activeColor={theme.accentFg}
            onClick={() => setValue(scale)}
            theme={theme}
          />
        )
      })}
    </>
    )
  }
  const renderScaleRow = qualityScaleRow('RESOLUTION', RENDER_SCALES, state.renderScale, actions.setRenderScale, 1)
  const sharpenScaleRow = qualityScaleRow('SHARPEN', SHARPEN_SCALES, state.sharpenScale, actions.setSharpenScale, 0)
  const fmt = (n: number | null | undefined, digits = 1) => (n == null || !isFinite(n) ? '—' : n.toFixed(digits))
  const diagnosticLines = [
    `XR  target ${fmt(perf.requestedRate, 0)} Hz · runtime ${fmt(perf.activeRate, 0)} Hz · app ${fmt(perf.xr?.callbackRateHz)} fps`,
    `XR interval  avg ${fmt(perf.xr?.frameIntervalMeanMs)} ms · p95 ${fmt(perf.xr?.frameIntervalP95Ms)} ms · max ${fmt(perf.xr?.frameIntervalMaxMs)} ms`,
    `Video  ${(video.current?.videoWidth || 0)}×${(video.current?.videoHeight || 0)} · ${fmt(perf.sourceFps, 0)} fps · ${perf.codec || '—'}`,
    `Video presented  ${fmt(perf.video?.presentedFrameRateHz)} fps · rVFC ${fmt(perf.video?.rvfcCallbackRateHz)} fps`,
    `Render  MSAA ${perf.msaa ? 'on' : 'off'} · foveation ${(perf.foveation ?? 0) > 0 ? 'on' : 'off'} · aniso ${perf.anisotropy ? 'on' : 'off'} · mipmap ${perf.mipmap ? 'on' : 'off'}`,
    `Quality  resolution ${perf.renderScale.toFixed(1)}x · sharpening ${perf.sharpenScale.toFixed(0)}x`,
    `Decode  dropped ${perf.video?.droppedVideoFrames ?? '—'}/${perf.video?.totalVideoFrames ?? '—'} (${perf.video?.droppedRatio == null ? '—' : `${(perf.video.droppedRatio * 100).toFixed(2)}%`})`,
    `Decode ready  ${fmt(perf.video?.processingDurationMeanMs)} ms    ${perf.lastReason ? `last drop: ${perf.lastReason}` : 'stable'}`
  ]
  const diagnosticsRow = (
    <>
      {diagnosticLines.map((line, i) => (
        <a-text
          key={line}
          value={line}
          align="left"
          anchor="left"
          baseline="center"
          color={i === 0 ? theme.fg : theme.muted}
          scale="0.22 0.22 0.22"
          position={`${-contentW / 2 + 0.04} ${LAYOUT.diagnosticsH / 2 - 0.03 - i * 0.038} ${LAYOUT.zText}`}
          font={LAYOUT.font}
        />
      ))}
    </>
  )

  // ---- assemble rows top-down ---------------------------------------------
  const rowDefs: { key: string; h: number; node: React.ReactNode }[] = [
    { key: 'header', h: LAYOUT.headerRowH, node: headerRow }
  ]
  if (state.isARMode && state.transparencyEnabled) rowDefs.push({ key: 'opacity', h: LAYOUT.opacityRowH, node: opacityRow })
  rowDefs.push(
    { key: 'seek', h: LAYOUT.seekRowH, node: seekRow },
    { key: 'transport', h: LAYOUT.transportRowH, node: transportRow }
  )
  if (cuepoints.length > 0) {
    rowDefs.push({ key: 'cue', h: LAYOUT.sectionRowH, node: cueHeader })
    if (cueOpen) rowDefs.push({ key: 'cuegrid', h: LAYOUT.cueGridH, node: cueGrid })
  }
  rowDefs.push({ key: 'proj', h: LAYOUT.sectionRowH, node: projHeader })
  if (projOpen) {
    rowDefs.push({ key: 'projgrid', h: LAYOUT.projGridH, node: projGrid })
    rowDefs.push({ key: 'fovzoom', h: LAYOUT.fovZoomRowH, node: fovZoomRow })
    if (perf.supportedRates.length > 0) rowDefs.push({ key: 'refresh', h: LAYOUT.refreshRowH, node: refreshRow })
  }
  rowDefs.push({ key: 'perf', h: LAYOUT.sectionRowH, node: perfHeader })
  if (perfOpen) {
    rowDefs.push({ key: 'render-toggles', h: LAYOUT.renderToggleRowH, node: renderToggleRow })
    rowDefs.push({ key: 'render-scale', h: LAYOUT.qualityScaleRowH, node: renderScaleRow })
    rowDefs.push({ key: 'sharpen-scale', h: LAYOUT.qualityScaleRowH, node: sharpenScaleRow })
    rowDefs.push({ key: 'perfdiag', h: LAYOUT.diagnosticsH, node: diagnosticsRow })
  }

  const rowsTotal = rowDefs.reduce((a, r) => a + r.h, 0) + LAYOUT.rowGap * (rowDefs.length - 1)
  const panelH = rowsTotal + 2 * LAYOUT.pad

  let y = panelH / 2 - LAYOUT.pad
  const rendered = rowDefs.map((r) => {
    const cy = y - r.h / 2
    y -= r.h + LAYOUT.rowGap
    return (
      <a-entity key={r.key} position={`0 ${cy} 0`}>
        {r.node}
      </a-entity>
    )
  })

  return (
    <a-entity>
      {/* backdrop — interactive so clicks on the panel don't fall through to
          the dome behind it (dome clicks toggle the UI) */}
      <a-plane
        class="interactive"
        width={LAYOUT.panelWidth}
        height={panelH}
        position="0 0 -0.002"
        material={`shader: flat; src: ${roundedRectSrc()}; transparent: true; color: ${theme.surface}; opacity: ${LAYOUT.panelOpacity}`}
      />
      {rendered}
    </a-entity>
  )
}
