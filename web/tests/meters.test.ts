import { describe, expect, it } from 'vitest'
import { formatUsageCountdown, hasUsageData, readSessionsExpanded, shouldShowUsageLimit, sortUsageLimits, usageLimitLabel, usageLimitTone, usageRemaining, writeSessionsExpanded, type UsageLimit } from '../src/meters'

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

  it('formats reset countdowns in minutes, hours, and days and omits past resets', () => {
    const now = 100_000
    expect(formatUsageCountdown(now + 45, now)).toBe('< 1 min')
    expect(formatUsageCountdown(now + 30 * 60, now)).toBe('30 min')
    expect(formatUsageCountdown(now + 2 * 60 * 60 + 14 * 60, now)).toBe('2 h 14 min')
    expect(formatUsageCountdown(now + 27 * 60 * 60, now)).toBe('1 d 3 h')
    expect(formatUsageCountdown(now - 1, now)).toBeNull()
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
