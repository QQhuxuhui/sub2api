export default {
  bodyBuffer: {
    title: '缓冲区监控',
    status: {
      ok: '正常',
      tight: '内存紧张',
      rejecting: '有请求被拒',
      unknown: '暂无数据',
      off: '未记录'
    },
    ranges: { '1h': '1 小时', '6h': '6 小时', '24h': '24 小时', '7d': '7 天' },
    allGroups: '全部分组',
    rejected: { title: '被拒请求', of: '共', none: '这段时间没有请求被拒' },
    memory: { title: '缓冲内存', used: '已用', limit: '上限' },
    groups: {
      title: '受影响的分组',
      none: '没有分组被拒',
      group: '分组',
      requests: '请求',
      rejected: '被拒',
      share: '占比',
      unknown: '未知分组'
    },
    spill: {
      title: '落盘',
      status: {
        unavailable: '不可用',
        off: '未开启',
        nogroup: '未选分组',
        tripped: '故障过多，已停用',
        slow: '磁盘慢，已暂停',
        active: '落盘中',
        standby: '待命'
      },
      saved: '省下内存',
      requests: '个请求',
      reset: '恢复',
      addGroup: '添加分组'
    },
    more: {
      title: '更多指标',
      record: '记录统计数据',
      stopTitle: '停止记录？',
      stopMessage: '停止后这个页面不再有新数据。'
    },
    charts: { memory: '内存明细', reject: '各大小被拒比例', wait: '等上游响应', retry: '重试成功率', spill: '落盘次数' },
    series: {
      budget: '缓冲',
      heap: 'Go 堆',
      container: '容器',
      le1m: '≤1MB',
      le5m: '1–5MB',
      gt5m: '>5MB',
      p50: 'P50',
      p90: 'P90',
      released: '落盘',
      readbacks: '读回',
      faults: '故障'
    },
    badges: { global: '全局', http: 'HTTP', samples: '样本', missing: '缺测', unknownSize: '未知大小' },
    empty: '暂无数据',
    incomplete: '不完整'
  }
}
