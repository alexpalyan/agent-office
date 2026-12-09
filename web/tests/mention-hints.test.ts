import { describe, expect, it } from 'vitest'
import { mentionHints } from '../src/components/SlackChat'

describe('chat mention suggestions', () => {
  it('offers active mention names as soon as the owner types @', () => {
    expect(mentionHints('@', ['claude-session', 'codex-session', 'agy-session']))
      .toEqual(['claude-session', 'codex-session', 'agy-session'])
    expect(mentionHints('@cod', ['claude-session', 'codex-session', 'agy-session']))
      .toEqual(['codex-session'])
  })

  it('keeps mentions out of ordinary phrases and limits suggestions', () => {
    expect(mentionHints('email @owner', ['owner'])).toEqual([])
    expect(mentionHints('@', ['a', 'b', 'c', 'd', 'e', 'f', 'g'])).toHaveLength(6)
  })
})
