import { flushPromises, mount } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { createMemoryHistory, createRouter } from 'vue-router'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import type { CustomExternalLink, CustomMenuItem, PublicSettings, User } from '@/types'

const { getCurrentUser, getSettings, getPaymentConfig } = vi.hoisted(() => ({
  getCurrentUser: vi.fn(),
  getSettings: vi.fn(),
  getPaymentConfig: vi.fn(),
}))

vi.mock('@/api', () => ({
  authAPI: {
    getCurrentUser,
    logout: vi.fn(),
    refreshToken: vi.fn(),
  },
  passkeyAPI: {},
  isTotp2FARequired: () => false,
  adminAPI: {
    settings: { getSettings },
    payment: { getConfig: getPaymentConfig },
  },
}))

vi.mock('@/composables/useBatchImageAccess', async () => {
  const { ref } = await import('vue')
  return {
    useBatchImageAccess: () => ({
      canUseBatchImage: ref(false),
      refreshBatchImageAccess: vi.fn().mockResolvedValue(undefined),
    }),
  }
})

vi.mock('vue-i18n', async (importOriginal) => {
  const actual = await importOriginal<typeof import('vue-i18n')>()
  return {
    ...actual,
    useI18n: () => ({ t: (key: string) => key }),
  }
})

import AppSidebar from '../AppSidebar.vue'
import { useAppStore } from '@/stores/app'
import { useAuthStore } from '@/stores/auth'

const MONITOR_URL = 'https://monitor.example.com/sso/start'
const ADMIN_TOOL_URL = 'https://ops.example.com/console'

const monitorLink: CustomExternalLink = {
  id: 'monitor',
  label: 'Enterprise Monitor',
  icon_svg: '',
  url: MONITOR_URL,
  visibility: 'user',
  user_types: ['enterprise'],
  sort_order: 0,
}

const adminToolLink: CustomExternalLink = {
  id: 'admin-tool',
  label: 'Admin Tool',
  icon_svg: '',
  url: ADMIN_TOOL_URL,
  visibility: 'admin',
  sort_order: 1,
}

const enterpriseMenuItem: CustomMenuItem = {
  id: 'ent-docs',
  label: 'Enterprise Docs',
  icon_svg: '',
  url: 'https://docs.example.com',
  visibility: 'user',
  user_types: ['enterprise'],
  sort_order: 0,
}

function makeUser(role: 'user' | 'admin', userType: 'normal' | 'enterprise'): User {
  return {
    id: role === 'admin' ? 1 : 42,
    username: `${role}-${userType}`,
    email: `${role}-${userType}@example.com`,
    role,
    user_type: userType,
    balance: 0,
    concurrency: 1,
    status: 'active',
    allowed_groups: null,
    balance_notify_enabled: false,
    balance_notify_threshold: null,
    balance_notify_extra_emails: [],
    created_at: '2026-01-01',
    updated_at: '2026-01-01',
  }
}

type MeResult = { kind: 'ok'; user: User; runMode?: 'standard' | 'simple' } | { kind: 'fail'; status: number }

async function mountSidebar(cachedUser: User, me: MeResult) {
  localStorage.setItem('auth_token', 'access-token-secret')
  localStorage.setItem('auth_user', JSON.stringify(cachedUser))

  if (me.kind === 'ok') {
    getCurrentUser.mockResolvedValue({ data: { ...me.user, run_mode: me.runMode ?? 'standard' } })
  } else {
    getCurrentUser.mockRejectedValue({ status: me.status, message: 'boom' })
  }

  const appStore = useAppStore()
  appStore.cachedPublicSettings = {
    custom_menu_items: [enterpriseMenuItem],
    // public settings never contain visibility=admin links
    custom_external_links: [monitorLink],
    backend_mode_enabled: false,
  } as unknown as PublicSettings

  const authStore = useAuthStore()
  authStore.checkAuth()
  await flushPromises()

  const router = createRouter({
    history: createMemoryHistory(),
    routes: [{ path: '/:pathMatch(.*)*', component: { template: '<div />' } }],
  })
  await router.push('/dashboard')
  await router.isReady()

  const wrapper = mount(AppSidebar, {
    global: {
      plugins: [router],
      stubs: { VersionBadge: true },
    },
  })
  await flushPromises()
  return wrapper
}

function externalLinks(wrapper: Awaited<ReturnType<typeof mountSidebar>>, url: string) {
  return wrapper.findAll('a[data-testid="sidebar-external-link"]').filter((a) => a.attributes('href') === url)
}

describe('AppSidebar external links', () => {
  beforeEach(() => {
    setActivePinia(createPinia())
    localStorage.clear()
    vi.clearAllMocks()
    getSettings.mockResolvedValue({
      ops_monitoring_enabled: false,
      custom_menu_items: [],
      custom_external_links: [monitorLink, adminToolLink],
    })
    getPaymentConfig.mockResolvedValue({ data: { enabled: false } })
  })

  afterEach(() => {
    useAuthStore().clearSession()
  })

  const matrix: Array<{
    name: string
    role: 'user' | 'admin'
    userType: 'normal' | 'enterprise'
    runMode: 'standard' | 'simple'
    expected: number
  }> = [
    { name: 'regular normal user', role: 'user', userType: 'normal', runMode: 'standard', expected: 0 },
    { name: 'regular enterprise user', role: 'user', userType: 'enterprise', runMode: 'standard', expected: 1 },
    { name: 'normal admin', role: 'admin', userType: 'normal', runMode: 'standard', expected: 0 },
    { name: 'enterprise admin', role: 'admin', userType: 'enterprise', runMode: 'standard', expected: 1 },
    { name: 'normal admin in simple mode', role: 'admin', userType: 'normal', runMode: 'simple', expected: 0 },
    { name: 'enterprise admin in simple mode', role: 'admin', userType: 'enterprise', runMode: 'simple', expected: 1 },
  ]

  it.each(matrix)('$name sees the enterprise link exactly $expected time(s)', async ({ role, userType, runMode, expected }) => {
    const user = makeUser(role, userType)
    const wrapper = await mountSidebar(user, { kind: 'ok', user, runMode })

    const links = externalLinks(wrapper, MONITOR_URL)
    expect(links).toHaveLength(expected)
    for (const link of links) {
      // href is the configured URL as-is: no token, no extra parameters
      expect(link.attributes('href')).toBe(MONITOR_URL)
      expect(link.attributes('href')).not.toContain('access-token-secret')
      expect(link.attributes('href')).not.toContain('token')
      expect(link.attributes('target')).toBe('_blank')
      expect(link.attributes('rel')).toBe('noopener noreferrer')
    }

    // Restricted embedded menu items follow the same user-type gate.
    const embedded = wrapper.findAll('a').filter((a) => a.attributes('href') === '/custom/ent-docs')
    expect(embedded.length).toBe(userType === 'enterprise' && !(role === 'admin' && runMode === 'simple') ? 1 : 0)

    wrapper.unmount()
  })

  it('places the user link in the admin navigation for simple-mode admins', async () => {
    const user = makeUser('admin', 'enterprise')
    const wrapper = await mountSidebar(user, { kind: 'ok', user, runMode: 'simple' })

    const sections = wrapper.findAll('.sidebar-section')
    expect(sections).toHaveLength(1)
    expect(sections[0].findAll(`a[href="${MONITOR_URL}"]`)).toHaveLength(1)
    wrapper.unmount()
  })

  it('shows admin-only links once to admins and never to regular users', async () => {
    const admin = makeUser('admin', 'normal')
    const adminWrapper = await mountSidebar(admin, { kind: 'ok', user: admin })
    expect(externalLinks(adminWrapper, ADMIN_TOOL_URL)).toHaveLength(1)
    adminWrapper.unmount()
    useAuthStore().clearSession()

    setActivePinia(createPinia())
    const user = makeUser('user', 'enterprise')
    const userWrapper = await mountSidebar(user, { kind: 'ok', user })
    expect(externalLinks(userWrapper, ADMIN_TOOL_URL)).toHaveLength(0)
    userWrapper.unmount()
  })

  it('hides restricted links when the cache says enterprise but /auth/me says normal', async () => {
    const cached = makeUser('user', 'enterprise')
    const wrapper = await mountSidebar(cached, { kind: 'ok', user: makeUser('user', 'normal') })

    expect(externalLinks(wrapper, MONITOR_URL)).toHaveLength(0)
    wrapper.unmount()
  })

  it('hides restricted links when the cache says enterprise but /auth/me fails', async () => {
    const cached = makeUser('user', 'enterprise')
    const wrapper = await mountSidebar(cached, { kind: 'fail', status: 500 })

    expect(useAuthStore().userTypeConfirmed).toBe(false)
    expect(externalLinks(wrapper, MONITOR_URL)).toHaveLength(0)
    wrapper.unmount()
  })

  it('shows unrestricted links to every user type without confirmation', async () => {
    const openLink: CustomExternalLink = { ...monitorLink, id: 'open', url: 'https://status.example.com/', user_types: [] }
    const cached = makeUser('user', 'normal')
    getCurrentUser.mockRejectedValue({ status: 500 })
    localStorage.setItem('auth_token', 't')
    localStorage.setItem('auth_user', JSON.stringify(cached))
    const appStore = useAppStore()
    appStore.cachedPublicSettings = {
      custom_menu_items: [],
      custom_external_links: [openLink, openLink],
      backend_mode_enabled: false,
    } as unknown as PublicSettings
    useAuthStore().checkAuth()
    await flushPromises()

    const router = createRouter({
      history: createMemoryHistory(),
      routes: [{ path: '/:pathMatch(.*)*', component: { template: '<div />' } }],
    })
    await router.push('/dashboard')
    const wrapper = mount(AppSidebar, { global: { plugins: [router], stubs: { VersionBadge: true } } })
    await flushPromises()

    // Duplicate IDs are rendered once.
    expect(wrapper.findAll('a[href="https://status.example.com/"]')).toHaveLength(1)
    wrapper.unmount()
  })
})
