/**
 * interactions.ts — every main-room furniture/hotspot interaction target
 * (walkTo) must lie inside MAIN_ROOM.walkableArea so the boss never stands
 * on a counter or inside a wall, and facingToward turns him toward the item.
 */

import { describe, expect, it } from 'vitest'
import { facingToward, getInteraction } from '../src/interactions'
import { ROOMS } from '../src/rooms'
import { adventLabel } from '../src/advent'

const MAIN_ROOM = ROOMS['main-office']

function inPoly(p: { x: number; y: number }, poly: { x: number; y: number }[]): boolean {
  let inside = false
  for (let i = 0, j = poly.length - 1; i < poly.length; j = i++) {
    const a = poly[i]
    const b = poly[j]
    if ((a.y > p.y) !== (b.y > p.y) && p.x < ((b.x - a.x) * (p.y - a.y)) / (b.y - a.y) + a.x) {
      inside = !inside
    }
  }
  return inside
}

describe('getInteraction walkTo targets', () => {
  const walkable = MAIN_ROOM.walkableArea!
  const ids = [...new Set([...MAIN_ROOM.furniture.map(f => f.id), 'whiteboard'])]
    .filter(id => getInteraction(id, null) !== null)

  it.each(ids)('%s walkTo is inside MAIN_ROOM.walkableArea', id => {
    const interaction = getInteraction(id, null)!
    expect(
      inPoly(interaction.walkTo, walkable),
      `${id} walkTo (${interaction.walkTo.x}, ${interaction.walkTo.y}) is outside walkableArea`,
    ).toBe(true)
  })
})

describe('facingToward', () => {
  it('maps quadrants to spriteFacing (dx >= 0 -> *-right, dy < 0 -> rear-*)', () => {
    expect(facingToward({ x: 50, y: 50 }, { x: 60, y: 40 })).toBe('rear-right')
    expect(facingToward({ x: 50, y: 50 }, { x: 40, y: 40 })).toBe('rear-left')
    expect(facingToward({ x: 50, y: 50 }, { x: 60, y: 60 })).toBe('front-right')
    expect(facingToward({ x: 50, y: 50 }, { x: 40, y: 60 })).toBe('front-left')
    expect(facingToward({ x: 50, y: 50 }, { x: 50, y: 50 })).toBe('front-right')
  })

  it.each(['kanban-board', 'tv-monitor', 'coffee'])('%s derives rear-right', id => {
    const interaction = getInteraction(id, null)!
    const item = MAIN_ROOM.furniture.find(f => f.id === id)!
    expect(facingToward(interaction.walkTo, item)).toBe('rear-right')
  })
})

describe('Ship It poster / Advent calendar interaction', () => {
  const calendar = { kind: 'advent', day: 3, sleeps: 22 } as const

  it('celebrates the calendar while it is active, and keeps the rocket outside its date range', () => {
    const active = getInteraction('ship-it-poster', null, calendar)!
    expect(active.effect).toBe('/sprites/effects/party.png')
    expect(active.chatMessage).toContain(adventLabel(calendar))
    expect(active.walkTo).toEqual({ x: 16, y: 55 })

    const inactive = getInteraction('ship-it-poster', null, null)!
    expect(inactive.effect).toBe('/sprites/effects/rocket.png')
  })
})
