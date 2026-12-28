/**
 * Per-method recharge pricing: gateway fees, the USDT discount and the amount
 * conversion between CNY and USDT. Rounding mirrors the backend
 * (payment/fee.go rounds fees up, the discount is rounded to cents).
 */

/** USDT 计价方式的最低填写金额，与后端 usdtQuoteMinAmount 一致。 */
export const USDT_MIN_AMOUNT = 10

// Strip binary noise (e.g. 510.00000000000006) before rounding.
function scaled(value: number, digits: number): number {
  return Number((value * 10 ** digits).toFixed(6))
}

export function roundAmount(value: number, digits = 2): number {
  return Number.isFinite(value) ? Math.round(scaled(value, digits)) / 10 ** digits : 0
}

export function feeAmountFor(base: number, feeRate: number, digits = 2): number {
  if (!(base > 0) || !(feeRate > 0)) return 0
  return Math.ceil(scaled((base * feeRate) / 100, digits)) / 10 ** digits
}

export function payWithFee(base: number, feeRate: number, digits = 2): number {
  return feeRate > 0 ? roundAmount(base + feeAmountFor(base, feeRate, digits), digits) : base
}

export function discountedAmount(amount: number, discountRate: number, digits = 2): number {
  return discountRate > 0 ? roundAmount((amount * (100 - discountRate)) / 100, digits) : amount
}

/** 由实付反推计费基数：取满足「基数 + 向上取整手续费 = 实付」的那个金额。 */
export function baseAmountFromPay(pay: number, feeRate: number, digits = 2): number {
  if (!(feeRate > 0)) return pay
  const guess = roundAmount(pay / (1 + feeRate / 100), digits)
  const step = 10 ** -digits
  for (const offset of [0, -1, 1, -2, 2]) {
    const base = roundAmount(guess + offset * step, digits)
    if (payWithFee(base, feeRate, digits) === roundAmount(pay, digits)) return base
  }
  return guess
}

export interface MethodUnit {
  /** 以整数 USDT 填写 */
  quoted: boolean
  currency: string
  /** 1 USDT = X CNY；0 表示暂无汇率 */
  cnyRate: number
}

export function sameUnit(a: MethodUnit, b: MethodUnit): boolean {
  return a.quoted === b.quoted && a.currency === b.currency
}

/**
 * 切换支付方式后的填写金额。同单位保留原值，USDT 与人民币之间按汇率换算；
 * 其余情况（没有汇率、人民币与美元等）返回 null，避免把旧数字当成新单位。
 */
export function convertRechargeAmount(amount: number | null, from: MethodUnit, to: MethodUnit): number | null {
  if (amount === null || !(amount > 0)) return null
  if (sameUnit(from, to)) return amount
  if (from.quoted === to.quoted) return null
  const cnySide = from.quoted ? to : from
  const rate = (from.quoted ? from : to).cnyRate
  if (cnySide.currency !== 'CNY' || !(rate > 0)) return null
  return to.quoted
    ? Math.max(USDT_MIN_AMOUNT, Math.round(amount / rate))
    : roundAmount(amount * rate)
}

/** 中文折扣写法：2 → "98"，10 → "9"；带小数时返回 null，改用「减 x%」。 */
export function discountFold(discountRate: number): string | null {
  const left = 100 - discountRate
  if (!Number.isInteger(left)) return null
  return String(left % 10 === 0 ? left / 10 : left)
}

export function discountBadge(discountRate: number, t: (key: string, params: Record<string, unknown>) => string): string {
  const fold = discountFold(discountRate)
  return fold === null
    ? t('payment.discountMinus', { percent: discountRate })
    : t('payment.discountFold', { fold, percent: discountRate })
}
