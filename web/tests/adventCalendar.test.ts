import { describe, expect, it } from 'vitest'
import { adventCalendarState } from '../src/adventCalendar'

const on = (m: number, d: number, y = 2026) => new Date(y, m - 1, d)

describe('adventCalendarState', () => {
  it('shows the preview when Christmas is selected, even outside December', () => {
    expect(adventCalendarState(on(7, 15), '?season=christmas&advent=2026-12-03', 'christmas'))
      .toEqual({ kind: 'advent', day: 3, sleeps: 22 })
  })

  it('hides the calendar in Off and manually selected quarter modes', () => {
    expect(adventCalendarState(on(12, 3), '?season=none&advent=2026-12-03', null)).toBeNull()
    expect(adventCalendarState(on(12, 3), '?season=winter&advent=2026-12-03', null)).toBeNull()
  })

  it('does not show a calendar after the Christmas season ends', () => {
    expect(adventCalendarState(on(1, 7), '?advent=2027-01-07', 'christmas')).toBeNull()
  })
})
