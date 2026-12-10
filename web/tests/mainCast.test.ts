/** mainCast.ts - a session's own agent is drawn by its tool and model. */
import { describe, expect, it } from 'vitest'
import { _setMainCastSpriteForTests, mainSpriteBase, ruleSprite, toolOfSession } from '../src/mainCast'
import { rawSessionId } from '../src/tools'

describe('toolOfSession', () => {
  it('reads the tool from the session id', () => {
    expect(toolOfSession('codex:01a198df')).toBe('codex')
    expect(toolOfSession('antigravity:fb92cc5f')).toBe('antigravity')
    expect(toolOfSession('4a0e9041-7e5f-41a1-aa34-f4a5b59c85b5')).toBe('claude')
    expect(toolOfSession('gemini:abc')).toBe('gemini')
    expect(toolOfSession('work/codex:cx-1')).toBe('codex')
    expect(toolOfSession('work/antigravity:agy-1')).toBe('antigravity')
    expect(toolOfSession('work/gemini:gem-1')).toBe('gemini')
    expect(toolOfSession('work/4a0e9041-7e5f-41a1-aa34-f4a5b59c85b5')).toBe('claude')
    expect(rawSessionId('work/gemini:gem-1')).toBe('gemini:gem-1')
    expect(rawSessionId('codex:cx-1')).toBe('codex:cx-1')
    expect(toolOfSession('kimi:abc')).toBeNull()
    expect(toolOfSession(undefined)).toBeNull()
  })
})

describe('ruleSprite', () => {
  it('dresses each model by its price', () => {
    expect(ruleSprite('codex:a', 'gpt-6-luna')).toBe('codex-luna-1')
    expect(ruleSprite('codex:a', 'gpt-6-astra')).toBe('codex-astra-1')
    expect(ruleSprite('antigravity:a', 'gemini-4-hydrogen-medium')).toBe('agy-hydrogen-1')
    expect(ruleSprite('antigravity:a', 'gemini-4-neon')).toBe('agy-neon-1')
    expect(ruleSprite('antigravity:a', 'gemini-4-carbon-high')).toBe('agy-carbon-1')
    expect(ruleSprite('antigravity:a', 'Gemini-4-Argon')).toBe('agy-argon-1')
    expect(ruleSprite('gemini:a', 'gemini-4-hydrogen-medium')).toBe('agy-hydrogen-1')
    expect(ruleSprite('gemini:a', 'gemini-4-neon')).toBe('agy-neon-1')
    expect(ruleSprite('gemini:a', 'gemini-4-carbon-high')).toBe('agy-carbon-1')
    expect(ruleSprite('gemini:a', 'Gemini-4-Argon')).toBe('agy-argon-1')
  })

  it("falls back to the tool's everyday character for an unknown or missing model", () => {
    expect(ruleSprite('codex:a', 'gpt-5.3-codex')).toBe('codex-luna-1')
    expect(ruleSprite('codex:a', undefined)).toBe('codex-luna-1')
    expect(ruleSprite('antigravity:a', undefined)).toBe('agy-hydrogen-1')
    expect(ruleSprite('gemini:a', 'gemini-2.5-pro')).toBe('agy-hydrogen-1')
    expect(ruleSprite('gemini:a', undefined)).toBe('agy-hydrogen-1')
  })

  it('leaves Claude Code and other tools to their role', () => {
    expect(ruleSprite('4a0e9041-7e5f', 'claude-opus-5-5')).toBeNull()
    expect(ruleSprite('kimi:a', 'luna')).toBeNull()
  })
})

describe('mainSpriteBase', () => {
  it('uses a sprite only once it is known to exist', () => {
    _setMainCastSpriteForTests('agy-carbon-1', false)
    expect(mainSpriteBase('antigravity:a', 'gemini-4-carbon')).toBeNull()
    _setMainCastSpriteForTests('agy-carbon-1', true)
    expect(mainSpriteBase('antigravity:a', 'gemini-4-carbon')).toBe('agy-carbon-1')
  })

  it('is null for a session with no rule', () => {
    expect(mainSpriteBase('4a0e9041-7e5f', 'claude-opus-5-5')).toBeNull()
  })
})
