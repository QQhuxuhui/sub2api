export default {
  bodyBuffer: {
    title: '请求体缓冲',
    toggle: '采集',
    ranges: { '1h': '1 小时', '6h': '6 小时', '24h': '24 小时', '7d': '7 天' },
    allGroups: '全部分组',
    tiles: { budget: '预算占用', heap: 'Go 堆', container: '容器内存', largeReject: '大请求被拒' },
    charts: { memory: '内存', reject: '被拒比例', wait: '等上游响应', retry: '重试成功率' },
    series: {
      budget: '预算',
      heap: 'Go 堆',
      container: '容器',
      le1m: '≤1MB',
      le5m: '1–5MB',
      gt5m: '>5MB',
      p50: 'P50',
      p90: 'P90'
    },
    badges: { global: '全局', http: 'HTTP', samples: '样本', missing: '缺测', unknownSize: '未知大小' },
    empty: '暂无数据',
    incomplete: '不完整'
  }
}
