import React from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import { afterEach, describe, expect, it, vi } from 'vitest'
import AgentCard from '../src/components/AgentCard'
import type { Agent, SessionInfo } from '../src/types'

const agent = {
  id: 'main-s1', name: 'Claude', type: 'assistant', role: 'assistant', state: 'working',
  position: { x: 10, y: 50 }, targetPosition: { x: 10, y: 50 }, deskPosition: { x: 10, y: 50 },
  room: 'main-office', assignedRoom: 'main-office', color: '#f39c12', emoji: '🤖', hiredAt: 1_000,
  sessionId: 's1',
} as Agent

function card(controllable: boolean, mainState: 'idle' | 'working' = 'idle', stoppable = controllable): string {
  const session: SessionInfo = { id: 's1', state: 'active', controllable, stoppable, main: { state: mainState } }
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
})
