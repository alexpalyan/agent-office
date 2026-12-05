/**
 * FxLayer — top-level full-room visual overlays:
 *   - Incident red room tint & alarm burst.
 *   - Day/night phase overlay (.day-overlay).
 *   - Power flicker (.flickering).
 * Wall/counter incident props (days-since sign, beacon, TV, board, pizza) live in WallLayer.
 */

import { Container, Graphics } from 'pixi.js'
import { createIncidentState, shouldPlayAlarm, type IncidentState } from '../incident'
import type { DayPhase } from '../daylight'
import { WORLD_W, WORLD_H, prefersReducedMotion } from './coords'

const DAY_PHASE_TINT: Record<DayPhase, { color: number; alpha: number }> = {
  dawn: { color: 0xffb464, alpha: 0.06 },
  morning: { color: 0xffdc96, alpha: 0.02 },
  afternoon: { color: 0x000000, alpha: 0 },
  evening: { color: 0xff8c32, alpha: 0.06 },
  dusk: { color: 0xb4501e, alpha: 0.1 },
  night: { color: 0x00001e, alpha: 0.18 },
}

export interface FxState {
  officeInView: boolean
  incident: IncidentState
  phase: DayPhase
  flickering: boolean
}

export class FxLayer extends Container {
  private tintGfx: Graphics
  private alarmGfx: Graphics
  private dayOverlayGfx: Graphics
  private flickerGfx: Graphics

  private lastFlicker = false
  private flickerStartSec = -1
  private lastAlarmStartedAt: number | undefined = undefined
  private alarmStartSec = -1

  private state: FxState = {
    officeInView: true,
    incident: createIncidentState(),
    phase: 'afternoon',
    flickering: false,
  }

  constructor() {
    super()

    this.tintGfx = new Graphics()
    this.tintGfx.blendMode = 'multiply'

    this.alarmGfx = new Graphics()
    this.alarmGfx.blendMode = 'multiply'

    this.dayOverlayGfx = new Graphics()
    this.flickerGfx = new Graphics()
    this.flickerGfx.visible = false

    this.addChild(this.tintGfx, this.alarmGfx, this.dayOverlayGfx, this.flickerGfx)
  }

  update(next: FxState, elapsedSec: number): void {
    this.state = next

    if (next.flickering && !this.lastFlicker) {
      this.flickerStartSec = elapsedSec
    }
    this.lastFlicker = next.flickering

    const active = next.officeInView && next.incident.variant === 'incident'
    if (active && next.incident.startedAt && next.incident.startedAt !== this.lastAlarmStartedAt) {
      this.lastAlarmStartedAt = next.incident.startedAt
      if (shouldPlayAlarm(next.incident, Date.now())) {
        this.alarmStartSec = elapsedSec
      }
    }

    const dt = DAY_PHASE_TINT[next.phase]
    this.dayOverlayGfx.clear()
    if (dt.alpha > 0) {
      this.dayOverlayGfx.rect(0, 0, WORLD_W, WORLD_H).fill({ color: dt.color, alpha: dt.alpha })
    }
  }

  tick(elapsedSec: number): void {
    const move = !prefersReducedMotion()
    const active = this.state.officeInView && this.state.incident.variant === 'incident'

    if (active) {
      const tintAlpha = move ? 0.19 - 0.07 * Math.cos((elapsedSec / 0.83) * Math.PI) : 0.18
      this.tintGfx.clear()
      this.tintGfx.rect(0, 0, WORLD_W, WORLD_H).fill({ color: 0xc8102e, alpha: tintAlpha })

      const alarmAge = this.alarmStartSec >= 0 ? elapsedSec - this.alarmStartSec : -1
      this.alarmGfx.clear()
      if (move && alarmAge >= 0 && alarmAge < 1.8) {
        const p = (alarmAge % 0.6) / 0.6
        const a = Math.sin(p * Math.PI) * 0.6
        this.alarmGfx.rect(0, 0, WORLD_W, WORLD_H).fill({ color: 0x7a0012, alpha: a })
      }
      this.tintGfx.visible = true
      this.alarmGfx.visible = true
    } else {
      this.tintGfx.visible = false
      this.alarmGfx.visible = false
    }

    if (this.state.flickering && move && this.flickerStartSec >= 0) {
      const age = elapsedSec - this.flickerStartSec
      if (age >= 0 && age < 0.9) {
        const p = (age % 0.3) / 0.3
        const dark = p < 0.5 ? 0.8 * (p * 2) : 0.7 * (1 - (p - 0.5) * 2)
        this.flickerGfx.clear()
        this.flickerGfx.rect(0, 0, WORLD_W, WORLD_H).fill({ color: 0x000000, alpha: dark * 0.75 })
        this.flickerGfx.visible = true
      } else {
        this.flickerGfx.visible = false
      }
    } else {
      this.flickerGfx.visible = false
    }
  }
}
