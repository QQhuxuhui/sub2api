import { describe, expect, it } from 'vitest'
import { iqAccountHealth, iqGroupHealth, iqHourlyBars, iqRequestsPerDay } from '../iqStatus'

const ok = {
  enabled: true, logic_enabled: true, svg_enabled: true, logic_status: 'scored', last_success: true, key_problem: '',
  score: 0.9, alert_low_enabled: false, alert_threshold: 0.7,
}

describe('iqGroupHealth', () => {
  it.each([
    ['good', {}],
    ['idle', { enabled: false, key_problem: 'expired' }],
    ['idle', { logic_enabled: false, svg_enabled: false }],
    ['idle', { logic_status: '', last_success: null }],
    ['idle', { logic_enabled: false, last_success: null }],
    ['bad', { key_problem: 'quota' }],
    ['bad', { logic_status: 'invalid', score: 0.2 }],
    ['bad', { logic_status: 'skipped' }],
    ['bad', { last_success: false }],
    ['good', { last_success: false, svg_enabled: false }],
    ['good', { logic_status: '', score: null }],
    ['low', { score: 0.59 }],
    ['good', { score: 0.6 }],
    ['low', { score: 0.75, alert_low_enabled: true, alert_threshold: 0.8 }],
    ['good', { score: 0.55, alert_low_enabled: true, alert_threshold: 0.5 }],
  ])('%s for %o', (want, change) => {
    expect(iqGroupHealth({ ...ok, ...change })).toBe(want)
  })
})

describe('iqHourlyBars', () => {
  it('labels an hour by where it begins, not by its first round', () => {
    const bars = iqHourlyBars(
      [
        { at: '2026-01-02T10:50:00.000Z', score: 0.4 },
        { at: '2026-01-02T11:40:00.000Z', score: 0.9 },
        { at: '2026-01-02T11:50:00.000Z', score: null },
      ],
      Date.parse('2026-01-02T12:00:00.000Z'),
    )
    expect(bars.slice(0, 22).every((b) => b === null)).toBe(true)
    expect(bars.slice(22)).toEqual([
      { at: '2026-01-02T10:50:00.000Z', from: '2026-01-02T10:00:00.000Z', score: 0.4, rounds: 1, invalid: 0 },
      { at: '2026-01-02T11:40:00.000Z', from: '2026-01-02T11:00:00.000Z', score: 0.9, rounds: 2, invalid: 1 },
    ])
  })
})

describe('iqAccountHealth', () => {
  const m = { enabled: true, last_status: 'scored', last_score: 0.9, alert_enabled: true, alert_threshold: 0.7 }
  it.each([
    ['good', {}],
    ['idle', { enabled: false }],
    ['idle', { last_status: '', last_score: null }],
    ['bad', { last_status: 'skipped' }],
    ['low', { last_score: 0.65 }],
    ['good', { last_score: 0.65, alert_enabled: false }],
  ])('%s for %o', (want, change) => {
    expect(iqAccountHealth({ ...m, ...change })).toBe(want)
  })
})

it('estimates billed requests per day', () => {
  const base = { svg: true, svgInterval: 10, logic: true, logicInterval: 10, questions: 10 }
  expect(iqRequestsPerDay(base)).toBe(1584)
  expect(iqRequestsPerDay({ ...base, svg: false, logicInterval: 60 })).toBe(240)
  expect(iqRequestsPerDay({ ...base, svgInterval: 0, logic: false })).toBe(0)
})
