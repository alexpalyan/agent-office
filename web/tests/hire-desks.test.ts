import { describe, expect, it } from 'vitest'
import { currentlyHireableDeskIds, getHireEnabledDeskIds } from '../src/hireDesks'
import { SPOT_DESK } from '../src/screens'

describe('desk hiring availability', () => {
  it('activates a desk after its assigned agent leaves, even if it was occupied at the first click', () => {
    const enabledDeskIds = getHireEnabledDeskIds(true)
    const occupiedSpotId = 'spot-2'
    const deskId = SPOT_DESK[occupiedSpotId]

    expect(enabledDeskIds.has(deskId)).toBe(true)
    expect(currentlyHireableDeskIds(enabledDeskIds, new Set([occupiedSpotId])).has(deskId)).toBe(false)
    expect(currentlyHireableDeskIds(enabledDeskIds, new Set()).has(deskId)).toBe(true)
  })

  it('keeps every desk inactive while hiring is unavailable', () => {
    expect(getHireEnabledDeskIds(false).size).toBe(0)
  })
})
