import { describe, expect, it } from 'vitest'
import { applyClaudeCodeOnly, readClaudeCodeOnly, withClaudeCodeOnly } from '../claudeCodeOnly'

const claude = (extra?: Record<string, unknown>) => ({ platform: 'anthropic', extra })

describe('claudeCodeOnly', () => {
  it('reads the same truthy values as the backend, for Anthropic accounts only', () => {
    expect(readClaudeCodeOnly(null)).toBe(false)
    expect(readClaudeCodeOnly(claude())).toBe(false)
    expect(readClaudeCodeOnly(claude({ claude_code_only: false }))).toBe(false)
    for (const value of [true, 1, 'TRUE', '1']) {
      expect(readClaudeCodeOnly(claude({ claude_code_only: value }))).toBe(true)
    }
    expect(readClaudeCodeOnly({ platform: 'openai', extra: { claude_code_only: true } })).toBe(false)
  })

  it('writes extra on edit only when the switch changes', () => {
    const payload: Record<string, unknown> = {}
    applyClaudeCodeOnly(payload, claude({ a: 1 }), false)
    expect(payload.extra).toBeUndefined()
    applyClaudeCodeOnly(payload, { platform: 'openai', extra: {} }, true)
    expect(payload.extra).toBeUndefined()

    applyClaudeCodeOnly(payload, claude({ a: 1 }), true)
    expect(payload.extra).toEqual({ a: 1, claude_code_only: true })
  })

  it('keeps extra built by other sections and removes the key when turned off', () => {
    const payload: Record<string, unknown> = { extra: { b: 2, claude_code_only: true } }
    applyClaudeCodeOnly(payload, claude({ claude_code_only: true }), false)
    expect(payload.extra).toEqual({ b: 2 })
  })

  it('adds the key on create for Anthropic accounts only', () => {
    const payload = { platform: 'anthropic', extra: { a: 1 } }
    expect(withClaudeCodeOnly(payload, false)).toBe(payload)
    expect(withClaudeCodeOnly(payload, true).extra).toEqual({ a: 1, claude_code_only: true })
    const openai = { platform: 'openai' }
    expect(withClaudeCodeOnly(openai, true)).toBe(openai)
  })
})
