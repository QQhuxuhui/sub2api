import { describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { reactive } from 'vue'
import CustomPageView from '../CustomPageView.vue'

const { appStore, authStore } = vi.hoisted(() => ({
  appStore: {
    publicSettingsLoaded: true,
    cachedPublicSettings: { custom_menu_items: [{ id: 'docs', url: 'https://example.com/docs' }] },
  },
  authStore: { isAdmin: false, user: { id: 7 } as { id: number } | null, token: 'token-a' as string | null },
}))

vi.mock('@/components/layout/AppLayout.vue', () => ({ default: { template: '<div><slot /></div>' } }))
vi.mock('vue-router', () => ({ useRoute: () => ({ params: { id: 'docs' } }) }))
vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key, locale: { value: 'en' } }) }))
vi.mock('@/stores', () => ({ useAppStore: () => appStore }))
const reactiveAuth = reactive(authStore)
vi.mock('@/stores/auth', () => ({ useAuthStore: () => reactiveAuth }))
vi.mock('@/stores/adminSettings', () => ({ useAdminSettingsStore: () => ({ customMenuItems: [] }) }))
vi.mock('@/api/client', () => ({ buildApiUrl: (path: string) => `/api/v1${path}` }))

describe('CustomPageView account binding', () => {
  it('does not rebuild the embed with another account\'s token after a cross-tab switch', async () => {
    const wrapper = mount(CustomPageView, {
      global: { stubs: { AppLayout: { template: '<div><slot /></div>' }, Icon: true } },
    })
    await flushPromises()
    const src = wrapper.get('iframe').attributes('src') || ''
    expect(src).toContain('token-a')

    // Another tab signed in as user 8; this tab adopts the persisted session.
    reactiveAuth.user = { id: 8 }
    reactiveAuth.token = 'token-b'
    await flushPromises()

    expect(wrapper.find('iframe').exists()).toBe(false)
    expect(wrapper.html()).not.toContain('token-b')
    expect(wrapper.text()).toContain('customPage.accountChangedTitle')
  })

  it('keeps the embed when only the same account\'s token is refreshed', async () => {
    reactiveAuth.user = { id: 7 }
    reactiveAuth.token = 'token-a'
    const wrapper = mount(CustomPageView, {
      global: { stubs: { AppLayout: { template: '<div><slot /></div>' }, Icon: true } },
    })
    await flushPromises()
    reactiveAuth.token = 'token-a2'
    await flushPromises()
    expect(wrapper.get('iframe').attributes('src')).toContain('token-a2')
  })
})
