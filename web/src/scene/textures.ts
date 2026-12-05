/**
 * textures.ts — Resilient PixiJS v8 texture loading with retry/backoff
 * matching ResilientImg (3 s delay, up to 5 attempts) and nearest-neighbor
 * scaling for pixel-art sprites. Also tracks room/theme textures so unused
 * ones can be unloaded on theme or room change.
 */

import { Assets, Texture } from 'pixi.js'

const RETRY_DELAY_MS = 3000
const MAX_ATTEMPTS = 5

const inflight = new Map<string, Promise<Texture | null>>()
const loadedTextures = new Map<string, Texture>()

function wait(ms: number): Promise<void> {
  return new Promise(resolve => setTimeout(resolve, ms))
}

/**
 * Load a texture by URL with up to MAX_ATTEMPTS retries.
 * @param url Asset URL (e.g. '/sprites/characters/Claude-1-front-left.png')
 * @param pixelated Set scaleMode to 'nearest' (default true for sprites)
 */
export function loadTexture(url: string, pixelated = true): Promise<Texture | null> {
  const existing = loadedTextures.get(url)
  if (existing && !existing.destroyed) return Promise.resolve(existing)

  const pending = inflight.get(url)
  if (pending) return pending

  const promise = (async () => {
    for (let attempt = 1; attempt <= MAX_ATTEMPTS; attempt++) {
      try {
        const tex = await Assets.load<Texture>({
          src: url,
          data: { scaleMode: pixelated ? 'nearest' : 'linear' },
        })
        if (tex && !tex.destroyed) {
          tex.source.scaleMode = pixelated ? 'nearest' : 'linear'
          loadedTextures.set(url, tex)
          inflight.delete(url)
          return tex
        }
      } catch {
        if (attempt < MAX_ATTEMPTS) {
          await wait(RETRY_DELAY_MS)
        }
      }
    }
    inflight.delete(url)
    return null
  })()

  inflight.set(url, promise)
  return promise
}

/** Synchronously return an already-loaded texture, or null. */
export function getCachedTexture(url: string): Texture | null {
  const tex = loadedTextures.get(url)
  return tex && !tex.destroyed ? tex : null
}

/** Unload a texture from GPU memory (used when switching rooms). */
export function unloadTexture(url: string): void {
  const tex = loadedTextures.get(url)
  if (!tex) return
  loadedTextures.delete(url)
  void Assets.unload(url).catch(() => {})
}
