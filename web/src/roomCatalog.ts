/** Runtime Worklane rooms, derived from (and never written into) static ROOMS. */

import type { WorklaneInfo } from './types'
import { HUB_ROOM, OFFICE_ROOM, ROOM_IDS, ROOMS, doorTo, type AgentSpot, type Room, type RoomId, type StaticRoomId, type WorklaneRoomId } from './rooms'

export type RoomCatalog = ReadonlyMap<RoomId, Room>

export function worklaneRoomId(worklaneId: string): WorklaneRoomId {
  return `worklane:${encodeURIComponent(worklaneId)}`
}

export function worklaneRoomName(order: number): string {
  return `Room ${order}`
}

export function isWorklaneRoomId(id: RoomId): id is WorklaneRoomId {
  return id.startsWith('worklane:')
}

export function roomIds(catalog?: RoomCatalog): RoomId[] {
  return [...ROOM_IDS, ...(catalog ? [...catalog.keys()].filter(isWorklaneRoomId) : [])]
}

export function getRoom(id: RoomId, catalog?: RoomCatalog): Room {
  if (isWorklaneRoomId(id)) {
    const room = catalog?.get(id)
    if (!room) throw new Error(`Unknown Worklane room: ${id}`)
    return room
  }
  return ROOMS[id as StaticRoomId]
}

export function isOfficeLayoutRoom(id: RoomId, catalog?: RoomCatalog): boolean {
  return id === OFFICE_ROOM || (isWorklaneRoomId(id) && (!catalog || catalog.has(id)))
}

export function doorToRoom(from: RoomId, to: RoomId, catalog?: RoomCatalog): { x: number; y: number } | null {
  if (from === HUB_ROOM && isWorklaneRoomId(to)) return doorTo(HUB_ROOM, OFFICE_ROOM)
  if (isWorklaneRoomId(from) && to === HUB_ROOM) return doorTo(OFFICE_ROOM, HUB_ROOM)
  return getRoom(from, catalog).connections.find(connection => connection.toRoom === to)?.position ?? null
}

export function findSpotInRoom(roomId: RoomId, spotId: string | undefined, catalog?: RoomCatalog): { room: RoomId; spot: AgentSpot } | null {
  if (!spotId) return null
  const spot = getRoom(roomId, catalog).agentSpots.find(candidate => candidate.id === spotId)
  return spot ? { room: roomId, spot } : null
}

export function getFreeSpotInRoom(roomId: RoomId, taken: ReadonlySet<string>, type?: AgentSpot['type'], catalog?: RoomCatalog): AgentSpot | null {
  return getRoom(roomId, catalog).agentSpots.find(spot => (!type || spot.type === type) && !taken.has(spot.id)) ?? null
}

/** Build active rooms while retaining removed-room definitions needed by agents still exiting. */
export function buildRoomCatalog(worklanes: readonly WorklaneInfo[], previous?: RoomCatalog): Map<RoomId, Room> {
  const catalog = new Map<RoomId, Room>()
  const activeIds = new Set(worklanes.map(lane => lane.id))
  for (const [id, room] of previous ?? []) {
    if (isWorklaneRoomId(id) && room.worklaneId && !activeIds.has(room.worklaneId)) catalog.set(id, room)
  }
  const template = ROOMS[OFFICE_ROOM]
  for (const lane of worklanes) {
    const id = worklaneRoomId(lane.id)
    const roomName = worklaneRoomName(lane.order)
    const existing = previous?.get(id)
    if (existing?.worklaneId === lane.id && existing.name === roomName && existing.description === lane.room) {
      catalog.set(id, existing)
      continue
    }
    const clone: Room = {
      ...template,
      id,
      name: roomName,
      description: lane.room,
      worklaneId: lane.id,
      furniture: template.furniture.map(item => ({ ...item })),
      connections: template.connections.map(connection => ({ ...connection, position: { ...connection.position }, door: connection.door ? { ...connection.door } : undefined })),
      agentSpots: template.agentSpots.map(spot => ({ ...spot })),
      entryPoint: { ...template.entryPoint },
      walkableArea: template.walkableArea?.map(point => ({ ...point })),
      waypoints: template.waypoints?.map(point => ({ ...point, connections: [...point.connections] })),
      landmarks: template.landmarks?.map(landmark => ({ ...landmark })),
    }
    catalog.set(id, clone)
  }
  return catalog
}

/** Drop retired rooms only after no agent or transfer can still refer to them. */
export function pruneRoomCatalog(catalog: RoomCatalog, liveWorklaneIds: ReadonlySet<string>, occupiedRoomIds: ReadonlySet<RoomId>): Map<RoomId, Room> {
  return new Map([...catalog].filter(([id, room]) => !isWorklaneRoomId(id) || liveWorklaneIds.has(room.worklaneId ?? '') || occupiedRoomIds.has(id)))
}
