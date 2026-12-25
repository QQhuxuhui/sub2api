<template>
  <BaseDialog :show="show" :title="editing ? t('iqShowcase.admin.editTitle') : t('iqShowcase.admin.createTitle')" width="wide" @close="emit('close')">
    <div class="space-y-4">
      <div class="grid gap-4 md:grid-cols-2">
        <div>
          <label class="input-label" for="iq-showcase-f-group">{{ t('iqShowcase.admin.fields.group') }}</label>
          <select id="iq-showcase-f-group" v-model="form.group_id" data-test="iq-showcase-group" class="input" @change="onGroupChanged">
            <option :value="0" disabled>{{ t('iqShowcase.admin.fields.pickGroup') }}</option>
            <option v-for="g in groups" :key="g.id" :value="g.id">{{ g.name }}</option>
          </select>
        </div>
        <div>
          <label class="input-label" for="iq-showcase-f-model">{{ t('iqShowcase.admin.fields.model') }}</label>
          <input id="iq-showcase-f-model" v-model.trim="form.model" data-test="iq-showcase-model" class="input font-mono" maxlength="200" :placeholder="modelsLoading ? t('common.loading') : ''" @input="modelTouched = true" />
          <div v-if="models.length" class="mt-2 flex flex-wrap gap-1.5" data-test="iq-showcase-models">
            <button
              v-for="m in models"
              :key="m"
              type="button"
              :aria-pressed="form.model === m"
              :class="['rounded-md px-2 py-1 font-mono text-xs', form.model === m ? 'bg-primary-100 text-primary-700 dark:bg-primary-900/40 dark:text-primary-200' : 'bg-gray-100 text-gray-600 hover:bg-gray-200 dark:bg-dark-700 dark:text-gray-300']"
              @click="pickModel(m)"
            >
              {{ m }}
            </button>
          </div>
        </div>
      </div>

      <details class="group border-t border-gray-200 pt-3 dark:border-dark-600" data-test="iq-showcase-advanced" :open="advancedOpen" @toggle="advancedOpen = ($event.target as HTMLDetailsElement).open">
        <summary class="inline-flex min-h-8 cursor-pointer list-none items-center gap-1.5 text-sm text-gray-600 dark:text-gray-300 [&::-webkit-details-marker]:hidden">
          <Icon name="chevronRight" size="sm" class="transition-transform group-open:rotate-90" />
          {{ t('iqShowcase.admin.advanced') }}
        </summary>
        <div class="space-y-5 pt-3">
          <div class="grid gap-4 md:grid-cols-2">
            <div>
              <label class="input-label" for="iq-showcase-f-title">{{ t('iqShowcase.admin.fields.title') }}</label>
              <input id="iq-showcase-f-title" v-model.trim="form.title" data-test="iq-showcase-title" class="input" maxlength="100" :placeholder="form.model" />
            </div>
            <div>
              <label class="input-label" for="iq-showcase-f-key">{{ t('iqShowcase.admin.fields.key') }}</label>
              <select id="iq-showcase-f-key" v-model="keyId" data-test="iq-showcase-key" class="input" :disabled="!form.group_id || keysLoading">
                <option v-if="!keepsGroup" :value="null">{{ t('iqShowcase.admin.fields.keyAuto') }}</option>
                <option v-else-if="editing && editing.api_key_id === null" :value="null">{{ t('iqShowcase.admin.keyProblem.missing') }}</option>
                <option v-if="keptKey" :value="keptKey.id" disabled>{{ keptKey.label }}</option>
                <option v-for="k in keys" :key="k.id" :value="k.id">
                  {{ k.name || '#' + k.id }} · {{ k.masked }}{{ k.user_email ? ' · ' + k.user_email : '' }}{{ k.status !== 'active' ? ' · ' + k.status : '' }}
                </option>
              </select>
            </div>
            <div>
              <label class="input-label" for="iq-showcase-f-protocol">{{ t('iqShowcase.admin.fields.protocol') }}</label>
              <select id="iq-showcase-f-protocol" v-model="form.protocol" data-test="iq-showcase-protocol" class="input">
                <option v-for="p in IQ_SHOWCASE_PROTOCOLS" :key="p" :value="p">{{ t(`iqShowcase.admin.protocols.${p}`) }}</option>
              </select>
            </div>
            <div>
              <label class="input-label" for="iq-showcase-f-effort">{{ t('iqShowcase.admin.fields.effort') }}</label>
              <select id="iq-showcase-f-effort" v-model="form.reasoning_effort" data-test="iq-showcase-effort" class="input" :disabled="!effortApplies">
                <option value="">{{ t('iqShowcase.admin.fields.effortDefault') }}</option>
                <option v-for="e in efforts" :key="e" :value="e">{{ e }}</option>
              </select>
            </div>
            <div>
              <label class="input-label" for="iq-showcase-f-tokens">{{ t('iqShowcase.admin.fields.maxTokens') }}</label>
              <input id="iq-showcase-f-tokens" v-model.number="form.max_output_tokens" data-test="iq-showcase-max-tokens" type="number" min="0" max="200000" class="input" />
              <p class="input-hint" data-test="iq-showcase-max-tokens-hint">{{ form.protocol === 'anthropic_messages' ? t('iqShowcase.admin.fields.maxTokensHintAnthropic') : t('iqShowcase.admin.fields.maxTokensHint') }}</p>
            </div>
            <div class="grid grid-cols-2 gap-4">
              <div>
                <label class="input-label" for="iq-showcase-f-sort">{{ t('iqShowcase.admin.fields.sortOrder') }}</label>
                <input id="iq-showcase-f-sort" v-model.number="form.sort_order" data-test="iq-showcase-sort" type="number" class="input" />
              </div>
              <div>
                <span class="input-label">{{ t('iqShowcase.admin.fields.public') }}</span>
                <Toggle v-model="form.public" class="mt-2" data-test="iq-showcase-public" :aria-label="t('iqShowcase.admin.fields.public')" />
              </div>
            </div>
          </div>

          <fieldset class="space-y-3 border-t border-gray-100 pt-4 dark:border-dark-700">
            <label class="flex w-fit items-center gap-2.5 text-sm font-medium text-gray-800 dark:text-gray-200">
              <Toggle v-model="form.logic_enabled" data-test="iq-showcase-logic-enabled" />{{ t('iqShowcase.logic') }}
            </label>
            <template v-if="form.logic_enabled">
              <div class="grid gap-4 md:grid-cols-2">
                <div>
                  <label class="input-label" for="iq-showcase-f-set">{{ t('iqShowcase.admin.fields.set') }}</label>
                  <select id="iq-showcase-f-set" v-model="form.logic_set_id" data-test="iq-showcase-set" class="input">
                    <option v-for="s in setOptions" :key="s.id" :value="s.id">{{ s.label }}</option>
                  </select>
                </div>
                <div>
                  <label class="input-label" for="iq-showcase-f-logic-interval">{{ t('iqShowcase.admin.fields.interval') }}</label>
                  <input id="iq-showcase-f-logic-interval" v-model.number="form.logic_interval_minutes" data-test="iq-showcase-logic-interval" type="number" min="10" max="10080" class="input" />
                </div>
              </div>
              <div class="grid gap-4 md:grid-cols-2">
                <div>
                  <label class="flex w-fit items-center gap-2.5 text-sm text-gray-700 dark:text-gray-300"><Toggle v-model="form.alert_invalid_enabled" data-test="iq-showcase-alert-invalid" />{{ t('iqShowcase.admin.fields.alertInvalid') }}</label>
                  <div v-if="form.alert_invalid_enabled" class="mt-2">
                    <label class="input-label" for="iq-showcase-f-invalid-rounds">{{ t('iqProbe.monitorDialog.invalidRounds') }}</label>
                    <input id="iq-showcase-f-invalid-rounds" v-model.number="form.alert_invalid_rounds" type="number" min="1" max="100" class="input" />
                  </div>
                </div>
                <div>
                  <label class="flex w-fit items-center gap-2.5 text-sm text-gray-700 dark:text-gray-300"><Toggle v-model="form.alert_low_enabled" data-test="iq-showcase-alert-low" />{{ t('iqShowcase.admin.fields.alertLow') }}</label>
                  <div v-if="form.alert_low_enabled" class="mt-2 grid grid-cols-2 gap-3">
                    <div>
                      <label class="input-label" for="iq-showcase-f-threshold">{{ t('iqShowcase.admin.fields.threshold') }}</label>
                      <input id="iq-showcase-f-threshold" v-model.number="threshold" data-test="iq-showcase-threshold" type="number" min="1" max="100" class="input" />
                    </div>
                    <div>
                      <label class="input-label" for="iq-showcase-f-low-rounds">{{ t('iqProbe.monitorDialog.lowRounds') }}</label>
                      <input id="iq-showcase-f-low-rounds" v-model.number="form.alert_low_rounds" type="number" min="1" max="100" class="input" />
                    </div>
                  </div>
                </div>
              </div>
            </template>
          </fieldset>

          <fieldset class="space-y-3 border-t border-gray-100 pt-4 dark:border-dark-700">
            <label class="flex w-fit items-center gap-2.5 text-sm font-medium text-gray-800 dark:text-gray-200">
              <Toggle v-model="form.svg_enabled" data-test="iq-showcase-svg-enabled" />{{ t('iqShowcase.drawing') }}
            </label>
            <template v-if="form.svg_enabled">
              <div class="grid gap-4 md:grid-cols-3">
                <div>
                  <label class="input-label" for="iq-showcase-f-prompt-mode">{{ t('iqShowcase.admin.fields.prompt') }}</label>
                  <select id="iq-showcase-f-prompt-mode" v-model="customPrompt" data-test="iq-showcase-prompt-mode" class="input">
                    <option :value="false">{{ t('iqShowcase.admin.fields.promptGlobal') }}</option>
                    <option :value="true">{{ t('iqShowcase.admin.fields.promptCustom') }}</option>
                  </select>
                </div>
                <div>
                  <label class="input-label" for="iq-showcase-f-interval">{{ t('iqShowcase.admin.fields.interval') }}</label>
                  <input id="iq-showcase-f-interval" v-model.number="form.interval_minutes" data-test="iq-showcase-interval" type="number" min="1" max="1440" class="input" />
                </div>
                <div>
                  <label class="input-label" for="iq-showcase-f-cards">{{ t('iqShowcase.admin.fields.maxCards') }}</label>
                  <input id="iq-showcase-f-cards" v-model.number="form.max_cards" type="number" min="1" max="100" class="input" />
                </div>
              </div>
              <div v-if="customPrompt">
                <textarea v-model="prompt" data-test="iq-showcase-prompt" rows="4" class="input text-sm" :aria-label="t('iqShowcase.admin.fields.prompt')"></textarea>
                <p class="input-hint">{{ t('iqShowcase.admin.fields.promptHint') }}</p>
              </div>
            </template>
          </fieldset>
        </div>
      </details>
    </div>

    <template #footer>
      <div class="flex w-full flex-wrap items-center justify-between gap-3">
        <div class="flex items-center gap-4">
          <label class="flex items-center gap-2.5 text-sm text-gray-700 dark:text-gray-300">
            <Toggle v-model="form.enabled" data-test="iq-showcase-enabled" />
            {{ t('iqShowcase.admin.fields.enabled') }}
          </label>
          <span class="text-sm tabular-nums text-gray-500 dark:text-gray-400" data-test="iq-showcase-estimate">{{ t('iqShowcase.admin.estimate', { n: perDay }) }}</span>
        </div>
        <div class="flex gap-3">
          <button type="button" class="btn btn-secondary" @click="emit('close')">{{ t('common.cancel') }}</button>
          <button type="button" class="btn btn-primary" data-test="iq-showcase-save" :disabled="saving || !canSave" @click="save">
            {{ saving ? t('common.saving') : t('common.save') }}
          </button>
        </div>
      </div>
    </template>
  </BaseDialog>
</template>

<script setup lang="ts">
import { computed, reactive, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import BaseDialog from '@/components/common/BaseDialog.vue'
import Toggle from '@/components/common/Toggle.vue'
import Icon from '@/components/icons/Icon.vue'
import { iqPoints, iqRequestsPerDay } from '@/components/iq/iqStatus'
import { IQ_SHOWCASE_PROTOCOLS, defaultIQShowcaseProtocol, iqShowcaseAdminAPI } from '@/api/admin/iqShowcase'
import type { IQShowcaseItem, IQShowcaseItemInput, IQShowcaseKeyOption, IQShowcaseProtocol } from '@/api/admin/iqShowcase'
import type { IQProbeQuestionSet } from '@/api/admin/iqProbe'
import { useAppStore } from '@/stores/app'
import { extractI18nErrorMessage } from '@/utils/apiError'

const props = defineProps<{
  show: boolean
  editing: IQShowcaseItem | null
  groups: Array<{ id: number; name: string; platform: string }>
  sets: IQProbeQuestionSet[]
}>()
const emit = defineEmits<{ close: []; saved: [] }>()

const { t } = useI18n()
const appStore = useAppStore()
const efforts = ['none', 'minimal', 'low', 'medium', 'high', 'xhigh']

/** The server's defaults for a new monitor. */
const defaults = {
  title: '',
  group_id: 0,
  protocol: 'openai_responses' as IQShowcaseProtocol,
  model: '',
  reasoning_effort: '',
  max_output_tokens: 0,
  svg_enabled: true,
  interval_minutes: 10,
  max_cards: 12,
  enabled: true,
  public: true,
  sort_order: 0,
  logic_enabled: true,
  logic_set_id: 0,
  logic_interval_minutes: 10,
  alert_low_enabled: false,
  alert_invalid_enabled: true,
  alert_low_rounds: 2,
  alert_invalid_rounds: 3,
}
const form = reactive({ ...defaults })
type Field = keyof typeof defaults
const fields = Object.keys(defaults) as Field[]

const customPrompt = ref(false)
const prompt = ref('')
/** Percent. */
const threshold = ref(70)
/** null: the server picks, or keeps what the item has. */
const keyId = ref<number | null>(null)
const keys = ref<IQShowcaseKeyOption[]>([])
const keysLoading = ref(false)
const models = ref<string[]>([])
const modelsLoading = ref(false)
const modelTouched = ref(false)
const saving = ref(false)
/** The form as it opened; an edit sends only what differs from it. */
let opened = { ...defaults, customPrompt: false, prompt: '' }
// Opens for an item that already uses one of its fields, so an edit never
// hides settings that are in effect.
const advancedOpen = ref(false)
let groupSeq = 0

const effortApplies = computed(() => form.protocol === 'openai_responses' || form.protocol === 'openai_chat')
const keepsGroup = computed(() => props.editing !== null && props.editing.group_id === form.group_id)
/** The key in use when it can no longer be picked, so the field still says what it is. */
const keptKey = computed(() => {
  const e = props.editing
  if (!e || !keepsGroup.value || e.api_key_id === null || keys.value.some((k) => k.id === e.api_key_id)) return null
  return { id: e.api_key_id, label: `${e.api_key_name || '#' + e.api_key_id} · ${e.api_key_masked}` }
})
/** 0 stands for the built-in set. */
const setOptions = computed(() => {
  const options = props.sets.map((s) => ({ id: s.builtin ? 0 : s.id, label: s.name, questions: s.enabled_count }))
  return options.some((o) => o.id === 0) ? options : [{ id: 0, label: t('iqProbe.sets.builtin'), questions: 0 }, ...options]
})
const perDay = computed(() =>
  form.enabled
    ? iqRequestsPerDay({
        svg: form.svg_enabled,
        svgInterval: form.interval_minutes,
        logic: form.logic_enabled,
        logicInterval: form.logic_interval_minutes,
        questions: setOptions.value.find((o) => o.id === form.logic_set_id)?.questions ?? 0,
      })
    : 0,
)
// An emptied number field holds '', which the server would refuse to parse.
const numbersValid = computed(() => fields.every((f) => typeof defaults[f] !== 'number' || Number.isInteger(form[f])) && Number.isFinite(threshold.value))
const canSave = computed(() => form.group_id > 0 && form.model !== '' && numbersValid.value && (!form.svg_enabled || !customPrompt.value || prompt.value.trim() !== ''))

function showError(err: unknown) {
  appStore.showError(extractI18nErrorMessage(err, t, 'iqShowcase.errors', t('common.error')))
}

/** Loads what depends on the group; answers for a group left behind are dropped. */
async function loadGroup(groupId: number, preselect: boolean) {
  const seq = ++groupSeq
  keys.value = []
  models.value = []
  keysLoading.value = modelsLoading.value = groupId > 0
  if (!groupId) return
  await Promise.all([
    iqShowcaseAdminAPI
      .keyOptions(groupId)
      .then(({ data }) => {
        if (seq === groupSeq) keys.value = data ?? []
      })
      .catch((err) => {
        if (seq === groupSeq) showError(err)
      })
      .finally(() => {
        if (seq === groupSeq) keysLoading.value = false
      }),
    iqShowcaseAdminAPI
      .models(groupId)
      .then(({ data }) => {
        if (seq !== groupSeq) return
        models.value = (data.models ?? []).slice(0, 6).map((m) => m.model)
        if (preselect && !modelTouched.value && models.value.length) form.model = models.value[0]
      })
      // Candidates are a convenience; the name can still be typed.
      .catch(() => {})
      .finally(() => {
        if (seq === groupSeq) modelsLoading.value = false
      }),
  ])
}

function onGroupChanged() {
  const e = props.editing
  const back = keepsGroup.value
  keyId.value = back ? e!.api_key_id : null
  form.model = back ? e!.model : ''
  modelTouched.value = back
  const group = props.groups.find((g) => g.id === form.group_id)
  form.protocol = back ? e!.protocol : defaultIQShowcaseProtocol(group?.platform ?? '')
  void loadGroup(form.group_id, !back)
}

function pickModel(model: string) {
  form.model = model
  modelTouched.value = true
}

watch(
  () => props.show,
  (open) => {
    if (!open) {
      groupSeq++
      return
    }
    Object.assign(form, defaults)
    const e = props.editing
    if (e) for (const f of fields) Object.assign(form, { [f]: e[f] })
    // A title that is only the model name keeps following the model.
    if (e && e.title === e.model) form.title = ''
    const builtin = props.sets.find((s) => s.builtin)
    if (form.logic_set_id === builtin?.id) form.logic_set_id = 0
    keyId.value = e?.api_key_id ?? null
    customPrompt.value = !!e && e.prompt_rev === null
    prompt.value = e?.prompt ?? ''
    opened = { ...form, customPrompt: customPrompt.value, prompt: prompt.value }
    threshold.value = iqPoints(e?.alert_threshold ?? 0.7)
    modelTouched.value = !!e
    const basic: Field[] = ['group_id', 'model', 'enabled', 'protocol']
    advancedOpen.value = !!e && (customPrompt.value || fields.some((f) => !basic.includes(f) && form[f] !== defaults[f]) || e.protocol !== defaultIQShowcaseProtocol(e.group_platform))
    void loadGroup(form.group_id, false)
  },
  { immediate: true },
)

/** Leaves out what was not touched, so another administrator's change to it stays. */
function changedOnly(input: IQShowcaseItemInput): IQShowcaseItemInput {
  const out = { ...input }
  for (const f of fields) if (input[f] === opened[f]) delete out[f]
  // Chosen together with the new group.
  if (form.group_id !== opened.group_id) Object.assign(out, { model: input.model, protocol: input.protocol })
  // An empty title follows the model.
  if (form.title === '' && 'model' in out) out.title = ''
  if (customPrompt.value === opened.customPrompt && (!customPrompt.value || prompt.value === opened.prompt)) {
    delete out.use_global_prompt
    delete out.prompt
  }
  return out
}

async function save() {
  saving.value = true
  try {
    const e = props.editing
    const input: IQShowcaseItemInput = { ...form, reasoning_effort: effortApplies.value ? form.reasoning_effort : '' }
    // Percent rounding must not turn an untouched threshold into an edit.
    if (!e || threshold.value !== iqPoints(e.alert_threshold)) input.alert_threshold = threshold.value / 100
    input.use_global_prompt = !customPrompt.value
    if (customPrompt.value) input.prompt = prompt.value
    if (keyId.value !== null && !(keepsGroup.value && keyId.value === e?.api_key_id)) input.api_key_id = keyId.value
    if (e) await iqShowcaseAdminAPI.updateItem(e.id, changedOnly(input))
    else await iqShowcaseAdminAPI.createItem(input)
    appStore.showSuccess(t('iqShowcase.admin.saved'))
    emit('saved')
  } catch (err) {
    showError(err)
  } finally {
    saving.value = false
  }
}
</script>
