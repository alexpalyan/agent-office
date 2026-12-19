// @vitest-environment jsdom
import React from 'react'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import HireDialog from '../src/components/HireDialog'
import type { HireOptions } from '../src/hire'

const { hireAgentMock, loadHireOptionsMock } = vi.hoisted(() => ({ hireAgentMock: vi.fn(), loadHireOptionsMock: vi.fn() }))
vi.mock('../src/hire', () => ({ hireAgent: hireAgentMock, loadHireOptions: loadHireOptionsMock }))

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
const element = (onClose: () => void, onHired: () => void, hireOptions = options, onOptionsUpdate = vi.fn()) =>
  React.createElement(HireDialog, { options: hireOptions, onClose, onHired, onOptionsUpdate })

describe('HireDialog focus and submitted choices', () => {
  afterEach(() => { cleanup(); vi.useRealTimers() })

  beforeEach(() => {
    hireAgentMock.mockReset().mockResolvedValue({ launchId: 'launch-id' })
    loadHireOptionsMock.mockReset()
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

  it('preserves available choices, task, and focus when refreshed options arrive', async () => {
    const initial: HireOptions = {
      ...options,
      modelsRefreshing: true,
      agents: options.agents.map(agent => agent.id !== 'agy' ? agent : {
        ...agent,
        models: [...agent.models, { id: 'gemini-helium', name: 'Gemini Helium', efforts: ['low', 'high'], defaultEffort: 'low' }],
      }),
    }
    const refreshed: HireOptions = {
      ...initial,
      modelsRefreshing: false,
      agents: initial.agents.map(agent => agent.id !== 'agy' ? agent : {
        ...agent,
        models: agent.models.map(model => model.id !== 'gemini-helium' ? model : {
          ...model, efforts: ['low', 'medium'], defaultEffort: 'medium',
        }),
      }),
    }
    const update = vi.fn()
    const view = render(element(() => {}, () => {}, initial, update))
    const dialog = screen.getByRole('dialog')
    let selects = dialog.querySelectorAll('select')
    fireEvent.change(selects[0], { target: { value: 'agy' } })
    fireEvent.change(dialog.querySelectorAll('select')[1], { target: { value: 'gemini-helium' } })
    fireEvent.change(dialog.querySelectorAll('select')[2], { target: { value: 'high' } })
    fireEvent.change(dialog.querySelectorAll('select')[3], { target: { value: 'reviewer' } })
    fireEvent.change(screen.getByRole('textbox'), { target: { value: 'keep this task' } })
    screen.getByRole('textbox').focus()

    view.rerender(element(() => {}, () => {}, refreshed, update))
    selects = dialog.querySelectorAll('select')
    expect((selects[0] as HTMLSelectElement).value).toBe('agy')
    expect((selects[1] as HTMLSelectElement).value).toBe('gemini-helium')
    expect((selects[2] as HTMLSelectElement).value).toBe('medium')
    expect((selects[3] as HTMLSelectElement).value).toBe('reviewer')
    expect((screen.getByRole('textbox') as HTMLTextAreaElement).value).toBe('keep this task')
    expect(document.activeElement).toBe(screen.getByRole('textbox'))

    fireEvent.submit(dialog.querySelector('form')!)
    await waitFor(() => expect(hireAgentMock).toHaveBeenCalledWith({
      agent: 'agy', model: 'gemini-helium', effort: 'medium', role: 'reviewer', task: 'keep this task', worklaneId: options.worklaneId,
    }))
  })

  it('selects the first available model when refresh removes the selected model', async () => {
    const initial: HireOptions = {
      ...options,
      modelsRefreshing: true,
      agents: options.agents.map(agent => agent.id !== 'agy' ? agent : {
        ...agent, models: [...agent.models, { id: 'gemini-helium', name: 'Gemini Helium', efforts: ['low', 'high'], defaultEffort: 'low' }],
      }),
    }
    const refreshed: HireOptions = {
      ...initial,
      modelsRefreshing: false,
      agents: initial.agents.map(agent => agent.id !== 'agy' ? agent : { ...agent, models: [agent.models[0]] }),
    }
    const view = render(element(() => {}, () => {}, initial))
    let selects = screen.getByRole('dialog').querySelectorAll('select')
    fireEvent.change(selects[0], { target: { value: 'agy' } })
    fireEvent.change(screen.getByRole('dialog').querySelectorAll('select')[1], { target: { value: 'gemini-helium' } })
    view.rerender(element(() => {}, () => {}, refreshed))
    selects = screen.getByRole('dialog').querySelectorAll('select')
    expect((selects[1] as HTMLSelectElement).value).toBe('default')
    fireEvent.submit(screen.getByRole('dialog').querySelector('form')!)
    await waitFor(() => expect(hireAgentMock).toHaveBeenCalledWith({
      agent: 'agy', model: 'default', effort: '', role: 'developer', task: '', worklaneId: options.worklaneId,
    }))
  })

  it('polls the same Worklane until models finish refreshing and ignores another Worklane', async () => {
    vi.useFakeTimers()
    const update = vi.fn()
    const worklaneId = options.worklaneId!
    loadHireOptionsMock
      .mockResolvedValueOnce({ ...options, worklaneId: 'wl_aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa', modelsRefreshing: false })
      .mockResolvedValueOnce({ ...options, worklaneId, modelsRefreshing: false })
    render(element(() => {}, () => {}, { ...options, modelsRefreshing: true }, update))
    await vi.advanceTimersByTimeAsync(1500)
    expect(loadHireOptionsMock).toHaveBeenNthCalledWith(1, worklaneId, expect.any(AbortSignal))
    expect(update).not.toHaveBeenCalled()
    await vi.advanceTimersByTimeAsync(1500)
    expect(loadHireOptionsMock).toHaveBeenCalledTimes(2)
    expect(update).toHaveBeenCalledOnce()
    expect(update).toHaveBeenCalledWith(expect.objectContaining({ worklaneId, modelsRefreshing: false }))
    await vi.advanceTimersByTimeAsync(3000)
    expect(loadHireOptionsMock).toHaveBeenCalledTimes(2)
  })

  it('stops polling after twelve seconds and aborts an in-flight poll on close', async () => {
    vi.useFakeTimers()
    loadHireOptionsMock.mockRejectedValue(new Error('temporary'))
    const update = vi.fn()
    const view = render(element(() => {}, () => {}, { ...options, modelsRefreshing: true }, update))
    await vi.advanceTimersByTimeAsync(12_000)
    const callsAtDeadline = loadHireOptionsMock.mock.calls.length
    expect(callsAtDeadline).toBeGreaterThan(0)
    expect(screen.getByRole('dialog')).toBeTruthy()
    await vi.advanceTimersByTimeAsync(3000)
    expect(loadHireOptionsMock).toHaveBeenCalledTimes(callsAtDeadline)
    view.unmount()

    let resolveRequest: ((value: HireOptions) => void) | undefined
    let requestSignal: AbortSignal | undefined
    loadHireOptionsMock.mockReset().mockImplementation((_worklane: string, signal: AbortSignal) => {
      requestSignal = signal
      return new Promise(resolve => { resolveRequest = resolve })
    })
    const onOptionsUpdate = vi.fn()
    const closing = render(element(() => {}, () => {}, { ...options, modelsRefreshing: true }, onOptionsUpdate))
    await vi.advanceTimersByTimeAsync(1500)
    closing.unmount()
    expect(requestSignal?.aborted).toBe(true)
    resolveRequest?.({ ...options, modelsRefreshing: false })
    await Promise.resolve()
    expect(onOptionsUpdate).not.toHaveBeenCalled()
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
