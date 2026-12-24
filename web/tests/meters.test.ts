import { describe, expect, it } from 'vitest'
import { formatUsageAge, formatUsageCountdown, groupUsageLimits, hasUsageData, readSessionsExpanded, reduceMeters, shouldShowUsageLimit, sortUsageLimits, usageLimitLabel, usageLimitTone, usageLimitUpdatedLabel, usagePaceTone, usageRemaining, writeSessionsExpanded, type UsageLimit } from '../src/meters'

describe('office usage limits', () => {
  it('shows remaining availability and resets expired windows to full', () => {
    expect(usageRemaining(12, 200, 100)).toBe(88)
    expect(usageRemaining(12, 99, 100)).toBe(100)
    expect(usageRemaining(undefined, undefined, 100)).toBeNull()
  })

  it('uses warning and danger thresholds on remaining availability', () => {
    expect(usageLimitTone(40)).toBe('ok')
    expect(usageLimitTone(39)).toBe('warn')
    expect(usageLimitTone(20)).toBe('warn')
    expect(usageLimitTone(19)).toBe('danger')
  })

  it('colors quotas by projected use at reset', () => {
    const week = 7 * 86400
    const fiveHours = 5 * 3600
    const now = 1_000_000
    expect(usagePaceTone(85, now + 4 * 3600, week, 15, now)).toBe('ok')
    expect(usagePaceTone(40, now + 4.5 * 3600, fiveHours, 60, now)).toBe('danger')
    expect(usagePaceTone(50, now + 1800, 3600, 50, now)).toBe('ok')
    expect(usagePaceTone(50.5, now + 1800, 3600, 49.5, now)).toBe('warn')
    expect(usagePaceTone(65, now + 1800, 3600, 35, now)).toBe('warn')
    expect(usagePaceTone(65.5, now + 1800, 3600, 34.5, now)).toBe('danger')
  })

  it('handles the start, missing reset, and expired quota windows', () => {
    const now = 1_000
    expect(usagePaceTone(0, now + 3600, 3600, 100, now)).toBe('ok')
    expect(usagePaceTone(1, now + 3600, 3600, 99, now)).toBe('danger')
    expect(usagePaceTone(19, undefined, 3600, 81, now)).toBe(usageLimitTone(81))
    expect(usagePaceTone(99, now - 1, 3600, 100, now)).toBe('ok')
  })

  it('formats reset countdowns in minutes, hours, and days and omits past resets', () => {
    const now = 100_000
    expect(formatUsageCountdown(now + 45, now)).toBe('< 1 min')
    expect(formatUsageCountdown(now + 30 * 60, now)).toBe('30 min')
    expect(formatUsageCountdown(now + 2 * 60 * 60 + 14 * 60, now)).toBe('2 h 14 min')
    expect(formatUsageCountdown(now + 27 * 60 * 60, now)).toBe('1 d 3 h')
    expect(formatUsageCountdown(now - 1, now)).toBeNull()
  })

  it('formats client update ages using localized quota units', () => {
    const now = 200_000
    expect(formatUsageAge(now, now)).toBe('updated < 1 min ago')
    expect(formatUsageAge(now - 30 * 60_000, now)).toBe('updated 30 min ago')
    expect(formatUsageAge(now - (2 * 60 + 14) * 60_000, now)).toBe('updated 2 h 14 min ago')
    expect(formatUsageAge(now - 27 * 60 * 60_000, now)).toBe('updated 1 d 3 h ago')
  })

  it('adds the update age only to client usage tooltips', () => {
    const local: UsageLimit = { agent: 'claude', family: 'claude', updatedAt: 1_000 }
    expect(usageLimitUpdatedLabel(local, 61_000)).toBeNull()
    expect(usageLimitUpdatedLabel({ ...local, origin: 'work' }, 61_000)).toBe('updated 1 min ago')
  })

  it('hides reports with no window data', () => {
    const empty: UsageLimit = { agent: 'codex', family: 'codex', updatedAt: 1 }
    expect(hasUsageData(empty)).toBe(false)
    expect(hasUsageData({ ...empty, fiveHour: 0 })).toBe(true)
  })

  it('orders agent and Antigravity family rows consistently', () => {
    const rows = [
      { agent: 'antigravity', family: 'third-party', updatedAt: 1 },
      { agent: 'antigravity', family: 'gemini', updatedAt: 1 },
      { agent: 'codex', family: 'codex', updatedAt: 1 },
      { agent: 'claude', family: 'claude', updatedAt: 1 },
    ] satisfies UsageLimit[]
    expect(sortUsageLimits(rows).map(row => `${row.agent}:${row.family}`)).toEqual([
      'claude:claude', 'codex:codex', 'antigravity:gemini', 'antigravity:third-party',
    ])
  })

  it('sorts local rows first then client groups alphabetically', () => {
    const rows = [
      { origin: 'work', agent: 'claude', family: 'claude', fiveHour: 10, updatedAt: 1 },
      { origin: 'alpha', agent: 'codex', family: 'codex', fiveHour: 10, updatedAt: 1 },
      { agent: 'codex', family: 'codex', fiveHour: 10, updatedAt: 1 },
      { origin: 'alpha', agent: 'claude', family: 'claude', fiveHour: 10, updatedAt: 1 },
    ] satisfies UsageLimit[]
    expect(sortUsageLimits(rows).map(row => `${row.origin ?? 'local'}:${row.agent}`)).toEqual(['local:codex', 'alpha:claude', 'alpha:codex', 'work:claude'])
    expect(groupUsageLimits(rows).map(group => [group.origin ?? null, group.rows.length])).toEqual([[null, 1], ['alpha', 2], ['work', 1]])
  })

  it('keeps client reports separate and removes a revoked client group', () => {
    const initial = { sessions: [], totals: null, usageLimits: [{ agent: 'claude', family: 'claude', fiveHour: 5, updatedAt: 1 }] }
    const client = reduceMeters(initial, { type: 'usage_report', usageLimit: { origin: 'work', agent: 'claude', family: 'claude', fiveHour: 20, updatedAt: 2 } })
    expect(client.usageLimits).toHaveLength(2)
    expect(client.usageLimits[0].origin).toBeUndefined()
    expect(client.usageLimits[1].origin).toBe('work')
    const removed = reduceMeters(client, { type: 'usage_limits_removed', origin: 'work' })
    expect(removed.usageLimits).toHaveLength(1)
    expect(removed.usageLimits[0].origin).toBeUndefined()
  })

  it('labels Antigravity families as Antigravity and Antigravity GPT/CC', () => {
    expect(usageLimitLabel('antigravity', 'gemini')).toBe('Antigravity')
    expect(usageLimitLabel('antigravity', 'third-party')).toBe('Antigravity GPT/CC')
  })

  it('hides an unused Antigravity third-party quota row until either window is consumed', () => {
    const base: UsageLimit = { agent: 'antigravity', family: 'third-party', updatedAt: 1 }
    expect(shouldShowUsageLimit({ ...base, fiveHour: 0, sevenDay: 0 }, 100)).toBe(false)
    expect(shouldShowUsageLimit(base, 100)).toBe(false)
    expect(shouldShowUsageLimit({ ...base, fiveHour: 1 }, 100)).toBe(true)
    expect(shouldShowUsageLimit({ ...base, sevenDay: 1 }, 100)).toBe(true)
    expect(shouldShowUsageLimit({ ...base, fiveHour: 50, fiveHourResetsAt: 99 }, 100)).toBe(false)
    expect(shouldShowUsageLimit({ ...base, fiveHour: 0 }, 100)).toBe(false)
    expect(shouldShowUsageLimit({ ...base, agent: 'antigravity', family: 'gemini', fiveHour: 0 }, 100)).toBe(true)
  })

  it('keeps the session list collapsed by default and stores the toggle', () => {
    const values = new Map<string, string>()
    const storage = { getItem: (key: string) => values.get(key) ?? null, setItem: (key: string, value: string) => values.set(key, value) }
    expect(readSessionsExpanded(storage)).toBe(false)
    writeSessionsExpanded(storage, true)
    expect(readSessionsExpanded(storage)).toBe(true)
    writeSessionsExpanded(storage, false)
    expect(readSessionsExpanded(storage)).toBe(false)
  })
})
