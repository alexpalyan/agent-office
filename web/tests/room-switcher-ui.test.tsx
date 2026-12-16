// @vitest-environment jsdom
import React from 'react'
import { cleanup, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import RoomSwitcher from '../src/components/RoomSwitcher'
import { switcherModel } from '../src/roomSwitcher'
import { openRoomSet } from '../src/roomAccess'
import { OFFICE_ROOM } from '../src/rooms'

vi.mock('../src/i18n', async importOriginal => {
  const actual = await importOriginal<typeof import('../src/i18n')>()
  return { ...actual, useT: () => (key: string) => key }
})

afterEach(cleanup)

describe('RoomSwitcher Worklane squares', () => {
  it('puts Worklanes and physical rooms in one row, with compact visible labels and full accessible names', () => {
    const rooms = switcherModel([], {
      open: openRoomSet(undefined, true),
      view: OFFICE_ROOM,
      worklanes: [{ id: 'lane-a', order: 3, isFocused: false, room: 'Design · client', paneCount: 1 }],
    })
    render(<RoomSwitcher rooms={rooms} onSelect={vi.fn()} onSelectWorklane={vi.fn()} />)

    const row = screen.getByTestId('room-switcher').querySelector('.plan-row')!
    expect(row.querySelectorAll('.plan-room')).toHaveLength(rooms.filter(room => room.place === 'room').length)
    expect(screen.queryByRole('group', { name: 'worklane-row' })).toBeNull()
    const lane = screen.getByRole('button', { name: /Room 3, Design · client/ })
    expect(lane.querySelector('.plan-name')?.textContent).toBe('Room 3')
    expect(lane.getAttribute('title')).toContain('Design · client')
    expect(row.contains(lane)).toBe(true)
  })

  it('renders the unchanged physical room row when Zentty has no Worklanes', () => {
    const rooms = switcherModel([], { open: openRoomSet(undefined, true), view: OFFICE_ROOM })
    render(<RoomSwitcher rooms={rooms} onSelect={vi.fn()} onSelectWorklane={vi.fn()} />)
    expect(screen.getAllByRole('button', { name: /people|empty/ })).toHaveLength(rooms.length)
    expect(screen.queryByText(/Openspace/i)).toBeNull()
  })
})
