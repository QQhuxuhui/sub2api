import { mount } from '@vue/test-utils'
import { describe, expect, it, vi } from 'vitest'
import IQScoreBars from '../IQScoreBars.vue'

vi.mock('vue-i18n', async (importOriginal) => {
  const actual = await importOriginal<typeof import('vue-i18n')>()
  return { ...actual, useI18n: () => ({ t: (key: string, p?: Record<string, unknown>) => (p ? `${key}:${JSON.stringify(p)}` : key) }) }
})

const MINUTE = 60_000
/** Every ten minutes for a day, newest last. */
const day = (score: (minutesAgo: number) => number | null) =>
  Array.from({ length: 143 }, (_, i) => (142 - i) * 10 + 5).map((ago) => ({ at: new Date(Date.now() - ago * MINUTE).toISOString(), score: score(ago) }))
const tones = (trend: ReturnType<typeof day>, hourly: boolean) =>
  mount(IQScoreBars, { props: { trend, hourly } }).findAll('[data-role="round"]').map((b) => b.attributes('data-tone'))

describe('IQScoreBars', () => {
  it('keeps an early problem of the day in the hourly view', () => {
    // One bad round 22 hours ago, one invalid round 10 hours ago.
    const trend = day((ago) => (ago === 1325 ? 0.1 : ago === 605 ? null : 0.9))
    const bars = tones(trend, true)
    expect(bars).toHaveLength(24)
    expect(bars.map((tone, i) => (tone === 'good' ? '' : `${i}:${tone}`)).filter(Boolean)).toEqual(['1:low', '13:idle'])
  })

  it('names the start of the hour in the hint', () => {
    vi.useFakeTimers({ now: new Date(2026, 0, 2, 12, 0) })
    try {
      const at = (minute: number) => new Date(2026, 0, 2, 11, minute).toISOString()
      const wrapper = mount(IQScoreBars, { props: { trend: [{ at: at(40), score: 0.9 }, { at: at(50), score: 0.8 }], hourly: true } })
      const hint = wrapper.get('[data-role="round"]').attributes('title')
      expect(hint).toContain('11:00')
      expect(hint).not.toContain('11:40')
    } finally {
      vi.useRealTimers()
    }
  })

  it('leaves hours without rounds blank', () => {
    const trend = day(() => 0.9).filter((p) => Date.now() - Date.parse(p.at) < 125 * MINUTE || Date.now() - Date.parse(p.at) > 600 * MINUTE)
    const wrapper = mount(IQScoreBars, { props: { trend, hourly: true } })
    expect(wrapper.findAll('li')).toHaveLength(24)
    expect(wrapper.findAll('[data-role="round"]').length).toBeLessThan(24)
  })

  it('shows the last 24 rounds otherwise', () => {
    expect(tones(day((ago) => (ago > 240 ? 0.1 : 0.9)), false)).toEqual(Array(24).fill('good'))
    const wrapper = mount(IQScoreBars, { props: { trend: day(() => 0.9).slice(-3) } })
    expect(wrapper.findAll('li')).toHaveLength(24)
    expect(wrapper.findAll('li').slice(-3).every((b) => b.attributes('data-role') === 'round')).toBe(true)
  })
})
