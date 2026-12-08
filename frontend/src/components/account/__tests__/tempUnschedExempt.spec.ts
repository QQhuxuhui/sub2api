import { describe, expect, it } from 'vitest'
import { applyTempUnschedExempt, readTempUnschedExempt } from '../tempUnschedExempt'

describe('tempUnschedExempt', () => {
  it('reads the same truthy values as the backend', () => {
    expect(readTempUnschedExempt(undefined)).toBe(false)
    expect(readTempUnschedExempt({})).toBe(false)
    expect(readTempUnschedExempt({ temp_unschedulable_exempt: false })).toBe(false)
    expect(readTempUnschedExempt({ temp_unschedulable_exempt: true })).toBe(true)
    expect(readTempUnschedExempt({ temp_unschedulable_exempt: 'TRUE' })).toBe(true)
    expect(readTempUnschedExempt({ temp_unschedulable_exempt: 1 })).toBe(true)
  })

  it('writes extra only when the switch changes', () => {
    const payload: Record<string, unknown> = {}
    expect(applyTempUnschedExempt(payload, { a: 1 }, false)).toBe(false)
    expect(payload.extra).toBeUndefined()

    expect(applyTempUnschedExempt(payload, { a: 1 }, true)).toBe(true)
    expect(payload.extra).toEqual({ a: 1, temp_unschedulable_exempt: true })
  })

  it('keeps extra already built by other sections and removes the key when turned off', () => {
    const payload: Record<string, unknown> = { extra: { b: 2, temp_unschedulable_exempt: true } }
    expect(applyTempUnschedExempt(payload, { temp_unschedulable_exempt: true }, false)).toBe(false)
    expect(payload.extra).toEqual({ b: 2 })
  })
})
