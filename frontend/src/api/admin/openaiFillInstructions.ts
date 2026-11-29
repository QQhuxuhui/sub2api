/**
 * OpenAI 空 instructions 补点开关（gptniubi 二开）
 */
import { apiClient } from '../client'

export interface OpenAIFillInstructionsSettings {
  group_ids: number[]
}

export async function get(): Promise<OpenAIFillInstructionsSettings> {
  const { data } = await apiClient.get<OpenAIFillInstructionsSettings>('/admin/settings/openai-fill-instructions')
  return data
}

export async function update(groupIds: number[]): Promise<OpenAIFillInstructionsSettings> {
  const { data } = await apiClient.put<OpenAIFillInstructionsSettings>('/admin/settings/openai-fill-instructions', {
    group_ids: groupIds,
  })
  return data
}
