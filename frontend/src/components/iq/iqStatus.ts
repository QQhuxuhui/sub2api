import type { IQShowcaseTrendPoint } from '@/api/iqShowcase'

/** Scores below this are shown as low unless an alert threshold says otherwise. */
export const IQ_LOW_SCORE = 0.6

export type IQTone = 'good' | 'low' | 'bad' | 'idle' | 'running'

export interface IQStatus {
  tone: IQTone
  label: string
}

/** One drawing as a row shows it. error and note are for administrators. */
export interface IQCard {
  id: number
  model: string
  created_at: string
  error?: string
  note?: string
}

export type { IQShowcaseTrendPoint }

export function iqPoints(score: number): number {
  return Math.round(score * 100)
}

export function iqScoreTone(score: number | null, threshold = IQ_LOW_SCORE): 'good' | 'low' | 'idle' {
  if (score === null) return 'idle'
  return score < threshold ? 'low' : 'good'
}

/** One bar: a round, or everything that ran in one hour. */
export interface IQBar {
  /** The (first) round. */
  at: string
  /** Of an hour: where it begins. */
  from?: string
  /** Of an hour: the lowest score, so a short dip still shows. */
  score: number | null
  rounds: number
  invalid: number
}

/** The last 24 hours by the hour, oldest first; null where nothing ran. */
export function iqHourlyBars(points: IQShowcaseTrendPoint[], now: number): (IQBar | null)[] {
  const bars: (IQBar | null)[] = Array(24).fill(null)
  for (const p of points) {
    const ago = Math.max(0, Math.floor((now - Date.parse(p.at)) / 3_600_000))
    if (!(ago < 24)) continue
    const bar = (bars[23 - ago] ??= { at: p.at, from: new Date(now - (ago + 1) * 3_600_000).toISOString(), score: null, rounds: 0, invalid: 0 })
    bar.rounds++
    if (p.score === null) bar.invalid++
    else bar.score = bar.score === null ? p.score : Math.min(bar.score, p.score)
  }
  return bars
}

/** The four buckets of the overview, in the order they are checked. */
export type IQHealth = 'idle' | 'bad' | 'low' | 'good'
export const IQ_HEALTHS: IQHealth[] = ['good', 'low', 'bad', 'idle']

export interface IQGroupHealthInput {
  enabled: boolean
  logic_enabled: boolean
  svg_enabled: boolean
  logic_status: string
  last_success: boolean | null
  key_problem: string
  score: number | null
  alert_low_enabled: boolean
  alert_threshold: number
}

/** Counters, filters and lights all use this, so they can never disagree. */
export function iqGroupHealth(it: IQGroupHealthInput): IQHealth {
  const logicRan = it.logic_enabled && it.logic_status !== ''
  const svgRan = it.svg_enabled && it.last_success !== null
  if (!it.enabled || (!logicRan && !svgRan)) return 'idle'
  if (it.key_problem || (logicRan && it.logic_status !== 'scored') || (svgRan && !it.last_success)) return 'bad'
  if (it.logic_enabled && iqScoreTone(it.score, iqThreshold(it)) === 'low') return 'low'
  return 'good'
}

export function iqThreshold(it: { alert_low_enabled: boolean; alert_threshold: number }): number {
  return it.alert_low_enabled ? it.alert_threshold : IQ_LOW_SCORE
}

export function iqAccountHealth(m: { enabled: boolean; last_status: string; last_score: number | null; alert_enabled: boolean; alert_threshold: number }): IQHealth {
  if (!m.enabled || m.last_status === '') return 'idle'
  if (m.last_status === 'invalid' || m.last_status === 'skipped') return 'bad'
  return iqScoreTone(m.last_score, m.alert_enabled ? m.alert_threshold : IQ_LOW_SCORE) === 'low' ? 'low' : 'good'
}

/** Requests per day an item causes, all of them billed. */
export function iqRequestsPerDay(o: { svg: boolean; svgInterval: number; logic: boolean; logicInterval: number; questions: number }): number {
  const rounds = (on: boolean, minutes: number) => (on && minutes > 0 ? 1440 / minutes : 0)
  return Math.round(rounds(o.svg, o.svgInterval) + rounds(o.logic, o.logicInterval) * o.questions)
}
