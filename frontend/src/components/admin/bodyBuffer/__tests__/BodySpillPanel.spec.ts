import { flushPromises, mount } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import BodySpillPanel from '../BodySpillPanel.vue'
import { GIB, spillStatusFixture } from './bodyBufferFixtures'

const { getSpillStatus, updateSpillSettings, resetSpillBreaker, showError } = vi.hoisted(() => ({
  getSpillStatus: vi.fn(),
  updateSpillSettings: vi.fn(),
  resetSpillBreaker: vi.fn(),
  showError: vi.fn()
}))

vi.mock('@/api/admin', () => ({
  adminAPI: { bodyBuffer: { getSpillStatus, updateSpillSettings, resetSpillBreaker } }
}))

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({ showSuccess: vi.fn(), showError })
}))

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return { ...actual, useI18n: () => ({ t: (key: string) => key }) }
})

const SelectStub = {
  name: 'Select',
  props: ['modelValue', 'options', 'placeholder', 'disabled'],
  emits: ['update:modelValue'],
  template: '<div data-test="select-stub" />'
}

const groups = [
  { id: 3, name: 'G3' },
  { id: 4, name: 'G4' }
]

function mountPanel() {
  return mount(BodySpillPanel, { props: { groups }, global: { stubs: { Select: SelectStub } } })
}

describe('BodySpillPanel', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    updateSpillSettings.mockImplementation(async (payload: { enabled: boolean; group_ids: number[] }) =>
      spillStatusFixture(payload)
    )
  })

  afterEach(() => {
    vi.useRealTimers()
  })

  it('shows off, turns on and asks for a group until one is picked', async () => {
    getSpillStatus.mockResolvedValue(spillStatusFixture())
    const wrapper = mountPanel()
    await flushPromises()

    const status = () => wrapper.get('[data-test="body-spill-status"]').attributes('data-status')
    expect(status()).toBe('off')
    expect(wrapper.find('[data-test="body-spill-saved"]').exists()).toBe(false)

    await wrapper.get('[data-test="body-spill-toggle"]').trigger('click')
    await flushPromises()
    expect(updateSpillSettings).toHaveBeenCalledWith({ enabled: true, group_ids: [] })
    expect(status()).toBe('nogroup')

    const select = wrapper.getComponent({ name: 'Select' })
    expect((select.props('options') as Array<{ value: number }>).map((o) => o.value)).toEqual([3, 4])
    select.vm.$emit('update:modelValue', 4)
    await flushPromises()
    expect(updateSpillSettings).toHaveBeenLastCalledWith({ enabled: true, group_ids: [4] })
    expect(status()).toBe('standby')
    expect(wrapper.findAll('[data-test="body-spill-group"]').map((w) => w.text().replace(/\s+/g, ' '))).toEqual(['G4 ×'])
    expect((wrapper.getComponent({ name: 'Select' }).props('options') as Array<{ value: number }>).map((o) => o.value)).toEqual([3])
  })

  it('shows what is saved while spilling and removes a group', async () => {
    getSpillStatus.mockResolvedValue(
      spillStatusFixture({ enabled: true, group_ids: [3, 4], state: { watermark_on: true, live: 12, live_bytes: 1.5 * GIB } })
    )
    const wrapper = mountPanel()
    await flushPromises()

    expect(wrapper.get('[data-test="body-spill-status"]').attributes('data-status')).toBe('active')
    expect(wrapper.get('[data-test="body-spill-saved"]').text()).toContain('1.50 GiB')
    expect(wrapper.get('[data-test="body-spill-saved"]').text()).toContain('12')
    expect(wrapper.find('[data-test="select-stub"]').exists()).toBe(false)

    await wrapper.findAll('[data-test="body-spill-group-remove"]')[0].trigger('click')
    await flushPromises()
    expect(updateSpillSettings).toHaveBeenCalledWith({ enabled: true, group_ids: [4] })
  })

  it('offers resume only when stopped by faults', async () => {
    getSpillStatus.mockResolvedValue(
      spillStatusFixture({
        enabled: true,
        group_ids: [4],
        state: { breaker: { tripped: true, tripped_at: '2026-12-14T05:00:00Z', ended: 1000, faults: 5, reads: 400 } }
      })
    )
    resetSpillBreaker.mockResolvedValue(spillStatusFixture({ enabled: true, group_ids: [4] }))
    const wrapper = mountPanel()
    await flushPromises()

    expect(wrapper.get('[data-test="body-spill-status"]').attributes('data-status')).toBe('tripped')
    await wrapper.get('[data-test="body-spill-reset"]').trigger('click')
    await flushPromises()
    expect(resetSpillBreaker).toHaveBeenCalledTimes(1)
    expect(wrapper.find('[data-test="body-spill-reset"]').exists()).toBe(false)
    expect(wrapper.get('[data-test="body-spill-status"]').attributes('data-status')).toBe('standby')
  })

  it('ignores the switch when the deployment has not enabled the component', async () => {
    getSpillStatus.mockResolvedValue(spillStatusFixture({ state: { component_enabled: false } }))
    const wrapper = mountPanel()
    await flushPromises()

    expect(wrapper.get('[data-test="body-spill-status"]').attributes('data-status')).toBe('unavailable')
    expect(wrapper.find('[data-test="body-spill-groups"]').exists()).toBe(false)
    await wrapper.get('[data-test="body-spill-toggle"]').trigger('click')
    await flushPromises()
    expect(updateSpillSettings).not.toHaveBeenCalled()
  })

  it('keeps the previous state and reports when saving fails', async () => {
    getSpillStatus.mockResolvedValue(spillStatusFixture({ enabled: true, group_ids: [4] }))
    updateSpillSettings.mockRejectedValue(new Error('boom'))
    const wrapper = mountPanel()
    await flushPromises()

    await wrapper.get('[data-test="body-spill-toggle"]').trigger('click')
    await flushPromises()
    expect(showError).toHaveBeenCalledWith('boom')
    expect(wrapper.get('[data-test="body-spill-status"]').attributes('data-status')).toBe('standby')
  })

  it('refreshes every 15 seconds without nagging on failure', async () => {
    vi.useFakeTimers()
    getSpillStatus.mockResolvedValue(spillStatusFixture())
    const wrapper = mountPanel()
    await flushPromises()
    expect(getSpillStatus).toHaveBeenCalledTimes(1)

    getSpillStatus.mockRejectedValue(new Error('down'))
    await vi.advanceTimersByTimeAsync(15_000)
    expect(getSpillStatus).toHaveBeenCalledTimes(2)
    expect(showError).not.toHaveBeenCalled()

    wrapper.unmount()
    await vi.advanceTimersByTimeAsync(30_000)
    expect(getSpillStatus).toHaveBeenCalledTimes(2)
  })
})
