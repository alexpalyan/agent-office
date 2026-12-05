/**
 * advent.ts - date rules and accessible copy for the Christmas/New Year countdown.
 *
 * This module holds date logic only. Interactive countdown views can reuse it
 * without tying the dates to a particular room decoration or screen position.
 */

import { t } from './i18n'

export type AdventState =
  /** 1-24 December: doors 1..`day` are open, `sleeps` nights until Christmas Day */
  | { kind: 'advent'; day: number; sleeps: number }
  /** 25 December: every door open */
  | { kind: 'christmas' }
  /** 26-31 December: `days` until 1 January of `year` */
  | { kind: 'new-year-countdown'; days: number; year: number }
  /** 1-6 January: the New Year has arrived */
  | { kind: 'new-year'; year: number }

/** Numbered days in the Advent countdown, one a day through Christmas Eve. */
export const ADVENT_DOORS = 24

/**
 * The seasonal countdown state for local date `now`, or null outside
 * 1 December to 6 January.
 * @param now the local date (only its year, month and day are read)
 */
export function adventFor(now: Date): AdventState | null {
  const month = now.getMonth() // 0 = January
  const day = now.getDate()
  if (month === 11 && day <= ADVENT_DOORS) return { kind: 'advent', day, sleeps: 25 - day }
  if (month === 11 && day === 25) return { kind: 'christmas' }
  if (month === 11) return { kind: 'new-year-countdown', days: 32 - day, year: now.getFullYear() + 1 }
  // Why 6: Twelfth Night, the same end as season.ts
  if (month === 0 && day <= 6) return { kind: 'new-year', year: now.getFullYear() }
  return null
}

/**
 * The date used by a countdown view: `?advent=YYYY-MM-DD` overrides `now` for
 * previews and screenshots.
 */
export function adventDate(now: Date, search: string): Date {
  const m = /^(\d{4})-(\d{2})-(\d{2})$/.exec(new URLSearchParams(search).get('advent') ?? '')
  return m ? new Date(Number(m[1]), Number(m[2]) - 1, Number(m[3])) : now
}

/** Localized accessible label for a countdown state. */
export function adventLabel(s: AdventState): string {
  switch (s.kind) {
    case 'advent': return t('ui.advent.sleeps', { count: s.sleeps })
    case 'christmas': return t('ui.advent.christmas')
    case 'new-year-countdown': return t('ui.advent.daysTill', { count: s.days, year: s.year })
    case 'new-year': return t('ui.advent.newYear', { year: s.year })
  }
}
