import type { TeamBreakdownMetrics, TeamBreakdownResponse } from '../types'

export const M = (cost_cents: number, requests: number, total_tokens: number): TeamBreakdownMetrics => ({
  cost_cents,
  requests,
  total_tokens,
})

/**
 * 周粒度两列：首列截断为 11-05~11-08，次列 11-09~11-15。
 * - #12 研发：sonnet 两周 + gpt 第一周（令牌格 = Σ 模型格）
 * - #15 客服：只有 gpt 第二周
 * - #9 旧 CI：已删除，只有免费请求（费用 0）
 * - #33 备用：闲置，cells {}、models []
 */
export function makeBreakdown(over: Partial<TeamBreakdownResponse> = {}): TeamBreakdownResponse {
  return {
    period: { start_date: '2026-11-05', end_date: '2026-11-15', timezone: 'Asia/Shanghai' },
    granularity: 'week',
    periods: [
      { key: '2026-11-02', start_date: '2026-11-05', end_date: '2026-11-08' },
      { key: '2026-11-09', start_date: '2026-11-09', end_date: '2026-11-15' },
    ],
    rows: [
      {
        api_key_id: 9,
        name: '旧 CI',
        masked_key: null,
        deleted: true,
        cells: { '2026-11-02': M(0, 3, 300) },
        total: M(0, 3, 300),
        models: [{ model: 'claude-sonnet-5-5', cells: { '2026-11-02': M(0, 3, 300) }, total: M(0, 3, 300) }],
      },
      {
        api_key_id: 12,
        name: '研发',
        masked_key: 'sk-abc...wxyz',
        deleted: false,
        cells: { '2026-11-02': M(1234, 56, 789012), '2026-11-09': M(500, 10, 100000) },
        total: M(1734, 66, 889012),
        models: [
          {
            model: 'claude-sonnet-5-5',
            cells: { '2026-11-02': M(1000, 40, 600000), '2026-11-09': M(500, 10, 100000) },
            total: M(1500, 50, 700000),
          },
          { model: 'gpt-6.1', cells: { '2026-11-02': M(234, 16, 189012) }, total: M(234, 16, 189012) },
        ],
      },
      {
        api_key_id: 15,
        name: '客服',
        masked_key: 'sk-def...0000',
        deleted: false,
        cells: { '2026-11-09': M(300, 5, 5000) },
        total: M(300, 5, 5000),
        models: [{ model: 'gpt-6.1', cells: { '2026-11-09': M(300, 5, 5000) }, total: M(300, 5, 5000) }],
      },
      { api_key_id: 33, name: '备用', masked_key: 'sk-ghi...1111', deleted: false, cells: {}, total: M(0, 0, 0), models: [] },
    ],
    period_totals: [M(1234, 59, 789312), M(800, 15, 105000)],
    grand_total: M(2034, 74, 894312),
    retention_warning: null,
    ...over,
  }
}
