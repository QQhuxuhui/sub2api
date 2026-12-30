// 账号「仅限 Claude Code 客户端」开关(extra.claude_code_only)的读写，只对 Anthropic 账号生效。
// 后端真值：true / "true" / "1" / 1；前端只写 true 或删除该键。

export const CLAUDE_CODE_ONLY_KEY = 'claude_code_only'

interface AccountLike {
  platform?: string
  extra?: unknown
}

export function readClaudeCodeOnly(account: AccountLike | null | undefined): boolean {
  if (account?.platform !== 'anthropic' || !account.extra || typeof account.extra !== 'object') return false
  const value = (account.extra as Record<string, unknown>)[CLAUDE_CODE_ONLY_KEY]
  if (value === true || value === 1) return true
  if (typeof value === 'string') return ['true', 't', '1'].includes(value.trim().toLowerCase())
  return false
}

// 编辑：只在开关有变化时写回 extra，避免用弹窗打开时的快照覆盖运行态键。
export function applyClaudeCodeOnly(
  updatePayload: Record<string, unknown>,
  account: AccountLike,
  next: boolean
): void {
  if (account.platform !== 'anthropic' || readClaudeCodeOnly(account) === next) return
  const newExtra: Record<string, unknown> = {
    ...((updatePayload.extra || account.extra || {}) as Record<string, unknown>)
  }
  if (next) {
    newExtra[CLAUDE_CODE_ONLY_KEY] = true
  } else {
    delete newExtra[CLAUDE_CODE_ONLY_KEY]
  }
  updatePayload.extra = newExtra
}

// 新建：开启且为 Anthropic 账号时写入，否则原样返回。
export function withClaudeCodeOnly<T extends { platform: string; extra?: Record<string, unknown> }>(
  payload: T,
  enabled: boolean
): T {
  if (!enabled || payload.platform !== 'anthropic') return payload
  return { ...payload, extra: { ...(payload.extra || {}), [CLAUDE_CODE_ONLY_KEY]: true } }
}
