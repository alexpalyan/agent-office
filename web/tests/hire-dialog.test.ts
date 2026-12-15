// @vitest-environment jsdom
import React from 'react'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import HireDialog from '../src/components/HireDialog'
import type { HireOptions } from '../src/hire'

const { hireAgentMock } = vi.hoisted(() => ({ hireAgentMock: vi.fn() }))
vi.mock('../src/hire', () => ({ hireAgent: hireAgentMock }))

const options: HireOptions = {
  available: true,
  room: 'Studio',
  cwd: '/tmp/project',
  worklaneId: 'wl_01234567-89ab-cdef-0123-456789abcdef',
  agents: [
    { id: 'codex', name: 'Codex', models: [
      { id: 'model-a', name: 'Model A', efforts: ['default', 'low', 'high'], defaultEffort: 'low' },
      { id: 'model-b', name: 'Model B', efforts: ['default', 'medium'], defaultEffort: 'medium' },
    ] },
    { id: 'agy', name: 'Antigravity', models: [
      { id: 'default', name: 'Default' },
      { id: 'gemini-4-neon', name: 'Gemini 4 Neon', efforts: ['low', 'medium', 'high'], defaultEffort: 'medium' },
    ] },
  ],
  roles: [{ id: 'developer', name: 'Developer' }, { id: 'reviewer', name: 'Reviewer' }],
}
const element = (onClose: () => void, onHired: () => void) =>
  React.createElement(HireDialog, { options, onClose, onHired })

describe('HireDialog focus and submitted choices', () => {
  afterEach(cleanup)

  beforeEach(() => {
    hireAgentMock.mockReset().mockResolvedValue({ launchId: 'launch-id' })
  })

  it('keeps focus through parent rerenders and posts the selected model and role', async () => {
    const onClose = vi.fn()
    const onHired = vi.fn()
    const view = render(element(onClose, onHired))
    const dialog = screen.getByRole('dialog')
    const selects = dialog.querySelectorAll('select')
    expect(dialog.classList.contains('office-popover')).toBe(true)
    expect(dialog.getAttribute('aria-modal')).toBe('false')
    expect(dialog.querySelectorAll('.hire-location .sp-row')).toHaveLength(2)
    expect(dialog.querySelector('.hire-actions > .sp-segmented')).toBeNull()
    expect(dialog.querySelectorAll('.hire-actions > button')).toHaveLength(2)
    expect(document.activeElement).toBe(selects[0])

    fireEvent.change(selects[1], { target: { value: 'model-b' } })
    expect((selects[2] as HTMLSelectElement).value).toBe('default')
    fireEvent.change(selects[2], { target: { value: 'medium' } })
    selects[3].focus()
    fireEvent.change(selects[3], { target: { value: 'reviewer' } })
    expect(document.activeElement).toBe(selects[3])

    view.rerender(element(() => onClose(), onHired))
    expect(document.activeElement).toBe(selects[3])

    fireEvent.submit(dialog.querySelector('form')!)
    await waitFor(() => expect(hireAgentMock).toHaveBeenCalledWith({
      agent: 'codex', model: 'model-b', effort: 'medium', role: 'reviewer', task: '', worklaneId: options.worklaneId,
    }))
    expect(onHired).toHaveBeenCalledOnce()
  })

  it('hides reasoning without levels and resets to the model default when agent or model changes', () => {
    render(element(() => {}, () => {}))
    const dialog = screen.getByRole('dialog')
    const selects = dialog.querySelectorAll('select')
    expect((selects[2] as HTMLSelectElement).value).toBe('default')
    fireEvent.change(selects[0], { target: { value: 'agy' } })
    expect(dialog.querySelectorAll('select')).toHaveLength(3)
    fireEvent.change(dialog.querySelectorAll('select')[1], { target: { value: 'gemini-4-neon' } })
    expect(dialog.querySelectorAll('select')).toHaveLength(4)
    expect((dialog.querySelectorAll('select')[2] as HTMLSelectElement).value).toBe('medium')
    fireEvent.change(dialog.querySelectorAll('select')[2], { target: { value: 'low' } })
    fireEvent.change(dialog.querySelectorAll('select')[1], { target: { value: 'default' } })
    expect(dialog.querySelectorAll('select')).toHaveLength(3)
    fireEvent.change(dialog.querySelectorAll('select')[0], { target: { value: 'codex' } })
    expect((dialog.querySelectorAll('select')[2] as HTMLSelectElement).value).toBe('default')
  })

  it('uses the latest close callback and does not close while submitting', async () => {
    const latestClose = vi.fn()
    hireAgentMock.mockReturnValue(new Promise(() => {}))
    const view = render(element(() => {}, () => {}))
    view.rerender(element(latestClose, () => {}))
    fireEvent.mouseDown(document.body)
    expect(latestClose).toHaveBeenCalledOnce()
    fireEvent.keyDown(document, { key: 'Escape' })
    expect(latestClose).toHaveBeenCalledTimes(2)
    latestClose.mockClear()
    fireEvent.submit(screen.getByRole('dialog').querySelector('form')!)
    await waitFor(() => expect(hireAgentMock).toHaveBeenCalledOnce())
    fireEvent.keyDown(document, { key: 'Escape' })
    expect(latestClose).not.toHaveBeenCalled()
  })

  it.each([
    ['Cmd+Enter', { metaKey: true }],
    ['Ctrl+Enter', { ctrlKey: true }],
  ])('%s submits once from the task field', async (_label, modifiers) => {
    const onHired = vi.fn()
    render(element(() => {}, onHired))
    fireEvent.keyDown(screen.getByRole('textbox'), { key: 'Enter', ...modifiers })
    await waitFor(() => expect(hireAgentMock).toHaveBeenCalledOnce())
    expect(onHired).toHaveBeenCalledOnce()
  })

  it('keeps Enter as a newline and ignores shortcut submission during IME composition', () => {
    render(element(() => {}, () => {}))
    const task = screen.getByRole('textbox')
    fireEvent.keyDown(task, { key: 'Enter' })
    fireEvent.keyDown(task, { key: 'Enter', metaKey: true, isComposing: true })
    expect(hireAgentMock).not.toHaveBeenCalled()
  })

  it('does not submit the keyboard shortcut again while busy', async () => {
    hireAgentMock.mockReturnValue(new Promise(() => {}))
    render(element(() => {}, () => {}))
    const task = screen.getByRole('textbox')
    fireEvent.keyDown(task, { key: 'Enter', metaKey: true })
    await waitFor(() => expect(hireAgentMock).toHaveBeenCalledOnce())
    fireEvent.keyDown(task, { key: 'Enter', ctrlKey: true })
    expect(hireAgentMock).toHaveBeenCalledOnce()
  })

  it('places the shortcut hint inside the shortened submit button and hides it while busy', async () => {
    hireAgentMock.mockReturnValue(new Promise(() => {}))
    render(element(() => {}, () => {}))
    const submit = screen.getByRole('button', { name: /Start/ })
    const hint = submit.querySelector('kbd.hire-shortcut')
    expect(hint).not.toBeNull()
    expect(hint?.getAttribute('aria-hidden')).toBe('true')
    expect(screen.getByRole('button', { name: 'Cancel' }).querySelector('.hire-shortcut')).toBeNull()

    fireEvent.submit(screen.getByRole('dialog').querySelector('form')!)
    await waitFor(() => expect(hireAgentMock).toHaveBeenCalledOnce())
    expect(screen.getByRole('button', { name: /Opening a panel/ }).querySelector('.hire-shortcut')).toBeNull()
  })
})
