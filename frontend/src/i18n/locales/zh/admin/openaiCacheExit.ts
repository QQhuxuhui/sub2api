export default {
  openaiCacheExit: {
    title: '出口缓存模拟',
    hint: '开启后，Responses 请求的展示与计费缓存只按请求本身与会话间隔计算，与上游账号无关；账号级、按用户、上游无缓存加码、切号平滑在这些请求上不再生效。',
    allGroups: '所有分组',
    groupsN: '{n} 个分组',
    expand: '设置',
    collapse: '收起',
    longer: '更久',
    unknown: '间隔未知',
    unknownHint: '首次见到的会话、超过 24 小时或读取失败时使用',
    invalid: '间隔需递增、比例在 0~100 之间',
    takenOver: '已由出口模拟接管',
    floor: '不低于上游真实值',
    floorHint: '关闭时以模拟值为准，可低于上游'
  }
}
