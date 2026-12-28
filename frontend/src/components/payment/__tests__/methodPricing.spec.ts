import { describe, expect, it } from 'vitest'
import {
  baseAmountFromPay,
  convertRechargeAmount,
  discountBadge,
  discountedAmount,
  feeAmountFor,
  payWithFee,
  type MethodUnit,
} from '../methodPricing'

const cny: MethodUnit = { quoted: false, currency: 'CNY', cnyRate: 0 }
const usd: MethodUnit = { quoted: false, currency: 'USD', cnyRate: 0 }
const usdt: MethodUnit = { quoted: true, currency: 'USD', cnyRate: 7.1 }

describe('methodPricing', () => {
  it('rounds fees up like the backend without floating point drift', () => {
    expect(payWithFee(100, 5)).toBe(105)
    expect(feeAmountFor(10.01, 5)).toBe(0.51)
    expect(payWithFee(10.01, 5)).toBe(10.52)
    expect(feeAmountFor(1.1, 10)).toBe(0.11)
    expect(payWithFee(100, 0)).toBe(100)
  })

  it('recovers the base amount for every cent amount', () => {
    for (const rate of [2.5, 3, 5]) {
      for (let cents = 100; cents < 3000; cents++) {
        const base = cents / 100
        expect(baseAmountFromPay(payWithFee(base, rate), rate)).toBe(base)
      }
    }
  })

  it('discounts to cents', () => {
    expect(discountedAmount(100, 2)).toBe(98)
    expect(discountedAmount(11, 2)).toBe(10.78)
    expect(discountedAmount(10, 2.01)).toBe(9.8)
    expect(discountedAmount(10, 0)).toBe(10)
  })

  it('converts only between CNY and USDT', () => {
    expect(convertRechargeAmount(100, cny, usdt)).toBe(14)
    expect(convertRechargeAmount(20, cny, usdt)).toBe(10)
    expect(convertRechargeAmount(11, usdt, cny)).toBe(78.1)
    expect(convertRechargeAmount(100, cny, { ...cny })).toBe(100)
    expect(convertRechargeAmount(100, cny, usd)).toBeNull()
    expect(convertRechargeAmount(100, usd, cny)).toBeNull()
    expect(convertRechargeAmount(100, usd, usdt)).toBeNull()
    expect(convertRechargeAmount(100, cny, { ...usdt, cnyRate: 0 })).toBeNull()
    expect(convertRechargeAmount(null, cny, usdt)).toBeNull()
  })

  it('labels discounts', () => {
    const t = (key: string, p: Record<string, unknown>) => `${key}:${p.fold ?? ''}:${p.percent}`
    expect(discountBadge(2, t)).toBe('payment.discountFold:98:2')
    expect(discountBadge(10, t)).toBe('payment.discountFold:9:10')
    expect(discountBadge(2.5, t)).toBe('payment.discountMinus::2.5')
  })
})
