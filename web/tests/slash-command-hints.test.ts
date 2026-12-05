import { describe, expect, it } from 'vitest'
import { slashCommandHints } from '../src/components/SlackChat'

describe('slashCommandHints', () => {
  it('filters commands by the typed prefix', () => {
    expect(slashCommandHints('/s')).toEqual(['/status'])
    expect(slashCommandHints('/a')).toEqual(['/agents', '/all-clear'])
    expect(slashCommandHints('/al')).toEqual(['/all-clear'])
  })

  it('hides complete, unmatched, and non-command input', () => {
    expect(slashCommandHints('/status')).toEqual([])
    expect(slashCommandHints('/unknown')).toEqual([])
    expect(slashCommandHints('/status now')).toEqual([])
    expect(slashCommandHints('status')).toEqual([])
  })
})
