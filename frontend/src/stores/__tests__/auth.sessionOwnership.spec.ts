import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { createPinia, setActivePinia } from 'pinia'

const { getCurrentUser, login } = vi.hoisted(() => ({
  getCurrentUser: vi.fn(),
  login: vi.fn(),
}))

vi.mock('@/api', () => ({
  authAPI: {
    getCurrentUser,
    login,
    logout: vi.fn(),
    refreshToken: vi.fn(),
  },
  passkeyAPI: {},
  isTotp2FARequired: () => false,
}))

import { isSameSession, shouldClearAuthOnRefreshError, useAuthStore } from '@/stores/auth'

function makeUser(id: number, userType: 'normal' | 'enterprise', username = `user-${id}`) {
  return {
    id,
    username,
    email: `${username}@example.com`,
    role: 'user' as const,
    user_type: userType,
    balance: 0,
    concurrency: 1,
    status: 'active' as const,
    allowed_groups: null,
    balance_notify_enabled: false,
    balance_notify_threshold: null,
    balance_notify_extra_emails: [],
    created_at: '2026-01-01',
    updated_at: '2026-01-01',
  }
}

const userA = makeUser(7, 'enterprise', 'alice')
const userB = makeUser(8, 'normal', 'bob')

function persistSession(token: string, user: unknown) {
  localStorage.setItem('auth_token', token)
  localStorage.setItem('auth_user', JSON.stringify(user))
}

function deferred<T>() {
  let resolve!: (v: T) => void
  let reject!: (e: unknown) => void
  const promise = new Promise<T>((res, rej) => {
    resolve = res
    reject = rej
  })
  return { promise, resolve, reject }
}

describe('auth store response ownership (cross-tab account switch)', () => {
  beforeEach(() => {
    setActivePinia(createPinia())
    localStorage.clear()
    vi.clearAllMocks()
    vi.useFakeTimers()
  })

  afterEach(() => {
    vi.useRealTimers()
  })

  async function startRefreshAsA() {
    persistSession('token-a', userA)
    const pending = deferred<{ data: unknown }>()
    getCurrentUser.mockReturnValueOnce(pending.promise)
    const store = useAuthStore()
    // checkAuth restores A from localStorage and fires a background refresh.
    store.checkAuth()
    expect(getCurrentUser).toHaveBeenCalledTimes(1)
    expect(store.userTypeConfirmed).toBe(false)
    return { store, pending }
  }

  function switchOtherTabToB() {
    persistSession('token-b', userB)
  }

  it('same account: a normal refresh writes the user and confirms the type', async () => {
    persistSession('token-a', userA)
    const updated = { ...userA, username: 'alice-renamed' }
    getCurrentUser.mockResolvedValue({ data: { ...updated, run_mode: 'simple' } })
    const store = useAuthStore()
    store.checkAuth()
    await vi.waitFor(() => expect(store.userTypeConfirmed).toBe(true))

    expect(store.user).toEqual(updated)
    expect(store.isSimpleMode).toBe(true)
    expect(JSON.parse(localStorage.getItem('auth_user')!)).toEqual(updated)
  })

  it("A's late /auth/me success after switching to B is discarded", async () => {
    const { store, pending } = await startRefreshAsA()
    switchOtherTabToB()

    pending.resolve({ data: { ...userA, run_mode: 'simple' } })
    await vi.waitFor(() => expect(getCurrentUser).toHaveBeenCalledTimes(1))
    await Promise.resolve()
    await Promise.resolve()

    expect(localStorage.getItem('auth_token')).toBe('token-b')
    expect(JSON.parse(localStorage.getItem('auth_user')!)).toEqual(userB)
    expect(store.userTypeConfirmed).toBe(false)
    expect(store.isSimpleMode).toBe(false)
  })

  it("A's late 401 after switching to B does not clear B's session", async () => {
    const { store, pending } = await startRefreshAsA()
    switchOtherTabToB()

    pending.reject({ status: 401, code: 'TOKEN_REVOKED', message: 'revoked' })
    await Promise.resolve()
    await Promise.resolve()

    expect(localStorage.getItem('auth_token')).toBe('token-b')
    expect(JSON.parse(localStorage.getItem('auth_user')!)).toEqual(userB)
    expect(store.token).toBe('token-a')
  })

  it('AUTH_SESSION_CHANGED never clears the session', async () => {
    const { store, pending } = await startRefreshAsA()
    switchOtherTabToB()

    pending.reject({ status: 401, code: 'AUTH_SESSION_CHANGED', message: 'changed' })
    await Promise.resolve()
    await Promise.resolve()

    expect(localStorage.getItem('auth_token')).toBe('token-b')
    expect(JSON.parse(localStorage.getItem('auth_user')!)).toEqual(userB)
    expect(store.token).toBe('token-a')

    // Even when the persisted user did not change.
    expect(shouldClearAuthOnRefreshError({ status: 401, code: 'AUTH_SESSION_CHANGED' }, 8)).toBe(false)
  })

  it('a real 401 for the same account still clears the session', async () => {
    persistSession('token-a', userA)
    getCurrentUser.mockRejectedValue({ status: 401, code: 'TOKEN_REVOKED' })
    const store = useAuthStore()
    store.checkAuth()
    await vi.waitFor(() => expect(store.token).toBeNull())

    expect(store.user).toBeNull()
    expect(store.userTypeConfirmed).toBe(false)
    expect(localStorage.getItem('auth_token')).toBeNull()
    expect(localStorage.getItem('auth_user')).toBeNull()
  })

  it('a 401 after the interceptor already removed the token clears local state', async () => {
    const { store, pending } = await startRefreshAsA()
    localStorage.removeItem('auth_token')
    localStorage.removeItem('auth_user')

    pending.reject({ status: 401, code: 'TOKEN_REFRESH_FAILED' })
    await vi.waitFor(() => expect(store.token).toBeNull())
    expect(store.user).toBeNull()
  })

  it('a non-401 failure keeps the type unconfirmed and the session intact', async () => {
    persistSession('token-a', userA)
    getCurrentUser.mockRejectedValue({ status: 500, message: 'boom' })
    const store = useAuthStore()
    store.checkAuth()
    await expect(store.refreshUser()).rejects.toMatchObject({ status: 500 })

    expect(store.userTypeConfirmed).toBe(false)
    expect(store.user?.user_type).toBe('enterprise')
    expect(localStorage.getItem('auth_token')).toBe('token-a')
  })

  it('a login response confirms the user type', async () => {
    login.mockResolvedValue({
      access_token: 'token-a',
      refresh_token: 'refresh-a',
      expires_in: 3600,
      token_type: 'Bearer',
      user: userA,
    })
    const store = useAuthStore()
    await store.login({ email: userA.email, password: 'x' })
    expect(store.userTypeConfirmed).toBe(true)
    expect(store.user?.user_type).toBe('enterprise')
  })

  it('setToken (OAuth): a late /auth/me after another tab signed in as B is not written and does not clear B', async () => {
    const pending = deferred<{ data: unknown }>()
    getCurrentUser.mockReturnValueOnce(pending.promise)
    const store = useAuthStore()
    const established = store.setToken('token-a')
    // Another tab signs in as B while A's /auth/me is in flight.
    persistSession('token-b', userB)
    pending.resolve({ data: { ...userA, run_mode: 'standard' } })

    await expect(established).rejects.toMatchObject({ code: 'AUTH_SESSION_CHANGED' })
    expect(localStorage.getItem('auth_token')).toBe('token-b')
    expect(JSON.parse(localStorage.getItem('auth_user') || 'null')?.id).toBe(userB.id)
    expect(store.userTypeConfirmed).toBe(false)
  })

  it('setToken (OAuth): a late 401 after another tab signed in as B does not clear B', async () => {
    const pending = deferred<{ data: unknown }>()
    getCurrentUser.mockReturnValueOnce(pending.promise)
    const store = useAuthStore()
    const established = store.setToken('token-a')
    persistSession('token-b', userB)
    pending.reject({ status: 401, code: 'TOKEN_REVOKED' })

    await expect(established).rejects.toMatchObject({ code: 'AUTH_SESSION_CHANGED' })
    expect(localStorage.getItem('auth_token')).toBe('token-b')
    expect(JSON.parse(localStorage.getItem('auth_user') || 'null')?.id).toBe(userB.id)
  })

  it('setToken (OAuth): a refresh of its own token during /auth/me is not treated as a switch', async () => {
    getCurrentUser.mockImplementationOnce(async () => {
      // The interceptor refreshed the already-expired OAuth token and retried with it.
      localStorage.setItem('auth_token', 'token-a2')
      return { data: { ...userA, run_mode: 'standard' }, config: { headers: { Authorization: 'Bearer token-a2' } } }
    })
    const store = useAuthStore()
    await store.setToken('token-a')

    expect(store.userTypeConfirmed).toBe(true)
    expect(store.token).toBe('token-a2')
    expect(JSON.parse(localStorage.getItem('auth_user') || 'null')?.id).toBe(userA.id)
  })

  it('setToken (OAuth): without interference the session is established and confirmed', async () => {
    getCurrentUser.mockResolvedValueOnce({ data: { ...userA, run_mode: 'standard' } })
    const store = useAuthStore()
    await store.setToken('token-a')
    expect(store.userTypeConfirmed).toBe(true)
    expect(JSON.parse(localStorage.getItem('auth_user') || 'null')?.id).toBe(userA.id)
  })

  it('accepting a refresh for the persisted account also adopts its token in this tab', async () => {
    persistSession('token-a', userA)
    const store = useAuthStore()
    store.checkAuth()
    await vi.waitFor(() => expect(getCurrentUser).toHaveBeenCalled())
    // Another tab signs in as B; this tab's memory still holds A's token.
    persistSession('token-b', userB)
    getCurrentUser.mockResolvedValueOnce({ data: { ...userB, run_mode: 'standard' } })
    await store.refreshUser()

    expect(store.user?.id).toBe(userB.id)
    expect(store.token).toBe('token-b')
    expect(store.userTypeConfirmed).toBe(true)
  })

  it('a late A /auth/me after B wrote its token but not yet its user is dropped (no token pairing)', async () => {
    persistSession('token-a', userA)
    const store = useAuthStore()
    store.checkAuth()
    await vi.waitFor(() => expect(getCurrentUser).toHaveBeenCalled())
    const pending = deferred<{ data: unknown; config: unknown }>()
    getCurrentUser.mockReturnValueOnce(pending.promise)
    const refreshing = store.refreshUser()
    // Another tab's OAuth login has written token B, but auth_user is still A.
    localStorage.setItem('auth_token', 'token-b')
    pending.resolve({ data: { ...userA, run_mode: 'standard' }, config: { headers: { Authorization: 'Bearer token-a' } } })
    await refreshing

    expect(store.token).toBe('token-a')
    expect(localStorage.getItem('auth_token')).toBe('token-b')
  })

  it('a response retried with a refreshed token is still accepted', async () => {
    persistSession('token-a', userA)
    const store = useAuthStore()
    store.checkAuth()
    await vi.waitFor(() => expect(getCurrentUser).toHaveBeenCalled())
    getCurrentUser.mockImplementationOnce(async () => {
      // The interceptor refreshed the expired token and retried with it.
      localStorage.setItem('auth_token', 'token-a2')
      return { data: { ...userA, run_mode: 'standard' }, config: { headers: { Authorization: 'Bearer token-a2' } } }
    })
    await store.refreshUser()

    expect(store.userTypeConfirmed).toBe(true)
    expect(store.token).toBe('token-a2')
  })

  it('isSameSession compares the persisted id with the snapshot and the response', () => {
    persistSession('token-a', userA)
    expect(isSameSession(7, 7)).toBe(true)
    expect(isSameSession(7, 8)).toBe(false)
    expect(isSameSession(8, 8)).toBe(false)
    expect(isSameSession(null, 7)).toBe(false)
    localStorage.removeItem('auth_user')
    expect(isSameSession(7, 7)).toBe(false)
  })
})
