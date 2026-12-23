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
      cacheFill: '缓存兜底',
      sessionMerge: '会话归并',
      stickyMagnet: '优先回流',
      openaiStickyMagnet: 'OpenAI 优先回流'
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
    openaiStickyMagnet: {
      title: 'OpenAI 优先回流',
      hint: '会话粘在低优先级号上、而高优先级（数字小）号有空位且近期失败率不高时，把会话迁回；同一会话冷却期内只迁一次。仅 OpenAI 分组、旧调度（高级调度器关闭时），WS 与带 previous_response_id 的请求不迁。',
      empty: '没有 OpenAI 分组'
    },
    stickyMagnet: {
      title: '优先级磁性',
      hint: '会话尽量留在、并回到高优先级（数字小）的号：换号不改绑仍可调度的原号；高优先级号有空位时把会话迁回，同一会话冷却期内只迁一次。仅 Anthropic 分组的 /v1/messages。',
      modes: { off: '关', observe: '观察', apply: '生效' },
      mode: '模式',
      filters: '参数',
      userIds: '用户 ID',
      idsPlaceholder: '留空=全组，逗号或换行分隔',
      cooldown: '冷却（分钟）',
      threshold: '负载阈值（%）',
      invalidIds: '名单只能填正整数 ID',
      invalidNumber: '冷却 1~240 分钟，阈值 1~100',
      empty: '没有 Anthropic 分组'
    },
    sessionMerge: {
      title: '无会话请求归并',
      hint: '没带会话的请求（无 metadata.user_id、空值或纯 hex）改写为少量稳定的 Claude Code 会话，减少上游号商的会话占用。带会话、claude-cli、会话头的请求不动。仅 API Key 账号、非透传、/v1/messages；注入后失败的请求后续一律发原文。',
      instanceHint: '统计按进程计：实例 · 配置标识',
      pendingHint: '已保存的新配置标识；该实例尚未加载，约 30 秒内生效',
      statsUnavailable: '统计暂不可用',
      groupsUnavailable: '分组列表暂不可用，仅显示已配置的分组',
      inflight: '在途',
      modes: { off: '关', observe: '观察', apply: '生效' },
      mode: '模式',
      filters: '范围',
      userIds: '用户 ID',
      apiKeyIds: '令牌 ID',
      uaPrefixes: 'UA 前缀',
      idsPlaceholder: '留空不限，逗号或换行分隔',
      uaPlaceholder: '每行一个，如 ReactorNetty/；留空不限',
      windowMinutes: '窗口(分钟)',
      buckets: '桶数',
      invalidIds: '名单只能填正整数 ID',
      invalidPrefixes: 'UA 前缀不能有空行',
      empty: '没有 Anthropic 分组',
      stats: {
        window: '窗口',
        eligible: '候选',
        skipped: '跳过',
        outbound: '出站',
        applied: '已改写',
        seeds: '来源数',
        sessions: '会话数',
        failRate: '注入失败率',
        okRate: '成功率(在途)'
      }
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
