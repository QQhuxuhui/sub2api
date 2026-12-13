/**
 * Admin request-body-buffer API: per-minute observation series and the collection switch.
 */

import { apiClient } from '../client'

/** 一个计数格；ri/rh/rp（入口 / 交接 / 改写三处的预算拒绝）为 0 时后端省略。 */
export interface BodyBufferCell {
  n: number
  b: number
  ri?: number
  rh?: number
  rp?: number
}

export interface BodyBufferSizeCells {
  unknown: BodyBufferCell
  le_1m: BodyBufferCell
  le_5m: BodyBufferCell
  gt_5m: BodyBufferCell
}

export interface BodyBufferRetry {
  n: number
  ok: number
  fail: number
  cancel: number
  success_rate: number | null
}

export interface BodyBufferWait {
  hist: number[]
  paired: number
  sum_ms: number
  byte_ms: number
  waiting_ms: number
  calls_without_send: number
  sends_unpaired: number
  p50_ms: number | null
  p90_ms: number | null
}

export interface BodyBufferGauge {
  avg: number | null
  peak: number | null
  samples: number
}

export interface BodyBufferMem {
  budget_used: BodyBufferGauge
  budget_limit: BodyBufferGauge
  heap_objects: BodyBufferGauge
  container: BodyBufferGauge
}

export interface BodyBufferPointData {
  sizes: BodyBufferSizeCells
  retry: BodyBufferRetry
  wait: BodyBufferWait
  mem: BodyBufferMem
}

export interface BodyBufferPoint {
  bucket_start: string
  minutes_expected: number
  minutes_present: number
  incomplete: boolean
  data: BodyBufferPointData | null
}

export interface BodyBufferSummary {
  minutes_expected: number
  minutes_present: number
  incomplete_points: number
  sizes: BodyBufferSizeCells
  large_reject_rate: number | null
  unknown_size_rejected: number
  retry: BodyBufferRetry
  wait: BodyBufferWait
  mem: BodyBufferMem
}

export interface BodyBufferCoverage {
  retry_routes: string[]
  retry_not_covered: string[]
  wait_scope: string
  memory_is_global: boolean
  wait_is_global: boolean
}

/** 有效区间最后几分钟的情况，供状态指示使用。 */
export interface BodyBufferRecent {
  minutes: number
  requests: number
  rejected: number
  budget_used: number | null
  budget_limit: number | null
}

export interface BodyBufferMetrics {
  effective_start: string
  effective_end: string
  bucket_seconds: number
  family: string
  points: BodyBufferPoint[]
  summary: BodyBufferSummary
  recent: BodyBufferRecent
  coverage: BodyBufferCoverage
}

/** 一个分组在区间内的请求与因缓冲区满被拒的数量。 */
export interface BodyBufferGroupRow {
  group_id: number
  requests: number
  rejected: number
  large_requests: number
  large_rejected: number
}

export interface BodyBufferGroups {
  effective_start: string
  effective_end: string
  groups: BodyBufferGroupRow[]
  truncated: boolean
}

export interface BodyBufferMetricsParams {
  /** RFC3339 */
  start_time: string
  /** RFC3339 */
  end_time: string
  group_id?: number
  family?: string
}

export interface BodyBufferSettings {
  enabled: boolean
}

export interface BodyBufferRequestOptions {
  signal?: AbortSignal
}

export async function getMetrics(
  params: BodyBufferMetricsParams,
  options: BodyBufferRequestOptions = {}
): Promise<BodyBufferMetrics> {
  const { data } = await apiClient.get<BodyBufferMetrics>('/admin/body-buffer/metrics', {
    params,
    signal: options.signal
  })
  return { ...data, points: data.points || [] }
}

export async function getGroups(
  params: Pick<BodyBufferMetricsParams, 'start_time' | 'end_time'>,
  options: BodyBufferRequestOptions = {}
): Promise<BodyBufferGroups> {
  const { data } = await apiClient.get<BodyBufferGroups>('/admin/body-buffer/groups', {
    params,
    signal: options.signal
  })
  return { ...data, groups: data.groups || [] }
}

export async function getSettings(): Promise<BodyBufferSettings> {
  const { data } = await apiClient.get<BodyBufferSettings>('/admin/body-buffer/settings')
  return data
}

export async function updateSettings(payload: BodyBufferSettings): Promise<BodyBufferSettings> {
  const { data } = await apiClient.put<BodyBufferSettings>('/admin/body-buffer/settings', payload)
  return data
}

export const bodyBufferAPI = { getMetrics, getGroups, getSettings, updateSettings }

export default bodyBufferAPI
