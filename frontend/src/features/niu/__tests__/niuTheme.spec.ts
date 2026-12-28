import { beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount, RouterLinkStub } from '@vue/test-utils'
import { reactive } from 'vue'

import AuthLayout from '@/components/layout/AuthLayout.vue'
import HomeView from '@/views/HomeView.vue'
import { isNiuHomeContent } from '../theme'

const stores = vi.hoisted(() => ({ app: null as any, auth: null as any }))
vi.mock('@/stores', () => ({ useAppStore: () => stores.app, useAuthStore: () => stores.auth }))
vi.mock('@/stores/app', () => ({ useAppStore: () => stores.app }))
vi.mock('vue-i18n', async (importOriginal) => ({
  ...(await importOriginal<typeof import('vue-i18n')>()),
  useI18n: () => ({ t: (key: string) => key })
}))

const global = { stubs: { RouterLink: RouterLinkStub, LocaleSwitcher: true, Icon: true } }
const settings = (extra: Record<string, unknown> = {}) => {
  stores.app.cachedPublicSettings = {
    site_name: '牛站',
    home_content: 'builtin:niu',
    registration_enabled: true,
    api_base_url: 'https://api.example.com/',
    ...extra
  }
}
const mountHome = async () => {
  const wrapper = mount(HomeView, { global })
  await vi.dynamicImportSettled()
  await flushPromises()
  return wrapper
}
const mountAuth = async () => {
  const wrapper = mount(AuthLayout, { global, slots: { default: '<form id="f" />', footer: '<p id="foot" />' } })
  await vi.dynamicImportSettled()
  await flushPromises()
  return wrapper
}

beforeEach(() => {
  stores.app = reactive({ siteName: 'Fallback', publicSettingsLoaded: true, fetchPublicSettings: vi.fn(), toasts: [], cachedPublicSettings: {} })
  stores.auth = reactive({ isAuthenticated: false, isAdmin: false, user: null, checkAuth: vi.fn() })
})

describe('niu theme switch', () => {
  it('only matches the exact marker', () => {
    expect(isNiuHomeContent(' builtin:niu\n')).toBe(true)
    for (const other of ['', undefined, null, '<p>builtin:niu</p>', 'https://example.com']) expect(isNiuHomeContent(other)).toBe(false)
  })

  it('replaces the home page and falls back to the still image without WebGL2', async () => {
    settings()
    const wrapper = await mountHome()
    expect(wrapper.find('[data-testid="niu-home"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="niu-poster"]').exists()).toBe(true)
    expect(wrapper.text()).not.toContain('builtin:niu')
    expect(wrapper.get('code').text()).toBe('https://api.example.com')
  })

  it.each([
    [{ registration_enabled: true }, false, '/register'],
    [{ registration_enabled: false }, false, '/login'],
    [{}, true, '/dashboard']
  ])('sends the main button to the right place (%o, signed in: %s)', async (extra, signedIn, target) => {
    settings(extra)
    stores.auth.isAuthenticated = signedIn
    const wrapper = await mountHome()
    const main = wrapper.findAllComponents(RouterLinkStub).find((link) => link.classes('cta'))
    expect(main?.props('to')).toBe(target)
  })

  it('hides the address section when no API address is configured', async () => {
    settings({ api_base_url: '' })
    expect((await mountHome()).find('#niu-access').exists()).toBe(false)
  })

  it('leaves the other home modes alone', async () => {
    settings({ home_content: '<b id="custom">hi</b>' })
    const wrapper = await mountHome()
    expect(wrapper.find('#custom').exists()).toBe(true)
    expect(wrapper.find('[data-testid="niu-home"]').exists()).toBe(false)
  })

  it('wraps auth pages and keeps their form and footer', async () => {
    settings()
    const wrapper = await mountAuth()
    expect(wrapper.find('[data-testid="niu-auth"] #f').exists()).toBe(true)
    expect(wrapper.find('[data-testid="niu-auth"] #foot').exists()).toBe(true)
  })

  it('keeps the default auth layout when the theme is off', async () => {
    settings({ home_content: '' })
    const wrapper = await mountAuth()
    expect(wrapper.find('[data-testid="niu-auth"]').exists()).toBe(false)
    expect(wrapper.find('#f').exists()).toBe(true)
  })
})
