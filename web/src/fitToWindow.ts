/**
 * fitToWindow.ts — scale the fixed-size office (.app-wrapper, 1056 x 682)
 * to fill the browser window, keeping its proportions.
 *
 * Local patch. The office is laid out in fixed pixels for the desktop app's
 * window, so in a big browser window it sits small in the middle. This sets
 * `data-fit` on <html> and the scale in `--fit-zoom`; office.css centres the
 * wrapper and applies the scale with CSS `zoom` (not transform: scale), so
 * layout, hit-testing and pointer coordinates stay consistent.
 *
 * Only the main office page is affected: the CSS rules match .app-wrapper,
 * which the phone and watch-only pages do not render. `?fit=0` turns it off.
 */

/** The wrapper's size plus its 1px border on each side. */
const BASE_W = 1056 + 2
const BASE_H = 682 + 2
/** A little breathing room around the window chrome, as a fraction. */
const MARGIN = 0.98

export function startFitToWindow(win: Window = window): void {
  const params = new URLSearchParams(win.location.search)
  if (params.get('fit') === '0') return
  const root = win.document.documentElement
  let frame = 0
  const apply = () => {
    frame = 0
    const scale = Math.min(win.innerWidth / BASE_W, win.innerHeight / BASE_H) * MARGIN
    root.style.setProperty('--fit-zoom', String(Math.max(0.5, Math.round(scale * 1000) / 1000)))
  }
  root.setAttribute('data-fit', '')
  apply()
  win.addEventListener('resize', () => {
    if (!frame) frame = win.requestAnimationFrame(apply)
  })
}
