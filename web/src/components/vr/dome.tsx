import { VIDEO_ID } from './aframe'

/*
 * VrDome — the per-eye video dome entities, rendered inside the dome rig in
 * WebXRPlayer (the rig owns drag rotation, zoom scale and recenter; these
 * entities are pure projection).
 *
 * Equirect projections go through aframe-stereo-component (stereo/stereocam);
 * fisheye projections through the custom xbvr-fisheye shader component.
 * Changing projection re-keys the wrapper in WebXRPlayer so the stereo
 * component re-initializes (its UV split happens in init()).
 * FOV changes for fisheye are NOT keyed — xbvr-fisheye rebuilds on update().
 */

export type EquirectConfig = { kind: 'equirect'; mode: 'half' | 'full'; split: 'horizontal' | 'vertical'; stereo: boolean }
export type FisheyeConfig = { kind: 'fisheye'; fov: number }
export type VrConfig = EquirectConfig | FisheyeConfig

export function vrConfigFor(projection: string): VrConfig {
  switch (projection) {
    case '180_tb':
      return { kind: 'equirect', mode: 'half', split: 'vertical', stereo: true }
    case '360_tb':
      return { kind: 'equirect', mode: 'full', split: 'vertical', stereo: true }
    case '360_sbs':
      return { kind: 'equirect', mode: 'full', split: 'horizontal', stereo: true }
    case '360_mono':
      return { kind: 'equirect', mode: 'full', split: 'horizontal', stereo: false }
    case '180_mono':
    case 'flat':
    case 'mono':
      return { kind: 'equirect', mode: 'half', split: 'horizontal', stereo: false }
    case 'fisheye':
      return { kind: 'fisheye', fov: 180 }
    case 'fisheye190':
    case 'rf52':
      return { kind: 'fisheye', fov: 190 }
    case 'mkx200':
      return { kind: 'fisheye', fov: 200 }
    case 'mkx220':
    case 'vrca220':
      return { kind: 'fisheye', fov: 220 }
    case '180_sbs':
    default:
      return { kind: 'equirect', mode: 'half', split: 'horizontal', stereo: true }
  }
}

// Projection override options for the panel submenu. Values are valid inputs
// to vrConfigFor; null = auto (follow the file's projection).
export const PROJECTION_OPTIONS: { value: string | null; label: string }[] = [
  { value: null, label: 'auto' },
  { value: '180_sbs', label: '180 SBS' },
  { value: '360_tb', label: '360 TB' },
  { value: '180_mono', label: '180 mono' },
  { value: '360_mono', label: '360 mono' },
  { value: 'fisheye190', label: 'Fisheye 190°' },
  { value: 'mkx200', label: 'Fisheye 200°' },
  { value: 'vrca220', label: 'Fisheye 220°' }
]

export const FOV_MIN = 150
export const FOV_MAX = 230
export const FOV_STEP = 10
// Zoom is a virtual dolly in meters (the domes translate toward the viewer);
// the dome radius is fixed at 10, so this range keeps the viewer inside.
export const ZOOM_MIN = -10
export const ZOOM_MAX = 7
export const ZOOM_STEP = 0.5

/* NOTE: the video dome entities deliberately do NOT carry the `.dome` class.
   Raycast targets live on a separate invisible low-poly proxy sphere inside
   the rig (see WebXRPlayer) — raycasting these high-triangle domes every
   frame in JS crushed the frame rate on Quest-class hardware. */

export function VrDome({ cfg, fov }: { cfg: VrConfig; fov?: number }) {
  if (cfg.kind === 'fisheye') {
    const f = fov ?? cfg.fov
    // The xbvr-fisheye component replaces the placeholder geometry with a
    // fisheye-UV dome; the material stays the stock flat shader (identical
    // color pipeline to the equirect path). Keep xbvr-fisheye LAST so
    // geometry/material initialize first.
    const ent = (eye: string) => (
      <a-entity
        key={eye}
        geometry="primitive: sphere; radius: 10; segmentsWidth: 8; segmentsHeight: 8"
        material={`shader: flat; src: #${VIDEO_ID}; side: back; npot: true`}
        xbvr-fisheye={`eye: ${eye}; fov: ${f}; src: #${VIDEO_ID}`}
      />
    )
    return (
      <>
        {ent('left')}
        {ent('right')}
      </>
    )
  }

  if (cfg.stereo) {
    // aframe-stereo-component pattern: it rebuilds the dome geometry from the
    // `geometry` attribute (mode: half = 180° azimuth dome) and rotates the
    // mesh to face -Z; the entity-level scale=-1 un-mirrors the backside view.
    const ent = (eye: string) => (
      <a-entity
        key={eye}
        geometry="primitive: sphere; radius: 10; segmentsWidth: 64; segmentsHeight: 64"
        material={`shader: flat; src: #${VIDEO_ID}; side: back`}
        scale="-1 1 1"
        stereo={`eye: ${eye}; split: ${cfg.split}; mode: ${cfg.mode}`}
      />
    )
    return (
      <>
        {ent('left')}
        {ent('right')}
      </>
    )
  }

  // Mono: single dome on layer 0 (both eyes). phiStart -180 centers the half
  // dome on -Z without any entity rotation.
  return (
    <a-entity
      geometry={`primitive: sphere; radius: 10; segmentsWidth: 64; segmentsHeight: 64${cfg.mode === 'half' ? '; phiStart: -180; phiLength: 180' : ''}`}
      material={`shader: flat; src: #${VIDEO_ID}; side: back`}
      scale="-1 1 1"
    />
  )
}
