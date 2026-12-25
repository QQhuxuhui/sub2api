/**
 * User-facing group intelligence page: scores and drawings of the monitored
 * models, measured through the real gateway. Both endpoints answer 404 IQ_SHOWCASE_DISABLED
 * while the feature is switched off.
 */
import { apiClient } from './client'

export interface IQShowcaseCardMeta {
  id: number
  model: string
  /** Site-wide prompt version it was drawn with; null for a custom prompt. */
  prompt_rev: number | null
  created_at: string
}

/** One round of logic questions; an invalid round has no score. Scores are 0..1. */
export interface IQShowcaseTrendPoint {
  at: string
  score: number | null
}

export type IQShowcaseState = 'normal' | 'abnormal' | 'idle'

export interface IQShowcaseUserItem {
  id: number
  title: string
  model: string
  score: number | null
  score_at: string | null
  /** Oldest first. */
  trend: IQShowcaseTrendPoint[]
  logic_state: IQShowcaseState
  svg_state: IQShowcaseState
  cards: IQShowcaseCardMeta[]
}

export interface IQShowcaseUserGroup {
  group_id: number
  group_name: string
  items: IQShowcaseUserItem[]
}

export interface IQShowcaseView {
  groups: IQShowcaseUserGroup[]
  prompt_rev: number
  current_prompt_rev: number
  prompt_revs: number[]
}

export interface IQShowcaseCardSVG {
  id: number
  svg: string
}

/** The server accepts at most this many ids per SVG request. */
export const IQ_SHOWCASE_SVG_BATCH = 24

export const iqShowcaseAPI = {
  view(promptRev?: number) {
    return apiClient.get<IQShowcaseView>('/iq-showcase', { params: { prompt_rev: promptRev } })
  },
  cards(ids: number[]) {
    return apiClient.get<{ cards: IQShowcaseCardSVG[] }>('/iq-showcase/cards', { params: { ids: ids.join(',') } })
  },
}

/**
 * Turns an SVG into an <img> source. Rendering through an image keeps the
 * model's markup from running scripts or loading anything: never v-html it.
 */
export function iqShowcaseSVGDataURL(svg: string): string {
  const bytes = new TextEncoder().encode(svg)
  let binary = ''
  for (let i = 0; i < bytes.length; i += 0x8000) {
    binary += String.fromCharCode(...bytes.subarray(i, i + 0x8000))
  }
  return `data:image/svg+xml;base64,${btoa(binary)}`
}
