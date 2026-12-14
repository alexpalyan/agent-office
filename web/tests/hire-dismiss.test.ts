// @vitest-environment jsdom
import React from 'react'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import type { Agent, SessionInfo } from '../src/types'
import AgentCard from '../src/components/AgentCard'
import { dismissHiredAgent } from '../src/hire'

vi.mock('../src/hire', () => ({ dismissHiredAgent: vi.fn() }))
vi.mock('../src/i18n', async importOriginal => {
  const actual = await importOriginal<typeof import('../src/i18n')>()
  return { ...actual, useT: () => (key: string) => ({
    'ui.agentCard.dismiss': 'Release home',
    'ui.agentCard.dismissBusy': 'Agent is busy: interrupt the turn first.',
    'ui.agentCard.dismissFailed': 'Could not release this agent.',
  }[key] ?? key) }
})
vi.mock('../src/serverSettings', () => ({ useServerSettings: () => ({ logPrompts: false }) }))

const agent = {
  id: 'main-hired', name: 'Claude', type: 'assistant', role: 'assistant', state: 'working',
  position: { x: 10, y: 50 }, targetPosition: { x: 10, y: 50 }, deskPosition: { x: 10, y: 50 },
  room: 'main-office', assignedRoom: 'main-office', color: '#f39c12', emoji: '🤖', hiredAt: 1_000,
  sessionId: 'hired-session',
} as Agent
const session: SessionInfo = { id: 'hired-session', state: 'active', officeHired: true, main: { state: 'idle' } }

describe('AgentCard office hire dismissal', () => {
  afterEach(() => { vi.clearAllMocks(); vi.unstubAllGlobals() })

  it('shows the control only for a trusted office-hired session', () => {
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue({ ok: false, status: 404 }))
    const trusted = render(React.createElement(AgentCard, { agentId: agent.id, agent, sessions: [session], trusted: true, onClose: () => {} }))
    expect(screen.getByRole('button', { name: 'Release home' })).toBeTruthy()
    trusted.unmount()
    render(React.createElement(AgentCard, { agentId: agent.id, agent, sessions: [session], trusted: false, onClose: () => {} }))
    expect(screen.queryByRole('button', { name: 'Release home' })).toBeNull()
  })

  it('explains that the agent must be interrupted before release when dismiss returns busy', async () => {
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue({ ok: false, status: 404 }))
    vi.mocked(dismissHiredAgent).mockResolvedValue({ ok: false, reason: 'agent-busy' })
    render(React.createElement(AgentCard, { agentId: agent.id, agent, sessions: [session], trusted: true, onClose: () => {} }))
    fireEvent.click(screen.getByRole('button', { name: 'Release home' }))
    await waitFor(() => expect(screen.getByRole('alert').textContent).toContain('interrupt the turn first'))
    expect(dismissHiredAgent).toHaveBeenCalledWith('hired-session')
  })
})
