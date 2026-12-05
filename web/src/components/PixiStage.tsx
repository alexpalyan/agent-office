/**
 * PixiStage — thin React wrapper that mounts OfficeScene into .room-container
 * and forwards non-60fps props and external store updates without re-rendering
 * the canvas on every animation frame.
 */

import React, { useEffect, useRef, useSyncExternalStore } from 'react'
import { OfficeScene, type OfficeSceneProps } from '../scene/OfficeScene'
import { useTaskBoards } from '../taskBoard'
import { useIncident } from '../incident'
import { probeIncidentAssets, subscribeIncidentAssets } from '../incidentAssets'
import { useSeasonArt } from '../season'
import { useWalkFrames } from '../walk'
import { useMainCast } from '../mainCast'
import { currentLanguage, subscribeLanguage } from '../i18n'

type PixiStageProps = Omit<
  OfficeSceneProps,
  'incident' | 'incidentAssetTick' | 'taskBoards' | 'seasonTick' | 'walkTick' | 'castTick' | 'language'
>

let incidentAssetVersion = 0
const subscribeAssetTick = (cb: () => void) =>
  subscribeIncidentAssets(() => {
    incidentAssetVersion++
    cb()
  })

const PixiStage: React.FC<PixiStageProps> = props => {
  const hostRef = useRef<HTMLDivElement>(null)
  const sceneRef = useRef<OfficeScene | null>(null)

  const incident = useIncident()
  const incidentAssetTick = useSyncExternalStore(subscribeAssetTick, () => incidentAssetVersion, () => incidentAssetVersion)
  const taskBoards = useTaskBoards()
  const seasonTick = useSeasonArt()
  const walkTick = useWalkFrames()
  const castTick = useMainCast()
  const language = useSyncExternalStore(subscribeLanguage, currentLanguage, currentLanguage)

  const fullProps: OfficeSceneProps = {
    ...props,
    incident,
    incidentAssetTick,
    taskBoards,
    seasonTick,
    walkTick,
    castTick,
    language,
  }

  useEffect(() => {
    void probeIncidentAssets()
  }, [])

  useEffect(() => {
    const el = hostRef.current
    if (!el) return
    const scene = new OfficeScene(fullProps)
    sceneRef.current = scene
    void scene.mount(el)

    const observer = typeof ResizeObserver === 'function'
      ? new ResizeObserver(entries => {
          const entry = entries[0]
          if (entry) scene.resize(entry.contentRect.width, entry.contentRect.height)
        })
      : null
    observer?.observe(el)

    return () => {
      observer?.disconnect()
      scene.destroy()
      sceneRef.current = null
    }
  // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [])

  useEffect(() => {
    sceneRef.current?.update(fullProps)
  })

  return (
    <div
      ref={hostRef}
      className="pixi-stage"
      style={{ position: 'absolute', inset: 0, width: '100%', height: '100%' }}
    />
  )
}

export default PixiStage
