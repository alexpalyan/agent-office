import { describe, expect, it } from 'vitest'
import { autumnGarlandTint } from '../src/scene/officeGarland'

describe('autumn garland display', () => {
  it('uses the shared night tint without changing the pixel layer', () => {
    expect(autumnGarlandTint(0)).toBe(0xffffff)
    expect(autumnGarlandTint(1)).toBe(0xcdcdcd)
    expect(autumnGarlandTint(0.5)).toBe(0xe6e6e6)
    expect(autumnGarlandTint(2)).toBe(0xcdcdcd)
  })
})
