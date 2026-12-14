/**
 * 「请求体缓冲」页面的纯数据换算：把接口返回的展示桶映射成图表序列与指示块数值。
 * 缺测一律为 null（图表据此断线），不要用 0 顶替。
 */

import type {
  BodyBufferCell,
  BodyBufferPoint,
  BodyBufferRecent,
  BodyBufferSizeCells,
  BodyBufferSummary,
  BodySpillStatus
} from '@/api/admin/bodyBuffer'

export type SeriesValue = number | null

export const BYTES_PER_GIB = 1024 ** 3

export interface BodyBufferSeries {
  /** 各展示桶的起始时刻（原样） */
  buckets: string[]
  /** 与 buckets 等长；true 的点画成空心 */
  incomplete: boolean[]
  /** 是否至少有一个展示桶带数据 */
  hasData: boolean
  /** 各展示桶里因缓冲区满被拒的请求数 */
  rejected: SeriesValue[]
  /** GiB；limit 是缓冲内存的上限 */
  memory: { budget: SeriesValue[]; limit: SeriesValue[]; heap: SeriesValue[]; container: SeriesValue[] }
  /** 百分比 0–100 */
  reject: { le1m: SeriesValue[]; le5m: SeriesValue[]; gt5m: SeriesValue[] }
  /** 秒 */
  wait: { p50: SeriesValue[]; p90: SeriesValue[] }
  /** 百分比 0–100 */
  retry: SeriesValue[]
  /** 落盘：saved 是盘上原文（GiB，即省下的内存）；其余是各展示桶内的次数 */
  spill: { hasData: boolean; saved: SeriesValue[]; released: SeriesValue[]; readbacks: SeriesValue[]; faults: SeriesValue[] }
}

function isNumber(value: unknown): value is number {
  return typeof value === 'number' && Number.isFinite(value)
}

export function bytesToGiB(bytes: number | null | undefined): SeriesValue {
  return isNumber(bytes) ? bytes / BYTES_PER_GIB : null
}

export function msToSeconds(ms: number | null | undefined): SeriesValue {
  return isNumber(ms) ? ms / 1000 : null
}

export function ratioToPercent(ratio: number | null | undefined): SeriesValue {
  return isNumber(ratio) ? ratio * 100 : null
}

/** 一个计数格的预算拒绝数 = 入口 + 交接 + 改写 + 读回。 */
export function cellRejected(cell: BodyBufferCell | null | undefined): number {
  if (!cell) return 0
  return (cell.ri || 0) + (cell.rh || 0) + (cell.rp || 0) + (cell.rr || 0)
}

/** 被拒比例（0–1）；没有请求时为 null。 */
export function cellRejectRate(cell: BodyBufferCell | null | undefined): SeriesValue {
  if (!cell || !isNumber(cell.n) || cell.n <= 0) return null
  return cellRejected(cell) / cell.n
}

export function buildBodyBufferSeries(points: BodyBufferPoint[] | null | undefined): BodyBufferSeries {
  const series: BodyBufferSeries = {
    buckets: [],
    incomplete: [],
    hasData: false,
    rejected: [],
    memory: { budget: [], limit: [], heap: [], container: [] },
    reject: { le1m: [], le5m: [], gt5m: [] },
    wait: { p50: [], p90: [] },
    retry: [],
    spill: { hasData: false, saved: [], released: [], readbacks: [], faults: [] }
  }
  for (const point of points || []) {
    const data = point.data
    series.buckets.push(point.bucket_start)
    series.incomplete.push(point.incomplete === true)
    if (data) series.hasData = true
    series.rejected.push(data ? sizesTotal(data.sizes).rejected : null)
    series.memory.budget.push(data ? bytesToGiB(data.mem?.budget_used?.avg) : null)
    series.memory.limit.push(data ? bytesToGiB(data.mem?.budget_limit?.avg) : null)
    series.memory.heap.push(data ? bytesToGiB(data.mem?.heap_objects?.avg) : null)
    series.memory.container.push(data ? bytesToGiB(data.mem?.container?.avg) : null)
    series.reject.le1m.push(data ? ratioToPercent(cellRejectRate(data.sizes?.le_1m)) : null)
    series.reject.le5m.push(data ? ratioToPercent(cellRejectRate(data.sizes?.le_5m)) : null)
    series.reject.gt5m.push(data ? ratioToPercent(cellRejectRate(data.sizes?.gt_5m)) : null)
    series.wait.p50.push(data ? msToSeconds(data.wait?.p50_ms) : null)
    series.wait.p90.push(data ? msToSeconds(data.wait?.p90_ms) : null)
    series.retry.push(data ? ratioToPercent(data.retry?.success_rate) : null)
    const spill = data?.spill ?? null
    if (spill) series.spill.hasData = true
    series.spill.saved.push(spill ? bytesToGiB(spill.live_bytes?.avg) : null)
    series.spill.released.push(spill ? spill.released : null)
    series.spill.readbacks.push(spill ? spill.readbacks : null)
    series.spill.faults.push(spill ? spill.faults : null)
  }
  return series
}

/** 四个大小档合计的请求数与被拒数。 */
export function sizesTotal(sizes: BodyBufferSizeCells | null | undefined): { requests: number; rejected: number } {
  let requests = 0
  let rejected = 0
  for (const cell of [sizes?.unknown, sizes?.le_1m, sizes?.le_5m, sizes?.gt_5m]) {
    if (!cell) continue
    requests += isNumber(cell.n) ? cell.n : 0
    rejected += cellRejected(cell)
  }
  return { requests, rejected }
}

export type BufferStatus = 'rejecting' | 'tight' | 'ok' | 'unknown'

/** 缓冲内存用到这个比例以上算「紧张」。 */
export const BUFFER_TIGHT_RATIO = 0.8

/** 最近几分钟缓冲内存占上限的比例（0–1）；没有样本或上限为 0 时为 null。 */
export function recentUsageRatio(recent: BodyBufferRecent | null | undefined): SeriesValue {
  const used = recent?.budget_used
  const limit = recent?.budget_limit
  if (!isNumber(used) || !isNumber(limit) || limit <= 0) return null
  return used / limit
}

/**
 * 页面顶部的状态：最近几分钟有请求被拒 → rejecting；缓冲内存用到八成以上 → tight；
 * 既没有请求也没有内存样本 → unknown（没有在记录，或刚开始记录）；否则 ok。
 */
export function bufferStatus(recent: BodyBufferRecent | null | undefined): BufferStatus {
  if (!recent) return 'unknown'
  if (recent.rejected > 0) return 'rejecting'
  const ratio = recentUsageRatio(recent)
  if (ratio !== null && ratio >= BUFFER_TIGHT_RATIO) return 'tight'
  if (ratio === null && recent.requests <= 0) return 'unknown'
  return 'ok'
}

export type SpillStatus = 'unavailable' | 'off' | 'nogroup' | 'tripped' | 'slow' | 'active' | 'standby'

/**
 * 落盘面板的状态：部署时没放开 → unavailable；开关关着 → off；开着但一个分组都
 * 没选（等于没开）→ nogroup；读回故障过多自动
 * 停用 → tripped；磁盘写得慢暂停 → slow；内存高、正在落盘 → active；开着但内存
 * 不紧张 → standby。
 */
export function spillStatus(status: BodySpillStatus | null | undefined): SpillStatus {
  const state = status?.state
  if (!status || !state || !state.component_enabled || !state.available) return 'unavailable'
  if (!status.enabled) return 'off'
  if (!status.group_ids || status.group_ids.length === 0) return 'nogroup'
  if (state.breaker?.tripped) return 'tripped'
  if (state.slow_state && state.slow_state !== 'normal') return 'slow'
  return state.watermark_on ? 'active' : 'standby'
}

export function formatCount(value: number | null | undefined): string {
  return isNumber(value) ? Math.round(value).toLocaleString('en-US') : '—'
}

/** 预算占用峰值 / 上限（0–1）；任一缺测或上限为 0 时为 null。 */
export function budgetUsageRatio(summary: BodyBufferSummary | null | undefined): SeriesValue {
  const used = summary?.mem?.budget_used?.peak
  const limit = summary?.mem?.budget_limit?.peak
  if (!isNumber(used) || !isNumber(limit) || limit <= 0) return null
  return used / limit
}

/** 等待统计里没能配对出样本的次数。 */
export function waitMissingCount(summary: BodyBufferSummary | null | undefined): number {
  return (summary?.wait?.calls_without_send || 0) + (summary?.wait?.sends_unpaired || 0)
}

export function formatGiB(bytes: number | null | undefined, digits = 2): string {
  const value = bytesToGiB(bytes)
  return value === null ? '—' : `${value.toFixed(digits)} GiB`
}

export function formatPercent(ratio: number | null | undefined, digits = 1): string {
  const value = ratioToPercent(ratio)
  return value === null ? '—' : `${value.toFixed(digits)}%`
}

function pad2(value: number): string {
  return String(value).padStart(2, '0')
}

/** 横轴标签：一天以内只显示时分，更长的区间带上月日。按浏览器本地时区。 */
export function formatBucketLabel(bucketStart: string, rangeMinutes: number): string {
  const d = new Date(bucketStart)
  if (Number.isNaN(d.getTime())) return ''
  const time = `${pad2(d.getHours())}:${pad2(d.getMinutes())}`
  if (rangeMinutes > 24 * 60) return `${pad2(d.getMonth() + 1)}-${pad2(d.getDate())} ${time}`
  return time
}
