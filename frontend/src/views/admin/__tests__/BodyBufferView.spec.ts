import { flushPromises, mount } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import BodyBufferView from '../BodyBufferView.vue'
import { metrics, point, pointData } from '@/components/admin/bodyBuffer/__tests__/bodyBufferFixtures'

const { getMetrics, getSettings, updateSettings, getAll, showError } = vi.hoisted(() => ({
  getMetrics: vi.fn(),
  getSettings: vi.fn(),
  updateSettings: vi.fn(),
  getAll: vi.fn(),
  showError: vi.fn()
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    bodyBuffer: { getMetrics, getSettings, updateSettings },
    groups: { getAll }
  }
}))

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({ showSuccess: vi.fn(), showError })
}))

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return { ...actual, useI18n: () => ({ t: (key: string) => key }) }
})

vi.mock('vue-chartjs', () => ({
  Line: { name: 'Line', props: ['data', 'options'], template: '<div data-test="line-chart" />' }
}))

const SelectStub = {
  name: 'Select',
  props: ['modelValue', 'options'],
  emits: ['update:modelValue'],
  template: '<div />'
}

function mountView() {
  return mount(BodyBufferView, {
    global: { stubs: { AppLayout: { template: '<div><slot /></div>' }, Select: SelectStub } }
  })
}

function chartDatasets(wrapper: ReturnType<typeof mountView>, testId: string) {
  const chart = wrapper.find(`[data-test="${testId}"]`)
  const line = wrapper
    .findAllComponents({ name: 'Line' })
    .find((candidate) => chart.element.contains(candidate.element))
  if (!line) throw new Error(`no line chart rendered inside ${testId}`)
  return (line.props('data') as { datasets: Array<{ data: Array<number | null>; pointBackgroundColor: string[]; borderColor: string }> }).datasets
}

describe('BodyBufferView', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    getSettings.mockResolvedValue({ enabled: true })
    updateSettings.mockImplementation(async (payload: { enabled: boolean }) => payload)
    getAll.mockResolvedValue([{ id: 4, name: 'G4', platform: 'openai' }])
    getMetrics.mockResolvedValue(
      metrics([point(0, pointData()), point(1, null), point(2, pointData(), true), point(3, pointData())])
    )
  })

  afterEach(() => {
    vi.useRealTimers()
  })

  it('loads the last hour on mount and renders tiles, badges and charts', async () => {
    const wrapper = mountView()
    await flushPromises()

    expect(getSettings).toHaveBeenCalledTimes(1)
    expect(getMetrics).toHaveBeenCalledTimes(1)
    const [params, options] = getMetrics.mock.calls[0]
    const start = Date.parse(params.start_time)
    const end = Date.parse(params.end_time)
    expect(end - start).toBe(60 * 60 * 1000)
    expect(Math.abs(Date.now() - end)).toBeLessThan(60 * 1000)
    expect(params).not.toHaveProperty('group_id')
    expect(options.signal).toBeInstanceOf(AbortSignal)

    expect(wrapper.find('[data-test="body-buffer-empty"]').exists()).toBe(false)
    expect(wrapper.findAll('[data-test="line-chart"]')).toHaveLength(4)

    // 预算 2/8 GiB；>5MiB 4 个请求拒 2 个。
    const budget = wrapper.find('[data-test="body-buffer-tile-budget"]').text()
    expect(budget).toContain('25.0%')
    expect(budget).toContain('2.00 GiB / 8.00 GiB')
    expect(wrapper.find('[data-test="body-buffer-tile-heap"]').text()).toContain('4.00 GiB')
    expect(wrapper.find('[data-test="body-buffer-tile-container"]').text()).toContain('6.00 GiB')
    const reject = wrapper.find('[data-test="body-buffer-tile-reject"]').text()
    expect(reject).toContain('50.0%')
    expect(reject).toContain('2 / 4')

    expect(wrapper.find('[data-test="body-buffer-unknown-rejected"]').text()).toContain('3')
    expect(wrapper.find('[data-test="body-buffer-wait-samples"]').text()).toContain('12')
    expect(wrapper.find('[data-test="body-buffer-wait-missing"]').text()).toContain('7')
    expect(wrapper.find('[data-test="body-buffer-incomplete"]').text()).toContain('1')
    expect(wrapper.find('[data-test="body-buffer-chart-memory"]').text()).toContain('admin.bodyBuffer.badges.global')
    expect(wrapper.find('[data-test="body-buffer-chart-retry"]').text()).toContain('admin.bodyBuffer.badges.http')
    wrapper.unmount()
  })

  it('breaks the line at missing buckets and draws incomplete points hollow', async () => {
    const wrapper = mountView()
    await flushPromises()

    const memory = chartDatasets(wrapper, 'body-buffer-chart-memory')
    expect(memory).toHaveLength(3)
    expect(memory[0].data).toEqual([2, null, 2, 2])
    expect(memory[0].pointBackgroundColor[0]).toBe(memory[0].borderColor)
    expect(memory[0].pointBackgroundColor[2]).not.toBe(memory[0].borderColor)
    expect(memory[0].pointBackgroundColor[3]).toBe(memory[0].borderColor)

    expect(chartDatasets(wrapper, 'body-buffer-chart-reject').map((d) => d.data)).toEqual([
      [0, null, 0, 0],
      [10, null, 10, 10],
      [50, null, 50, 50]
    ])
    expect(chartDatasets(wrapper, 'body-buffer-chart-wait').map((d) => d.data)).toEqual([
      [1.5, null, 1.5, 1.5],
      [4, null, 4, 4]
    ])
    expect(chartDatasets(wrapper, 'body-buffer-chart-retry')[0].data).toEqual([75, null, 75, 75])
    wrapper.unmount()
  })

  it('shows the empty state when every bucket is missing', async () => {
    getMetrics.mockResolvedValue(metrics([point(0, null), point(1, null)]))
    const wrapper = mountView()
    await flushPromises()

    expect(wrapper.find('[data-test="body-buffer-empty"]').exists()).toBe(true)
    expect(wrapper.find('[data-test="body-buffer-empty"]').text()).toContain('admin.bodyBuffer.empty')
    expect(wrapper.findAll('[data-test="line-chart"]')).toHaveLength(0)
    wrapper.unmount()
  })

  it('saves the collection switch and reflects the saved value', async () => {
    const wrapper = mountView()
    await flushPromises()
    const toggle = wrapper.find('[data-test="body-buffer-toggle"]')
    expect(toggle.attributes('aria-checked')).toBe('true')

    await toggle.trigger('click')
    expect(toggle.attributes('aria-checked')).toBe('false')
    await flushPromises()

    expect(updateSettings).toHaveBeenCalledWith({ enabled: false })
    expect(toggle.attributes('aria-checked')).toBe('false')
    expect(showError).not.toHaveBeenCalled()
    wrapper.unmount()
  })

  it('rolls the switch back and reports the error when saving fails', async () => {
    let rejectSave: (reason: unknown) => void = () => {}
    updateSettings.mockImplementation(() => new Promise((_, reject) => (rejectSave = reject)))
    const wrapper = mountView()
    await flushPromises()
    const toggle = wrapper.find('[data-test="body-buffer-toggle"]')

    await toggle.trigger('click')
    expect(toggle.attributes('aria-checked')).toBe('false')
    rejectSave({ response: { data: { message: 'boom' } } })
    await flushPromises()

    expect(updateSettings).toHaveBeenCalledWith({ enabled: false })
    expect(toggle.attributes('aria-checked')).toBe('true')
    expect(showError).toHaveBeenCalledWith('boom')
    wrapper.unmount()
  })

  it('ignores a settings response that arrives after the user already switched', async () => {
    let resolveSettings: (value: unknown) => void = () => {}
    getSettings.mockImplementationOnce(() => new Promise((resolve) => (resolveSettings = resolve)))
    updateSettings.mockResolvedValue({ enabled: true })
    const wrapper = mountView()
    await flushPromises()
    const toggle = wrapper.find('[data-test="body-buffer-toggle"]')
    expect(toggle.attributes('aria-checked')).toBe('false')

    // 初始读取还没返回，用户先把采集打开并保存成功。
    await toggle.trigger('click')
    await flushPromises()
    expect(updateSettings).toHaveBeenCalledWith({ enabled: true })
    expect(toggle.attributes('aria-checked')).toBe('true')

    // 迟到的旧读取结果不得把开关改回去。
    resolveSettings({ enabled: false })
    await flushPromises()
    expect(toggle.attributes('aria-checked')).toBe('true')
    wrapper.unmount()
  })

  it('drops the previous result when a filter change fails to load', async () => {
    const wrapper = mountView()
    await flushPromises()
    expect(wrapper.find('[data-test="body-buffer-empty"]').exists()).toBe(false)
    const [, group] = wrapper.findAllComponents(SelectStub)

    getMetrics.mockRejectedValueOnce({ response: { data: { message: 'boom' } } })
    group.vm.$emit('update:modelValue', 4)
    await flushPromises()

    expect(showError).toHaveBeenCalledWith('boom')
    // 选择器已是分组 4，页面不得继续展示上一个分组的数据。
    expect(wrapper.find('[data-test="body-buffer-empty"]').exists()).toBe(true)
    wrapper.unmount()
  })

  it('reloads with the chosen range and group, aborting the request in flight', async () => {
    const wrapper = mountView()
    await flushPromises()
    const [range, group] = wrapper.findAllComponents(SelectStub)

    let resolveFirst: (value: unknown) => void = () => {}
    getMetrics.mockImplementationOnce(() => new Promise((resolve) => (resolveFirst = resolve)))
    range.vm.$emit('update:modelValue', '24h')
    await flushPromises()
    const pendingSignal = getMetrics.mock.calls[1][1].signal as AbortSignal
    expect(pendingSignal.aborted).toBe(false)

    group.vm.$emit('update:modelValue', 4)
    await flushPromises()
    expect(pendingSignal.aborted).toBe(true)

    const [params] = getMetrics.mock.calls[2]
    expect(Date.parse(params.end_time) - Date.parse(params.start_time)).toBe(24 * 60 * 60 * 1000)
    expect(params.group_id).toBe(4)

    // 被取代的请求晚到也不得覆盖新结果。
    resolveFirst(metrics([point(0, null)]))
    await flushPromises()
    expect(wrapper.find('[data-test="body-buffer-empty"]').exists()).toBe(false)
    wrapper.unmount()
  })

  it('refreshes every minute and stops after unmount', async () => {
    vi.useFakeTimers()
    const wrapper = mountView()
    await flushPromises()
    expect(getMetrics).toHaveBeenCalledTimes(1)

    await vi.advanceTimersByTimeAsync(60_000)
    expect(getMetrics).toHaveBeenCalledTimes(2)

    wrapper.unmount()
    await vi.advanceTimersByTimeAsync(180_000)
    expect(getMetrics).toHaveBeenCalledTimes(2)
  })
})
