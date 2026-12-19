import { getUiToken } from './permissions'
import { officeAuthHeaders } from './officeAuth'
import { officeHttpBase } from './serverUrl'

export interface HireModel { id: string; name: string; efforts?: string[]; defaultEffort?: string }
export interface HireAgent { id: string; name: string; models: HireModel[] }
export interface HireRole { id: string; name: string }
export interface HireOptions {
  available: boolean
  reason?: string
  room?: string
  cwd?: string
  worklaneId?: string
  modelsRefreshing?: boolean
  agents: HireAgent[]
  roles: HireRole[]
}
export interface HireStarted { launchId: string; paneId: string; worklaneId: string }

function hireAuthHeaders(method: 'GET' | 'POST'): Record<string, string> {
  // Hiring always requires the snapshot UI token; a proxied GET must not
  // fall back to the file-backed office token used by public startup reads.
  if (!getUiToken()) throw new Error('unauthorized')
  return officeAuthHeaders({ method })
}

export async function loadHireOptions(worklaneId?: string, signal?: AbortSignal): Promise<HireOptions> {
  const query = worklaneId ? `?worklaneId=${encodeURIComponent(worklaneId)}` : ''
  const response = await fetch(`${officeHttpBase()}/hire/options${query}`, {
    headers: hireAuthHeaders('GET'),
    signal: signal ? AbortSignal.any([AbortSignal.timeout(4000), signal]) : AbortSignal.timeout(4000),
  })
  if (!response.ok) throw new Error(`HTTP ${response.status}`)
  return response.json() as Promise<HireOptions>
}

export async function hireAgent(request: { agent: string; model: string; effort: string; role: string; task: string; worklaneId: string }): Promise<HireStarted> {
  const response = await fetch(`${officeHttpBase()}/hire`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json', ...hireAuthHeaders('POST') },
    body: JSON.stringify(request),
    signal: AbortSignal.timeout(25_000),
  })
  const payload = await response.json().catch(() => ({})) as HireStarted & { reason?: string }
  if (!response.ok) throw new Error(payload.reason || `HTTP ${response.status}`)
  return payload
}

export async function dismissHiredAgent(sessionId: string): Promise<{ ok: true } | { ok: false; reason: string }> {
  try {
    const response = await fetch(`${officeHttpBase()}/hire/dismiss`, {
      method: 'POST', headers: { 'Content-Type': 'application/json', ...hireAuthHeaders('POST') },
      body: JSON.stringify({ sessionId }), signal: AbortSignal.timeout(12000),
    })
    const body = await response.json().catch(() => ({})) as { reason?: string }
    return response.ok ? { ok: true } : { ok: false, reason: body.reason ?? `HTTP ${response.status}` }
  } catch {
    return { ok: false, reason: 'request-failed' }
  }
}
