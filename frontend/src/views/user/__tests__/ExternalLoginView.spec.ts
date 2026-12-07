import { flushPromises, mount } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { createMemoryHistory, createRouter, type Router } from 'vue-router'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

const { refreshAuthTokens } = vi.hoisted(() => ({
  refreshAuthTokens: vi.fn(),
}))

vi.mock('@/i18n', () => ({
  getLocale: () => 'zh-CN',
}))

vi.mock('@/api/tokenRefresh', () => ({
  refreshAuthTokens,
}))

vi.mock('vue-i18n', async (importOriginal) => {
  const actual = await importOriginal<typeof import('vue-i18n')>()
  return {
    ...actual,
    useI18n: () => ({ t: (key: string) => key }),
  }
})

import ExternalLoginView from '../ExternalLoginView.vue'
import { apiClient } from '@/api/client'

const NONCE = 'Q2hhbGxlbmdlTm9uY2VfMDEyMzQ1Njc4OWFiY2RlZmc'
function ticketFor(uid: number): string {
  const payload = btoa(JSON.stringify({ v: 1, aud: 'tom-monitor', uid, iat: 1, exp: 61, nonce: 'n', fp: 'f' }))
    .replace(/\+/g, '-')
    .replace(/\//g, '_')
    .replace(/=+$/, '')
  return `${payload}.sig`
}
const redirectFor = (uid: number) => `https://monitor.example.com/sso#ticket=${ticketFor(uid)}`
const REDIRECT_URL = redirectFor(7)

type FakeLocation = {
  pathname: string
  search: string
  href: string
  origin: string
  replace: ReturnType<typeof vi.fn>
}

const originalLocation = window.location
let fakeLocation: FakeLocation

function setFakeLocation(search: string) {
  fakeLocation = {
    pathname: '/external-login',
    search,
    href: `/external-login${search}`,
    origin: 'http://localhost',
    replace: vi.fn(),
  }
  Object.defineProperty(window, 'location', { value: fakeLocation, writable: true, configurable: true })
}

function persistSession(id: number, token = `token-${id}`, refresh?: string) {
  localStorage.setItem('auth_token', token)
  localStorage.setItem('auth_user', JSON.stringify({ id, role: 'user' }))
  if (refresh) localStorage.setItem('refresh_token', refresh)
}

function ok(data: unknown) {
  return { status: 200, statusText: 'OK', headers: {}, config: {}, data: { code: 0, message: 'ok', data } }
}

function httpError(status: number, data: unknown, url = '/user/external-login/ticket') {
  return {
    response: { status, data, headers: {} },
    config: { url, headers: { Authorization: 'Bearer token' } },
    code: 'ERR_BAD_REQUEST',
  }
}

async function mountAt(query: string): Promise<{ wrapper: ReturnType<typeof mount>; router: Router }> {
  setFakeLocation(query)
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [
      { path: '/external-login', component: ExternalLoginView },
      { path: '/:pathMatch(.*)*', component: { template: '<div />' } },
    ],
  })
  await router.push(`/external-login${query}`)
  await router.isReady()
  const wrapper = mount(ExternalLoginView, { global: { plugins: [router] } })
  await flushPromises()
  return { wrapper, router }
}

function messageOf(wrapper: ReturnType<typeof mount>) {
  return wrapper.find('[data-testid="external-login-message"]').text()
}

describe('ExternalLoginView', () => {
  let adapter: ReturnType<typeof vi.fn>

  beforeEach(() => {
    expect(NONCE).toHaveLength(43)
    setActivePinia(createPinia())
    localStorage.clear()
    sessionStorage.clear()
    vi.clearAllMocks()
    adapter = vi.fn()
    apiClient.defaults.adapter = adapter
    persistSession(7)
  })

  afterEach(() => {
    Object.defineProperty(window, 'location', { value: originalLocation, writable: true, configurable: true })
  })

  it.each([
    ['missing', ''],
    ['too short', '?nonce=abc'],
    ['containing +', `?nonce=${NONCE.slice(0, 42)}+`],
    ['repeated', `?nonce=${NONCE}&nonce=${NONCE}`],
  ])('rejects a %s nonce without calling the API', async (_name, query) => {
    const { wrapper } = await mountAt(query)
    expect(adapter).not.toHaveBeenCalled()
    expect(messageOf(wrapper)).toBe('externalLogin.invalidNonce')
    expect(wrapper.find('[data-testid="external-login-retry"]').exists()).toBe(false)
  })

  it('posts only the nonce and replaces the location with redirect_url on success', async () => {
    adapter.mockResolvedValueOnce(ok({ redirect_url: REDIRECT_URL }))
    await mountAt(`?nonce=${NONCE}`)

    expect(adapter).toHaveBeenCalledTimes(1)
    const config = adapter.mock.calls[0][0]
    expect(config.method).toBe('post')
    expect(config.url).toBe('/user/external-login/ticket')
    expect(JSON.parse(config.data)).toEqual({ nonce: NONCE })
    expect(fakeLocation.replace).toHaveBeenCalledWith(REDIRECT_URL)
  })

  it('does not redirect when the persisted account changed while issuing', async () => {
    adapter.mockImplementationOnce(async () => {
      persistSession(8) // another tab switched to account B
      return ok({ redirect_url: REDIRECT_URL })
    })
    const { wrapper } = await mountAt(`?nonce=${NONCE}`)

    expect(fakeLocation.replace).not.toHaveBeenCalled()
    expect(messageOf(wrapper)).toBe('externalLogin.accountChanged')
  })

  it('does not redirect when the ticket was issued for another account (token replaced before the user)', async () => {
    // Another tab's OAuth login wrote token B but has not yet published user B.
    adapter.mockResolvedValueOnce(ok({ redirect_url: redirectFor(8) }))
    const { wrapper } = await mountAt(`?nonce=${NONCE}`)

    expect(fakeLocation.replace).not.toHaveBeenCalled()
    expect(messageOf(wrapper)).toBe('externalLogin.accountChanged')
  })

  it('shows a generic error when the ticket payload cannot be read', async () => {
    adapter.mockResolvedValueOnce(ok({ redirect_url: 'https://monitor.example.com/sso#ticket=%%%.sig' }))
    const { wrapper } = await mountAt(`?nonce=${NONCE}`)

    expect(fakeLocation.replace).not.toHaveBeenCalled()
    expect(messageOf(wrapper)).toBe('externalLogin.failed')
  })

  it('does not redirect when the session was logged out while issuing', async () => {
    adapter.mockImplementationOnce(async () => {
      localStorage.removeItem('auth_user')
      localStorage.removeItem('auth_token')
      return ok({ redirect_url: REDIRECT_URL })
    })
    const { wrapper } = await mountAt(`?nonce=${NONCE}`)

    expect(fakeLocation.replace).not.toHaveBeenCalled()
    expect(messageOf(wrapper)).toBe('externalLogin.accountChanged')
  })

  it('shows "not enabled" for the EXTERNAL_LOGIN_DISABLED reason through the real interceptor', async () => {
    adapter.mockRejectedValueOnce(
      httpError(404, { code: 404, reason: 'EXTERNAL_LOGIN_DISABLED', message: 'external login is disabled' }),
    )
    const { wrapper } = await mountAt(`?nonce=${NONCE}`)

    expect(messageOf(wrapper)).toBe('externalLogin.disabled')
    expect(wrapper.find('[data-testid="external-login-retry"]').exists()).toBe(false)
    expect(fakeLocation.replace).not.toHaveBeenCalled()
  })

  it('treats a plain 404 (older backend without the route) as a generic, retryable error', async () => {
    adapter.mockRejectedValueOnce(httpError(404, '404 page not found'))
    const { wrapper } = await mountAt(`?nonce=${NONCE}`)

    expect(messageOf(wrapper)).toBe('externalLogin.failed')
    expect(wrapper.find('[data-testid="external-login-retry"]').exists()).toBe(true)
  })

  it('shows a retry button on 5xx and retries only when clicked', async () => {
    adapter
      .mockRejectedValueOnce(httpError(500, { code: 500, message: 'internal error' }))
      .mockResolvedValueOnce(ok({ redirect_url: REDIRECT_URL }))
    const { wrapper } = await mountAt(`?nonce=${NONCE}`)

    expect(messageOf(wrapper)).toBe('externalLogin.failed')
    expect(adapter).toHaveBeenCalledTimes(1)
    await flushPromises()
    expect(adapter).toHaveBeenCalledTimes(1) // no automatic retry

    await wrapper.get('[data-testid="external-login-retry"]').trigger('click')
    await flushPromises()

    expect(adapter).toHaveBeenCalledTimes(2)
    expect(fakeLocation.replace).toHaveBeenCalledWith(REDIRECT_URL)
  })

  it('a retry after another tab switched account does not reuse the challenge for the new account', async () => {
    adapter
      .mockRejectedValueOnce(httpError(500, { code: 500, message: 'internal error' }))
      .mockResolvedValueOnce(ok({ redirect_url: redirectFor(8) }))
    const { wrapper } = await mountAt(`?nonce=${NONCE}`)
    expect(messageOf(wrapper)).toBe('externalLogin.failed')

    persistSession(8, 'token-b') // another tab signed in as B
    await wrapper.get('[data-testid="external-login-retry"]').trigger('click')
    await flushPromises()

    expect(adapter).toHaveBeenCalledTimes(1)
    expect(fakeLocation.replace).not.toHaveBeenCalled()
    expect(messageOf(wrapper)).toBe('externalLogin.accountChanged')
  })

  it('shows a retry button on rate limiting and network errors', async () => {
    adapter.mockRejectedValueOnce(httpError(429, { code: 429, message: 'too many requests' }))
    const first = await mountAt(`?nonce=${NONCE}`)
    expect(messageOf(first.wrapper)).toBe('externalLogin.failed')
    expect(first.wrapper.find('[data-testid="external-login-retry"]').exists()).toBe(true)
    first.wrapper.unmount()

    adapter.mockRejectedValueOnce({ code: 'ERR_NETWORK', message: 'Network Error', config: { url: '/x' } })
    const second = await mountAt(`?nonce=${NONCE}`)
    expect(messageOf(second.wrapper)).toBe('externalLogin.failed')
    expect(second.wrapper.find('[data-testid="external-login-retry"]').exists()).toBe(true)
  })

  it('clears the session and returns to login with the nonce when the retried request is still 401', async () => {
    persistSession(7, 'old-token', 'refresh-7')
    refreshAuthTokens.mockImplementationOnce(async () => {
      localStorage.setItem('auth_token', 'new-token')
      return { access_token: 'new-token', refresh_token: 'refresh-7b', expires_in: 3600 }
    })
    adapter
      .mockRejectedValueOnce(httpError(401, { code: 'TOKEN_EXPIRED', message: 'expired' }))
      .mockRejectedValueOnce(httpError(401, { code: 'TOKEN_REVOKED', message: 'revoked' }))
    const { router } = await mountAt(`?nonce=${NONCE}`)

    expect(adapter).toHaveBeenCalledTimes(2)
    expect(fakeLocation.replace).not.toHaveBeenCalled()
    expect(localStorage.getItem('auth_token')).toBeNull()
    expect(localStorage.getItem('auth_user')).toBeNull()
    expect(router.currentRoute.value.path).toBe('/login')
    expect(router.currentRoute.value.query.redirect).toBe(`/external-login?nonce=${NONCE}`)
  })

  it('keeps the session and asks to restart on AUTH_SESSION_CHANGED', async () => {
    persistSession(7, 'token-a', 'refresh-a')
    refreshAuthTokens.mockImplementationOnce(async () => {
      persistSession(8, 'token-b', 'refresh-b') // another tab signed in as B
      throw new Error('stale refresh failed')
    })
    adapter.mockRejectedValueOnce(httpError(401, { code: 'TOKEN_EXPIRED', message: 'expired' }))
    const { wrapper, router } = await mountAt(`?nonce=${NONCE}`)

    expect(messageOf(wrapper)).toBe('externalLogin.accountChanged')
    expect(localStorage.getItem('auth_token')).toBe('token-b')
    expect(JSON.parse(localStorage.getItem('auth_user')!)).toMatchObject({ id: 8 })
    expect(router.currentRoute.value.path).toBe('/external-login')
    expect(fakeLocation.replace).not.toHaveBeenCalled()
  })
})
