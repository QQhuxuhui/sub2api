import type { IQProbeAnswer, IQProbeJudgeType, IQProbeRun, IQProbeRunStatus, IQProbeVerdict } from '@/api/admin/iqProbe'
import type { IQShowcaseAnswer, IQShowcaseRouteState, IQShowcaseRun } from '@/api/admin/iqShowcase'

type Translate = (key: string, params?: Record<string, unknown>) => string

const DAY = 24 * 60 * 60 * 1000

/** One round as the runs table and the round dialog show it, for accounts and groups alike. */
export interface IQRunDetail {
  id: number
  target: string
  model: string
  set_name: string
  trigger: 'schedule' | 'manual'
  status: IQProbeRunStatus
  score: number | null
  correct_count: number
  wrong_count: number
  format_error_count: number
  error_count: number
  input_tokens: number
  output_tokens: number
  /** null: not estimated. */
  cost_usd: number | null
  message: string
  started_at: string
  /** Days the answers are kept. */
  answer_days: number
}

export interface IQAnswerDetail {
  id: number
  title: string
  expected_answer: string
  judge_type: IQProbeJudgeType
  verdict: IQProbeVerdict
  extracted_answer: string
  response_text: string
  error_message: string
  /** Account probes only: what the account mapping turned the model into. */
  upstream_model?: string
  response_model: string
  input_tokens: number
  output_tokens: number
  reasoning_tokens: number
  latency_ms: number
  first_token_ms: number
  /** Group monitors only: who served it. */
  route?: IQRoute
}

export interface IQRoute {
  account_name: string
  rule: string
  state: IQShowcaseRouteState
}

export function accountRunDetail(r: IQProbeRun): IQRunDetail {
  return { ...r, target: r.account_name || `#${r.account_id}`, answer_days: 30 }
}

export function groupRunDetail(r: IQShowcaseRun): IQRunDetail {
  const group = r.group_name || `#${r.group_id}`
  // A title that is only the model name would say it twice.
  return { ...r, target: r.item_title && r.item_title !== r.model ? `${group} · ${r.item_title}` : group, cost_usd: null, answer_days: 7 }
}

export function accountAnswerDetail(a: IQProbeAnswer): IQAnswerDetail {
  return { ...a, title: a.question_title || `#${a.question_id}`, response_text: a.response_text ?? '' }
}

export function groupAnswerDetail(a: IQShowcaseAnswer): IQAnswerDetail {
  return { ...a, title: a.question_title || `#${a.question_id}`, route: { account_name: a.account_name, rule: a.intent_rule, state: a.route_state } }
}

/** Why a round has no answers to show. */
export function emptyAnswersReason(run: IQRunDetail, now = Date.now()): 'running' | 'skipped' | 'expired' | 'none' {
  if (run.status === 'running') return 'running'
  if (run.status === 'skipped') return 'skipped'
  if (now - new Date(run.started_at).getTime() > run.answer_days * DAY) return 'expired'
  return 'none'
}

/** Account and intent rule of a request; empty when nothing was recorded yet. */
export function routeText(t: Translate, r: IQRoute): string {
  if (r.state === 'resolved') return `${r.account_name || '—'} · ${r.rule || t('iqProbe.route.noRule')}`
  if (r.state === 'unknown') return t('iqProbe.route.unknown')
  return r.state === 'pending' ? t('iqProbe.route.pending') : ''
}
