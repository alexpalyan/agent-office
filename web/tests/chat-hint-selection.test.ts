import { describe, expect, it } from 'vitest'
import { chatHintIndex } from '../src/components/SlackChat'

describe('chatHintIndex', () => {
  it('moves one row in either direction', () => {
    expect(chatHintIndex(1, 3, 'ArrowDown')).toBe(2)
    expect(chatHintIndex(1, 3, 'ArrowUp')).toBe(0)
  })

  it('wraps at both ends of the list', () => {
    expect(chatHintIndex(2, 3, 'ArrowDown')).toBe(0)
    expect(chatHintIndex(0, 3, 'ArrowUp')).toBe(2)
  })

  it('keeps the first row selected when there is only one option', () => {
    expect(chatHintIndex(0, 1, 'ArrowDown')).toBe(0)
    expect(chatHintIndex(0, 1, 'ArrowUp')).toBe(0)
  })

  it('resets to the first row when the hints change or disappear', () => {
    expect(chatHintIndex(2, 2, 'reset')).toBe(0)
    expect(chatHintIndex(2, 0, 'ArrowDown')).toBe(0)
  })
})
