import { describe, it, expect } from 'vitest'
import { existsSync } from 'fs'
import { join } from 'path'
import { artFor, _tableForTests, type Facing } from '../src/spriteArt'

const yes = () => true
const no = () => false
const FACINGS: Facing[] = ['front-left', 'front-right', 'rear-left', 'rear-right']

describe('which frames show a facing (src/spriteArt.ts)', () => {
  it('draws a facing as itself by default, standing or walking', () => {
    for (const f of FACINGS.filter(f => f !== 'rear-right')) {
      expect(artFor('Me-1', f, true, yes)).toEqual({ from: f, mirror: false })
      expect(artFor('Me-1', f, false, yes)).toEqual({ from: f, mirror: false })
    }
  })
  it('walks up-left on the rear-left cycle mirrored (nobody has rear-right frames), else glides as before', () => {
    expect(artFor('Me-1', 'rear-right', true, yes)).toEqual({ from: 'rear-left', mirror: true })
    expect(artFor('custom-1', 'rear-right', true, no)).toEqual({ from: 'rear-right', mirror: false })
    expect(artFor('Me-1', 'rear-right', false, yes)).toEqual({ from: 'rear-right', mirror: false })
  })
  it('replaces a cycle drawn the wrong way round by its twin flipped', () => {
    expect(artFor('Claude-1', 'front-left', true, yes)).toEqual({ from: 'front-right', mirror: true })
    expect(artFor('agy-hydrogen-1', 'front-right', true, yes)).toEqual({ from: 'front-left', mirror: true })
    // A rear-left cycle that steps up-left: flipped for up-right, as drawn for up-left
    expect(artFor('employee-1', 'rear-left', true, yes)).toEqual({ from: 'rear-left', mirror: true })
    expect(artFor('employee-1', 'rear-right', true, yes)).toEqual({ from: 'rear-left', mirror: false })
  })
  it('does the same for a standing sprite drawn the wrong way round', () => {
    expect(artFor('agy-hydrogen-1', 'front-right', false, yes)).toEqual({ from: 'front-left', mirror: true })
    expect(artFor('agy-hydrogen-1', 'front-left', false, yes)).toEqual({ from: 'front-left', mirror: false })
  })
  it('names only characters and facings whose frames exist', () => {
    const dir = join(__dirname, '..', 'public', 'sprites', 'characters')
    for (const [kind, byBase] of Object.entries(_tableForTests)) {
      for (const [base, byFacing] of Object.entries(byBase)) {
        for (const [facing, art] of Object.entries(byFacing ?? {})) {
          expect(FACINGS, `${kind} ${base} ${facing}`).toContain(facing)
          const file = kind === 'walk' ? `${base}-${art!.from}-walk1.webp` : `${base}-${art!.from}.png`
          expect(existsSync(join(dir, file)), file).toBe(true)
        }
      }
    }
  })
})
