import { beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import StreamPreludeCard from '../StreamPreludeCard.vue'

const api = vi.hoisted(() => ({ streamPrelude: vi.fn(), saveStreamPrelude: vi.fn(), streamPreludeStatus: vi.fn() }))
const admin = vi.hoisted(() => ({ searchUsers: vi.fn(), searchApiKeys: vi.fn() }))
const toast = vi.hoisted(() => ({ showSuccess: vi.fn(), showError: vi.fn() }))

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({ t: (key: string, params?: Record<string, unknown>) => (params ? `${key}:${JSON.stringify(params)}` : key) }),
  }
})
vi.mock('@/api/admin/intentRouters', () => ({ intentRoutersAPI: api, default: api }))
vi.mock('@/api/admin', () => ({ adminAPI: { usage: { searchUsers: admin.searchUsers, searchApiKeys: admin.searchApiKeys } } }))
vi.mock('@/stores/app', () => ({ useAppStore: () => toast }))

const listedView = {
  group_id: 4,
  config: { enabled: true, delay_min_ms: 600, delay_max_ms: 1200, scope: 'listed', user_ids: [14], api_keys: [{ id: 22, user_id: 14 }] },
  scope_labels: { users: [{ id: 14, email: 'a@qq.com', username: '' }], api_keys: [{ id: 22, name: '好蓝', user_id: 14 }] },
}

describe('StreamPreludeCard', () => {
  beforeEach(() => {
    Object.values(api).forEach((fn) => fn.mockReset())
    Object.values(admin).forEach((fn) => fn.mockReset())
    Object.values(toast).forEach((fn) => fn.mockReset())
    api.streamPrelude.mockResolvedValue({ data: listedView })
    api.streamPreludeStatus.mockResolvedValue({ data: {
      days: [{ date: '20261029', sent: 40, failed: 2 }, { date: '20261028', sent: 0, failed: 0 }],
      recent: [
        { time: '2026-10-29T10:00:00+08:00', group_id: 4, user_id: 14, api_key_id: 22, endpoint: '/v1/chat/completions', model: 'gpt-6.1', prelude_ms: 120, output_ms: 14500, heartbeats: 1, outcome: 'ok' },
        { time: '2026-10-29T10:01:00+08:00', group_id: 4, user_id: 14, api_key_id: 22, endpoint: '/v1/responses', model: 'gpt-6.1', prelude_ms: 90, heartbeats: 0, outcome: 'failed' },
      ],
    } })
  })

  it('shows the saved scope, today\'s counts and the latest requests', async () => {
    const wrapper = mount(StreamPreludeCard, { props: { groupId: 4 } })
    await flushPromises()
    expect(api.streamPrelude).toHaveBeenCalledWith(4)
    expect((wrapper.get('[data-test="stream-prelude-enabled"]').element as HTMLInputElement).checked).toBe(true)
    expect(wrapper.get('[data-test="stream-prelude-user-14"]').text()).toContain('a@qq.com')
    expect(wrapper.get('[data-test="stream-prelude-status"]').text()).toContain('intentRouter.streamPrelude.today:{"n":40,"failed":2}')
    const records = wrapper.findAll('[data-test="stream-prelude-record"]')
    expect(records).toHaveLength(2)
    expect(records[0].text()).toContain('120ms')
    expect(records[0].text()).toContain('14.5s')
    expect(records[0].text()).toContain('intentRouter.streamPrelude.outcomes.ok')
    expect(records[1].text()).toContain('—')
    expect(records[1].text()).toContain('intentRouter.streamPrelude.outcomes.failed')
  })

  it('edits the delay range', async () => {
    api.saveStreamPrelude.mockImplementation(async (_id: number, config: object) => ({ data: { ...listedView, config } }))
    const wrapper = mount(StreamPreludeCard, { props: { groupId: 4 } })
    await flushPromises()
    expect((wrapper.get('[data-test="stream-prelude-delay-min"]').element as HTMLInputElement).value).toBe('600')
    expect(wrapper.get('[data-test="stream-prelude-save"]').attributes('disabled')).toBeDefined()
    await wrapper.get('[data-test="stream-prelude-delay-max"]').setValue('1500')
    await wrapper.get('[data-test="stream-prelude-save"]').trigger('click')
    await flushPromises()
    expect(api.saveStreamPrelude).toHaveBeenCalledWith(4, expect.objectContaining({ delay_min_ms: 600, delay_max_ms: 1500 }))
  })

  it('edits the size delay and the event, keeping a saved 0', async () => {
    api.streamPrelude.mockResolvedValueOnce({ data: { ...listedView, config: { ...listedView.config, size_delay_max_ms: 0, responses_event: 'response.beat' } } })
    api.saveStreamPrelude.mockImplementation(async (_id: number, config: object) => ({ data: { ...listedView, config } }))
    const wrapper = mount(StreamPreludeCard, { props: { groupId: 4 } })
    await flushPromises()
    expect((wrapper.get('[data-test="stream-prelude-size-delay"]').element as HTMLInputElement).value).toBe('0')
    expect((wrapper.get('[data-test="stream-prelude-event"]').element as HTMLInputElement).value).toBe('response.beat')
    expect(wrapper.get('[data-test="stream-prelude-save"]').attributes('disabled')).toBeDefined()
    await wrapper.get('[data-test="stream-prelude-size-delay"]').setValue('3000')
    await wrapper.get('[data-test="stream-prelude-event"]').setValue(' response.pulse ')
    await wrapper.get('[data-test="stream-prelude-save"]').trigger('click')
    await flushPromises()
    expect(api.saveStreamPrelude).toHaveBeenCalledWith(4, expect.objectContaining({ size_delay_max_ms: 3000, responses_event: 'response.pulse' }))
  })

  it('saves its own setting', async () => {
    api.saveStreamPrelude.mockImplementation(async (_id: number, config: object) => ({ data: { ...listedView, config } }))
    const wrapper = mount(StreamPreludeCard, { props: { groupId: 4 } })
    await flushPromises()
    await wrapper.get('[data-test="stream-prelude-key-22"] button').trigger('click')
    await wrapper.get('[data-test="stream-prelude-save"]').trigger('click')
    await flushPromises()
    expect(api.saveStreamPrelude).toHaveBeenCalledWith(4, { enabled: true, delay_min_ms: 600, delay_max_ms: 1200, size_delay_max_ms: 2500, responses_event: 'response.heartbeat', scope: 'listed', user_ids: [14], api_keys: [], exclude_user_ids: [], exclude_api_keys: [], standard_opening: '' })
    expect(toast.showSuccess).toHaveBeenCalledWith('intentRouter.streamPrelude.saved')
  })

  it('shows and saves who gets no early event, keeping the list while it is hidden', async () => {
    const labels = { users: [{ id: 1, email: 'test@x.com', username: '' }], api_keys: [{ id: 5, name: '测试', user_id: 1 }] }
    const view = {
      group_id: 4,
      config: { ...listedView.config, scope: 'all', user_ids: [], api_keys: [], exclude_user_ids: [1], exclude_api_keys: [{ id: 5, user_id: 1 }] },
      scope_labels: { users: [], api_keys: [] },
      exclude_labels: labels,
    }
    api.streamPrelude.mockResolvedValue({ data: view })
    api.saveStreamPrelude.mockImplementation(async (_id: number, config: { exclude_api_keys: { id: number }[] }) => ({ data: { ...view, config: { ...config, exclude_api_keys: config.exclude_api_keys.map((k) => ({ ...k, user_id: 1 })) } } }))
    const wrapper = mount(StreamPreludeCard, { props: { groupId: 4 } })
    await flushPromises()
    expect(wrapper.get('[data-test="stream-prelude-exclude-user-1"]').text()).toContain('test@x.com')
    expect(wrapper.get('[data-test="stream-prelude-exclude-key-5"]').text()).toContain('测试')
    expect(wrapper.find('[data-test="stream-prelude-exclude-whole"]').exists()).toBe(false)
    expect(wrapper.get('[data-test="stream-prelude-save"]').attributes('disabled')).toBeDefined()

    await wrapper.get('[data-test="stream-prelude-scope-listed"]').setValue()
    expect(wrapper.find('[data-test="stream-prelude-exclude"]').exists()).toBe(false)
    await wrapper.get('[data-test="stream-prelude-save"]').trigger('click')
    await flushPromises()
    expect(api.saveStreamPrelude).toHaveBeenLastCalledWith(4, expect.objectContaining({ scope: 'listed', exclude_user_ids: [1], exclude_api_keys: [{ id: 5 }] }))

    await wrapper.get('[data-test="stream-prelude-scope-all"]').setValue()
    await wrapper.get('[data-test="stream-prelude-exclude-key-5"] button').trigger('click')
    expect(wrapper.get('[data-test="stream-prelude-exclude-whole"]').text()).toContain('#1 test@x.com')
    await wrapper.get('[data-test="stream-prelude-save"]').trigger('click')
    await flushPromises()
    expect(api.saveStreamPrelude).toHaveBeenLastCalledWith(4, expect.objectContaining({ scope: 'all', exclude_user_ids: [1], exclude_api_keys: [] }))
  })

  it('locks the form while saving, so the response cannot drop a later edit', async () => {
    let finish: (value: unknown) => void = () => {}
    api.saveStreamPrelude.mockImplementation(() => new Promise((resolve) => { finish = resolve }))
    const wrapper = mount(StreamPreludeCard, { props: { groupId: 4 } })
    await flushPromises()
    const locked = () => ['enabled', 'fields'].map((name) => (wrapper.get(`[data-test="stream-prelude-${name}"]`).element as HTMLInputElement).disabled)
    expect(locked()).toEqual([false, false])
    await wrapper.get('[data-test="stream-prelude-delay-max"]').setValue('1500')
    await wrapper.get('[data-test="stream-prelude-save"]').trigger('click')
    expect(locked()).toEqual([true, true])
    expect(wrapper.get('[data-test="stream-prelude-fields"]').element.contains(wrapper.get('[data-test="stream-prelude-user-search"]').element)).toBe(true)
    finish({ data: { ...listedView, config: { ...listedView.config, delay_max_ms: 1500 } } })
    await flushPromises()
    expect(locked()).toEqual([false, false])

    // A failed save unlocks too, keeping what was typed.
    api.saveStreamPrelude.mockRejectedValueOnce(new Error('x'))
    await wrapper.get('[data-test="stream-prelude-delay-max"]').setValue('1700')
    await wrapper.get('[data-test="stream-prelude-save"]').trigger('click')
    await flushPromises()
    expect(locked()).toEqual([false, false])
    expect((wrapper.get('[data-test="stream-prelude-delay-max"]').element as HTMLInputElement).value).toBe('1700')
  })

  it('edits the standard opening, and names the list by its use', async () => {
    const view = { ...listedView, config: { ...listedView.config, scope: 'all', user_ids: [], api_keys: [], exclude_user_ids: [1], exclude_api_keys: [], standard_opening: 'all' }, exclude_labels: { users: [{ id: 1, email: 'test@x.com', username: '' }], api_keys: [] } }
    api.streamPrelude.mockResolvedValue({ data: view })
    api.saveStreamPrelude.mockImplementation(async (_id: number, config: object) => ({ data: { ...view, config } }))
    const wrapper = mount(StreamPreludeCard, { props: { groupId: 4 } })
    await flushPromises()
    const checked = (name: string) => (wrapper.get(`[data-test="stream-prelude-standard-${name}"]`).element as HTMLInputElement).checked
    expect([checked('off'), checked('listed'), checked('all')]).toEqual([false, false, true])
    expect(wrapper.get('[data-test="stream-prelude-exclude-title"]').text()).toContain('intentRouter.streamPrelude.exclude')
    await wrapper.get('[data-test="stream-prelude-standard-listed"]').setValue()
    expect(wrapper.get('[data-test="stream-prelude-exclude-title"]').text()).toContain('intentRouter.streamPrelude.standardUsers')
    expect(wrapper.get('[data-test="stream-prelude-exclude-whole"]').text()).toContain('intentRouter.streamPrelude.standardUsersWhole')
    await wrapper.get('[data-test="stream-prelude-save"]').trigger('click')
    await flushPromises()
    expect(api.saveStreamPrelude).toHaveBeenLastCalledWith(4, expect.objectContaining({ standard_opening: 'listed', exclude_user_ids: [1] }))
    await wrapper.get('[data-test="stream-prelude-standard-off"]').setValue()
    await wrapper.get('[data-test="stream-prelude-save"]').trigger('click')
    await flushPromises()
    expect(api.saveStreamPrelude).toHaveBeenLastCalledWith(4, expect.objectContaining({ standard_opening: '' }))
  })
})
