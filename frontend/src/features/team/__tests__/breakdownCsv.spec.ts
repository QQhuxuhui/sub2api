import { describe, expect, it } from 'vitest'
import { breakdownCsvFilename, buildBreakdownCsv, escapeCsvText } from '../breakdownCsv'
import { M, makeBreakdown } from './breakdownFixture'

const lines = (csv: string) => csv.replace(/^\uFEFF/, '').trimEnd().split('\n')

describe('buildBreakdownCsv', () => {
  it('UTF-8 BOM + 六列表头', () => {
    const csv = buildBreakdownCsv(makeBreakdown(), null)
    expect(csv.startsWith('\uFEFF')).toBe(true)
    expect(lines(csv)[0]).toBe('令牌,模型,周期,费用,请求数,Token')
  })

  it('令牌 × 模型 × 周期 一行（含零格）；闲置令牌每周期一行、模型为空；不含合计', () => {
    const l = lines(buildBreakdownCsv(makeBreakdown(), null))
    expect(l.slice(1)).toEqual([
      '旧 CI (#9)（已删除）,claude-sonnet-5-5,2026-11-05~2026-11-08,0.00,3,300',
      '旧 CI (#9)（已删除）,claude-sonnet-5-5,2026-11-09~2026-11-15,0.00,0,0',
      '研发 (#12),claude-sonnet-5-5,2026-11-05~2026-11-08,10.00,40,600000',
      '研发 (#12),claude-sonnet-5-5,2026-11-09~2026-11-15,5.00,10,100000',
      '研发 (#12),gpt-6.1,2026-11-05~2026-11-08,2.34,16,189012',
      '研发 (#12),gpt-6.1,2026-11-09~2026-11-15,0.00,0,0',
      '客服 (#15),gpt-6.1,2026-11-05~2026-11-08,0.00,0,0',
      '客服 (#15),gpt-6.1,2026-11-09~2026-11-15,3.00,5,5000',
      '备用 (#33),,2026-11-05~2026-11-08,0.00,0,0',
      '备用 (#33),,2026-11-09~2026-11-15,0.00,0,0',
    ])
    expect(l.every((x) => !x.startsWith('合计'))).toBe(true)
  })

  it('按模型筛选导出', () => {
    const l = lines(buildBreakdownCsv(makeBreakdown(), new Set(['gpt-6.1'])))
    expect(l.slice(1).every((x) => !x.includes('claude-sonnet'))).toBe(true)
    expect(l.filter((x) => x.includes('gpt-6.1')).length).toBe(4)
    // 闲置令牌仍按「无日志」输出
    expect(l.filter((x) => x.startsWith('备用')).length).toBe(2)
  })

  it('天粒度周期列是单个日期；不完整周期追加「（仅含留存记录）」，仍为六列', () => {
    const r = makeBreakdown({
      granularity: 'day',
      periods: [
        { key: '2026-11-05', start_date: '2026-11-05', end_date: '2026-11-05' },
        { key: '2026-11-06', start_date: '2026-11-06', end_date: '2026-11-06' },
      ],
      rows: [
        {
          api_key_id: 1, name: 'a', masked_key: null, deleted: false,
          cells: { '2026-11-05': M(1, 1, 1) }, total: M(1, 1, 1),
          models: [{ model: 'm', cells: { '2026-11-05': M(1, 1, 1) }, total: M(1, 1, 1) }],
        },
      ],
      retention_warning: { kind: 'period_partial', cut_date: '2026-11-06' },
    })
    const l = lines(buildBreakdownCsv(r, null))
    expect(l[1]).toBe('a (#1),m,2026-11-05（仅含留存记录）,0.01,1,1')
    expect(l[2]).toBe('a (#1),m,2026-11-06,0.00,0,0')
    expect(l[1].split(',').length).toBe(6)
  })

  it('同名令牌靠 #ID 区分；金额两位小数；负费用保留负号且不加公式前缀', () => {
    const r = makeBreakdown()
    r.rows[2].name = '研发'
    r.rows[2].models[0].cells['2026-11-09'] = M(-123, 1, 0)
    const l = lines(buildBreakdownCsv(r, null))
    expect(l).toContain('研发 (#15),gpt-6.1,2026-11-09~2026-11-15,-1.23,1,0')
    expect(l).toContain('研发 (#12),gpt-6.1,2026-11-05~2026-11-08,2.34,16,189012')
  })

  it('特殊字符与公式前缀', () => {
    const r = makeBreakdown()
    r.rows[1].name = '=cmd|"x",y'
    r.rows[2].name = 'a,"b"\nc'
    const l = buildBreakdownCsv(r, null)
    expect(l).toContain(`"'=cmd|""x"",y (#12)"`)
    expect(l).toContain(`"a,""b""\nc (#15)"`)
  })
})

describe('escapeCsvText', () => {
  it('同 UsageView 规则', () => {
    expect(escapeCsvText('plain')).toBe('plain')
    expect(escapeCsvText('a,b')).toBe('"a,b"')
    expect(escapeCsvText('say "hi"')).toBe('"say ""hi"""')
    for (const c of ['=', '+', '-', '@', '\t', '\r']) expect(escapeCsvText(c + 'x')).toBe(`"'${c}x"`)
  })
})

describe('breakdownCsvFilename', () => {
  it('team-usage-<granularity>-<start>_<end>.csv，取自响应', () => {
    expect(breakdownCsvFilename(makeBreakdown())).toBe('team-usage-week-2026-11-05_2026-11-15.csv')
  })
})
