import { flushPromises, mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import OpenAIStickyMagnetPanel from '../OpenAIStickyMagnetPanel.vue'

const { getStickyMagnet, updateStickyMagnet, getAll, showSuccess, showError } = vi.hoisted(() => ({
  getStickyMagnet: vi.fn(),
  updateStickyMagnet: vi.fn(),
  getAll: vi.fn(),
  showSuccess: vi.fn(),
  showError: vi.fn()
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    openAIFailover: { getStickyMagnet, updateStickyMagnet },
    groups: { getAll }
  }
}))

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({ showSuccess, showError })
}))

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return { ...actual, useI18n: () => ({ t: (key: string) => key }) }
})

function mountPanel() {
  return mount(OpenAIStickyMagnetPanel, { global: { stubs: { Icon: true } } })
}

describe('OpenAIStickyMagnetPanel', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    getStickyMagnet.mockResolvedValue({ groups: [{ group_id: 16, mode: 'observe', cooldown_minutes: 15, load_threshold: 90 }] })
    getAll.mockResolvedValue([{ id: 3, name: 'ChatGPT' }, { id: 16, name: 'ChatGPT-Pro' }])
    updateStickyMagnet.mockImplementation(async (saved) => saved)
  })

  it('lists OpenAI groups with their saved mode and settings, without a user list', async () => {
    const wrapper = mountPanel()
    await flushPromises()
    expect(getAll).toHaveBeenCalledWith('openai')
    expect(wrapper.find('[data-test="openai-sticky-magnet-mode-16-observe"]').attributes('aria-checked')).toBe('true')
    expect(wrapper.find('[data-test="openai-sticky-magnet-mode-3-off"]').attributes('aria-checked')).toBe('true')
    await wrapper.find('[data-test="openai-sticky-magnet-filters-16"]').trigger('click')
    expect((wrapper.find('[data-test="openai-sticky-magnet-cooldown-16"]').element as HTMLInputElement).value).toBe('15')
    expect((wrapper.find('[data-test="openai-sticky-magnet-threshold-16"]').element as HTMLInputElement).value).toBe('90')
    expect(wrapper.find('textarea').exists()).toBe(false)
  })

  it('saves modes and settings, leaving out plain off groups', async () => {
    const wrapper = mountPanel()
    await flushPromises()
    await wrapper.find('[data-test="openai-sticky-magnet-mode-16-apply"]').trigger('click')
    await wrapper.find('[data-test="openai-sticky-magnet-save"]').trigger('click')
    await flushPromises()
    expect(updateStickyMagnet).toHaveBeenCalledWith({ groups: [{ group_id: 16, mode: 'apply', cooldown_minutes: 15, load_threshold: 90 }] })
    expect(showSuccess).toHaveBeenCalled()
  })

  it('refuses out of range numbers', async () => {
    const wrapper = mountPanel()
    await flushPromises()
    await wrapper.find('[data-test="openai-sticky-magnet-filters-3"]').trigger('click')
    await wrapper.find('[data-test="openai-sticky-magnet-threshold-3"]').setValue('150')
    await wrapper.find('[data-test="openai-sticky-magnet-save"]').trigger('click')
    await flushPromises()
    expect(showError).toHaveBeenCalledWith('admin.anthropicFailover.stickyMagnet.invalidNumber')
    expect(updateStickyMagnet).not.toHaveBeenCalled()
  })

  it('shows the load error', async () => {
    getStickyMagnet.mockRejectedValue(new Error('boom'))
    const wrapper = mountPanel()
    await flushPromises()
    expect(wrapper.text()).toContain('boom')
  })
})
