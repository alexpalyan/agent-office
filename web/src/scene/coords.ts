/**
 * coords.ts — World coordinate system (1508 x 1126 px, the room art's native
 * pixel size) and conversions from room percentages and desktop CSS pixels.
 */

export const WORLD_W = 1508
export const WORLD_H = 1126
/** Desktop .room-container width in CSS pixels (1056 - 300). */
export const DESKTOP_W = 756
/** Multiplier from desktop CSS pixels to world pixels (~1.9947). */
export const PX_SCALE = WORLD_W / DESKTOP_W

export function pctToWorldX(xPct: number): number {
  return (xPct / 100) * WORLD_W
}

export function pctToWorldY(yPct: number): number {
  return (yPct / 100) * WORLD_H
}

export function pctToWorld(xPct: number, yPct: number): { x: number; y: number } {
  return { x: pctToWorldX(xPct), y: pctToWorldY(yPct) }
}

/** Whether the user prefers reduced motion (evaluated dynamically). */
export function prefersReducedMotion(): boolean {
  return typeof window !== 'undefined' && !!window.matchMedia?.('(prefers-reduced-motion: reduce)').matches
}
