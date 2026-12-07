import { flushPromises, mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import AnthropicStickyMagnetPanel from '../AnthropicStickyMagnetPanel.vue'

const { getStickyMagnet, updateStickyMagnet, getAll, showSuccess, showError } = vi.hoisted(() => ({
  getStickyMagnet: vi.fn(),
  updateStickyMagnet: vi.fn(),
  getAll: vi.fn(),
  showSuccess: vi.fn(),
  showError: vi.fn()
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    anthropicFailover: { getStickyMagnet, updateStickyMagnet },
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
  return mount(AnthropicStickyMagnetPanel, { global: { stubs: { Icon: true } } })
}

describe('AnthropicStickyMagnetPanel', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    getStickyMagnet.mockResolvedValue({
      groups: [{ group_id: 18, mode: 'observe', user_ids: [148], cooldown_minutes: 15, load_threshold: 90 }]
    })
    getAll.mockResolvedValue([{ id: 10, name: 'G10' }, { id: 18, name: 'G18' }])
    updateStickyMagnet.mockImplementation(async (saved) => saved)
  })

  it('shows every Anthropic group with its saved mode and settings', async () => {
    const wrapper = mountPanel()
    await flushPromises()
    expect(getAll).toHaveBeenCalledWith('anthropic')
    expect(wrapper.find('[data-test="sticky-magnet-mode-18-observe"]').attributes('aria-checked')).toBe('true')
    expect(wrapper.find('[data-test="sticky-magnet-mode-10-off"]').attributes('aria-checked')).toBe('true')
    await wrapper.find('[data-test="sticky-magnet-filters-18"]').trigger('click')
    expect((wrapper.find('[data-test="sticky-magnet-users-18"]').element as HTMLTextAreaElement).value).toBe('148')
    expect((wrapper.find('[data-test="sticky-magnet-cooldown-18"]').element as HTMLInputElement).value).toBe('15')
    expect((wrapper.find('[data-test="sticky-magnet-threshold-18"]').element as HTMLInputElement).value).toBe('90')
  })

  it('saves modes and settings, leaving out plain off groups', async () => {
    const wrapper = mountPanel()
    await flushPromises()
    await wrapper.find('[data-test="sticky-magnet-mode-18-apply"]').trigger('click')
    await wrapper.find('[data-test="sticky-magnet-filters-18"]').trigger('click')
    await wrapper.find('[data-test="sticky-magnet-users-18"]').setValue('')
    await wrapper.find('[data-test="sticky-magnet-save"]').trigger('click')
    await flushPromises()
    expect(updateStickyMagnet).toHaveBeenCalledWith({
      groups: [{ group_id: 18, mode: 'apply', user_ids: [], cooldown_minutes: 15, load_threshold: 90 }]
    })
    expect(showSuccess).toHaveBeenCalled()
  })

  it('refuses bad IDs and out of range numbers', async () => {
    const wrapper = mountPanel()
    await flushPromises()
    await wrapper.find('[data-test="sticky-magnet-filters-10"]').trigger('click')
    await wrapper.find('[data-test="sticky-magnet-users-10"]').setValue('12, abc')
    await wrapper.find('[data-test="sticky-magnet-save"]').trigger('click')
    await flushPromises()
    expect(showError).toHaveBeenCalledWith('admin.anthropicFailover.stickyMagnet.invalidIds')

    await wrapper.find('[data-test="sticky-magnet-users-10"]').setValue('')
    await wrapper.find('[data-test="sticky-magnet-threshold-10"]').setValue('150')
    await wrapper.find('[data-test="sticky-magnet-save"]').trigger('click')
    await flushPromises()
    expect(showError).toHaveBeenCalledWith('admin.anthropicFailover.stickyMagnet.invalidNumber')
    expect(updateStickyMagnet).not.toHaveBeenCalled()
  })

  it('reports a load failure', async () => {
    getStickyMagnet.mockRejectedValue(new Error('boom'))
    const wrapper = mountPanel()
    await flushPromises()
    expect(showError).toHaveBeenCalledWith('boom')
    expect(wrapper.text()).toContain('boom')
  })
})
