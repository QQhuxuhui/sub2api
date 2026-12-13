import { beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import AllowPrefixCard from '../AllowPrefixCard.vue'
import { allowPrefixAcceptable, allowPrefixChars, allowPrefixRawChars, normalizeAllowPrefix } from '../allowPrefix'

const api = vi.hoisted(() => ({ listAllowPrefixes: vi.fn(), createAllowPrefix: vi.fn(), setAllowPrefixEnabled: vi.fn(), deleteAllowPrefix: vi.fn() }))
const toast = vi.hoisted(() => ({ showSuccess: vi.fn(), showError: vi.fn() }))

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({ t: (key: string, params?: Record<string, unknown>) => (params ? `${key}:${JSON.stringify(params)}` : key) }),
  }
})
vi.mock('@/api/admin/intentRouters', () => ({ intentRoutersAPI: api, default: api }))
vi.mock('@/stores/app', () => ({ useAppStore: () => toast }))

const OPENING = 'Be concise; no restatement of the task. Create one genuinely hard question'

function row(id: number, enabled = true, hits = 0) {
  return { id, prefix: `${OPENING} ${id}`, normalized_prefix: `${OPENING} ${id}`.toLowerCase(), enabled, hit_count: hits, created_at: '2026-12-13T00:00:00Z', updated_at: '2026-12-13T00:00:00Z' }
}

function apiError(reason: string, status = 400) {
  return { status, reason, message: `msg:${reason}` }
}

async function mountCard() {
  const wrapper = mount(AllowPrefixCard, { global: { stubs: { teleport: true } } })
  await flushPromises()
  return wrapper
}

describe('allow prefix counting, the way the server counts', () => {
  it('lowercases, trims and collapses whitespace, keeping digits and punctuation', () => {
    expect(normalizeAllowPrefix('  Be  Concise;\n\tNO　restatement \u0085 ')).toBe('be concise; no restatement')
    expect(normalizeAllowPrefix('Seconds 0..11, ID 7Q2K')).toBe('seconds 0..11, id 7q2k')
    expect(normalizeAllowPrefix(' \n\t ')).toBe('')
  })

  it('counts code points of the normalized text for the minimum', () => {
    expect(allowPrefixChars('汉'.repeat(19) + '     ')).toBe(19) // trailing spaces do not count
    expect(allowPrefixAcceptable('汉'.repeat(19) + '     ')).toBe(false)
    expect(allowPrefixChars('汉'.repeat(19) + '😀')).toBe(20) // an emoji is one character
    expect(allowPrefixAcceptable('汉'.repeat(19) + '😀')).toBe(true)
    expect(allowPrefixChars('汉'.repeat(18) + 'İ')).toBe(19) // İ stays one character
    expect(allowPrefixChars('a  b  c  d  e  f  g  h  i  j')).toBe(19)
    expect(allowPrefixChars('a\u0085b')).toBe(3) // U+0085 is whitespace
  })

  it('counts code points of the trimmed original for the maximum', () => {
    expect(allowPrefixRawChars('  ' + '汉'.repeat(512) + '\n')).toBe(512)
    expect(allowPrefixAcceptable('  ' + '汉'.repeat(512) + '\n')).toBe(true)
    expect(allowPrefixAcceptable('汉'.repeat(513))).toBe(false)
  })
})

describe('AllowPrefixCard', () => {
  beforeEach(() => {
    Object.values(api).forEach((fn) => fn.mockReset())
    Object.values(toast).forEach((fn) => fn.mockReset())
    api.listAllowPrefixes.mockResolvedValue({ data: { items: [row(2, true, 12345), row(1, false, 7)], limit: 200 } })
  })

  it('lists entries with their hit counts and reports how many are enabled', async () => {
    const wrapper = await mountCard()
    expect(wrapper.get('[data-test="allow-prefix-count"]').text()).toBe('2/200')
    expect(wrapper.get('[data-test="allow-prefix-row-2"]').text()).toContain(`${OPENING} 2`)
    expect(wrapper.get('[data-test="allow-prefix-hits-2"]').text()).toBe((12345).toLocaleString())
    expect(wrapper.get('[data-test="allow-prefix-toggle-2"]').attributes('aria-checked')).toBe('true')
    expect(wrapper.get('[data-test="allow-prefix-toggle-1"]').attributes('aria-checked')).toBe('false')
    expect(wrapper.emitted('enabled-count')).toEqual([[1]])
  })

  it('shows an empty state, and a load failure without reporting a count', async () => {
    api.listAllowPrefixes.mockResolvedValue({ data: { items: [], limit: 200 } })
    const empty = await mountCard()
    expect(empty.find('[data-test="allow-prefix-empty"]').exists()).toBe(true)
    expect(empty.emitted('enabled-count')).toEqual([[0]])

    api.listAllowPrefixes.mockRejectedValue(apiError('INTENT_ALLOW_PREFIX_UNAVAILABLE', 503))
    const failed = await mountCard()
    expect(failed.get('[data-test="allow-prefix-error"]').text()).toContain('intentRouter.errors.INTENT_ALLOW_PREFIX_UNAVAILABLE')
    expect(failed.emitted('enabled-count')).toBeUndefined()
  })

  it('only offers to add what the server would accept, then adds and reloads', async () => {
    const wrapper = await mountCard()
    const add = () => wrapper.get('[data-test="allow-prefix-add"]')
    expect(add().attributes('disabled')).toBeDefined()

    await wrapper.get('[data-test="allow-prefix-input"]').setValue('汉'.repeat(19) + '    ')
    expect(add().attributes('disabled')).toBeDefined()
    expect(wrapper.get('[data-test="allow-prefix-chars"]').text()).toContain('"n":19')

    await wrapper.get('[data-test="allow-prefix-input"]').setValue(`  ${OPENING}  `)
    expect(add().attributes('disabled')).toBeUndefined()
    api.createAllowPrefix.mockResolvedValue({ data: row(3) })
    api.listAllowPrefixes.mockResolvedValue({ data: { items: [row(3), row(2, true, 12345), row(1, false, 7)], limit: 200 } })
    await add().trigger('click')
    await flushPromises()
    expect(api.createAllowPrefix).toHaveBeenCalledWith(`  ${OPENING}  `)
    expect(toast.showSuccess).toHaveBeenCalledWith('intentRouter.allow.added')
    expect((wrapper.get('[data-test="allow-prefix-input"]').element as HTMLTextAreaElement).value).toBe('')
    expect(wrapper.find('[data-test="allow-prefix-row-3"]').exists()).toBe(true)
    expect(wrapper.emitted('enabled-count')?.at(-1)).toEqual([2])
  })

  it('keeps the draft and names the problem when the server refuses', async () => {
    const wrapper = await mountCard()
    await wrapper.get('[data-test="allow-prefix-input"]').setValue(OPENING)
    api.createAllowPrefix.mockRejectedValue(apiError('INTENT_ALLOW_PREFIX_DUPLICATE', 409))
    await wrapper.get('[data-test="allow-prefix-add"]').trigger('click')
    await flushPromises()
    expect(toast.showError).toHaveBeenCalledWith('intentRouter.errors.INTENT_ALLOW_PREFIX_DUPLICATE:{}')
    expect((wrapper.get('[data-test="allow-prefix-input"]').element as HTMLTextAreaElement).value).toBe(OPENING)
  })

  it('treats "saved, not applied yet" as saved: says so, clears the draft, reloads', async () => {
    const wrapper = await mountCard()
    await wrapper.get('[data-test="allow-prefix-input"]').setValue(OPENING)
    api.createAllowPrefix.mockRejectedValue(apiError('INTENT_ALLOW_PREFIX_SAVED_NOT_APPLIED', 503))
    await wrapper.get('[data-test="allow-prefix-add"]').trigger('click')
    await flushPromises()
    expect(toast.showError).toHaveBeenCalledWith('intentRouter.errors.INTENT_ALLOW_PREFIX_SAVED_NOT_APPLIED')
    expect((wrapper.get('[data-test="allow-prefix-input"]').element as HTMLTextAreaElement).value).toBe('')
    expect(api.listAllowPrefixes).toHaveBeenCalledTimes(2)
  })

  it('refuses to add once the list is full', async () => {
    api.listAllowPrefixes.mockResolvedValue({ data: { items: [row(2), row(1)], limit: 2 } })
    const wrapper = await mountCard()
    await wrapper.get('[data-test="allow-prefix-input"]').setValue(OPENING)
    expect(wrapper.get('[data-test="allow-prefix-add"]').attributes('disabled')).toBeDefined()
  })

  it('switches an entry off and on', async () => {
    const wrapper = await mountCard()
    api.setAllowPrefixEnabled.mockResolvedValue({ data: row(2, false) })
    api.listAllowPrefixes.mockResolvedValue({ data: { items: [row(2, false, 12345), row(1, false, 7)], limit: 200 } })
    await wrapper.get('[data-test="allow-prefix-toggle-2"]').trigger('click')
    await flushPromises()
    expect(api.setAllowPrefixEnabled).toHaveBeenCalledWith(2, false)
    expect(toast.showSuccess).toHaveBeenCalledWith('intentRouter.allow.switchedOff')
    expect(wrapper.emitted('enabled-count')?.at(-1)).toEqual([0])

    await wrapper.get('[data-test="allow-prefix-toggle-1"]').trigger('click')
    await flushPromises()
    expect(api.setAllowPrefixEnabled).toHaveBeenLastCalledWith(1, true)
  })

  it('deletes only after the confirmation', async () => {
    const wrapper = await mountCard()
    await wrapper.get('[data-test="allow-prefix-delete-2"]').trigger('click')
    expect(api.deleteAllowPrefix).not.toHaveBeenCalled()
    const dialog = wrapper.getComponent({ name: 'ConfirmDialog' })
    expect(dialog.props('show')).toBe(true)

    dialog.vm.$emit('cancel')
    await flushPromises()
    expect(api.deleteAllowPrefix).not.toHaveBeenCalled()

    await wrapper.get('[data-test="allow-prefix-delete-2"]').trigger('click')
    api.deleteAllowPrefix.mockResolvedValue({ data: { deleted: true } })
    api.listAllowPrefixes.mockResolvedValue({ data: { items: [row(1, false, 7)], limit: 200 } })
    wrapper.getComponent({ name: 'ConfirmDialog' }).vm.$emit('confirm')
    await flushPromises()
    expect(api.deleteAllowPrefix).toHaveBeenCalledWith(2)
    expect(wrapper.find('[data-test="allow-prefix-row-2"]').exists()).toBe(false)
    expect(toast.showSuccess).toHaveBeenCalledWith('intentRouter.allow.deleted')
  })

  it('refreshes on demand', async () => {
    const wrapper = await mountCard()
    api.listAllowPrefixes.mockResolvedValue({ data: { items: [row(2, true, 20000), row(1, false, 7)], limit: 200 } })
    await wrapper.get('[data-test="allow-prefix-refresh"]').trigger('click')
    await flushPromises()
    expect(wrapper.get('[data-test="allow-prefix-hits-2"]').text()).toBe((20000).toLocaleString())
  })
})
