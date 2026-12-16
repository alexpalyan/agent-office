import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { hireAgent, loadHireOptions } from '../src/hire'
import { setUiToken } from '../src/permissions'

const UI_TOKEN = 'ab'.repeat(24)
const options = { available: true, agents: [], roles: [] }
const started = { launchId: 'a'.repeat(32), paneId: 'pn_01234567-89ab-cdef-0123-456789abcdef', worklaneId: 'wl_01234567-89ab-cdef-0123-456789abcdef' }

describe('hire API authorization', () => {
  const fetchMock = vi.fn()

  beforeEach(() => {
    setUiToken(null)
    fetchMock.mockReset().mockImplementation(async (input: RequestInfo | URL) => ({
      ok: true,
      json: async () => String(input).includes('/hire/options') ? options : started,
    }))
    vi.stubGlobal('fetch', fetchMock)
  })

  afterEach(() => {
    setUiToken(null)
    vi.unstubAllGlobals()
  })

  it('sends the UI bearer token to /hire/options on loopback', async () => {
    setUiToken(UI_TOKEN)

    await expect(loadHireOptions()).resolves.toEqual(options)

    expect(fetchMock).toHaveBeenCalledWith(
      'http://127.0.0.1:3334/hire/options',
      expect.objectContaining({ headers: { Authorization: `Bearer ${UI_TOKEN}` } }),
    )
  })

  it('sends the UI bearer token to POST /hire', async () => {
    setUiToken(UI_TOKEN)

    await expect(hireAgent({ agent: 'claude', model: 'default', role: 'developer', task: 'hello', worklaneId: started.worklaneId })).resolves.toEqual(started)

    expect(fetchMock).toHaveBeenCalledWith(
      'http://127.0.0.1:3334/hire',
      expect.objectContaining({
        method: 'POST',
        headers: { 'Content-Type': 'application/json', Authorization: `Bearer ${UI_TOKEN}` },
        body: JSON.stringify({ agent: 'claude', model: 'default', role: 'developer', task: 'hello', worklaneId: started.worklaneId }),
      }),
    )
  })

  it('does not send either request until the UI token exists', async () => {
    await expect(loadHireOptions()).rejects.toThrow('unauthorized')
    await expect(hireAgent({ agent: 'claude', model: 'default', role: 'developer', task: 'hello', worklaneId: started.worklaneId })).rejects.toThrow('unauthorized')
    expect(fetchMock).not.toHaveBeenCalled()
  })

  it('requests options for the selected Worklane', async () => {
    setUiToken(UI_TOKEN)
    await loadHireOptions(started.worklaneId)
    expect(fetchMock.mock.calls.at(-1)?.[0]).toBe(`http://127.0.0.1:3334/hire/options?worklaneId=${started.worklaneId}`)
  })
})
