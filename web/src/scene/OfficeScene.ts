/**
 * OfficeScene — PixiJS v8 scene controller (no React).
 *
 * Layer stack inside root (1508 x 1126 world space, scaled uniformly to fit):
 *   1. backdrop  — day/night art for other rooms
 *   2. wall      — office exterior, room and interactive wall props
 *   3. taskBoard — live kanban whiteboard
 *   4. wall decor — seasonal foreground above wall props and task-board notes
 *   5. doors     — clickable, keyboard-accessible door hitboxes
 *   6. world     — sortableChildren (furniture, desk screens, characters, cat, boss effect)
 *   7. incident beam — over the world, under room-wide tint/flicker
 *   8. fx        — incident red tint, day/night tint, power flicker
 *   9. overlay   — hover tooltips & task-board captions
 */

import { Application, Container, Graphics, Sprite, Text } from 'pixi.js'
import type { FurnitureItem, RoomId } from '../rooms'
import type { RoomCatalog } from '../roomCatalog'
import { getRoom, worklaneRoomId } from '../roomCatalog'
import { DRAWN_ROOMS, roomArt } from '../roomAccess'
import { getRoomImage } from '../officeArt'
import type { DeskScreen } from '../screens'
import type { TvMode } from '../roomLife'
import type { IncidentState } from '../incident'
import { incidentAssetUrl, type IncidentAssetName } from '../incidentAssets'
import type { DayPhase } from '../daylight'
import type { TaskBoardsState, BoardTask } from '../taskBoard'
import type { OfficeState } from '../officeReducer'
import type { SessionInfo } from '../types'
import { WORLD_W, WORLD_H, PX_SCALE, pctToWorldX, pctToWorldY, sceneMaxFPS } from './coords'
import { loadTexture } from './textures'
import { BackdropLayer } from './BackdropLayer'
import { WallLayer } from './WallLayer'
import { DoorLayer } from './DoorLayer'
import { TaskBoardLayer } from './TaskBoardLayer'
import { FurnitureLayer } from './FurnitureLayer'
import { CharacterLayer } from './CharacterLayer'
import { FxLayer } from './FxLayer'

export interface OfficeSceneProps {
  officeRef: { current: OfficeState | null }
  viewRoom: RoomId
  officeInView: boolean
  openRooms: ReadonlySet<RoomId>
  roomCatalog: RoomCatalog
  nightOpacity: number
  phase: DayPhase
  flickering: boolean
  incident: IncidentState
  incidentAssetTick: number
  tv: TvMode
  waterBusy: boolean
  bellKey: number
  furnitureItems: FurnitureItem[]
  deskScreenModes: Record<string, DeskScreen>
  printJob: { ok: boolean; at: number } | null
  taskBoards: TaskBoardsState
  sessions: SessionInfo[]
  typingAgents: ReadonlySet<string>
  activeSessionCount: number
  inspectedId: string | null
  bossEffect: string | null
  seasonTick: number
  walkTick: number
  castTick: number
  language: string
  onCharacterClick?: (id: string) => void
  onFurnitureClick?: (id: string) => void
  hireableDeskIds: ReadonlySet<string>
  onDeskClick?: (id: string) => void
  onDoorOpen: (room: RoomId) => void
}

const CAPTION_BAR: Record<BoardTask['status'], number> = {
  pending: 0xffd84d,
  in_progress: 0x59b7f2,
  completed: 0x7ed36b,
}

export class OfficeScene {
  private app = new Application()
  private root = new Container()
  private backdrop: BackdropLayer
  private wall: WallLayer
  private doors: DoorLayer
  private taskBoard: TaskBoardLayer
  private world = new Container()
  private overlay = new Container()
  private fx = new FxLayer()

  private tipContainer = new Container()
  private tipBg = new Graphics()
  private tipText: Text

  private captionContainer = new Container()
  private captionBg = new Graphics()
  private captionText: Text

  private props: OfficeSceneProps
  private initialized = false
  private destroyedFlag = false
  private focusRateCleanup: (() => void) | null = null
  private elapsedSec = 0
  private viewW = 756
  private viewH = 564
  private accessibilityOverlayObserver: MutationObserver | null = null

  private furniture: FurnitureLayer
  private characters: CharacterLayer
  private pizzaSprite: Sprite
  private lastPizzaUrl: string | null = null

  constructor(initialProps: OfficeSceneProps) {
    this.props = initialProps

    this.world.sortableChildren = true

    this.backdrop = new BackdropLayer()
    this.wall = new WallLayer(
      id => this.props.onFurnitureClick?.(id),
      tip => this.setTooltip(tip),
    )
    this.doors = new DoorLayer(room => this.props.onDoorOpen(room))
    this.taskBoard = new TaskBoardLayer(
      () => this.props.onFurnitureClick?.('kanban-board'),
      caption => this.setTaskCaption(caption),
    )
    this.furniture = new FurnitureLayer(
      this.world,
      id => this.props.onFurnitureClick?.(id),
      id => this.props.onDeskClick?.(id),
      tip => this.setTooltip(tip),
    )
    this.characters = new CharacterLayer(this.world)

    this.pizzaSprite = new Sprite()
    this.pizzaSprite.anchor.set(0.5, 1)
    this.pizzaSprite.position.set(pctToWorldX(81.5), pctToWorldY(53))
    this.pizzaSprite.zIndex = 53
    this.pizzaSprite.visible = false
    this.world.addChild(this.pizzaSprite)

    // Hover tooltip
    this.tipText = new Text({
      text: '',
      style: {
        fontFamily: 'JetBrains Mono, monospace',
        fontSize: 10 * PX_SCALE,
        fill: 0xf2f4f8,
      },
    })
    this.tipText.anchor.set(0.5, 1)
    this.tipContainer.addChild(this.tipBg, this.tipText)
    this.tipContainer.visible = false

    // Task board hover caption
    this.captionText = new Text({
      text: '',
      style: {
        fontFamily: 'JetBrains Mono, ui-monospace, monospace',
        fontSize: 10 * PX_SCALE,
        lineHeight: 13.5 * PX_SCALE,
        fill: 0xf2f4f8,
        wordWrap: true,
        wordWrapWidth: WORLD_W * 0.22,
      },
    })
    this.captionText.anchor.set(0, 1)
    this.captionContainer.addChild(this.captionBg, this.captionText)
    this.captionContainer.visible = false

    this.overlay.addChild(this.tipContainer, this.captionContainer)

    this.root.addChild(
      this.backdrop,
      this.wall,
      this.taskBoard,
      this.wall.foregroundDecorations,
      this.doors,
      this.world,
      this.wall.incidentBeamLayer,
      this.fx,
      this.overlay,
    )
  }

  async mount(container: HTMLElement): Promise<void> {
    const rect = container.getBoundingClientRect()
    this.viewW = Math.max(1, Math.round(rect.width) || 756)
    this.viewH = Math.max(1, Math.round(rect.height) || 564)

    await this.app.init({
      width: this.viewW,
      height: this.viewH,
      backgroundAlpha: 0,
      antialias: false,
      resolution: typeof window !== 'undefined' ? window.devicePixelRatio || 1 : 1,
      autoDensity: true,
    })

    if (this.destroyedFlag) {
      this.app.destroy(true, { children: true })
      return
    }

    this.app.canvas.style.display = 'block'
    this.app.canvas.style.width = '100%'
    this.app.canvas.style.height = '100%'
    container.appendChild(this.app.canvas)

    // Pixi's CanvasObserver translates its accessibility overlay by the canvas
    // position in viewport coordinates. Move the overlay out of this positioned
    // and zoomed stage so those viewport coordinates are applied only once.
    this.accessibilityOverlayObserver = new MutationObserver(() => {
      for (const child of Array.from(container.children)) {
        if (child !== this.app.canvas && child instanceof HTMLDivElement) {
          child.classList.add('pixi-accessibility-overlay')
          document.body.appendChild(child)
        }
      }
    })
    this.accessibilityOverlayObserver.observe(container, { childList: true })

    this.app.stage.addChild(this.root)
    this.app.renderer.resize(this.viewW, this.viewH)
    this.applyScale()
    this.initialized = true

    const updateFrameRate = () => {
      this.app.ticker.maxFPS = sceneMaxFPS()
    }
    updateFrameRate()
    window.addEventListener('focus', updateFrameRate)
    window.addEventListener('blur', updateFrameRate)
    this.focusRateCleanup = () => {
      window.removeEventListener('focus', updateFrameRate)
      window.removeEventListener('blur', updateFrameRate)
    }

    this.syncLayers()
    this.app.ticker.add(ticker => {
      if (this.destroyedFlag) return
      this.elapsedSec += ticker.deltaMS / 1000
      this.tickFrame()
    })
  }

  resize(width: number, height: number): void {
    const w = Math.max(1, Math.round(width))
    const h = Math.max(1, Math.round(height))
    if (w === this.viewW && h === this.viewH) return
    this.viewW = w
    this.viewH = h
    if (!this.initialized || this.destroyedFlag) return
    this.app.renderer.resize(w, h)
    this.applyScale()
  }

  update(next: OfficeSceneProps): void {
    this.props = next
    if (!this.initialized || this.destroyedFlag) return
    this.syncLayers()
  }

  /** Return screen-space CSS px coordinates for an agent's feet relative to the canvas. */
  getAgentScreenPosition(agentId: string): { x: number; y: number } | null {
    const agent = this.props.officeRef.current?.agents.find(a => a.id === agentId)
    if (!agent) return null
    const wx = (agent.position.x / 100) * WORLD_W
    const wy = (agent.position.y / 100) * WORLD_H
    return {
      x: this.root.x + wx * this.root.scale.x,
      y: this.root.y + wy * this.root.scale.y,
    }
  }

  destroy(): void {
    this.destroyedFlag = true
    this.focusRateCleanup?.()
    this.focusRateCleanup = null
    this.accessibilityOverlayObserver?.disconnect()
    this.accessibilityOverlayObserver = null
    if (this.initialized) {
      this.app.destroy(true, { children: true })
    }
  }

  private applyScale(): void {
    const scale = Math.min(this.viewW / WORLD_W, this.viewH / WORLD_H)
    this.root.scale.set(scale)
    this.root.position.set((this.viewW - WORLD_W * scale) / 2, (this.viewH - WORLD_H * scale) / 2)
  }

  private syncLayers(): void {
    const p = this.props
    const art = p.officeInView ? null : roomArt(p.viewRoom, DRAWN_ROOMS, p.roomCatalog)

    this.backdrop.update(art?.day ?? null, art?.night ?? null, p.nightOpacity)

    this.wall.update({
      visible: p.officeInView,
      tv: p.tv,
      night: p.nightOpacity,
      incident: p.incident,
      incidentAssetTick: p.incidentAssetTick,
      waterBusy: p.waterBusy,
      bellKey: p.bellKey,
      dayImage: getRoomImage('day'),
      nightImage: getRoomImage('night'),
    }, this.elapsedSec)

    this.doors.update(p.viewRoom, p.openRooms, p.language, p.roomCatalog)

    this.taskBoard.visible = p.officeInView
    if (p.officeInView) {
      const laneId = getRoom(p.viewRoom, p.roomCatalog).worklaneId
      const sessionIds = new Set(p.sessions.filter(session => laneId
        ? session.worklaneId === laneId
        : p.viewRoom === 'main-office' && (!session.worklaneId || !p.roomCatalog.has(worklaneRoomId(session.worklaneId)))).map(session => session.id))
      const boards = p.taskBoards.boards.filter(board => sessionIds.has(board.sessionId))
      const keys = new Set(boards.map(board => board.boardId || board.sessionId))
      const projected = {
        ...p.taskBoards,
        boards,
        pinned: p.taskBoards.pinned && keys.has(p.taskBoards.pinned) ? p.taskBoards.pinned : null,
        fx: p.taskBoards.fx && keys.has(p.taskBoards.fx.boardId) ? p.taskBoards.fx : null,
      }
      this.taskBoard.update(projected, p.sessions, p.nightOpacity, p.language, p.incident)
    }

    if (p.officeInView && p.incident.variant === 'incident') {
      const minutes = p.incident.startedAt ? (Date.now() - p.incident.startedAt) / 60_000 : 0
      const pizzaSlot: IncidentAssetName = minutes < 10 ? 'pizzaTower0' : minutes < 30 ? 'pizzaTower1' : 'pizzaTower2'
      const pizzaUrl = incidentAssetUrl(pizzaSlot)
      if (pizzaUrl && this.lastPizzaUrl !== pizzaUrl) {
        this.lastPizzaUrl = pizzaUrl
        const w = pctToWorldX(5)
        void loadTexture(pizzaUrl, true).then(tex => {
          if (!tex || this.destroyedFlag || this.lastPizzaUrl !== pizzaUrl) return
          this.pizzaSprite.texture = tex
          this.pizzaSprite.width = w
          this.pizzaSprite.height = w * (tex.height / Math.max(1, tex.width))
          this.pizzaSprite.visible = true
        })
      } else if (!pizzaUrl) {
        this.pizzaSprite.visible = false
      }
    } else {
      this.pizzaSprite.visible = false
    }

    const items = p.officeInView ? p.furnitureItems : getRoom(p.viewRoom, p.roomCatalog).furniture
    this.furniture.update(
      items,
      p.officeInView ? p.deskScreenModes : undefined,
      p.officeInView ? p.printJob : undefined,
      p.officeInView,
      p.officeInView ? p.hireableDeskIds : new Set<string>(),
      p.seasonTick,
      p.language,
      this.elapsedSec,
    )

    this.fx.update({
      officeInView: p.officeInView,
      incident: p.incident,
      phase: p.phase,
      flickering: p.flickering,
    }, this.elapsedSec)
  }

  private tickFrame(): void {
    const p = this.props
    this.wall.tick(this.elapsedSec)
    if (p.officeInView) this.taskBoard.tick()
    this.furniture.tick(this.elapsedSec)

    const office = p.officeRef.current
    if (office) {
      this.characters.tick({
        agents: office.agents,
        meta: office.meta,
        viewRoom: p.viewRoom,
        roomCatalog: p.roomCatalog,
        officeInView: p.officeInView,
          variant: p.incident.variant,
        typingAgents: p.typingAgents,
        activeSessionCount: p.activeSessionCount,
        inspectedId: p.inspectedId,
        bossEffect: p.bossEffect,
        language: p.language,
        onCharacterClick: p.onCharacterClick,
        onHoverTooltip: tip => this.setTooltip(tip),
      }, this.elapsedSec)
    }

    this.fx.tick(this.elapsedSec)
  }

  private setTooltip(tip: { text: string; x: number; y: number } | null): void {
    if (!tip) {
      this.tipContainer.visible = false
      return
    }
    this.tipText.text = tip.text
    const padX = 6 * PX_SCALE
    const padY = 3 * PX_SCALE
    const w = this.tipText.width + padX * 2
    const h = this.tipText.height + padY * 2
    this.tipText.position.set(0, -padY)
    this.tipBg.clear()
    this.tipBg.roundRect(-w / 2, -h, w, h, 4 * PX_SCALE)
      .fill({ color: 0x10141e, alpha: 0.92 })
      .stroke({ color: 0x475569, width: PX_SCALE })
    const clampedX = Math.max(w / 2 + 8, Math.min(WORLD_W - w / 2 - 8, tip.x))
    const clampedY = Math.max(h + 8, tip.y)
    this.tipContainer.position.set(clampedX, clampedY)
    this.tipContainer.visible = true
  }

  private setTaskCaption(caption: { text: string; status: BoardTask['status']; x: number; y: number } | null): void {
    if (!caption) {
      this.captionContainer.visible = false
      return
    }
    this.captionText.text = caption.text
    const padX = 7 * PX_SCALE
    const padY = 3 * PX_SCALE
    const w = this.captionText.width + padX * 2
    const h = this.captionText.height + padY * 2
    this.captionText.position.set(padX, -padY)
    this.captionBg.clear()
    this.captionBg.roundRect(0, -h, w, h, 4 * PX_SCALE).fill({ color: 0x10141e, alpha: 0.92 })
    this.captionBg.rect(0, -h, 3 * PX_SCALE, h).fill(CAPTION_BAR[caption.status])
    this.captionContainer.position.set(caption.x, caption.y)
    this.captionContainer.visible = true
  }
}
