/**
 * Admin Anthropic cache breakpoint fill API: the per-group switch with its
 * user / API key filters. The module keeps the dev branch's name and path;
 * this branch has no Anthropic failover rule table.
 */

import { apiClient } from '../client'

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

export const anthropicFailoverAPI = { getCacheFill, updateCacheFill }

export default anthropicFailoverAPI
