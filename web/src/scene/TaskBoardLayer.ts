/**
 * TaskBoardLayer — the session's real task list on the kanban whiteboard,
 * or the INCIDENT timeline drawn on the same whiteboard while prod is down.
 * Replaces TaskBoard.tsx and the incidentBoard PNG.
 */

import { Container, Graphics, Matrix, Text } from 'pixi.js'
import {
  BOARD_RECT, COLUMNS, FX_MS, boardCounts, boardKey, boardLabel, columnView,
  cycleTaskBoards, isBlocked, shownBoard, taskCaption, teamMembersLine,
  type BoardTask, type TaskBoardInfo, type TaskBoardsState, type TaskFx,
} from '../taskBoard'
import type { IncidentState } from '../incident'
import type { SessionInfo } from '../types'
import { t as tr } from '../i18n'
import { pctToWorldX, pctToWorldY, prefersReducedMotion } from './coords'

// Coordinate space inside the board: 100 x (100 * aspect) so 1 unit == 1 cqw
const BOARD_W_PX = pctToWorldX(BOARD_RECT.width)
const BOARD_H_PX = pctToWorldY(BOARD_RECT.height)
const CQW = BOARD_W_PX / 100
const BOARD_CH = BOARD_H_PX / CQW

const STATUS_COLOR: Record<BoardTask['status'], number> = {
  pending: 0xffd84d,
  in_progress: 0x59b7f2,
  completed: 0x7ed36b,
}

export class TaskBoardLayer extends Container {
  private boardContainer: Container
  private bgGfx: Graphics
  private notesContainer: Container
  private nightOverlay: Graphics
  private labelText: Text
  private colTitles: Text[] = []

  private onActivate?: () => void
  private onHoverCaption: (caption: { text: string; status: BoardTask['status']; x: number; y: number } | null) => void

  private currentBoard: TaskBoardInfo | null = null
  private currentState: TaskBoardsState | null = null
  private lastKey = ''
  private hoveredTaskId: string | null = null

  constructor(
    onActivate: (() => void) | undefined,
    onHoverCaption: (caption: { text: string; status: BoardTask['status']; x: number; y: number } | null) => void,
  ) {
    super()
    this.onActivate = onActivate
    this.onHoverCaption = onHoverCaption

    this.boardContainer = new Container()
    const bx = pctToWorldX(BOARD_RECT.left)
    const by = pctToWorldY(BOARD_RECT.top)
    const skewRad = (BOARD_RECT.skewDeg * Math.PI) / 180
    this.boardContainer.setFromMatrix(
      new Matrix(CQW, Math.tan(skewRad) * CQW, 0, CQW, bx, by)
    )

    this.bgGfx = new Graphics()
    this.notesContainer = new Container()
    this.nightOverlay = new Graphics()
    this.nightOverlay.blendMode = 'multiply'

    this.labelText = new Text({
      text: '',
      style: {
        fontFamily: 'JetBrains Mono, ui-monospace, monospace',
        fontSize: 3.4,
        fill: 0x34466c,
      },
    })
    this.labelText.alpha = 0.8
    this.labelText.anchor.set(1, 1)
    this.labelText.position.set(97.8, BOARD_CH - 1.2)

    this.boardContainer.addChild(this.bgGfx, this.notesContainer, this.labelText)
    for (const col of COLUMNS) {
      const t = new Text({
        text: col.title,
        style: {
          fontFamily: 'JetBrains Mono, ui-monospace, monospace',
          fontSize: 4.6,
          fontWeight: 'bold',
          fill: 0x34466c,
        },
      })
      this.colTitles.push(t)
      this.boardContainer.addChild(t)
    }
    this.boardContainer.addChild(this.nightOverlay)

    this.boardContainer.eventMode = 'static'
    this.boardContainer.cursor = 'pointer'
    this.boardContainer.accessible = true
    this.boardContainer.accessibleType = 'button'
    this.boardContainer.on('pointertap', e => {
      e.stopPropagation()
      if (this.currentState && this.currentState.boards.length > 1) {
        cycleTaskBoards()
      }
      this.onActivate?.()
    })

    this.addChild(this.boardContainer)
    this.visible = false
  }

  update(
    state: TaskBoardsState,
    sessions: SessionInfo[],
    night: number,
    language: string,
    incident: IncidentState,
  ): void {
    const nightClamped = Math.max(0, Math.min(1, night))
    this.nightOverlay.clear()
    this.nightOverlay.rect(0, 0, 100, BOARD_CH).fill({
      color: 0xe2e3ea,
      alpha: nightClamped,
    })

    if (incident.variant === 'incident') {
      this.visible = false
      if (this.hoveredTaskId) {
        this.hoveredTaskId = null
        this.onHoverCaption(null)
      }
      return
    }

    this.currentState = state
    const board = shownBoard(state)
    this.currentBoard = board
    if (!board) {
      this.visible = false
      if (this.hoveredTaskId) {
        this.hoveredTaskId = null
        this.onHoverCaption(null)
      }
      return
    }
    this.visible = true

    const several = state.boards.length > 1
    const label = boardLabel(board, sessions, state.boards.indexOf(board), state.boards.length)
    const fresh = state.fx && state.fx.boardId === boardKey(board) && Date.now() - state.fx.at < FX_MS
    const fx: Record<string, TaskFx> = fresh ? state.fx!.tasks : {}

    const key = `${language}:${boardKey(board)}:${label}:${JSON.stringify(board.tasks)}:${JSON.stringify(fx)}`
    if (key === this.lastKey) return
    this.lastKey = key

    const counts = boardCounts(board)
    const members = teamMembersLine(board)
    const what = board.team
      ? tr('ui.taskBoard.teamBoard', { team: board.team.name }) + (members ? ` (${members})` : '')
      : tr('ui.taskBoard.board')
    this.boardContainer.accessibleTitle =
      tr('ui.taskBoard.aria', { what, label, todo: counts.pending, doing: counts.in_progress, done: counts.completed }) +
      (several ? tr('ui.taskBoard.ariaNext') : '')

    // Background surface & column rules
    this.bgGfx.clear()
    this.bgGfx.rect(0, 0, 100, BOARD_CH).fill(0xeef0f0)
    this.bgGfx.rect(0, 0, 100, BOARD_CH).stroke({ color: 0x3c465a, width: 0.35, alpha: 0.12 })
    this.bgGfx.moveTo(0, 12).lineTo(100, 12).stroke({ color: 0xaab2c0, width: 0.5 })

    let colX = 0
    for (let i = 0; i < COLUMNS.length; i++) {
      const col = COLUMNS[i]
      if (i > 0) {
        this.bgGfx.moveTo(colX, 0).lineTo(colX, BOARD_CH - 6).stroke({ color: 0xaab2c0, width: 0.5 })
      }
      this.colTitles[i].text = col.title
      this.colTitles[i].position.set(colX + 2.2, 3)
      colX += col.width
    }

    this.labelText.text = label
    if (this.labelText.width > 70) {
      this.labelText.scale.set(70 / this.labelText.width)
    } else {
      this.labelText.scale.set(1)
    }

    // Rebuild notes
    for (const c of this.notesContainer.removeChildren()) c.destroy({ children: true })

    const keep = Object.keys(fx)
    colX = 0
    for (const col of COLUMNS) {
      const view = columnView(board, col.status, { keep })
      const startX = colX + 2.4
      const startY = 12 + 3.4
      const usableW = col.width - 4.4
      const stepX = 12.4
      const stepY = 11.6
      const perRow = Math.max(1, Math.floor((usableW + 2.4) / stepX))

      let idx = 0
      for (const task of view.shown) {
        const r = Math.floor(idx / perRow)
        const c = idx % perRow
        const nx = startX + c * stepX
        const ny = startY + r * stepY
        idx++

        const note = new Container()
        note.position.set(nx, ny)

        const ng = new Graphics()
        ng.roundRect(0, 0.6, 10, 9, 0.4).fill({ color: 0x1e283c, alpha: 0.22 })
        ng.roundRect(0, 0, 10, 9, 0.4).fill(STATUS_COLOR[task.status])
        ng.rect(1.8, 2.4, 6.4, 0.6).fill({ color: 0x283250, alpha: 0.38 })
        ng.rect(1.8, 4.4, 6.4, 0.6).fill({ color: 0x283250, alpha: 0.38 })
        ng.rect(1.8, 6.4, 6.4, 0.6).fill({ color: 0x283250, alpha: 0.38 })

        if (isBlocked(task, board)) {
          ng.circle(5, 0.2, 1.6).fill(0xe53935)
        }
        note.addChild(ng)

        note.eventMode = 'static'
        note.cursor = 'pointer'
        note.on('pointerover', () => {
          this.hoveredTaskId = task.id
          this.onHoverCaption({
            text: taskCaption(task, board),
            status: task.status,
            x: pctToWorldX(BOARD_RECT.left),
            y: pctToWorldY(BOARD_RECT.top - 0.8),
          })
        })
        note.on('pointerout', () => {
          if (this.hoveredTaskId === task.id) {
            this.hoveredTaskId = null
            this.onHoverCaption(null)
          }
        })

        const taskFx = fx[task.id]
        if (taskFx && !prefersReducedMotion() && state.fx) {
          ;(note as Container & { _fx?: { kind: TaskFx; at: number } })._fx = {
            kind: taskFx,
            at: state.fx.at,
          }
          note.pivot.set(5, 4.5)
          note.position.set(nx + 5, ny + 4.5)
        }

        this.notesContainer.addChild(note)
      }

      if (view.more > 0) {
        const r = Math.floor(idx / perRow)
        const c = idx % perRow
        const mx = startX + c * stepX
        const my = startY + r * stepY
        const mg = new Graphics()
        mg.roundRect(mx, my, 10, 9, 0.4).stroke({ color: 0x34466c, width: 0.4, alpha: 0.45 })
        const mt = new Text({
          text: `+${view.more}`,
          style: {
            fontFamily: 'JetBrains Mono, ui-monospace, monospace',
            fontSize: 4,
            fontWeight: 'bold',
            fill: 0x34466c,
          },
        })
        mt.anchor.set(0.5, 0.5)
        mt.position.set(mx + 5, my + 4.5)
        this.notesContainer.addChild(mg, mt)
      }

      colX += col.width
    }
  }

  tick(): void {
    if (!this.visible || prefersReducedMotion()) return
    const now = Date.now()
    for (const child of this.notesContainer.children) {
      const meta = (child as Container & { _fx?: { kind: TaskFx; at: number } })._fx
      if (!meta) continue
      const age = (now - meta.at) / 1000
      if (meta.kind === 'started' && age < 1.6) {
        const p = age / 1.6
        const s = p < 0.3 ? 1.6 - (p / 0.3) * 0.35 : 1.25 - ((p - 0.3) / 0.7) * 0.25
        child.scale.set(s)
      } else if (meta.kind === 'done' && age < 0.8) {
        const p = age / 0.8
        child.rotation = ((-10 + p * 10) * Math.PI) / 180
        child.alpha = 0.5 + p * 0.5
      } else if (meta.kind === 'added' && age < 0.5) {
        const p = age / 0.5
        child.scale.set(p)
        child.rotation = ((-12 * (1 - p)) * Math.PI) / 180
      } else {
        child.scale.set(1)
        child.rotation = 0
        child.alpha = 1
      }
    }
  }
}
