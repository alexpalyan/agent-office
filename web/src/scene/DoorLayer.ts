/**
 * DoorLayer — clickable, keyboard-accessible door hitboxes in the room
 * with parallelogram highlights matching the wall perspective and green hover glow.
 * Replaces DoorLinks.tsx.
 */

import { Container, Graphics } from 'pixi.js'
import { GlowFilter } from 'pixi-filters'
import { type RoomId } from '../rooms'
import type { RoomCatalog } from '../roomCatalog'
import { getRoom } from '../roomCatalog'
import { t as tr } from '../i18n'
import { doorLabel, roomName } from '../roomText'
import { PX_SCALE, pctToWorldX, pctToWorldY } from './coords'

function doorPoly(w: number, h: number, slopeRightDown: boolean): number[] {
  const dy = Math.min(h * 0.35, w * 0.38)
  if (slopeRightDown) {
    return [0, 0, w, dy, w, h, 0, h - dy]
  }
  return [0, dy, w, 0, w, h - dy, 0, h]
}

export class DoorLayer extends Container {
  private onOpen: (room: RoomId) => void
  private lastKey = ''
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

  constructor(onOpen: (room: RoomId) => void) {
    super()
    this.onOpen = onOpen
  }

  update(room: RoomId, open: ReadonlySet<RoomId>, language: string, catalog?: RoomCatalog): void {
    const doors = getRoom(room, catalog).connections.filter(c => c.door && open.has(c.toRoom))
    const key = `${room}:${language}:${doors.map(d => d.toRoom).join(',')}`
    if (key === this.lastKey) return
    this.lastKey = key

    for (const child of this.removeChildren()) child.destroy({ children: true })

    for (const c of doors) {
      const d = c.door!
      const name = c.label ? doorLabel(c.toRoom, c.label) : roomName(c.toRoom)
      const x = pctToWorldX(d.x)
      const y = pctToWorldY(d.y)
      const w = pctToWorldX(d.w)
      const h = pctToWorldY(d.h)
      const slopeRightDown = !(room === 'corridor' && d.x < 50)
      const poly = doorPoly(w, h, slopeRightDown)

      const hit = new Graphics()
      hit.poly(poly).fill({ color: 0xffffff, alpha: 0.001 })
      hit.position.set(x, y)
      hit.eventMode = 'static'
      hit.cursor = 'pointer'
      hit.accessible = true
      hit.accessibleType = 'button'
      hit.accessibleTitle = tr('ui.rooms.doors.goTo', { room: name })
      hit.on('pointertap', () => this.onOpen(c.toRoom))
      hit.on('pointerover', () => {
        hit.clear()
        hit.poly(poly)
          .fill({ color: 0x2ecc71, alpha: 0.08 })
          .stroke({ color: 0x2ecc71, alpha: 0.75, width: 2.5 })
        hit.filters = [this.hoverGlow]
      })
      hit.on('pointerout', () => {
        hit.filters = null
        hit.clear()
        hit.poly(poly).fill({ color: 0xffffff, alpha: 0.001 })
      })
      this.addChild(hit)
    }
  }
}
