import { describe, expect, it } from 'vitest'
import { officeAuthHeaders } from '../src/officeAuth'

describe('officeAuthHeaders', () => {
  it('sends the UI token on loopback when available, never the office token', () => {
    expect(officeAuthHeaders({
      loc: { protocol: 'http:', hostname: '127.0.0.1' },
      uiToken: 'ui-token',
      officeToken: 'office-token',
    })).toEqual({ Authorization: 'Bearer ui-token' })
    expect(officeAuthHeaders({
      loc: { protocol: 'http:', hostname: 'localhost' },
      uiToken: null,
      officeToken: 'office-token',
    })).toEqual({})
  })

  it('keeps the proxy fallback and phone-only secret behavior', () => {
    const proxy = { protocol: 'https:', hostname: 'office.example' }
    expect(officeAuthHeaders({ loc: proxy, method: 'GET', uiToken: null, officeToken: 'office-token' }))
      .toEqual({ Authorization: 'Bearer office-token' })
    expect(officeAuthHeaders({ loc: proxy, method: 'POST', uiToken: null, officeToken: 'office-token' }))
      .toEqual({})
    expect(officeAuthHeaders({
      loc: { protocol: 'https:', hostname: '192.168.1.5' },
      uiToken: 'ui-token',
      officeToken: 'office-token',
      phoneSecret: 'phone-secret',
    })).toEqual({ Authorization: 'Bearer phone-secret' })
  })
})
