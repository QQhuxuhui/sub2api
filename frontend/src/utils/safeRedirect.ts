/**
 * Shared post-login redirect sanitizer.
 *
 * Only same-origin, path-absolute redirects are accepted. Everything else
 * (external sites, protocol-relative `//host`, backslashes, control characters,
 * non-string / repeated query values) falls back to `fallback`.
 *
 * Password login and every OAuth callback / completion view use this function
 * so the same `redirect` value resolves identically regardless of login method.
 * A legitimate `/external-login?nonce=...` is preserved as-is.
 */

// eslint-disable-next-line no-control-regex
const CONTROL_CHARS = /[\u0000-\u001F\u007F]/

function currentOrigin(): string | null {
  try {
    if (typeof window !== 'undefined' && window.location?.origin && window.location.origin !== 'null') {
      return window.location.origin
    }
  } catch {
    // ignore
  }
  return null
}

export function sanitizeRedirectPath(value: unknown, fallback = '/dashboard'): string {
  if (typeof value !== 'string' || value === '') return fallback
  if (!value.startsWith('/') || value.startsWith('//')) return fallback
  if (value.includes('\\')) return fallback
  if (CONTROL_CHARS.test(value)) return fallback

  const origin = currentOrigin() ?? 'http://localhost'
  let parsed: URL
  try {
    parsed = new URL(value, origin)
  } catch {
    return fallback
  }
  if (parsed.origin !== origin) return fallback
  // Dot-segment normalization can turn `/./\/evil` style input into `//evil`.
  if (!parsed.pathname.startsWith('/') || parsed.pathname.startsWith('//')) return fallback

  return parsed.pathname + parsed.search + parsed.hash
}

/** nonce issued by the external system: 43-char base64url (32 random bytes, unpadded). */
export const EXTERNAL_LOGIN_NONCE_PATTERN = /^[A-Za-z0-9_-]{43}$/

/** Returns the nonce if `value` is exactly one valid nonce string, otherwise null. */
export function readExternalLoginNonce(value: unknown): string | null {
  if (typeof value !== 'string') return null
  return EXTERNAL_LOGIN_NONCE_PATTERN.test(value) ? value : null
}

export const EXTERNAL_LOGIN_PATH = '/external-login'

/** Builds `/external-login?nonce=<nonce>` from an already-validated nonce. */
export function buildExternalLoginPath(nonce: string): string {
  return `${EXTERNAL_LOGIN_PATH}?nonce=${encodeURIComponent(nonce)}`
}

/** `/login?redirect=<encoded /external-login?nonce=...>` for a validated nonce. */
export function buildExternalLoginLoginRedirect(nonce: string): string {
  return `/login?redirect=${encodeURIComponent(buildExternalLoginPath(nonce))}`
}
