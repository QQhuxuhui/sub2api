import { flushPromises, mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'

import IQShowcaseTab from '../IQShowcaseTab.vue'

const api = vi.hoisted(() => ({ setEnabled: vi.fn(), setPublic: vi.fn(), rebindKey: vi.fn(), adoptThreshold: vi.fn(), runItem: vi.fn(), updateItem: vi.fn() }))

vi.mock('@/api/admin/iqShowcase', async (importOriginal) => {
  const actual = await importOriginal<typeof import('@/api/admin/iqShowcase')>()
  return { ...actual, iqShowcaseAdminAPI: api }
})
vi.mock('@/stores/app', () => ({ useAppStore: () => ({ showError: vi.fn(), showSuccess: vi.fn() }) }))
vi.mock('vue-i18n', async (importOriginal) => {
  const actual = await importOriginal<typeof import('vue-i18n')>()
  return { ...actual, useI18n: () => ({ t: (key: string) => key }) }
})

const item = {
  id: 3, title: 'pelican', group_id: 4, group_name: 'speed', model: 'gpt-x', enabled: true, public: true, svg_enabled: true, logic_enabled: true,
  api_key_name: '', api_key_masked: '', key_problem: '', running_check: '', last_result_at: null, last_success: null, last_error: '',
  score: null, trend: [], logic_status: '', logic_message: '', alert_low_enabled: false, alert_invalid_enabled: true, alert_threshold: 0.7, alert_state: 'ok',
  suggestion: { rounds: 0, needed: 20, threshold: null, note: 'collecting' },
}

function mountTab(items: Array<Record<string, unknown>>) {
  return mount(IQShowcaseTab, {
    props: { items: items as never, groups: [], sets: [] },
    global: { stubs: { IQShowcaseItemDialog: true, IQShowcaseResultsDialog: true } },
  })
}

describe('IQShowcaseTab', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    Object.values(api).forEach((fn) => fn.mockResolvedValue({ data: {} }))
  })

  it('switches an item through the switch-only endpoints, even when its key is gone', async () => {
    const wrapper = mountTab([{ ...item, key_problem: 'missing' }])
    expect(wrapper.text()).toContain('iqShowcase.admin.keyProblem.missing')
    await wrapper.get('[data-test="iq-showcase-enabled-3"]').trigger('click')
    await wrapper.get('[data-test="iq-showcase-public-3"]').trigger('click')
    await wrapper.get('[data-test="iq-showcase-rebind-3"]').trigger('click')
    await flushPromises()
    expect(api.setEnabled).toHaveBeenCalledWith(3, false)
    expect(api.setPublic).toHaveBeenCalledWith(3, false)
    expect(api.rebindKey).toHaveBeenCalledWith(3)
    expect(api.updateItem).not.toHaveBeenCalled()
    expect(wrapper.emitted('changed')).toHaveLength(3)
  })

  it('shows running before the last result', () => {
    const wrapper = mountTab([
      { ...item, id: 1, running_check: 'svg', last_success: false },
      { ...item, id: 2, last_success: true },
      { ...item, id: 3, last_success: false },
      { ...item, id: 4 },
      { ...item, id: 5, logic_status: 'scored', score: 0.4 },
    ])
    const tone = (kind: string, id: number) => wrapper.get(`[data-test="iq-showcase-${kind}-${id}"]`).attributes('data-tone')
    expect([1, 2, 3, 4].map((id) => tone('status', id))).toEqual(['running', 'good', 'bad', 'idle'])
    expect([4, 5].map((id) => tone('logic', id))).toEqual(['idle', 'low'])
    expect(wrapper.get('[data-test="iq-showcase-run-logic-1"]').attributes('disabled')).toBeDefined()
    expect(wrapper.get('[data-test="iq-showcase-run-svg-2"]').attributes('disabled')).toBeUndefined()
    wrapper.unmount()
  })

  it('offers a suggested threshold only when there is one', async () => {
    const ready = { ...item, id: 7, suggestion: { rounds: 20, needed: 20, threshold: 0.8, note: 'ready' } }
    const wrapper = mountTab([item, ready])
    expect(wrapper.find('[data-test="iq-showcase-adopt-3"]').exists()).toBe(false)
    await wrapper.get('[data-test="iq-showcase-adopt-7"]').trigger('click')
    expect(api.adoptThreshold).toHaveBeenCalledWith(expect.objectContaining({ id: 7 }))
  })

  it('asks for fresh items while a check runs and stops afterwards', async () => {
    vi.useFakeTimers()
    try {
      const wrapper = mountTab([item])
      await wrapper.get('[data-test="iq-showcase-run-logic-3"]').trigger('click')
      await flushPromises()
      expect(api.runItem).toHaveBeenCalledWith(3, 'logic')
      await wrapper.setProps({ items: [{ ...item, running_check: 'logic' }] as never })
      vi.advanceTimersByTime(10_000)
      expect(wrapper.emitted('changed')).toHaveLength(3)
      await wrapper.setProps({ items: [item] as never })
      vi.advanceTimersByTime(10_000)
      expect(wrapper.emitted('changed')).toHaveLength(3)
      wrapper.unmount()
    } finally {
      vi.useRealTimers()
    }
  })
})
