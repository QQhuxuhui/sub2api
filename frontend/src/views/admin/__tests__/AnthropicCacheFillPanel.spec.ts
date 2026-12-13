import { flushPromises, mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import AnthropicCacheFillPanel from '../AnthropicCacheFillPanel.vue'

const { getCacheFill, updateCacheFill, getAll, showSuccess, showError } = vi.hoisted(() => ({
  getCacheFill: vi.fn(),
  updateCacheFill: vi.fn(),
  getAll: vi.fn(),
  showSuccess: vi.fn(),
  showError: vi.fn()
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    anthropicFailover: { getCacheFill, updateCacheFill },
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
  return mount(AnthropicCacheFillPanel, { global: { stubs: { Icon: true } } })
}

describe('AnthropicCacheFillPanel', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    getCacheFill.mockResolvedValue({ groups: [{ group_id: 18, mode: 'observe', user_ids: [87], api_key_ids: [] }] })
    getAll.mockResolvedValue([{ id: 10, name: 'G10' }, { id: 18, name: 'G18' }])
    updateCacheFill.mockImplementation(async (saved) => saved)
  })

  it('shows every Anthropic group with its saved mode', async () => {
    const wrapper = mountPanel()
    await flushPromises()
    expect(getAll).toHaveBeenCalledWith('anthropic')
    expect(wrapper.find('[data-test="cache-fill-mode-18-observe"]').attributes('aria-checked')).toBe('true')
    expect(wrapper.find('[data-test="cache-fill-mode-10-off"]').attributes('aria-checked')).toBe('true')
    expect(wrapper.find('[data-test="cache-fill-users-18"]').exists()).toBe(false)
    await wrapper.find('[data-test="cache-fill-filters-18"]').trigger('click')
    expect((wrapper.find('[data-test="cache-fill-users-18"]').element as HTMLTextAreaElement).value).toBe('87')
  })

  it('saves modes and filters, leaving out plain off groups', async () => {
    const wrapper = mountPanel()
    await flushPromises()
    await wrapper.find('[data-test="cache-fill-mode-18-apply"]').trigger('click')
    await wrapper.find('[data-test="cache-fill-filters-18"]').trigger('click')
    await wrapper.find('[data-test="cache-fill-keys-18"]').setValue('416，417\n417')
    await wrapper.find('[data-test="cache-fill-save"]').trigger('click')
    await flushPromises()
    expect(updateCacheFill).toHaveBeenCalledWith({
      groups: [{ group_id: 18, mode: 'apply', user_ids: [87], api_key_ids: [416, 417, 417] }]
    })
    expect(showSuccess).toHaveBeenCalled()
  })

  it('refuses IDs that are not positive integers', async () => {
    const wrapper = mountPanel()
    await flushPromises()
    await wrapper.find('[data-test="cache-fill-filters-10"]').trigger('click')
    await wrapper.find('[data-test="cache-fill-users-10"]').setValue('12, abc')
    await wrapper.find('[data-test="cache-fill-save"]').trigger('click')
    await flushPromises()
    expect(updateCacheFill).not.toHaveBeenCalled()
    expect(showError).toHaveBeenCalledWith('admin.anthropicFailover.cacheFill.invalidIds')
  })

  it('reports a load failure', async () => {
    getCacheFill.mockRejectedValue(new Error('boom'))
    const wrapper = mountPanel()
    await flushPromises()
    expect(showError).toHaveBeenCalledWith('boom')
    expect(wrapper.text()).toContain('boom')
  })
})
