/**
 * Admin Anthropic failover API: the status + keyword rule table, group
 * switches and switch statistics for the /v1/messages paths.
 */

import { apiClient } from '../client'

export type AnthropicFailoverAction = 'failover' | 'return'

export interface AnthropicFailoverRule {
  id: string
  name: string
  enabled: boolean
  /** 0 matches any eligible 4xx. */
  status_code: number
  keywords: string[]
  action: AnthropicFailoverAction
}

export interface AnthropicFailoverConfig {
  enabled_group_ids: number[]
  max_rule_switches: number
  rules: AnthropicFailoverRule[]
}

export interface AnthropicFailoverRuleStats {
  rule_id: string
  hits: number
  recovered: number
}

export interface AnthropicFailoverStats {
  rules: AnthropicFailoverRuleStats[]
  stream_hits: number
  stream_recovered: number
  window_days: number
}

export interface AnthropicFailoverEvent {
  time: string
  group_id: number
  user_id: number
  api_key_id: number
  /** A rule id, or `stream_before_first_event`. */
  reason: string
  status_code: number
  switches: number
  accounts: number[] | null
  recovered: boolean
  canceled: boolean
}

export interface AnthropicFailoverOverview {
  config: AnthropicFailoverConfig
  stats: AnthropicFailoverStats
  recent: AnthropicFailoverEvent[]
}

export const ANTHROPIC_FAILOVER_STREAM_REASON = 'stream_before_first_event'

export async function getOverview(): Promise<AnthropicFailoverOverview> {
  const { data } = await apiClient.get<AnthropicFailoverOverview>('/admin/anthropic-failover')
  return data
}

export async function updateConfig(config: AnthropicFailoverConfig): Promise<AnthropicFailoverConfig> {
  const { data } = await apiClient.put<AnthropicFailoverConfig>('/admin/anthropic-failover', config)
  return data
}

export type AnthropicCacheFillMode = 'off' | 'observe' | 'apply'

/** One group's cache breakpoint fill setting. Empty ID lists do not restrict. */
export interface AnthropicCacheFillGroupRule {
  group_id: number
  mode: AnthropicCacheFillMode
  user_ids: number[]
  api_key_ids: number[]
}

export interface AnthropicCacheFillConfig {
  groups: AnthropicCacheFillGroupRule[]
}

export async function getCacheFill(): Promise<AnthropicCacheFillConfig> {
  const { data } = await apiClient.get<AnthropicCacheFillConfig>('/admin/anthropic-failover/cache-fill')
  return data
}

export async function updateCacheFill(config: AnthropicCacheFillConfig): Promise<AnthropicCacheFillConfig> {
  const { data } = await apiClient.put<AnthropicCacheFillConfig>('/admin/anthropic-failover/cache-fill', config)
  return data
}

export type AnthropicSessionMergeMode = 'off' | 'observe' | 'apply'

/** One group's session merge setting. Empty ID and prefix lists do not restrict. */
export interface AnthropicSessionMergeGroupRule {
  group_id: number
  mode: AnthropicSessionMergeMode
  user_ids: number[]
  api_key_ids: number[]
  ua_prefixes: string[]
  window_minutes: number
  buckets: number
}

export interface AnthropicSessionMergeConfig {
  groups: AnthropicSessionMergeGroupRule[]
  /** Identifier of the normalized setting; returned by the backend only. */
  config_id?: string
}

export interface AnthropicSessionMergeWindowStats {
  window_start: string
  window_end: string
  eligible: number
  skipped: Record<string, number>
  outbound: number
  applied: number
  finished: number
  final_ok: number
  disabled_after_failure: number
  distinct_seeds: number
  distinct_sessions: number
  seeds_truncated: boolean
  sessions_truncated: boolean
  buckets: number[]
}

export interface AnthropicSessionMergeStats {
  instance: string
  config_id: string
  inflight_apply: number
  late_finished: number
  late_final_ok: number
  groups: { group_id: number; mode: string; window_minutes: number; buckets: number; windows: AnthropicSessionMergeWindowStats[] }[]
}

export async function getSessionMerge(): Promise<AnthropicSessionMergeConfig> {
  const { data } = await apiClient.get<AnthropicSessionMergeConfig>('/admin/anthropic-failover/session-merge')
  return data
}

/**
 * Saves the setting. expectedConfigId is the config_id the edit started from;
 * the backend refuses with 409 when the setting changed in between.
 */
export async function updateSessionMerge(
  config: Pick<AnthropicSessionMergeConfig, 'groups'>,
  expectedConfigId: string
): Promise<AnthropicSessionMergeConfig> {
  const { data } = await apiClient.put<AnthropicSessionMergeConfig>('/admin/anthropic-failover/session-merge', {
    groups: config.groups,
    expected_config_id: expectedConfigId
  })
  return data
}

/** Counters of the instance that served the call (per process). */
export async function getSessionMergeStats(): Promise<AnthropicSessionMergeStats> {
  const { data } = await apiClient.get<AnthropicSessionMergeStats>('/admin/anthropic-failover/session-merge/stats')
  return data
}

export type AnthropicStickyMagnetMode = 'off' | 'observe' | 'apply'

/** Priority magnet of one group: keep sessions on, and bring them back to, higher priority accounts. */
export interface AnthropicStickyMagnetGroupRule {
  group_id: number
  mode: AnthropicStickyMagnetMode
  /** Empty with an enabled mode = the whole group. */
  user_ids: number[]
  cooldown_minutes: number
  load_threshold: number
}

export interface AnthropicStickyMagnetConfig {
  groups: AnthropicStickyMagnetGroupRule[]
}

export async function getStickyMagnet(): Promise<AnthropicStickyMagnetConfig> {
  const { data } = await apiClient.get<AnthropicStickyMagnetConfig>('/admin/anthropic-failover/sticky-magnet')
  return data
}

export async function updateStickyMagnet(config: AnthropicStickyMagnetConfig): Promise<AnthropicStickyMagnetConfig> {
  const { data } = await apiClient.put<AnthropicStickyMagnetConfig>('/admin/anthropic-failover/sticky-magnet', config)
  return data
}

export const anthropicFailoverAPI = {
  getOverview,
  updateConfig,
  getCacheFill,
  updateCacheFill,
  getSessionMerge,
  updateSessionMerge,
  getSessionMergeStats,
  getStickyMagnet,
  updateStickyMagnet
}

export default anthropicFailoverAPI
