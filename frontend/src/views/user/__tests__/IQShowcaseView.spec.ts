import { flushPromises, mount } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import IQShowcaseView from '../IQShowcaseView.vue'

const { view, cards, showError } = vi.hoisted(() => ({
  view: vi.fn(),
  cards: vi.fn(),
  showError: vi.fn(),
}))

vi.mock('@/api/iqShowcase', async (importOriginal) => {
  const actual = await importOriginal<typeof import('@/api/iqShowcase')>()
  return { ...actual, iqShowcaseAPI: { view, cards } }
})

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({ showError, showSuccess: vi.fn() }),
}))

vi.mock('vue-i18n', async (importOriginal) => {
  const actual = await importOriginal<typeof import('vue-i18n')>()
  return { ...actual, useI18n: () => ({ t: (key: string) => key }) }
})

const evilSVG = '<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script><circle r="4"/></svg>'

const measured = { model: 'gpt-x', score: 0.9, score_at: '2026-11-04T08:00:00Z', trend: [{ at: '2026-11-04T07:00:00Z', score: null }, { at: '2026-11-04T08:00:00Z', score: 0.9 }], logic_state: 'normal', svg_state: 'normal' }
const revs = { prompt_rev: 1, current_prompt_rev: 1, prompt_revs: [1] }

function groups(cardIds: number[]) {
  return {
    data: {
      groups: [
        {
          group_id: 5,
          group_name: 'speed',
          items: [{ ...measured, id: 1, title: 'pelican', cards: cardIds.map((id) => ({ id, model: 'gpt-x', created_at: '2026-11-04T08:00:00Z' })) }],
        },
      ],
      ...revs,
    },
  }
}

function mountView() {
  return mount(IQShowcaseView, {
    global: {
      stubs: {
        AppLayout: { template: '<main><slot /></main>' },
        BaseDialog: { template: '<div><slot /></div>' },
        Icon: true,
        TransitionGroup: { template: '<div><slot /></div>' },
      },
    },
  })
}

describe('IQShowcaseView', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    vi.useFakeTimers()
    cards.mockImplementation(async (ids: number[]) => ({ data: { cards: ids.map((id) => ({ id, svg: evilSVG })) } }))
  })
  afterEach(() => {
    vi.useRealTimers()
  })

  it('renders SVGs only as images, never as live markup', async () => {
    view.mockResolvedValue(groups([11, 12]))
    const wrapper = mountView()
    await flushPromises()

    const imgs = wrapper.findAll('[data-test="iq-showcase-card-11"] img')
    expect(imgs).toHaveLength(1)
    expect(imgs[0].attributes('src')).toMatch(/^data:image\/svg\+xml;base64,/)
    expect(wrapper.find('script').exists()).toBe(false)
    expect(wrapper.find('circle').exists()).toBe(false)
    expect(wrapper.text()).toContain('gpt-x')
    expect(wrapper.text()).toContain('speed')
  })

  it('polls for new cards, fetches only unseen SVGs and drops pruned ones', async () => {
    view.mockResolvedValueOnce(groups([11, 12]))
    const wrapper = mountView()
    await flushPromises()
    expect(cards).toHaveBeenCalledTimes(1)
    expect(cards).toHaveBeenLastCalledWith([11, 12])

    view.mockResolvedValueOnce(groups([13, 11]))
    await vi.advanceTimersByTimeAsync(60_000)
    await flushPromises()
    expect(cards).toHaveBeenCalledTimes(2)
    expect(cards).toHaveBeenLastCalledWith([13])
    expect(wrapper.find('[data-test="iq-showcase-card-13"]').exists()).toBe(true)
    expect(wrapper.find('[data-test="iq-showcase-card-12"]').exists()).toBe(false)
  })

  function twoGroups(firstCards: number[], opts: { dropFirst?: boolean } = {}) {
    const card = (id: number, model = 'gpt-x') => ({ id, model, created_at: '2026-11-04T08:00:00Z' })
    const first = {
      group_id: 5,
      group_name: 'speed',
      items: [
        { ...measured, id: 1, title: 'pelican', cards: firstCards.map((id) => card(id)) },
        { ...measured, id: 2, title: 'clock', score: null, score_at: null, trend: [], logic_state: 'idle', svg_state: 'idle', cards: [] },
      ],
    }
    const second = { group_id: 7, group_name: 'claude', items: [{ ...measured, id: 3, title: 'owl', model: 'claude-x', cards: [card(31, 'claude-x')] }] }
    return { data: { groups: opts.dropFirst ? [second] : [first, second], ...revs } }
  }

  it('shows every group with score, rounds, state and drawings, newest first', async () => {
    view.mockResolvedValueOnce(twoGroups([13, 12, 11]))
    const wrapper = mountView()
    await flushPromises()
    expect(wrapper.find('[data-test="iq-showcase-group-5"]').exists()).toBe(true)
    expect(wrapper.find('[data-test="iq-showcase-group-7"]').exists()).toBe(true)
    const item = wrapper.get('[data-test="iq-showcase-item-1"]')
    expect(item.get('[data-role="score"]').text()).toBe('90')
    expect(item.findAll('[data-role="round"]').map((r) => r.attributes('title'))).toEqual(['iqShowcase.roundInvalid', 'iqShowcase.roundScore'])
    expect(item.findAll('[data-role="cards"] button').map((b) => b.attributes('data-test'))).toEqual(['iq-showcase-card-13', 'iq-showcase-card-12', 'iq-showcase-card-11'])
    const empty = wrapper.get('[data-test="iq-showcase-item-2"]')
    expect(empty.get('[data-role="score"]').text()).toBe('—')
    expect(empty.text()).toContain('iqShowcase.noCards')

    // A failed poll changes nothing.
    view.mockRejectedValueOnce(new Error('network'))
    await vi.advanceTimersByTimeAsync(60_000)
    await flushPromises()
    expect(wrapper.find('[data-test="iq-showcase-card-31"]').exists()).toBe(true)
  })

  it('offers versions only when there are several and asks for the picked one', async () => {
    view.mockResolvedValueOnce(groups([11]))
    const single = mountView()
    await flushPromises()
    expect(single.find('[data-test="iq-showcase-rev"]').exists()).toBe(false)
    single.unmount()

    const versions = { current_prompt_rev: 2, prompt_revs: [2, 1] }
    view.mockResolvedValueOnce({ data: { ...groups([11]).data, ...versions, prompt_rev: 2 } })
    const wrapper = mountView()
    await flushPromises()
    expect(view).toHaveBeenLastCalledWith(undefined)
    view.mockResolvedValue({ data: { ...groups([12]).data, ...versions, prompt_rev: 1 } })
    await wrapper.get('[data-test="iq-showcase-rev"]').setValue(1)
    await flushPromises()
    expect(view).toHaveBeenLastCalledWith(1)
    await vi.advanceTimersByTimeAsync(60_000)
    expect(view).toHaveBeenLastCalledWith(1)
  })

  it('animates only cards that arrive after the first load', async () => {
    view.mockResolvedValueOnce(twoGroups([12, 11]))
    const wrapper = mountView()
    await flushPromises()
    expect(wrapper.findAll('.iq-card-enter')).toHaveLength(0)

    view.mockResolvedValueOnce(twoGroups([13, 12, 11]))
    await vi.advanceTimersByTimeAsync(60_000)
    await flushPromises()
    expect(wrapper.find('[data-test="iq-showcase-card-13"]').classes()).toContain('iq-card-enter')
    expect(wrapper.find('[data-test="iq-showcase-card-12"]').classes()).not.toContain('iq-card-enter')

    await wrapper.find('[data-test="iq-showcase-card-13"]').trigger('animationend')
    expect(wrapper.findAll('.iq-card-enter')).toHaveLength(0)
  })

  it('keeps the new listing when an SVG batch fails and fetches it on the next poll', async () => {
    view.mockResolvedValue(twoGroups([12, 11]))
    cards.mockRejectedValueOnce(new Error('svg down'))
    const wrapper = mountView()
    await flushPromises()
    expect(wrapper.find('[data-test="iq-showcase-card-12"]').exists()).toBe(true)
    expect(wrapper.find('[data-test="iq-showcase-card-12"] img').exists()).toBe(false)

    await vi.advanceTimersByTimeAsync(60_000)
    await flushPromises()
    expect(cards).toHaveBeenLastCalledWith([12, 11, 31])
    expect(wrapper.find('[data-test="iq-showcase-card-12"] img').exists()).toBe(true)
  })

  it('replaces a card the browser cannot draw with a static notice', async () => {
    view.mockResolvedValue(groups([12, 11]))
    const wrapper = mountView()
    await flushPromises()
    await wrapper.get('[data-test="iq-showcase-card-11"] img').trigger('error')
    expect(wrapper.find('[data-test="iq-showcase-card-11"] img').exists()).toBe(false)
    expect(wrapper.find('[data-test="iq-showcase-card-11"] [data-role="unavailable"]').exists()).toBe(true)
    expect(wrapper.find('[data-test="iq-showcase-card-11"] .animate-pulse').exists()).toBe(false)
    expect(wrapper.find('[data-test="iq-showcase-card-12"] img').exists()).toBe(true)
  })

  it('stops pulsing for a card the server keeps leaving out', async () => {
    view.mockResolvedValue(groups([12, 11]))
    cards.mockImplementation(async (ids: number[]) => ({ data: { cards: ids.filter((id) => id !== 11).map((id) => ({ id, svg: evilSVG })) } }))
    const wrapper = mountView()
    await flushPromises()
    expect(wrapper.find('[data-test="iq-showcase-card-11"] .animate-pulse').exists()).toBe(true)
    for (let i = 0; i < 2; i++) {
      await vi.advanceTimersByTimeAsync(60_000)
      await flushPromises()
    }
    expect(cards).toHaveBeenCalledTimes(3)
    expect(wrapper.find('[data-test="iq-showcase-card-11"] .animate-pulse').exists()).toBe(false)
    expect(wrapper.find('[data-test="iq-showcase-card-11"] [data-role="unavailable"]').exists()).toBe(true)
    await vi.advanceTimersByTimeAsync(60_000)
    await flushPromises()
    expect(cards).toHaveBeenCalledTimes(3)
  })

  it('shows the closed state when the feature is off', async () => {
    view.mockRejectedValue({ status: 404, reason: 'IQ_SHOWCASE_DISABLED', message: 'iq showcase is not enabled' })
    const wrapper = mountView()
    await flushPromises()
    expect(wrapper.find('[data-test="iq-showcase-disabled"]').exists()).toBe(true)
    expect(showError).not.toHaveBeenCalled()
    expect(cards).not.toHaveBeenCalled()
  })
})
