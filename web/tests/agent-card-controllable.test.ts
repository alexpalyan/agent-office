import React from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import { afterEach, describe, expect, it, vi } from 'vitest'
import AgentCard from '../src/components/AgentCard'
import type { Agent, AskedQuestion, SessionInfo } from '../src/types'

const agent = {
  id: 'main-s1', name: 'Claude', type: 'assistant', role: 'assistant', state: 'working',
  position: { x: 10, y: 50 }, targetPosition: { x: 10, y: 50 }, deskPosition: { x: 10, y: 50 },
  room: 'main-office', assignedRoom: 'main-office', color: '#f39c12', emoji: '🤖', hiredAt: 1_000,
  sessionId: 's1',
} as Agent

function card(controllable: boolean, mainState: 'idle' | 'working' = 'idle', stoppable = controllable, client?: string, asyncQuestions?: AskedQuestion[]): string {
  const session: SessionInfo = { id: 's1', state: 'active', controllable, stoppable, client, main: { state: mainState, asyncQuestions } }
  return renderToStaticMarkup(React.createElement(AgentCard, { agentId: 'main-s1', agent, sessions: [session], onClose: () => {} }))
}

describe('AgentCard Zentty badge', () => {
  afterEach(() => vi.unstubAllGlobals())

  it('shows the badge only for a controllable session', () => {
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue({ ok: false }))
    expect(card(true)).toContain('Zentty')
    expect(card(false)).not.toContain('Zentty')
  })

  it('shows Stop for a stoppable working session', () => {
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue({ ok: false }))
    expect(card(true, 'working')).toContain('Stop')
    expect(card(true, 'idle')).not.toContain('Stop')
    expect(card(false, 'working')).not.toContain('Stop')
    expect(card(false, 'working', true)).toContain('Stop')
  })

  it('shows non-blocking Codex questions separately from needs-user state', () => {
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue({ ok: false }))
    const html = card(true, 'working', true, 'codex', [{ question: 'Which route?', options: ['Local', 'Remote'] }])
    expect(html).toContain('Which route?')
    expect(html).toContain('Local')
    expect(html).toContain('Answer in the Codex terminal')
  })

  it('offers mid-turn steering only for a controllable running Codex session', () => {
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue({ ok: false }))
    expect(card(true, 'working', true, 'codex')).toContain('Add to the current Codex turn')
    expect(card(false, 'working', false, 'codex')).not.toContain('Add to the current Codex turn')
    expect(card(true, 'idle', true, 'codex')).not.toContain('Add to the current Codex turn')
    expect(card(true, 'working', true, 'claude')).not.toContain('Add to the current Codex turn')
  })

  it('identifies a client Gemini session by its raw session id', () => {
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue({ ok: false }))
    const sessionId = 'work/gemini:61aa-session'
    const remoteAgent = { ...agent, id: `main-${sessionId}`, sessionId } as Agent
    const session: SessionInfo = { id: sessionId, state: 'active', controllable: false, stoppable: false, model: 'gemini-3.8-flash' }
    const html = renderToStaticMarkup(React.createElement(AgentCard, { agentId: remoteAgent.id, agent: remoteAgent, sessions: [session], onClose: () => {} }))
    expect(html).toContain('Gemini CLI')
    expect(html).toContain('session gemini cli')
  })
})
