import { describe, expect, it } from 'vitest'

import {
  buildExternalLoginLoginRedirect,
  readExternalLoginNonce,
  sanitizeRedirectPath,
} from '@/utils/safeRedirect'

const NONCE = 'abcdefghijklmnopqrstuvwxyzABCDEFGHIJK-_0123'

describe('sanitizeRedirectPath', () => {
  it('keeps same-origin paths with query and hash', () => {
    expect(sanitizeRedirectPath('/keys')).toBe('/keys')
    expect(sanitizeRedirectPath('/usage?page=2#top')).toBe('/usage?page=2#top')
  })

  it('preserves a legitimate external-login nonce redirect as-is', () => {
    const path = `/external-login?nonce=${NONCE}`
    expect(NONCE).toHaveLength(43)
    expect(sanitizeRedirectPath(path)).toBe(path)
  })

  it.each([
    ['external absolute URL', 'https://evil.example/'],
    ['protocol-relative', '//evil.example/path'],
    ['backslash host', '/\\evil.example'],
    ['backslash anywhere', '/foo\\bar'],
    ['relative path', 'dashboard'],
    ['javascript scheme', 'javascript:alert(1)'],
    ['newline', '/foo\nbar'],
    ['carriage return', '/foo\rbar'],
    ['tab', '/foo\tbar'],
    ['NUL', '/foo\u0000bar'],
    ['DEL', '/foo\u007fbar'],
    ['empty string', ''],
  ])('falls back for %s', (_name, value) => {
    expect(sanitizeRedirectPath(value)).toBe('/dashboard')
  })

  it('rejects paths that normalize to a protocol-relative pathname via dot segments', () => {
    expect(sanitizeRedirectPath('/.//evil.example/x')).toBe('/dashboard')
    expect(sanitizeRedirectPath('/a/..//evil.example')).toBe('/dashboard')
  })

  it('normalizes harmless dot segments', () => {
    expect(sanitizeRedirectPath('/a/../keys')).toBe('/keys')
  })

  it('only accepts a single string value', () => {
    expect(sanitizeRedirectPath(['/keys', '/usage'])).toBe('/dashboard')
    expect(sanitizeRedirectPath(undefined)).toBe('/dashboard')
    expect(sanitizeRedirectPath(null)).toBe('/dashboard')
    expect(sanitizeRedirectPath(42)).toBe('/dashboard')
  })

  it('uses the caller-provided fallback', () => {
    expect(sanitizeRedirectPath('//evil.example', '/profile')).toBe('/profile')
    expect(sanitizeRedirectPath('/keys', '/profile')).toBe('/keys')
  })
})

describe('external login nonce helpers', () => {
  it('accepts exactly 43 base64url characters', () => {
    expect(readExternalLoginNonce(NONCE)).toBe(NONCE)
    expect(readExternalLoginNonce('a'.repeat(42))).toBeNull()
    expect(readExternalLoginNonce('a'.repeat(44))).toBeNull()
    expect(readExternalLoginNonce(`${'a'.repeat(42)}+`)).toBeNull()
    expect(readExternalLoginNonce(`${'a'.repeat(42)}/`)).toBeNull()
    expect(readExternalLoginNonce(`${'a'.repeat(42)}=`)).toBeNull()
    expect(readExternalLoginNonce([NONCE, NONCE])).toBeNull()
    expect(readExternalLoginNonce(undefined)).toBeNull()
  })

  it('builds the login redirect from the nonce only', () => {
    expect(buildExternalLoginLoginRedirect(NONCE)).toBe(
      `/login?redirect=${encodeURIComponent(`/external-login?nonce=${NONCE}`)}`,
    )
  })
})
