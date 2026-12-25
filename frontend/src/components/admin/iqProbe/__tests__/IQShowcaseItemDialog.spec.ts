import { flushPromises, mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'

import IQShowcaseItemDialog from '../IQShowcaseItemDialog.vue'

const { keyOptions, models, createItem, updateItem } = vi.hoisted(() => ({
  keyOptions: vi.fn(),
  models: vi.fn(),
  createItem: vi.fn(),
  updateItem: vi.fn(),
}))

vi.mock('@/api/admin/iqShowcase', async (importOriginal) => {
  const actual = await importOriginal<typeof import('@/api/admin/iqShowcase')>()
  return { ...actual, iqShowcaseAdminAPI: { keyOptions, models, createItem, updateItem } }
})

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({ showError: vi.fn(), showSuccess: vi.fn() }),
}))

vi.mock('vue-i18n', async (importOriginal) => {
  const actual = await importOriginal<typeof import('vue-i18n')>()
  return { ...actual, useI18n: () => ({ t: (key: string, p?: Record<string, unknown>) => (p ? `${key}:${JSON.stringify(p)}` : key) }) }
})

const groups = [
  { id: 4, name: 'speed', platform: 'openai' },
  { id: 7, name: 'claude', platform: 'anthropic' },
]

const sets = [
  { id: 1, name: 'built in', builtin: true, enabled_count: 10 },
  { id: 8, name: 'own', builtin: false, enabled_count: 4 },
]

function mountDialog(editing: Record<string, unknown> | null = null) {
  return mount(IQShowcaseItemDialog, {
    props: { show: true, editing: editing as never, groups, sets: sets as never },
    global: {
      stubs: {
        BaseDialog: { template: '<div><slot /><slot name="footer" /></div>' },
        Toggle: true,
      },
    },
  })
}

describe('IQShowcaseItemDialog', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    keyOptions.mockResolvedValue({ data: [{ id: 9, name: 'probe', masked: 'sk-…ABCD', status: 'active', user_email: 'a@b.c' }] })
    createItem.mockResolvedValue({ data: {} })
    updateItem.mockResolvedValue({ data: {} })
    models.mockResolvedValue({ data: { models: [{ model: 'gpt-top', requests: 9 }, { model: 'gpt-next', requests: 2 }] } })
  })

  it('loads masked keys for the picked group and presets the protocol', async () => {
    const wrapper = mountDialog()
    await wrapper.find('[data-test="iq-showcase-group"]').setValue(7)
    await flushPromises()
    expect(keyOptions).toHaveBeenLastCalledWith(7)
    expect(wrapper.find('[data-test="iq-showcase-key"]').text()).toContain('sk-…ABCD')
    // The owner is shown: keys of every user in the group are listed, and the probe bills the chosen one.
    expect(wrapper.find('[data-test="iq-showcase-key"]').text()).toContain('a@b.c')
    expect((wrapper.find('[data-test="iq-showcase-protocol"]').element as HTMLSelectElement).value).toBe('anthropic_messages')
  })

  it('needs only a group and a model, and leaves the key to the server', async () => {
    const wrapper = mountDialog()
    await wrapper.find('[data-test="iq-showcase-group"]').setValue(4)
    await flushPromises()
    expect((wrapper.find('[data-test="iq-showcase-model"]').element as HTMLInputElement).value).toBe('gpt-top')
    await wrapper.find('[data-test="iq-showcase-save"]').trigger('click')
    await flushPromises()
    const input = createItem.mock.calls[0][0]
    expect(input).toMatchObject({
      title: '', group_id: 4, model: 'gpt-top', protocol: 'openai_responses', public: true, use_global_prompt: true,
      logic_enabled: true, logic_set_id: 0, logic_interval_minutes: 10, svg_enabled: true, interval_minutes: 10,
    })
    expect(input).not.toHaveProperty('api_key_id')
    expect(input).not.toHaveProperty('prompt')
    expect(wrapper.emitted('saved')).toBeTruthy()
  })

  it('clears the model on a group change and ignores the late answer for the old group', async () => {
    let answerOld!: (v: unknown) => void
    models.mockImplementation((id: number) => (id === 4 ? new Promise((resolve) => { answerOld = resolve }) : Promise.resolve({ data: { models: [{ model: 'claude-top', requests: 1 }] } })))
    const wrapper = mountDialog()
    const model = () => (wrapper.find('[data-test="iq-showcase-model"]').element as HTMLInputElement).value
    await wrapper.find('[data-test="iq-showcase-group"]').setValue(4)
    await wrapper.find('[data-test="iq-showcase-model"]').setValue('typed')
    await wrapper.find('[data-test="iq-showcase-group"]').setValue(7)
    await flushPromises()
    expect(model()).toBe('claude-top')
    answerOld({ data: { models: [{ model: 'gpt-top', requests: 9 }] } })
    await flushPromises()
    expect(model()).toBe('claude-top')
    expect(wrapper.find('[data-test="iq-showcase-models"]').text()).not.toContain('gpt-top')
  })

  it('does not replace a model typed while the candidates load', async () => {
    let answer!: (v: unknown) => void
    models.mockReturnValue(new Promise((resolve) => { answer = resolve }))
    const wrapper = mountDialog()
    await wrapper.find('[data-test="iq-showcase-group"]').setValue(4)
    await wrapper.find('[data-test="iq-showcase-model"]').setValue('typed')
    answer({ data: { models: [{ model: 'gpt-top', requests: 9 }] } })
    await flushPromises()
    expect((wrapper.find('[data-test="iq-showcase-model"]').element as HTMLInputElement).value).toBe('typed')
  })

  it('estimates the billed requests as intervals and questions change', async () => {
    const wrapper = mountDialog()
    const estimate = () => wrapper.find('[data-test="iq-showcase-estimate"]').text()
    expect(estimate()).toContain('1584')
    await wrapper.find('[data-test="iq-showcase-set"]').setValue(8)
    expect(estimate()).toContain('720')
    await wrapper.find('[data-test="iq-showcase-logic-interval"]').setValue(60)
    expect(estimate()).toContain('240')
  })

  const existing = {
    id: 3, title: 'pelican', group_id: 4, group_platform: 'openai', api_key_id: 9, api_key_name: 'probe', api_key_masked: 'sk-…ABCD', protocol: 'openai_responses',
    model: 'gpt-x', prompt: 'draw', prompt_rev: null, reasoning_effort: '', max_output_tokens: 0, svg_enabled: true, interval_minutes: 60, max_cards: 12,
    enabled: true, public: false, sort_order: 0, logic_enabled: true, logic_set_id: 0, logic_interval_minutes: 10, alert_low_enabled: true,
    alert_invalid_enabled: true, alert_threshold: 0.725, alert_low_rounds: 2, alert_invalid_rounds: 3,
  }
  const plain = { ...existing, title: 'gpt-x', prompt_rev: 2, interval_minutes: 10, public: true, alert_low_enabled: false, alert_threshold: 0.7 }
  const isOpen = (w: ReturnType<typeof mountDialog>) => (w.find('[data-test="iq-showcase-advanced"]').element as HTMLDetailsElement).open

  it('folds the advanced fields unless an item uses one', async () => {
    expect(isOpen(mountDialog())).toBe(false)
    expect(isOpen(mountDialog(plain))).toBe(false)
    expect(isOpen(mountDialog({ ...plain, max_output_tokens: 4000 }))).toBe(true)
    expect(isOpen(mountDialog({ ...plain, prompt_rev: null }))).toBe(true)
    expect(isOpen(mountDialog({ ...plain, protocol: 'openai_chat' }))).toBe(true)
  })

  it('sends neither the key nor a rounded threshold when they were not touched', async () => {
    const wrapper = mountDialog(existing)
    await flushPromises()
    await wrapper.find('[data-test="iq-showcase-max-tokens"]').setValue(900)
    await wrapper.find('[data-test="iq-showcase-save"]').trigger('click')
    await flushPromises()
    const [id, input] = updateItem.mock.calls[0]
    expect(id).toBe(3)
    expect(input).toEqual({ max_output_tokens: 900 })
  })

  it('sends only what was edited, with what belongs to it', async () => {
    const save = async (item: Record<string, unknown>, edit: (w: ReturnType<typeof mountDialog>) => Promise<unknown>) => {
      const wrapper = mountDialog(item)
      await flushPromises()
      await edit(wrapper)
      await wrapper.find('[data-test="iq-showcase-save"]').trigger('click')
      await flushPromises()
      return updateItem.mock.lastCall![1]
    }
    expect(await save(plain, (w) => w.find('[data-test="iq-showcase-model"]').setValue('gpt-y'))).toEqual({ model: 'gpt-y', title: '' })
    expect(await save(existing, (w) => w.find('[data-test="iq-showcase-model"]').setValue('gpt-y'))).toEqual({ model: 'gpt-y' })
    const moved = await save(existing, async (w) => {
      await w.find('[data-test="iq-showcase-group"]').setValue(7)
      await flushPromises()
      await w.find('[data-test="iq-showcase-model"]').setValue('gpt-x')
    })
    expect(moved).toEqual({ group_id: 7, model: 'gpt-x', protocol: 'anthropic_messages' })
  })

  it('drops reasoning effort for protocols without it', async () => {
    const wrapper = mountDialog({ ...plain, protocol: 'anthropic_messages', reasoning_effort: 'high' })
    await wrapper.find('[data-test="iq-showcase-save"]').trigger('click')
    await flushPromises()
    expect(updateItem.mock.calls[0][1].reasoning_effort).toBe('')
  })

  it('refuses to save an emptied number', async () => {
    const wrapper = mountDialog(existing)
    await wrapper.find('[data-test="iq-showcase-interval"]').setValue('')
    expect(wrapper.find('[data-test="iq-showcase-save"]').attributes('disabled')).toBeDefined()
  })

  it('explains what 0 means for the output limit per protocol', async () => {
    const wrapper = mountDialog()
    const hint = () => wrapper.find('[data-test="iq-showcase-max-tokens-hint"]').text()
    expect(hint()).toBe('iqShowcase.admin.fields.maxTokensHint')
    await wrapper.find('[data-test="iq-showcase-protocol"]').setValue('anthropic_messages')
    expect(hint()).toBe('iqShowcase.admin.fields.maxTokensHintAnthropic')
  })
})
