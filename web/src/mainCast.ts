/**
 * mainCast.ts - which character a session's own agent is drawn as, by tool and model.
 *
 * Every session's main agent has the role `assistant` (CLAUDE_ROLE), and that
 * role alone always mapped to `Claude-1`, so a Claude, a Codex and an
 * Antigravity session looked like three copies of one person. Here the tool
 * (from the session id: `codex:…`, `antigravity:…`, else Claude Code) and the
 * model (`session.model`, e.g. `gpt-6-luna`, `gemini-4-hydrogen-medium`) pick
 * the sprite instead: a cheap model dresses simply, a costly one dresses up.
 *
 * Sprites are optional: a rule's sprite is used only once its front-right
 * pose is known to exist (the same runtime probe walk.ts uses), so a sprite
 * that has not been drawn yet falls back to the role's usual character.
 * Antigravity reports its model only on SessionStart, so a model switch
 * mid-session keeps the earlier face.
 */

import { useSyncExternalStore } from 'react'
import { probeImage, subscribeIncidentAssets } from './incidentAssets'
import { rawSessionId } from './tools'

export type MainTool = 'claude' | 'codex' | 'antigravity' | 'gemini'

export interface MainCastRule {
  tool: MainTool
  /** Matched against the model id; no pattern = the tool's fallback */
  model?: RegExp
  sprite: string
}

// Why this order: the first match wins, so model rules come before each tool's fallback.
// Status follows the price per token (owner's research, 2026-11-24): hydrogen < neon < carbon = argon.
export const MAIN_CAST_RULES: readonly MainCastRule[] = [
  { tool: 'codex', model: /astra/i, sprite: 'codex-astra-1' },
  { tool: 'codex', model: /luna/i, sprite: 'codex-luna-1' },
  { tool: 'codex', sprite: 'codex-luna-1' },
  { tool: 'antigravity', model: /argon/i, sprite: 'agy-argon-1' },
  { tool: 'antigravity', model: /carbon/i, sprite: 'agy-carbon-1' },
  { tool: 'antigravity', model: /neon/i, sprite: 'agy-neon-1' },
  { tool: 'antigravity', model: /hydrogen/i, sprite: 'agy-hydrogen-1' },
  { tool: 'antigravity', sprite: 'agy-hydrogen-1' },
  { tool: 'gemini', model: /argon/i, sprite: 'agy-argon-1' },
  { tool: 'gemini', model: /carbon/i, sprite: 'agy-carbon-1' },
  { tool: 'gemini', model: /neon/i, sprite: 'agy-neon-1' },
  { tool: 'gemini', model: /hydrogen/i, sprite: 'agy-hydrogen-1' },
  { tool: 'gemini', sprite: 'agy-hydrogen-1' },
  // Claude Code keeps the role's own character (Claude-1) until it has rules of its own
]

const SPRITE_DIR = '/sprites/characters'

/** The tool a session belongs to, read from its id. */
export function toolOfSession(sessionId: string | undefined): MainTool | null {
  const rawId = rawSessionId(sessionId)
  if (!rawId) return null
  if (rawId.startsWith('codex:')) return 'codex'
  if (rawId.startsWith('antigravity:')) return 'antigravity'
  if (rawId.startsWith('gemini:')) return 'gemini'
  if (/^[A-Za-z]+:/.test(rawId)) return null // another tool (kimi:, ...): no rules yet
  return 'claude'
}

/** The sprite a rule picks for this session and model, whether or not it is drawn yet. */
export function ruleSprite(sessionId: string | undefined, model: string | undefined, rules: readonly MainCastRule[] = MAIN_CAST_RULES): string | null {
  const tool = toolOfSession(sessionId)
  if (!tool) return null
  for (const r of rules) {
    if (r.tool !== tool) continue
    if (!r.model || (model && r.model.test(model))) return r.sprite
  }
  return null
}

const found = new Map<string, boolean>()
let version = 0
const listeners = new Set<() => void>()

/**
 * The sprite base for a session's main agent, or null to keep the role's
 * usual character. Starts the existence probe the first time a sprite is asked for.
 */
export function mainSpriteBase(sessionId: string | undefined, model: string | undefined): string | null {
  const sprite = ruleSprite(sessionId, model)
  if (!sprite) return null
  const url = `${SPRITE_DIR}/${sprite}-front-right.png`
  if (!found.has(url)) {
    found.set(url, false) // Why: one probe per sprite however often it renders
    void probeImage(url).then(ok => { found.set(url, ok); version++; listeners.forEach(l => l()) })
  }
  return found.get(url) ? sprite : null
}

function subscribe(fn: () => void) {
  listeners.add(fn)
  const off = subscribeIncidentAssets(fn)
  return () => { listeners.delete(fn); off() }
}

/** Changes when a cast sprite turns out to exist, so characters and avatars re-render. */
export function useMainCast(): number {
  return useSyncExternalStore(subscribe, () => version, () => version)
}

/** Test hook: pretend a probe already answered. */
export function _setMainCastSpriteForTests(sprite: string, ok: boolean) {
  found.set(`${SPRITE_DIR}/${sprite}-front-right.png`, ok)
}
