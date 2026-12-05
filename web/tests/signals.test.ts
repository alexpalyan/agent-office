/**
 * Signals — what a session's Bash commands meant (a deploy, a build, a test
 * run, a push) in the office (src/officeReducer.ts and src/signals.ts).
 */

import { describe, expect, it } from 'vitest'
import { reduceOffice, initialOfficeState, MAIN_ROOM, BOSS_ID, type OfficeEnv, type OfficeState, type OfficeEffect, type OfficeAction } from '../src/officeReducer'
import { mainId } from '../src/mainState'
import { createAgent } from '../src/agentManager'
import { SCENE_MS, signalFailureLabel } from '../src/signals'
import type { SignalEvent } from '../src/types'

const T0 = 2_000_000
const env = (now = T0): OfficeEnv => ({ now, live: true, computePath: () => [], random: () => 0.5 })

/** The boss at his desk and the Claude of session s1 (project api) */
function office(): OfficeState {
  const spot = MAIN_ROOM.agentSpots.find(s => s.id === 'spot-1')!
  const boss = createAgent({ id: BOSS_ID, name: 'Boss', role: 'boss', spot, hiredAt: T0 })
  const state = initialOfficeState([{ ...boss, state: 'working', position: { ...boss.deskPosition }, pathQueue: [] }], T0)
  return reduceOffice(state, { type: 'session_started', sessionId: 's1', project: 'api' }, env()).state
}

const sig = (kind: SignalEvent['kind'], extra: Partial<SignalEvent> = {}): SignalEvent =>
  ({ type: 'signal', kind, target: 'api', sessionId: 's1', project: 'api', ...extra })

function apply(state: OfficeState, actions: OfficeAction[], now = T0): { state: OfficeState; effects: OfficeEffect[] } {
  const effects: OfficeEffect[] = []
  for (const action of actions) {
    const r = reduceOffice(state, action, env(now))
    state = r.state
    effects.push(...r.effects)
  }
  return { state, effects }
}

const claude = (s: OfficeState) => s.agents.find(a => a.id === mainId('s1'))!
const lines = (effects: OfficeEffect[]) => effects.filter((e): e is Extract<OfficeEffect, { kind: 'msg' }> => e.kind === 'msg').map(e => ({ text: e.text, isSystem: e.isSystem }))
const sounds = (effects: OfficeEffect[]) => effects.filter((e): e is Extract<OfficeEffect, { kind: 'sfx' }> => e.kind === 'sfx').map(e => e.sfx)

describe('office: what a signal shows', () => {
  it('deploy_start puts a shipping rocket on the session\'s Claude for up to 10 minutes; deploy_success lands it with a cheer', () => {
    const start = apply(office(), [sig('deploy_start')])
    expect(claude(start.state).scene).toEqual({ kind: 'shipping', until: T0 + SCENE_MS.shipping, label: '🚀 shipping api' })
    expect(start.effects).toContainEqual({ kind: 'schedule', action: { type: 'scene_over', agentId: mainId('s1'), until: T0 + SCENE_MS.shipping }, delayMs: SCENE_MS.shipping })
    expect(lines(start.effects)).toEqual([])

    const landed = apply(start.state, [sig('deploy_success')], T0 + 40_000)
    expect(claude(landed.state).scene).toMatchObject({ kind: 'shipped', until: T0 + 40_000 + SCENE_MS.shipped })
    expect(lines(landed.effects)).toEqual([{ text: '🚀 api deployed', isSystem: true }])
    expect(sounds(landed.effects)).toEqual(['celebration'])
  })

  it('deploy_fail turns the rocket into a red flash and posts the error (incident mode opens the incident)', () => {
    const r = apply(office(), [sig('deploy_start'), sig('deploy_fail', { error: 'Error: Deployment failed: 503', exitCode: 1 })])
    expect(claude(r.state).scene?.kind).toBe('red')
    expect(lines(r.effects)).toEqual([{ text: '💥 api deploy failed — Error: Deployment failed: 503', isSystem: true }])
    expect(lines(apply(office(), [sig('deploy_fail', { exitCode: 2 })]).effects)).toEqual([{ text: '💥 api deploy failed — exit code 2', isSystem: true }])
  })

  it('an interrupted deploy just stops shipping', () => {
    const r = apply(office(), [sig('deploy_start'), sig('deploy_fail', { interrupted: true, error: 'Interrupted by user' })])
    expect(claude(r.state).scene).toBeUndefined()
    expect(lines(r.effects)).toEqual([{ text: '⏹ api deploy interrupted', isSystem: true }])
  })

  it('a failed test run flashes red with its count; the next green run says so once', () => {
    const red = apply(office(), [sig('test_start'), sig('test_failed', { detail: '3 failing', error: 'FAIL tests/a.test.ts' })])
    expect(claude(red.state).scene?.kind).toBe('red')
    expect(lines(red.effects)).toEqual([{ text: '❌ tests failed in api — 3 failing', isSystem: true }])
    expect(sounds(red.effects)).toEqual([])
    const green = apply(red.state, [sig('test_ok')])
    expect(lines(green.effects)).toEqual([{ text: '✅ tests green again in api', isSystem: true }])
    expect(lines(apply(green.state, [sig('test_ok')]).effects)).toEqual([])
    expect(apply(office(), [sig('build_ok')]).effects).toEqual([])
    const build = apply(office(), [sig('build_failed', { detail: '2 errors' }), sig('build_ok')])
    expect(lines(build.effects)).toEqual([
      { text: '❌ build failed in api — 2 errors', isSystem: true },
      { text: '✅ build green again in api', isSystem: true },
    ])
  })

  it('a push to main gets a small celebration (a line and a scene, no sound); any other push, nothing', () => {
    const main = apply(office(), [sig('push'), sig('push_done', { branch: 'main', toDefault: true })])
    expect(claude(main.state).scene?.kind).toBe('pushed')
    expect(lines(main.effects)).toEqual([{ text: '🎉 pushed to main · api', isSystem: true }])
    expect(sounds(main.effects)).toEqual([])
    const feature = apply(office(), [sig('push_done', { branch: 'feature/x', toDefault: false })])
    expect(claude(feature.state).scene).toBeUndefined()
    expect(feature.effects).toEqual([])
  })

  it('a worker that ran the command wears the scene itself', () => {
    const withWorker = apply(office(), [{ type: 'agent_spawned', sessionId: 's1', agent: { id: 'agent-w1', name: 'DevOps', role: 'devops-engineer', task: 'ship it', sessionId: 's1' } }]).state
    const r = apply(withWorker, [sig('deploy_start', { agentId: 'agent-w1', agentName: 'DevOps' })])
    expect(r.state.agents.find(a => a.id === 'agent-w1')?.scene?.kind).toBe('shipping')
    expect(claude(r.state).scene).toBeUndefined()
  })

  it('scene_over ends only the scene it was scheduled for', () => {
    const shipping = apply(office(), [sig('deploy_start')]).state
    const landed = apply(shipping, [sig('deploy_success')], T0 + 1_000).state
    expect(apply(landed, [{ type: 'scene_over', agentId: mainId('s1'), until: T0 + SCENE_MS.shipping }]).state).toBe(landed)
    const over = apply(landed, [{ type: 'scene_over', agentId: mainId('s1'), until: T0 + 1_000 + SCENE_MS.shipped }]).state
    expect(claude(over).scene).toBeUndefined()
  })

  it('an unknown kind or an ended session changes nothing', () => {
    const state = office()
    expect(apply(state, [sig('deploy_rolled_back' as SignalEvent['kind'])]).state).toBe(state)
    const ended = apply(state, [{ type: 'session_ended', sessionId: 's2' }]).state
    const r = apply(ended, [sig('deploy_start', { sessionId: 's2' })])
    expect(r.state.agents.some(a => a.id === mainId('s2'))).toBe(false)
  })

  it('names a failure the way the incident summary does', () => {
    expect(signalFailureLabel(sig('test_failed', { detail: '3 failing' }))).toBe('tests failed in api: 3 failing')
    expect(signalFailureLabel(sig('build_failed', { error: "error TS2322: Type 'string'" }))).toBe("build failed in api: error TS2322: Type 'string'")
    expect(signalFailureLabel(sig('deploy_fail', { target: undefined, error: 'Error: 503' }))).toBe('deploy of api failed: Error: 503')
    expect(signalFailureLabel(sig('deploy_success'))).toBeUndefined()
  })
})
