import { describe, expect, it, vi, beforeEach } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import OpenAICacheExitSimCard from '../OpenAICacheExitSimCard.vue'

const showError = vi.fn()
const showSuccess = vi.fn()
vi.mock('@/stores/app', () => ({
  useAppStore: () => ({ showError, showSuccess })
}))

const getExitSimulation = vi.fn()
const updateExitSimulation = vi.fn()
vi.mock('@/api/admin/openaiCache', () => ({
  openaiCacheAPI: {
    getExitSimulation: (...args: unknown[]) => getExitSimulation(...args),
    updateExitSimulation: (...args: unknown[]) => updateExitSimulation(...args)
  }
}))
vi.mock('@/api/admin', () => ({
  adminAPI: { groups: { getAll: vi.fn().mockResolvedValue([]) } }
}))
vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return { ...actual, useI18n: () => ({ t: (key: string) => key }) }
})

const config = () => ({
  enabled: false,
  group_ids: [] as number[],
  gap_ratios: [
    { max_seconds: 30, ratio: 96.5 },
    { max_seconds: 0, ratio: 37.5 }
  ],
  unknown_ratio: 95
})

const mountCard = () => mount(OpenAICacheExitSimCard, { global: { stubs: { GroupSelector: true } } })

describe('OpenAICacheExitSimCard', () => {
  beforeEach(() => {
    getExitSimulation.mockReset()
    updateExitSimulation.mockReset()
    showError.mockReset()
    showSuccess.mockReset()
  })

  it('读取后可开启并保存完整配置', async () => {
    getExitSimulation.mockResolvedValue({ config: config() })
    updateExitSimulation.mockImplementation(async (payload) => ({ config: payload }))
    const wrapper = mountCard()
    await flushPromises()
    expect(wrapper.emitted('loaded')?.[0]).toEqual([false])

    await wrapper.get('[data-testid="openai-cache-exit-toggle"]').trigger('click')
    await wrapper.get('[data-testid="openai-cache-exit-expand"]').trigger('click')
    await wrapper.get('[data-testid="openai-cache-exit-ratio-0"]').setValue('90')
    await wrapper.get('[data-testid="openai-cache-exit-save"]').trigger('click')
    await flushPromises()

    expect(updateExitSimulation).toHaveBeenCalledWith({
      enabled: true,
      group_ids: [],
      gap_ratios: [
        { max_seconds: 30, ratio: 90 },
        { max_seconds: 0, ratio: 37.5 }
      ],
      unknown_ratio: 95,
      upstream_floor: false
    })
    expect(showSuccess).toHaveBeenCalled()
    expect(wrapper.emitted('loaded')?.[1]).toEqual([true])
  })

  it('读入已存的兜底开关，切换后随保存提交', async () => {
    getExitSimulation.mockResolvedValue({ config: { ...config(), upstream_floor: true } })
    updateExitSimulation.mockImplementation(async (payload) => ({ config: payload }))
    const wrapper = mountCard()
    await flushPromises()
    const floor = wrapper.get('[data-testid="openai-cache-exit-floor"]')
    expect(floor.attributes('aria-checked')).toBe('true')

    await floor.trigger('click')
    expect(floor.attributes('aria-checked')).toBe('false')
    await wrapper.get('[data-testid="openai-cache-exit-save"]').trigger('click')
    await flushPromises()
    expect(updateExitSimulation).toHaveBeenCalledWith(expect.objectContaining({ upstream_floor: false }))
  })

  it('未设置兜底开关时默认关闭（以模拟为准）', async () => {
    getExitSimulation.mockResolvedValue({ config: config() })
    const wrapper = mountCard()
    await flushPromises()
    expect(wrapper.get('[data-testid="openai-cache-exit-floor"]').attributes('aria-checked')).toBe('false')
  })

  it('比例越界时不提交', async () => {
    getExitSimulation.mockResolvedValue({ config: config() })
    const wrapper = mountCard()
    await flushPromises()
    await wrapper.get('[data-testid="openai-cache-exit-expand"]').trigger('click')
    await wrapper.get('[data-testid="openai-cache-exit-unknown"]').setValue('120')
    await wrapper.get('[data-testid="openai-cache-exit-save"]').trigger('click')
    await flushPromises()
    expect(updateExitSimulation).not.toHaveBeenCalled()
    expect(showError).toHaveBeenCalled()
  })

  it('读取失败前不显示保存', async () => {
    getExitSimulation.mockRejectedValue(new Error('x'))
    const wrapper = mountCard()
    await flushPromises()
    expect(wrapper.find('[data-testid="openai-cache-exit-save"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="openai-cache-exit-reload"]').exists()).toBe(true)
  })
})
