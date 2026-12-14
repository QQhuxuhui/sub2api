import { describe, expect, it } from 'vitest'
import {
  budgetUsageRatio,
  bufferStatus,
  buildBodyBufferSeries,
  bytesToGiB,
  cellRejectRate,
  cellRejected,
  formatBucketLabel,
  formatCount,
  formatGiB,
  formatPercent,
  recentUsageRatio,
  sizesTotal,
  spillStatus,
  waitMissingCount
} from '../bodyBufferSeries'
import { GIB, cell, mem, point, pointData, recent, spillPoint, spillStatusFixture, summary } from './bodyBufferFixtures'

describe('bodyBufferSeries', () => {
  it('sums the three reject reasons and treats omitted ones as zero', () => {
    expect(cellRejected(cell(10, { ri: 1, rh: 2, rp: 3 }))).toBe(6)
    expect(cellRejected(cell(10, { rh: 2 }))).toBe(2)
    expect(cellRejected(cell(10))).toBe(0)
    expect(cellRejected(null)).toBe(0)
  })

  it('returns a null reject rate when there are no requests', () => {
    expect(cellRejectRate(cell(0))).toBeNull()
    expect(cellRejectRate(cell(0, { ri: 2 }))).toBeNull()
    expect(cellRejectRate(cell(8, { ri: 1, rp: 1 }))).toBe(0.25)
    expect(cellRejectRate(cell(8))).toBe(0)
  })

  it('converts bytes to GiB and keeps missing values missing', () => {
    expect(bytesToGiB(3 * GIB)).toBe(3)
    expect(bytesToGiB(GIB / 2)).toBe(0.5)
    expect(bytesToGiB(0)).toBe(0)
    expect(bytesToGiB(null)).toBeNull()
    expect(bytesToGiB(undefined)).toBeNull()
    expect(formatGiB(1.5 * GIB)).toBe('1.50 GiB')
    expect(formatGiB(null)).toBe('—')
    expect(formatPercent(0.1234)).toBe('12.3%')
    expect(formatPercent(null)).toBe('—')
  })

  it('maps points to series with nulls for missing buckets', () => {
    const series = buildBodyBufferSeries([point(0, pointData()), point(1, null), point(2, pointData())])

    expect(series.hasData).toBe(true)
    expect(series.buckets).toHaveLength(3)
    expect(series.memory.budget).toEqual([2, null, 2])
    expect(series.memory.heap).toEqual([4, null, 4])
    expect(series.memory.container).toEqual([6, null, 6])
    expect(series.reject.le1m).toEqual([0, null, 0])
    expect(series.reject.le5m).toEqual([10, null, 10])
    expect(series.reject.gt5m).toEqual([50, null, 50])
    expect(series.wait.p50).toEqual([1.5, null, 1.5])
    expect(series.wait.p90).toEqual([4, null, 4])
    expect(series.retry).toEqual([75, null, 75])
  })

  it('keeps null values inside a present bucket as gaps', () => {
    const data = pointData({
      sizes: { unknown: cell(0), le_1m: cell(5), le_5m: cell(0), gt_5m: cell(0, { ri: 1 }) },
      retry: { n: 0, ok: 0, fail: 0, cancel: 0, success_rate: null },
      mem: mem(GIB, null, null)
    })
    data.wait.p50_ms = null
    data.wait.p90_ms = null

    const series = buildBodyBufferSeries([point(0, data)])

    expect(series.memory.budget).toEqual([1])
    expect(series.memory.heap).toEqual([null])
    expect(series.memory.container).toEqual([null])
    expect(series.reject.le1m).toEqual([0])
    expect(series.reject.le5m).toEqual([null])
    expect(series.reject.gt5m).toEqual([null])
    expect(series.wait.p50).toEqual([null])
    expect(series.wait.p90).toEqual([null])
    expect(series.retry).toEqual([null])
  })

  it('propagates incomplete flags and reports no data when every bucket is empty', () => {
    const series = buildBodyBufferSeries([point(0, pointData(), true), point(1, pointData()), point(2, null, true)])
    expect(series.incomplete).toEqual([true, false, true])

    const empty = buildBodyBufferSeries([point(0, null), point(1, null)])
    expect(empty.hasData).toBe(false)
    expect(empty.memory.budget).toEqual([null, null])

    expect(buildBodyBufferSeries(null).buckets).toEqual([])
    expect(buildBodyBufferSeries(undefined).hasData).toBe(false)
  })

  it('derives the budget usage ratio and the wait missing count from the summary', () => {
    expect(budgetUsageRatio(summary())).toBe(0.25)
    expect(budgetUsageRatio(summary({ mem: { ...mem(GIB, null, null), budget_limit: { avg: 0, peak: 0, samples: 1 } } }))).toBeNull()
    expect(budgetUsageRatio(summary({ mem: { ...mem(GIB, null, null), budget_used: { avg: null, peak: null, samples: 0 } } }))).toBeNull()
    expect(budgetUsageRatio(null)).toBeNull()
    expect(waitMissingCount(summary())).toBe(7)
    expect(waitMissingCount(null)).toBe(0)
  })

  it('counts rejected requests per bucket and carries the buffer limit', () => {
    const series = buildBodyBufferSeries([point(0, pointData()), point(1, null)])
    expect(series.rejected).toEqual([3, null])
    expect(series.memory.limit).toEqual([8, null])
    expect(sizesTotal(pointData().sizes)).toEqual({ requests: 114, rejected: 3 })
    expect(sizesTotal(null)).toEqual({ requests: 0, rejected: 0 })
    expect(formatCount(1234567)).toBe('1,234,567')
    expect(formatCount(null)).toBe('—')
  })

  it('derives the page status from the last few minutes', () => {
    // 有请求被拒压过一切；否则缓冲内存到八成算紧张。
    expect(bufferStatus(recent({ rejected: 1, budget_used: GIB }))).toBe('rejecting')
    expect(bufferStatus(recent({ budget_used: 6.4 * GIB }))).toBe('tight')
    expect(bufferStatus(recent({ budget_used: 6.3 * GIB }))).toBe('ok')
    // 有请求但没有内存样本：照常算正常；两样都没有才是没数据。
    expect(bufferStatus(recent({ budget_used: null, budget_limit: null }))).toBe('ok')
    expect(bufferStatus(recent({ requests: 0, budget_used: null, budget_limit: null }))).toBe('unknown')
    expect(bufferStatus(null)).toBe('unknown')

    expect(recentUsageRatio(recent())).toBe(0.25)
    expect(recentUsageRatio(recent({ budget_limit: 0 }))).toBeNull()
    expect(recentUsageRatio(null)).toBeNull()
  })

  it('adds the date to axis labels only for ranges longer than a day', () => {
    const local = new Date(2026, 11, 13, 9, 5).toISOString()
    expect(formatBucketLabel(local, 60)).toBe('09:05')
    expect(formatBucketLabel(local, 1440)).toBe('09:05')
    expect(formatBucketLabel(local, 10080)).toBe('12-13 09:05')
    expect(formatBucketLabel('not-a-date', 60)).toBe('')
  })

  it('counts read-back rejections as rejected', () => {
    expect(cellRejected(cell(10, { ri: 1, rr: 2 }))).toBe(3)
  })

  it('maps spill points to series and leaves buckets without spill data as gaps', () => {
    const series = buildBodyBufferSeries([
      point(0, pointData({ spill: spillPoint(GIB, 3, 1) })),
      point(1, pointData({ spill: spillPoint(null, 2) })),
      point(2, pointData()),
      point(3, null)
    ])
    expect(series.spill.hasData).toBe(true)
    expect(series.spill.saved).toEqual([1, null, null, null])
    expect(series.spill.released).toEqual([3, 2, null, null])
    expect(series.spill.faults).toEqual([1, 0, null, null])
    expect(buildBodyBufferSeries([point(0, pointData())]).spill.hasData).toBe(false)
  })

  it('derives the spill panel status', () => {
    expect(spillStatus(null)).toBe('unavailable')
    expect(spillStatus(spillStatusFixture({ state: { component_enabled: false } }))).toBe('unavailable')
    expect(spillStatus(spillStatusFixture({ state: { available: false } }))).toBe('unavailable')
    expect(spillStatus(spillStatusFixture())).toBe('off')
    expect(spillStatus(spillStatusFixture({ enabled: true }))).toBe('nogroup')
    const on = { enabled: true, group_ids: [4] }
    expect(spillStatus(spillStatusFixture(on))).toBe('standby')
    expect(spillStatus(spillStatusFixture({ ...on, state: { watermark_on: true } }))).toBe('active')
    expect(spillStatus(spillStatusFixture({ ...on, state: { watermark_on: true, slow_state: 'paused' } }))).toBe('slow')
    expect(
      spillStatus(
        spillStatusFixture({
          ...on,
          state: { slow_state: 'paused', breaker: { tripped: true, tripped_at: null, ended: 0, faults: 3, reads: 300 } }
        })
      )
    ).toBe('tripped')
  })
})
