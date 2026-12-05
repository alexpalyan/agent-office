import { describe, expect, it, vi } from 'vitest'
vi.mock('pixi.js', () => ({ Texture: {} }))
vi.mock('../src/scene/textures', () => ({ loadTexture: vi.fn() }))

import { fillMirrorPanorama } from '../src/scene/mirrorExterior'

describe('mirror panorama', () => {
  it('rebuilds sky through frame cutouts without copying their dark borders', () => {
    const width = 24
    const height = 12
    const data = new Uint8ClampedArray(width * height * 4)
    const clearSky = [130, 190, 235, 255]
    for (let y = 1; y < 11; y++) {
      for (let x = 1; x <= 22; x++) {
        const px = (y * width + x) * 4
        if (x === 11 || x === 12) continue
        const fringe = x === 10 || x === 13 || x === 1 || x === 22 || y === 1 || y === 10
        data.set(fringe ? [40, 46, 56, 255] : clearSky, px)
      }
    }
    fillMirrorPanorama(data, width, height, 23)
    for (let i = 0; i < data.length; i += 4) {
      expect(Array.from(data.slice(i, i + 4))).toEqual(clearSky)
    }
  })
})
