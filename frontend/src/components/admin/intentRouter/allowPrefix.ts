// Counting an allow prefix the way the server does (intent_route_allow_prefix.go):
// lowercase code point by code point, trim, collapse each run of whitespace
// into one space, then count code points. The server decides; this only keeps
// the add button from offering what it would refuse.

export const ALLOW_PREFIX_MIN_CHARS = 20
export const ALLOW_PREFIX_MAX_CHARS = 512

// Go's unicode.IsSpace.
const GO_SPACE = new Set<number>([
  0x09, 0x0a, 0x0b, 0x0c, 0x0d, 0x20, 0x85, 0xa0, 0x1680,
  0x2000, 0x2001, 0x2002, 0x2003, 0x2004, 0x2005, 0x2006, 0x2007, 0x2008, 0x2009, 0x200a,
  0x2028, 0x2029, 0x202f, 0x205f, 0x3000,
])

function isSpace(ch: string) {
  return GO_SPACE.has(ch.codePointAt(0) ?? -1)
}

// Go lowercases one code point to one code point; where JavaScript would
// expand it (İ), the original is kept so the count stays the same.
function lower(ch: string) {
  const l = ch.toLowerCase()
  return Array.from(l).length === 1 ? l : ch
}

export function normalizeAllowPrefix(text: string): string {
  let out = ''
  let pendingSpace = false
  for (const ch of text) {
    if (isSpace(ch)) {
      pendingSpace = out !== ''
      continue
    }
    if (pendingSpace) {
      out += ' '
      pendingSpace = false
    }
    out += lower(ch)
  }
  return out
}

/** Code points of the normalized text: what the 20-character minimum counts. */
export function allowPrefixChars(text: string): number {
  return Array.from(normalizeAllowPrefix(text)).length
}

/** Code points of the trimmed original: what the 512-character maximum counts. */
export function allowPrefixRawChars(text: string): number {
  const chars = Array.from(text)
  let start = 0
  let end = chars.length
  while (start < end && isSpace(chars[start])) start++
  while (end > start && isSpace(chars[end - 1])) end--
  return end - start
}

export function allowPrefixAcceptable(text: string): boolean {
  return allowPrefixChars(text) >= ALLOW_PREFIX_MIN_CHARS && allowPrefixRawChars(text) <= ALLOW_PREFIX_MAX_CHARS
}
