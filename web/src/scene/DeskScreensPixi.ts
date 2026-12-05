/**
 * DeskScreensPixi — animated monitors drawn over a standing desk sprite
 * using PixiJS Graphics and Ticker. Replaces DeskScreens.tsx.
 */

import { Container, Graphics, Matrix } from 'pixi.js'
import type { Affine, DeskGeometry, DeskScreen, ScreenMode, ScreenQuad } from '../screens'
import { prefersReducedMotion } from './coords'

type Line = [number, number, number, number?]

const CODE: Line[] = [
  [0, 46, 0xc4b5fd], [1, 60, 0x7dd3fc], [2, 38, 0x86efac], [2, 52, 0xe2e8f0],
  [1, 24, 0xfca5a5], [0, 18, 0xc4b5fd], [0, 56, 0x64748b], [0, 40, 0xc4b5fd],
  [1, 66, 0x7dd3fc], [2, 30, 0xfde68a], [1, 44, 0xe2e8f0], [0, 14, 0xc4b5fd],
]
const TERMINAL: Line[] = [
  [0, 40, 0x4ade80], [0, 70, 0x94a3b8], [0, 58, 0x94a3b8], [0, 30, 0x4ade80],
  [0, 64, 0x64748b], [0, 22, 0x22c55e], [0, 48, 0x4ade80], [0, 76, 0x94a3b8],
  [0, 36, 0x64748b], [0, 52, 0x4ade80], [0, 26, 0x22c55e], [0, 60, 0x94a3b8],
]
const DIFF: Line[] = [
  [0, 50, 0x94a3b8], [0, 62, 0xfca5a5, 0x3f1d1d], [0, 58, 0x86efac, 0x123222], [0, 44, 0x86efac, 0x123222],
  [0, 30, 0x94a3b8], [1, 52, 0x94a3b8], [1, 40, 0xfca5a5, 0x3f1d1d], [1, 66, 0x86efac, 0x123222],
  [0, 20, 0x94a3b8], [0, 48, 0x94a3b8], [1, 56, 0x86efac, 0x123222], [0, 34, 0x94a3b8],
]
const GAP = 8

const GLOW: Partial<Record<ScreenMode, number>> = {
  bug: 0xef4444, security: 0xfacc15, code: 0x60a5fa, terminal: 0x4ade80, diff: 0x86efac,
  web: 0xe2e8f0, tests: 0x4ade80, pipeline: 0xfacc15, chart: 0x38bdf8, data: 0x0ea5e9,
  chat: 0xa78bfa, search: 0xfbbf24, debug: 0xf59e0b, mail: 0xe2e8f0,
}

function faceMatrix(q: ScreenQuad): Matrix {
  return new Matrix((q.x1 - q.x0) / 100, (q.y1 - q.y0) / 100, 0, q.h / 100, q.x0, q.y0)
}

function faceCentre(q: ScreenQuad): [number, number] {
  return [(q.x0 + q.x1) / 2, (q.y0 + q.y1) / 2 + q.h / 2]
}

function drawScrollingLines(
  g: Graphics,
  lines: Line[],
  dur: number,
  elapsedSec: number,
  move: boolean,
  dim = false,
  still = false,
): void {
  const period = lines.length * GAP
  const dy = move && !still ? -((elapsedSec % dur) / dur) * period : 0
  const list = still ? lines : [...lines, ...lines]
  const alpha = dim ? 0.35 : 1
  for (let i = 0; i < list.length; i++) {
    const [indent, w, colour, bg] = list[i]
    const y = 4 + i * GAP + dy
    if (y + GAP < 0 || y > 100) continue
    if (bg !== undefined) g.rect(0, y, 100, GAP).fill({ color: bg, alpha })
    g.rect(6 + indent * 7, y + 2, w * 0.8, 4).fill({ color: colour, alpha })
  }
}

function drawScreenMode(g: Graphics, mode: ScreenMode, elapsedSec: number, move: boolean): void {
  g.clear()
  if (mode === 'idle') return

  switch (mode) {
    case 'off':
      g.rect(0, 0, 100, 100).fill({ color: 0x0b1018, alpha: 0.9 })
      break
    case 'code':
      g.rect(0, 0, 100, 100).fill(0x0d1526)
      drawScrollingLines(g, CODE, 3.6, elapsedSec, move)
      if (!move || (elapsedSec % 1) < 0.5) g.rect(6, 86, 6, 6).fill(0xe2e8f0)
      break
    case 'terminal':
      g.rect(0, 0, 100, 100).fill(0x050805)
      drawScrollingLines(g, TERMINAL, 2.4, elapsedSec, move)
      if (!move || (elapsedSec % 1) < 0.5) g.rect(6, 86, 6, 6).fill(0xe2e8f0)
      break
    case 'diff':
      g.rect(0, 0, 100, 100).fill(0x0d1117)
      drawScrollingLines(g, DIFF, 5, elapsedSec, move)
      break
    case 'bug': {
      const flash = move && (elapsedSec % 1) >= 0.5
      g.rect(0, 0, 100, 100).fill(flash ? 0xdc2626 : 0x7f1d1d)
      drawScrollingLines(g, CODE, 3.6, elapsedSec, move, true)
      break
    }
    case 'web': {
      g.rect(0, 0, 100, 100).fill(0xf8fafc)
      g.rect(0, 0, 100, 12).fill(0xcbd5e1)
      g.circle(6, 6, 2.5).fill(0xef4444)
      g.circle(13, 6, 2.5).fill(0xf59e0b)
      g.circle(20, 6, 2.5).fill(0x22c55e)
      g.roundRect(28, 3, 64, 6, 3).fill(0xf1f5f9)
      const p = move ? (elapsedSec % 4) / 4 : 1
      const app = (at: number) => (!move || p >= at + 0.04 ? 1 : p < at ? 0 : (p - at) / 0.04)
      if (app(0.08) > 0) g.rect(8, 18, 84, 20).fill({ color: 0x6366f1, alpha: app(0.08) })
      if (app(0.14) > 0) g.rect(14, 24, 40, 4).fill({ color: 0xe0e7ff, alpha: app(0.14) })
      for (let i = 0; i < 3; i++) {
        const a = app(0.28 + i * 0.12)
        if (a > 0) g.rect(8 + i * 30, 44, 24, 20).fill({ color: 0xcbd5e1, alpha: a })
      }
      if (app(0.66) > 0) g.rect(8, 70, 50, 4).fill({ color: 0x94a3b8, alpha: app(0.66) })
      if (app(0.7) > 0) g.rect(8, 78, 36, 4).fill({ color: 0x94a3b8, alpha: app(0.7) })
      if (app(0.8) > 0) g.roundRect(64, 72, 28, 12, 3).fill({ color: 0x22c55e, alpha: app(0.8) })
      // Pointer
      const pts: [number, number][] = [[82, 90], [50, 30], [22, 56], [76, 76], [82, 90]]
      let mx = 82
      let my = 90
      if (move) {
        const seg = Math.min(3, Math.floor(p * 4))
        const sp = p * 4 - seg
        mx = pts[seg][0] + (pts[seg + 1][0] - pts[seg][0]) * sp
        my = pts[seg][1] + (pts[seg + 1][1] - pts[seg][1]) * sp
      }
      g.poly([mx, my, mx, my + 13, mx + 3.5, my + 10, mx + 6.5, my + 16, mx + 9, my + 15, mx + 6, my + 9, mx + 11, my + 9])
      g.fill(0x0f172a).stroke({ color: 0xffffff, width: 1 })
      break
    }
    case 'tests': {
      g.rect(0, 0, 100, 100).fill(0x0b1220)
      const p = move ? (elapsedSec % 4) / 4 : 1
      const widths = [56, 40, 66, 30, 50, 44]
      for (let i = 0; i < widths.length; i++) {
        const t = 0.08 + i * 0.12
        const green = !move || p >= t
        g.rect(8, 8 + i * 12, 7, 7).fill(green ? 0x22c55e : 0x475569)
        g.rect(20, 9.5 + i * 12, widths[i], 4).fill(0x94a3b8)
      }
      g.rect(8, 84, 84, 7).fill(0x1e293b)
      const barW = move ? Math.min(1, p / 0.85) * 84 : 84
      g.rect(8, 84, barW, 7).fill(0x22c55e)
      break
    }
    case 'pipeline': {
      g.rect(0, 0, 100, 100).fill(0x0b1220)
      g.moveTo(14, 32).lineTo(86, 32).stroke({ color: 0x475569, width: 3 })
      const p = move ? (elapsedSec % 5) / 5 : 1
      const xs = [6, 30, 54, 78]
      for (let i = 0; i < xs.length; i++) {
        const t = 0.05 + i * 0.2
        const color = !move || p >= t + 0.18 ? 0x22c55e : p >= t ? 0xfacc15 : 0x334155
        g.roundRect(xs[i], 24, 16, 16, 3).fill(color)
      }
      const ys = [52, 60, 68, 76]
      const ws = [60, 42, 70, 30]
      for (let i = 0; i < ys.length; i++) {
        g.rect(6, ys[i], ws[i], 4).fill(i % 2 ? 0x64748b : 0x4ade80)
      }
      if (!move || (elapsedSec % 1) < 0.5) g.rect(40, 75, 6, 6).fill(0xe2e8f0)
      break
    }
    case 'chart': {
      g.rect(0, 0, 100, 100).fill(0x0b1220)
      g.moveTo(8, 8).lineTo(8, 88).lineTo(94, 88).stroke({ color: 0x475569, width: 2 })
      const loops = [
        [20, 55, 35, 70, 20], [50, 30, 65, 40, 50], [35, 70, 45, 25, 35],
        [60, 40, 20, 55, 60], [25, 45, 75, 50, 25], [45, 65, 30, 60, 45], [30, 20, 50, 80, 30],
      ]
      const p = move ? (elapsedSec % 3) / 3 : 0
      const seg = Math.min(3, Math.floor(p * 4))
      const sp = p * 4 - seg
      for (let i = 0; i < loops.length; i++) {
        const h = loops[i][seg] + (loops[i][seg + 1] - loops[i][seg]) * sp
        g.rect(14 + i * 11, 88 - h, 7, h).fill(i === 6 ? 0xf472b6 : 0x38bdf8)
      }
      break
    }
    case 'data': {
      g.rect(0, 0, 100, 100).fill(0x0f172a)
      g.rect(0, 8, 100, 10).fill(0x334155)
      for (let i = 0; i < 7; i++) {
        g.rect(0, 20 + i * 10, 100, 10).fill(i % 2 ? 0x0f172a : 0x1e293b)
        const cols = [8, 40, 70]
        const baseW = [22, 20, 18]
        for (let c = 0; c < 3; c++) {
          g.rect(cols[c], 23.5 + i * 10, baseW[c] - ((i * 7 + c * 5) % 9), 3).fill(0x94a3b8)
        }
      }
      for (const x of [8, 40, 70]) g.rect(x, 11, 18, 4).fill(0xe2e8f0)
      const row = move ? Math.floor(((elapsedSec % 2.8) / 2.8) * 7) : 0
      g.rect(0, 20 + row * 10, 100, 10).fill({ color: 0x0ea5e9, alpha: 0.35 })
      break
    }
    case 'chat': {
      g.rect(0, 0, 100, 100).fill(0x111827)
      const bubbles: Array<[boolean, number, number]> = [
        [false, 52, 10], [true, 40, 8], [false, 64, 16], [true, 30, 8], [false, 48, 10], [true, 56, 12],
      ]
      let y = 6
      const placed = bubbles.map(([mine, w, h]) => { const at = y; y += h + 6; return { mine, w, h, at } })
      const period = y
      const dy = move ? -((elapsedSec % 6) / 6) * period : 0
      for (const off of [0, period]) {
        for (const b of placed) {
          const by = b.at + off + dy
          if (by + b.h < 0 || by > 100) continue
          g.roundRect(b.mine ? 94 - b.w : 6, by, b.w, b.h, 3).fill(b.mine ? 0x7c3aed : 0x374151)
        }
      }
      break
    }
    case 'search': {
      g.rect(0, 0, 100, 100).fill(0x0b1220)
      const ws = [40, 56, 32, 48, 60, 28, 44, 36]
      for (let i = 0; i < 8; i++) {
        g.rect(8, 8 + i * 10, 5, 6).fill(i % 3 ? 0x64748b : 0xfbbf24)
        g.rect(17, 9 + i * 10, ws[i], 4).fill(0x94a3b8)
      }
      const stops = [0, 20, 40, 60, 30, 0]
      let sy = 0
      if (move) {
        const p = (elapsedSec % 4) / 4
        const seg = Math.min(4, Math.floor(p * 5))
        sy = stops[seg] + (stops[seg + 1] - stops[seg]) * (p * 5 - seg)
      }
      g.rect(4, 6 + sy, 92, 10).fill({ color: 0xfbbf24, alpha: 0.25 })
      g.circle(82, 11 + sy, 6).stroke({ color: 0xfbbf24, width: 2.5 })
      g.moveTo(86, 15 + sy).lineTo(92, 21 + sy).stroke({ color: 0xfbbf24, width: 3, cap: 'round' })
      break
    }
    case 'debug': {
      g.rect(0, 0, 100, 100).fill(0x0d1526)
      drawScrollingLines(g, CODE.slice(0, 11), 0, elapsedSec, false, false, true)
      g.circle(3, 8 + 4 * GAP, 2.5).fill(0xef4444)
      const row = move ? Math.floor(((elapsedSec % 3.5) / 3.5) * 7) : 0
      g.rect(0, 4 + row * GAP, 100, GAP).fill({ color: 0xfacc15, alpha: 0.22 })
      break
    }
    case 'mail': {
      g.rect(0, 0, 100, 100).fill(0xf8fafc)
      g.rect(0, 0, 100, 10).fill(0xe2e8f0)
      g.rect(6, 3, 20, 4).fill(0xef4444)
      const p = move ? (elapsedSec % 2.5) / 2.5 : 1
      const dy = p < 0.2 ? -12 + (p / 0.2) * 12 : 0
      const w1 = [24, 30, 20, 28, 22, 26, 18]
      const w2 = [56, 48, 62, 40, 52, 58, 44]
      for (let i = 0; i < 7; i++) {
        const y = 14 + i * 12 + dy
        g.rect(6, y, 10, 7).stroke({ color: 0x64748b, width: 1.5 })
        g.moveTo(6, y).lineTo(11, y + 4).lineTo(16, y).stroke({ color: 0x64748b, width: 1.5 })
        g.rect(20, y, w1[i], 3).fill(i === 0 ? 0x1d4ed8 : 0x334155)
        g.rect(20, y + 5, w2[i], 2.5).fill(0x94a3b8)
        if (i === 0) g.circle(94, y + 3, 2.5).fill(0x2563eb)
      }
      break
    }
    case 'security': {
      g.rect(0, 0, 100, 100).fill(0x1c1607)
      if (move) {
        const sy = -5 + ((elapsedSec % 2.2) / 2.2) * 105
        g.rect(0, sy, 100, 5).fill({ color: 0xfacc15, alpha: 0.25 })
      }
      const alpha = move ? 0.675 + 0.325 * Math.cos((elapsedSec / 1.4) * Math.PI * 2) : 1
      g.poly([50, 14, 84, 80, 16, 80]).fill({ color: 0xfacc15, alpha }).stroke({ color: 0x0a0a0a, width: 4, join: 'round' })
      g.rect(46, 34, 8, 26).fill({ color: 0x0a0a0a, alpha })
      g.rect(46, 65, 8, 8).fill({ color: 0x0a0a0a, alpha })
      break
    }
  }
}

export class DeskScreensPixi {
  readonly backContainer = new Container()
  readonly frontContainer = new Container()

  private geometry: DeskGeometry
  private screens: DeskScreen = ['off', 'off']
  private glowGfx = new Graphics()
  private screenGfxs: Graphics[] = []
  private laptopGfx: Graphics | null = null
  private keyboardGfx: Graphics | null = null
  private bugGfx: Graphics | null = null

  constructor(geometry: DeskGeometry, spriteScaleX: number, spriteScaleY: number) {
    this.geometry = geometry
    this.backContainer.scale.set(spriteScaleX, spriteScaleY)
    this.frontContainer.scale.set(spriteScaleX, spriteScaleY)

    if (geometry.glow) {
      this.backContainer.addChild(this.glowGfx)
    }

    for (const q of geometry.screens) {
      const wrap = new Container()
      wrap.setFromMatrix(faceMatrix(q))
      const mask = new Graphics()
      mask.rect(0, 0, 100, 100).fill(0xffffff)
      wrap.addChild(mask)
      wrap.mask = mask
      const gfx = new Graphics()
      wrap.addChild(gfx)
      this.screenGfxs.push(gfx)
      this.frontContainer.addChild(wrap)
    }

    if (geometry.laptop) {
      const m: Affine = geometry.laptop
      const wrap = new Container()
      wrap.setFromMatrix(new Matrix(m.a, m.b, m.c, m.d, m.e, m.f))
      this.laptopGfx = new Graphics()
      wrap.addChild(this.laptopGfx)
      this.frontContainer.addChild(wrap)
    }

    if (geometry.keyboard) {
      const m: Affine = geometry.keyboard
      const wrap = new Container()
      wrap.setFromMatrix(new Matrix(m.a, m.b, m.c, m.d, m.e, m.f))
      this.keyboardGfx = new Graphics()
      wrap.addChild(this.keyboardGfx)
      this.frontContainer.addChild(wrap)
    }

    if (geometry.screens.length >= 2) {
      this.bugGfx = new Graphics()
      this.frontContainer.addChild(this.bugGfx)
    }
  }

  setScreens(screens: DeskScreen): void {
    this.screens = screens
  }

  tick(elapsedSec: number): void {
    const move = !prefersReducedMotion()
    const screens = this.screens
    const bug = screens[0] === 'bug'
    const glowColor = GLOW[bug ? 'bug' : screens.find(m => GLOW[m] !== undefined) ?? 'off']

    // Back glow
    if (this.geometry.glow) {
      this.glowGfx.clear()
      if (glowColor !== undefined) {
        const g = this.geometry.glow
        let alpha = 0.75
        if (move) {
          alpha = bug
            ? (elapsedSec % 1 < 0.5 ? 0.75 : 0.15)
            : 0.75 * (0.8 + 0.2 * Math.cos((elapsedSec / 2.4) * Math.PI * 2))
        }
        this.glowGfx.ellipse(g.cx, g.cy, g.rx, g.ry).fill({ color: glowColor, alpha: alpha * 0.45 })
        this.glowGfx.ellipse(g.cx, g.cy, g.rx * 0.6, g.ry * 0.6).fill({ color: glowColor, alpha: alpha * 0.5 })
      }
    }

    // Front screens
    for (let i = 0; i < this.screenGfxs.length; i++) {
      const mode = screens[Math.min(i, 1)]
      drawScreenMode(this.screenGfxs[i], mode, elapsedSec, move)
    }

    // Laptop
    if (this.laptopGfx) {
      this.laptopGfx.clear()
      const mode = screens[0]
      if (mode !== 'idle') {
        const fill = mode === 'off' ? 0x0b1018 : mode === 'bug'
          ? (move && (elapsedSec % 1) >= 0.5 ? 0xdc2626 : 0x7f1d1d)
          : 0x0d1526
        this.laptopGfx.rect(0, 0, 100, 100).fill({ color: fill, alpha: mode === 'off' ? 0.9 : 1 })
        if (mode !== 'off') {
          const ink = GLOW[mode] ?? 0x94a3b8
          const a = [70, 50, 62, 36]
          const b = [40, 66, 30, 58]
          for (let i = 0; i < 4; i++) {
            const dur = 2 + i * 0.4
            const t = move ? 0.5 - 0.5 * Math.cos((elapsedSec / dur) * Math.PI * 2) : 0
            const w = a[i] + (b[i] - a[i]) * t
            this.laptopGfx.rect(10, 18 + i * 20, w, 9).fill({ color: ink, alpha: 0.8 })
          }
        }
      }
    }

    // Keyboard
    if (this.keyboardGfx) {
      this.keyboardGfx.clear()
      const mode = screens[0]
      if (move && mode !== 'off' && mode !== 'idle' && mode !== 'bug') {
        const keys: Array<[number, number, number]> = [
          [18, 30, 0.9], [42, 55, 0.7], [66, 25, 1.1], [30, 70, 0.8], [78, 60, 1.3], [55, 40, 0.6],
        ]
        for (const [x, y, dur] of keys) {
          const p = (elapsedSec % dur) / dur
          const alpha = p < 0.1 ? (p / 0.1) * 0.85 : p < 0.3 ? (1 - (p - 0.1) / 0.2) * 0.85 : 0
          if (alpha > 0.01) this.keyboardGfx.rect(x, y, 9, 14).fill({ color: 0xe2e8f0, alpha })
        }
      }
    }

    // Bug walking between monitors
    if (this.bugGfx) {
      this.bugGfx.clear()
      if (bug && this.geometry.screens.length >= 2) {
        const [ax, ay] = faceCentre(this.geometry.screens[0])
        const [bx, by] = faceCentre(this.geometry.screens[this.geometry.screens.length - 1])
        let bxPos = ax
        let byPos = ay
        let angle = 0
        if (move) {
          const p = (elapsedSec % 5) / 5
          if (p < 0.42) {
            const t = p / 0.42
            bxPos = ax + (bx - ax) * t
            byPos = ay + (by - ay) * t
            angle = Math.atan2(by - ay, bx - ax)
          } else if (p < 0.5) {
            bxPos = bx
            byPos = by
            angle = Math.atan2(by - ay, bx - ax)
          } else if (p < 0.92) {
            const t = (p - 0.5) / 0.42
            bxPos = bx + (ax - bx) * t
            byPos = by + (ay - by) * t
            angle = Math.atan2(ay - by, ax - bx)
          } else {
            angle = Math.atan2(ay - by, ax - bx)
          }
        }
        this.bugGfx.position.set(bxPos, byPos)
        this.bugGfx.rotation = angle
        const legSwing = move ? Math.sin((elapsedSec / 0.3) * Math.PI * 2) * 0.2 : 0
        for (const x of [-10, 0, 10]) {
          this.bugGfx.moveTo(x, 0).lineTo(x - 6 + legSwing * 8, 20).stroke({ color: 0x0a0a0a, width: 4, cap: 'round' })
          this.bugGfx.moveTo(x, 0).lineTo(x - 6 - legSwing * 8, -20).stroke({ color: 0x0a0a0a, width: 4, cap: 'round' })
        }
        this.bugGfx.moveTo(22, -4).lineTo(34, -14).stroke({ color: 0x0a0a0a, width: 3, cap: 'round' })
        this.bugGfx.moveTo(22, 4).lineTo(34, 14).stroke({ color: 0x0a0a0a, width: 3, cap: 'round' })
        this.bugGfx.ellipse(0, 0, 18, 13).fill(0x111111).stroke({ color: 0xfca5a5, width: 2 })
        this.bugGfx.moveTo(-18, 0).lineTo(14, 0).stroke({ color: 0xfca5a5, width: 2 })
        this.bugGfx.circle(21, 0, 8).fill(0x111111).stroke({ color: 0xfca5a5, width: 2 })
      }
    }
  }
}
