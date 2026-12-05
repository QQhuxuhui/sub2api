// 周期明细的纯计算。刻意与渲染分开，以便单测钉住「整数相加、横竖加平」等规则。
//
// 约定：
// - 金额全程是整数分（cost_cents），所有合计都是格子的整数相加，从不对浮点金额求和；
// - 后端的 cells 是稀疏对象，这里统一展开成与 periods 同序的稠密数组；
// - 不筛选模型时直接用后端给的令牌格子/合计（后端保证与概览总额对账），筛选时才自己重算。

import type {
  TeamBreakdownMetrics,
  TeamBreakdownPeriod,
  TeamBreakdownResponse,
  TeamGranularity,
  TeamRetentionWarning,
} from './types'
import { formatTeamCount, formatTeamMoney } from './format'

export type BreakdownMetric = keyof TeamBreakdownMetrics
export type BreakdownDim = 'key' | 'model'

export interface BdSubRow {
  /** 'm:<model>' 或 'k:<api_key_id>' */
  id: string
  name: string
  keyId?: number
  deleted?: boolean
  cells: TeamBreakdownMetrics[]
  total: TeamBreakdownMetrics
}

export interface BdRow extends BdSubRow {
  kind: BreakdownDim
  maskedKey?: string | null
  /** 另一维度的子行（按费用降序） */
  subs: BdSubRow[]
}

export interface FilteredBreakdown {
  periods: TeamBreakdownPeriod[]
  /** 令牌行，保持后端顺序（api_key_id 升序） */
  keys: BdRow[]
  periodTotals: TeamBreakdownMetrics[]
  grandTotal: TeamBreakdownMetrics
  /** 本次被选中的模型（字典序） */
  models: string[]
}

export const zeroMetrics = (): TeamBreakdownMetrics => ({ cost_cents: 0, requests: 0, total_tokens: 0 })

export function addMetrics(a: TeamBreakdownMetrics, b: TeamBreakdownMetrics): TeamBreakdownMetrics {
  return {
    cost_cents: a.cost_cents + b.cost_cents,
    requests: a.requests + b.requests,
    total_tokens: a.total_tokens + b.total_tokens,
  }
}

export function sumMetrics(list: readonly TeamBreakdownMetrics[]): TeamBreakdownMetrics {
  return list.reduce(addMetrics, zeroMetrics())
}

/** 稀疏 cells → 与 periods 同序的稠密数组；缺键补三个 0 */
export function denseCells(
  cells: Record<string, TeamBreakdownMetrics> | null | undefined,
  periods: readonly TeamBreakdownPeriod[],
): TeamBreakdownMetrics[] {
  return periods.map((p) => {
    const c = cells?.[p.key]
    return c ? { cost_cents: c.cost_cents, requests: c.requests, total_tokens: c.total_tokens } : zeroMetrics()
  })
}

/** 逐列相加多组稠密格子 */
export function sumColumns(groups: readonly TeamBreakdownMetrics[][], width: number): TeamBreakdownMetrics[] {
  const out: TeamBreakdownMetrics[] = []
  for (let i = 0; i < width; i++) out.push(sumMetrics(groups.map((g) => g[i] ?? zeroMetrics())))
  return out
}

/** 响应里出现过的全部模型（字典序去重） */
export function allModels(resp: TeamBreakdownResponse): string[] {
  const set = new Set<string>()
  for (const r of resp.rows) for (const m of r.models) set.add(m.model)
  return [...set].sort((a, b) => (a < b ? -1 : a > b ? 1 : 0))
}

const byCostDesc = <T extends { total: TeamBreakdownMetrics; name: string }>(a: T, b: T) =>
  b.total.cost_cents - a.total.cost_cents || (a.name < b.name ? -1 : a.name > b.name ? 1 : 0)

/**
 * 按所选模型重算每把令牌的格子与合计，以及列合计、全表合计。
 * selected 为 null 表示「全部模型」：此时原样采用后端的令牌格子、列合计与总额（与概览对账）。
 */
export function filterByModels(
  resp: TeamBreakdownResponse,
  selected: ReadonlySet<string> | null,
): FilteredBreakdown {
  const periods = resp.periods
  const n = periods.length
  const models = selected ? allModels(resp).filter((m) => selected.has(m)) : allModels(resp)

  const keys: BdRow[] = resp.rows.map((r) => {
    const subs: BdSubRow[] = r.models
      .filter((m) => !selected || selected.has(m.model))
      .map((m) => {
        const cells = denseCells(m.cells, periods)
        return { id: 'm:' + m.model, name: m.model, cells, total: selected ? sumMetrics(cells) : { ...m.total } }
      })
      .sort(byCostDesc)
    const cells = selected ? sumColumns(subs.map((s) => s.cells), n) : denseCells(r.cells, periods)
    const total = selected ? sumMetrics(subs.map((s) => s.total)) : { ...r.total }
    return {
      id: 'k:' + r.api_key_id,
      kind: 'key' as const,
      name: r.name,
      keyId: r.api_key_id,
      maskedKey: r.masked_key,
      deleted: r.deleted,
      cells,
      total,
      subs,
    }
  })

  const periodTotals = selected
    ? sumColumns(keys.map((k) => k.cells), n)
    : periods.map((_, i) => ({ ...(resp.period_totals[i] ?? zeroMetrics()) }))
  const grandTotal = selected ? sumMetrics(keys.map((k) => k.total)) : { ...resp.grand_total }
  return { periods, keys, periodTotals, grandTotal, models }
}

/** 令牌行按费用降序（同额按 ID 升序），用于排行、配色与图表系列 */
export function rankKeys(keys: readonly BdRow[]): BdRow[] {
  return [...keys].sort(
    (a, b) => b.total.cost_cents - a.total.cost_cents || (a.keyId ?? 0) - (b.keyId ?? 0),
  )
}

/** 模型维度：模型 → 各周期 Σ 各令牌，子项为令牌。按费用降序 */
export function pivotByModel(keys: readonly BdRow[], width: number): BdRow[] {
  const map = new Map<string, BdSubRow[]>()
  for (const k of keys) {
    for (const s of k.subs) {
      const list = map.get(s.name) ?? []
      list.push({ id: k.id, name: k.name, keyId: k.keyId, deleted: k.deleted, cells: s.cells, total: s.total })
      map.set(s.name, list)
    }
  }
  const rows: BdRow[] = []
  for (const [model, subs] of map) {
    const cells = sumColumns(subs.map((s) => s.cells), width)
    rows.push({
      id: 'm:' + model,
      kind: 'model',
      name: model,
      cells,
      total: sumMetrics(subs.map((s) => s.total)),
      subs: [...subs].sort(
        (a, b) => b.total.cost_cents - a.total.cost_cents || (a.keyId ?? 0) - (b.keyId ?? 0),
      ),
    })
  }
  return rows.sort(byCostDesc)
}

export const REST_SERIES_ID = 'rest'
export const KEY_SERIES_LIMIT = 5

export interface BdSeries {
  id: string
  /** 'rest' 时由调用方按 restCount 做文案 */
  name: string
  rows: BdRow[]
  restCount: number
  cells: TeamBreakdownMetrics[]
  total: TeamBreakdownMetrics
}

/**
 * 图表系列。密钥维度取费用前 5 把 + 「其他 N 个」；模型维度取全部模型。
 * rows 须已按费用降序（rankKeys / pivotByModel 的输出）。
 */
export function series(rows: readonly BdRow[], dim: BreakdownDim, width: number): BdSeries[] {
  const one = (r: BdRow): BdSeries => ({ id: r.id, name: r.name, rows: [r], restCount: 0, cells: r.cells, total: r.total })
  if (dim === 'model' || rows.length <= KEY_SERIES_LIMIT) return rows.map(one)
  const top = rows.slice(0, KEY_SERIES_LIMIT).map(one)
  const rest = rows.slice(KEY_SERIES_LIMIT)
  top.push({
    id: REST_SERIES_ID,
    name: '',
    rows: rest,
    restCount: rest.length,
    cells: sumColumns(rest.map((r) => r.cells), width),
    total: sumMetrics(rest.map((r) => r.total)),
  })
  return top
}

/** 某一行所属的系列 ID（密钥维度第 6 名起都归入「其他」） */
export function seriesIdOf(rows: readonly BdRow[], row: BdRow, dim: BreakdownDim): string {
  if (dim === 'model' || rows.length <= KEY_SERIES_LIMIT) return row.id
  return rows.indexOf(row) < KEY_SERIES_LIMIT ? row.id : REST_SERIES_ID
}

export interface BdKpis {
  /** 当前维度全部行的合计（不随聚焦） */
  total: number
  /** 聚焦范围内的合计；未聚焦时 == total */
  focusTotal: number
  /** 聚焦范围内逐周期合计，用于小趋势线 */
  focusCols: number[]
  /** 周期均值（未取整） */
  avg: number
  /** 峰值周期下标；全为 0 时为 -1 */
  peakIndex: number
  peakValue: number
  topModel: { model: string; value: number; share: number | null; count: number } | null
  activeKeys: number
  totalKeys: number
}

/**
 * 关键数字。focusRows 为聚焦系列包含的行（未聚焦时传全部行）。
 * 主用模型按当前指标取聚焦范围内数值最大的模型；活跃密钥不随聚焦。
 */
export function kpis(input: {
  rows: readonly BdRow[]
  focusRows: readonly BdRow[]
  keys: readonly BdRow[]
  dim: BreakdownDim
  metric: BreakdownMetric
  width: number
}): BdKpis {
  const { rows, focusRows, keys, dim, metric: m, width } = input
  const total = rows.reduce((a, r) => a + r.total[m], 0)
  const focusTotal = focusRows.reduce((a, r) => a + r.total[m], 0)
  const focusCols: number[] = []
  for (let i = 0; i < width; i++) focusCols.push(focusRows.reduce((a, r) => a + (r.cells[i]?.[m] ?? 0), 0))

  let peakIndex = -1
  let peakValue = 0
  focusCols.forEach((v, i) => {
    if (v > peakValue) {
      peakValue = v
      peakIndex = i
    }
  })

  // 聚焦范围内各模型的合计：密钥维度从行的模型子项汇总，模型维度就是行本身
  const modelTotals = new Map<string, TeamBreakdownMetrics>()
  if (dim === 'key') {
    for (const r of focusRows) for (const s of r.subs) modelTotals.set(s.name, addMetrics(modelTotals.get(s.name) ?? zeroMetrics(), s.total))
  } else {
    for (const r of focusRows) modelTotals.set(r.name, addMetrics(modelTotals.get(r.name) ?? zeroMetrics(), r.total))
  }
  let topModel: BdKpis['topModel'] = null
  let sum = 0
  let count = 0
  for (const [model, t] of modelTotals) {
    if (t.requests > 0 || t[m] !== 0) count++
    sum += t[m]
    if (!topModel || t[m] > topModel.value || (t[m] === topModel.value && model < topModel.model)) {
      topModel = { model, value: t[m], share: null, count: 0 }
    }
  }
  if (topModel) {
    topModel.count = count
    topModel.share = sum > 0 ? (topModel.value / sum) * 100 : null
    if (topModel.value <= 0 && count === 0) topModel = null
  }

  return {
    total,
    focusTotal,
    focusCols,
    avg: width > 0 ? focusTotal / width : 0,
    peakIndex,
    peakValue,
    topModel,
    activeKeys: keys.filter((k) => k.total.requests > 0).length,
    totalKeys: keys.length,
  }
}

/** 热力着色透明度：sqrt(值/全表最大格)；0、负数或没有最大值时不着色 */
export function heatAlpha(v: number, max: number): number {
  if (!(v > 0) || !(max > 0)) return 0
  return 0.06 + 0.8 * Math.sqrt(Math.min(1, v / max))
}

/** 深色格文字变白的阈值 */
export const HEAT_DARK_TEXT = 0.55

/** 区间是否跨年：跨年时表头写全年份 */
export function crossesYear(periods: readonly TeamBreakdownPeriod[]): boolean {
  if (periods.length === 0) return false
  return periods[0].start_date.slice(0, 4) !== periods[periods.length - 1].end_date.slice(0, 4)
}

/**
 * 表头/横轴文字。天：MM/DD；周：MM/DD–MM/DD（short 时只写起始日）；月：monthFmt(年, 月)。
 * 跨年时天与周写全 YYYY/MM/DD。
 */
export function periodLabel(
  p: TeamBreakdownPeriod,
  gran: TeamGranularity,
  opts: { crossYear: boolean; short?: boolean; monthFmt: (y: string, m: number) => string },
): string {
  const d = (s: string) => (opts.crossYear ? s.replace(/-/g, '/') : s.slice(5).replace('-', '/'))
  if (gran === 'month') return opts.monthFmt(p.start_date.slice(0, 4), Number(p.start_date.slice(5, 7)))
  if (gran === 'day') return d(p.start_date)
  return opts.short ? d(p.start_date) : `${d(p.start_date)}–${d(p.end_date)}`
}

/**
 * 保留期内不完整的周期：retention_warning 非空时 start_date < cut_date 的周期；
 * 整段越界（cut_date > period.end_date）时全部周期都标记。
 */
export function incompletePeriods(
  periods: readonly TeamBreakdownPeriod[],
  warning: TeamRetentionWarning | null | undefined,
  rangeEnd: string,
): boolean[] {
  if (!warning) return periods.map(() => false)
  if (warning.cut_date > rangeEnd) return periods.map(() => true)
  return periods.map((p) => p.start_date < warning.cut_date)
}

/** 日期快捷项：本月、近 30 天、近 3 个月（均以 today 为终点，本地日期） */
export function quickRanges(today: Date): { id: 'month' | 'last30' | 'last3m'; start: string; end: string }[] {
  const p = (n: number) => String(n).padStart(2, '0')
  const fmt = (d: Date) => `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())}`
  const y = today.getFullYear()
  const mo = today.getMonth()
  const end = fmt(today)
  const d30 = new Date(y, mo, today.getDate() - 29)
  return [
    { id: 'month', start: fmt(new Date(y, mo, 1)), end },
    { id: 'last30', start: fmt(d30), end },
    { id: 'last3m', start: fmt(new Date(y, mo - 2, 1)), end },
  ]
}

/** 格子/合计的展示文字。金额是整数分 → formatTeamMoney(分/100)；计数走 formatTeamCount。零值默认「—」 */
export function formatMetric(v: number, m: BreakdownMetric, opts?: { zeroAsDash?: boolean }): string {
  const dash = opts?.zeroAsDash !== false
  if (m === 'cost_cents') return formatTeamMoney(v / 100, { zeroAsDash: dash })
  if (dash && v === 0) return '—'
  return formatTeamCount(Math.round(v))
}

/** 图表纵轴的紧凑写法 */
export function formatMetricAxis(v: number, m: BreakdownMetric): string {
  const compact = (n: number) => {
    const a = Math.abs(n)
    if (a >= 1e9) return +(n / 1e9).toFixed(1) + 'B'
    if (a >= 1e6) return +(n / 1e6).toFixed(1) + 'M'
    if (a >= 1e3) return +(n / 1e3).toFixed(1) + 'k'
    return String(+n.toFixed(2))
  }
  return m === 'cost_cents' ? '$' + compact(v / 100) : compact(v)
}

/** 两套配色：密钥（前 5 + 其他灰）与模型，互不重复 */
export const KEY_COLORS = ['#0d9488', '#3b82f6', '#f59e0b', '#8b5cf6', '#ec4899'] as const
export const KEY_REST_COLOR = '#64748b'
export const MODEL_COLORS = [
  '#ea580c', '#0ea5e9', '#4f46e5', '#65a30d', '#e11d48',
  '#854d0e', '#a21caf', '#166534', '#155e75', '#9f1239',
] as const
