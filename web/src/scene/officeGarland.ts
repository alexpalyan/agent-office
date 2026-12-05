import { Container, Sprite, Texture } from 'pixi.js'
import { loadTexture } from './textures'

const GARLAND_LAYER = '/rooms/decorations/office-autumn-garland-layer.png'
const LAMP_RODS = '/rooms/decorations/office-autumn-garland-rods.png'

export function autumnGarlandTint(night: number): number {
  const amount = Math.max(0, Math.min(1, night))
  return Math.round(255 - amount * 50) * 0x010101
}

/** A precomposed native-resolution pixel layer. Signage is added later by WallLayer. */
export class AutumnGarlandLayer extends Container {
  private loaded = false
  private request = 0

  update(enabled: boolean, night: number): void {
    this.visible = enabled && this.loaded
    const tint = autumnGarlandTint(night)
    for (const child of this.children) {
      if (child instanceof Sprite) child.tint = tint
    }
    if (!enabled) {
      if (!this.loaded) this.request++
      return
    }
    if (this.loaded) return

    const request = ++this.request
    void Promise.all([loadTexture(GARLAND_LAYER), loadTexture(LAMP_RODS)]).then(textures => {
      if (request !== this.request || this.destroyed) return
      const [garlandTexture, rodsTexture] = textures
      for (const texture of textures) {
        if (!texture || texture === Texture.EMPTY) return
      }
      const garland = new Sprite(garlandTexture!)
      garland.position.set(0, 0)
      const rods = new Sprite(rodsTexture!)
      rods.position.set(0, 0)
      this.addChild(garland, rods)
      this.loaded = true
      this.visible = enabled
      this.update(enabled, night)
    })
  }
}
