type AgentInfo = {
  id: string
  type?: string
  name?: string
  description?: string
  status?: string
  taskStatus?: string
  model?: string
  contextWindowSize?: number
  tokenCount?: number
  kind?: string
  hasRow?: boolean
}

type Task = {
  id: string
  tokenCount?: number
  contextWindowSize?: number
  status?: string
  agentType?: string
  name?: string
  model?: string
  description?: string
}

type RunResult = { exitCode: number; stdout?: string }
type TurnEvent = {
  turnId?: string
  turn_id?: string
  agentId?: string
  text?: string
  isMeta?: boolean
  [key: string]: unknown
}
type AgentOfficeAPI = {
  agent: { list(): Promise<AgentInfo[]> }
  session: { id(): Promise<string> }
  clock: { every(ms: number, callback: () => void): unknown }
  process: {
    run(argv: string[], options: { stdin: string; timeoutMs: number }): Promise<RunResult>
  }
  prompt: { submit(input: { text: string }): Promise<void> }
  turn: { abort(input: { turnId: string }): Promise<void> }
  ui: { log(message: string, options: { to: 'debug' }): void }
}
type Hook = (api: AgentOfficeAPI, event: any, next: (event: any) => unknown) => unknown
type RegisterHook = (
  name: 'session.start' | 'turn.start' | 'turn.complete' | 'tool.call' | 'prompt.submit',
  hook: Hook,
) => void

export function heldTurnAfterStart(current: string | undefined, event: TurnEvent): string | undefined {
  if (event.agentId !== undefined) return current
  const id = event.turnId ?? event.turn_id
  return typeof id === 'string' ? id : current
}

export function heldTurnAfterComplete(current: string | undefined, event: TurnEvent): string | undefined {
  return event.agentId === undefined ? undefined : current
}

export function shouldResumeAfterPrompt(event: TurnEvent): boolean {
  const text = typeof event.text === 'string' ? event.text : ''
  return !event.isMeta && !text.startsWith('<task-notification>')
}

const TERMINAL_AGENT_STATES = new Set(['completed', 'failed', 'killed'])

function toTask(agent: AgentInfo): Task | undefined {
  if (typeof agent.id !== 'string' || agent.id.length === 0) return undefined
  const task: Task = { id: agent.id }
  if (typeof agent.tokenCount === 'number' && Number.isFinite(agent.tokenCount)) {
    task.tokenCount = agent.tokenCount
  }
  if (typeof agent.contextWindowSize === 'number' && Number.isFinite(agent.contextWindowSize)) {
    task.contextWindowSize = agent.contextWindowSize
  }
  // `status` is the same field exposed by legacy tasks[]; taskStatus describes
  // the task subsystem's lifecycle and is not the status-line row value.
  if (typeof agent.status === 'string' && agent.status.length > 0) task.status = agent.status
  if (typeof agent.type === 'string' && agent.type.length > 0) task.agentType = agent.type
  if (typeof agent.name === 'string' && agent.name.length > 0) task.name = agent.name
  if (typeof agent.model === 'string' && agent.model.length > 0) task.model = agent.model
  if (typeof agent.description === 'string' && agent.description.length > 0) {
    task.description = agent.description
  }
  return task
}

export function register(on: RegisterHook, options: { binPath?: string }): void {
  let heldTurnId: string | undefined
  let stopped = false
  on('session.start', ($, event, next) => {
    heldTurnId = undefined
    stopped = false
    let lastSuccessfulSnapshot: string | undefined
    let lastFailure: string | undefined
    let inFlight = false
    let promptInFlight = false
    let lastPromptFailure: string | undefined

    let pingInFlight = false

    const fail = (message: string) => {
      if (lastFailure === message) return
      lastFailure = message
      $.ui.log(`[agent-office] ${message}`, { to: 'debug' })
    }
    const recover = () => {
      if (lastFailure !== undefined) {
        $.ui.log('[agent-office] subagent status reporting recovered', { to: 'debug' })
        lastFailure = undefined
      }
    }
    const failPrompt = (message: string) => {
      if (lastPromptFailure === message) return
      lastPromptFailure = message
      $.ui.log(`[agent-office] ${message}`, { to: 'debug' })
    }
    const recoverPrompt = () => {
      if (lastPromptFailure !== undefined) {
        $.ui.log('[agent-office] prompt delivery recovered', { to: 'debug' })
        lastPromptFailure = undefined
      }
    }

    const tick = async () => {
      if (inFlight) return
      const sessionId = await $.session.id()
      if (!sessionId) return
      const binPath = options.binPath?.trim()
      if (!binPath) {
        fail('binPath is not configured; skipping subagent status reporting')
        return
      }
      inFlight = true
      try {
        const tasks = (await $.agent.list())
          .filter((agent) => agent.kind === 'local_agent'
            && !TERMINAL_AGENT_STATES.has(agent.taskStatus ?? '')
            && !TERMINAL_AGENT_STATES.has(agent.status ?? ''))
          .map(toTask)
          .filter((task): task is Task => task !== undefined)
          .sort((a, b) => a.id.localeCompare(b.id))
        const snapshot = JSON.stringify({ sessionId, tasks })
        if (snapshot === lastSuccessfulSnapshot) {
          recover()
          return
        }
        const result = await $.process.run(
          [binPath, 'status-line', '--subagents'],
          { stdin: JSON.stringify({ session_id: sessionId, tasks }), timeoutMs: 3000 },
        )
        if (result.exitCode !== 0) {
          fail(`status-line exited with code ${result.exitCode}`)
          return
        }
        lastSuccessfulSnapshot = snapshot
        recover()
      } catch {
        fail('failed to report subagent status')
      } finally {
        inFlight = false
      }
    }

    const claimPrompt = async () => {
      if (promptInFlight) return
      promptInFlight = true
      try {
        const sessionId = await $.session.id()
        if (!sessionId) return
        const binPath = options.binPath?.trim()
        if (!binPath) {
          failPrompt('binPath is not configured; skipping prompt delivery')
          return
        }
        const result = await $.process.run(
          [binPath, 'prompt-claim'],
          { stdin: JSON.stringify({ session_id: sessionId }), timeoutMs: 3000 },
        )
        if (result.exitCode !== 0) {
          failPrompt(`prompt-claim exited with code ${result.exitCode}`)
          return
        }
        const raw = result.stdout?.trim() ?? ''
        if (raw === '') {
          recoverPrompt()
          return
        }
        const response = JSON.parse(raw) as { text?: unknown; interrupt?: unknown }
        if (response.interrupt === true) {
          stopped = true
          if (heldTurnId) {
            try {
              await $.turn.abort({ turnId: heldTurnId })
            } catch {
              failPrompt('active turn abort failed')
            }
          }
        }
        if (typeof response.text !== 'string' || response.text.trim() === '') {
          recoverPrompt()
          return
        }
        // A submit from this plugin skips its own prompt.submit hook. Clear the
        // stop guard before the office prompt starts a fresh turn.
        stopped = false
        await $.prompt.submit({ text: response.text })
        recoverPrompt()
      } catch {
        failPrompt('failed to check for queued prompts')
      } finally {
        promptInFlight = false
      }
    }

    const ping = async () => {
      if (pingInFlight) return
      pingInFlight = true
      try {
        const sessionId = await $.session.id()
        const binPath = options.binPath?.trim()
        if (!sessionId || !binPath) return
        const result = await $.process.run(
          [binPath, 'mod-ping'],
          { stdin: JSON.stringify({ session_id: sessionId }), timeoutMs: 3000 },
        )
        if (result.exitCode !== 0) fail('mod-ping failed')
      } catch {
        fail('mod-ping failed')
      } finally {
        pingInFlight = false
      }
    }

    $.clock.every(5000, () => { void tick() })
    $.clock.every(2000, () => { void claimPrompt() })
    $.clock.every(60000, () => { void ping() })
    void (async () => { await tick(); await ping() })()
    void claimPrompt()
    return next(event)
  })
  on('turn.start', async ($, event: TurnEvent, next) => {
    const result = await next(event)
    if (event.agentId === undefined) {
      heldTurnId = heldTurnAfterStart(heldTurnId, event)
      if (stopped && event.text === '' && heldTurnId) await $.turn.abort({ turnId: heldTurnId })
    }
    return result
  })
  on('turn.complete', (_$, event: TurnEvent, next) => {
    heldTurnId = heldTurnAfterComplete(heldTurnId, event)
    return next(event)
  })
  on('prompt.submit', ($, event: TurnEvent, next) => {
    const text = typeof event.text === 'string' ? event.text : ''
    if (stopped && text.startsWith('<task-notification>')) {
      $.ui.log('[agent-office] dropped task notification after stop', { to: 'debug' })
      return { drop: 'Stopped from the office' }
    }
    if (stopped && shouldResumeAfterPrompt(event)) stopped = false
    return next(event)
  })
  on('tool.call', (_$, event: TurnEvent, next) => {
    if (stopped && event.agentId === undefined) {
      return { deny: 'Stopped from the office' }
    }
    return next(event)
  })
}
