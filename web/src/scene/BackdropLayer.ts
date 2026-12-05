/**
 * BackdropLayer — day and night room background sprites crossfaded by night opacity.
 * When a non-office room has no art (?rooms=all / ?helper), leaves the canvas
 * transparent so the SVG RoomBackdrop underneath shows through.
 *
 * Room textures are kept cached (5 rooms x day/night x 2 themes) rather than
 * unloaded on switch so switching rooms never destroys a texture still in use.
 */

import { ColorMatrixFilter, Container, Sprite, Texture } from 'pixi.js'
import { WORLD_W, WORLD_H } from './coords'
import { loadTexture } from './textures'

export class BackdropLayer extends Container {
  private daySprite: Sprite
  private nightSprite: Sprite
  private currentDayUrl: string | null = null
  private currentNightUrl: string | null = null
  private loadSeq = 0

  constructor(private readonly textureLoader = loadTexture) {
    super()
    this.daySprite = new Sprite()
    this.nightSprite = new Sprite()
    this.daySprite.width = WORLD_W
    this.daySprite.height = WORLD_H
    this.nightSprite.width = WORLD_W
    this.nightSprite.height = WORLD_H
    this.daySprite.visible = false
    this.nightSprite.visible = false
    this.addChild(this.daySprite, this.nightSprite)
  }

  setTint(day: number, night: number): void {
    this.daySprite.tint = day
    this.nightSprite.tint = night
  }

  setWarmWhiteBalance(enabled: boolean): void {
    const matrix = [
      1.18, 0, 0, 0, 0,
      0, 0.98, 0, 0, 0,
      0, 0, 0.82, 0, 0,
      0, 0, 0, 1, 0,
    ]
    const filter = () => {
      const result = new ColorMatrixFilter()
      result.matrix = matrix as unknown as typeof result.matrix
      return result
    }
    this.daySprite.filters = enabled ? [filter()] : null
    this.nightSprite.filters = enabled ? [filter()] : null
  }

  update(dayUrl: string | null, nightUrl: string | null, nightOpacity: number): void {
    const clampedNight = Math.max(0, Math.min(1, nightOpacity))
    this.nightSprite.alpha = clampedNight

    if (dayUrl === this.currentDayUrl && nightUrl === this.currentNightUrl) {
      this.daySprite.visible = !!dayUrl && this.daySprite.texture !== Texture.EMPTY
      this.nightSprite.visible = !!nightUrl && this.nightSprite.texture !== Texture.EMPTY && clampedNight > 0
      return
    }

    this.currentDayUrl = dayUrl
    this.currentNightUrl = nightUrl

    const seq = ++this.loadSeq
    if (!dayUrl || !nightUrl) {
      this.daySprite.visible = false
      this.nightSprite.visible = false
      this.daySprite.texture = Texture.EMPTY
      this.nightSprite.texture = Texture.EMPTY
      return
    }

    void Promise.all([this.textureLoader(dayUrl, false), this.textureLoader(nightUrl, false)]).then(([dayTex, nightTex]) => {
      if (seq !== this.loadSeq || this.destroyed) return
      if (dayTex && !dayTex.destroyed) {
        this.daySprite.texture = dayTex
        this.daySprite.width = WORLD_W
        this.daySprite.height = WORLD_H
        this.daySprite.visible = true
      }
      if (nightTex && !nightTex.destroyed) {
        this.nightSprite.texture = nightTex
        this.nightSprite.width = WORLD_W
        this.nightSprite.height = WORLD_H
        this.nightSprite.visible = this.nightSprite.alpha > 0
      }
    })
  }
}
