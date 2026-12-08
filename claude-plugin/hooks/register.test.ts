import { describe, expect, mock, test } from 'claude-code/testing'
import type { AgentInfo } from 'claude-code'
import { heldTurnAfterComplete, heldTurnAfterStart, shouldResumeAfterPrompt } from './register'

describe('agent-office status reporting', () => {
  test('sends active local agents, clears finished agents, and deduplicates snapshots', {
    options: { binPath: '/opt/agent-office' },
  }, async ($, on) => {
    const calls: Array<{ argv: string[]; stdin: string }> = []
    const clock = mock.clock(on)
    let sessionId = 'session-1'
    on('session.id', () => ({ value: sessionId }))
    let listedAgents: AgentInfo[] = [
      { id: 'b', kind: 'local_agent', type: 'Explore', tokenCount: 12, contextWindowSize: 100, status: 'running', name: 'B', model: 'sonnet', description: 'work', taskStatus: 'running', label: 'working', startTime: 0, cwd: '/tmp', tokenSamples: [], hasRow: true },
      { id: 'team', kind: 'in_process_teammate', type: 'teammate', tokenCount: 99, description: '', status: 'idle', taskStatus: 'running', label: '', startTime: 0, cwd: '/tmp', tokenSamples: [], hasRow: true },
      { id: 'done', kind: 'local_agent', type: 'Explore', tokenCount: 80, description: '', status: 'running', taskStatus: 'completed', label: '', startTime: 0, cwd: '/tmp', tokenSamples: [], hasRow: true },
      { id: 'failed', kind: 'local_agent', type: 'Explore', tokenCount: 81, description: '', status: 'failed', taskStatus: 'failed', label: '', startTime: 0, cwd: '/tmp', tokenSamples: [], hasRow: true },
      { id: 'killed', kind: 'local_agent', type: 'Explore', tokenCount: 82, description: '', status: 'running', taskStatus: 'killed', label: '', startTime: 0, cwd: '/tmp', tokenSamples: [], hasRow: true },
    ]
    on('agent.list', () => ({ value: listedAgents }))
    on('session.start', (_, e) => ({ cwd: e.cwd }))
    on('process.run', (_api, event) => {
      calls.push({ argv: [...event.argv], stdin: event.init?.stdin ?? '' })
      return { value: { exitCode: 0, stdout: '', stderr: '', isStdoutTruncated: false, isStderrTruncated: false } }
    })
    await $.session.start({ surface: 'terminal', isInteractive: true, cwd: '/tmp' })
    await clock.advance(0)
    const statusCalls = () => calls.filter((call) => call.argv[1] === 'status-line')
    expect(statusCalls()).toEqual([{
      argv: ['/opt/agent-office', 'status-line', '--subagents'],
      stdin: JSON.stringify({ session_id: 'session-1', tasks: [{
        id: 'b', tokenCount: 12, contextWindowSize: 100, status: 'running',
        agentType: 'Explore', name: 'B', model: 'sonnet', description: 'work',
      }] }),
    }])

    await clock.advance(5000)
    expect(statusCalls()).toHaveLength(1)

    listedAgents = listedAgents.filter((agent) => agent.id !== 'b')
    await clock.advance(5000)
    expect(JSON.parse(statusCalls()[1]!.stdin)).toEqual({ session_id: 'session-1', tasks: [] })
    await clock.advance(5000)
    expect(statusCalls()).toHaveLength(2)

    sessionId = 'session-after-clear'
    await clock.advance(5000)
    expect(JSON.parse(statusCalls()[2]!.stdin)).toEqual({ session_id: 'session-after-clear', tasks: [] })
    await clock.advance(5000)
    expect(statusCalls()).toHaveLength(3)
  })

  test('sends an empty initial snapshot once and retries a failed snapshot', {
    options: { binPath: '/opt/agent-office' },
  }, async ($, on) => {
    let exitCode = 1
    const inputs: string[] = []
    const clock = mock.clock(on)
    on('session.id', () => ({ value: 'session-2' }))
    on('agent.list', () => ({ value: [] }))
    on('session.start', (_, e) => ({ cwd: e.cwd }))
    on('ui.log', () => ({ value: undefined }))
    on('process.run', (_api, event) => {
      if (event.argv[1] === 'status-line') inputs.push(event.init?.stdin ?? '')
      return { value: { exitCode, stdout: '', stderr: '', isStdoutTruncated: false, isStderrTruncated: false } }
    })
    await $.session.start({ surface: 'terminal', isInteractive: true, cwd: '/tmp' })
    await clock.advance(0)
    expect(JSON.parse(inputs[0]!)).toEqual({ session_id: 'session-2', tasks: [] })
    await clock.advance(5000)
    expect(inputs).toHaveLength(2)

    exitCode = 0
    await clock.advance(5000)
    await clock.advance(5000)
    expect(inputs).toHaveLength(3)
  })

  test('catches process errors and logs only on state changes', {
    options: { binPath: '/opt/agent-office' },
  }, async ($, on) => {
    const clock = mock.clock(on)
    let shouldThrow = true
    let calls = 0
    const logs: string[] = []
    on('session.id', () => ({ value: 'session-4' }))
    on('agent.list', () => ({ value: [] }))
    on('session.start', (_, e) => ({ cwd: e.cwd }))
    on('ui.log', (_api, event) => {
      logs.push(event.text)
      return { value: undefined }
    })
    on('process.run', (_api, event) => {
      if (event.argv[1] !== 'status-line') {
        return { value: { exitCode: 0, stdout: '', stderr: '', isStdoutTruncated: false, isStderrTruncated: false } }
      }
      calls++
      if (shouldThrow) throw new Error('offline')
      return { value: { exitCode: 0, stdout: '', stderr: '', isStdoutTruncated: false, isStderrTruncated: false } }
    })

    await $.session.start({ surface: 'terminal', isInteractive: true, cwd: '/tmp' })
    await clock.advance(0)
    await clock.advance(5000)
    expect(calls).toBe(2)
    expect(logs).toHaveLength(1)

    shouldThrow = false
    await clock.advance(5000)
    await clock.advance(5000)
    expect(calls).toBe(3)
    expect(logs).toHaveLength(2)
  })

  test('does not run without a session id', {
    options: { binPath: '/opt/agent-office' },
  }, async ($, on) => {
    const calls: string[][] = []
    let agentReads = 0
    const clock = mock.clock(on)
    on('session.id', () => ({ value: '' }))
    on('agent.list', () => { agentReads++; return { value: [] } })
    on('session.start', (_, e) => ({ cwd: e.cwd }))
    on('process.run', (_api, event) => {
      calls.push([...event.argv])
      return { value: { exitCode: 0, stdout: '', stderr: '', isStdoutTruncated: false, isStderrTruncated: false } }
    })
    await $.session.start({ surface: 'terminal', isInteractive: true, cwd: '/tmp' })
    await clock.advance(0)
    await clock.advance(5000)
    expect(calls).toEqual([])
    expect(agentReads).toBe(0)
  })

  test('does not run and logs once without a binary path', async ($, on) => {
    const calls: string[][] = []
    const clock = mock.clock(on)
    const logs: string[] = []
    on('session.id', () => ({ value: 'session-3' }))
    on('agent.list', () => ({ value: [] }))
    on('session.start', (_, e) => ({ cwd: e.cwd }))
    on('ui.log', (_api, event) => { logs.push(event.text); return { value: undefined } })
    on('process.run', (_api, event) => {
      calls.push([...event.argv])
      return { value: { exitCode: 0, stdout: '', stderr: '', isStdoutTruncated: false, isStderrTruncated: false } }
    })
    await $.session.start({ surface: 'terminal', isInteractive: true, cwd: '/tmp' })
    await clock.advance(0)
    await clock.advance(10000)
    expect(calls).toEqual([])
    expect(logs).toHaveLength(2)
  })
})

describe('agent-office prompt delivery', () => {
  test('subagent events preserve the active main turn id', async () => {
    const mainTurn = heldTurnAfterStart(undefined, { turnId: 'main-turn' })
    const subagentTurn = heldTurnAfterStart(mainTurn, { turnId: 'sub-turn', agentId: 'agent-1' })
    const afterSubagent = heldTurnAfterComplete(subagentTurn, { turnId: 'sub-turn', agentId: 'agent-1' })
    expect(afterSubagent).toBe('main-turn')
    expect(heldTurnAfterComplete(afterSubagent, { turnId: 'main-turn' })).toBeUndefined()
  })

  test('only a non-meta non-task prompt clears the stop guard', async () => {
    expect(shouldResumeAfterPrompt({ text: 'tool metadata', isMeta: true })).toBe(false)
    expect(shouldResumeAfterPrompt({ text: '<task-notification>done</task-notification>' })).toBe(false)
    expect(shouldResumeAfterPrompt({ text: 'a new user prompt', isMeta: false })).toBe(true)
  })

  test('claims office interrupts, aborts the active main turn, and drops task notifications', {
    options: { binPath: '/opt/agent-office' },
  }, async ($, on) => {
    const clock = mock.clock(on)
    let interrupted = false
    let deliverPrompt = false
    const aborted: string[] = []
    const receivedPrompts: string[] = []
    on('session.id', () => ({ value: 'claude-interrupt-session' }))
    on('agent.list', () => ({ value: [] }))
    on('session.start', (_, e) => ({ cwd: e.cwd }))
    on('turn.abort', (_api, event) => { aborted.push(event.turnId); return { value: undefined } })
    on('turn.start', (_api, event) => ({ turnId: event.turnId, agentId: event.agentId, text: event.text }))
    on('prompt.submit', (_api, event) => { receivedPrompts.push(event.text); return { text: event.text } })
    on('ui.log', () => ({ value: undefined }))
    on('process.run', (_api, event) => ({ value: {
      exitCode: 0,
      stdout: event.argv[1] === 'prompt-claim'
        ? JSON.stringify({ interrupt: interrupted, text: deliverPrompt ? 'The office sent this prompt.' : undefined })
        : '',
      stderr: '', isStdoutTruncated: false, isStderrTruncated: false,
    } }))
    await $.session.start({ surface: 'terminal', isInteractive: true, cwd: '/tmp' })
    await $.turn.start({ turnId: 'turn-main', text: 'long task' })
    await $.turn.start({ turnId: 'turn-subagent', agentId: 'agent-1', text: 'subagent work' })
    await clock.advance(0)
    interrupted = true
    await clock.advance(2000)
    expect(aborted).toEqual(['turn-main'])
    const dropped = await $.prompt.submit({ text: '<task-notification>finished background task</task-notification>' }) as unknown as { drop?: string }
    expect(dropped.drop).toBe('Stopped from the office')
    expect(receivedPrompts).toEqual([])
    interrupted = false
    deliverPrompt = true
    await clock.advance(2000)
    expect(receivedPrompts).toEqual(['The office sent this prompt.'])
    await $.prompt.submit({ text: 'continue with a new request' })
    expect(receivedPrompts).toEqual([
      'The office sent this prompt.',
      'continue with a new request',
    ])
  })

  test('claims queued prompts every two seconds and submits the verified text', {
    options: { binPath: '/opt/agent-office' },
  }, async ($, on) => {
    const clock = mock.clock(on)
    const submissions: string[] = []
    const calls: string[][] = []
    on('session.id', () => ({ value: 'claude-session-1' }))
    on('agent.list', () => ({ value: [] }))
    on('session.start', (_, e) => ({ cwd: e.cwd }))
    on('prompt.submit', (_api, event) => {
      submissions.push(event.text)
      return { text: event.text }
    })
    on('process.run', (_api, event) => {
      calls.push([...event.argv])
      const output = event.argv[1] === 'prompt-claim'
        ? JSON.stringify({ text: 'The user queued this prompt.\n\ncontinue' })
        : ''
      return { value: { exitCode: 0, stdout: output, stderr: '', isStdoutTruncated: false, isStderrTruncated: false } }
    })
    await $.session.start({ surface: 'terminal', isInteractive: true, cwd: '/tmp' })
    await clock.advance(0)
    expect(calls).toContainEqual(['/opt/agent-office', 'prompt-claim'])
    expect(submissions).toEqual(['The user queued this prompt.\n\ncontinue'])
    await clock.advance(2000)
    expect(submissions).toHaveLength(2)
    expect(calls.filter((argv) => argv[1] === 'prompt-claim')).toHaveLength(2)
  })

  test('logs prompt-claim failures once until a successful check', {
    options: { binPath: '/opt/agent-office' },
  }, async ($, on) => {
    const clock = mock.clock(on)
    const logs: string[] = []
    let failClaim = true
    on('session.id', () => ({ value: 'claude-session-2' }))
    on('agent.list', () => ({ value: [] }))
    on('session.start', (_, e) => ({ cwd: e.cwd }))
    on('ui.log', (_api, event) => { logs.push(event.text); return { value: undefined } })
    on('process.run', (_api, event) => ({
      value: {
        exitCode: event.argv[1] === 'prompt-claim' && failClaim ? 1 : 0,
        stdout: '', stderr: '', isStdoutTruncated: false, isStderrTruncated: false,
      },
    }))
    await $.session.start({ surface: 'terminal', isInteractive: true, cwd: '/tmp' })
    await clock.advance(0)
    await clock.advance(2000)
    expect(logs).toHaveLength(1)
    failClaim = false
    await clock.advance(2000)
    expect(logs).toHaveLength(2)
    expect(logs[1]).toContain('prompt delivery recovered')
  })
})
