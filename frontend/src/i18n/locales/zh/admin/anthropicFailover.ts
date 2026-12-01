export default {
  anthropicFailover: {
    title: '换号规则',
    description: '上游报错时按规则切换账号，不惩罚账号。',
    saved: '已保存',
    failed: '操作失败',
    statsWindow: '最近 {days} 天',
    platforms: {
      aria: '平台',
      anthropic: 'Anthropic',
      openai: 'OpenAI',
      cacheFill: '缓存兜底'
    },
    groups: {
      title: '启用分组',
      empty: '没有 Anthropic 分组',
      emptyOpenai: '没有 OpenAI 分组'
    },
    limits: {
      maxRuleSwitches: '单请求最多换号',
      maxRuleSwitchesHint: '一次请求里规则最多触发几次换号（1~10）'
    },
    rules: {
      title: '规则',
      hint: '从上到下，先命中先生效。只作用于原本会直接回给客户的上游 HTTP 4xx；401/403/429 与 5xx 由既有机制换号。',
      add: '添加规则',
      empty: '还没有规则',
      enabled: '启用',
      name: '名称',
      status: '状态码',
      statusHint: '留空 = 任意 4xx；不能填 401/403/429',
      anyStatus: '任意 4xx',
      keywords: '关键字',
      keywordsPlaceholder: '每行一个，如：暂无可用渠道',
      keywordRequired: '每条规则至少要有一个关键字',
      statusOrKeywordRequired: '每条规则要有状态码或至少一个关键字',
      action: '动作',
      actionHint: '「直接返回」只停止本表匹配，错误按原样处理',
      actionFailover: '换号',
      actionReturn: '直接返回',
      hits: '命中',
      recovery: '恢复率',
      moveUp: '上移',
      moveDown: '下移'
    },
    streamRetry: {
      title: '流内失败重试',
      hint: '上游先回 200、在输出任何内容前报出清单内的错误码时自动重试：池模式账号先同号重试，用尽后换号，不惩罚账号。对全部分组生效，清空即关闭。',
      off: '已关闭',
      placeholder: '错误码，回车添加',
      invalid: '错误码只能包含 a-z、0-9、_ . -，最长 64 个字符'
    },
    stream: {
      title: '流内报错换号',
      hint: '上游只发过心跳就在流里报错时自动换号，不经过规则表'
    },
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
    },
    recent: {
      title: '最近事件',
      empty: '暂无事件',
      time: '时间',
      reason: '原因',
      status: '状态码',
      group: '分组',
      accounts: '账号链',
      result: '结果',
      recovered: '已恢复',
      failed: '失败',
      canceled: '客户端断开'
    }
  }
}
