/**
 * FurnitureLayer — room furniture sprites, clickable hotspots, DeskScreensPixi,
 * coffee steam, and printer output page inside the sortable worldContainer.
 * Replaces FurnitureRenderer.tsx.
 */

import { Container, Graphics, Sprite } from 'pixi.js'
import { GlowFilter } from 'pixi-filters'
import type { FurnitureItem } from '../rooms'
import { ASSETS } from '../assets'
import { seasonalUrl } from '../season'
import { DESK_GEOMETRY, type DeskScreen } from '../screens'
import { furnitureLabel } from '../roomText'
import { t as tr } from '../i18n'
import { PX_SCALE, pctToWorldX, pctToWorldY, prefersReducedMotion } from './coords'
import { loadTexture } from './textures'
import { DeskScreensPixi } from './DeskScreensPixi'

const CLICKABLE_TYPES = new Set([
  'coffee-machine', 'filing-cabinet', 'printer',
  'plant-monstera', 'plant-snake', 'plant-money',
  'hotspot',
])

// Background-painted props handled via cropped sub-textures in WallLayer
const WALL_CROP_HOTSPOTS = new Set([
  'fire-extinguisher',
  'ship-it-poster',
  'water-cooler',
  'bell',
  'kanban-board',
  'tv-monitor',
])

function resolveSpriteUrl(sprite: string): string | null {
  if (!ASSETS[sprite] && sprite.includes(':')) return null
  return seasonalUrl(ASSETS[sprite] ? ASSETS[sprite].path : sprite)
}

interface ManagedFurniture {
  id: string
  container: Container
  sprite?: Sprite
  spriteName?: string
  url?: string | null
  desk?: DeskScreensPixi
  steamGfx?: Graphics
  printGfx?: Graphics
  targetH: number
  skewY?: number
}

export class FurnitureLayer {
  private world: Container
  private items = new Map<string, ManagedFurniture>()
  private onItemClick?: (id: string) => void
  private onDeskClick?: (id: string) => void
  private onHoverLabel: (tooltip: { text: string; x: number; y: number } | null) => void
  private lastPrintJob: { ok: boolean; at: number } | null = null
  private printStartSec = -1
  private hoveredId: string | null = null
  private hoverGlow = (() => {
    const f = new GlowFilter({
      color: 0x2ecc71,
      alpha: 0.85,
      distance: 4 * PX_SCALE,
      outerStrength: 4.5,
      innerStrength: 0,
      quality: 0.5,
    })
    f.resolution = 'inherit'
    return f
  })()

  constructor(
    world: Container,
    onItemClick: ((id: string) => void) | undefined,
    onDeskClick: ((id: string) => void) | undefined,
    onHoverLabel: (tooltip: { text: string; x: number; y: number } | null) => void,
  ) {
    this.world = world
    this.onItemClick = onItemClick
    this.onDeskClick = onDeskClick
    this.onHoverLabel = onHoverLabel
  }

  update(
    list: FurnitureItem[],
    screens: Record<string, DeskScreen> | undefined,
    printJob: { ok: boolean; at: number } | null | undefined,
    interactive: boolean,
    hireableDeskIds: ReadonlySet<string>,
    seasonKey: number,
    language: string,
    elapsedSec: number,
  ): void {
    void seasonKey
    void language

    if (printJob && (!this.lastPrintJob || printJob.at !== this.lastPrintJob.at)) {
      this.lastPrintJob = printJob
      this.printStartSec = elapsedSec
    } else if (!printJob) {
      this.lastPrintJob = null
    }

    const seen = new Set<string>()
    for (const item of list) {
      if (item.type === 'hotspot' && interactive && WALL_CROP_HOTSPOTS.has(item.id)) {
        continue
      }

      seen.add(item.id)
      const hireableDesk = item.type === 'desk-standing' && hireableDeskIds.has(item.id)
      const clickable = interactive && (CLICKABLE_TYPES.has(item.type) || !!item.interactive || hireableDesk)
      const isPlant = item.type.startsWith('plant-')
      const label = hireableDesk ? tr('ui.hire.clickDesk') : item.label
        ? furnitureLabel(item.id, item.label)
        : isPlant ? tr('ui.rooms.furniture.waterPlant') : undefined
      const wx = pctToWorldX(item.x)
      const wy = pctToWorldY(item.y)

      if (item.type === 'hotspot') {
        let entry = this.items.get(item.id)
        if (!entry) {
          const c = new Container()
          const hw = pctToWorldX(6)
          const hh = pctToWorldY(8)
          const g = new Graphics()
          g.rect(-hw / 2, -hh / 2, hw, hh).fill({ color: 0xffffff, alpha: 0.001 })
          c.addChild(g)
          entry = { id: item.id, container: c, targetH: hh }
          this.items.set(item.id, entry)
          this.world.addChild(c)
        }
        entry.container.position.set(wx, wy)
        entry.container.zIndex = 10
        this.bindInteraction(entry.container, undefined, item.id, clickable, label, wx, wy - 20)
        continue
      }

      const url = resolveSpriteUrl(item.sprite)
      if (!url) {
        const old = this.items.get(item.id)
        if (old) {
          this.world.removeChild(old.container)
          old.container.destroy({ children: true })
          this.items.delete(item.id)
        }
        continue
      }

      const targetH = (ASSETS[item.sprite]?.height ?? 64) * PX_SCALE
      let entry = this.items.get(item.id)
      const needsRebuild = !entry || entry.spriteName !== item.sprite

      if (needsRebuild) {
        if (entry) {
          this.world.removeChild(entry.container)
          entry.container.destroy({ children: true })
        }
        const c = new Container()
        const sp = new Sprite()
        sp.anchor.set(0.5, 1)
        c.addChild(sp)

        entry = {
          id: item.id,
          container: c,
          sprite: sp,
          spriteName: item.sprite,
          url: null,
          targetH,
          skewY: item.skewY,
        }

        if (item.sprite === 'coffee-on') {
          const steam = new Graphics()
          entry.steamGfx = steam
          c.addChild(steam)
        }
        if (item.type === 'printer' && item.sprite !== 'printer-broken') {
          const pg = new Graphics()
          entry.printGfx = pg
          c.addChild(pg)
        }

        this.items.set(item.id, entry)
        this.world.addChild(c)
      }

      const currentEntry = entry!
      currentEntry.container.position.set(wx, wy)
      currentEntry.container.zIndex = item.zIndex ?? Math.round(item.y)
      if (item.skewY) {
        currentEntry.container.skew.y = (item.skewY * Math.PI) / 180
      } else {
        currentEntry.container.skew.y = 0
      }

      if (currentEntry.url !== url) {
        currentEntry.url = url
        const targetItem = item
        void loadTexture(url, true).then(tex => {
          if (!tex || currentEntry.container.destroyed || currentEntry.url !== url) return
          const sp = currentEntry.sprite!
          sp.texture = tex
          const ratio = tex.width / Math.max(1, tex.height)
          const w = targetH * ratio
          sp.width = w
          sp.height = targetH

          const deskGeo = DESK_GEOMETRY[targetItem.sprite]
          if (deskGeo && !currentEntry.desk) {
            const desk = new DeskScreensPixi(deskGeo, w / deskGeo.w, targetH / deskGeo.h)
            desk.backContainer.position.set(-w / 2, -targetH)
            desk.frontContainer.position.set(-w / 2, -targetH)
            currentEntry.container.addChildAt(desk.backContainer, 0)
            currentEntry.container.addChild(desk.frontContainer)
            currentEntry.desk = desk
          }
        })
      }

      if (currentEntry.desk) {
        const deskScreen: DeskScreen = screens?.[item.id] ?? ['off', 'off']
        currentEntry.desk.setScreens(deskScreen)
      }

      const tipText = label || (clickable ? tr('ui.rooms.furniture.clickToInteract') : undefined)
      this.bindInteraction(currentEntry.container, currentEntry.sprite, item.id, clickable, tipText, wx, wy - targetH)
    }

    for (const [id, entry] of this.items) {
      if (!seen.has(id)) {
        if (this.hoveredId === id) {
          this.hoveredId = null
          this.onHoverLabel(null)
        }
        this.world.removeChild(entry.container)
        entry.container.destroy({ children: true })
        this.items.delete(id)
      }
    }
  }

  private bindInteraction(
    container: Container,
    sprite: Sprite | undefined,
    itemId: string,
    clickable: boolean,
    label: string | undefined,
    tipX: number,
    tipY: number,
  ): void {
    container.removeAllListeners()
    if (sprite) {
      sprite.filters = clickable && this.hoveredId === itemId ? [this.hoverGlow] : null
    }

    if (clickable && this.onItemClick) {
      container.eventMode = 'static'
      container.cursor = 'pointer'
      if (label) {
        container.accessible = true
        container.accessibleType = 'button'
        container.accessibleTitle = label
      } else {
        container.accessible = false
      }
      container.on('pointertap', () => {
        if (itemId.startsWith('desk-')) this.onDeskClick?.(itemId)
        else this.onItemClick?.(itemId)
      })
    } else {
      container.eventMode = label ? 'static' : 'none'
      container.cursor = 'default'
      container.accessible = false
    }

    if (label || (clickable && sprite)) {
      container.on('pointerover', () => {
        this.hoveredId = itemId
        if (clickable && sprite) sprite.filters = [this.hoverGlow]
        if (label) this.onHoverLabel({ text: label, x: tipX, y: tipY })
      })
      container.on('pointerout', () => {
        if (this.hoveredId === itemId) this.hoveredId = null
        if (sprite) sprite.filters = null
        if (label) this.onHoverLabel(null)
      })
    }
  }

  tick(elapsedSec: number): void {
    const move = !prefersReducedMotion()
    for (const entry of this.items.values()) {
      if (entry.desk) {
        entry.desk.tick(elapsedSec)
      }
      if (entry.steamGfx && entry.sprite && entry.sprite.width > 0) {
        const g = entry.steamGfx
        g.clear()
        if (move) {
          const w = entry.sprite.width
          const h = entry.sprite.height
          const ox = -w * 0.45
          const oy = -h * 1.48
          const sw = (w * 0.55) / 100
          const sh = (h * 0.7) / 100
          const streams: Array<[number, number, number]> = [[30, 2.6, 0], [55, 3.1, 0.9], [75, 2.8, 1.7]]
          for (const [sx, dur, begin] of streams) {
            const p = (((elapsedSec - begin) % dur) + dur) % dur / dur
            const alpha = p < 0.5 ? p * 2 * 0.7 : (1 - p) * 2 * 0.7
            const dy = (10 - p * 30) * sh
            const x = ox + sx * sw
            const y = oy + 100 * sh + dy
            g.moveTo(x, y)
            g.quadraticCurveTo(x - 10 * sw, y - 20 * sh, x, y - 40 * sh)
            g.quadraticCurveTo(x + 10 * sw, y - 60 * sh, x, y - 80 * sh)
            g.stroke({ color: 0xf1f5f9, width: 5 * sw, alpha, cap: 'round' })
          }
        }
      }
      if (entry.printGfx && entry.sprite && entry.sprite.width > 0) {
        const g = entry.printGfx
        g.clear()
        if (this.lastPrintJob && this.printStartSec >= 0) {
          const age = elapsedSec - this.printStartSec
          if (age >= 0 && age < 5) {
            const p = age / 5
            let alpha = 1
            let dx = 0
            let dy = 0
            if (move) {
              alpha = p < 0.15 ? p / 0.15 : p < 0.8 ? 1 : (1 - p) / 0.2
              const slide = p < 0.35 ? p / 0.35 : 1
              dx = 9 * (1 - slide)
              dy = -9 * (1 - slide)
            }
            const w = entry.sprite.width
            const h = entry.sprite.height
            const sx = w / 100
            const sy = h / 100
            const ox = -w / 2 + dx * sx
            const oy = -h + dy * sy
            g.poly([
              ox + 15 * sx, oy + 72 * sy,
              ox + 37 * sx, oy + 63 * sy,
              ox + 48 * sx, oy + 75 * sy,
              ox + 25 * sx, oy + 83 * sy,
            ]).fill({ color: 0xf8fafc, alpha }).stroke({ color: 0x94a3b8, width: 0.6 * sx, alpha })
            g.poly([
              ox + 17.5 * sx, oy + 72 * sy,
              ox + 37 * sx, oy + 64 * sy,
              ox + 39 * sx, oy + 66.5 * sy,
              ox + 19.5 * sx, oy + 74.5 * sy,
            ]).fill({ color: this.lastPrintJob.ok ? 0x22c55e : 0xef4444, alpha })
            for (let i = 0; i < 3; i++) {
              g.moveTo(ox + (22 + i * 2) * sx, oy + (76 + i * 2.2) * sy)
              g.lineTo(ox + (38 + i * 2) * sx, oy + (69.5 + i * 2.2) * sy)
              g.stroke({ color: 0x94a3b8, width: 0.8 * sx, alpha })
            }
          }
        }
      }
    }
  }
}
