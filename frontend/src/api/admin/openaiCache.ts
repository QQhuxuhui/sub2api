/**
 * Admin OpenAI cache API: upstream accounts' real/display cache rates and cache-simulation concessions.
 */

import { apiClient } from '../client'

export interface OpenAICacheTokenBucket {
  requests: number
  zero_cache_requests: number
  input_tokens: number
  cache_read_tokens: number
  cache_creation_tokens: number
  raw_input_tokens: number
  raw_cache_read_tokens: number
  billed_cost: number
  cost_delta: number
}

export interface OpenAICacheRateView extends OpenAICacheTokenBucket {
  raw_rate: number | null
  display_rate: number | null
}

export interface OpenAICacheSimConfigView {
  enabled: boolean
  lo: number
  hi: number
  half_life_minutes: number
  cap: number
  /** 账号级「上游无缓存也模拟」开关（仅账号视图带） */
  boost_zero_upstream?: boolean
}

export interface OpenAICacheWindowView {
  total_tokens: number
  cached_tokens: number
  display_rate: number | null
  updated_at?: string
}

export interface OpenAICacheAccountRow {
  account_id: number
  name: string
  type: string
  status: string
  is_shadow: boolean
  schedulable: boolean
  error_message?: string
  rate_limit_reset_at?: string | null
  overload_until?: string | null
  temp_unschedulable_until?: string | null
  temp_unschedulable_reason?: string
  expires_at?: string | null
  last_used_at?: string | null
  simulation: OpenAICacheSimConfigView
  all: OpenAICacheRateView
  text: OpenAICacheRateView
  requests: number
  zero_cache_requests: number
  zero_cache_pct: number
  billed_cost: number
  expected_cost: number
  cost_delta: number
  window?: OpenAICacheWindowView
}

export interface OpenAICacheSummary {
  accounts: number
  all: OpenAICacheRateView
  text: OpenAICacheRateView
  billed_cost: number
  expected_cost: number
  cost_delta: number
}

export interface OpenAICacheAccountsResult {
  summary: OpenAICacheSummary
  accounts: OpenAICacheAccountRow[]
}

export type OpenAICacheGranularity = 'day' | 'hour' | '5min' | 'minute'

export interface OpenAICacheDailyRow {
  date: string
  bucket_start: string
  all: OpenAICacheRateView
  text: OpenAICacheRateView
  billed_cost: number
  expected_cost: number
  cost_delta: number
}

export interface OpenAICacheRangeParams {
  start_date: string
  end_date: string
  timezone?: string
}

export async function listAccounts(params: OpenAICacheRangeParams): Promise<OpenAICacheAccountsResult> {
  const { data } = await apiClient.get<OpenAICacheAccountsResult>('/admin/openai-cache/accounts', { params })
  return data
}

export async function listDaily(
  params: OpenAICacheRangeParams & { account_id?: number; granularity?: OpenAICacheGranularity }
): Promise<{ days: OpenAICacheDailyRow[]; granularity: OpenAICacheGranularity }> {
  const { data } = await apiClient.get<{ days: OpenAICacheDailyRow[]; granularity: OpenAICacheGranularity }>(
    '/admin/openai-cache/daily',
    { params }
  )
  return { days: data.days || [], granularity: data.granularity || 'day' }
}

export interface OpenAICacheSimUpdateRequest {
  enabled: boolean
  lo: number
  hi: number
  half_life_minutes: number
  cap: number
  /** 仅账号快捷接口使用；省略时后端保留原值 */
  boost_zero_upstream?: boolean
}

/**
 * 页面内快捷修改某账号的缓存模拟配置。后端只对 extra.openai_cache_simulation 做 key 级合并，
 * 不会碰账号的其它 extra 键。
 */
export async function updateSimulation(
  accountId: number,
  payload: OpenAICacheSimUpdateRequest
): Promise<OpenAICacheSimConfigView> {
  const { data } = await apiClient.put<OpenAICacheSimConfigView>(
    `/admin/openai-cache/accounts/${accountId}/simulation`,
    payload
  )
  return data
}

// ---- 按用户缓存模拟 ----

export type OpenAICacheUserSource = 'user' | 'global' | 'account'
export type OpenAICacheVerdict = 'ok' | 'ceiling_short' | 'strategy_short' | ''

export interface OpenAICacheUserRow {
  user_id: number
  email: string
  username: string
  source: OpenAICacheUserSource
  active: boolean
  config: OpenAICacheSimConfigView | null
  override: OpenAICacheSimConfigView | null
  all: OpenAICacheRateView
  text: OpenAICacheRateView
  requests: number
  zero_cache_requests: number
  zero_cache_pct: number
  billed_cost: number
  expected_cost: number
  cost_delta: number
  reachable_rate: number | null
  coverage_rate: number | null
  verdict: OpenAICacheVerdict
  window?: OpenAICacheWindowView
}

export interface OpenAICacheUsersResult {
  timezone: string
  global: OpenAICacheSimConfigView
  overrides: number
  users: OpenAICacheUserRow[]
}

export interface OpenAICacheUserTrendRow {
  date: string
  bucket_start: string
  all: OpenAICacheRateView
  text: OpenAICacheRateView
  reachable_rate: number | null
  coverage_rate: number | null
  verdict: OpenAICacheVerdict
}

// 按用户的接口固定按 Asia/Shanghai 解析日期，不带浏览器时区。
export async function listUsers(params: { start_date: string; end_date: string }): Promise<OpenAICacheUsersResult> {
  const { data } = await apiClient.get<OpenAICacheUsersResult>('/admin/openai-cache/users', { params })
  return { ...data, users: data.users || [] }
}

export async function listUserTrend(params: {
  user_id: number
  start_date: string
  end_date: string
  granularity?: OpenAICacheGranularity
}): Promise<{ rows: OpenAICacheUserTrendRow[]; granularity: OpenAICacheGranularity; timezone: string }> {
  const { data } = await apiClient.get<{ rows: OpenAICacheUserTrendRow[]; granularity: OpenAICacheGranularity; timezone: string }>(
    '/admin/openai-cache/user-trend',
    { params }
  )
  return { rows: data.rows || [], granularity: data.granularity || 'day', timezone: data.timezone }
}

export async function getGlobalSimulation(): Promise<{ config: OpenAICacheSimConfigView; overrides: number }> {
  const { data } = await apiClient.get<{ config: OpenAICacheSimConfigView; overrides: number }>('/admin/openai-cache/global')
  return data
}

export async function updateGlobalSimulation(payload: OpenAICacheSimUpdateRequest): Promise<OpenAICacheSimConfigView> {
  const { data } = await apiClient.put<OpenAICacheSimConfigView>('/admin/openai-cache/global', payload)
  return data
}

export interface OpenAICacheExitSimGap {
  /** 间隔上限（秒），0 = 以上全部（末行） */
  max_seconds: number
  ratio: number
}

/** 出口缓存模拟配置 */
export interface OpenAICacheExitSimConfig {
  enabled: boolean
  /** 空 = 所有 OpenAI 分组 */
  group_ids: number[]
  gap_ratios: OpenAICacheExitSimGap[]
  unknown_ratio: number
  /** 按分组强度（不传 = 保留已存的） */
  groups?: OpenAICacheExitSimGroup[]
  /** 用户 / 账号单独设置（不传 = 保留已存的） */
  overrides?: OpenAICacheExitSimOverride[]
  /** 不低于上游真实缓存读（不传 = 保留已存的；默认关 = 以模拟为准） */
  upstream_floor?: boolean
}

export interface OpenAICacheExitSimGroup {
  group_id: number
  /** 0~100，50 = 标准 */
  level: number
  /** 该组自己的间隔表；空 = 用全局表 */
  gap_ratios?: OpenAICacheExitSimGap[]
  /** 保底可命中比例（%），无历史的请求也按总输入的这个比例算可命中；0/不传 = 关 */
  reach_floor?: number
}

export type OpenAICacheExitOverrideKind = 'user' | 'account'
export type OpenAICacheExitOverrideMode = 'lower' | 'higher' | 'off'

export interface OpenAICacheExitSimOverride {
  kind: OpenAICacheExitOverrideKind
  id: number
  mode: OpenAICacheExitOverrideMode
}

export interface OpenAICacheOpsGroup {
  group_id: number
  name: string
  enabled: boolean
  level: number
  custom_gap_ratios: OpenAICacheExitSimGap[]
  reach_floor: number
  requests: number
  rate: number | null
  raw_rate: number | null
  revenue: number
  zero_big_pct: number | null
  /** 每小时命中率，旧→新；null = 该小时无流量 */
  spark: (number | null)[]
}

export interface OpenAICacheOpsOverview {
  hours: number
  groups: OpenAICacheOpsGroup[]
  overrides: (OpenAICacheExitSimOverride & { name: string })[]
  config: OpenAICacheExitSimConfig
}

export interface OpenAICacheOpsDraft {
  group_id: number
  enabled: boolean
  level: number
  gap_ratios?: OpenAICacheExitSimGap[]
  reach_floor?: number
  hours?: number
}

export interface OpenAICacheOpsEstimate {
  curve: OpenAICacheExitSimGap[]
  unknown_ratio: number
  rate: number | null
  est_rate: number | null
  revenue: number
  est_revenue: number | null
  basis: 'scaled' | 'reach' | 'off' | 'none'
}

export interface OpenAICacheOpsHealth {
  pairs: number
  cliff: number
  drop: number
}

export async function getOpsOverview(hours: number): Promise<OpenAICacheOpsOverview> {
  const { data } = await apiClient.get<OpenAICacheOpsOverview>('/admin/openai-cache/ops', { params: { hours } })
  return data
}

export async function estimateOps(draft: OpenAICacheOpsDraft): Promise<OpenAICacheOpsEstimate> {
  const { data } = await apiClient.post<OpenAICacheOpsEstimate>('/admin/openai-cache/ops/estimate', draft)
  return data
}

export async function getOpsHealth(groupId: number, hours: number): Promise<OpenAICacheOpsHealth> {
  const { data } = await apiClient.get<OpenAICacheOpsHealth>('/admin/openai-cache/ops/health', {
    params: { group_id: groupId, hours }
  })
  return data
}

export async function getExitSimulation(): Promise<{ config: OpenAICacheExitSimConfig }> {
  const { data } = await apiClient.get<{ config: OpenAICacheExitSimConfig }>('/admin/openai-cache/exit-sim')
  return data
}

export async function updateExitSimulation(payload: OpenAICacheExitSimConfig): Promise<{ config: OpenAICacheExitSimConfig }> {
  const { data } = await apiClient.put<{ config: OpenAICacheExitSimConfig }>('/admin/openai-cache/exit-sim', payload)
  return data
}

/** inherit=true 删除该用户的单独配置（回到继承全局 / 账号）。 */
export async function updateUserSimulation(
  userId: number,
  payload: OpenAICacheSimUpdateRequest | { inherit: true }
): Promise<OpenAICacheSimConfigView | { inherit: true }> {
  const { data } = await apiClient.put<OpenAICacheSimConfigView | { inherit: true }>(
    `/admin/openai-cache/users/${userId}/simulation`,
    payload
  )
  return data
}

export const openaiCacheAPI = {
  listAccounts,
  listDaily,
  updateSimulation,
  listUsers,
  listUserTrend,
  getGlobalSimulation,
  updateGlobalSimulation,
  updateUserSimulation,
  getExitSimulation,
  updateExitSimulation,
  getOpsOverview,
  estimateOps,
  getOpsHealth
}
export default openaiCacheAPI
