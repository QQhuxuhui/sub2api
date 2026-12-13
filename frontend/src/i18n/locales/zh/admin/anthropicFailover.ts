export default {
  anthropicFailover: {
    saved: '已保存',
    failed: '操作失败',
    cacheFill: {
      title: '缓存断点兜底',
      hint: '请求的 messages 和顶层都没有 cache_control 时，在最后一条消息补一个断点；上游拒绝则去掉重发。仅 API Key 账号、非透传、/v1/messages。',
      modes: { off: '关', observe: '观察', apply: '生效' },
      group: '分组',
      mode: '模式',
      filters: '名单',
      userIds: '用户 ID',
      apiKeyIds: '令牌 ID',
      idsPlaceholder: '留空不限，逗号或换行分隔',
      invalidIds: '名单只能填正整数 ID',
      empty: '没有 Anthropic 分组'
    }
  }
}
