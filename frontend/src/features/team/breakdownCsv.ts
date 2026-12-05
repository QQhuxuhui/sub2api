// 周期明细 CSV（长格式六列）。内容与文件名都只取自响应与当前模型筛选，不读日期控件。

import { denseCells, incompletePeriods } from './breakdownModel'
import type { TeamBreakdownResponse } from './types'

export const BREAKDOWN_CSV_HEADER = ['令牌', '模型', '周期', '费用', '请求数', 'Token'] as const
const INCOMPLETE_SUFFIX = '（仅含留存记录）'
const DELETED_SUFFIX = '（已删除）'

/**
 * 文本值转义，规则同 UsageView 的 escapeCSVValue：
 * 双引号加倍；以 = + - @ \t \r 开头加 ' 前缀（防公式注入）；含逗号/引号/换行加引号。
 */
export function escapeCsvText(value: string): string {
  const escaped = value.replace(/"/g, '""')
  if (value === '-') return value
  if (/^[=+\-@\t\r]/.test(value)) return `"'${escaped}"`
  if (/[,"\n\r]/.test(value)) return `"${escaped}"`
  return value
}

/** 整数分 → 两位小数（负数保留负号，不加公式前缀） */
export function centsToCsv(cents: number): string {
  return (cents / 100).toFixed(2)
}

export function buildBreakdownCsv(resp: TeamBreakdownResponse, selectedModels: ReadonlySet<string> | null): string {
  const periods = resp.periods
  const incomplete = incompletePeriods(periods, resp.retention_warning, resp.period.end_date)
  const periodText = periods.map((p, i) => {
    const base = resp.granularity === 'day' ? p.start_date : `${p.start_date}~${p.end_date}`
    return incomplete[i] ? base + INCOMPLETE_SUFFIX : base
  })

  const lines: string[] = [BREAKDOWN_CSV_HEADER.join(',')]
  const push = (key: string, model: string, i: number, cost: number, req: number, tok: number) => {
    lines.push([escapeCsvText(key), escapeCsvText(model), escapeCsvText(periodText[i]), centsToCsv(cost), String(req), String(tok)].join(','))
  }

  for (const r of resp.rows) {
    const keyText = `${r.name} (#${r.api_key_id})` + (r.deleted ? DELETED_SUFFIX : '')
    if (r.models.length === 0) {
      // 区间内无日志的令牌：每个周期一行、模型列为空
      periods.forEach((_, i) => push(keyText, '', i, 0, 0, 0))
      continue
    }
    for (const m of r.models) {
      if (selectedModels && !selectedModels.has(m.model)) continue
      denseCells(m.cells, periods).forEach((c, i) =>
        push(keyText, m.model, i, c.cost_cents, c.requests, c.total_tokens),
      )
    }
  }
  return '\uFEFF' + lines.join('\n') + '\n'
}

export function breakdownCsvFilename(resp: TeamBreakdownResponse): string {
  return `team-usage-${resp.granularity}-${resp.period.start_date}_${resp.period.end_date}.csv`
}
