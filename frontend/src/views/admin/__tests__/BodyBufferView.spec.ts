import { flushPromises, mount } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import BodyBufferView from '../BodyBufferView.vue'
import { GIB, metrics, point, pointData, spillPoint, spillStatusFixture } from '@/components/admin/bodyBuffer/__tests__/bodyBufferFixtures'

const { getMetrics, getGroups, getSettings, updateSettings, getSpillStatus, getAll, showError } = vi.hoisted(() => ({
  getMetrics: vi.fn(),
  getGroups: vi.fn(),
  getSettings: vi.fn(),
  updateSettings: vi.fn(),
  getSpillStatus: vi.fn(),
  getAll: vi.fn(),
  showError: vi.fn()
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    bodyBuffer: { getMetrics, getGroups, getSettings, updateSettings, getSpillStatus },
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
  Line: { name: 'Line', props: ['data', 'options'], template: '<div data-test="line-chart" />' },
  Bar: { name: 'Bar', props: ['data', 'options'], template: '<div data-test="bar-chart" />' }
}))

const SelectStub = {
  name: 'Select',
  props: ['modelValue', 'options'],
  emits: ['update:modelValue'],
  template: '<div />'
}

const ConfirmDialogStub = {
  name: 'ConfirmDialog',
  props: ['show', 'title', 'message', 'danger'],
  emits: ['confirm', 'cancel'],
  template: '<div v-if="show" data-test="confirm-dialog" />'
}

type Wrapper = ReturnType<typeof mountView>

function mountView() {
  return mount(BodyBufferView, {
    global: {
      stubs: { AppLayout: { template: '<div><slot /></div>' }, Select: SelectStub, ConfirmDialog: ConfirmDialogStub }
    }
  })
}

async function openMore(wrapper: Wrapper) {
  const details = wrapper.find('[data-test="body-buffer-more"]')
  ;(details.element as HTMLDetailsElement).open = true
  await details.trigger('toggle')
}

function chartDatasets(wrapper: Wrapper, testId: string, kind: 'Line' | 'Bar' = 'Line') {
  const chart = wrapper.find(`[data-test="${testId}"]`)
  const found = wrapper.findAllComponents({ name: kind }).find((candidate) => chart.element.contains(candidate.element))
  if (!found) throw new Error(`no ${kind} chart rendered inside ${testId}`)
  return (
    found.props('data') as {
      datasets: Array<{ data: Array<number | null>; pointBackgroundColor: string[]; borderColor: string; borderDash?: number[] }>
    }
  ).datasets
}

const groupRows = [
  { group_id: 4, requests: 400, rejected: 30, large_requests: 40, large_rejected: 30 },
  { group_id: 9, requests: 100, rejected: 2, large_requests: 0, large_rejected: 0 },
  { group_id: 7, requests: 900, rejected: 0, large_requests: 0, large_rejected: 0 }
]

describe('BodyBufferView', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    getSettings.mockResolvedValue({ enabled: true })
    updateSettings.mockImplementation(async (payload: { enabled: boolean }) => payload)
    getSpillStatus.mockResolvedValue(spillStatusFixture())
    getAll.mockResolvedValue([{ id: 4, name: 'G4', platform: 'openai' }])
    getGroups.mockResolvedValue({ groups: groupRows, truncated: false })
    getMetrics.mockResolvedValue(
      metrics([point(0, pointData()), point(1, null), point(2, pointData(), true), point(3, pointData())])
    )
  })

  afterEach(() => {
    vi.useRealTimers()
  })

  it('answers at a glance: status, rejected requests and buffer memory', async () => {
    const wrapper = mountView()
    await flushPromises()

    expect(getMetrics).toHaveBeenCalledTimes(1)
    const [params, options] = getMetrics.mock.calls[0]
    const start = Date.parse(params.start_time)
    const end = Date.parse(params.end_time)
    expect(end - start).toBe(60 * 60 * 1000)
    expect(Math.abs(Date.now() - end)).toBeLessThan(60 * 1000)
    expect(params).not.toHaveProperty('group_id')
    expect(options.signal).toBeInstanceOf(AbortSignal)
    expect(getGroups).toHaveBeenCalledWith({ start_time: params.start_time, end_time: params.end_time }, options)

    const status = wrapper.find('[data-test="body-buffer-status"]')
    expect(status.attributes('data-status')).toBe('ok')
    expect(status.text()).toBe('admin.bodyBuffer.status.ok')

    // 摘要里 114 个请求、3 个被拒（1 + 2）。
    expect(wrapper.find('[data-test="body-buffer-rejected-count"]').text()).toBe('3')
    const share = wrapper.find('[data-test="body-buffer-rejected-share"]').text()
    expect(share).toContain('2.6%')
    expect(share).toContain('114')

    // 最近的缓冲内存 2 / 8 GiB。
    expect(wrapper.find('[data-test="body-buffer-memory-percent"]').text()).toBe('25%')
    expect(wrapper.find('[data-test="body-buffer-memory-detail"]').text()).toBe('2.0 GiB / 8.0 GiB')
    expect(wrapper.find('[role="progressbar"]').attributes('aria-valuenow')).toBe('25')

    // 首屏只有两张图：被拒个数（柱）与缓冲内存（已用 + 上限虚线）。
    expect(wrapper.findAll('[data-test="bar-chart"]')).toHaveLength(1)
    expect(wrapper.findAll('[data-test="line-chart"]')).toHaveLength(1)
    expect(chartDatasets(wrapper, 'body-buffer-chart-rejected', 'Bar')[0].data).toEqual([3, null, 3, 3])
    const buffer = chartDatasets(wrapper, 'body-buffer-chart-buffer')
    expect(buffer.map((d) => d.data)).toEqual([
      [2, null, 2, 2],
      [8, null, 8, 8]
    ])
    expect(buffer[1].borderDash).toEqual([6, 4])

    // 技术细节与开关默认收起。
    expect(wrapper.find('[data-test="body-buffer-toggle"]').exists()).toBe(false)
    expect(wrapper.find('[data-test="body-buffer-chart-wait"]').exists()).toBe(false)
    wrapper.unmount()
  })

  it.each([
    ['rejecting', { rejected: 5 }, true],
    ['tight', { budget_used: 7 * GIB }, true],
    ['ok', {}, true],
    ['unknown', { requests: 0, budget_used: null, budget_limit: null }, true],
    ['off', { requests: 0, budget_used: null, budget_limit: null }, false]
  ])('shows the %s status', async (expected, recentOverrides, recording) => {
    getSettings.mockResolvedValue({ enabled: recording })
    getMetrics.mockResolvedValue(metrics([point(0, pointData())], {}, recentOverrides))
    const wrapper = mountView()
    await flushPromises()

    const status = wrapper.find('[data-test="body-buffer-status"]')
    expect(status.attributes('data-status')).toBe(expected)
    expect(status.text()).toBe(`admin.bodyBuffer.status.${expected}`)
    wrapper.unmount()
  })

  it('says there is nothing to show instead of drawing an empty chart when nothing was rejected', async () => {
    const calm = pointData({
      sizes: {
        unknown: { n: 0, b: 0 },
        le_1m: { n: 100, b: 1 },
        le_5m: { n: 10, b: 1 },
        gt_5m: { n: 4, b: 1 }
      }
    })
    getMetrics.mockResolvedValue(metrics([point(0, calm), point(1, calm)], { sizes: calm.sizes }))
    const wrapper = mountView()
    await flushPromises()

    expect(wrapper.find('[data-test="body-buffer-rejected-count"]').text()).toBe('0')
    expect(wrapper.find('[data-test="body-buffer-rejected-share"]').text()).toBe('admin.bodyBuffer.rejected.of 114')
    expect(wrapper.findAll('[data-test="bar-chart"]')).toHaveLength(0)
    expect(wrapper.find('[data-test="body-buffer-bar-zero"]').text()).toBe('admin.bodyBuffer.rejected.none')
    wrapper.unmount()
  })

  it('lists the affected groups and narrows to one on click', async () => {
    const wrapper = mountView()
    await flushPromises()

    const rows = wrapper.findAll('[data-test="body-buffer-group-row"]')
    expect(rows).toHaveLength(2) // 没有被拒的分组不列出
    expect(rows[0].text()).toContain('G4')
    expect(rows[0].text()).toContain('400')
    expect(rows[0].text()).toContain('30')
    expect(rows[0].text()).toContain('7.5%')
    expect(rows[1].text()).toContain('#9') // 不认识的分组显示编号

    await rows[0].find('button').trigger('click')
    await flushPromises()

    expect(getMetrics).toHaveBeenCalledTimes(2)
    expect(getMetrics.mock.calls[1][0].group_id).toBe(4)
    expect(getGroups).toHaveBeenCalledTimes(1) // 已经选了分组，不再取拆分
    expect(wrapper.find('[data-test="body-buffer-groups"]').exists()).toBe(false)
    wrapper.unmount()
  })

  it('says so plainly when no group was rejected, and survives a failed breakdown', async () => {
    getGroups.mockResolvedValue({ groups: [groupRows[2]], truncated: false })
    const wrapper = mountView()
    await flushPromises()
    expect(wrapper.find('[data-test="body-buffer-groups-none"]').text()).toBe('admin.bodyBuffer.groups.none')
    wrapper.unmount()

    const consoleError = vi.spyOn(console, 'error').mockImplementation(() => {})
    getGroups.mockRejectedValue(new Error('boom'))
    const failed = mountView()
    await flushPromises()
    expect(failed.find('[data-test="body-buffer-rejected-count"]').text()).toBe('3')
    expect(failed.find('[data-test="body-buffer-groups-none"]').exists()).toBe(true)
    expect(showError).not.toHaveBeenCalled()
    consoleError.mockRestore()
    failed.unmount()
  })

  it('keeps the technical charts and badges under "more"', async () => {
    const wrapper = mountView()
    await flushPromises()
    await openMore(wrapper)

    expect(wrapper.findAll('[data-test="line-chart"]')).toHaveLength(5)
    const memory = chartDatasets(wrapper, 'body-buffer-chart-memory')
    expect(memory).toHaveLength(3)
    expect(memory[0].data).toEqual([2, null, 2, 2])
    // 不完整的点画成空心，缺测断线。
    expect(memory[0].pointBackgroundColor[0]).toBe(memory[0].borderColor)
    expect(memory[0].pointBackgroundColor[2]).not.toBe(memory[0].borderColor)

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

    expect(wrapper.find('[data-test="body-buffer-heap"]').text()).toContain('4.00 GiB')
    expect(wrapper.find('[data-test="body-buffer-container"]').text()).toContain('6.00 GiB')
    expect(wrapper.find('[data-test="body-buffer-unknown-rejected"]').text()).toContain('3')
    expect(wrapper.find('[data-test="body-buffer-wait-samples"]').text()).toContain('12')
    expect(wrapper.find('[data-test="body-buffer-wait-missing"]').text()).toContain('7')
    expect(wrapper.find('[data-test="body-buffer-incomplete"]').text()).toContain('1')
    wrapper.unmount()
  })

  it('shows the empty state when every bucket is missing', async () => {
    getMetrics.mockResolvedValue(metrics([point(0, null), point(1, null)]))
    const wrapper = mountView()
    await flushPromises()

    expect(wrapper.find('[data-test="body-buffer-empty"]').exists()).toBe(true)
    expect(wrapper.find('[data-test="body-buffer-empty"]').text()).toContain('admin.bodyBuffer.empty')
    expect(wrapper.findAll('[data-test="line-chart"]')).toHaveLength(0)
    expect(wrapper.findAll('[data-test="bar-chart"]')).toHaveLength(0)
    wrapper.unmount()
  })

  it('asks before it stops recording, and stops only on confirm', async () => {
    const wrapper = mountView()
    await flushPromises()
    await openMore(wrapper)
    const toggle = wrapper.find('[data-test="body-buffer-toggle"]')
    expect(toggle.attributes('aria-checked')).toBe('true')

    await toggle.trigger('click')
    expect(wrapper.find('[data-test="confirm-dialog"]').exists()).toBe(true)
    expect(updateSettings).not.toHaveBeenCalled()
    expect(toggle.attributes('aria-checked')).toBe('true')

    wrapper.findComponent(ConfirmDialogStub).vm.$emit('cancel')
    await flushPromises()
    expect(wrapper.find('[data-test="confirm-dialog"]').exists()).toBe(false)
    expect(updateSettings).not.toHaveBeenCalled()

    await toggle.trigger('click')
    wrapper.findComponent(ConfirmDialogStub).vm.$emit('confirm')
    await flushPromises()
    expect(updateSettings).toHaveBeenCalledWith({ enabled: false })
    expect(toggle.attributes('aria-checked')).toBe('false')
    expect(showError).not.toHaveBeenCalled()
    wrapper.unmount()
  })

  it('starts recording without asking, and rolls back when saving fails', async () => {
    getSettings.mockResolvedValue({ enabled: false })
    let rejectSave: (reason: unknown) => void = () => {}
    updateSettings.mockImplementation(() => new Promise((_, reject) => (rejectSave = reject)))
    const wrapper = mountView()
    await flushPromises()
    await openMore(wrapper)
    const toggle = wrapper.find('[data-test="body-buffer-toggle"]')

    await toggle.trigger('click')
    expect(wrapper.find('[data-test="confirm-dialog"]').exists()).toBe(false)
    expect(updateSettings).toHaveBeenCalledWith({ enabled: true })
    expect(toggle.attributes('aria-checked')).toBe('true')

    rejectSave({ response: { data: { message: 'boom' } } })
    await flushPromises()
    expect(toggle.attributes('aria-checked')).toBe('false')
    expect(showError).toHaveBeenCalledWith('boom')
    wrapper.unmount()
  })

  it('ignores a settings response that arrives after the user already switched', async () => {
    let resolveSettings: (value: unknown) => void = () => {}
    getSettings.mockImplementationOnce(() => new Promise((resolve) => (resolveSettings = resolve)))
    updateSettings.mockResolvedValue({ enabled: true })
    const wrapper = mountView()
    await flushPromises()
    await openMore(wrapper)
    const toggle = wrapper.find('[data-test="body-buffer-toggle"]')
    expect(toggle.attributes('aria-checked')).toBe('false')

    // 初始读取还没返回，用户先把记录打开并保存成功。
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
    expect(wrapper.find('[data-test="body-buffer-rejected-count"]').text()).toBe('—')
    expect(wrapper.find('[data-test="body-buffer-status"]').attributes('data-status')).toBe('unknown')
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

  it('refreshes every minute without nagging, and stops on unmount', async () => {
    vi.useFakeTimers()
    const wrapper = mountView()
    await flushPromises()
    expect(getMetrics).toHaveBeenCalledTimes(1)

    getMetrics.mockRejectedValueOnce(new Error('background failure'))
    await vi.advanceTimersByTimeAsync(60_000)
    expect(getMetrics).toHaveBeenCalledTimes(2)
    expect(showError).not.toHaveBeenCalled()
    // 后台刷新失败时保留上一次成功的结果。
    expect(wrapper.find('[data-test="body-buffer-rejected-count"]').text()).toBe('3')

    wrapper.unmount()
    await vi.advanceTimersByTimeAsync(180_000)
    expect(getMetrics).toHaveBeenCalledTimes(2)
  })

  it('shows the spill panel and, once there is spill data, the saved-memory line and the activity chart', async () => {
    getMetrics.mockResolvedValue(
      metrics([point(0, pointData({ spill: spillPoint(GIB, 3) })), point(1, pointData({ spill: spillPoint(2 * GIB, 5) }))])
    )
    const wrapper = mountView()
    await flushPromises()

    expect(wrapper.find('[data-test="body-spill-panel"]').exists()).toBe(true)
    const buffer = wrapper.findAllComponents({ name: 'Line' })[0]
    const labels = (buffer.props('data') as { datasets: Array<{ label: string; data: unknown[] }> }).datasets
    expect(labels.map((d) => d.label)).toContain('admin.bodyBuffer.spill.saved')
    expect(labels.find((d) => d.label === 'admin.bodyBuffer.spill.saved')?.data).toEqual([1, 2])

    await openMore(wrapper)
    expect(wrapper.find('[data-test="body-buffer-chart-spill"]').exists()).toBe(true)
  })

  it('keeps the spill line and chart away when nothing was ever spilled', async () => {
    const wrapper = mountView()
    await flushPromises()

    const buffer = wrapper.findAllComponents({ name: 'Line' })[0]
    const labels = (buffer.props('data') as { datasets: Array<{ label: string }> }).datasets.map((d) => d.label)
    expect(labels).not.toContain('admin.bodyBuffer.spill.saved')
    await openMore(wrapper)
    expect(wrapper.find('[data-test="body-buffer-chart-spill"]').exists()).toBe(false)
  })
})
