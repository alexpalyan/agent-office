/**
 * src/inspector.ts — the inspector card's words and its fallback (no DOM:
 * AgentCard.tsx only draws these). The boss is named through BOSS_NAME, so
 * the tests pass with and without an office.config.json.
 */

import { describe, expect, it } from 'vitest'
import { officeHttpBase } from '../src/serverUrl'
import {
  inspectUrl, mainStateLabel, workerStateLabel, toolCountRows, recentHistory, atItFor, finishedStats, contextLabel,
  derivedNote, transcriptEmptyText, transcriptLine, fallbackInspection, inspectionFromServer, promptAndReply, historyMark, cardSide, HISTORY_SHOWN,
  type HistoryEntry, type Inspection,
} from '../src/inspector'
import { BOSS_NAME } from '../src/config'
import type { Agent } from '../src/types'

function agent(overrides: Partial<Agent> = {}): Agent {
  return {
    id: 'agent-toolu_1', name: 'Tester', type: 'subagent', role: 'test-engineer', state: 'working',
    position: { x: 10, y: 50 }, targetPosition: { x: 10, y: 50 }, deskPosition: { x: 10, y: 50 },
    room: 'main-office', assignedRoom: 'main-office', color: '#f39c12', emoji: '🧪', hiredAt: 1_000,
    task: 'Write tests', statusText: 'running: npm test', ...overrides,
  } as Agent
}

function inspection(overrides: Partial<Inspection> = {}): Inspection {
  return {
    id: 'agent-toolu_1', kind: 'worker', name: 'Tester', role: 'test-engineer', state: 'working',
    history: [], toolCounts: {}, stats: { spawnedAt: 1_000, parent: null, unread: 0 },
    transcriptAvailable: false, transcriptReason: 'no transcript path yet', ...overrides,
  }
}

describe('where the card fetches from', () => {
  it('GET /agents/:id on the office server, the id URL-encoded', () => {
    expect(inspectUrl('main-a b/c', 'http://localhost:4000')).toBe('http://localhost:4000/agents/main%3Aa%20b%2Fc')
    expect(inspectUrl('main-work/codex:s1', 'http://localhost:4000')).toBe('http://localhost:4000/agents/main%3Awork%2Fcodex%3As1')
    expect(inspectUrl('main-codex:s1', 'http://localhost:4000')).toBe('http://localhost:4000/agents/main%3Acodex%3As1')
    // No window (Node): src/serverUrl.ts falls back to the default server
    expect(inspectUrl('agent-1')).toBe(`${officeHttpBase()}/agents/agent-1`)
  })
})

describe('state labels', () => {
  it('a session Claude: working, waiting on N workers, idle, needs you with what it waits on, API error, compacting', () => {
    expect(mainStateLabel({ state: 'working' })).toBe('working')
    expect(mainStateLabel({ state: 'waiting', waitingOn: 2 })).toBe('waiting on 2 workers')
    expect(mainStateLabel({ state: 'waiting', waitingOn: 1 })).toBe('waiting on 1 worker')
    expect(mainStateLabel({ state: 'idle' })).toBe('idle')
    expect(mainStateLabel({ state: 'needs-you', needsYou: { kind: 'permission', toolName: 'Bash', summary: 'npm test' } })).toBe('needs you: Bash · npm test')
    expect(mainStateLabel({ state: 'error', error: { error: 'rate_limit', detail: 'slow down' } })).toBe('API error: rate_limit — slow down')
    expect(mainStateLabel({ state: 'compacting' })).toBe('compacting')
    expect(mainStateLabel(undefined)).toBe('not heard from yet')
  })

  it('a worker', () => {
    expect(workerStateLabel('new-hire')).toBe('arriving')
    expect(workerStateLabel('completed')).toBe('finished')
    expect(workerStateLabel('waiting')).toBe('waiting for a desk')
    expect(workerStateLabel('something-new')).toBe('something-new')
  })
})

describe('tools and history', () => {
  it('counts busiest first, then by name', () => {
    expect(toolCountRows({ Read: 2, Bash: 5, Edit: 2 })).toEqual([{ tool: 'Bash', n: 5 }, { tool: 'Edit', n: 2 }, { tool: 'Read', n: 2 }])
    expect(toolCountRows(undefined)).toEqual([])
  })

  it('the last ten, newest first', () => {
    const history: HistoryEntry[] = Array.from({ length: 14 }, (_, i) => ({ at: i, kind: 'tool', tool: 'Read', text: `r${i}` }))
    const recent = recentHistory(history)
    expect(recent).toHaveLength(HISTORY_SHOWN)
    expect(recent[0].text).toBe('r13')
    expect(recent.at(-1)!.text).toBe('r4')
    expect(historyMark('failed')).toBe('✗')
    expect(historyMark('completed')).toBe('✓')
  })
})

describe('how long, and the totals', () => {
  it('a working worker: since spawn; a finished one: its reported duration, else spawn to completion; a Claude: time in its state', () => {
    expect(atItFor(inspection(), 61_000)).toBe('1m00s')
    expect(atItFor(inspection({ stats: { spawnedAt: 1_000, completedAt: 31_000, parent: null, unread: 0 } }), 99_000)).toBe('30s')
    expect(atItFor(inspection({ stats: { spawnedAt: 1_000, durationMs: 192_000, parent: null, unread: 0 } }), 99_000)).toBe('3m12s')
    expect(atItFor(inspection({ kind: 'main', main: { state: 'working', since: 10_000 } }), 25_000)).toBe('15s')
  })

  it('finished stats and the note on what the office worked out itself', () => {
    const stats = { tokens: 20_676, durationMs: 61_000, toolUses: 3, model: 'claude-haiku-5-5', parent: null, unread: 0 }
    expect(finishedStats(stats)).toEqual(['21k tok', '1m01s', '3 tool uses', 'haiku-5-5'])
    expect(finishedStats({ parent: null, unread: 0 })).toEqual([])
    expect(derivedNote({ derived: ['tokens', 'durationMs', 'toolUses', 'model'] }))
      .toBe('worked out by the office: tokens from its transcript, duration from transcript timestamps, tool uses from its transcript, model from its transcript')
    expect(derivedNote({ derived: ['model'] })).toBe('worked out by the office: model from its transcript')
    expect(derivedNote({})).toBeNull()
  })
})

describe('the transcript section', () => {
  it('says why it is empty: prompts off, no path yet, file gone, nothing said', () => {
    expect(transcriptEmptyText({ transcriptAvailable: false, transcriptReason: 'prompts off' })).toBe('transcript hidden: prompts off')
    // The server answers a request without the UI token like this; the page has one once the snapshot arrives
    expect(transcriptEmptyText({ transcriptAvailable: false, transcriptReason: 'needs the office token' })).toBe('transcript appears once the office is connected')
    expect(transcriptEmptyText({ transcriptAvailable: false, transcriptReason: 'no transcript path yet' })).toBe('no transcript yet')
    expect(transcriptEmptyText({ transcriptAvailable: false, transcriptReason: 'transcript file not found' })).toBe('transcript file not found')
    expect(transcriptEmptyText({ transcriptAvailable: true, transcript: [] })).toBe('nothing said yet')
    expect(transcriptEmptyText({ transcriptAvailable: true, transcript: [{ at: 1, kind: 'said', text: 'hi' }] })).toBeNull()
  })

  it('a tool entry names the tool, the input and anything said alongside', () => {
    expect(transcriptLine({ at: 1, kind: 'tool', tool: 'Bash', tools: ['Bash'], input: 'ls /etc' })).toBe('Bash — ls /etc')
    expect(transcriptLine({ at: 1, kind: 'tool', tool: 'Read', tools: ['Read', 'Grep'], input: '/a.ts', text: 'checking' })).toBe('Read +1 — /a.ts  “checking”')
    expect(transcriptLine({ at: 1, kind: 'said', text: 'done' })).toBe('done')
    expect(transcriptLine({ at: 1, kind: 'thought', text: 'considering options' })).toBe('considering options')
  })

  it('maps Go transcript entries and tolerates the old companion shape', () => {
    const claude = agent({ id: 'main-s1', name: 'Claude', role: 'assistant', sessionId: 's1' })
    const sessions = [{ id: 's1', state: 'active' as const, main: { state: 'idle' as const } }]
    const fromGo = inspectionFromServer({
      id: 'main:s1', sessionId: 's1', main: { state: 'idle' },
      transcript: [
        { at: 100, kind: 'said', text: 'Checking the fixture' },
        { at: 200, kind: 'tool', tool: 'Bash', tools: ['Bash'], input: 'ls /tmp' },
        { at: 300, kind: 'thought', text: 'Inspect safely' },
      ],
    }, claude, sessions, 'summary')
    expect(fromGo.transcriptAvailable).toBe(true)
    expect(fromGo.transcript).toEqual([
      { at: 100, kind: 'said', text: 'Checking the fixture', tool: undefined, tools: undefined, input: undefined },
      { at: 200, kind: 'tool', text: undefined, tool: 'Bash', tools: ['Bash'], input: 'ls /tmp' },
      { at: 300, kind: 'thought', text: 'Inspect safely', tool: undefined, tools: undefined, input: undefined },
    ])

    const oldCompanion = inspectionFromServer({
      id: 'main:s1', sessionId: 's1', main: { state: 'idle' },
      transcript: [{ id: 'legacy-1', text: 'Legacy assistant text', tools: ['Bash'] }],
    }, claude, sessions, 'summary')
    expect(oldCompanion.transcript).toEqual([{ at: null, kind: 'said', text: 'Legacy assistant text', tool: undefined, tools: ['Bash'], input: undefined }])
    expect(transcriptLine(oldCompanion.transcript![0])).toBe('Legacy assistant text')

    const oldToolsOnly = inspectionFromServer({
      id: 'main:s1', sessionId: 's1', main: { state: 'idle' },
      transcript: [{ id: 'legacy-tool', tools: ['Bash'] }],
    }, claude, sessions, 'summary')
    expect(oldToolsOnly.transcript).toEqual([])
  })

  it('uses server transcript empty reasons and preserves an available empty transcript', () => {
    const claude = agent({ id: 'main-s1', name: 'Claude', role: 'assistant', sessionId: 's1' })
    const sessions = [{ id: 's1', state: 'active' as const, main: { state: 'idle' as const } }]
    const noToken = inspectionFromServer({
      id: 'main:s1', sessionId: 's1', main: { state: 'idle' }, transcriptReason: 'needs the office token',
    }, claude, sessions, 'summary')
    expect(transcriptEmptyText(noToken)).toBe('transcript appears once the office is connected')

    const notFound = inspectionFromServer({
      id: 'main:s1', sessionId: 's1', main: { state: 'idle' }, transcriptReason: 'transcript file not found',
    }, claude, sessions, 'summary')
    expect(transcriptEmptyText(notFound)).toBe('transcript file not found')

    const empty = inspectionFromServer({
      id: 'main:s1', sessionId: 's1', main: { state: 'idle' }, transcript: [],
    }, claude, sessions, 'summary')
    expect(empty.transcriptAvailable).toBe(true)
    expect(transcriptEmptyText(empty)).toBe('nothing said yet')
  })
})

describe('cardSide', () => {
  it('opens on the right when the character stands where the card would cover it', () => {
    expect(cardSide(25.8)).toBe('right')
    expect(cardSide(48.9)).toBe('left')
    expect(cardSide(undefined)).toBe('left')
    expect(cardSide(Number.NaN)).toBe('left')
  })
})

describe('fallbackInspection — what the office alone knows (?sim, a 404)', () => {
  it('a worker: its reducer fields, no history, no transcript', () => {
    const insp = fallbackInspection(agent({ unread: 2, sessionId: 's1', project: 'proj' }))
    expect(insp).toMatchObject({
      id: 'agent-toolu_1', kind: 'worker', name: 'Tester', role: 'test-engineer', task: 'Write tests', state: 'working',
      status: 'running: npm test', sessionId: 's1', project: 'proj', unread: 2, history: [], toolCounts: {},
      stats: { spawnedAt: 1_000, parent: null, unread: 2 }, transcriptAvailable: false,
    })
  })

  it('a session Claude: its main state and the session the socket knows (prompt text included)', () => {
    const claude = agent({ id: 'main-s1', name: 'Claude', role: 'assistant', sessionId: 's1', mainState: 'waiting', waitingOn: 1, model: 'claude-opus-4-1' })
    const sessions = [{ id: 's1', project: 'proj', cwd: '/home/me/proj', state: 'active' as const, main: { state: 'waiting' as const, waitingOn: 1, crons: 2, lastPrompt: 'fix it', lastReply: 'on it', since: 5 } }]
    const insp = fallbackInspection(claude, sessions)
    expect(insp).toMatchObject({ kind: 'main', state: 'waiting', project: 'proj', cwd: '/home/me/proj', model: 'claude-opus-4-1', crons: 2 })
    expect(mainStateLabel(insp.main)).toBe('waiting on 1 worker')
    expect(promptAndReply(insp, sessions[0])).toEqual({ prompt: 'fix it', reply: 'on it', hidden: false })
    expect(promptAndReply({ ...insp, transcriptReason: 'prompts off' }, undefined).hidden).toBe(true)
    // With the UI token the server's own answer carries the text; the socket's session is only the fallback
    const served = { ...insp, main: { state: 'idle' as const, lastPrompt: 'served prompt', lastReply: 'served reply' } }
    expect(promptAndReply(served, undefined)).toEqual({ prompt: 'served prompt', reply: 'served reply', hidden: false })
    expect(promptAndReply({ ...insp, main: { state: 'idle' as const } }, sessions[0])).toEqual({ prompt: 'fix it', reply: 'on it', hidden: false })
  })

  it('normalizes the Go session response and uses the server setting to explain hidden prompts', () => {
    const claude = agent({ id: 'main-s1', name: 'Claude', role: 'assistant', sessionId: 's1' })
    const sessions = [{ id: 's1', state: 'active' as const, main: { state: 'idle' as const } }]
    const fromGo = inspectionFromServer({
      id: 'main:s1', sessionId: 's1', main: { state: 'idle', lastPrompt: 'invented prompt', lastReply: 'invented reply' },
    }, claude, sessions, 'summary')
    expect(fromGo).toMatchObject({ kind: 'main', main: { lastPrompt: 'invented prompt', lastReply: 'invented reply' } })
    expect(promptAndReply(fromGo, undefined)).toEqual({ prompt: 'invented prompt', reply: 'invented reply', hidden: false })

    const noToken = inspectionFromServer({ id: 'main:s1', sessionId: 's1', main: { state: 'idle', lastPrompt: '', lastReply: '' } }, claude, sessions, 'summary')
    expect(promptAndReply(noToken, undefined)).toEqual({ prompt: undefined, reply: undefined, hidden: false })
    const promptsOff = inspectionFromServer({ id: 'main:s1', sessionId: 's1', main: { state: 'idle' } }, claude, sessions, 'off')
    expect(promptAndReply(promptsOff, undefined)).toEqual({ prompt: undefined, reply: undefined, hidden: true })
    expect(promptAndReply(fromGo, undefined, 'off').hidden).toBe(true)
  })

  it('uses Go tool counts and maps only status/completed activity into main history', () => {
    const claude = agent({ id: 'main-s1', name: 'Claude', role: 'assistant', sessionId: 's1' })
    const sessions = [{ id: 's1', state: 'active' as const, main: { state: 'working' as const } }]
    const fromGo = inspectionFromServer({
      id: 'main:s1', sessionId: 's1', main: { state: 'working' },
      toolCounts: { Bash: 2, Read: 1 },
      activity: [
        { kind: 'prompt', text: 'invented prompt', at: 1 },
        { kind: 'status', text: 'Bash: echo hello', at: 2, tool: 'Bash' },
        { kind: 'reply', text: 'invented reply', at: 3 },
        { kind: 'status', text: 'Read: /tmp/fake.txt', at: 4, tool: 'Read', failed: true },
        { kind: 'completed', text: 'finished safely', at: 5 },
      ],
    }, claude, sessions, 'summary')

    expect(fromGo.toolCounts).toEqual({ Bash: 2, Read: 1 })
    expect(toolCountRows(fromGo.toolCounts)).toEqual([{ tool: 'Bash', n: 2 }, { tool: 'Read', n: 1 }])
    expect(fromGo.history).toEqual([
      { at: 2, kind: 'tool', tool: 'Bash', text: 'echo hello' },
      { at: 4, kind: 'failed', tool: 'Read', text: '/tmp/fake.txt' },
      { at: 5, kind: 'completed', text: 'finished safely' },
    ])

    const empty = inspectionFromServer({ id: 'main:s1', sessionId: 's1', main: { state: 'idle' }, activity: [], toolCounts: {} }, claude, sessions, 'summary')
    expect(empty.history).toEqual([])
    expect(toolCountRows(empty.toolCounts)).toEqual([])
  })

  it('removes known action prefixes from tool history rows', () => {
    const claude = agent({ id: 'main-s1', name: 'Claude', role: 'assistant', sessionId: 's1' })
    const sessions = [{ id: 's1', state: 'active' as const, main: { state: 'working' as const } }]
    const fromGo = inspectionFromServer({
      id: 'main:s1', sessionId: 's1', main: { state: 'working' },
      activity: [
        { kind: 'status', text: 'running: ls', at: 1, tool: 'Bash' },
        { kind: 'status', text: 'reading a.ts', at: 2, tool: 'Read' },
        { kind: 'status', text: 'unexpected detail', at: 3, tool: 'Other' },
        { kind: 'status', text: 'failed: command failed', at: 4, tool: 'Bash', failed: true },
      ],
    }, claude, sessions, 'summary')

    expect(fromGo.history).toEqual([
      { at: 1, kind: 'tool', tool: 'Bash', text: 'ls' },
      { at: 2, kind: 'tool', tool: 'Read', text: 'a.ts' },
      { at: 3, kind: 'tool', tool: 'Other', text: 'unexpected detail' },
      { at: 4, kind: 'failed', tool: 'Bash', text: 'failed: command failed' },
    ])
  })

  it('the boss', () => {
    const boss = fallbackInspection(agent({ id: `boss-${BOSS_NAME.toLowerCase()}`, name: BOSS_NAME, role: 'boss', task: undefined, statusText: undefined }))
    expect(boss).toMatchObject({ kind: 'worker', name: BOSS_NAME, role: 'boss' })
  })
})

describe('inspectionFromServer — Go worker response', () => {
  it('maps worker fields, activity, tool counts, transcript and reported stats', () => {
    const fromGo = inspectionFromServer({
      agent: {
        id: 'worker-1', name: 'Builder', role: 'coder', task: 'Build a fixture', agentType: 'general-purpose',
        state: 'completed', status: 'done', sessionId: 's1', project: 'demo', parentId: 'parent-1',
        subagentId: 'sub-1', unread: 2, spawnedAt: 100, lastActivityAt: 300, completedAt: 300,
        tokens: 25, durationMs: 200, toolUses: 1, model: 'claude-sonnet-test',
      },
      activity: [
        { kind: 'status', text: 'running: echo fixture', at: 200, tool: 'Bash' },
        { kind: 'completed', text: 'Fixture done', at: 300 },
      ],
      toolCounts: { Bash: 1 },
      parent: { id: 'parent-1', name: 'Coordinator' },
      transcript: [{ at: 250, kind: 'said', text: 'I built the fixture' }],
    }, undefined, [], 'summary')

    expect(fromGo).toMatchObject({
      id: 'worker-1', kind: 'worker', name: 'Builder', role: 'coder', task: 'Build a fixture',
      agentType: 'general-purpose', state: 'completed', status: 'done', sessionId: 's1', project: 'demo',
      parentId: 'parent-1', subagentId: 'sub-1', unread: 2,
      history: [
        { at: 200, kind: 'tool', tool: 'Bash', text: 'echo fixture' },
        { at: 300, kind: 'completed', text: 'Fixture done' },
      ],
      toolCounts: { Bash: 1 },
      stats: { spawnedAt: 100, lastActivityAt: 300, completedAt: 300, tokens: 25, durationMs: 200, toolUses: 1, model: 'claude-sonnet-test', parent: { id: 'parent-1', name: 'Coordinator' }, unread: 2 },
      transcriptAvailable: true, transcript: [{ at: 250, kind: 'said', text: 'I built the fixture' }],
    })

    const privateWorker = inspectionFromServer({
      agent: { id: 'worker-1', name: 'Builder', role: 'coder', task: 'Build a fixture', state: 'working' },
      activity: [{ kind: 'status', text: '', at: 200, tool: 'Bash' }], toolCounts: { Bash: 1 },
      transcriptReason: 'needs the office token',
    }, undefined, [], 'summary')
    expect(privateWorker.history).toEqual([{ at: 200, kind: 'tool', tool: 'Bash', text: '' }])
    expect(privateWorker.transcriptAvailable).toBe(false)
    expect(privateWorker.transcriptReason).toBe('needs the office token')
    expect(privateWorker.history).not.toContain('Private worker result')

    const empty = inspectionFromServer({
      agent: { id: 'worker-1', name: 'Builder', role: 'coder', state: 'working' }, activity: [], toolCounts: {},
    }, undefined, [], 'summary')
    expect(empty.history).toEqual([])
    expect(toolCountRows(empty.toolCounts)).toEqual([])
  })
})

describe('agent card transcript statistics', () => {
  it('shows the main context count and adds a percentage only with a known limit', () => {
    const main = { id: 'main:s1', main: { state: 'idle' } }
    const inspect = (extra: object) => inspectionFromServer({ ...main, ...extra }, undefined, [], 'summary').stats
    expect(contextLabel(inspect({ contextTokens: 25_000, contextLimit: 200_000 }))).toBe('context 25k tok (13%)')
    expect(contextLabel(inspect({ contextTokens: 25_000 }))).toBe('context 25k tok')
    expect(contextLabel(inspect({ contextLimit: 200_000 }))).toBeNull()
  })

  it('shows worker numbers and identifies only the fields filled from its transcript', () => {
    const worker = { id: 'worker-1', model: 'claude-sonnet-test', state: 'working' }
    const fromGo = inspectionFromServer({
      agent: { ...worker, tokens: 4_200, durationMs: 2_000, toolUses: 0 },
      derived: ['tokens', 'durationMs', 'toolUses'],
    }, undefined, [], 'summary')
    expect(finishedStats(fromGo.stats)).toEqual(['4.2k tok', '2s', '0 tool uses', 'sonnet-test'])
    expect(derivedNote(fromGo.stats)).toBe('worked out by the office: tokens from its transcript, duration from transcript timestamps, tool uses from its transcript')
    const empty = inspectionFromServer({ agent: { id: worker.id } }, undefined, [], 'summary')
    expect(finishedStats(empty.stats)).toEqual([])
    expect(derivedNote(empty.stats)).toBeNull()
  })
})
