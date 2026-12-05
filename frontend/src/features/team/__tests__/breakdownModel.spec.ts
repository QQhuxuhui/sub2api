import { describe, expect, it } from 'vitest'
import {
  crossesYear,
  denseCells,
  filterByModels,
  formatMetric,
  heatAlpha,
  incompletePeriods,
  kpis,
  periodLabel,
  pivotByModel,
  quickRanges,
  rankKeys,
  series,
  seriesIdOf,
  REST_SERIES_ID,
} from '../breakdownModel'
import type { TeamBreakdownResponse } from '../types'
import { M, makeBreakdown } from './breakdownFixture'

const monthFmt = (y: string, m: number) => `${y}年${m}月`

describe('denseCells', () => {
  it('稀疏 cells 按 periods 展开，缺键补三个 0', () => {
    const r = makeBreakdown()
    expect(denseCells(r.rows[2].cells, r.periods)).toEqual([M(0, 0, 0), M(300, 5, 5000)])
    expect(denseCells({}, r.periods)).toEqual([M(0, 0, 0), M(0, 0, 0)])
  })
})

describe('filterByModels', () => {
  it('不筛选时原样采用后端的令牌格子、列合计与总额', () => {
    const r = makeBreakdown()
    // 故意让后端总额与「各格相加」不同：不筛选时必须信后端（它与概览对账）
    r.grand_total = M(9999, 74, 894312)
    const f = filterByModels(r, null)
    expect(f.grandTotal.cost_cents).toBe(9999)
    expect(f.periodTotals).toEqual(r.period_totals)
    expect(f.keys.map((k) => k.keyId)).toEqual([9, 12, 15, 33])
    expect(f.keys[1].cells).toEqual([M(1234, 56, 789012), M(500, 10, 100000)])
    expect(f.models).toEqual(['claude-sonnet-5-5', 'gpt-6.1'])
  })

  it('筛选部分模型时按所选模型的整数格子重算行、列与全表合计', () => {
    const f = filterByModels(makeBreakdown(), new Set(['claude-sonnet-5-5']))
    const k12 = f.keys.find((k) => k.keyId === 12)!
    expect(k12.cells).toEqual([M(1000, 40, 600000), M(500, 10, 100000)])
    expect(k12.total).toEqual(M(1500, 50, 700000))
    expect(k12.subs.map((s) => s.name)).toEqual(['claude-sonnet-5-5'])
    // #15 只用过 gpt：筛掉后成为全零行（仍保留，便于看出「这把没用所选模型」）
    const k15 = f.keys.find((k) => k.keyId === 15)!
    expect(k15.total).toEqual(M(0, 0, 0))
    expect(f.periodTotals).toEqual([M(1000, 43, 600300), M(500, 10, 100000)])
    expect(f.grandTotal).toEqual(M(1500, 53, 700300))
    // 横竖加平：Σ 列合计 == 全表合计 == Σ 行合计
    const colSum = f.periodTotals.reduce((a, c) => a + c.cost_cents, 0)
    const rowSum = f.keys.reduce((a, k) => a + k.total.cost_cents, 0)
    expect(colSum).toBe(f.grandTotal.cost_cents)
    expect(rowSum).toBe(f.grandTotal.cost_cents)
    expect(f.models).toEqual(['claude-sonnet-5-5'])
  })

  it('子项按费用降序', () => {
    const f = filterByModels(makeBreakdown(), null)
    expect(f.keys[1].subs.map((s) => s.name)).toEqual(['claude-sonnet-5-5', 'gpt-6.1'])
  })

  it('负费用（冲正）参与整数求和', () => {
    const r = makeBreakdown()
    r.rows[2].models[0].cells['2026-11-09'] = M(-300, 5, 5000)
    r.rows[2].models[0].total = M(-300, 5, 5000)
    const f = filterByModels(r, new Set(['gpt-6.1']))
    expect(f.grandTotal.cost_cents).toBe(234 - 300)
  })
})

describe('pivotByModel', () => {
  it('模型 → 各周期 Σ 各令牌，子项为令牌；按费用降序', () => {
    const f = filterByModels(makeBreakdown(), null)
    const rows = pivotByModel(f.keys, 2)
    expect(rows.map((r) => r.name)).toEqual(['claude-sonnet-5-5', 'gpt-6.1'])
    const gpt = rows[1]
    expect(gpt.cells).toEqual([M(234, 16, 189012), M(300, 5, 5000)])
    expect(gpt.total).toEqual(M(534, 21, 194012))
    expect(gpt.subs.map((s) => s.keyId)).toEqual([15, 12])
    // 模型维度全表和 == 后端全表总额
    expect(rows.reduce((a, r) => a + r.total.cost_cents, 0)).toBe(f.grandTotal.cost_cents)
  })
})

describe('series', () => {
  const many = (): TeamBreakdownResponse => {
    const r = makeBreakdown()
    r.rows = Array.from({ length: 8 }, (_, i) => ({
      api_key_id: i + 1,
      name: 'k' + (i + 1),
      masked_key: null,
      deleted: false,
      cells: { '2026-11-02': M((i + 1) * 100, 1, 1) },
      total: M((i + 1) * 100, 1, 1),
      models: [{ model: 'm', cells: { '2026-11-02': M((i + 1) * 100, 1, 1) }, total: M((i + 1) * 100, 1, 1) }],
    }))
    return r
  }

  it('密钥维度：费用前 5 把 + 「其他 N 个」', () => {
    const keys = rankKeys(filterByModels(many(), null).keys)
    const s = series(keys, 'key', 2)
    expect(s.map((x) => x.id)).toEqual(['k:8', 'k:7', 'k:6', 'k:5', 'k:4', REST_SERIES_ID])
    expect(s[5].restCount).toBe(3)
    expect(s[5].cells[0].cost_cents).toBe(300 + 200 + 100)
    expect(seriesIdOf(keys, keys[6], 'key')).toBe(REST_SERIES_ID)
    expect(seriesIdOf(keys, keys[0], 'key')).toBe('k:8')
  })

  it('不足 6 把时不出「其他」；模型维度取全部模型', () => {
    const keys = rankKeys(filterByModels(makeBreakdown(), null).keys)
    expect(series(keys, 'key', 2).some((x) => x.id === REST_SERIES_ID)).toBe(false)
    const models = pivotByModel(keys, 2)
    expect(series(models, 'model', 2).map((x) => x.id)).toEqual(['m:claude-sonnet-5-5', 'm:gpt-6.1'])
  })
})

describe('kpis', () => {
  const f = filterByModels(makeBreakdown(), null)
  const keys = rankKeys(f.keys)

  it('区间合计、周期均值、峰值、主用模型、活跃密钥', () => {
    const k = kpis({ rows: keys, focusRows: keys, keys: f.keys, dim: 'key', metric: 'cost_cents', width: 2 })
    expect(k.total).toBe(2034)
    expect(k.focusTotal).toBe(2034)
    expect(k.focusCols).toEqual([1234, 800])
    expect(k.avg).toBe(1017)
    expect(k.peakIndex).toBe(0)
    expect(k.peakValue).toBe(1234)
    expect(k.topModel?.model).toBe('claude-sonnet-5-5')
    expect(k.topModel?.share).toBeCloseTo((1500 / 2034) * 100)
    expect(k.topModel?.count).toBe(2)
    // #33 闲置不算活跃；#9 已删除但有免费请求算活跃
    expect(k.activeKeys).toBe(3)
    expect(k.totalKeys).toBe(4)
  })

  it('聚焦后数字改为聚焦项的；活跃密钥不随聚焦', () => {
    const k15 = keys.find((k) => k.keyId === 15)!
    const k = kpis({ rows: keys, focusRows: [k15], keys: f.keys, dim: 'key', metric: 'cost_cents', width: 2 })
    expect(k.focusTotal).toBe(300)
    expect(k.peakIndex).toBe(1)
    expect(k.topModel?.model).toBe('gpt-6.1')
    expect(k.topModel?.share).toBe(100)
    expect(k.activeKeys).toBe(3)
  })

  it('主用模型按当前指标取值', () => {
    const k = kpis({ rows: keys, focusRows: keys, keys: f.keys, dim: 'key', metric: 'requests', width: 2 })
    expect(k.topModel?.model).toBe('claude-sonnet-5-5')
    expect(k.topModel?.value).toBe(53)
  })

  it('全零时没有峰值、没有主用模型', () => {
    const r = makeBreakdown({ rows: [makeBreakdown().rows[3]], period_totals: [M(0, 0, 0), M(0, 0, 0)], grand_total: M(0, 0, 0) })
    const ff = filterByModels(r, null)
    const k = kpis({ rows: ff.keys, focusRows: ff.keys, keys: ff.keys, dim: 'key', metric: 'cost_cents', width: 2 })
    expect(k.peakIndex).toBe(-1)
    expect(k.topModel).toBeNull()
    expect(k.activeKeys).toBe(0)
  })
})

describe('periodLabel / crossesYear', () => {
  const p = { key: '2026-11-02', start_date: '2026-11-05', end_date: '2026-11-08' }
  it('天 MM/DD，周 MM/DD–MM/DD（截断后的实际日期），月 YYYY年M月', () => {
    expect(periodLabel(p, 'day', { crossYear: false, monthFmt })).toBe('11/05')
    expect(periodLabel(p, 'week', { crossYear: false, monthFmt })).toBe('11/05–11/08')
    expect(periodLabel(p, 'week', { crossYear: false, short: true, monthFmt })).toBe('11/05')
    expect(periodLabel(p, 'month', { crossYear: false, monthFmt })).toBe('2026年11月')
  })
  it('跨年时写全年份', () => {
    const ps = [
      { key: '2025-12-29', start_date: '2025-12-30', end_date: '2026-01-04' },
      { key: '2026-01-05', start_date: '2026-01-05', end_date: '2026-01-06' },
    ]
    expect(crossesYear(ps)).toBe(true)
    expect(periodLabel(ps[0], 'week', { crossYear: true, monthFmt })).toBe('2025/12/30–2026/01/04')
    expect(periodLabel(ps[1], 'day', { crossYear: true, monthFmt })).toBe('2026/01/05')
    expect(crossesYear([p])).toBe(false)
  })
})

describe('incompletePeriods', () => {
  const r = makeBreakdown()
  it('start_date < cut_date 的周期不完整', () => {
    expect(incompletePeriods(r.periods, { kind: 'period_partial', cut_date: '2026-11-07' }, r.period.end_date)).toEqual([true, false])
    expect(incompletePeriods(r.periods, null, r.period.end_date)).toEqual([false, false])
  })
  it('整段越界时全部标记', () => {
    expect(incompletePeriods(r.periods, { kind: 'period_partial', cut_date: '2026-11-20' }, r.period.end_date)).toEqual([true, true])
  })
})

describe('heatAlpha / formatMetric', () => {
  it('sqrt(值/最大格)；0 与负数不着色', () => {
    expect(heatAlpha(100, 100)).toBeCloseTo(0.86)
    expect(heatAlpha(25, 100)).toBeCloseTo(0.06 + 0.8 * 0.5)
    expect(heatAlpha(0, 100)).toBe(0)
    expect(heatAlpha(-5, 100)).toBe(0)
  })
  it('金额按整数分 / 100 两位小数，零值「—」；计数千分位', () => {
    expect(formatMetric(123456, 'cost_cents')).toBe('$1,234.56')
    expect(formatMetric(0, 'cost_cents')).toBe('—')
    expect(formatMetric(0, 'cost_cents', { zeroAsDash: false })).toBe('$0.00')
    expect(formatMetric(789012, 'total_tokens')).toBe('789,012')
    expect(formatMetric(0, 'requests')).toBe('—')
    expect(formatMetric(0, 'requests', { zeroAsDash: false })).toBe('0')
  })
})

describe('quickRanges', () => {
  it('本月 / 近 30 天 / 近 3 个月', () => {
    const q = quickRanges(new Date(2026, 11, 5))
    expect(q).toEqual([
      { id: 'month', start: '2026-12-01', end: '2026-12-05' },
      { id: 'last30', start: '2026-11-06', end: '2026-12-05' },
      { id: 'last3m', start: '2026-10-01', end: '2026-12-05' },
    ])
  })
  it('跨年', () => {
    const q = quickRanges(new Date(2027, 0, 10))
    expect(q[1].start).toBe('2026-12-12')
    expect(q[2].start).toBe('2026-11-01')
  })
})
