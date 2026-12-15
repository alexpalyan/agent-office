/**
 * navGrid.ts - walking around furniture instead of through it.
 *
 * The office's hand-drawn waypoint graph had edges straight across the desk
 * clusters (spot to spot), so people walked through desks. Here a room is a
 * grid of cells (NAV_CELL % of the stage each): a cell is walkable when it is
 * on the floor and clear of every piece of furniture's footprint, grown by
 * NAV_CLEARANCE so a figure does not brush past an edge. A walk is A* over
 * that grid, then pulled tight (a corner is kept only where the straight line
 * would cut through something), so people walk in straight lines and turn
 * only at furniture corners.
 *
 * Footprints are the furniture's floor outline in its sprite's box, as
 * fractions (0..1 of the drawn width and height): the desk art is a table on
 * two feet, and the outline is the parallelogram those feet stand on. A
 * `right-*` desk is the mirror image of the `left-*` one. Things baked into
 * the room picture (the office's counter) have their outline in stage %.
 *
 * Positions are % of the stage. The stage is wider than it is tall, so a
 * distance in % is weighed by STAGE_ASPECT on x: 1 % across is that many
 * times longer on screen than 1 % down.
 */

import type { FurnitureItem, Room, RoomId } from './rooms'
import { ROOMS } from './rooms'
import type { RoomCatalog } from './roomCatalog'
import { getRoom, isOfficeLayoutRoom } from './roomCatalog'
import { ASSETS } from './assets'

type Pt = { x: number; y: number }

/** Grid cell size, in % of the stage */
export const NAV_CELL = 0.5
/** How far (in % of the stage width) a figure's feet stay from furniture */
export const NAV_CLEARANCE = 1.3
/** Stage width / height (1508 x 1126 art) */
const STAGE_ASPECT = 1508 / 1126

// Floor outlines in sprite-box fractions, measured on the 580 x 728 desk art
// (the feet: back-left, front-left, front-right, back-right)
const DESK_LEFT: Pt[] = [{ x: 0.03, y: 0.84 }, { x: 0.34, y: 0.98 }, { x: 0.97, y: 0.73 }, { x: 0.65, y: 0.62 }]
const mirror = (poly: Pt[]) => poly.map(p => ({ x: 1 - p.x, y: p.y }))

/** Floor outline per sprite id, in fractions of the drawn sprite */
const FOOTPRINTS: Record<string, Pt[]> = {
  'desk-standing-left-front': DESK_LEFT,
  'desk-standing-left-rear': DESK_LEFT,
  'desk-standing-right-front': mirror(DESK_LEFT),
  'desk-standing-right-rear': mirror(DESK_LEFT),
  'filing-closed': [{ x: 0.1, y: 0.8 }, { x: 0.5, y: 1 }, { x: 0.9, y: 0.8 }, { x: 0.5, y: 0.6 }],
  'filing-open': [{ x: 0.1, y: 0.8 }, { x: 0.5, y: 1 }, { x: 0.9, y: 0.8 }, { x: 0.5, y: 0.6 }],
}
// Tables are what hides a figure behind them, so theirs is the top's outline
// carried down to the floor (measured on the art: a cafe table's top sits
// about half its height above the floor; the meeting table's legs are short)
FOOTPRINTS['cafe-table'] = [{ x: 0.01, y: 0.85 }, { x: 0.48, y: 1.1 }, { x: 0.99, y: 0.85 }, { x: 0.49, y: 0.6 }]
FOOTPRINTS['meeting-table'] = [{ x: 0.01, y: 0.73 }, { x: 0.28, y: 0.95 }, { x: 0.99, y: 0.4 }, { x: 0.73, y: 0.22 }]
// A chair: the diamond its feet stand on
const CHAIR: Pt[] = [{ x: 0.05, y: 0.85 }, { x: 0.5, y: 1 }, { x: 0.95, y: 0.85 }, { x: 0.5, y: 0.68 }]
for (const side of ['front-left', 'front-right', 'rear-left', 'rear-right']) {
  FOOTPRINTS[`cafe-chair-${side}`] = CHAIR
  FOOTPRINTS[`meeting-chair-${side}`] = CHAIR
}

// Pots: a small diamond at the bottom of the plant
const POT: Pt[] = [{ x: 0.25, y: 0.9 }, { x: 0.5, y: 1 }, { x: 0.75, y: 0.9 }, { x: 0.5, y: 0.8 }]

/** Obstacles baked into a room's picture, in stage % */
const BAKED: Partial<Record<RoomId, Pt[][]>> = {
  // The coffee/printer counter along the office's right wall
  'main-office': [[{ x: 72.5, y: 48 }, { x: 72.5, y: 53 }, { x: 86.5, y: 61.5 }, { x: 91, y: 57 }, { x: 91, y: 50 }]],
}

/** Rooms walked on the grid; the others keep their waypoint graphs (drawn around their tables) */
const GRID_ROOMS = new Set<RoomId>(['main-office'])

/** The whole floor of a room: every room is the same isometric box */
const FLOOR: Pt[] = [{ x: 43.8, y: 37.5 }, { x: 93, y: 64 }, { x: 53.7, y: 93 }, { x: 5.9, y: 63.5 }]

function footprintOf(item: FurnitureItem, stageH: number): Pt[] | null {
  const frac = FOOTPRINTS[item.sprite] ?? (item.type.startsWith('plant') ? POT : null)
  const asset = ASSETS[item.sprite] ?? ASSETS[item.type]
  if (!frac || !asset) return null
  // Sprites are drawn at their asset height in px on a stage `stageH` px tall,
  // anchored by their bottom middle (FurnitureRenderer: translate(-50%, -100%))
  const h = (asset.height / stageH) * 100
  const w = (asset.width / (stageH * STAGE_ASPECT)) * 100
  return frac.map(p => ({ x: item.x - w / 2 + p.x * w, y: item.y - h + p.y * h }))
}

function inPoly(p: Pt, poly: Pt[]): boolean {
  let inside = false
  for (let i = 0, j = poly.length - 1; i < poly.length; j = i++) {
    const a = poly[i], b = poly[j]
    if ((a.y > p.y) !== (b.y > p.y) && p.x < ((b.x - a.x) * (p.y - a.y)) / (b.y - a.y) + a.x) inside = !inside
  }
  return inside
}

/** On-screen distance from p to segment ab, in % of the stage width */
function segDist(p: Pt, a: Pt, b: Pt): number {
  const ax = a.x * STAGE_ASPECT, ay = a.y, bx = b.x * STAGE_ASPECT, by = b.y, px = p.x * STAGE_ASPECT, py = p.y
  const dx = bx - ax, dy = by - ay
  const len = dx * dx + dy * dy
  const t = len === 0 ? 0 : Math.max(0, Math.min(1, ((px - ax) * dx + (py - ay) * dy) / len))
  return Math.hypot(px - (ax + t * dx), py - (ay + t * dy)) / STAGE_ASPECT
}

function nearPoly(p: Pt, poly: Pt[], r: number): boolean {
  if (inPoly(p, poly)) return true
  for (let i = 0, j = poly.length - 1; i < poly.length; j = i++) if (segDist(p, poly[i], poly[j]) < r) return true
  return false
}

/** Desks this close (in % of the stage) belong to one island */
const ISLAND_GAP = 4

function hull(points: Pt[]): Pt[] {
  const p = [...points].sort((a, b) => a.x - b.x || a.y - b.y)
  const cross = (o: Pt, a: Pt, b: Pt) => (a.x - o.x) * (b.y - o.y) - (a.y - o.y) * (b.x - o.x)
  const lower: Pt[] = [], upper: Pt[] = []
  for (const q of p) { while (lower.length >= 2 && cross(lower[lower.length - 2], lower[lower.length - 1], q) <= 0) lower.pop(); lower.push(q) }
  for (const q of [...p].reverse()) { while (upper.length >= 2 && cross(upper[upper.length - 2], upper[upper.length - 1], q) <= 0) upper.pop(); upper.push(q) }
  return [...lower.slice(0, -1), ...upper.slice(0, -1)]
}

/**
 * Desks pushed together into one outline per island.
 * Why: the art's desks stand back to back with their monitors between them;
 * walking through the gap between two desks' feet still looks like walking
 * through the desks.
 */
function islands(desks: Pt[][]): Pt[][] {
  const group = desks.map((_, i) => i)
  const find = (i: number): number => (group[i] === i ? i : (group[i] = find(group[i])))
  const close = (a: Pt[], b: Pt[]) => a.some(p => b.some(q => Math.hypot((p.x - q.x) * STAGE_ASPECT, p.y - q.y) / STAGE_ASPECT < ISLAND_GAP))
  for (let i = 0; i < desks.length; i++) for (let j = i + 1; j < desks.length; j++) if (close(desks[i], desks[j])) group[find(i)] = find(j)
  const byRoot = new Map<number, Pt[]>()
  desks.forEach((d, i) => byRoot.set(find(i), [...(byRoot.get(find(i)) ?? []), ...d]))
  return [...byRoot.values()].map(hull)
}

export interface NavGrid {
  cols: number
  rows: number
  /** 1 = walkable */
  free: Uint8Array
  obstacles: Pt[][]
}

/**
 * The walkable grid of a room.
 * @param room the room
 * @param stageH the stage height in px the sprites are sized against (the office's 563)
 */
export function buildNavGrid(room: Room, stageH = 563): NavGrid {
  const desks: Pt[][] = []
  const rest: Pt[][] = []
  for (const f of room.furniture) {
    const fp = footprintOf(f, stageH)
    if (fp) (f.type.startsWith('desk') ? desks : rest).push(fp)
  }
  const obstacles = [...islands(desks), ...rest, ...(BAKED[room.worklaneId ? 'main-office' : room.id as keyof typeof BAKED] ?? [])]
  const cols = Math.round(100 / NAV_CELL), rows = cols
  const free = new Uint8Array(cols * rows)
  for (let r = 0; r < rows; r++) {
    for (let c = 0; c < cols; c++) {
      const p = { x: (c + 0.5) * NAV_CELL, y: (r + 0.5) * NAV_CELL }
      free[r * cols + c] = inPoly(p, FLOOR) && !obstacles.some(o => nearPoly(p, o, NAV_CLEARANCE)) ? 1 : 0
    }
  }
  return { cols, rows, free, obstacles }
}

const cellOf = (g: NavGrid, p: Pt) => ({
  c: Math.max(0, Math.min(g.cols - 1, Math.floor(p.x / NAV_CELL))),
  r: Math.max(0, Math.min(g.rows - 1, Math.floor(p.y / NAV_CELL))),
})
const centre = (i: number, g: NavGrid): Pt => ({ x: ((i % g.cols) + 0.5) * NAV_CELL, y: (Math.floor(i / g.cols) + 0.5) * NAV_CELL })

/** The walkable cell nearest to p (p's own when it is walkable) */
function nearestFree(g: NavGrid, p: Pt): number {
  const { c, r } = cellOf(g, p)
  if (g.free[r * g.cols + c]) return r * g.cols + c
  let best = -1, bestD = Infinity
  for (let rad = 1; rad < g.cols && best < 0; rad++) {
    for (let dr = -rad; dr <= rad; dr++) {
      for (let dc = -rad; dc <= rad; dc++) {
        if (Math.max(Math.abs(dr), Math.abs(dc)) !== rad) continue
        const rr = r + dr, cc = c + dc
        if (rr < 0 || cc < 0 || rr >= g.rows || cc >= g.cols || !g.free[rr * g.cols + cc]) continue
        const d = Math.hypot(dc * STAGE_ASPECT, dr)
        if (d < bestD) { bestD = d; best = rr * g.cols + cc }
      }
    }
  }
  return best
}

/** Whether the straight walk a → b stays on walkable cells */
function clear(g: NavGrid, a: Pt, b: Pt): boolean {
  const steps = Math.ceil(Math.hypot(b.x - a.x, b.y - a.y) / (NAV_CELL / 3))
  for (let i = 0; i <= steps; i++) {
    const t = steps === 0 ? 0 : i / steps
    const { c, r } = cellOf(g, { x: a.x + (b.x - a.x) * t, y: a.y + (b.y - a.y) * t })
    if (!g.free[r * g.cols + c]) return false
  }
  return true
}

/** A* over the grid, 8 neighbours, on-screen distances; returns cell indices or null */
function astar(g: NavGrid, start: number, goal: number): number[] | null {
  const n = g.cols * g.rows
  const gs = new Float64Array(n).fill(Infinity)
  const from = new Int32Array(n).fill(-1)
  const closed = new Uint8Array(n)
  const gc = goal % g.cols, gr = Math.floor(goal / g.cols)
  const h = (i: number) => Math.hypot(((i % g.cols) - gc) * STAGE_ASPECT, Math.floor(i / g.cols) - gr)
  // A small binary heap of [f, index]
  const heap: [number, number][] = []
  const push = (f: number, i: number) => {
    heap.push([f, i])
    let k = heap.length - 1
    while (k > 0) { const p = (k - 1) >> 1; if (heap[p][0] <= heap[k][0]) break; [heap[p], heap[k]] = [heap[k], heap[p]]; k = p }
  }
  const pop = () => {
    const top = heap[0], last = heap.pop()!
    if (heap.length) {
      heap[0] = last
      let k = 0
      for (;;) {
        const l = 2 * k + 1, r = l + 1
        let m = k
        if (l < heap.length && heap[l][0] < heap[m][0]) m = l
        if (r < heap.length && heap[r][0] < heap[m][0]) m = r
        if (m === k) break
        ;[heap[m], heap[k]] = [heap[k], heap[m]]; k = m
      }
    }
    return top
  }
  gs[start] = 0
  push(h(start), start)
  while (heap.length) {
    const [, i] = pop()
    if (closed[i]) continue
    if (i === goal) {
      const path = [i]
      for (let k = from[i]; k >= 0; k = from[k]) path.push(k)
      return path.reverse()
    }
    closed[i] = 1
    const c = i % g.cols, r = Math.floor(i / g.cols)
    for (let dr = -1; dr <= 1; dr++) {
      for (let dc = -1; dc <= 1; dc++) {
        if (!dr && !dc) continue
        const rr = r + dr, cc = c + dc
        if (rr < 0 || cc < 0 || rr >= g.rows || cc >= g.cols) continue
        const j = rr * g.cols + cc
        if (!g.free[j] || closed[j]) continue
        // No squeezing diagonally between two blocked cells
        if (dr && dc && (!g.free[r * g.cols + cc] || !g.free[rr * g.cols + c])) continue
        const cost = gs[i] + Math.hypot(dc * STAGE_ASPECT, dr)
        if (cost < gs[j]) { gs[j] = cost; from[j] = i; push(cost + h(j), j) }
      }
    }
  }
  return null
}

/**
 * The corners to walk through from `from` to `to`, around the furniture.
 * Like findWaypointPath: neither `from` nor `to` is in the list (the caller
 * walks on to its target once the list is empty).
 * @returns the corners, or null when the grid has no way (the caller falls back)
 */
export function findGridPath(g: NavGrid, from: Pt, to: Pt): Pt[] | null {
  const s = nearestFree(g, from), e = nearestFree(g, to)
  if (s < 0 || e < 0) return null
  const cells = astar(g, s, e)
  if (!cells) return null
  const pts = cells.map(i => centre(i, g))
  // Pull the string tight: from each kept corner, jump to the farthest cell
  // still in a straight clear line
  const out: Pt[] = [pts[0]]
  let k = 0
  while (k < pts.length - 1) {
    let j = pts.length - 1
    while (j > k + 1 && !clear(g, pts[k], pts[j])) j--
    out.push(pts[j])
    k = j
  }
  // The first point is where `from` snaps onto the grid: keep it only when
  // `from` is off the grid (standing at a desk), else walk straight on
  const fromOnGrid = Math.hypot(from.x - out[0].x, from.y - out[0].y) < NAV_CELL
  if (fromOnGrid) out.shift()
  else if (out.length > 1 && clear(g, from, out[1])) out.shift()
  // Likewise the last one is where `to` snaps on: the caller walks to `to` anyway
  const last = out[out.length - 1]
  if (last && Math.hypot(to.x - last.x, to.y - last.y) < NAV_CELL) out.pop()
  return out.map(p => ({ x: Math.round(p.x * 10) / 10, y: Math.round(p.y * 10) / 10 }))
}

// ---------------------------------------------------------------------------
// People at their desks
// ---------------------------------------------------------------------------

/**
 * How far (in % of the stage width) a walk keeps from someone working at a
 * desk, so it goes round them instead of between them and their screen.
 * Only people standing at their own spot count: two people walking may pass
 * each other as before.
 */
export const WORKER_CLEARANCE = 2.2

const workers = new Map<RoomId, Pt[]>()

/** Who stands at a desk in `room` now (App.tsx keeps this current) */
export function setDeskWorkers(room: RoomId, at: Pt[]) {
  workers.set(room, at)
}

/**
 * The grid with the people at their desks taken out of it, except anyone at
 * the walk's own ends (the walker's own spot, or a neighbour it is going to).
 */
function withoutWorkers(g: NavGrid, people: Pt[], from: Pt, to: Pt): NavGrid {
  const others = people.filter(p => Math.hypot(p.x - from.x, p.y - from.y) > 1 && Math.hypot(p.x - to.x, p.y - to.y) > 1)
  if (others.length === 0) return g
  const free = g.free.slice()
  const reach = Math.ceil(WORKER_CLEARANCE / NAV_CELL) + 1
  for (const p of others) {
    const { c, r } = cellOf(g, p)
    for (let rr = r - reach * 2; rr <= r + reach * 2; rr++) {
      for (let cc = c - reach; cc <= c + reach; cc++) {
        if (rr < 0 || cc < 0 || rr >= g.rows || cc >= g.cols) continue
        const q = centre(rr * g.cols + cc, g)
        if (Math.hypot((q.x - p.x) * STAGE_ASPECT, q.y - p.y) / STAGE_ASPECT < WORKER_CLEARANCE) free[rr * g.cols + cc] = 0
      }
    }
  }
  return { ...g, free }
}

/**
 * findGridPath around the furniture and the people working at their desks;
 * when they block the only way (a narrow aisle), around the furniture alone.
 */
export function findRoomPath(room: RoomId, from: Pt, to: Pt, catalog?: RoomCatalog): Pt[] | null {
  const g = navGridFor(room, catalog)
  if (!g) return null
  const people = workers.get(room) ?? []
  return (people.length ? findGridPath(withoutWorkers(g, people, from, to), from, to) : null) ?? findGridPath(g, from, to)
}

const grids = new Map<RoomId, NavGrid>()

/** The grid of a room walked on one, built on first use; null for the waypoint-graph rooms */
export function navGridFor(room: RoomId, catalog?: RoomCatalog): NavGrid | null {
  if (!GRID_ROOMS.has(room) && !isOfficeLayoutRoom(room, catalog)) return null
  const cacheKey = isOfficeLayoutRoom(room, catalog) ? 'main-office' : room
  let g = grids.get(cacheKey)
  if (!g) { g = buildNavGrid(getRoom(room, catalog)); grids.set(cacheKey, g) }
  return g
}

// ---------------------------------------------------------------------------
// Depth: who is drawn in front of whom
// ---------------------------------------------------------------------------

interface DepthItem { poly: Pt[]; z: number; left: number; right: number }
const depthItems = new Map<RoomId, DepthItem[]>()

export interface OccupiedDepthSeat {
  x: number
  y: number
  zIndex: number
  spriteFacing?: string
}

/** Half a figure's width, in % of the stage: how far beside a desk its drawing still overlaps */
const FIGURE_HALF_W = 2

function depthItemsFor(room: RoomId, stageH = 563, catalog?: RoomCatalog): DepthItem[] {
  const cacheKey = getRoom(room, catalog).worklaneId ? 'main-office' : room
  let items = depthItems.get(cacheKey)
  if (items) return items
  items = []
  for (const f of getRoom(room, catalog).furniture) {
    const poly = footprintOf(f, stageH)
    const asset = ASSETS[f.sprite] ?? ASSETS[f.type]
    if (!poly || !asset) continue
    const w = (asset.width / (stageH * STAGE_ASPECT)) * 100
    // The same z FurnitureRenderer draws it at
    items.push({ poly, z: f.zIndex ?? Math.round(f.y), left: f.x - w / 2 - FIGURE_HALF_W, right: f.x + w / 2 + FIGURE_HALF_W })
  }
  depthItems.set(cacheKey, items)
  return items
}

/**
 * The y of a footprint's front edge at x: its lowest boundary on screen,
 * with the two front edges carried on past its corners.
 */
function frontEdgeY(poly: Pt[], x: number): number {
  const leftV = poly.reduce((a, b) => (b.x < a.x ? b : a))
  const rightV = poly.reduce((a, b) => (b.x > a.x ? b : a))
  const bottom = poly.reduce((a, b) => (b.y > a.y ? b : a))
  const along = (a: Pt, b: Pt) => (a.x === b.x ? Math.max(a.y, b.y) : a.y + ((x - a.x) * (b.y - a.y)) / (b.x - a.x))
  return x <= bottom.x ? along(leftV, bottom) : along(bottom, rightV)
}

/**
 * The z-index for a figure standing at `pos`.
 * Why not just its y: furniture is stacked by its lowest point, or lower
 * still where a room sets it by hand so that someone at a table's seat is
 * drawn over it (the lunch and meeting rooms). Someone walking past is
 * stacked by the footprints instead: in front of a piece's front edge (and
 * close enough for the drawings to overlap) above it, behind it below it.
 * So a figure in front of a desk's right-hand edge, whose feet are higher
 * than the desk's lowest point, is not drawn behind it, and one walking
 * behind a cafe table is not drawn standing on it.
 */
export function depthAt(room: RoomId, pos: Pt, occupiedSeats: readonly OccupiedDepthSeat[] = [], catalog?: RoomCatalog): number {
  let above = -Infinity, below = Infinity
  for (const it of depthItemsFor(room, 563, catalog)) {
    if (pos.x < it.left || pos.x > it.right) continue
    if (pos.y > frontEdgeY(it.poly, pos.x)) above = Math.max(above, it.z + 1)
    else below = Math.min(below, it.z - 1)
  }
  // Why above wins a tie: being in front of something is what shows
  let z = Math.max(above, Math.min(below, Math.round(pos.y)))
  for (const seat of occupiedSeats) {
    if (!seat.spriteFacing?.startsWith('rear')) continue
    if (Math.abs(pos.x - seat.x) > FIGURE_HALF_W * 2 || pos.y <= seat.y) continue
    z = Math.max(z, seat.zIndex + 1)
  }
  return z
}
