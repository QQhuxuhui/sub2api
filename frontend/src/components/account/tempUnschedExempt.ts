// 账号「永不临时下线」开关(extra.temp_unschedulable_exempt)的读写。
// 后端真值：true / "true" / "1" / 1；前端只写 true 或删除该键。

export const TEMP_UNSCHED_EXEMPT_KEY = 'temp_unschedulable_exempt'

export function readTempUnschedExempt(extra: unknown): boolean {
  if (!extra || typeof extra !== 'object') return false
  const value = (extra as Record<string, unknown>)[TEMP_UNSCHED_EXEMPT_KEY]
  if (value === true || value === 1) return true
  if (typeof value === 'string') return ['true', 't', '1'].includes(value.trim().toLowerCase())
  return false
}

// 只在开关有变化时写回 extra，避免用弹窗打开时的快照覆盖运行态键。
// 返回 true 表示本次把开关从关改成了开。
export function applyTempUnschedExempt(
  updatePayload: Record<string, unknown>,
  accountExtra: unknown,
  next: boolean
): boolean {
  const prev = readTempUnschedExempt(accountExtra)
  if (prev === next) return false
  const currentExtra =
    (updatePayload.extra as Record<string, unknown>) ||
    (accountExtra as Record<string, unknown>) ||
    {}
  const newExtra: Record<string, unknown> = { ...currentExtra }
  if (next) {
    newExtra[TEMP_UNSCHED_EXEMPT_KEY] = true
  } else {
    delete newExtra[TEMP_UNSCHED_EXEMPT_KEY]
  }
  updatePayload.extra = newExtra
  return next
}
