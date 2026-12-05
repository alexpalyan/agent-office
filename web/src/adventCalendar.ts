import { adventDate, adventFor, type AdventState } from './advent'
import { currentSeason } from './season'
import type { Holiday } from './seasonNames'

/** Calendar state shared by the wall rendering and poster interaction. */
export function adventCalendarState(
  now: Date,
  search: string,
  season: Holiday | null = currentSeason(),
): AdventState | null {
  if (season !== 'christmas') return null
  return adventFor(adventDate(now, search))
}
