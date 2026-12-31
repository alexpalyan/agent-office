/**
 * CharacterLayer — renders all agents in the current room, their walk cycles,
 * seasonal hats/masks, incident props, effect bubbles, speech bubbles, tags,
 * Angela's cat, and the boss interaction effect inside the sortable worldContainer.
 * Replaces Character.tsx, SpeechBubble.tsx, EffectBubble.tsx.
 */

import { ColorMatrixFilter, Container, Graphics, Point, Sprite, Text } from 'pixi.js'
import { GlowFilter } from 'pixi-filters'
import type { Agent, AgentState } from '../types'
import { ROLE_TO_CHAR, BOSS_ROLE } from '../config'
import { BOSS_ID } from '../officeReducer'
import { getSpritePath } from '../officeArt'
import type { VariantName } from '../incident'
import type { RoomCatalog } from '../roomCatalog'
import { findSpotInRoom } from '../roomCatalog'
import { currentSeason } from '../season'
import {
  SANTA_HAT, halloweenPiece, hatKindOf, hatMirrored, hatOnHead,
  maskOnEyes, measureHead, spriteKey, wearsOverlayHat,
  type HalloweenPiece, type HeadAnchor,
} from '../hat'
import { EYES } from '../eyes'
import { HAT_FIT } from '../hatFit'
import { incidentPropFor } from '../incidentAssets'
import { hasWalkFrames, walkFrame } from '../walk'
import { artFor } from '../spriteArt'
import { mainSpriteBase } from '../mainCast'
import { isMainAgent, isHardNeedsYou, needsYouBadge, needsYouShort } from '../mainState'
import { getEffect } from '../agentManager'
import { depthAt, type OccupiedDepthSeat } from '../navGrid'
import { type RoomId } from '../rooms'
import { roomOf } from '../roomTransfer'
import { t as tr } from '../i18n'
import { PX_SCALE, WORLD_H, WORLD_W, pctToWorldX, pctToWorldY, prefersReducedMotion } from './coords'
import { loadTexture } from './textures'

type SpriteDirection = 'front-left' | 'front-right' | 'rear-left' | 'rear-right'

const LEVEL = 0.15
const BUBBLE_MS = 3200
const SPEAKING_Z = 99
const EFFECT_GLOW = { distance: 8 * PX_SCALE, outerStrength: 3 }
const EFFECT_GLOW_PADDING = EFFECT_GLOW.distance * 2

const OPPOSITE: Record<SpriteDirection, SpriteDirection> = {
  'front-left': 'rear-right',
  'front-right': 'rear-left',
  'rear-left': 'front-right',
  'rear-right': 'front-left',
}

const SCENE_SPRITES: Record<NonNullable<Agent['scene']>['kind'], string> = {
  shipping: '/sprites/effects/rocket.png',
  shipped: '/sprites/effects/party.png',
  red: '/sprites/effects/build-failed.png',
  pushed: '/sprites/effects/github-pr-merge.png',
}

export function getDirectionFromDelta(dx: number, dy: number, prev: SpriteDirection): SpriteDirection {
  const level = Math.abs(dy) < LEVEL * Math.abs(dx)
  const half = level ? (prev.startsWith('rear') ? 'rear' : 'front') : dy < 0 ? 'rear' : 'front'
  const side = dx >= 0 ? 'left' : 'right'
  return `${half}-${side}`
}

function getCharBase(role: string): string {
  return ROLE_TO_CHAR[role] ?? 'employee-3'
}

function shouldShowBubble(state: AgentState): boolean {
  return state === 'talking-to-manager'
}

// Non-React cache of measured head anchors
const headCache = new Map<string, HeadAnchor | null>()
const headInflight = new Set<string>()

function getHeadAnchor(src: string): HeadAnchor | null {
  if (headCache.has(src)) return headCache.get(src) ?? null
  if (!headInflight.has(src)) {
    headInflight.add(src)
    void measureHead(src).then(anchor => {
      headCache.set(src, anchor)
      headInflight.delete(src)
    })
  }
  return null
}

interface ManagedAgent {
  id: string
  wrapper: Container
  bodyGroup: Container
  spriteStack: Container
  shadowGfx: Graphics
  ringGfx: Graphics
  charSprite: Sprite
  hatSprite: Sprite
  propSprite: Sprite
  effectContainer: Container
  effectSprite: Sprite
  effectText: Text
  effectFilterActive: boolean
  wipeText: Text
  unreadContainer: Container
  unreadBg: Graphics
  unreadText: Text
  tagContainer: Container
  tagBg: Graphics
  tagText: Text
  bubbleContainer: Container
  bubbleBg: Graphics
  bubbleText: Text

  prevPos: { x: number; y: number }
  lastMoveMs: number
  direction: SpriteDirection
  turnedAround: boolean
  turnNextMs: number
  turnFlipBackMs: number
  lastState: AgentState

  lastBubbleKey: string | null
  bubbleStartMs: number
  lastCharUrl: string | null
  lastHatUrl: string | null
  lastPropUrl: string | null
  lastEffectUrl: string | null
  lastTagKey: string
  lastUnread: number
  hovered: boolean
  inspected: boolean
  glowFilter: GlowFilter
  colorFilter: ColorMatrixFilter
  lastFilterKey: string
}

export interface CharacterRenderContext {
  agents: Agent[]
  meta: Record<string, { idleSince?: number | null }>
  viewRoom: RoomId
  roomCatalog: RoomCatalog
  officeInView: boolean
  variant: VariantName
  typingAgents: ReadonlySet<string>
  activeSessionCount: number
  inspectedId: string | null
  bossEffect: string | null
  language: string
  onCharacterClick?: (id: string) => void
  onHoverTooltip: (tip: { text: string; x: number; y: number } | null) => void
}

export class CharacterLayer {
  private world: Container
  private managed = new Map<string, ManagedAgent>()
  private effectGlow: GlowFilter
  private bossEffectContainer: Container
  private bossEffectSprite: Sprite
  private lastBossEffectUrl: string | null = null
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

  constructor(world: Container) {
    this.world = world
    this.effectGlow = new GlowFilter({
      distance: EFFECT_GLOW.distance,
      outerStrength: EFFECT_GLOW.outerStrength,
      innerStrength: 0,
      color: 0xffffff,
      alpha: 1,
      quality: 0.35,
      knockout: false,
    })
    this.effectGlow.padding = EFFECT_GLOW_PADDING
    this.effectGlow.resolution = 'inherit'


    this.bossEffectContainer = new Container()
    this.bossEffectContainer.visible = false
    this.bossEffectContainer.zIndex = 999
    this.bossEffectSprite = new Sprite()
    this.bossEffectSprite.anchor.set(0.5)
    this.bossEffectSprite.visible = false
    this.bossEffectSprite.filters = [this.effectGlow]
    this.bossEffectContainer.addChild(this.bossEffectSprite)
    this.world.addChild(this.bossEffectContainer)
  }

  tick(ctx: CharacterRenderContext, elapsedSec: number): void {
    const now = Date.now()
    const move = !prefersReducedMotion()
    const season = currentSeason()
    const visibleAgents = ctx.agents.filter(a => roomOf(a) === ctx.viewRoom)
    const occupiedSeats: OccupiedDepthSeat[] = []
    for (const seated of visibleAgents) {
      const spotInfo = findSpotInRoom(seated.visitSpotId ? roomOf(seated) : seated.assignedRoom, seated.visitSpotId ?? seated.assignedSpotId, ctx.roomCatalog)
      const spot = spotInfo?.spot
      if (!spot || spotInfo?.room !== ctx.viewRoom || !spot.spriteFacing?.startsWith('rear')) continue
      const seatAt = seated.visitSpotId ? spot : seated.deskPosition
      if (Math.abs(seated.position.x - seatAt.x) >= 1 || Math.abs(seated.position.y - seatAt.y) >= 1) continue
      occupiedSeats.push({ x: seatAt.x, y: seatAt.y, zIndex: spot.zIndex ?? Math.round(spot.y), spriteFacing: spot.spriteFacing })
    }
    const seen = new Set<string>()

    for (const agent of visibleAgents) {
      seen.add(agent.id)
      let m = this.managed.get(agent.id)
      if (!m) {
        m = this.createManagedAgent(agent, ctx)
        this.managed.set(agent.id, m)
        this.world.addChild(m.wrapper)
      }
      this.updateManagedAgent(m, agent, ctx, now, elapsedSec, move, season, occupiedSeats)
    }

    for (const [id, m] of this.managed) {
      if (!seen.has(id)) {
        this.world.removeChild(m.wrapper)
        m.wrapper.destroy({ children: true })
        this.managed.delete(id)
      }
    }

    // Boss interaction effect
    const boss = ctx.bossEffect && ctx.officeInView ? ctx.agents.find(a => a.id === BOSS_ID && roomOf(a) === ctx.viewRoom) : undefined
    if (boss && ctx.bossEffect) {
      const managedBoss = this.managed.get(boss.id)
      const charH = 85 * PX_SCALE
      const iconH = 32 * PX_SCALE
      const iconW = this.bossEffectSprite.texture?.source
        ? iconH * (this.bossEffectSprite.texture.width / Math.max(1, this.bossEffectSprite.texture.height))
        : iconH
      const feetX = pctToWorldX(boss.position.x)
      const feetY = pctToWorldY(boss.position.y)
      const margin = 4 * PX_SCALE
      const glowPadding = EFFECT_GLOW_PADDING
      let x = feetX
      let centerY = feetY - charH - margin - glowPadding - iconH / 2

      // Stay above seasonal headwear as well as the character sprite.
      if (managedBoss?.hatSprite.visible) {
        const screenBounds = managedBoss.hatSprite.getBounds()
        const hatTop = this.world.toLocal(new Point(screenBounds.x, screenBounds.y)).y
        centerY = Math.min(centerY, hatTop - margin - glowPadding - iconH / 2)
      }

      // Speech bubbles take priority. Use the space above when it fits; near
      // the top of the room place the effect beside the bubble instead.
      if (managedBoss?.bubbleContainer.visible) {
        const bubbleBounds = managedBoss.bubbleBg.getLocalBounds()
        const bubbleTop = feetY + managedBoss.bubbleContainer.y + bubbleBounds.y
        if (bubbleTop - iconH - glowPadding * 2 - margin >= margin) {
          centerY = bubbleTop - margin - glowPadding - iconH / 2
        } else {
          const bubbleCenterY = feetY + managedBoss.bubbleContainer.y + bubbleBounds.y + bubbleBounds.height / 2
          const sideOffset = bubbleBounds.width / 2 + iconW / 2 + glowPadding + margin
          x = feetX + sideOffset
          if (x + iconW / 2 + glowPadding > WORLD_W - margin) x = feetX - sideOffset
          x = Math.max(iconW / 2 + glowPadding + margin, Math.min(WORLD_W - iconW / 2 - glowPadding - margin, x))
          centerY = bubbleCenterY
        }
      } else if (centerY - iconH / 2 - glowPadding < margin) {
        // If the room edge leaves no room above the hat, put the icon beside
        // the character so it stays clear of both the hat and the scene edge.
        const charW = managedBoss?.charSprite.width || 37 * PX_SCALE
        const sideOffset = charW / 2 + iconW / 2 + glowPadding + margin
        x = feetX + sideOffset
        if (x + iconW / 2 + glowPadding > WORLD_W - margin) x = feetX - sideOffset
        x = Math.max(iconW / 2 + glowPadding + margin, Math.min(WORLD_W - iconW / 2 - glowPadding - margin, x))
        centerY = feetY - charH / 2
      }

      // Keep the icon and its glow inside the scene.
      centerY = Math.max(iconH / 2 + glowPadding + margin, Math.min(WORLD_H - iconH / 2 - glowPadding - margin, centerY))
      this.bossEffectContainer.position.set(x, centerY)
      const targetH = 32 * PX_SCALE
      this.bossEffectSprite.height = targetH
      if (this.bossEffectSprite.texture?.source) {
        this.bossEffectSprite.width = targetH * (this.bossEffectSprite.texture.width / Math.max(1, this.bossEffectSprite.texture.height))
      }
      this.bossEffectContainer.visible = true
      if (this.lastBossEffectUrl !== ctx.bossEffect) {
        this.lastBossEffectUrl = ctx.bossEffect
        void loadTexture(ctx.bossEffect, true).then(tex => {
          if (!tex || this.bossEffectContainer.destroyed || this.lastBossEffectUrl !== ctx.bossEffect) return
          this.bossEffectSprite.texture = tex
          this.bossEffectSprite.height = targetH
          this.bossEffectSprite.width = targetH * (tex.width / Math.max(1, tex.height))
          this.bossEffectSprite.visible = true
        })
      } else if (this.bossEffectSprite.texture?.source) {
        this.bossEffectSprite.visible = true
      }
    } else {
      this.bossEffectContainer.visible = false
      this.lastBossEffectUrl = null
    }
  }

  private createManagedAgent(agent: Agent, ctx: CharacterRenderContext): ManagedAgent {
    const wrapper = new Container()
    const bodyGroup = new Container()
    const spriteStack = new Container()

    const shadowGfx = new Graphics()
    shadowGfx.ellipse(0, -3 * PX_SCALE, 12 * PX_SCALE, 3 * PX_SCALE).fill({ color: 0x000000, alpha: 0.35 })

    const ringGfx = new Graphics()

    const charSprite = new Sprite()
    charSprite.anchor.set(0.5, 1)

    const hatSprite = new Sprite()
    hatSprite.visible = false

    const propSprite = new Sprite()
    propSprite.visible = false

    spriteStack.addChild(charSprite, hatSprite, propSprite)
    bodyGroup.addChild(shadowGfx, ringGfx, spriteStack)

    // Effect bubble
    const effectContainer = new Container()
    const effectSprite = new Sprite()
    effectSprite.anchor.set(0.5, 1)
    effectSprite.visible = false
    const effectText = new Text({
      text: '',
      style: {
        fontFamily: "system-ui, 'Apple Color Emoji', 'Segoe UI Emoji', sans-serif",
        fontSize: 16 * PX_SCALE,
        fill: 0xffffff,
      },
    })
    effectText.anchor.set(0.5, 1)
    effectText.visible = false
    effectContainer.addChild(effectSprite, effectText)

    // Compacting broom
    const wipeText = new Text({
      text: '🧹',
      style: {
        fontFamily: "system-ui, 'Apple Color Emoji', 'Segoe UI Emoji', sans-serif",
        fontSize: 14 * PX_SCALE,
      },
    })
    wipeText.anchor.set(0.5, 1)
    wipeText.visible = false

    // Unread badge
    const unreadContainer = new Container()
    const unreadBg = new Graphics()
    const unreadText = new Text({
      text: '',
      style: {
        fontFamily: 'system-ui, sans-serif',
        fontWeight: '600',
        fontSize: 10 * PX_SCALE,
        fill: 0xffffff,
      },
    })
    unreadText.anchor.set(0.5, 0.5)
    unreadContainer.addChild(unreadBg, unreadText)
    unreadContainer.visible = false

    // Bottom tag (needs-you / error / scene / project / waiting)
    const tagContainer = new Container()
    const tagBg = new Graphics()
    const tagText = new Text({
      text: '',
      style: {
        fontFamily: 'JetBrains Mono, monospace',
        fontSize: 7 * PX_SCALE,
        fill: 0xc9b48a,
      },
    })
    tagText.anchor.set(0.5, 0)
    tagContainer.addChild(tagBg, tagText)
    tagContainer.visible = false

    // Speech bubble
    const bubbleContainer = new Container()
    const bubbleBg = new Graphics()
    const bubbleText = new Text({
      text: '',
      style: {
        fontFamily: 'JetBrains Mono, monospace',
        fontSize: 9 * PX_SCALE,
        lineHeight: 11.7 * PX_SCALE,
        fill: 0xeeeeee,
        align: 'center',
        wordWrap: true,
        wordWrapWidth: 168 * PX_SCALE,
      },
    })
    bubbleText.anchor.set(0.5, 1)
    bubbleContainer.addChild(bubbleBg, bubbleText)
    bubbleContainer.visible = false

    wrapper.addChild(bodyGroup, effectContainer, wipeText, unreadContainer, tagContainer, bubbleContainer)

    const m: ManagedAgent = {
      id: agent.id,
      wrapper,
      bodyGroup,
      spriteStack,
      shadowGfx,
      ringGfx,
      charSprite,
      hatSprite,
      propSprite,
      effectContainer,
      effectSprite,
      effectText,
      effectFilterActive: false,
      wipeText,
      unreadContainer,
      unreadBg,
      unreadText,
      tagContainer,
      tagBg,
      tagText,
      bubbleContainer,
      bubbleBg,
      bubbleText,
      prevPos: { x: agent.position.x, y: agent.position.y },
      lastMoveMs: 0,
      direction: agent.spriteFacing ?? 'front-right',
      turnedAround: false,
      turnNextMs: Date.now() + 3000 + Math.random() * 12000,
      turnFlipBackMs: 0,
      lastState: agent.state,
      lastBubbleKey: null,
      bubbleStartMs: -1,
      lastCharUrl: null,
      lastHatUrl: null,
      lastPropUrl: null,
      lastEffectUrl: null,
      lastTagKey: '',
      lastUnread: 0,
      hovered: false,
      inspected: false,
      glowFilter: (() => {
        const f = new GlowFilter({ distance: 6 * PX_SCALE, outerStrength: 2.5, innerStrength: 0, color: 0xffffff, quality: 0.4 })
        f.resolution = 'inherit'
        return f
      })(),
      colorFilter: (() => {
        const f = new ColorMatrixFilter()
        f.resolution = 'inherit'
        return f
      })(),
      lastFilterKey: '',
    }

    if (ctx.onCharacterClick) {
      bodyGroup.eventMode = 'static'
      bodyGroup.cursor = 'pointer'
      bodyGroup.accessible = true
      bodyGroup.accessibleType = 'button'
      bodyGroup.on('pointertap', () => ctx.onCharacterClick?.(agent.id))
      bodyGroup.on('pointerover', () => {
        m.hovered = true
      })
      bodyGroup.on('pointerout', () => {
        m.hovered = false
        ctx.onHoverTooltip(null)
      })
    }

    return m
  }

  private updateManagedAgent(
    m: ManagedAgent,
    agent: Agent,
    ctx: CharacterRenderContext,
    now: number,
    elapsedSec: number,
    move: boolean,
    season: string | null,
    occupiedSeats: readonly OccupiedDepthSeat[],
  ): void {
    const wx = pctToWorldX(agent.position.x)
    const wy = pctToWorldY(agent.position.y)
    m.wrapper.position.set(wx, wy)

    // Random turn-around while working
    if (agent.state !== m.lastState) {
      m.lastState = agent.state
      m.turnedAround = false
      m.turnNextMs = now + 3000 + Math.random() * 12000
      m.turnFlipBackMs = 0
    } else if (agent.state === 'working') {
      if (!m.turnedAround && now >= m.turnNextMs) {
        m.turnedAround = true
        m.turnFlipBackMs = now + 1000 + Math.random() * 5000
      } else if (m.turnedAround && now >= m.turnFlipBackMs) {
        m.turnedAround = false
        m.turnNextMs = now + 3000 + Math.random() * 12000
      }
    }

    // Movement direction & stepping
    const isMoving = agent.state === 'new-hire' || agent.state === 'walking-to-desk' ||
      agent.state === 'walking-to-manager' || agent.state === 'coffee-break' ||
      agent.state === 'completed' || agent.state === 'changing-room'
    const dx = agent.position.x - m.prevPos.x
    const dy = agent.position.y - m.prevPos.y
    const moved = isMoving && (Math.abs(dx) > 0.005 || Math.abs(dy) > 0.005)
    if (moved) m.lastMoveMs = now
    const stepping = isMoving && now - m.lastMoveMs < 250
    if (moved) {
      m.direction = getDirectionFromDelta(dx, dy, m.direction)
    } else if (!isMoving && agent.spriteFacing) {
      m.direction = m.turnedAround ? OPPOSITE[agent.spriteFacing] : agent.spriteFacing
    }
    m.prevPos.x = agent.position.x
    m.prevPos.y = agent.position.y

    // Speech bubble
    const shout = agent.callout?.kind === 'shout' ? agent.callout : null
    const rawBubble = shout?.text ?? (shouldShowBubble(agent.state) && agent.statusText ? agent.statusText : null)
    const bubbleKey = shout ? `shout-${shout.seq}` : rawBubble
    if (bubbleKey !== m.lastBubbleKey) {
      m.lastBubbleKey = bubbleKey
      m.bubbleStartMs = bubbleKey ? now : -1
    }
    const speaking = !!rawBubble && m.bubbleStartMs >= 0 && now - m.bubbleStartMs < BUBBLE_MS

    // Depth sorting
    const spot = findSpotInRoom(agent.visitSpotId ? roomOf(agent) : agent.assignedRoom, agent.visitSpotId ?? agent.assignedSpotId, ctx.roomCatalog)?.spot
    const seatAt = agent.visitSpotId && spot ? spot : agent.deskPosition
    const atDesk = Math.abs(agent.position.x - seatAt.x) < 1 && Math.abs(agent.position.y - seatAt.y) < 1
    const zOverride = atDesk && spot?.zIndex ? spot.zIndex : depthAt(ctx.viewRoom, agent.position, occupiedSeats, ctx.roomCatalog)
    m.wrapper.zIndex = speaking ? SPEAKING_Z : zOverride

    // Sprite resolution
    const charBase = (isMainAgent(agent) ? mainSpriteBase(agent.sessionId, agent.model) : null) ?? getCharBase(agent.role)
    const art = artFor(charBase, m.direction, stepping, f => hasWalkFrames(getSpritePath(agent.id, agent.role, charBase, f)))
    const standingSrc = getSpritePath(agent.id, agent.role, charBase, art.from)
    const spriteSrc = walkFrame(standingSrc, stepping, now)
    const charH = (agent.id.startsWith('boss-') ? 85 : 78) * PX_SCALE

    m.bodyGroup.scale.x = art.mirror ? -1 : 1

    if (m.lastCharUrl !== spriteSrc) {
      m.lastCharUrl = spriteSrc
      void loadTexture(spriteSrc, true).then(tex => {
        if (!tex || m.wrapper.destroyed || m.lastCharUrl !== spriteSrc) return
        m.charSprite.texture = tex
        m.charSprite.height = charH
        m.charSprite.width = charH * (tex.width / Math.max(1, tex.height))
      })
    }

    const charW = m.charSprite.width > 0 ? m.charSprite.width : 37 * PX_SCALE

    // Inspected ring at feet (no white hover oval; hover uses green GlowFilter)
    m.inspected = agent.id === ctx.inspectedId
    m.ringGfx.clear()
    if (m.inspected) {
      const alpha = move ? 0.85 + 0.15 * Math.cos((elapsedSec / 1.6) * Math.PI * 2) : 1
      const ry = -5 * PX_SCALE
      m.ringGfx.ellipse(0, ry, 18 * PX_SCALE, 6 * PX_SCALE)
        .fill({ color: 0x4fa3ff, alpha: alpha * 0.14 })
        .stroke({ color: 0x4fa3ff, width: 6 * PX_SCALE, alpha: alpha * 0.2 })
      m.ringGfx.ellipse(0, ry, 18 * PX_SCALE, 6 * PX_SCALE)
        .stroke({ color: 0x4fa3ff, width: 3.5 * PX_SCALE, alpha: alpha * 0.35 })
      m.ringGfx.ellipse(0, ry, 18 * PX_SCALE, 6 * PX_SCALE)
        .stroke({ color: 0x4fa3ff, width: 2 * PX_SCALE, alpha: alpha * 0.95 })
    }

    // Accessibility & hover tooltip
    if (ctx.onCharacterClick) {
      m.bodyGroup.accessibleTitle = tr('ui.character.inspect', { name: agent.name })
    }
    const main = isMainAgent(agent)
    const originTag = agent.origin
    const projectTag = ctx.activeSessionCount > 1 && agent.project ? agent.project : null
    if (m.hovered && (projectTag || main)) {
      const tip = [agent.name, originTag, projectTag, main && agent.statusText ? `— ${agent.statusText}` : null].filter(Boolean).join(' ')
      ctx.onHoverTooltip({ text: tip, x: wx, y: wy - charH - 8 * PX_SCALE })
    }

    // Body bob / sway animations
    const phase = (agent.id.charCodeAt(0) * 0.37) % 3
    const t = elapsedSec + phase
    m.spriteStack.position.set(0, 0)
    m.spriteStack.rotation = 0
    if (move) {
      if (agent.state === 'idle' || agent.state === 'coffee-break') {
        const dur = agent.state === 'coffee-break' ? 3.5 : 3
        m.spriteStack.y = -(0.5 - 0.5 * Math.cos((t / dur) * Math.PI * 2)) * PX_SCALE
      } else if (agent.state === 'working') {
        m.spriteStack.x = Math.sin((t / 0.12) * Math.PI) * 0.5 * PX_SCALE
      } else if (agent.state === 'walking-to-manager' || agent.state === 'walking-to-desk') {
        const p = (t % 0.6) / 0.6
        m.spriteStack.y = -Math.abs(Math.sin(p * Math.PI * 2)) * 2 * PX_SCALE
        m.spriteStack.rotation = Math.sin(p * Math.PI * 2) * ((1.5 * Math.PI) / 180)
      } else if (agent.state === 'talking-to-manager') {
        m.spriteStack.y = -(0.5 - 0.5 * Math.cos((t / 0.6) * Math.PI)) * PX_SCALE
      }
    }

    // Filters on bodyGroup for mainState / scene / new-hire / hover (reused, never recreated per frame)
    const mainState = main ? agent.mainState : undefined
    const scene = agent.state !== 'completed' ? agent.scene : undefined
    const redOn = scene?.kind === 'red' && (!move || (elapsedSec % 0.5) < 0.25)

    let stateFilterKey = 'none'
    if (mainState === 'compacting') {
      stateFilterKey = 'compacting'
    } else if (redOn) {
      stateFilterKey = 'scene-red'
    } else if (mainState === 'needs-you') {
      stateFilterKey = 'needs-you'
    } else if (mainState === 'error') {
      stateFilterKey = 'error'
    } else if (scene?.kind === 'shipped' || scene?.kind === 'pushed') {
      stateFilterKey = 'scene-green'
    } else if (agent.state === 'new-hire') {
      stateFilterKey = 'new-hire'
    }

    const filterKey = `${stateFilterKey}:${m.hovered ? '1' : '0'}`
    if (filterKey !== m.lastFilterKey) {
      m.lastFilterKey = filterKey
      const filters: Array<ColorMatrixFilter | GlowFilter> = []
      if (stateFilterKey === 'compacting') {
        m.colorFilter.reset()
        m.colorFilter.saturate(-0.6, true)
        m.colorFilter.brightness(0.85, true)
        filters.push(m.colorFilter)
      } else if (stateFilterKey === 'scene-red') {
        m.glowFilter.color = 0xff3b30
        m.glowFilter.outerStrength = 3
        m.colorFilter.reset()
        m.colorFilter.brightness(1.2, false)
        m.colorFilter.hue(-30, true)
        filters.push(m.colorFilter, m.glowFilter)
      } else if (stateFilterKey !== 'none') {
        m.glowFilter.color = stateFilterKey === 'needs-you' ? 0xffb020
          : stateFilterKey === 'error' ? 0xff5f57
          : stateFilterKey === 'scene-green' ? 0x4ade80
          : 0xffd700
        m.glowFilter.outerStrength = 2.8
        filters.push(m.glowFilter)
      }
      if (m.hovered) {
        filters.push(this.hoverGlow)
      }
      m.bodyGroup.filters = filters.length > 0 ? filters : null
    }

    if (stateFilterKey === 'new-hire') {
      const pulse = move ? 0.5 - 0.5 * Math.cos((elapsedSec / 0.8) * Math.PI) : 0.5
      m.glowFilter.outerStrength = 1.5 + pulse * 2.5
    }

    // Seasonal hat / mask
    const facingAway = art.from.startsWith('rear')
    const santa = season === 'christmas' && wearsOverlayHat(standingSrc)
    const spooky: HalloweenPiece | null = season === 'halloween' ? halloweenPiece(standingSrc) : null
    const piece: HalloweenPiece | null = santa
      ? SANTA_HAT
      : spooky && !(spooky.kind === 'mask' && facingAway) ? spooky : null

    const head = piece ? getHeadAnchor(spriteSrc) : null
    const facingRight = art.from.endsWith('right')
    const key = spriteKey(standingSrc)
    const onEyes = piece?.kind === 'mask' ? maskOnEyes(piece, EYES[key], facingRight) : null
    const hatKind = piece ? hatKindOf(piece) : null
    const onHead = head && piece?.kind === 'hat' ? hatOnHead(head, piece, hatKind ? HAT_FIT[hatKind][key] : undefined) : null

    if (piece && (onEyes || onHead || (head && piece.kind === 'mask'))) {
      if (m.lastHatUrl !== piece.src) {
        m.lastHatUrl = piece.src
        void loadTexture(piece.src, true).then(tex => {
          if (!tex || m.wrapper.destroyed || m.lastHatUrl !== piece.src) return
          m.hatSprite.texture = tex
        })
      }
      if (m.hatSprite.texture?.source) {
        const tex = m.hatSprite.texture
        const ratio = tex.height / Math.max(1, tex.width)
        if (onEyes) {
          const w = onEyes.width * charW
          m.hatSprite.anchor.set(0.5, 0.5)
          m.hatSprite.width = w
          m.hatSprite.height = w * ratio
          m.hatSprite.scale.x = (facingRight ? -1 : 1) * Math.abs(m.hatSprite.scale.x)
          m.hatSprite.rotation = (onEyes.rot * Math.PI) / 180
          m.hatSprite.position.set(
            (onEyes.left - 0.5) * charW + (onEyes.shiftX * w) / 100,
            (onEyes.top - 1) * charH + (onEyes.shiftY * m.hatSprite.height) / 100,
          )
        } else if (onHead) {
          const w = onHead.width * charW
          const mirror = hatMirrored(piece, facingRight, facingAway)
          m.hatSprite.anchor.set(0.5, 1)
          m.hatSprite.width = w
          m.hatSprite.height = w * ratio
          m.hatSprite.scale.x = (mirror ? -1 : 1) * Math.abs(m.hatSprite.scale.x)
          m.hatSprite.rotation = (onHead.rot * Math.PI) / 180
          m.hatSprite.position.set(
            (onHead.left - 0.5) * charW + w / 2,
            -onHead.bottom * charH,
          )
        } else if (head) {
          const w = head.width * piece.scale * charW
          m.hatSprite.anchor.set(0.5, 0)
          m.hatSprite.width = w
          m.hatSprite.height = w * ratio
          m.hatSprite.scale.x = (facingRight ? -1 : 1) * Math.abs(m.hatSprite.scale.x)
          m.hatSprite.rotation = 0
          m.hatSprite.position.set(
            (head.x - 0.5) * charW,
            (head.top + piece.offset - 1) * charH,
          )
        }
        m.hatSprite.visible = true
      } else {
        m.hatSprite.visible = false
      }
    } else {
      m.hatSprite.visible = false
    }

    // Incident prop
    const propUrl = ctx.variant === 'incident' ? incidentPropFor(agent.role) : null
    if (propUrl) {
      if (m.lastPropUrl !== propUrl) {
        m.lastPropUrl = propUrl
        void loadTexture(propUrl, true).then(tex => {
          if (!tex || m.wrapper.destroyed || m.lastPropUrl !== propUrl) return
          m.propSprite.texture = tex
        })
      }
      if (m.propSprite.texture?.source) {
        const w = 0.58 * charW
        const tex = m.propSprite.texture
        m.propSprite.anchor.set(0, 1)
        m.propSprite.width = w
        m.propSprite.height = w * (tex.height / Math.max(1, tex.width))
        m.propSprite.scale.x = (facingRight ? -1 : 1) * Math.abs(m.propSprite.scale.x)
        m.propSprite.position.set(
          (facingRight ? -0.1 + 0.58 : 0.52) * charW - 0.5 * charW,
          -0.26 * charH,
        )
        m.propSprite.visible = true
      } else {
        m.propSprite.visible = false
      }
    } else {
      m.propSprite.visible = false
    }

    // Effect bubble / badge
    const needsYou = mainState === 'needs-you' ? agent.needsYou : undefined
    const hardNeedsYou = isHardNeedsYou(needsYou)
    const heard = agent.callout?.kind === 'heard' && !needsYou && mainState !== 'error'
    const meta = ctx.meta[agent.id]
    const idleDurationMs = agent.state === 'idle' && meta?.idleSince ? now - meta.idleSince : 0

    let effectSrc: string | null = null
    let badge: { text: string; cls: string } | null = null
    if (heard) badge = { text: agent.callout!.text, cls: 'heard' }
    else if (ctx.typingAgents.has(agent.id)) effectSrc = '/sprites/effects/typing.png'
    else if (needsYou) badge = { text: needsYouBadge(needsYou.kind), cls: hardNeedsYou ? 'needs-you' : 'soft' }
    else if (mainState === 'error') badge = { text: '⚠', cls: 'error' }
    else if (scene) effectSrc = SCENE_SPRITES[scene.kind]
    else if (mainState === 'compacting') effectSrc = null
    else if (mainState === 'waiting') effectSrc = '/sprites/effects/glass-water.png'
    else if (mainState === 'working' && agent.state === 'working') effectSrc = '/sprites/effects/typing.png'
    else effectSrc = getEffect(agent.state, idleDurationMs, agent.statusText, agent.id, agent.task, agent.role, agent.lastFailed, agent.effectKind)

    const baseEffectY = -charH - 2 * PX_SCALE
    let bobY = 0
    if (move) {
      const bobDur = scene?.kind === 'shipping' ? 0.8 : 1.8
      bobY = -(0.5 - 0.5 * Math.cos((elapsedSec / bobDur) * Math.PI * 2)) * 3 * PX_SCALE
    }
    m.effectContainer.position.set(0, baseEffectY + bobY)
    m.effectContainer.rotation = 0
    m.effectContainer.alpha = 1

    if (effectSrc) {
      m.effectText.visible = false
      if (m.lastEffectUrl !== effectSrc) {
        m.lastEffectUrl = effectSrc
        const targetH = 24 * PX_SCALE
        void loadTexture(effectSrc, true).then(tex => {
          if (!tex || m.wrapper.destroyed || m.lastEffectUrl !== effectSrc) return
          m.effectSprite.texture = tex
          m.effectSprite.height = targetH
          m.effectSprite.width = targetH * (tex.width / Math.max(1, tex.height))
          m.effectSprite.visible = true
        })
      } else if (m.effectSprite.texture?.source) {
        m.effectSprite.visible = true
      }
    } else if (badge) {
      m.effectSprite.visible = false
      m.effectText.text = badge.text
      m.effectText.style.fill = badge.cls === 'error' ? 0xff5f57 : badge.cls === 'heard' ? 0xffd84a : 0xffffff
      m.effectText.visible = true
      if (badge.cls === 'soft') m.effectContainer.alpha = 0.85
      if (badge.cls === 'needs-you' && move) {
        const w = 0.5 - 0.5 * Math.cos((elapsedSec / 0.7) * Math.PI)
        m.effectContainer.rotation = ((-12 + w * 26) * Math.PI) / 180
        m.effectContainer.y = baseEffectY - w * 3 * PX_SCALE
      }
    } else {
      m.effectSprite.visible = false
      m.effectText.visible = false
    }
    // The boss's scene action icon replaces his regular effect bubble.
    m.effectContainer.visible = !(agent.id === BOSS_ID && !!ctx.bossEffect && ctx.officeInView)
    const effectFilterActive = m.effectContainer.visible && (m.effectSprite.visible || m.effectText.visible)
    if (effectFilterActive !== m.effectFilterActive) {
      m.effectFilterActive = effectFilterActive
      m.effectContainer.filters = effectFilterActive ? [this.effectGlow] : []
    }

    // Compacting broom
    if (mainState === 'compacting') {
      m.wipeText.visible = true
      const p = move ? 0.5 - 0.5 * Math.cos((elapsedSec / 1.1) * Math.PI) : 0.5
      m.wipeText.position.set((-24 + p * 46) * PX_SCALE, -8 * PX_SCALE)
      m.wipeText.rotation = ((-20 + p * 40) * Math.PI) / 180
    } else {
      m.wipeText.visible = false
    }

    // Unread badge
    const unread = agent.unread ?? 0
    if (unread > 0) {
      m.unreadContainer.visible = true
      m.unreadContainer.position.set(charW / 2 + 2 * PX_SCALE, -charH + 2 * PX_SCALE)
      if (unread !== m.lastUnread) {
        m.lastUnread = unread
        m.unreadText.text = `✉ ${unread > 9 ? '9+' : unread}`
        const pw = Math.max(20 * PX_SCALE, m.unreadText.width + 10 * PX_SCALE)
        const ph = 16 * PX_SCALE
        m.unreadBg.clear()
        m.unreadBg.roundRect(-pw / 2, -ph / 2, pw, ph, 8 * PX_SCALE).fill(0xe53935)
      }
    } else {
      m.unreadContainer.visible = false
      m.lastUnread = 0
    }

    // Bottom tag
    const stateLabel = needsYou
      ? `${needsYouShort(needsYou.kind)}${originTag ? ` · ${originTag}` : ''}${projectTag ? ` · ${projectTag}` : ''}`
      : mainState === 'error' ? `${tr('ui.character.apiError')}${originTag ? ` · ${originTag}` : ''}${projectTag ? ` · ${projectTag}` : ''}` : null
    const tagStr = stateLabel
      ?? (scene?.kind === 'shipping' ? (scene.label ?? tr('ui.character.shipping')) : null)
      ?? (originTag || projectTag ? `${originTag ? `${originTag} ` : ''}${projectTag ?? ''}`.trim() : null)
      ?? (agent.state === 'waiting' ? tr('ui.character.waitingForDesk') : null)

    if (tagStr) {
      m.tagContainer.visible = true
      m.tagContainer.position.set(0, -2 * PX_SCALE)
      const tagKind = stateLabel
        ? (mainState === 'error' ? 'err' : hardNeedsYou ? 'hard' : 'soft')
        : scene?.kind === 'shipping' ? 'ship'
        : agent.state === 'waiting' ? 'wait' : 'proj'
      const tagKey = `${tagKind}:${tagStr}`
      if (tagKey !== m.lastTagKey) {
        m.lastTagKey = tagKey
        m.tagText.text = tagStr
        m.tagText.style.fill = tagKind === 'hard' ? 0x1a1208
          : tagKind === 'err' ? 0xffffff
          : tagKind === 'soft' || tagKind === 'wait' ? 0xffd166
          : 0xc9b48a
        m.tagText.style.fontWeight = tagKind === 'hard' || tagKind === 'err' ? 'bold' : 'normal'
      }
      m.tagBg.clear()
      const tw = m.tagText.width + 8 * PX_SCALE
      const th = 11 * PX_SCALE
      const bgCol = tagKind === 'hard'
        ? (move && (elapsedSec % 1) < 0.5 ? 0xffb020 : 0xffd166)
        : tagKind === 'err' ? 0xc81e1e : 0x0a0806
      const bgAlpha = tagKind === 'hard' || tagKind === 'err' ? 0.92 : 0.75
      m.tagBg.roundRect(-tw / 2, 0, tw, th, 2 * PX_SCALE).fill({ color: bgCol, alpha: bgAlpha })
    } else {
      m.tagContainer.visible = false
    }

    // Speech bubble
    if (speaking && rawBubble) {
      m.bubbleContainer.visible = true
      m.bubbleContainer.position.set(0, -charH - 4 * PX_SCALE)
      const ageSec = (now - m.bubbleStartMs) / 1000
      const pop = move && ageSec < 0.2 ? ageSec / 0.2 : 1
      m.bubbleContainer.scale.set(pop)
      const isManager = agent.role === BOSS_ROLE
      m.bubbleText.text = rawBubble
      m.bubbleText.style.fill = isManager ? 0xc8b8ff : 0xeeeeee
      m.bubbleText.position.set(0, -3 * PX_SCALE)
      const bw = Math.max(24 * PX_SCALE, m.bubbleText.width + 12 * PX_SCALE)
      const bh = m.bubbleText.height + 6 * PX_SCALE
      const bg = isManager ? 0x1a1520 : 0x1a1a10
      const border = isManager ? 0x5a4a80 : 0x4a4a30
      m.bubbleBg.clear()
      m.bubbleBg.roundRect(-bw / 2, -bh, bw, bh, 4 * PX_SCALE)
        .fill(bg)
        .stroke({ color: border, width: PX_SCALE })
      // Tail triangle
      m.bubbleBg.poly([
        -4 * PX_SCALE, 0,
        4 * PX_SCALE, 0,
        0, 4 * PX_SCALE,
      ]).fill(bg).stroke({ color: border, width: PX_SCALE })
    } else {
      m.bubbleContainer.visible = false
    }
  }
}
