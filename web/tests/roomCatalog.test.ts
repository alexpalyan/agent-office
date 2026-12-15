import { describe, expect, it } from 'vitest'
import { OFFICE_ROOM, ROOMS } from '../src/rooms'
import { buildRoomCatalog, getRoom, pruneRoomCatalog, worklaneRoomId } from '../src/roomCatalog'
import type { WorklaneInfo } from '../src/types'

const lane = (id: string, order: number): WorklaneInfo => ({ id, order, isFocused: false, room: `Project ${order}`, paneCount: 1 })

describe('Worklane room catalog', () => {
  it('preserves room object identity when the Worklane catalog is unchanged', () => {
    const first = buildRoomCatalog([lane('wl-a', 1), lane('wl-b', 2)])
    const second = buildRoomCatalog([lane('wl-a', 1), lane('wl-b', 2)], first)
    expect(second.get(worklaneRoomId('wl-a'))).toBe(first.get(worklaneRoomId('wl-a')))
    expect(second.get(worklaneRoomId('wl-b'))).toBe(first.get(worklaneRoomId('wl-b')))
  })

  it('creates independent physical rooms from the immutable office template', () => {
    const catalog = buildRoomCatalog([lane('wl-a', 1), lane('wl-b', 2)])
    const a = getRoom(worklaneRoomId('wl-a'), catalog)
    const b = getRoom(worklaneRoomId('wl-b'), catalog)
    expect(a).toMatchObject({ id: 'worklane:wl-a', worklaneId: 'wl-a', name: 'Room 1', description: 'Project 1' })
    expect(a.furniture).toEqual(ROOMS[OFFICE_ROOM].furniture)
    expect(a.agentSpots).toEqual(ROOMS[OFFICE_ROOM].agentSpots)
    expect(a.furniture).not.toBe(ROOMS[OFFICE_ROOM].furniture)
    expect(a.furniture).not.toBe(b.furniture)
    a.furniture[0].x++
    expect(ROOMS[OFFICE_ROOM].furniture[0].x).not.toBe(a.furniture[0].x)
  })

  it('retains retired definitions until their room is empty', () => {
    const old = buildRoomCatalog([lane('wl-a', 1)])
    const retired = buildRoomCatalog([], old)
    expect(retired.has(worklaneRoomId('wl-a'))).toBe(true)
    expect(pruneRoomCatalog(retired, new Set(), new Set()).has(worklaneRoomId('wl-a'))).toBe(false)
    expect(pruneRoomCatalog(retired, new Set(), new Set([worklaneRoomId('wl-a')])).has(worklaneRoomId('wl-a'))).toBe(true)
  })
})
