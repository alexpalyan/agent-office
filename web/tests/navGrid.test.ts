import { describe, it, expect } from 'vitest'
import { ROOMS } from '../src/rooms'
import { depthAt, findGridPath, findRoomPath, NAV_CELL, navGridFor, setDeskWorkers, WORKER_CLEARANCE } from '../src/navGrid'
import { getDirectionFromDelta } from '../src/scene/CharacterLayer'

const room = ROOMS['main-office']
const grid = navGridFor('main-office')!
const door = room.entryPoint
const spots = room.agentSpots

// Every way an office walk starts or ends: the door and every spot
const ends = [door, ...spots]

/** Whether segment a-b crosses polygon `poly`'s inside (sampled) */
function crosses(a: { x: number; y: number }, b: { x: number; y: number }, poly: { x: number; y: number }[]) {
  const inPoly = (p: { x: number; y: number }) => {
    let inside = false
    for (let i = 0, j = poly.length - 1; i < poly.length; j = i++) {
      const u = poly[i], v = poly[j]
      if ((u.y > p.y) !== (v.y > p.y) && p.x < ((v.x - u.x) * (p.y - u.y)) / (v.y - u.y) + u.x) inside = !inside
    }
    return inside
  }
  for (let t = 0; t <= 1; t += 0.01) if (inPoly({ x: a.x + (b.x - a.x) * t, y: a.y + (b.y - a.y) * t })) return true
  return false
}

describe('office walks go around the furniture', () => {
  it('finds a way between the door and every spot, and between every two spots', () => {
    for (const a of ends) for (const b of ends) {
      if (a === b) continue
      const path = findGridPath(grid, a, b)
      expect(path, `${JSON.stringify(a)} -> ${JSON.stringify(b)}`).not.toBeNull()
    }
  })

  it('never walks through a desk between corners (the first and last steps to a spot aside)', () => {
    for (const a of ends) for (const b of ends) {
      if (a === b) continue
      const path = findGridPath(grid, a, b)!
      // Corner to corner: the part the grid is responsible for
      for (let i = 0; i + 1 < path.length; i++) {
        for (const o of grid.obstacles) expect(crosses(path[i], path[i + 1], o)).toBe(false)
      }
    }
  })

  it('keeps no spot inside a desk', () => {
    for (const s of spots) for (const o of grid.obstacles) expect(crosses(s, s, o), s.id).toBe(false)
  })
})

describe('walkers face where they go', () => {
  it('shows the face walking down the screen and the back walking up, turned the way they go', () => {
    // Most sprites: `-left` is the figure's own left, so it turns to the viewer's right
    expect(getDirectionFromDelta(-1, 1, 'front-left')).toBe('front-right')
    expect(getDirectionFromDelta(1, 1, 'front-left')).toBe('front-left')
    expect(getDirectionFromDelta(-1, -1, 'front-left')).toBe('rear-right')
    expect(getDirectionFromDelta(1, -1, 'front-left')).toBe('rear-left')
  })
  it('keeps face or back on a level walk', () => {
    expect(getDirectionFromDelta(1, 0.01, 'rear-left')).toBe('rear-left')
    expect(getDirectionFromDelta(-1, -0.01, 'front-left')).toBe('front-right')
  })
})

const walkable = (p: { x: number; y: number }) => grid.free[Math.floor(p.y / NAV_CELL) * grid.cols + Math.floor(p.x / NAV_CELL)] === 1

describe('figures in front of a desk are drawn over it', () => {
  // desk-3d (right island, back right) is drawn at z 71 (its y)
  it('puts someone in front of its right-hand edge above it, though their feet are higher than its lowest point', () => {
    expect(walkable({ x: 72.5, y: 70 })).toBe(true) // a place someone can stand
    expect(depthAt('main-office', { x: 72.5, y: 70 })).toBeGreaterThan(71)
  })
  // lunch-table-1 is drawn at z 60 and lunch-chair-2 (behind it on the right) at
  // z 55, both by hand, so someone at that seat (z 57) is over the chair
  it('draws someone walking behind a lunch table behind it, not on it', () => {
    expect(depthAt('lunch-room', { x: 42, y: 60 })).toBeLessThan(55)
  })
  it('draws someone in front of the chair but behind the table between the two', () => {
    const z = depthAt('lunch-room', { x: 43.5, y: 64 })
    expect(z).toBeGreaterThan(55)
    expect(z).toBeLessThan(60)
  })
  it('draws someone walking behind the meeting table behind it', () => {
    // W-meet-far-2, the aisle between the far seats and the window wall
    expect(depthAt('meeting-room', { x: 33.6, y: 55.3 })).toBeLessThan(50)
  })
  it('leaves someone behind it at their own y', () => {
    expect(walkable({ x: 66, y: 60 })).toBe(true)
    expect(depthAt('main-office', { x: 66, y: 60 })).toBe(60)
  })

  it('draws a walker in front of an occupied rear-facing seat above its agent', () => {
    const seat = spots.find(s => s.id === 'spot-1')!
    const occupied = { x: seat.x, y: seat.y, zIndex: seat.zIndex!, spriteFacing: seat.spriteFacing }
    const inFront = { x: seat.x, y: seat.y + 4 }
    expect(depthAt('main-office', inFront)).toBeLessThan(seat.zIndex!)
    expect(depthAt('main-office', inFront, [occupied])).toBeGreaterThan(seat.zIndex!)
  })

  it('keeps a walker behind an occupied seat behind its agent and leaves an empty seat unchanged', () => {
    const seat = spots.find(s => s.id === 'spot-1')!
    const occupied = { x: seat.x, y: seat.y, zIndex: seat.zIndex!, spriteFacing: seat.spriteFacing }
    const behind = { x: seat.x, y: seat.y - 2 }
    expect(depthAt('main-office', behind, [occupied])).toBeLessThan(seat.zIndex!)
    expect(depthAt('main-office', behind, [occupied])).toBe(depthAt('main-office', behind))

    const inFront = { x: seat.x, y: seat.y + 4 }
    expect(depthAt('main-office', inFront, [])).toBe(depthAt('main-office', inFront))
    expect(depthAt('main-office', inFront)).toBeLessThan(seat.zIndex!)
  })

  it('does not apply the occupied-seat depth to agents facing front', () => {
    const seat = spots.find(s => s.id === 'spot-3')!
    const occupied = { x: seat.x, y: seat.y, zIndex: seat.zIndex!, spriteFacing: seat.spriteFacing }
    const inFront = { x: seat.x, y: seat.y + 4 }
    expect(depthAt('main-office', inFront, [occupied])).toBe(depthAt('main-office', inFront))
  })
})

describe('walks go round people working at their desks', () => {
  const desks = spots.filter(s => s.type === 'desk')
  const ASPECT = 1508 / 1126
  /** On-screen distance from p to segment a-b, in % of the stage width */
  const dist = (p: { x: number; y: number }, a: { x: number; y: number }, b: { x: number; y: number }) => {
    const ax = a.x * ASPECT, bx = b.x * ASPECT, px = p.x * ASPECT
    const dx = bx - ax, dy = b.y - a.y, len = dx * dx + dy * dy
    const t = len ? Math.max(0, Math.min(1, ((px - ax) * dx + (p.y - a.y) * dy) / len)) : 0
    return Math.hypot(px - (ax + t * dx), p.y - (a.y + t * dy)) / ASPECT
  }

  it('keeps clear of everyone at a desk but the walk\'s own ends, or falls back to the furniture-only way', () => {
    setDeskWorkers('main-office', desks.map(d => ({ x: d.x, y: d.y })))
    let fellBack = 0, walks = 0
    for (const a of ends) for (const b of ends) {
      if (a === b) continue
      walks++
      const path = findRoomPath('main-office', a, b)!
      expect(path).not.toBeNull()
      const legs = [a, ...path, b]
      const others = desks.filter(d => Math.hypot(d.x - a.x, d.y - a.y) > 1 && Math.hypot(d.x - b.x, d.y - b.y) > 1)
      // Corner to corner only: the first and last steps may start or end next to a desk
      const close = others.some(d => path.some((p, i) => i + 1 < path.length && dist(d, p, path[i + 1]) < WORKER_CLEARANCE * 0.8))
      if (close) fellBack++
    }
    setDeskWorkers('main-office', [])
    console.log(`fell back on ${fellBack} of ${walks} walks`)
    expect(fellBack / walks).toBeLessThan(0.1)
  })

  it('does not change a walk when nobody is at a desk', () => {
    setDeskWorkers('main-office', [])
    expect(findRoomPath('main-office', door, spots[0])).toEqual(findGridPath(grid, door, spots[0]))
  })
})

describe('people at a seat face what is there', () => {
  // Where each sprite looks on the screen (see SpriteFacing in src/rooms.ts)
  const LOOKS: Record<string, { x: number; y: number }> = {
    'front-left': { x: 1, y: 1 }, 'front-right': { x: -1, y: 1 }, 'rear-left': { x: 1, y: -1 }, 'rear-right': { x: -1, y: -1 },
  }
  const faces = (spot: { x: number; y: number; spriteFacing?: string }, at: { x: number; y: number }) => {
    const l = LOOKS[spot.spriteFacing!]
    return Math.sign(at.x - spot.x) === l.x && Math.sign(at.y - spot.y) === l.y
  }
  it('faces their own table in the lunch room', () => {
    const lunch = ROOMS['lunch-room']
    const tables = lunch.furniture.filter(f => f.type === 'cafe-table')
      // a cafe table's top is about half its sprite above where it stands (navGrid FOOTPRINTS)
      .map(t => ({ x: t.x, y: t.y - 4 }))
    for (const s of lunch.agentSpots.filter(s => s.type === 'lounge')) {
      const t = tables.reduce((a, b) => (Math.hypot(b.x - s.x, b.y - s.y) < Math.hypot(a.x - s.x, a.y - s.y) ? b : a))
      expect(faces(s, t), s.id).toBe(true)
    }
  })
  it('faces the racks in the server room', () => {
    const srv = ROOMS['server-room']
    for (const s of srv.agentSpots) {
      const rack = srv.furniture.filter(f => f.type === 'server-rack').reduce((a, b) => (Math.hypot(b.x - s.x, b.y - s.y) < Math.hypot(a.x - s.x, a.y - s.y) ? b : a))
      expect(faces(s, rack), s.id).toBe(true)
    }
  })
  it('faces the desk in the office', () => {
    const office = ROOMS['main-office']
    const desks = office.furniture.filter(f => f.type === 'desk-standing').map(d => ({ x: d.x, y: d.y - 4 }))
    for (const s of office.agentSpots.filter(s => s.type === 'desk')) {
      const d = desks.reduce((a, b) => (Math.hypot(b.x - s.x, b.y - s.y) < Math.hypot(a.x - s.x, a.y - s.y) ? b : a))
      expect(faces(s, d), s.id).toBe(true)
    }
  })
})
