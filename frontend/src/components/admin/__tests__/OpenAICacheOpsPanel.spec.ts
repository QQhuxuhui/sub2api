import { describe, expect, it, vi, beforeEach, afterEach } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import OpenAICacheOpsPanel from '../OpenAICacheOpsPanel.vue'

const showError = vi.fn()
const showSuccess = vi.fn()
vi.mock('@/stores/app', () => ({
  useAppStore: () => ({ showError, showSuccess })
}))

const getOpsOverview = vi.fn()
const estimateOps = vi.fn()
const getOpsHealth = vi.fn()
const updateExitSimulation = vi.fn()
vi.mock('@/api/admin/openaiCache', () => ({
  openaiCacheAPI: {
    getOpsOverview: (...args: unknown[]) => getOpsOverview(...args),
    estimateOps: (...args: unknown[]) => estimateOps(...args),
    getOpsHealth: (...args: unknown[]) => getOpsHealth(...args),
    updateExitSimulation: (...args: unknown[]) => updateExitSimulation(...args)
  }
}))
vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return { ...actual, useI18n: () => ({ t: (key: string) => key }) }
})

const table = [
  { max_seconds: 30, ratio: 96.5 },
  { max_seconds: 0, ratio: 37.5 }
]

const overview = () => ({
  hours: 24,
  config: {
    enabled: true,
    group_ids: [4, 99],
    gap_ratios: table,
    unknown_ratio: 95,
    groups: [{ group_id: 99, level: 10 }],
    overrides: [{ kind: 'user', id: 14, mode: 'lower' }]
  },
  groups: [
    { group_id: 4, name: '速刷', enabled: true, level: 50, custom_gap_ratios: [], requests: 1000, rate: 91.3, raw_rate: 60, revenue: 100, zero_big_pct: 3.5, spark: [80, null, 90] },
    { group_id: 8, name: 'Team', enabled: false, level: 50, custom_gap_ratios: [], requests: 0, rate: null, raw_rate: null, revenue: 0, zero_big_pct: null, spark: [null, null, null] }
  ],
  overrides: [{ kind: 'user', id: 14, mode: 'lower', name: 'u14' }]
})

const mountPanel = () => mount(OpenAICacheOpsPanel, { global: { stubs: { Select: true, LoadingSpinner: true } } })

describe('OpenAICacheOpsPanel', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    for (const f of [getOpsOverview, estimateOps, getOpsHealth, updateExitSimulation, showError, showSuccess]) f.mockReset()
    getOpsOverview.mockResolvedValue(overview())
    getOpsHealth.mockResolvedValue({ pairs: 100, cliff: 0, drop: 2 })
    estimateOps.mockImplementation(async (d: { level: number }) => ({
      curve: table.map((r) => ({ ...r, ratio: r.ratio + (d.level - 50) / 10 })),
      unknown_ratio: 95,
      rate: 91.3,
      est_rate: 91.3 + (d.level - 50) / 10,
      revenue: 100,
      est_revenue: 100 - (d.level - 50),
      basis: 'scaled'
    }))
    updateExitSimulation.mockImplementation(async (payload) => ({ config: payload }))
  })
  afterEach(() => vi.useRealTimers())

  const settle = async () => {
    await flushPromises()
    vi.advanceTimersByTime(300)
    await flushPromises()
  }

  it('显示分组卡片、预计与体验', async () => {
    const wrapper = mountPanel()
    await settle()
    expect(wrapper.get('[data-testid="openai-cache-ops-group-4"]').text()).toContain('91.3%')
    expect(estimateOps).toHaveBeenLastCalledWith({ group_id: 4, enabled: true, level: 50, gap_ratios: undefined, hours: 24 })
    expect(wrapper.get('[data-testid="openai-cache-ops-bars"]').text()).toContain('97%')
    expect(wrapper.get('[data-testid="openai-cache-ops-health"]').text()).toContain('2.0%')
    expect(wrapper.find('[data-testid="openai-cache-ops-save"]').exists()).toBe(false)
  })

  it('选积极档后预计更新，保存写出完整配置并保留页面外的分组', async () => {
    const wrapper = mountPanel()
    await settle()
    await wrapper.get('[data-testid="openai-cache-ops-preset-high"]').trigger('click')
    await settle()
    expect(estimateOps).toHaveBeenLastCalledWith(expect.objectContaining({ group_id: 4, level: 80 }))
    expect(wrapper.get('[data-testid="openai-cache-ops-estimate"]').text()).toContain('94.3%')

    await wrapper.get('[data-testid="openai-cache-ops-group-8"]').trigger('click')
    await wrapper.get('[data-testid="openai-cache-ops-toggle"]').trigger('click')
    await wrapper.get('[data-testid="openai-cache-ops-save"]').trigger('click')
    await flushPromises()

    expect(updateExitSimulation).toHaveBeenCalledWith({
      enabled: true,
      group_ids: [4, 8, 99],
      gap_ratios: table,
      unknown_ratio: 95,
      groups: [
        { group_id: 99, level: 10 },
        { group_id: 4, level: 80 }
      ],
      overrides: [{ kind: 'user', id: 14, mode: 'lower' }]
    })
    expect(showSuccess).toHaveBeenCalled()
  })

  it('保存时不带兜底开关（后端保留已存值）；高级设置改了开关后即使保留草稿也重新预计', async () => {
    getOpsOverview.mockResolvedValue({ ...overview(), config: { ...overview().config, upstream_floor: true } })
    const wrapper = mountPanel()
    await settle()
    await wrapper.get('[data-testid="openai-cache-ops-preset-high"]').trigger('click')
    await settle()
    const calls = estimateOps.mock.calls.length

    // 高级设置保存后父组件调用 load：草稿未保存，保留；开关已变，需按新口径重算。
    getOpsOverview.mockResolvedValue({ ...overview(), config: { ...overview().config, upstream_floor: false } })
    await (wrapper.vm as unknown as { load: () => Promise<void> }).load()
    await settle()
    expect(estimateOps.mock.calls.length).toBeGreaterThan(calls)
    expect(estimateOps).toHaveBeenLastCalledWith(expect.objectContaining({ group_id: 4, level: 80 }))

    await wrapper.get('[data-testid="openai-cache-ops-save"]').trigger('click')
    await flushPromises()
    expect(updateExitSimulation).toHaveBeenCalledTimes(1)
    expect(updateExitSimulation.mock.calls[0][0]).not.toHaveProperty('upstream_floor')
  })

  it('兜底口径变化后，防抖期间返回的旧预计不写回；新预计失败时不显示旧口径结果', async () => {
    getOpsOverview.mockResolvedValue({ ...overview(), config: { ...overview().config, upstream_floor: true } })
    const wrapper = mountPanel()
    await settle()
    await wrapper.get('[data-testid="openai-cache-ops-preset-high"]').trigger('click')
    // 旧口径的预计挂起，等口径切换后才返回。
    let resolveOld: (v: unknown) => void = () => {}
    estimateOps.mockImplementationOnce(() => new Promise((r) => { resolveOld = r }))
    vi.advanceTimersByTime(300)
    await flushPromises()

    getOpsOverview.mockResolvedValue({ ...overview(), config: { ...overview().config, upstream_floor: false } })
    estimateOps.mockRejectedValueOnce(new Error('x'))
    await (wrapper.vm as unknown as { load: () => Promise<void> }).load()
    await flushPromises()
    resolveOld({ curve: table, unknown_ratio: 95, rate: 91.3, est_rate: 12.3, revenue: 100, est_revenue: 1, basis: 'scaled' })
    await settle()
    expect(wrapper.get('[data-testid="openai-cache-ops-estimate"]').text()).not.toContain('12.3%')
  })

  it('保底可命中：已存值随保存带回，滑杆可改并进预计', async () => {
    const ov = overview()
    ov.groups[0] = { ...ov.groups[0], reach_floor: 95 } as (typeof ov.groups)[number]
    getOpsOverview.mockResolvedValue(ov)
    const wrapper = mountPanel()
    await settle()
    expect(estimateOps).toHaveBeenLastCalledWith(expect.objectContaining({ group_id: 4, reach_floor: 95 }))

    await wrapper.get('[data-testid="openai-cache-ops-preset-high"]').trigger('click')
    await wrapper.get('[data-testid="openai-cache-ops-save"]').trigger('click')
    await flushPromises()
    expect(updateExitSimulation.mock.calls[0][0].groups).toContainEqual({ group_id: 4, level: 80, reach_floor: 95 })

    // 只设保底、强度标准，也要写出该组
    await settle()
    await wrapper.get('[data-testid="openai-cache-ops-preset-standard"]').trigger('click')
    await wrapper.get('[data-testid="openai-cache-ops-reach-floor"]').setValue(90)
    await settle()
    expect(estimateOps).toHaveBeenLastCalledWith(expect.objectContaining({ group_id: 4, level: 50, reach_floor: 90 }))
    await wrapper.get('[data-testid="openai-cache-ops-save"]').trigger('click')
    await flushPromises()
    expect(updateExitSimulation.mock.calls[1][0].groups).toContainEqual({ group_id: 4, level: 50, reach_floor: 90 })
  })

  it('逐档微调写入该组自己的间隔表，撤销恢复', async () => {
    const wrapper = mountPanel()
    await settle()
    await wrapper.get('[data-testid="openai-cache-ops-tune"]').trigger('click')
    await wrapper.get('[data-testid="openai-cache-ops-dec-0"]').trigger('click')
    await settle()
    expect(estimateOps).toHaveBeenLastCalledWith(
      expect.objectContaining({ gap_ratios: [{ max_seconds: 30, ratio: 95.5 }, { max_seconds: 0, ratio: 37.5 }] })
    )
    expect(wrapper.find('[data-testid="openai-cache-ops-save"]').exists()).toBe(true)
    await wrapper.get('[data-testid="openai-cache-ops-undo"]').trigger('click')
    expect(wrapper.find('[data-testid="openai-cache-ops-save"]').exists()).toBe(false)
  })

  it('关掉全部分组时整体关闭，单独设置可改档', async () => {
    const wrapper = mountPanel()
    await settle()
    await wrapper.get('[data-testid="openai-cache-ops-toggle"]').trigger('click')
    await wrapper.get('[data-testid="openai-cache-ops-override-0-off"]').trigger('click')
    await wrapper.get('[data-testid="openai-cache-ops-save"]').trigger('click')
    await flushPromises()
    const payload = updateExitSimulation.mock.calls[0][0]
    expect(payload.group_ids).toEqual([99])
    expect(payload.enabled).toBe(true)
    expect(payload.overrides).toEqual([{ kind: 'user', id: 14, mode: 'off' }])
  })
})
