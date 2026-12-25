import { apiClient } from '../client'
import type { PaginatedResponse } from '@/types'
import type { IQShowcaseCardMeta, IQShowcaseCardSVG, IQShowcaseTrendPoint } from '../iqShowcase'
import type { IQProbeAlertState, IQProbeJudgeType, IQProbeRunStatus, IQProbeVerdict } from './iqProbe'

export type IQShowcaseProtocol = 'openai_responses' | 'openai_chat' | 'anthropic_messages' | 'gemini'

export const IQ_SHOWCASE_PROTOCOLS: IQShowcaseProtocol[] = ['openai_responses', 'openai_chat', 'anthropic_messages', 'gemini']

export type IQShowcaseCheck = 'svg' | 'logic'
export type IQShowcaseRouteState = '' | 'pending' | 'resolved' | 'unknown'
export type IQShowcaseKeyProblem = '' | 'missing' | 'wrong_group' | 'inactive' | 'expired' | 'quota' | 'not_admin' | 'owner_inactive'

/** Requests of one round that were served alike. */
export interface IQShowcaseRouteSummary {
  account_id: number | null
  account_name: string
  rule: string
  state: IQShowcaseRouteState
  count: number
}

export interface IQShowcaseAdminCard extends IQShowcaseCardMeta {
  success: boolean
  error?: string
  account_name: string
  intent_rule: string
  route_state: IQShowcaseRouteState
}

export interface IQShowcaseSuggestion {
  rounds: number
  needed: number
  /** 0..1 */
  threshold: number | null
  note: 'collecting' | 'baseline_too_low' | 'ready'
}

export interface IQShowcaseItem {
  id: number
  title: string
  group_id: number
  api_key_id: number | null
  protocol: IQShowcaseProtocol
  model: string
  reasoning_effort: string
  max_output_tokens: number
  prompt: string
  /** null: the item has its own prompt. */
  prompt_rev: number | null
  svg_enabled: boolean
  interval_minutes: number
  max_cards: number
  enabled: boolean
  public: boolean
  sort_order: number
  logic_enabled: boolean
  /** 0 is the built-in set. */
  logic_set_id: number
  logic_interval_minutes: number
  logic_rev: number
  alert_low_enabled: boolean
  alert_invalid_enabled: boolean
  /** 0..1 */
  alert_threshold: number
  alert_low_rounds: number
  alert_invalid_rounds: number
  alert_state: IQProbeAlertState
  alert_rev: number
  group_name: string
  group_platform: string
  api_key_name: string
  /** Only the last four characters; the key itself never reaches the browser. */
  api_key_masked: string
  key_problem: IQShowcaseKeyProblem
  running_check: '' | IQShowcaseCheck
  last_result_at: string | null
  last_success: boolean | null
  last_error: string
  score: number | null
  score_at: string | null
  trend: IQShowcaseTrendPoint[]
  logic_status: '' | IQProbeRunStatus
  logic_message: string
  logic_at: string | null
  logic_run_id: number
  logic_set_name: string
  logic_set_revision: number
  question_count: number
  suggestion: IQShowcaseSuggestion
  /** Overview only. */
  cards?: IQShowcaseAdminCard[]
  routes?: IQShowcaseRouteSummary[]
}

/** Absent fields keep their value, or take the default for a new item. */
export type IQShowcaseItemInput = Partial<
  Pick<
    IQShowcaseItem,
    | 'title'
    | 'protocol'
    | 'prompt'
    | 'reasoning_effort'
    | 'max_output_tokens'
    | 'svg_enabled'
    | 'interval_minutes'
    | 'max_cards'
    | 'enabled'
    | 'public'
    | 'sort_order'
    | 'logic_enabled'
    | 'logic_set_id'
    | 'logic_interval_minutes'
    | 'alert_low_enabled'
    | 'alert_invalid_enabled'
    | 'alert_threshold'
    | 'alert_low_rounds'
    | 'alert_invalid_rounds'
  >
> &
  Pick<IQShowcaseItem, 'group_id' | 'model'> & { api_key_id?: number; use_global_prompt?: boolean }

export interface IQShowcaseResult {
  id: number
  item_id: number
  config_rev: number
  prompt_rev: number | null
  group_id: number
  model: string
  success: boolean
  svg?: string
  error?: string
  http_status: number
  latency_ms: number
  created_at: string
  account_name: string
  intent_rule: string
  route_state: IQShowcaseRouteState
}

export interface IQShowcaseRun {
  id: number
  item_id: number
  group_id: number
  model: string
  set_name: string
  trigger: 'schedule' | 'manual'
  status: IQProbeRunStatus
  score: number | null
  total_count: number
  correct_count: number
  wrong_count: number
  format_error_count: number
  error_count: number
  input_tokens: number
  output_tokens: number
  message: string
  routes: IQShowcaseRouteSummary[] | null
  started_at: string
  finished_at: string
  item_title: string
  group_name: string
}

export interface IQShowcaseAnswer {
  id: number
  question_id: number
  question_title: string
  expected_answer: string
  judge_type: IQProbeJudgeType
  verdict: IQProbeVerdict
  extracted_answer: string
  response_text: string
  error_message: string
  response_model: string
  input_tokens: number
  output_tokens: number
  reasoning_tokens: number
  latency_ms: number
  first_token_ms: number
  account_name: string
  intent_rule: string
  route_state: IQShowcaseRouteState
}

export interface IQShowcasePrompt {
  rev: number
  prompt: string
  created_at: string
}

export interface IQShowcaseKeyOption {
  id: number
  name: string
  masked: string
  status: string
  user_email: string
}

export const iqShowcaseAdminAPI = {
  listItems() {
    return apiClient.get<IQShowcaseItem[]>('/admin/iq-showcase/items')
  },
  createItem(input: IQShowcaseItemInput) {
    return apiClient.post<IQShowcaseItem>('/admin/iq-showcase/items', input)
  },
  updateItem(id: number, input: IQShowcaseItemInput) {
    return apiClient.put<IQShowcaseItem>(`/admin/iq-showcase/items/${id}`, input)
  },
  /** Switches an item without validating the rest, so a broken one can be stopped. */
  setEnabled(id: number, enabled: boolean) {
    return apiClient.put<IQShowcaseItem>(`/admin/iq-showcase/items/${id}/enabled`, { enabled })
  },
  setPublic(id: number, isPublic: boolean) {
    return apiClient.put<IQShowcaseItem>(`/admin/iq-showcase/items/${id}/public`, { public: isPublic })
  },
  /** Finds or creates the administrator's own monitor key in the item's group. */
  rebindKey(id: number) {
    return apiClient.post<IQShowcaseItem>(`/admin/iq-showcase/items/${id}/rebind-key`)
  },
  /** Sends what is on screen, so a threshold never comes from other rounds. */
  adoptThreshold(it: IQShowcaseItem) {
    return apiClient.post<IQShowcaseItem>(`/admin/iq-showcase/items/${it.id}/adopt-threshold`, {
      logic_rev: it.logic_rev,
      set_revision: it.logic_set_revision,
      alert_rev: it.alert_rev,
    })
  },
  removeItem(id: number) {
    return apiClient.delete(`/admin/iq-showcase/items/${id}`)
  },
  runItem(id: number, check: IQShowcaseCheck) {
    return apiClient.post<{ started: boolean }>(`/admin/iq-showcase/items/${id}/run`, { check })
  },
  overview() {
    return apiClient.get<IQShowcaseItem[]>('/admin/iq-showcase/overview')
  },
  cards(ids: number[]) {
    return apiClient.get<{ cards: IQShowcaseCardSVG[] }>('/admin/iq-showcase/cards', { params: { ids: ids.join(',') } })
  },
  listRuns(params: { item_id?: number; status?: string; page?: number; page_size?: number }) {
    return apiClient.get<PaginatedResponse<IQShowcaseRun>>('/admin/iq-showcase/runs', { params })
  },
  listAnswers(runId: number) {
    return apiClient.get<IQShowcaseAnswer[]>(`/admin/iq-showcase/runs/${runId}/answers`)
  },
  /** Models the group's users asked for lately, most used first. */
  models(groupId: number) {
    return apiClient.get<{ models: Array<{ model: string; requests: number }>; warning?: string }>('/admin/iq-showcase/models', { params: { group_id: groupId } })
  },
  listPrompts() {
    return apiClient.get<IQShowcasePrompt[]>('/admin/iq-showcase/prompts')
  },
  savePrompt(prompt: string) {
    return apiClient.post<IQShowcasePrompt>('/admin/iq-showcase/prompts', { prompt })
  },
  resetPrompt() {
    return apiClient.post<IQShowcasePrompt>('/admin/iq-showcase/prompts/reset')
  },
  listResults(id: number, params: { success?: boolean; limit?: number } = {}) {
    return apiClient.get<IQShowcaseResult[]>(`/admin/iq-showcase/items/${id}/results`, { params })
  },
  keyOptions(groupId: number) {
    return apiClient.get<IQShowcaseKeyOption[]>('/admin/iq-showcase/key-options', { params: { group_id: groupId } })
  },
}

/** Default protocol for a group platform; the admin can still pick another. */
export function defaultIQShowcaseProtocol(platform: string): IQShowcaseProtocol {
  switch (platform) {
    case 'anthropic':
      return 'anthropic_messages'
    case 'gemini':
    case 'antigravity':
      return 'gemini'
    default:
      return 'openai_responses'
  }
}
