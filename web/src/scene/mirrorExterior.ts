import { Texture } from 'pixi.js'
import { loadTexture } from './textures'

const reflectionTextures = new Map<string, Promise<Texture | null>>()

/** Bridge the holes cut from the exterior for window frames and fixtures.
 * The mirror already supplies its own reflected frames. Keep the panorama
 * within the left window so retained legacy pixels on the right never leak in.
 */
export function loadMirrorExterior(url: string): Promise<Texture | null> {
  const cached = reflectionTextures.get(url)
  if (cached) return cached
  const pending = loadTexture(url, false).then(texture => {
    if (!texture) return null
    try {
      const canvas = document.createElement('canvas')
      canvas.width = texture.width
      canvas.height = texture.height
      const ctx = canvas.getContext('2d', { willReadFrequently: true })
      if (!ctx) return texture
      ctx.drawImage(texture.source.resource as CanvasImageSource, 0, 0)
      const { width, height } = canvas
      const pixels = ctx.getImageData(0, 0, width, height)
      const maxX = Math.floor(width * 600 / 1508)
      fillMirrorPanorama(pixels.data, width, height, maxX)
      ctx.putImageData(pixels, 0, 0)
      const reflection = Texture.from(canvas)
      reflection.source.scaleMode = 'linear'
      return reflection
    } catch {
      return texture
    }
  })
  reflectionTextures.set(url, pending)
  return pending
}


// The exterior atlases include pixels next to the sill, mullions and lamp
// cutouts. Exclude that border before rebuilding a continuous panorama.
export function fillMirrorPanorama(data: Uint8ClampedArray, width: number, height: number, maxX: number): void {
  const source = data.slice()
  const stride = maxX + 1
  const radius = Math.max(1, Math.round(width * 5 / 1508))
  const valid = new Uint8Array(stride * height)
  for (let y = radius; y < height - radius; y++) {
    for (let x = radius; x <= maxX - radius; x++) {
      let opaque = true
      for (let dy = -radius; dy <= radius && opaque; dy++) {
        for (let dx = -radius; dx <= radius; dx++) {
          if (source[((y + dy) * width + x + dx) * 4 + 3] < 250) {
            opaque = false
            break
          }
        }
      }
      valid[y * stride + x] = Number(opaque)
    }
  }
  const below = new Int32Array(valid.length).fill(-1)
  const above = new Int32Array(stride).fill(-1)
  for (let x = 0; x <= maxX; x++) {
    let next = -1
    for (let y = height - 1; y >= 0; y--) {
      const i = y * stride + x
      below[i] = next
      if (valid[i]) next = y
    }
  }
  const right = new Int32Array(stride).fill(-1)
  const filledRows: number[] = []
  for (let y = 0; y < height; y++) {
    let next = -1
    for (let x = maxX; x >= 0; x--) {
      right[x] = next
      if (valid[y * stride + x]) next = x
    }
    if (next >= 0) filledRows.push(y)
    let left = -1
    for (let x = 0; x <= maxX; x++) {
      const i = y * stride + x
      if (valid[i]) {
        left = x
        above[x] = y
        continue
      }
      const horizontal = sampleSpan(x, left, right[x], y * width, 1)
      const vertical = sampleSpan(y, above[x], below[i], x, width)
      const weight = horizontal.weight + vertical.weight
      if (!weight) {
        data[(y * width + x) * 4 + 3] = 0
        continue
      }
      for (let c = 0; c < 3; c++) {
        const h = source[horizontal.a * 4 + c] * (1 - horizontal.ratio) + source[horizontal.b * 4 + c] * horizontal.ratio
        const v = source[vertical.a * 4 + c] * (1 - vertical.ratio) + source[vertical.b * 4 + c] * vertical.ratio
        data[(y * width + x) * 4 + c] = (h * horizontal.weight + v * vertical.weight) / weight
      }
      data[(y * width + x) * 4 + 3] = 255
    }
  }
  let row = 0
  for (let y = 0; y < height; y++) {
    while (row + 1 < filledRows.length && y - filledRows[row] > filledRows[row + 1] - y) row++
    if (row >= filledRows.length) break
    for (let x = 0; x <= maxX; x++) {
      const i = (y * width + x) * 4
      if (data[i + 3] === 255 || valid[y * stride + x]) continue
      const donor = (filledRows[row] * width + x) * 4
      data.copyWithin(i, donor, donor + 4)
    }
  }
}

function sampleSpan(p: number, before: number, after: number, offset: number, step: number) {
  if (before < 0 && after < 0) return { a: 0, b: 0, ratio: 0, weight: 0 }
  if (before < 0 || after < 0) {
    const sample = Math.max(before, after)
    const index = offset + sample * step
    // Prefer interpolation when both edges are present in the other direction.
    return { a: index, b: index, ratio: 0, weight: 1 / (4 * (1 + Math.abs(p - sample)) ** 2) }
  }
  return {
    a: offset + before * step,
    b: offset + after * step,
    ratio: (p - before) / (after - before),
    weight: 1 / (after - before) ** 2,
  }
}
