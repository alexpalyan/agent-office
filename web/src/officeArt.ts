/** Character, room and ambient chatter helpers for the default office. */

import { seasonalUrl } from './season'
import { getVariant, pickIncidentLine, type IncidentLineKind } from './incident'
import { list } from './i18n'

/** Resolve the current default character sprite and its seasonal variant. */
export function getSpritePath(_agentId: string, _role: string, base: string, direction: string): string {
  return seasonalUrl(`/sprites/characters/${base}-${direction}.png`)
}

/** The main office's day or night background. */
export function getRoomImage(phase: 'day' | 'night'): string {
  return `/rooms/interior/office-${phase}.png`
}

function pick<T>(items: T[]): T {
  return items[Math.floor(Math.random() * items.length)]
}

function ambientLines(kind: IncidentLineKind): string[] {
  switch (kind) {
    case 'spawn': return list('chatter.default.spawn')
    case 'work': return list('chatter.default.work')
    case 'done': return list('chatter.default.done')
    case 'coffee': return list('chatter.default.coffee')
    case 'water': return list('chatter.default.water')
    default: return []
  }
}

function variantLine(kind: IncidentLineKind): string | null {
  return getVariant() === 'incident' ? pickIncidentLine(kind) : null
}

export function ambientSpawn(): string { return variantLine('spawn') ?? pick(ambientLines('spawn')) }
export function ambientWork(): string { return variantLine('work') ?? pick(ambientLines('work')) }
export function ambientDone(): string { return variantLine('done') ?? pick(ambientLines('done')) }
export function ambientCoffee(): string { return variantLine('coffee') ?? pick(ambientLines('coffee')) }
export function ambientWater(): string { return variantLine('water') ?? pick(ambientLines('water')) }

