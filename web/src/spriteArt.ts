/**
 * spriteArt.ts - which drawn frames show a character facing a way, and
 * whether to mirror them.
 *
 * A sprite's -left / -right is the figure's own side (see SpriteFacing in
 * src/rooms.ts): front-left looks down-right on the screen, front-right
 * down-left, rear-left up-right, rear-right up-left. Not every set of frames
 * was drawn that way round: some characters' "front-left" walk cycle steps
 * down-left, some "rear-left" cycles step up-left (checked by eye on a page
 * where every character walks every way, 2026-11-25). For those,
 * src/spriteArt.json names the frames to draw instead and whether to flip
 * them. A mirrored image of a figure walking one way walks the other way, so
 * a wrong set is replaced by its right-hand twin flipped.
 *
 * Nobody has rear-right walk frames: walking up-left a figure shows its
 * rear-left cycle mirrored (it glided before), unless the table says
 * otherwise or there are no rear-left frames either (then it glides, as
 * before, on its rear-right standing sprite).
 */

import table from './spriteArt.json'

export type Facing = 'front-left' | 'front-right' | 'rear-left' | 'rear-right'

/** The frames to draw for a facing: drawn as `from`, flipped when `mirror` */
export interface Art {
  from: Facing
  mirror: boolean
}

type Table = Record<string, Partial<Record<Facing, Art>>>
const WALK = (table as { walk: Table }).walk
const STAND = (table as { stand: Table }).stand

/**
 * What to draw for a character facing `wanted`.
 * @param base the character's sprite base ("Claude-1", "employee-3", ...)
 * @param wanted the way it faces on the screen
 * @param walking whether it is stepping (its walk cycle shows)
 * @param hasWalkFrames whether a facing's walk frames exist for this character
 */
export function artFor(base: string, wanted: Facing, walking: boolean, hasWalkFrames: (from: Facing) => boolean): Art {
  const own = (walking ? WALK : STAND)[base]?.[wanted]
  if (own) return own
  if (walking && wanted === 'rear-right' && hasWalkFrames('rear-left')) return { from: 'rear-left', mirror: true }
  return { from: wanted, mirror: false }
}

/** Test hook: the table as loaded */
export const _tableForTests = { walk: WALK, stand: STAND }
