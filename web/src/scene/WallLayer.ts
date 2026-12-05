/**
 * WallLayer — RoomLife (city windows, deploy TV, water cooler bubbles,
 * bell sound waves, fire extinguisher rattle),
 * clickable background-prop crops with PNG masks & hover glow, and incident
 * wall props (days-since sign, beacon + sweep, incident TV, incident board).
 */

import { Container, Graphics, Matrix, Rectangle, Sprite, Text, Texture } from 'pixi.js'
import { GlowFilter } from 'pixi-filters'
import { ADVENT_DOORS, adventLabel, type AdventState } from '../advent'
import { adventCalendarState } from '../adventCalendar'
import { createIncidentState, daysSinceLastIncident, type IncidentState } from '../incident'
import { INCIDENT_ASSETS, incidentAssetUrl } from '../incidentAssets'
import type { TvMode } from '../roomLife'
import { officeWallArt } from '../season'
import { BackdropLayer } from './BackdropLayer'
import { furnitureLabel } from '../roomText'
import { t as tr } from '../i18n'
import { WORLD_W, WORLD_H, PX_SCALE, pctToWorldX, pctToWorldY, prefersReducedMotion } from './coords'
import { loadMirrorExterior } from './mirrorExterior'
import { AutumnGarlandLayer } from './officeGarland'
import { loadTexture } from './textures'

// ---------------------------------------------------------------------------
// RoomLife geometry (measured on office-day.png, 1508 x 1126)
// ---------------------------------------------------------------------------
const TV = { a: 0.89, b: 0.375, c: 0, d: 0.62, e: 1318, f: 363.5 }

const GLASS = [
  { x: 152, y: 292, ux: 436, uy: -170, vx: 0, vy: 348 },
  { x: 672, y: 112, ux: 208, uy: 88, vx: 0, vy: 273 },
]

const BOTTLE = { x: 835, y: 365, w: 35, h: 55 }
const BELL = { x: 917, y: 322, w: 44 }
const EXTINGUISHER = { x: 72, y: 565, w: 46, h: 87, pivotX: 22, pivotY: 11 }
// Original 40×52 calendar mapped to measured poster interiors. These matrices
// come from the inner-frame pixels in interior/office-day.png (1508×1126) and
// the main office background (scaled to the 1508×1126 scene).
const ADVENT_POSTER = { a: 1.65, b: -0.852, c: 0, d: 2.135, x: 64, y: 426 }
const DOOR_SLOT = [13, 2, 20, 7, 16, 0, 10, 22, 5, 18, 3, 11, 21, 8, 1, 15, 23, 6, 12, 19, 4, 17, 9, 14]
const ADVENT_COLS = 4
const DOOR_W = 7.4
const DOOR_H = 4.8
const TREATS = [0xfacc15, 0x22c55e, 0xef4444, 0xe0f2fe, 0xf472b6]

function slotXY(slot: number): [number, number] {
  return [3 + (slot % ADVENT_COLS) * (DOOR_W + 1.33), 16 + Math.floor(slot / ADVENT_COLS) * (DOOR_H + 1)]
}

// Interactive background props cropped from the room art using PNG masks
const WALL_CROPS: Array<{
  id: string
  defaultLabel: string
  x: number
  y: number
  w: number
  h: number
  pivotX?: number
  pivotY?: number
}> = [
  { id: 'water-cooler', defaultLabel: 'Water Cooler', x: 800, y: 330, w: 135, h: 200 },
  {
    id: 'bell',
    defaultLabel: 'Bell',
    x: 895,
    y: 280,
    w: 100,
    h: 135,
  },
  {
    id: 'fire-extinguisher',
    defaultLabel: 'Fire Extinguisher',
    x: 62,
    y: 555,
    w: 70,
    h: 110,
    pivotX: EXTINGUISHER.x + (EXTINGUISHER.pivotX / 100) * EXTINGUISHER.w - 62,
    pivotY: EXTINGUISHER.y + (EXTINGUISHER.pivotY / 100) * EXTINGUISHER.h - 555,
  },
  { id: 'ship-it-poster', defaultLabel: 'Ship It Poster', x: 38, y: 360, w: 115, h: 210 },
  { id: 'kanban-board', defaultLabel: 'Kanban Board', x: 1105, y: 260, w: 215, h: 235 },
  { id: 'tv-monitor', defaultLabel: 'Dashboard', x: 1300, y: 340, w: 125, h: 145 },
]

// Incident wall positions (% of room)
const DOOR_BEACON = { x: 69, y: 21 }
const TV_SCREEN = { x: 90.5, y: 36.5 }
const DAYS_SIGN = { x: 6.6, y: 30.5 }

function onGlass(g: typeof GLASS[number], u: number, v: number): [number, number] {
  return [g.x + u * g.ux + v * g.vx, g.y + u * g.uy + v * g.vy]
}

const LIGHTS: Array<[number, number, number, number]> = Array.from({ length: 44 }, (_, i) => {
  const r = (n: number) => ((Math.sin(i * 12.9898 + n * 78.233) * 43758.5453) % 1 + 1) % 1
  return [i % 3 === 0 ? 1 : 0, 0.04 + r(1) * 0.92, 0.35 + r(2) * 0.33, 6 + r(3) * 14]
})

export interface WallState {
  visible: boolean
  tv: TvMode
  night: number
  incident: IncidentState
  incidentAssetTick: number
  waterBusy: boolean
  bellKey: number
  dayImage: string
  nightImage: string
}

interface WallCropEntry {
  id: string
  defaultLabel: string
  box: { x: number; y: number; w: number; h: number }
  container: Container
  inner: Container
  daySprite: Sprite
  nightSprite: Sprite
  maskSprite: Sprite
  highlightContainer: Container
  highlightSprite: Sprite
  maskPixels: Uint8ClampedArray | null
}

function sampleMaskPixels(tex: Texture, w: number, h: number): Uint8ClampedArray | null {
  try {
    const resource = tex.source.resource as CanvasImageSource | undefined
    if (!resource || typeof document === 'undefined') return null
    const canvas = document.createElement('canvas')
    canvas.width = w
    canvas.height = h
    const ctx = canvas.getContext('2d')
    if (!ctx) return null
    ctx.drawImage(resource, 0, 0, w, h)
    return ctx.getImageData(0, 0, w, h).data
  } catch {
    return null
  }
}

function createGlowMaskTexture(pixels: Uint8ClampedArray, w: number, h: number): Texture | null {
  if (typeof document === 'undefined') return null
  const canvas = document.createElement('canvas')
  canvas.width = w
  canvas.height = h
  const ctx = canvas.getContext('2d')
  if (!ctx) return null
  const image = ctx.createImageData(w, h)
  for (let i = 0; i < pixels.length; i += 4) {
    const brightness = Math.round(0.2126 * pixels[i] + 0.7152 * pixels[i + 1] + 0.0722 * pixels[i + 2])
    image.data[i] = 255
    image.data[i + 1] = 255
    image.data[i + 2] = 255
    image.data[i + 3] = brightness
  }
  ctx.putImageData(image, 0, 0)
  const texture = Texture.from(canvas)
  texture.source.scaleMode = 'nearest'
  return texture
}

export class WallLayer extends Container {
  /** Screen-space root sibling, above wall props and the live task-board notes. */
  readonly foregroundDecorations = new Container()
  /** Incident beam over world objects, composited under scene-wide effects. */
  readonly incidentBeamLayer = new Container()
  private hoverHighlightLayer = new Container()
  private outside = new BackdropLayer()
  private interior = new BackdropLayer()
  private autumnGarland = new AutumnGarlandLayer()
  private mirrorReflection = new Container()
  private reflectedOutside = new BackdropLayer(loadMirrorExterior)
  private reflectedDay: Graphics
  private reflectedNight: Graphics
  private mirrorSkyMask = new Sprite()
  private mirrorSkyMaskUrl: string | null = null
  private windowDecals = new Sprite()
  private mirrorDecals = new Sprite()
  private mirrorMask = new Sprite()
  private glassUrl: string | null = null
  private decoration = new Sprite()
  private decorationGlow = new Sprite()
  private decorationShadow = new Sprite()
  private bellHat = new Sprite()
  private adventContainer: Container
  private adventGfx: Graphics
  private adventText: Text
  private adventState: AdventState | null = null
  private adventStartSec = -1
  private lastAdventKey = ''
  private decorationUrl: string | null = null
  private decorationGlowUrl: string | null = null
  private decorationShadowUrl: string | null = null
  private bellHatUrl: string | null = null
  private nightCityGfx: Graphics
  private dayCityGfx: Graphics

  private tvContainer: Container
  private tvGfx: Graphics
  private tvLabel: Text

  private waterGfx: Graphics
  private bellWavesGfx: Graphics

  private cropEntries = new Map<string, WallCropEntry>()
  private hoverGlow = (() => {
    const f = new GlowFilter({
      color: 0x2ecc71,
      alpha: 0.85,
      distance: 4 * PX_SCALE,
      outerStrength: 4.5,
      innerStrength: 0,
      quality: 0.5,
      knockout: true,
    })
    f.resolution = 'inherit'
    return f
  })()

  // Incident wall props
  private daysContainer: Container
  private daysSprite: Sprite
  private daysDigitsBg: Graphics
  private daysDigitsText: Text
  private lastDaysUrl: string | null = null

  private incidentPropsGroup: Container
  private incidentBeaconLayer = new Container()
  private sweepGfx: Graphics
  private beaconContainer: Container
  private beaconA: Sprite
  private beaconB: Sprite
  private incidentTvContainer: Container
  private incidentTvSprite: Sprite
  private incidentTvLabel: Text
  private boardSprite: Sprite

  private lastBeaconA: string | null = null
  private lastBeaconB: string | null = null
  private lastTvUrl: string | null = null
  private lastBoardUrl: string | null = null

  private lastBellKey = -1
  private bellRingStartSec = -1
  private lastImagesKey = ''
  private imageSeq = 0
  private hoveredCropId: string | null = null

  private onItemClick?: (id: string) => void
  private onHoverTooltip: (tip: { text: string; x: number; y: number } | null) => void

  private state: WallState = {
    visible: false,
    tv: 'dashboard',
    night: 0,
    incident: createIncidentState(),
    incidentAssetTick: 0,
    waterBusy: false,
    bellKey: 0,
    dayImage: '',
    nightImage: '',
  }

  constructor(
    onItemClick?: (id: string) => void,
    onHoverTooltip: (tip: { text: string; x: number; y: number } | null) => void = () => {},
  ) {
    super()
    this.onItemClick = onItemClick
    this.onHoverTooltip = onHoverTooltip

    this.nightCityGfx = new Graphics()
    this.dayCityGfx = new Graphics()
    // Share draw commands so the mirrored city runs on the very same clock.
    this.reflectedNight = new Graphics(this.nightCityGfx.context)
    this.reflectedDay = new Graphics(this.dayCityGfx.context)
    const reflectedCity = new Container()
    reflectedCity.position.set(974, 60)
    reflectedCity.scale.set(-0.46, 0.65)
    reflectedCity.addChild(this.reflectedOutside, this.reflectedNight, this.reflectedDay)
    this.reflectedOutside.setTint(0xc4c8d3, 0xc4c8d3)
    this.mirrorReflection.addChild(reflectedCity)
    // Blending the clipped reflection over the base is equivalent to
    // transmitting it through the base except where the source has holes.
    // In those gaps the original mirror stays opaque.
    this.mirrorReflection.alpha = 0.57
    this.mirrorReflection.visible = false
    this.mirrorReflection.setMask({ mask: this.mirrorSkyMask, channel: 'alpha' })
    this.foregroundDecorations.eventMode = 'none'
    this.incidentBeamLayer.eventMode = 'none'
    this.hoverHighlightLayer.eventMode = 'none'
    this.foregroundDecorations.addChild(
      this.autumnGarland,
      this.decoration,
      this.bellHat,
      this.decorationGlow,
    )
    // The window decals sit behind the frames. The right-hand mirror is
    // opaque, so its portion of the same artwork sits in front.
    this.addChild(
      this.outside, this.nightCityGfx, this.dayCityGfx, this.windowDecals, this.interior,
      this.mirrorSkyMask, this.mirrorReflection, this.mirrorMask, this.mirrorDecals,
      this.decorationShadow,
    )
    this.mirrorDecals.setMask({ mask: this.mirrorMask, channel: 'alpha' })

    // Deploy TV
    this.tvContainer = new Container()
    this.tvContainer.setFromMatrix(new Matrix(TV.a, TV.b, TV.c, TV.d, TV.e, TV.f))
    const tvMask = new Graphics()
    tvMask.rect(0, 0, 100, 100).fill(0xffffff)
    this.tvContainer.addChild(tvMask)
    this.tvContainer.mask = tvMask

    this.tvGfx = new Graphics()
    this.tvLabel = new Text({
      text: '',
      style: {
        fontFamily: 'monospace',
        fontWeight: 'bold',
        fontSize: 12,
        fill: 0xe2e8f0,
      },
    })
    this.tvLabel.position.set(44, 40)
    this.tvContainer.addChild(this.tvGfx, this.tvLabel)
    this.addChild(this.tvContainer)

    // Interactive background prop crops (PNG mask + hover glow + click + animation)
    for (const def of WALL_CROPS) {
      const container = new Container()
      const px = def.pivotX ?? 0
      const py = def.pivotY ?? 0
      container.pivot.set(px, py)
      container.position.set(def.x + px, def.y + py)

      const inner = new Container()
      const daySprite = new Sprite()
      const nightSprite = new Sprite()
      const maskSprite = new Sprite()
      maskSprite.width = def.w
      maskSprite.height = def.h
      inner.addChild(daySprite, nightSprite, maskSprite)
      inner.mask = maskSprite
      container.addChild(inner)

      const highlightContainer = new Container()
      highlightContainer.position.set(def.x + px, def.y + py)
      highlightContainer.pivot.set(px, py)
      highlightContainer.eventMode = 'none'
      highlightContainer.visible = false
      const highlightSprite = new Sprite()
      highlightSprite.width = def.w
      highlightSprite.height = def.h
      highlightSprite.filters = [this.hoverGlow]
      highlightContainer.addChild(highlightSprite)
      this.hoverHighlightLayer.addChild(highlightContainer)

      const entry: WallCropEntry = {
        id: def.id,
        defaultLabel: def.defaultLabel,
        box: def,
        container,
        inner,
        daySprite,
        nightSprite,
        maskSprite,
        highlightContainer,
        highlightSprite,
        maskPixels: null,
      }

      container.hitArea = {
        contains: (lx: number, ly: number) => {
          if (lx < 0 || ly < 0 || lx >= def.w || ly >= def.h) return false
          if (!entry.maskPixels) return true
          const ix = Math.floor(lx)
          const iy = Math.floor(ly)
          const idx = (iy * def.w + ix) * 4
          return entry.maskPixels[idx] > 128
        },
      }
      container.eventMode = 'static'
      container.cursor = 'pointer'
      container.accessible = true
      container.accessibleType = 'button'
      container.accessibleTitle = this.cropLabel(def.id, def.defaultLabel)
      container.on('pointertap', () => this.onItemClick?.(def.id))
      container.on('pointerover', () => {
        this.hoveredCropId = def.id
        this.updateCropHighlights()
        this.onHoverTooltip({
          text: this.cropLabel(def.id, def.defaultLabel),
          x: def.x + def.w / 2,
          y: def.y,
        })
      })
      container.on('pointerout', () => {
        if (this.hoveredCropId === def.id) this.hoveredCropId = null
        this.updateCropHighlights()
        this.onHoverTooltip(null)
      })

      void loadTexture(`/sprites/masks/${def.id}.png`, false).then(maskTex => {
        if (!maskTex || this.destroyed) return
        maskSprite.texture = maskTex
        maskSprite.width = def.w
        maskSprite.height = def.h
        entry.maskPixels = sampleMaskPixels(maskTex, def.w, def.h)
        const glowTexture = entry.maskPixels
          ? createGlowMaskTexture(entry.maskPixels, def.w, def.h)
          : null
        if (glowTexture) highlightSprite.texture = glowTexture
      })

      this.cropEntries.set(def.id, entry)
      this.addChild(container)
    }

    // Reuse the original 40×52 calendar, mapped into the poster's inner frame.
    // It is display-only; pointer events pass through to the poster hotspot.
    this.adventContainer = new Container()
    this.adventContainer.eventMode = 'none'
    const calendarTransform = ADVENT_POSTER
    this.adventContainer.setFromMatrix(new Matrix(
      calendarTransform.a, calendarTransform.b, calendarTransform.c,
      calendarTransform.d, calendarTransform.x, calendarTransform.y,
    ))
    this.adventGfx = new Graphics()
    this.adventText = new Text({
      text: '',
      style: {
        fontFamily: 'monospace',
        fontWeight: 'bold',
        fontSize: 10,
        fill: 0xfde68a,
      },
    })
    this.adventText.anchor.set(0.5, 0.5)
    this.adventText.position.set(20, 8)
    this.adventContainer.addChild(this.adventGfx, this.adventText)
    this.adventContainer.visible = false

    // Water cooler bubbles & bell sound waves
    this.waterGfx = new Graphics()
    this.bellWavesGfx = new Graphics()
    this.addChild(this.waterGfx, this.bellWavesGfx)

    // Days-since sign
    this.daysContainer = new Container()
    this.daysContainer.position.set(pctToWorldX(DAYS_SIGN.x), pctToWorldY(DAYS_SIGN.y))
    this.daysSprite = new Sprite()
    this.daysSprite.anchor.set(0.5, 0.5)
    this.daysDigitsBg = new Graphics()
    this.daysDigitsBg.setFromMatrix(new Matrix(1, Math.tan((-24 * Math.PI) / 180), 0, 1, 0, 0))
    this.daysDigitsText = new Text({
      text: '0',
      style: {
        fontFamily: "'Press Start 2P', monospace",
        fontSize: 14,
        fill: 0xff3b3b,
      },
    })
    this.daysDigitsText.anchor.set(0.5, 0.5)
    this.daysDigitsBg.addChild(this.daysDigitsText)
    this.daysContainer.addChild(this.daysSprite, this.daysDigitsBg)
    this.daysContainer.visible = false
    this.addChild(this.daysContainer)

    // Incident wall props
    this.incidentPropsGroup = new Container()
    this.sweepGfx = new Graphics()
    this.sweepGfx.blendMode = 'screen'
    this.sweepGfx.position.set(pctToWorldX(DOOR_BEACON.x), pctToWorldY(DOOR_BEACON.y))
    const r = pctToWorldX(35)
    for (const startDeg of [0, 180]) {
      const a0 = (startDeg * Math.PI) / 180
      const a1 = ((startDeg + 35) * Math.PI) / 180
      this.sweepGfx.moveTo(0, 0).arc(0, 0, r, a0, a1).lineTo(0, 0).fill({ color: 0xff3232, alpha: 0.45 })
    }
    this.sweepGfx.alpha = 0.35

    this.beaconContainer = new Container()
    this.beaconContainer.position.set(pctToWorldX(DOOR_BEACON.x), pctToWorldY(DOOR_BEACON.y))
    this.beaconA = new Sprite()
    this.beaconA.anchor.set(0.5, 0.5)
    this.beaconB = new Sprite()
    this.beaconB.anchor.set(0.5, 0.5)
    this.beaconContainer.addChild(this.beaconA, this.beaconB)

    this.incidentTvContainer = new Container()
    this.incidentTvContainer.position.set(pctToWorldX(TV_SCREEN.x), pctToWorldY(TV_SCREEN.y))
    const tvGlow = new GlowFilter({
      color: 0xff2828,
      alpha: 0.8,
      distance: 6 * PX_SCALE,
      outerStrength: 2.5,
      innerStrength: 0,
      quality: 0.4,
    })
    tvGlow.resolution = 'inherit'
    this.incidentTvContainer.filters = [tvGlow]
    this.incidentTvSprite = new Sprite()
    this.incidentTvSprite.anchor.set(0.5, 0.5)
    this.incidentTvLabel = new Text({
      text: '',
      style: {
        fontFamily: "'Press Start 2P', monospace",
        fontSize: 10,
        fill: 0xff4d4d,
        letterSpacing: 2,
      },
    })
    this.incidentTvLabel.anchor.set(0.5, 1)
    this.incidentTvContainer.addChild(this.incidentTvSprite, this.incidentTvLabel)

    this.boardSprite = new Sprite()
    this.boardSprite.position.set(1115.1, 270.9)
    this.boardSprite.scale.set(0.3172, 0.3231)
    this.boardSprite.visible = false

    this.incidentBeaconLayer.eventMode = 'none'
    this.incidentBeaconLayer.addChild(this.beaconContainer)
    this.incidentBeaconLayer.visible = false
    this.incidentBeamLayer.addChild(this.sweepGfx)
    this.incidentBeamLayer.visible = false
    this.incidentPropsGroup.addChild(this.incidentTvContainer, this.boardSprite)
    this.incidentPropsGroup.visible = false
    this.addChild(this.incidentPropsGroup)
    this.foregroundDecorations.addChild(
      this.incidentBeaconLayer,
      this.adventContainer,
      this.hoverHighlightLayer,
    )
  }

  update(next: WallState, elapsedSec: number): void {
    this.state = next
    this.visible = next.visible
    this.foregroundDecorations.visible = next.visible
    this.incidentBeamLayer.visible = false
    this.updateCropHighlights()
    if (!next.visible) return

    const adventState = adventCalendarState(new Date(), typeof window === 'undefined' ? '' : window.location.search)
    this.adventState = adventState
    this.adventContainer.visible = adventState !== null
    const boardTransform = ADVENT_POSTER
    this.adventContainer.setFromMatrix(new Matrix(
      boardTransform.a, boardTransform.b, boardTransform.c, boardTransform.d,
      boardTransform.x, boardTransform.y,
    ))
    const calendarBrightness = Math.round(255 - next.night * 50)
    this.adventContainer.tint = calendarBrightness * 0x010101
    if (adventState) {
      if (this.adventStartSec < 0) this.adventStartSec = elapsedSec
      const adventKey = `${JSON.stringify(adventState)}:${adventLabel(adventState)}`
      if (adventKey !== this.lastAdventKey) {
        this.lastAdventKey = adventKey
        this.adventContainer.accessible = true
        this.adventContainer.accessibleType = 'img'
        this.adventContainer.accessibleTitle = adventLabel(adventState)
      }
    } else {
      this.adventStartSec = -1
    }

    if (this.lastBellKey === -1) {
      this.lastBellKey = next.bellKey
    } else if (next.bellKey !== this.lastBellKey) {
      this.lastBellKey = next.bellKey
      this.bellRingStartSec = elapsedSec
    }

    const { outside, decoration, legacyRoom, glass, interiorTint, interiorColorMatrix } = officeWallArt()
    const dayTint = interiorTint?.day ?? 0xffffff
    const nightTint = interiorTint?.night ?? 0xffffff
    for (const crop of this.cropEntries.values()) {
      crop.daySprite.tint = dayTint
      crop.nightSprite.tint = nightTint
      crop.container.accessibleTitle = this.cropLabel(crop.id, crop.defaultLabel)
      crop.inner.visible = true
      crop.container.filters = null
      crop.highlightContainer.visible = this.hoveredCropId === crop.id
      crop.nightSprite.alpha = next.night
      crop.nightSprite.visible = next.night > 0
    }

    const dayImage = legacyRoom?.day ?? next.dayImage
    const nightImage = legacyRoom?.night ?? next.nightImage
    this.outside.update(outside.day, outside.night, next.night)
    this.interior.setTint(dayTint, nightTint)
    this.interior.setWarmWhiteBalance(!!interiorColorMatrix)
    this.interior.update(dayImage, nightImage, next.night)
    this.autumnGarland.update(
      decoration.art === '/rooms/decorations/office-autumn.png' && !legacyRoom,
      next.night,
    )
    const mirrorSkyMaskUrl = legacyRoom ? null : '/sprites/masks/mirror-sky.png'
    if (mirrorSkyMaskUrl !== this.mirrorSkyMaskUrl) {
      this.mirrorReflection.visible = false
      this.mirrorSkyMaskUrl = mirrorSkyMaskUrl
      this.setDecorationTexture(this.mirrorSkyMask, mirrorSkyMaskUrl, () => this.mirrorSkyMaskUrl, true)
    }
    if (mirrorSkyMaskUrl) {
      this.reflectedOutside.update(outside.day, outside.night, next.night)
    }
    const glassUrl = glass ?? null
    if (glassUrl !== this.glassUrl) {
      this.glassUrl = glassUrl
      this.setDecorationTexture(this.windowDecals, glassUrl, () => this.glassUrl)
      this.setDecorationTexture(this.mirrorDecals, glassUrl, () => this.glassUrl)
      const maskUrl = glassUrl
        ? '/sprites/masks/mirror.png' : null
      this.setDecorationTexture(this.mirrorMask, maskUrl, () => this.glassUrl === glassUrl ? maskUrl : null, true)
    }

    if (decoration.art !== this.decorationUrl) {
      this.decorationUrl = decoration.art
      this.setDecorationTexture(this.decoration, decoration.art, () => this.decorationUrl)
    }
    const bellHatUrl = !legacyRoom &&
      decoration.art === '/rooms/decorations/office-xmas.png'
      ? '/rooms/decorations/office-xmas-bell-hat.png'
      : null
    if (bellHatUrl !== this.bellHatUrl) {
      this.bellHatUrl = bellHatUrl
      this.setDecorationTexture(this.bellHat, bellHatUrl, () => this.bellHatUrl)
    }
    if (decoration.glow !== this.decorationGlowUrl) {
      this.decorationGlowUrl = decoration.glow
      this.setDecorationTexture(this.decorationGlow, decoration.glow, () => this.decorationGlowUrl)
    }
    const shadowUrl = decoration.shadow ?? null
    if (shadowUrl !== this.decorationShadowUrl) {
      this.decorationShadowUrl = shadowUrl
      this.setDecorationTexture(this.decorationShadow, shadowUrl, () => this.decorationShadowUrl)
    }
    // Keep the night palette close to the painted legacy decorations.
    const brightness = Math.round(255 - next.night * 50)
    this.decoration.tint = brightness * 0x010101
    this.bellHat.tint = this.decoration.tint
    this.decorationShadow.alpha = Math.max(0, 1 - next.night * 0.85)
    this.windowDecals.tint = this.decoration.tint
    this.mirrorDecals.tint = this.decoration.tint
    this.decorationGlow.alpha = next.night

    const imgKey = `${dayImage}|${nightImage}`
    if (imgKey !== this.lastImagesKey) {
      this.lastImagesKey = imgKey
      const seq = ++this.imageSeq
      void Promise.all([loadTexture(dayImage, false), loadTexture(nightImage, false)]).then(([dayTex, nightTex]) => {
        if (seq !== this.imageSeq || this.destroyed) return
        if (dayTex && !dayTex.destroyed) {
          for (const crop of this.cropEntries.values()) {
            crop.daySprite.texture = new Texture({
              source: dayTex.source,
              frame: new Rectangle(crop.box.x, crop.box.y, crop.box.w, crop.box.h),
            })
          }
        }
        if (nightTex && !nightTex.destroyed) {
          for (const crop of this.cropEntries.values()) {
            crop.nightSprite.texture = new Texture({
              source: nightTex.source,
              frame: new Rectangle(crop.box.x, crop.box.y, crop.box.w, crop.box.h),
            })
          }
        }
      })
    }

    // Incident wall props
    const active = next.incident.variant === 'incident'
    const daysUrl = incidentAssetUrl('daysSign')
    if (daysUrl) {
      const n = active ? 0 : daysSinceLastIncident()
      this.daysDigitsText.text = String(n)
      this.daysDigitsText.style.fontSize = n >= 100 ? 8 : n >= 10 ? 10 : 14
      if (this.lastDaysUrl !== daysUrl) {
        this.lastDaysUrl = daysUrl
        const targetW = pctToWorldX(7.2)
        void loadTexture(daysUrl, true).then(tex => {
          if (!tex || this.destroyed || this.lastDaysUrl !== daysUrl) return
          this.daysSprite.texture = tex
          const h = targetW * (tex.height / Math.max(1, tex.width))
          this.daysSprite.width = targetW
          this.daysSprite.height = h
          const dw = targetW * 0.18
          const dh = h * 0.32
          this.daysDigitsBg.clear()
          this.daysDigitsBg.rect(-dw / 2, -dh / 2, dw, dh).fill(0x0d0d12)
          this.daysDigitsBg.position.set(targetW * 0.5 - targetW * 0.04 - dw / 2, -h * 0.5 + h * 0.15 + dh / 2)
          this.daysContainer.visible = true
        })
      } else if (this.daysSprite.texture !== Texture.EMPTY) {
        this.daysContainer.visible = true
      }
    } else {
      this.daysContainer.visible = false
    }

    this.incidentPropsGroup.visible = active
    this.incidentBeaconLayer.visible = active
    this.incidentBeamLayer.visible = active
    if (active) {
      const bA = incidentAssetUrl('beacon')
      const bB = incidentAssetUrl('beaconLit')
      if (bA && this.lastBeaconA !== bA) {
        this.lastBeaconA = bA
        const w = pctToWorldX(3.2)
        void loadTexture(bA, true).then(tex => {
          if (!tex || this.destroyed || this.lastBeaconA !== bA) return
          this.beaconA.texture = tex
          this.beaconA.width = w
          this.beaconA.height = w * (tex.height / Math.max(1, tex.width))
        })
      }
      if (bB && this.lastBeaconB !== bB) {
        this.lastBeaconB = bB
        const w = pctToWorldX(3.2)
        void loadTexture(bB, true).then(tex => {
          if (!tex || this.destroyed || this.lastBeaconB !== bB) return
          this.beaconB.texture = tex
          this.beaconB.width = w
          this.beaconB.height = w * (tex.height / Math.max(1, tex.width))
        })
      }

      const tvUrl = incidentAssetUrl('statusScreen')
      if (tvUrl) {
        this.incidentTvLabel.text = tvUrl !== INCIDENT_ASSETS.statusScreen.intended ? tr('ui.incident.rollback') : ''
        this.incidentTvLabel.visible = this.incidentTvLabel.text.length > 0
        if (this.lastTvUrl !== tvUrl) {
          this.lastTvUrl = tvUrl
          const w = pctToWorldX(8)
          void loadTexture(tvUrl, true).then(tex => {
            if (!tex || this.destroyed || this.lastTvUrl !== tvUrl) return
            this.incidentTvSprite.texture = tex
            const h = w * (tex.height / Math.max(1, tex.width))
            this.incidentTvSprite.width = w
            this.incidentTvSprite.height = h
            this.incidentTvLabel.position.set(0, h * 0.38)
            this.incidentTvContainer.visible = true
          })
        }
      } else {
        this.incidentTvContainer.visible = false
      }

      const boardUrl = incidentAssetUrl('incidentBoard')
      if (boardUrl && this.lastBoardUrl !== boardUrl) {
        this.lastBoardUrl = boardUrl
        void loadTexture(boardUrl, true).then(tex => {
          if (!tex || this.destroyed || this.lastBoardUrl !== boardUrl) return
          this.boardSprite.texture = tex
          this.boardSprite.scale.set(0.3172, 0.3231)
          this.boardSprite.visible = true
        })
      } else if (!boardUrl) {
        this.boardSprite.visible = false
      }
    }
  }

  private setDecorationTexture(sprite: Sprite, url: string | null, currentUrl: () => string | null, nearest = false): void {
    sprite.texture = Texture.EMPTY
    if (!url) return
    void loadTexture(url, nearest).then(texture => {
      if (!texture || this.destroyed || url !== currentUrl()) return
      sprite.texture = texture
      sprite.width = WORLD_W
      sprite.height = WORLD_H
    })
  }

  tick(elapsedSec: number): void {
    if (!this.visible) return
    this.mirrorReflection.visible = this.mirrorSkyMask.texture !== Texture.EMPTY
    const move = !prefersReducedMotion()
    const { night, tv, incident, waterBusy } = this.state
    if (this.adventState && this.adventContainer.visible) this.drawAdvent(this.adventState, elapsedSec, move)
    const isIncident = incident.variant === 'incident'

    // 1. City windows
    this.nightCityGfx.clear()
    this.dayCityGfx.clear()
    if (night > 0.05) {
      this.nightCityGfx.alpha = night
      this.reflectedNight.alpha = night * 0.8
      for (let i = 0; i < LIGHTS.length; i++) {
        const [pane, u, v, dur] = LIGHTS[i]
        let op = 0.7
        if (move) {
          const p = (elapsedSec % dur) / dur
          const t1 = 0.5 + (i % 4) * 0.1
          const t2 = 0.52 + (i % 4) * 0.1
          if (p >= t2 && p < 0.95) op = 0
          else if (p >= t1 && p < t2) op = 0.7 * (1 - (p - t1) / (t2 - t1))
          else if (p >= 0.95) op = 0.7 * ((p - 0.95) / 0.05)
        }
        if (op > 0.01) {
          const [lx, ly] = onGlass(GLASS[pane], u, v)
          this.nightCityGfx.rect(lx, ly, 3, 4).fill({ color: 0xfde68a, alpha: op })
        }
      }
      if (move) {
        const p = (elapsedSec % 26) / 26
        const [px, py] = onGlass(GLASS[0], -0.05 + p * 1.1, 0.12)
        const blinkP = (elapsedSec % 1.2) / 1.2
        const redAlpha = blinkP < 0.1 || blinkP > 0.9 ? 1 : 0
        if (redAlpha > 0) this.nightCityGfx.circle(px, py, 2.5).fill({ color: 0xef4444, alpha: redAlpha })
        this.nightCityGfx.circle(px - 6, py, 1.5).fill(0xf8fafc)
      }
    }

    if (night < 0.95 && move) {
      this.dayCityGfx.alpha = (1 - night) * 0.75
      this.reflectedDay.alpha = this.dayCityGfx.alpha * 0.8
      const clouds: Array<[number, number, number]> = [[0.1, 70, 0], [0.22, 95, -30], [0.05, 120, -70]]
      for (let i = 0; i < clouds.length; i++) {
        const [v, dur, begin] = clouds[i]
        const pane = GLASS[i === 1 ? 1 : 0]
        const p = (((elapsedSec - begin) % dur) + dur) % dur / dur
        const [cx, cy] = onGlass(pane, -0.3 + p * 1.6, v)
        this.dayCityGfx.ellipse(cx, cy, 34, 10).fill(0xffffff)
        this.dayCityGfx.ellipse(cx - 14, cy - 6, 16, 9).fill(0xffffff)
        this.dayCityGfx.ellipse(cx + 12, cy - 7, 18, 10).fill(0xffffff)
      }
    }

    // 2. Deploy TV
    this.tvContainer.visible = !isIncident
    if (!isIncident) {
      this.drawTv(tv, elapsedSec, move)
    }

    // 3. Water cooler bubbles
    this.waterGfx.clear()
    if (waterBusy && move) {
      const xs = [843, 852, 861]
      for (let i = 0; i < xs.length; i++) {
        const dur = 1.6 + i * 0.3
        const p = (((elapsedSec - i * 0.5) % dur) + dur) % dur / dur
        const cy = BOTTLE.y + BOTTLE.h - p * (BOTTLE.h - 4)
        const alpha = p < 0.5 ? p * 2 * 0.9 : (1 - p) * 2 * 0.9
        this.waterGfx.circle(xs[i], cy, 2.6).stroke({ color: 0xf0f9ff, width: 1.4, alpha })
      }
    }

    // 4. Bell sound waves. The bell itself stays fixed in every season/theme.
    const ringAge = this.bellRingStartSec >= 0 ? elapsedSec - this.bellRingStartSec : -1
    const ringing = ringAge >= 0 && ringAge < 2.4
    this.bellWavesGfx.clear()
    if (ringing && move) {
      for (const begin of [0, 0.35]) {
        const wAge = ringAge - begin
        if (wAge >= 0 && wAge < 2.1) {
          const wp = (wAge % 0.7) / 0.7
          const alpha = wp < 0.5 ? wp * 2 : (1 - wp) * 2
          const dx = wp * 8
          const x0 = BELL.x + BELL.w + 4 + dx
          const y0 = BELL.y + 6
          this.bellWavesGfx.moveTo(x0, y0)
          this.bellWavesGfx.quadraticCurveTo(x0 + 8, y0 + 14, x0, y0 + 28)
          this.bellWavesGfx.stroke({ color: 0xfde68a, width: 2.5, alpha, cap: 'round' })
        }
      }
    }

    // 5. Extinguisher rattle (applied directly to the masked fire-extinguisher crop)
    const extCrop = this.cropEntries.get('fire-extinguisher')
    if (extCrop) {
      if (isIncident && move) {
        const p = (elapsedSec % 0.5) / 0.5
        const deg = p < 0.25 ? -(p / 0.25) * 3 : p < 0.75 ? -3 + ((p - 0.25) / 0.5) * 6 : 3 - ((p - 0.75) / 0.25) * 3
        extCrop.container.rotation = (deg * Math.PI) / 180
      } else {
        extCrop.container.rotation = 0
      }
    }

    // Incident wall props
    if (this.daysContainer.visible) {
      this.daysDigitsText.alpha = isIncident && move && (elapsedSec % 1) > 0.6 ? 0.25 : 1
    }
    if (isIncident) {
      this.sweepGfx.visible = move
      if (move) {
        this.sweepGfx.rotation = ((elapsedSec % 1.2) / 1.2) * Math.PI * 2
      }
      this.beaconB.visible = move && (elapsedSec % 0.83) >= 0.415
      this.incidentTvContainer.alpha = move ? 0.925 + 0.075 * Math.cos((elapsedSec / 2.4) * Math.PI * 2) : 1
    }
  }

  private drawTv(mode: TvMode, elapsedSec: number, move: boolean): void {
    const g = this.tvGfx
    g.clear()
    this.tvLabel.visible = false

    if (mode === 'dashboard') {
      g.rect(0, 0, 100, 100).fill(0x0b1220)
      g.rect(0, 0, 100, 14).fill(0x1e293b)
      const dotAlpha = move ? 0.65 + 0.35 * Math.cos((elapsedSec / 2) * Math.PI * 2) : 1
      g.circle(7, 7, 3).fill({ color: 0x22c55e, alpha: dotAlpha })
      g.rect(14, 5, 30, 4).fill(0x94a3b8)
      const dx = move ? -((elapsedSec % 5) / 5) * 50 : 0
      const pts: [number, number][] = [
        [0, 60], [10, 52], [20, 58], [30, 40], [40, 48], [50, 60],
        [60, 52], [70, 58], [80, 40], [90, 48], [100, 60],
        [110, 52], [120, 58], [130, 40], [140, 48], [150, 60],
      ]
      g.moveTo(pts[0][0] + dx, pts[0][1])
      for (let i = 1; i < pts.length; i++) g.lineTo(pts[i][0] + dx, pts[i][1])
      g.stroke({ color: 0x22c55e, width: 3 })
      for (const x of [8, 40, 72]) g.roundRect(x, 80, 22, 8, 4).fill(0x166534)
    } else if (mode === 'deploying') {
      g.rect(0, 0, 100, 100).fill(0x0b1220)
      g.circle(22, 46, 12).stroke({ color: 0x1e293b, width: 5 })
      const startAngle = move ? ((elapsedSec % 1) * Math.PI * 2) : 0
      g.arc(22, 46, 12, startAngle, startAngle + Math.PI * 0.55).stroke({ color: 0x38bdf8, width: 5 })
      this.setTvLabel(tr('ui.rooms.tv.deploying'), 0xe2e8f0)
      g.rect(44, 66, 50, 6).fill(0x1e293b)
      const pw = move ? ((elapsedSec % 6) / 6) * 50 : 50
      g.rect(44, 66, pw, 6).fill(0x38bdf8)
    } else if (mode === 'shipped') {
      g.rect(0, 0, 100, 100).fill(0x052e16)
      g.moveTo(10, 46).lineTo(20, 58).lineTo(36, 30)
      g.stroke({ color: 0x22c55e, width: 7, cap: 'round', join: 'round' })
      this.setTvLabel(tr('ui.rooms.tv.shipped'), 0xbbf7d0)
    } else if (mode === 'failed') {
      const flash = move && (elapsedSec % 1) >= 0.5
      g.rect(0, 0, 100, 100).fill(flash ? 0x7f1d1d : 0x450a0a)
      g.moveTo(12, 32).lineTo(34, 58).moveTo(34, 32).lineTo(12, 58)
      g.stroke({ color: 0xef4444, width: 7, cap: 'round' })
      this.setTvLabel(tr('ui.rooms.tv.rollback'), 0xfecaca)
    }
  }

  private setTvLabel(text: string, color: number): void {
    this.tvLabel.text = text
    this.tvLabel.style.fill = color
    this.tvLabel.visible = true
    const maxW = 52
    this.tvLabel.scale.set(1)
    if (this.tvLabel.width > maxW && this.tvLabel.width > 0) {
      this.tvLabel.scale.x = maxW / this.tvLabel.width
    }
  }

  private cropLabel(id: string, fallback: string): string {
    if (id === 'ship-it-poster' && this.adventState) {
      return `${tr('ui.rooms.furniture.adventCalendar')}\n${adventLabel(this.adventState)}`
    }
    return furnitureLabel(id, fallback)
  }

  private updateCropHighlights(): void {
    for (const crop of this.cropEntries.values()) {
      crop.highlightContainer.visible = this.foregroundDecorations.visible && this.hoveredCropId === crop.id
    }
  }

  private drawAdvent(state: AdventState, elapsedSec: number, move: boolean): void {
    const g = this.adventGfx
    g.clear()
    g.roundRect(0.5, 0.5, 39, 51, 1.5).fill(0x991b1b)

    g.rect(2, 2, 36, 12).fill(state.kind.startsWith('new-year') ? 0x1e3a8a : 0x166534)
    if (state.kind === 'christmas') {
      this.adventText.visible = false
      const alpha = move ? 0.725 + 0.275 * Math.cos((elapsedSec / 1.2) * Math.PI * 2) : 1
      g.poly([20, 3.5, 21.6, 7, 25.4, 7.3, 22.5, 9.7, 23.4, 13, 20, 11.2, 16.6, 13, 17.5, 9.7, 14.6, 7.3, 18.4, 7])
      g.fill({ color: 0xfde047, alpha })
    } else {
      const txt = state.kind === 'advent' ? String(state.sleeps)
        : state.kind === 'new-year-countdown' ? String(state.days)
        : String(state.year)
      this.adventText.text = txt
      this.adventText.style.fontSize = state.kind === 'new-year' ? 8 : 10
      this.adventText.visible = true
    }

    if (state.kind === 'new-year' && move) {
      const sparks: Array<[number, number, number, number]> = [
        [7, 6, 0xf472b6, 0], [33, 5, 0x60a5fa, 0.7], [29, 10, 0xfacc15, 1.3],
      ]
      for (const [cx, cy, color, begin] of sparks) {
        const p = (((elapsedSec - begin) % 2) + 2) % 2 / 2
        g.circle(cx, cy, p * 4).stroke({ color, width: 0.8, alpha: 1 - p })
      }
    }

    const age = this.adventStartSec >= 0 ? elapsedSec - this.adventStartSec : 2
    for (let i = 0; i < ADVENT_DOORS; i++) {
      const n = i + 1
      const [x, y] = slotXY(DOOR_SLOT[n - 1])
      const open = state.kind !== 'advent' || n < state.day
      const today = state.kind === 'advent' && n === state.day

      g.rect(x, y, DOOR_W, DOOR_H).fill(0x1f2937)
      if (open || today) {
        g.circle(x + DOOR_W / 2, y + DOOR_H / 2, 1.4).fill(TREATS[n % TREATS.length])
      }
      if (!open) {
        let sx = 1
        if (today) {
          if (!move) sx = 0.15
          else if (age >= 0.8 && age < 2) sx = 1 - ((age - 0.8) / 1.2) * 0.85
          else if (age >= 2) sx = 0.15
        }
        g.rect(x, y, DOOR_W * sx, DOOR_H).fill(0xfef3c7).stroke({ color: 0xb45309, width: 0.4 })
      }
      if (today) {
        const glowAlpha = move ? 0.625 + 0.375 * Math.cos((elapsedSec / 1.6) * Math.PI * 2) : 1
        g.rect(x - 0.6, y - 0.6, DOOR_W + 1.2, DOOR_H + 1.2).stroke({ color: 0xfbbf24, width: 0.9, alpha: glowAlpha })
      }
    }
  }
}
