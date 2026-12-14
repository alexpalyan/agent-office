import { SPOT_DESK } from './screens'

/** Desk sprites enabled for hiring while hire options are available. */
export function getHireEnabledDeskIds(available: boolean): ReadonlySet<string> {
  return new Set(available ? Object.values(SPOT_DESK) : [])
}

/** Currently clickable desks, recalculated from live occupied spots each render. */
export function currentlyHireableDeskIds(
  enabledDeskIds: ReadonlySet<string>,
  occupiedSpotIds: ReadonlySet<string>,
): ReadonlySet<string> {
  return new Set(Object.entries(SPOT_DESK)
    .filter(([spot, desk]) => enabledDeskIds.has(desk) && !occupiedSpotIds.has(spot))
    .map(([, desk]) => desk))
}
