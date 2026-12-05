import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { defineComponent, h } from 'vue'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import zh from '@/i18n/locales/zh'
import type { TeamBreakdownResponse } from '../types'
import { M, makeBreakdown } from './breakdownFixture'

const { getTeamPeriodBreakdown } = vi.hoisted(() => ({ getTeamPeriodBreakdown: vi.fn() }))
vi.mock('@/features/team/api', () => ({ getTeamPeriodBreakdown }))
vi.mock('../api', () => ({ getTeamPeriodBreakdown }))

// 图表只断言传进去的数据，不跑 canvas
vi.mock('vue-chartjs', () => ({
  Bar: defineComponent({
    name: 'Bar',
    props: ['data', 'options'],
    setup: (p) => () => h('div', { class: 'chart-data' }, JSON.stringify(p.data)),
  }),
}))

// 真实中文词条 + 嵌套键查找：漏加 i18n 键会让断言拿到裸 key 而失败
vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({
      t: (key: string, params?: Record<string, unknown>) => {
        const raw = key.split('.').reduce<any>((acc, k) => acc?.[k], zh)
        if (typeof raw !== 'string') return key
        return raw.replace(/\{(\w+)\}/g, (_m, k: string) => String(params?.[k] ?? ''))
      },
    }),
  }
})

import PeriodBreakdownPanel from '../PeriodBreakdownPanel.vue'
import BreakdownQuickDates from '../BreakdownQuickDates.vue'

const bd = (zh as any).team.breakdown as Record<string, string>

function deferred<T>() {
  let resolve!: (v: T) => void
  let reject!: (e: unknown) => void
  const promise = new Promise<T>((res, rej) => {
    resolve = res
    reject = rej
  })
  return { promise, resolve, reject }
}

async function mountPanel(resp: TeamBreakdownResponse = makeBreakdown(), props = { startDate: '2026-11-05', endDate: '2026-11-15' }) {
  getTeamPeriodBreakdown.mockResolvedValue(resp)
  const w = mount(PeriodBreakdownPanel, { props, global: { stubs: { RouterLink: { template: '<a data-testid="router-link"><slot /></a>' } } } })
  await flushPromises()
  return w
}

const clickSeg = async (w: VueWrapper, group: string, v: string) => {
  await w.get(`[data-testid="${group}"] [data-v="${v}"]`).trigger('click')
  await flushPromises()
}
const chartData = (w: VueWrapper) => JSON.parse(w.get('.chart-data').text())
const headTexts = (w: VueWrapper) => w.findAll('[data-testid="bd-table"] thead th').map((x) => x.text())

const readBlob = (b: Blob) =>
  new Promise<string>((res) => {
    const r = new FileReader()
    r.onload = () => res(String(r.result))
    r.readAsText(b)
  })

let clickSpy: ReturnType<typeof vi.spyOn>
let downloads: { name: string; blob: Blob }[]

beforeEach(() => {
  getTeamPeriodBreakdown.mockReset()
  downloads = []
  let lastBlob: Blob | null = null
  ;(URL as any).createObjectURL = vi.fn((b: Blob) => {
    lastBlob = b
    return 'blob:x'
  })
  ;(URL as any).revokeObjectURL = vi.fn()
  clickSpy = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(function (this: HTMLAnchorElement) {
    downloads.push({ name: this.download, blob: lastBlob! })
  })
})
afterEach(() => clickSpy.mockRestore())

describe('请求', () => {
  it('首次按日期与默认粒度 day 请求，并透传 AbortSignal', async () => {
    await mountPanel()
    expect(getTeamPeriodBreakdown).toHaveBeenCalledTimes(1)
    const [params, signal] = getTeamPeriodBreakdown.mock.calls[0]
    expect(params).toEqual({ start_date: '2026-11-05', end_date: '2026-11-15', granularity: 'day' })
    expect(signal).toBeInstanceOf(AbortSignal)
  })

  it('维度、指标、模型筛选、聚焦、展开都不发请求', async () => {
    const w = await mountPanel()
    await clickSeg(w, 'bd-dim', 'model')
    await clickSeg(w, 'bd-metric', 'requests')
    await clickSeg(w, 'bd-dim', 'key')
    await w.get('[data-testid="bd-model-btn"]').trigger('click')
    await w.get('input[data-model="gpt-6.1"]').setValue(false)
    await w.get('[data-testid="bd-legend"] button').trigger('click')
    await w.get('[data-testid="bd-expand"]').trigger('click')
    await flushPromises()
    expect(getTeamPeriodBreakdown).toHaveBeenCalledTimes(1)
  })

  it('粒度与日期变化会请求；旧请求被取消，旧响应不覆盖新响应', async () => {
    const w = await mountPanel()
    const a = deferred<TeamBreakdownResponse>()
    getTeamPeriodBreakdown.mockReturnValueOnce(a.promise)
    await clickSeg(w, 'bd-gran', 'week')
    expect(getTeamPeriodBreakdown.mock.calls[1][0].granularity).toBe('week')
    const sigA = getTeamPeriodBreakdown.mock.calls[1][1] as AbortSignal

    const newer = makeBreakdown({ grand_total: M(7777, 1, 1) })
    getTeamPeriodBreakdown.mockResolvedValueOnce(newer)
    await w.setProps({ startDate: '2026-11-01' })
    await flushPromises()
    expect(sigA.aborted).toBe(true)
    expect(getTeamPeriodBreakdown.mock.calls[2][0]).toEqual({ start_date: '2026-11-01', end_date: '2026-11-15', granularity: 'week' })
    expect(w.get('[data-testid="bd-grand"]').text()).toBe('$77.77')

    // 慢的旧响应后到：不能覆盖
    a.resolve(makeBreakdown({ grand_total: M(1, 1, 1) }))
    await flushPromises()
    expect(w.get('[data-testid="bd-grand"]').text()).toBe('$77.77')
  })
})

describe('默认视图', () => {
  it('默认按密钥、按天、费用；KPI 与行列合计', async () => {
    const w = await mountPanel()
    expect(w.get('[data-testid="bd-dim"] [aria-pressed="true"]').attributes('data-v')).toBe('key')
    expect(w.get('[data-testid="bd-gran"] [aria-pressed="true"]').attributes('data-v')).toBe('day')
    expect(w.get('[data-testid="bd-metric"] [aria-pressed="true"]').attributes('data-v')).toBe('cost_cents')
    expect(w.get('[data-testid="bd-kpi-total"]').text()).toContain('$20.34')
    expect(w.get('[data-testid="bd-kpi-model"]').text()).toContain('claude-sonnet-5-5')
    expect(w.get('[data-testid="bd-kpi-model"]').text()).toContain('共 2 个模型')
    expect(w.get('[data-testid="bd-kpi-active"]').text()).toContain('3 / 4')
    // 行按费用降序：研发 > 客服 > 旧 CI / 备用
    const rows = w.findAll('[data-testid="bd-table"] tbody tr[data-row]')
    expect(rows[0].text()).toContain('研发')
    expect(rows[0].text()).toContain('#12')
    expect(rows[0].text()).toContain('sk-abc...wxyz')
    expect(rows[0].text()).toContain('$12.34')
    expect(rows[0].text()).toContain('$17.34')
    const foot = w.get('[data-testid="bd-foot"]').findAll('td').map((x) => x.text())
    expect(foot).toEqual(['合计', '$12.34', '$8.00', '$20.34'])
  })

  it('截断后的周表头写实际日期 start~end；标题带完整日期', async () => {
    const w = await mountPanel()
    expect(headTexts(w).slice(1, 3)).toEqual(['11/05–11/08', '11/09–11/15'])
    expect(w.get('[data-testid="bd-table"] thead th[data-col="0"]').attributes('title')).toBe('2026-11-05 ~ 2026-11-08')
  })

  it('月粒度表头 YYYY年M月', async () => {
    const w = await mountPanel(makeBreakdown({
      granularity: 'month',
      periods: [{ key: '2026-11-01', start_date: '2026-11-05', end_date: '2026-11-15' }],
      period_totals: [M(2034, 74, 894312)],
    }))
    expect(headTexts(w)[1]).toBe('2026年11月')
  })

  it('零值格显示「—」，已删除令牌标「已删除」', async () => {
    const w = await mountPanel()
    const idle = w.get('tr[data-row="k:33"]')
    expect(idle.findAll('[data-testid="bd-cell"]').map((c) => c.text())).toEqual(['—', '—'])
    expect(w.get('tr[data-row="k:9"]').text()).toContain('已删除')
  })

  it('热力着色：最大格最深且文字变白，零格不着色', async () => {
    const w = await mountPanel()
    const max = w.get('tr[data-row="k:12"]').findAll('[data-testid="bd-cell"]')[0]
    expect(max.attributes('style')).toContain('rgba(var(--bd-heat), 0.860)')
    expect(max.attributes('style')).toContain('color: rgb(255, 255, 255)')
    const zero = w.get('tr[data-row="k:33"]').findAll('[data-testid="bd-cell"]')[0]
    expect(zero.attributes('style')).toBeUndefined()
  })

  it('请求数视图：数值切换且表格底部有说明；费用视图没有', async () => {
    const w = await mountPanel()
    expect(w.find('[data-testid="bd-requests-note"]').exists()).toBe(false)
    await clickSeg(w, 'bd-metric', 'requests')
    expect(w.get('[data-testid="bd-requests-note"]').text()).toBe(bd.requestsNote)
    expect(w.get('[data-testid="bd-grand"]').text()).toBe('74')
  })

  it('舍入说明折叠为「?」', async () => {
    const w = await mountPanel()
    expect(w.find('[data-testid="bd-rounding-note"]').exists()).toBe(false)
    await w.get('[data-testid="bd-note-toggle"]').trigger('click')
    expect(w.get('[data-testid="bd-rounding-note"]').text()).toBe(bd.roundingNote)
  })
})

describe('维度、聚焦、展开、筛选', () => {
  it('按模型维度：行是模型，全表合计不变', async () => {
    const w = await mountPanel()
    await clickSeg(w, 'bd-dim', 'model')
    const rows = w.findAll('[data-testid="bd-table"] tbody tr[data-row]')
    expect(rows.map((r) => r.attributes('data-row'))).toEqual(['m:claude-sonnet-5-5', 'm:gpt-6.1'])
    expect(w.get('[data-testid="bd-grand"]').text()).toBe('$20.34')
    expect(w.get('[data-testid="bd-rank"] h3').text()).toBe(bd.rankModel)
  })

  it('聚焦后 KPI 改为该项数字；图表只画它；再点取消；切维度清空聚焦', async () => {
    const w = await mountPanel()
    await w.get('[data-testid="bd-legend"] [data-series="k:15"]').trigger('click')
    const kpi = w.get('[data-testid="bd-kpi-total"]').text()
    expect(kpi).toContain('客服')
    expect(kpi).toContain('$3.00')
    expect(kpi).toContain('占全部 14.7%')
    expect(w.get('[data-testid="bd-kpi-model"]').text()).toContain('gpt-6.1')
    expect(w.get('[data-testid="bd-kpi-active"]').text()).toContain('3 / 4')
    expect(chartData(w).datasets.map((d: any) => d.label)).toEqual(['客服'])
    expect(w.get('tr[data-row="k:12"]').classes()).toContain('opacity-35')

    // 表格行点击同样切换
    await w.get('tr[data-row="k:15"]').trigger('click')
    expect(w.get('[data-testid="bd-kpi-total"]').text()).toContain(bd.kpiTotal)

    await w.get('[data-rank="k:12"]').trigger('click')
    expect(w.get('[data-testid="bd-kpi-total"]').text()).toContain('研发')
    await clickSeg(w, 'bd-dim', 'model')
    expect(w.get('[data-testid="bd-kpi-total"]').text()).toContain(bd.kpiTotal)
    expect(chartData(w).datasets.length).toBe(2)
  })

  it('行首 ▸ 展开另一维度的子行', async () => {
    const w = await mountPanel()
    expect(w.findAll('[data-testid="bd-subrow"]').length).toBe(0)
    await w.get('tr[data-row="k:12"] [data-testid="bd-expand"]').trigger('click')
    const subs = w.findAll('[data-testid="bd-subrow"]')
    expect(subs.map((s) => s.find('td').text())).toEqual(['claude-sonnet-5-5', 'gpt-6.1'])
    expect(subs[1].findAll('td').map((x) => x.text())).toEqual(['gpt-6.1', '$2.34', '—', '$2.34'])
    // 展开不触发聚焦
    expect(w.get('[data-testid="bd-kpi-total"]').text()).toContain(bd.kpiTotal)
  })

  it('模型筛选：重算合计、按钮高亮；至少保留一个；全选恢复', async () => {
    const w = await mountPanel()
    const btn = () => w.get('[data-testid="bd-model-btn"]')
    expect(btn().text()).toContain(bd.allModels)
    await btn().trigger('click')
    await w.get('input[data-model="gpt-6.1"]').setValue(false)
    expect(btn().text()).toContain('claude-sonnet-5-5')
    expect(btn().classes()).toContain('!border-primary-500')
    expect(w.get('[data-testid="bd-grand"]').text()).toBe('$15.00')

    // 最后一个取消不掉
    const last = w.get('input[data-model="claude-sonnet-5-5"]')
    await last.setValue(false)
    expect((last.element as HTMLInputElement).checked).toBe(true)
    expect(w.get('[data-testid="bd-grand"]').text()).toBe('$15.00')

    await w.get('[data-testid="bd-model-all"]').trigger('click')
    expect(btn().text()).toContain(bd.allModels)
    expect(w.get('[data-testid="bd-grand"]').text()).toBe('$20.34')
  })

  it('模型筛选跨区间保留原始勾选：切到只有所选模型的区间再切回，合计与 CSV 不扩大到全部模型', async () => {
    const w = await mountPanel()
    const btn = () => w.get('[data-testid="bd-model-btn"]')
    await btn().trigger('click')
    await w.get('input[data-model="gpt-6.1"]').setValue(false)
    expect(w.get('[data-testid="bd-grand"]').text()).toBe('$15.00')

    // 区间 B 只有 sonnet：交集等于本区间全部模型，但不能把勾选改写成「全部模型」
    const onlySonnet = makeBreakdown()
    onlySonnet.rows = onlySonnet.rows.map((r) => ({
      ...r,
      models: r.models.filter((m) => m.model === 'claude-sonnet-5-5'),
    }))
    getTeamPeriodBreakdown.mockResolvedValueOnce(onlySonnet)
    await w.setProps({ startDate: '2026-10-01', endDate: '2026-10-07' })
    await flushPromises()

    getTeamPeriodBreakdown.mockResolvedValueOnce(makeBreakdown())
    await w.setProps({ startDate: '2026-11-05', endDate: '2026-11-15' })
    await flushPromises()
    expect(btn().text()).toContain('claude-sonnet-5-5')
    expect(w.get('[data-testid="bd-grand"]').text()).toBe('$15.00')

    await w.get('[data-testid="bd-export"]').trigger('click')
    const csv = await readBlob(downloads[downloads.length - 1].blob)
    expect(csv).not.toContain('gpt-6.1')
  })

  it('所选模型在新区间没有用量：合计为零、CSV 不含未勾选模型，按钮仍显示所选模型', async () => {
    const w = await mountPanel()
    const btn = () => w.get('[data-testid="bd-model-btn"]')
    await btn().trigger('click')
    await w.get('input[data-model="gpt-6.1"]').setValue(false)

    const onlyGpt = makeBreakdown()
    onlyGpt.rows = onlyGpt.rows.map((r) => ({ ...r, models: r.models.filter((m) => m.model === 'gpt-6.1') }))
    getTeamPeriodBreakdown.mockResolvedValueOnce(onlyGpt)
    await w.setProps({ startDate: '2026-10-01', endDate: '2026-10-07' })
    await flushPromises()

    expect(btn().text()).toContain('claude-sonnet-5-5')
    expect(btn().classes()).toContain('!border-primary-500')
    expect(w.get('[data-testid="bd-grand"]').text()).toBe('$0.00')
    await w.get('[data-testid="bd-export"]').trigger('click')
    const csv = await readBlob(downloads[downloads.length - 1].blob)
    expect(csv).not.toContain('gpt-6.1')
  })

  it('在新区间多勾一个模型，不会把此前排除的模型重新纳入', async () => {
    const w = await mountPanel()
    await w.get('[data-testid="bd-model-btn"]').trigger('click')
    await w.get('input[data-model="gpt-6.1"]').setValue(false) // 只留 sonnet

    // 区间二：sonnet + 新模型 opus，勾上 opus
    const r2 = makeBreakdown()
    r2.rows = r2.rows.map((r) => ({
      ...r,
      models: r.models.map((m) => (m.model === 'gpt-6.1' ? { ...m, model: 'claude-opus-5-5' } : m)),
    }))
    getTeamPeriodBreakdown.mockResolvedValueOnce(r2)
    await w.setProps({ startDate: '2026-10-01', endDate: '2026-10-07' })
    await flushPromises()
    await w.get('[data-testid="bd-model-btn"]').trigger('click') // 加载时菜单已关闭，重新打开
    await w.get('input[data-model="claude-opus-5-5"]').setValue(true)

    getTeamPeriodBreakdown.mockResolvedValueOnce(makeBreakdown())
    await w.setProps({ startDate: '2026-11-05', endDate: '2026-11-15' })
    await flushPromises()
    expect(w.get('[data-testid="bd-grand"]').text()).toBe('$15.00')
    await w.get('[data-testid="bd-export"]').trigger('click')
    const csv = await readBlob(downloads[downloads.length - 1].blob)
    expect(csv).not.toContain('gpt-6.1')
  })

  it('新区间加载中：模型筛选按钮禁用、菜单关闭，不能在旧列表上改勾选', async () => {
    const w = await mountPanel()
    const btn = () => w.get('[data-testid="bd-model-btn"]')
    await btn().trigger('click')
    expect(w.find('input[data-model="gpt-6.1"]').exists()).toBe(true)

    const d = deferred<TeamBreakdownResponse>()
    getTeamPeriodBreakdown.mockReturnValueOnce(d.promise)
    await w.setProps({ startDate: '2026-10-01', endDate: '2026-10-07' })
    await flushPromises()
    expect(btn().attributes('disabled')).toBeDefined()
    expect(w.find('input[data-model="gpt-6.1"]').exists()).toBe(false)

    d.resolve(makeBreakdown())
    await flushPromises()
    expect(btn().attributes('disabled')).toBeUndefined()
    expect(btn().text()).toContain(bd.allModels)
  })

  it('active=false（概览模式）时改日期不请求，重新显示时再加载', async () => {
    const w = await mountPanel()
    expect(getTeamPeriodBreakdown).toHaveBeenCalledTimes(1)
    await w.setProps({ active: false })
    await w.setProps({ startDate: '2026-10-01', endDate: '2026-10-07' })
    await flushPromises()
    expect(getTeamPeriodBreakdown).toHaveBeenCalledTimes(1)
    await w.setProps({ active: true })
    await flushPromises()
    expect(getTeamPeriodBreakdown).toHaveBeenCalledTimes(2)
    expect(getTeamPeriodBreakdown.mock.calls[1][0]).toMatchObject({ start_date: '2026-10-01' })
  })

  it('图表按维度堆叠：密钥维度取前 5 + 其他', async () => {
    const r = makeBreakdown()
    r.rows = Array.from({ length: 7 }, (_, i) => ({
      api_key_id: i + 1, name: 'k' + (i + 1), masked_key: null, deleted: false,
      cells: { '2026-11-02': M((i + 1) * 100, 1, 1) }, total: M((i + 1) * 100, 1, 1),
      models: [{ model: 'm', cells: { '2026-11-02': M((i + 1) * 100, 1, 1) }, total: M((i + 1) * 100, 1, 1) }],
    }))
    const w = await mountPanel(r)
    const labels = chartData(w).datasets.map((d: any) => d.label)
    expect(labels).toEqual(['k7', 'k6', 'k5', 'k4', 'k3', '其他 2 个'])
    expect(chartData(w).datasets[5].data).toEqual([300, 0])
    // 窄屏占比只显示前 5
    const ranks = w.findAll('[data-testid="bd-rank"] button')
    expect(ranks[4].classes()).not.toContain('hidden')
    expect(ranks[5].classes()).toContain('hidden')
    expect(ranks[5].classes()).toContain('sm:block')
  })
})

describe('状态', () => {
  it('加载中显示骨架', async () => {
    getTeamPeriodBreakdown.mockReturnValue(new Promise(() => {}))
    const w = mount(PeriodBreakdownPanel, { props: { startDate: 'a', endDate: 'b' } })
    await flushPromises()
    expect(w.find('[data-testid="bd-skeleton"]').exists()).toBe(true)
    expect(w.get('[data-testid="bd-export"]').attributes('disabled')).toBeDefined()
  })

  it('无令牌空态：明细自有文案 + 去创建密钥', async () => {
    const w = await mountPanel(makeBreakdown({ rows: [], period_totals: [M(0, 0, 0), M(0, 0, 0)], grand_total: M(0, 0, 0) }))
    const empty = w.get('[data-testid="bd-empty"]')
    expect(empty.text()).toContain(bd.empty)
    expect(empty.get('[data-testid="router-link"]').text()).toBe(bd.gotoKeys)
    expect(w.find('[data-testid="bd-table"]').exists()).toBe(false)
  })

  it('错误：红色提示条 + 重试', async () => {
    getTeamPeriodBreakdown.mockRejectedValueOnce(new Error('boom'))
    const w = mount(PeriodBreakdownPanel, { props: { startDate: 'a', endDate: 'b' }, global: { stubs: { RouterLink: true } } })
    await flushPromises()
    expect(w.get('[data-testid="bd-error"]').text()).toContain(bd.loadFailed)
    getTeamPeriodBreakdown.mockResolvedValueOnce(makeBreakdown())
    await w.get('[data-testid="bd-retry"]').trigger('click')
    await flushPromises()
    expect(w.find('[data-testid="bd-error"]').exists()).toBe(false)
    expect(w.get('[data-testid="bd-grand"]').text()).toBe('$20.34')
  })

  it('保留期：黄色提示条，不完整周期的表头与横轴带「*」', async () => {
    const w = await mountPanel(makeBreakdown({ retention_warning: { kind: 'period_partial', cut_date: '2026-11-07' } }))
    expect(w.get('[data-testid="bd-retention"]').text()).toContain('本期起点早于保留边界')
    expect(headTexts(w).slice(1, 3)).toEqual(['11/05–11/08*', '11/09–11/15'])
    expect(chartData(w).labels).toEqual(['11/05*', '11/09'])
  })

  it('整段越界：全部周期都标记，文案用「已超出保留范围」', async () => {
    const w = await mountPanel(makeBreakdown({ retention_warning: { kind: 'period_partial', cut_date: '2026-11-20' } }))
    expect(w.get('[data-testid="bd-retention"]').text()).toContain('本期数据已超出保留范围')
    expect(headTexts(w).slice(1, 3)).toEqual(['11/05–11/08*', '11/09–11/15*'])
  })
})

describe('导出 CSV', () => {
  it('A 成功→可用；切 B 加载中→禁用；B 失败→禁用；B 重试成功→可用且文件名取 B', async () => {
    const w = await mountPanel()
    const exp = () => w.get('[data-testid="bd-export"]')
    expect(exp().attributes('disabled')).toBeUndefined()

    const b = deferred<TeamBreakdownResponse>()
    getTeamPeriodBreakdown.mockReturnValueOnce(b.promise)
    await w.setProps({ startDate: '2026-11-01' })
    await flushPromises()
    expect(exp().attributes('disabled')).toBeDefined()

    b.reject(new Error('fail'))
    await flushPromises()
    expect(exp().attributes('disabled')).toBeDefined()

    getTeamPeriodBreakdown.mockResolvedValueOnce(
      makeBreakdown({ period: { start_date: '2026-11-01', end_date: '2026-11-15', timezone: 'Asia/Shanghai' } }),
    )
    await w.get('[data-testid="bd-retry"]').trigger('click')
    await flushPromises()
    expect(exp().attributes('disabled')).toBeUndefined()
    await exp().trigger('click')
    expect(downloads[0].name).toBe('team-usage-week-2026-11-01_2026-11-15.csv')
  })

  it('清空日期后仍可导出，文件名用后端补全的日期', async () => {
    const w = await mountPanel(
      makeBreakdown({ granularity: 'day', period: { start_date: '2026-12-01', end_date: '2026-12-05', timezone: 'UTC' } }),
      { startDate: '', endDate: '' },
    )
    expect(getTeamPeriodBreakdown.mock.calls[0][0]).toMatchObject({ start_date: '', end_date: '' })
    await w.get('[data-testid="bd-export"]').trigger('click')
    expect(downloads[0].name).toBe('team-usage-day-2026-12-01_2026-12-05.csv')
  })

  it('内容按当前模型筛选', async () => {
    const w = await mountPanel()
    await w.get('[data-testid="bd-model-btn"]').trigger('click')
    await w.get('input[data-model="claude-sonnet-5-5"]').setValue(false)
    await w.get('[data-testid="bd-export"]').trigger('click')
    const text = await readBlob(downloads[0].blob)
    expect(text).toContain('研发 (#12),gpt-6.1,2026-11-05~2026-11-08,2.34,16,189012')
    expect(text).not.toContain('claude-sonnet')
  })
})

describe('参数错误', () => {
  it('400（如超过 92 天）显示后端提示且不显示重试', async () => {
    getTeamPeriodBreakdown.mockRejectedValue({ status: 400, message: '所选时间范围超过 92 天，请缩小范围' })
    const w = mount(PeriodBreakdownPanel, {
      props: { startDate: '2026-01-01', endDate: '2026-04-03' },
      global: { stubs: { RouterLink: { template: '<a><slot /></a>' } } },
    })
    await flushPromises()
    expect(w.get('[data-testid="bd-error"]').text()).toContain('超过 92 天')
    expect(w.find('[data-testid="bd-retry"]').exists()).toBe(false)
  })
  it('500 仍显示通用文案与重试', async () => {
    getTeamPeriodBreakdown.mockRejectedValue({ status: 500, message: '加载团队消耗数据失败' })
    const w = mount(PeriodBreakdownPanel, {
      props: { startDate: '2026-11-05', endDate: '2026-11-15' },
      global: { stubs: { RouterLink: { template: '<a><slot /></a>' } } },
    })
    await flushPromises()
    expect(w.get('[data-testid="bd-error"]').text()).toContain(bd.loadFailed)
    expect(w.find('[data-testid="bd-retry"]').exists()).toBe(true)
  })
})

describe('日期快捷按钮', () => {
  const now = new Date(2026, 11, 5)
  it('本月 / 近 30 天 / 近 3 个月 的日期，当前区间相同时高亮', async () => {
    const w = mount(BreakdownQuickDates, { props: { startDate: '2026-11-06', endDate: '2026-12-05', now } })
    const btns = w.findAll('button')
    expect(btns.map((b) => b.text())).toEqual([bd.quickMonth, bd.quickLast30, bd.quickLast3m])
    expect(btns.map((b) => b.attributes('aria-pressed'))).toEqual(['false', 'true', 'false'])

    await btns[2].trigger('click')
    expect(w.emitted('update:startDate')![0]).toEqual(['2026-10-01'])
    expect(w.emitted('update:endDate')![0]).toEqual(['2026-12-05'])
    await btns[0].trigger('click')
    expect(w.emitted('update:startDate')![1]).toEqual(['2026-12-01'])
  })
})

describe('窄屏布局', () => {
  it('维度切换在窄屏占满一行置顶；合计列只在 sm 以上固定', async () => {
    const w = await mountPanel()
    const dim = w.get('[data-testid="bd-dim"]').classes()
    expect(dim).toEqual(expect.arrayContaining(['order-first', 'w-full', 'sm:order-none', 'sm:w-auto']))
    const tot = w.get('[data-testid="bd-grand"]').classes()
    expect(tot).toContain('sm:sticky')
    expect(tot).not.toContain('sticky')
  })
})
