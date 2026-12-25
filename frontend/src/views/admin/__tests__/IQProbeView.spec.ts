import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import IQProbeView from '../IQProbeView.vue'

const api = vi.hoisted(() => ({
  listSets: vi.fn(), createSet: vi.fn(), updateSet: vi.fn(), removeSet: vi.fn(), exportSet: vi.fn(), importSet: vi.fn(),
  listQuestions: vi.fn(), createQuestion: vi.fn(), updateQuestion: vi.fn(), removeQuestion: vi.fn(),
  listMonitors: vi.fn(), createMonitors: vi.fn(), updateMonitor: vi.fn(), removeMonitor: vi.fn(), runMonitor: vi.fn(),
  matrix: vi.fn(), listRuns: vi.fn(), getRun: vi.fn(), listRunAnswers: vi.fn(), getAnswer: vi.fn(),
}))
const admin = vi.hoisted(() => ({ getAllIncludingInactive: vi.fn(), listAccounts: vi.fn(), getAvailableModels: vi.fn() }))
const showcase = vi.hoisted(() => ({
  listItems: vi.fn(), overview: vi.fn(), cards: vi.fn(), listPrompts: vi.fn(), listRuns: vi.fn(), listAnswers: vi.fn(), keyOptions: vi.fn(), models: vi.fn(),
}))
const nav = vi.hoisted(() => ({ route: { query: {} as Record<string, string> }, replace: vi.fn() }))
const toast = vi.hoisted(() => ({ showSuccess: vi.fn(), showError: vi.fn() }))

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({ t: (key: string, params?: Record<string, unknown>) => (params ? `${key}:${JSON.stringify(params)}` : key) }),
  }
})
vi.mock('@/api/admin/iqProbe', () => ({ iqProbeAPI: api, default: api }))
vi.mock('@/api/admin/iqShowcase', async (importOriginal) => {
  const actual = await importOriginal<typeof import('@/api/admin/iqShowcase')>()
  return { ...actual, iqShowcaseAdminAPI: showcase }
})
vi.mock('vue-router', async () => {
  const { reactive } = await vi.importActual<typeof import('vue')>('vue')
  nav.route = reactive(nav.route)
  return { useRoute: () => nav.route, useRouter: () => ({ replace: nav.replace }) }
})
vi.mock('@/api/admin', () => ({
  adminAPI: {
    groups: { getAllIncludingInactive: admin.getAllIncludingInactive },
    accounts: { list: admin.listAccounts, getAvailableModels: admin.getAvailableModels },
  },
}))
vi.mock('@/stores/app', () => ({ useAppStore: () => toast }))

const set = { id: 3, name: 'GPT 高难', description: '', question_count: 2, enabled_count: 2, monitor_count: 1, created_at: '', updated_at: '' }
const monitor = {
  id: 9, account_id: 42, group_id: 4, model: 'gpt-5.5', set_id: 3, interval_minutes: 60, reasoning_effort: '', max_tokens: 0,
  enabled: true, alert_enabled: true, alert_threshold: 0.7, alert_low_rounds: 2, alert_invalid_rounds: 3, alert_state: 'low',
  consecutive_low: 2, consecutive_invalid: 0, last_run_at: '2026-10-26T08:00:00Z', next_run_at: null, last_status: 'scored',
  last_score: 0.5, account_name: 'cpa-codex', account_platform: 'openai', account_type: 'apikey', account_status: 'active',
  group_name: '组4', set_name: 'GPT 高难',
  trend: [{ at: '2026-10-26T07:00:00Z', score: 0.9, status: 'scored' }, { at: '2026-10-26T08:00:00Z', score: 0.5, status: 'scored' }],
}

let mounted: { unmount: () => void } | null = null

async function mountView(tab = 'monitors') {
  nav.route.query = tab ? { tab } : {}
  const wrapper = mount(IQProbeView, {
    global: { stubs: { AppLayout: { template: '<div><slot /></div>' }, BaseDialog: { props: ['show'], template: '<div v-if="show"><slot /><slot name="footer" /></div>' } } },
  })
  mounted = wrapper
  await flushPromises()
  return wrapper
}

describe('IQProbeView', () => {
  // They share one reactive route, so a view left mounted would follow the next test.
  afterEach(() => {
    mounted?.unmount()
    vi.useRealTimers()
  })
  beforeEach(() => {
    Object.values(api).forEach((fn) => fn.mockReset())
    Object.values(admin).forEach((fn) => fn.mockReset())
    Object.values(toast).forEach((fn) => fn.mockReset())
    Object.values(showcase).forEach((fn) => fn.mockReset())
    nav.replace.mockReset().mockImplementation(async (to: { query: Record<string, string> }) => { nav.route.query = to.query })
    showcase.listItems.mockResolvedValue({ data: [] })
    showcase.overview.mockResolvedValue({ data: [] })
    showcase.listPrompts.mockResolvedValue({ data: [{ rev: 1, prompt: 'draw', created_at: '' }] })
    showcase.keyOptions.mockResolvedValue({ data: [] })
    showcase.models.mockResolvedValue({ data: { models: [] } })
    showcase.listRuns.mockResolvedValue({ data: { items: [], total: 0 } })
    admin.getAllIncludingInactive.mockResolvedValue([{ id: 4, name: '组4', platform: 'openai' }])
    admin.listAccounts.mockResolvedValue({ items: [
      { id: 42, name: 'cpa-codex', platform: 'openai', type: 'apikey', status: 'active' },
      { id: 48, name: 'plus-48', platform: 'openai', type: 'oauth', status: 'active' },
    ] })
    admin.getAvailableModels.mockResolvedValue([{ id: 'gpt-5.5' }, { id: 'gpt-5.4-mini' }])
    api.listSets.mockResolvedValue({ data: [set] })
    api.listMonitors.mockResolvedValue({ data: [monitor] })
    api.listQuestions.mockResolvedValue({ data: [] })
  })

  it('lists monitors with score, alert state and starts a manual round', async () => {
    api.runMonitor.mockResolvedValue({ data: { started: true, run_id: 77 } })
    const wrapper = await mountView()

    const row = wrapper.get('[data-test="iq-monitor-row-9"]')
    expect(row.text()).toContain('cpa-codex')
    expect(row.text()).toContain('gpt-5.5')
    expect(row.text()).toContain('50%')
    expect(row.text()).toContain('iqProbe.alertState.low')

    await wrapper.get('[data-test="iq-monitor-run-9"]').trigger('click')
    await flushPromises()
    expect(api.runMonitor).toHaveBeenCalledWith(9)
    expect(wrapper.get('[data-test="iq-monitor-run-9"]').attributes('disabled')).toBeDefined()
  })

  it('unlocks a completed manual round even when an edit leaves last_run_at unchanged', async () => {
    vi.useFakeTimers()
    api.runMonitor.mockResolvedValue({ data: { started: true, run_id: 77 } })
    api.getRun.mockResolvedValueOnce({ data: { id: 77, status: 'running' } })
      .mockResolvedValue({ data: { id: 77, status: 'scored' } })
    const wrapper = await mountView()
    await wrapper.get('[data-test="iq-monitor-run-9"]').trigger('click')
    await flushPromises()
    api.listMonitors.mockResolvedValue({ data: [{ ...monitor, model: 'changed-model', enabled: false }] })
    await vi.advanceTimersByTimeAsync(5000)
    await flushPromises()
    expect(wrapper.get('[data-test="iq-monitor-run-9"]').attributes('disabled')).toBeDefined()
    await vi.advanceTimersByTimeAsync(5000)
    await flushPromises()
    expect(api.getRun).toHaveBeenCalledWith(77)
    expect(wrapper.get('[data-test="iq-monitor-run-9"]').attributes('disabled')).toBeUndefined()
    const calls = api.listMonitors.mock.calls.length
    await vi.advanceTimersByTimeAsync(10000)
    expect(api.listMonitors).toHaveBeenCalledTimes(calls)
  })

  it('loads the final score after observing the round complete', async () => {
    vi.useFakeTimers()
    api.runMonitor.mockResolvedValue({ data: { started: true, run_id: 77 } })
    const wrapper = await mountView()
    await wrapper.get('[data-test="iq-monitor-run-9"]').trigger('click')
    await flushPromises()
    api.getRun.mockImplementation(async () => {
      api.listMonitors.mockResolvedValue({ data: [{ ...monitor, last_score: 1, last_status: 'scored' }] })
      return { data: { id: 77, status: 'scored' } }
    })
    await vi.advanceTimersByTimeAsync(5000)
    await flushPromises()
    expect(wrapper.get('[data-test="iq-monitor-row-9"]').text()).toContain('100%')
    expect(wrapper.get('[data-test="iq-monitor-run-9"]').attributes('disabled')).toBeUndefined()
  })

  it('keeps polling after a run lookup fails and unlocks on retry', async () => {
    vi.useFakeTimers()
    api.runMonitor.mockResolvedValue({ data: { started: true, run_id: 77 } })
    api.getRun.mockRejectedValueOnce(new Error('temporary failure'))
      .mockResolvedValue({ data: { id: 77, status: 'invalid' } })
    const wrapper = await mountView()
    await wrapper.get('[data-test="iq-monitor-run-9"]').trigger('click')
    await flushPromises()
    await vi.advanceTimersByTimeAsync(5000)
    await flushPromises()
    expect(wrapper.get('[data-test="iq-monitor-run-9"]').attributes('disabled')).toBeDefined()
    await vi.advanceTimersByTimeAsync(5000)
    await flushPromises()
    expect(wrapper.get('[data-test="iq-monitor-run-9"]').attributes('disabled')).toBeUndefined()
  })

  it('applies completion when polling requests take longer than the interval', async () => {
    vi.useFakeTimers()
    api.runMonitor.mockResolvedValue({ data: { started: true, run_id: 77 } })
    api.getRun.mockImplementation(() => new Promise((resolve) => {
      setTimeout(() => resolve({ data: { id: 77, status: 'scored' } }), 6000)
    }))
    const wrapper = await mountView()
    await wrapper.get('[data-test="iq-monitor-run-9"]').trigger('click')
    await flushPromises()
    await vi.advanceTimersByTimeAsync(11000)
    await flushPromises()
    expect(wrapper.get('[data-test="iq-monitor-run-9"]').attributes('disabled')).toBeUndefined()
  })

  it('creates one monitor per picked account from a group', async () => {
    api.createMonitors.mockResolvedValue({ data: { created: [monitor], skipped_account_ids: [42] } })
    const wrapper = await mountView()

    await wrapper.get('[data-test="iq-monitor-add"]').trigger('click')
    await wrapper.get('[data-test="iq-monitor-group"]').setValue(4)
    await flushPromises()
    expect(admin.listAccounts).toHaveBeenCalledWith(1, 500, { group: '4', lite: '1' })

    await wrapper.get('[data-test="iq-monitor-account-42"]').setValue(true)
    await wrapper.get('[data-test="iq-monitor-account-48"]').setValue(true)
    await flushPromises()
    expect(admin.getAvailableModels).toHaveBeenCalledWith(42)

    await wrapper.get('[data-test="iq-monitor-model"]').setValue('gpt-5.5')
    await wrapper.get('[data-test="iq-monitor-save"]').trigger('click')
    await flushPromises()

    expect(api.createMonitors).toHaveBeenCalledWith(expect.objectContaining({
      account_ids: [42, 48], group_id: 4, model: 'gpt-5.5', set_id: 3, interval_minutes: 60, reasoning_effort: '',
    }))
    expect(toast.showSuccess).toHaveBeenCalledWith('iqProbe.monitorDialog.created:{"created":1,"skipped":1}')
  })

  it('adds a question to the selected set', async () => {
    api.createQuestion.mockResolvedValue({ data: {} })
    const wrapper = await mountView()
    await wrapper.get('[data-test="iq-tab-sets"]').trigger('click')
    await flushPromises()
    expect(api.listQuestions).toHaveBeenCalledWith(3)

    await wrapper.get('[data-test="iq-question-add"]').trigger('click')
    await wrapper.get('[data-test="iq-question-prompt"]').setValue('17*23=?')
    await wrapper.get('[data-test="iq-question-expected"]').setValue('391')
    await wrapper.get('[data-test="iq-question-save"]').trigger('click')
    await flushPromises()

    expect(api.createQuestion).toHaveBeenCalledWith(3, expect.objectContaining({ prompt: '17*23=?', expected_answer: '391', judge_type: 'exact', enabled: true }))
  })

  it('keeps the current group accounts when the previous group answers later', async () => {
    admin.getAllIncludingInactive.mockResolvedValue([{ id: 4, name: '组4', platform: 'openai' }, { id: 6, name: '组6', platform: 'openai' }])
    let resolveOld!: (value: unknown) => void
    admin.listAccounts.mockImplementation((_page: number, _size: number, filter: { group: string }) => filter.group === '4'
      ? new Promise((resolve) => { resolveOld = resolve })
      : Promise.resolve({ items: [{ id: 82, name: 'astra-82', platform: 'openai', type: 'apikey', status: 'active' }] }))
    const wrapper = await mountView()

    await wrapper.get('[data-test="iq-monitor-add"]').trigger('click')
    await wrapper.get('[data-test="iq-monitor-group"]').setValue(4)
    await wrapper.get('[data-test="iq-monitor-group"]').setValue(6)
    await flushPromises()
    expect(wrapper.find('[data-test="iq-monitor-account-82"]').exists()).toBe(true)

    resolveOld({ items: [{ id: 42, name: 'cpa-codex', platform: 'openai', type: 'apikey', status: 'active' }] })
    await flushPromises()
    expect(wrapper.find('[data-test="iq-monitor-account-82"]').exists()).toBe(true)
    expect(wrapper.find('[data-test="iq-monitor-account-42"]').exists()).toBe(false)
  })

  it('keeps the models of the current first account when an older request finishes later', async () => {
    let resolveOld!: (value: unknown) => void
    admin.getAvailableModels.mockImplementation((id: number) => id === 42
      ? new Promise((resolve) => { resolveOld = resolve })
      : Promise.resolve([{ id: 'gpt-plus-only' }]))
    const wrapper = await mountView()

    await wrapper.get('[data-test="iq-monitor-add"]').trigger('click')
    await wrapper.get('[data-test="iq-monitor-group"]').setValue(4)
    await flushPromises()
    await wrapper.get('[data-test="iq-monitor-account-42"]').setValue(true)
    await wrapper.get('[data-test="iq-monitor-account-42"]').setValue(false)
    await wrapper.get('[data-test="iq-monitor-account-48"]').setValue(true)
    await flushPromises()

    resolveOld([{ id: 'gpt-codex-only' }])
    await flushPromises()
    const options = wrapper.findAll('[data-test="iq-monitor-model"] option, datalist option').map((o) => o.attributes('value') ?? o.text())
    expect(options).toContain('gpt-plus-only')
    expect(options).not.toContain('gpt-codex-only')
  })

  it('keeps the selected set questions when an older request finishes later', async () => {
    const question = (id: number, setId: number, title: string) => ({
      id, set_id: setId, title, prompt: title, expected_answer: '1', judge_type: 'exact', weight: 1, enabled: true,
    })
    let resolveOld!: (value: unknown) => void
    api.listSets.mockResolvedValue({ data: [set, { ...set, id: 4, name: '题组 B' }] })
    api.listQuestions.mockImplementation((id: number) => id === 3
      ? new Promise((resolve) => { resolveOld = resolve })
      : Promise.resolve({ data: [question(202, 4, 'B 的题目')] }))
    const wrapper = await mountView()
    await wrapper.get('[data-test="iq-tab-sets"]').trigger('click')
    await flushPromises()
    await wrapper.findAll('aside li button')[1].trigger('click')
    await flushPromises()
    expect(wrapper.get('tbody').text()).toContain('B 的题目')

    resolveOld({ data: [question(101, 3, 'A 的题目')] })
    await flushPromises()
    expect(wrapper.get('tbody').text()).toContain('B 的题目')
    expect(wrapper.get('tbody').text()).not.toContain('A 的题目')
  })

  it('removes the previous set questions immediately while the next set loads', async () => {
    api.listSets.mockResolvedValue({ data: [set, { ...set, id: 4, name: '题组 B' }] })
    api.listQuestions.mockResolvedValueOnce({ data: [{ id: 101, set_id: 3, title: 'A 的题目', prompt: 'A', enabled: true }] })
    const wrapper = await mountView()
    await wrapper.get('[data-test="iq-tab-sets"]').trigger('click')
    await flushPromises()
    expect(wrapper.get('tbody').text()).toContain('A 的题目')

    api.listQuestions.mockReturnValue(new Promise(() => {}))
    await wrapper.findAll('aside li button')[1].trigger('click')
    expect(wrapper.get('tbody').text()).not.toContain('A 的题目')
  })

  it('reports zero created monitors when every selected account is a duplicate', async () => {
    api.createMonitors.mockResolvedValue({ data: { created: null, skipped_account_ids: [42] } })
    const wrapper = await mountView()
    await wrapper.get('[data-test="iq-monitor-add"]').trigger('click')
    await wrapper.get('[data-test="iq-monitor-group"]').setValue(4)
    await flushPromises()
    await wrapper.get('[data-test="iq-monitor-account-42"]').setValue(true)
    await flushPromises()
    await wrapper.get('[data-test="iq-monitor-model"]').setValue('gpt-5.5')
    await wrapper.get('[data-test="iq-monitor-save"]').trigger('click')
    await flushPromises()

    expect(toast.showSuccess).toHaveBeenCalledWith('iqProbe.monitorDialog.created:{"created":0,"skipped":1}')
    expect(toast.showError).not.toHaveBeenCalled()
    expect(wrapper.find('[data-test="iq-monitor-save"]').exists()).toBe(false)
  })

  it('opens a run and shows every answer with its reply', async () => {
    const run = {
      id: 77, monitor_id: 9, account_id: 42, model: 'gpt-5.5', set_id: 3, trigger: 'schedule', status: 'scored', score: 0.5,
      total_count: 2, correct_count: 1, wrong_count: 1, format_error_count: 0, error_count: 0, input_tokens: 200, output_tokens: 40,
      cost_usd: 0.0012, message: '', started_at: '2026-10-26T08:00:00Z', finished_at: '2026-10-26T08:01:00Z',
      account_name: 'cpa-codex', set_name: 'GPT 高难',
    }
    api.listRuns.mockResolvedValue({ data: { items: [run], total: 1, page: 1, page_size: 50, pages: 1 } })
    api.listRunAnswers.mockResolvedValue({ data: [
      { id: 1, run_id: 77, question_id: 5, question_title: '骨牌铺法', expected_answer: '89', judge_type: 'numeric', weight: 2, verdict: 'wrong',
        extracted_answer: '144', response_text: '递推……\n答案：144', error_message: '', upstream_model: 'gpt-5.5', response_model: 'gpt-5.4-mini',
        input_tokens: 100, output_tokens: 20, reasoning_tokens: 0, latency_ms: 3200, first_token_ms: 900, cost_usd: 0.0006, created_at: '' },
    ] })
    const wrapper = await mountView()
    await wrapper.get('[data-test="iq-tab-runs"]').trigger('click')
    await flushPromises()
    await wrapper.get('[data-test="iq-runs-scope-account"]').trigger('click')
    await flushPromises()

    await wrapper.get('[data-test="iq-run-row-77"]').trigger('click')
    await flushPromises()

    expect(api.listRunAnswers).toHaveBeenCalledWith(77)
    const answer = wrapper.get('[data-test="iq-run-answer-1"]')
    expect(answer.text()).toContain('骨牌铺法')
    expect(answer.text()).toContain('144')
    expect(answer.text()).toContain('gpt-5.4-mini')
    expect(answer.get('details').attributes('open')).toBeDefined()
    expect(answer.get('pre').text()).toContain('答案：144')
  })

  const groupItem = {
    id: 5, group_id: 4, group_name: '组4', title: 'gpt-x', model: 'gpt-x', enabled: true, public: true, svg_enabled: true, logic_enabled: true,
    key_problem: '', running_check: '', logic_status: 'scored', logic_message: '', score: 0.9, score_at: '2026-12-25T08:00:00Z', trend: [],
    last_success: true, last_result_at: null, last_error: '', alert_low_enabled: false, alert_invalid_enabled: true, alert_threshold: 0.7, alert_state: 'ok',
    suggestion: { rounds: 3, needed: 20, threshold: null, note: 'collecting' }, cards: [], routes: [],
  }
  const groupRun = {
    id: 88, item_id: 5, group_id: 4, model: 'gpt-x', set_name: '内置', trigger: 'schedule', status: 'scored', score: 1, total_count: 1, correct_count: 1,
    wrong_count: 0, format_error_count: 0, error_count: 0, input_tokens: 10, output_tokens: 5, message: '', routes: [], item_title: 'gpt-x', group_name: '组4',
    started_at: new Date().toISOString(), finished_at: '',
  }

  it('opens on the overview, counts groups and accounts together and filters both', async () => {
    showcase.overview.mockResolvedValue({ data: [groupItem, { ...groupItem, id: 6, key_problem: 'expired' }] })
    const wrapper = await mountView('')
    expect(wrapper.get('[data-test="iq-health-good"]').text()).toContain('1')
    expect(wrapper.get('[data-test="iq-health-bad"]').text()).toContain('1')
    expect(wrapper.get('[data-test="iq-health-low"]').text()).toContain('1') // the account monitor
    await wrapper.get('[data-test="iq-health-low"]').trigger('click')
    expect(wrapper.find('[data-test="iq-overview-item-5"]').exists()).toBe(false)
    expect(wrapper.find('[data-test="iq-overview-account-9"]').exists()).toBe(true)
    await wrapper.get('[data-test="iq-health-bad"]').trigger('click')
    expect(wrapper.get('[data-test="iq-overview-item-6"]').text()).toContain('iqShowcase.admin.keyProblem.expired')
    expect(wrapper.find('[data-test="iq-overview-account-9"]').exists()).toBe(false)
  })

  it('goes from a group on the overview to its answers, with routes and without a cost', async () => {
    showcase.overview.mockResolvedValue({ data: [groupItem] })
    showcase.listItems.mockResolvedValue({ data: [groupItem] })
    showcase.listRuns.mockResolvedValue({ data: { items: [groupRun], total: 1 } })
    showcase.listAnswers.mockResolvedValue({ data: [
      { id: 3, question_id: 1, question_title: '题一', expected_answer: '1', judge_type: 'exact', verdict: 'correct', extracted_answer: '1', response_text: '答案：1',
        error_message: '', response_model: 'gpt-x', input_tokens: 1, output_tokens: 1, reasoning_tokens: 0, latency_ms: 1, first_token_ms: 1,
        account_name: 'acc-42', intent_rule: '', route_state: 'resolved' },
    ] })
    const wrapper = await mountView('')
    await wrapper.get('[data-test="iq-overview-runs-5"]').trigger('click')
    await flushPromises()
    expect(nav.route.query.tab).toBe('runs')
    expect(showcase.listRuns).toHaveBeenLastCalledWith(expect.objectContaining({ item_id: 5 }))
    await wrapper.get('[data-test="iq-run-row-88"]').trigger('click')
    await flushPromises()
    expect(showcase.listAnswers).toHaveBeenCalledWith(88)
    expect(wrapper.get('[data-test="iq-run-answer-3"] [data-role="route"]').text()).toContain('acc-42 · iqProbe.route.noRule')
    expect(wrapper.text()).not.toContain('iqProbe.detail.cost')
    expect(wrapper.text()).not.toContain('iqProbe.detail.upstreamModel')
  })

  it('says why a round has no answers', async () => {
    showcase.listAnswers.mockResolvedValue({ data: [] })
    const old = new Date(Date.now() - 8 * 86_400_000).toISOString()
    showcase.listRuns.mockResolvedValue({ data: { items: [
      { ...groupRun, id: 1, started_at: old }, { ...groupRun, id: 2, status: 'skipped' }, { ...groupRun, id: 3 },
    ], total: 3 } })
    const wrapper = await mountView('runs')
    const reasons = []
    for (const id of [1, 2, 3]) {
      await wrapper.get(`[data-test="iq-run-row-${id}"]`).trigger('click')
      await flushPromises()
      reasons.push(wrapper.get('[data-test="iq-run-no-answers"]').text().split(':')[0])
    }
    expect(reasons).toEqual(['iqProbe.runDialog.empty.expired', 'iqProbe.runDialog.empty.skipped', 'iqProbe.runDialog.empty.none'])
  })

  it('marks the built-in set and offers no way to delete it', async () => {
    api.listSets.mockResolvedValue({ data: [{ ...set, builtin: true }] })
    const wrapper = await mountView('sets')
    expect(wrapper.find('[data-role="builtin"]').exists()).toBe(true)
    expect(wrapper.find('[data-test="iq-set-delete"]').exists()).toBe(false)
    expect(wrapper.get('[data-test="iq-prompt-card"]').text()).toContain('draw')
  })

  it('opens the group dialog from an empty overview', async () => {
    const wrapper = await mountView('')
    await wrapper.get('[data-test="iq-overview-add"]').trigger('click')
    await flushPromises()
    expect(nav.route.query.tab).toBe('monitors')
    expect(wrapper.find('[data-test="iq-showcase-group"]').exists()).toBe(true)
  })
})
