import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import axios from 'axios'
import type { AxiosInstance } from 'axios'

vi.mock('@/i18n', () => ({
  getLocale: () => 'zh-CN',
}))

const NONCE = 'N0nce_value-abcdefghijklmnopqrstuvwxyz01234'

type FakeLocation = { pathname: string; search: string; href: string; origin: string }

describe('API client session-expired login redirect', () => {
  let apiClient: AxiosInstance
  const originalLocation = window.location
  let fakeLocation: FakeLocation

  function setLocation(pathname: string, search = '') {
    fakeLocation = { pathname, search, href: `${pathname}${search}`, origin: 'http://localhost' }
    Object.defineProperty(window, 'location', { value: fakeLocation, writable: true, configurable: true })
  }

  function reject401() {
    return vi.fn().mockRejectedValueOnce({
      response: { status: 401, data: { code: 'TOKEN_EXPIRED', message: 'Token expired' } },
      config: { url: '/user/external-login/ticket', headers: { Authorization: 'Bearer expired-token' } },
      code: 'ERR_BAD_REQUEST',
    })
  }

  beforeEach(async () => {
    expect(NONCE).toHaveLength(43)
    localStorage.clear()
    sessionStorage.clear()
    vi.resetModules()
    const mod = await import('@/api/client')
    apiClient = mod.apiClient
  })

  afterEach(() => {
    Object.defineProperty(window, 'location', { value: originalLocation, writable: true, configurable: true })
    vi.restoreAllMocks()
  })

  describe('without a refresh token', () => {
    beforeEach(() => {
      localStorage.setItem('auth_token', 'expired-token')
      localStorage.setItem('auth_user', JSON.stringify({ id: 7 }))
    })

    it('a late 401 from a replaced session (B signed in without a refresh token) keeps B', async () => {
      setLocation('/external-login', `?nonce=${NONCE}`)
      // The request was sent with A's token; another tab has since signed in as B.
      localStorage.setItem('auth_token', 'token-b')
      localStorage.setItem('auth_user', JSON.stringify({ id: 8 }))
      apiClient.defaults.adapter = reject401()

      await expect(apiClient.post('/user/external-login/ticket', { nonce: NONCE })).rejects.toMatchObject({
        status: 401,
        code: 'AUTH_SESSION_CHANGED',
      })
      expect(localStorage.getItem('auth_token')).toBe('token-b')
      expect(JSON.parse(localStorage.getItem('auth_user') || 'null')).toEqual({ id: 8 })
      expect(fakeLocation.href).toBe(`/external-login?nonce=${NONCE}`)
    })

    it('rebuilds the redirect from the validated nonce only on /external-login', async () => {
      setLocation('/external-login', `?nonce=${NONCE}&extra=leak&code=secret`)
      apiClient.defaults.adapter = reject401()

      await expect(apiClient.post('/user/external-login/ticket', { nonce: NONCE })).rejects.toBeDefined()

      expect(fakeLocation.href).toBe(
        `/login?redirect=${encodeURIComponent(`/external-login?nonce=${NONCE}`)}`,
      )
      expect(fakeLocation.href).not.toContain('leak')
      expect(fakeLocation.href).not.toContain('secret')
    })

    it.each([
      ['an invalid nonce', `?nonce=short`],
      ['a repeated nonce', `?nonce=${NONCE}&nonce=${NONCE}`],
      ['no nonce', ''],
    ])('falls back to plain /login for %s', async (_name, search) => {
      setLocation('/external-login', search)
      apiClient.defaults.adapter = reject401()

      await expect(apiClient.get('/user/profile')).rejects.toBeDefined()
      expect(fakeLocation.href).toBe('/login')
    })

    it('keeps plain /login on other pages (no query is copied)', async () => {
      setLocation('/reset-password', `?token=reset-secret&nonce=${NONCE}`)
      apiClient.defaults.adapter = reject401()

      await expect(apiClient.get('/user/profile')).rejects.toBeDefined()
      expect(fakeLocation.href).toBe('/login')
    })
  })

  describe('when the token refresh is rejected', () => {
    beforeEach(() => {
      localStorage.setItem('auth_token', 'expired-token')
      localStorage.setItem('refresh_token', 'refresh-token')
      localStorage.setItem('auth_user', JSON.stringify({ id: 7 }))
    })

    async function rejectRefresh() {
      const refresh = await import('@/api/tokenRefresh')
      vi.spyOn(refresh, 'refreshAuthTokens').mockRejectedValueOnce(
        Object.assign(new axios.AxiosError('Refresh rejected'), { response: { status: 401 } }),
      )
    }

    it('rebuilds the nonce redirect on /external-login', async () => {
      setLocation('/external-login', `?nonce=${NONCE}&other=1`)
      await rejectRefresh()
      apiClient.defaults.adapter = reject401()

      await expect(apiClient.post('/user/external-login/ticket', { nonce: NONCE })).rejects.toMatchObject({
        code: 'TOKEN_REFRESH_FAILED',
      })
      expect(fakeLocation.href).toBe(
        `/login?redirect=${encodeURIComponent(`/external-login?nonce=${NONCE}`)}`,
      )
    })

    it('uses plain /login on other pages', async () => {
      setLocation('/keys', '?page=2')
      await rejectRefresh()
      apiClient.defaults.adapter = reject401()

      await expect(apiClient.get('/keys')).rejects.toMatchObject({ code: 'TOKEN_REFRESH_FAILED' })
      expect(fakeLocation.href).toBe('/login')
    })
  })
})
