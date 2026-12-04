import { flushPromises, mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import AnthropicSessionMergePanel from '../AnthropicSessionMergePanel.vue'

const { getSessionMerge, updateSessionMerge, getSessionMergeStats, getAll, showSuccess, showError } = vi.hoisted(() => ({
  getSessionMerge: vi.fn(),
  updateSessionMerge: vi.fn(),
  getSessionMergeStats: vi.fn(),
  getAll: vi.fn(),
  showSuccess: vi.fn(),
  showError: vi.fn()
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    anthropicFailover: { getSessionMerge, updateSessionMerge, getSessionMergeStats },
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
  return mount(AnthropicSessionMergePanel, { global: { stubs: { Icon: true } } })
}

const rule50 = {
  group_id: 50,
  mode: 'observe',
  user_ids: [],
  api_key_ids: [478],
  ua_prefixes: ['ReactorNetty/'],
  window_minutes: 30,
  buckets: 4
}

describe('AnthropicSessionMergePanel', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    getSessionMerge.mockResolvedValue({ groups: [rule50], config_id: 'abc123' })
    getAll.mockResolvedValue([{ id: 10, name: 'G10' }, { id: 50, name: 'G50' }])
    getSessionMergeStats.mockResolvedValue({
      instance: 'tom-1',
      config_id: 'abc123',
      inflight_apply: 0,
      late_finished: 0,
      late_final_ok: 0,
      groups: [{
        group_id: 50, mode: 'observe', window_minutes: 30, buckets: 4,
        windows: [{
          window_start: '', window_end: '', eligible: 307, skipped: { claude_cli: 18 }, outbound: 300, applied: 0,
          finished: 0, final_ok: 0, disabled_after_failure: 0, distinct_seeds: 4, distinct_sessions: 16,
          seeds_truncated: false, sessions_truncated: false, buckets: [80, 70, 77, 80]
        }]
      }]
    })
    updateSessionMerge.mockImplementation(async (saved) => ({ ...saved, config_id: 'def456' }))
  })

  it('shows groups, modes, instance and window stats', async () => {
    const wrapper = mountPanel()
    await flushPromises()
    expect(getAll).toHaveBeenCalledWith('anthropic')
    expect(wrapper.find('[data-test="session-merge-mode-50-observe"]').attributes('aria-checked')).toBe('true')
    expect(wrapper.find('[data-test="session-merge-mode-10-off"]').attributes('aria-checked')).toBe('true')
    expect(wrapper.find('[data-test="session-merge-instance"]').text()).toContain('tom-1 · abc123')
    expect(wrapper.find('[data-test="session-merge-summary-50"]').text()).toContain('307')
    expect(wrapper.find('[data-test="session-merge-summary-50"]').text()).toContain('16')
    await wrapper.find('[data-test="session-merge-filters-50"]').trigger('click')
    expect((wrapper.find('[data-test="session-merge-keys-50"]').element as HTMLTextAreaElement).value).toBe('478')
    expect((wrapper.find('[data-test="session-merge-ua-50"]').element as HTMLTextAreaElement).value).toBe('ReactorNetty/')
    expect(wrapper.find('[data-test="session-merge-stats-50"]').text()).toContain('18')
  })

  it('saves mode, scope, window and buckets, leaving out plain off groups', async () => {
    const wrapper = mountPanel()
    await flushPromises()
    await wrapper.find('[data-test="session-merge-mode-50-apply"]').trigger('click')
    await wrapper.find('[data-test="session-merge-filters-50"]').trigger('click')
    await wrapper.find('[data-test="session-merge-ua-50"]').setValue('ReactorNetty/\nOkHttp/\n')
    await wrapper.find('[data-test="session-merge-buckets-50"]').setValue('8')
    await wrapper.find('[data-test="session-merge-save"]').trigger('click')
    await flushPromises()
    expect(updateSessionMerge).toHaveBeenCalledWith(
      { groups: [{ ...rule50, mode: 'apply', ua_prefixes: ['ReactorNetty/', 'OkHttp/'], buckets: 8 }] },
      'abc123'
    )
    expect(showSuccess).toHaveBeenCalled()
    expect(getSessionMergeStats).toHaveBeenCalledTimes(2)
    // The instance line comes from stats only; the saved id is shown apart until loaded.
    expect(wrapper.find('[data-test="session-merge-instance"]').text()).toContain('abc123')
    expect(wrapper.find('[data-test="session-merge-pending"]').text()).toContain('def456')
  })

  it('refuses a UA box holding only whitespace', async () => {
    const wrapper = mountPanel()
    await flushPromises()
    await wrapper.find('[data-test="session-merge-filters-50"]').trigger('click')
    await wrapper.find('[data-test="session-merge-ua-50"]').setValue('   ')
    await wrapper.find('[data-test="session-merge-save"]').trigger('click')
    await flushPromises()
    expect(updateSessionMerge).not.toHaveBeenCalled()
    expect(showError).toHaveBeenCalledWith('admin.anthropicFailover.sessionMerge.invalidPrefixes')
  })

  it('refuses a blank line between UA prefixes', async () => {
    const wrapper = mountPanel()
    await flushPromises()
    await wrapper.find('[data-test="session-merge-filters-50"]').trigger('click')
    await wrapper.find('[data-test="session-merge-ua-50"]').setValue('ReactorNetty/\n \nOkHttp/')
    await wrapper.find('[data-test="session-merge-save"]').trigger('click')
    await flushPromises()
    expect(updateSessionMerge).not.toHaveBeenCalled()
    expect(showError).toHaveBeenCalledWith('admin.anthropicFailover.sessionMerge.invalidPrefixes')
  })

  it('refuses a key list holding only separators', async () => {
    const wrapper = mountPanel()
    await flushPromises()
    await wrapper.find('[data-test="session-merge-filters-50"]').trigger('click')
    await wrapper.find('[data-test="session-merge-keys-50"]').setValue('，,')
    await wrapper.find('[data-test="session-merge-save"]').trigger('click')
    await flushPromises()
    expect(updateSessionMerge).not.toHaveBeenCalled()
    expect(showError).toHaveBeenCalledWith('admin.anthropicFailover.sessionMerge.invalidIds')
  })

  it('refuses IDs that are not positive integers', async () => {
    const wrapper = mountPanel()
    await flushPromises()
    await wrapper.find('[data-test="session-merge-filters-10"]').trigger('click')
    await wrapper.find('[data-test="session-merge-keys-10"]').setValue('12, abc')
    await wrapper.find('[data-test="session-merge-save"]').trigger('click')
    await flushPromises()
    expect(updateSessionMerge).not.toHaveBeenCalled()
    expect(showError).toHaveBeenCalledWith('admin.anthropicFailover.sessionMerge.invalidIds')
  })

  it('keeps the edits when the save conflicts with a newer setting', async () => {
    updateSessionMerge.mockRejectedValue({ response: { data: { message: 'the setting changed since it was loaded' } } })
    const wrapper = mountPanel()
    await flushPromises()
    await wrapper.find('[data-test="session-merge-mode-50-apply"]').trigger('click')
    await wrapper.find('[data-test="session-merge-save"]').trigger('click')
    await flushPromises()
    expect(showError).toHaveBeenCalledWith('the setting changed since it was loaded')
    expect(wrapper.find('[data-test="session-merge-mode-50-apply"]').attributes('aria-checked')).toBe('true')
  })

  it('reports a config load failure', async () => {
    getSessionMerge.mockRejectedValue(new Error('boom'))
    const wrapper = mountPanel()
    await flushPromises()
    expect(showError).toHaveBeenCalledWith('boom')
    expect(wrapper.text()).toContain('boom')
  })

  it('still allows a rollback when the group list fails', async () => {
    getSessionMerge.mockResolvedValue({ groups: [{ ...rule50, mode: 'apply' }], config_id: 'abc123' })
    getAll.mockRejectedValue(new Error('groups down'))
    const wrapper = mountPanel()
    await flushPromises()
    expect(wrapper.find('[data-test="session-merge-groups-error"]').text()).toContain('groups down')
    await wrapper.find('[data-test="session-merge-mode-50-observe"]').trigger('click')
    await wrapper.find('[data-test="session-merge-save"]').trigger('click')
    await flushPromises()
    expect(updateSessionMerge).toHaveBeenCalledWith({ groups: [{ ...rule50, mode: 'observe' }] }, 'abc123')
  })

  it('still allows a rollback when only the stats call fails', async () => {
    getSessionMerge.mockResolvedValue({ groups: [{ ...rule50, mode: 'apply' }], config_id: 'abc123' })
    getSessionMergeStats.mockRejectedValue(new Error('stats down'))
    const wrapper = mountPanel()
    await flushPromises()
    expect(wrapper.find('[data-test="session-merge-stats-error"]').text()).toContain('stats down')
    await wrapper.find('[data-test="session-merge-mode-50-observe"]').trigger('click')
    await wrapper.find('[data-test="session-merge-save"]').trigger('click')
    await flushPromises()
    expect(updateSessionMerge).toHaveBeenCalledWith({ groups: [{ ...rule50, mode: 'observe' }] }, 'abc123')
  })
})
