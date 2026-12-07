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

type RunResult = { exitCode: number }
type AgentOfficeAPI = {
  agent: { list(): Promise<AgentInfo[]> }
  session: { id(): Promise<string> }
  clock: { every(ms: number, callback: () => void): unknown }
  process: {
    run(argv: string[], options: { stdin: string; timeoutMs: number }): Promise<RunResult>
  }
  ui: { log(message: string, options: { to: 'debug' }): void }
}
type Hook = (api: AgentOfficeAPI, event: unknown, next: (event: unknown) => unknown) => unknown
type RegisterHook = (name: 'session.start', hook: Hook) => void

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
  on('session.start', ($, event, next) => {
    let lastSuccessfulSnapshot: string | undefined
    let lastFailure: string | undefined
    let inFlight = false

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

    $.clock.every(5000, () => { void tick() })
    void tick()
    return next(event)
  })
}
