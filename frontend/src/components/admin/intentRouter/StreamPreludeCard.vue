<template>
  <div class="card space-y-4 p-5" data-test="stream-prelude">
    <div class="flex flex-wrap items-center justify-between gap-3">
      <label class="flex min-w-0 items-center gap-2.5">
        <input v-model="form.enabled" data-test="stream-prelude-enabled" type="checkbox" :disabled="saving" class="h-4 w-4 rounded border-gray-300 text-primary-600 focus:ring-primary-500" />
        <span class="text-sm font-semibold text-gray-900 dark:text-white">{{ t('intentRouter.streamPrelude.title') }}</span>
        <InfoTip :text="t('intentRouter.streamPrelude.intro')" :label="t('intentRouter.streamPrelude.title')" />
        <span v-if="status" data-test="stream-prelude-badge" class="rounded-full bg-primary-50 px-2 py-0.5 text-xs tabular-nums text-primary-700 dark:bg-primary-900/30 dark:text-primary-300" :title="t('intentRouter.streamPrelude.today', { n: status.days[0]?.sent ?? 0, failed: status.days[0]?.failed ?? 0 })">{{ status.days[0]?.sent ?? 0 }}</span>
        <span v-if="status && (status.days[0]?.failed ?? 0) > 0" class="text-xs text-red-600 dark:text-red-400">{{ t('intentRouter.streamPrelude.failedToday', { n: status.days[0]?.failed ?? 0 }) }}</span>
      </label>
      <div class="flex items-center gap-2">
        <span v-if="dirty" class="flex items-center gap-1 text-xs text-amber-700 dark:text-amber-300"><span class="h-1.5 w-1.5 rounded-full bg-amber-500"></span>{{ t('intentRouter.unsaved') }}</span>
        <span v-else class="text-xs text-gray-400">{{ t('intentRouter.savedSeparately') }}</span>
        <button type="button" data-test="stream-prelude-save" class="btn btn-primary btn-sm shrink-0" :disabled="loading || saving || !dirty" @click="save">
          {{ saving ? t('common.saving') : t('common.save') }}
        </button>
      </div>
    </div>

    <!-- Locked while saving: the response refills the form and would drop later edits. -->
    <fieldset :disabled="saving" data-test="stream-prelude-fields" class="min-w-0 space-y-4">
      <div>
        <label class="input-label flex items-center gap-1">{{ t('intentRouter.streamPrelude.delay') }} <InfoTip :text="t('intentRouter.streamPrelude.delayHint')" :label="t('intentRouter.streamPrelude.delay')" /></label>
        <div class="flex items-center gap-2 text-sm text-gray-700 dark:text-gray-300">
          <input v-model.number="form.delayMin" data-test="stream-prelude-delay-min" type="number" min="0" max="10000" step="100" class="input w-28" />
          <span>~</span>
          <input v-model.number="form.delayMax" data-test="stream-prelude-delay-max" type="number" min="0" max="10000" step="100" class="input w-28" />
          <span>ms</span>
        </div>
      </div>

      <div class="flex flex-wrap gap-6">
        <div>
          <label class="input-label flex items-center gap-1">{{ t('intentRouter.streamPrelude.sizeDelay') }} <InfoTip :text="t('intentRouter.streamPrelude.sizeDelayHint')" :label="t('intentRouter.streamPrelude.sizeDelay')" /></label>
          <div class="flex items-center gap-2 text-sm text-gray-700 dark:text-gray-300">
            <input v-model.number="form.sizeDelay" data-test="stream-prelude-size-delay" type="number" min="0" max="10000" step="100" class="input w-28" />
            <span>ms</span>
          </div>
        </div>
        <div>
          <label class="input-label flex items-center gap-1">{{ t('intentRouter.streamPrelude.event') }} <InfoTip :text="t('intentRouter.streamPrelude.eventHint')" :label="t('intentRouter.streamPrelude.event')" /></label>
          <input v-model.trim="form.event" data-test="stream-prelude-event" type="text" maxlength="64" class="input w-56 font-mono text-sm" />
        </div>
      </div>

      <div>
        <label class="input-label">{{ t('intentRouter.jev.scope') }}</label>
        <div class="flex flex-wrap gap-4 text-sm text-gray-700 dark:text-gray-300">
          <label class="flex items-center gap-2"><input v-model="form.scope" data-test="stream-prelude-scope-all" type="radio" value="all" />{{ t('intentRouter.jev.scopeAll') }}</label>
          <label class="flex items-center gap-2"><input v-model="form.scope" data-test="stream-prelude-scope-listed" type="radio" value="listed" />{{ t('intentRouter.jev.scopeListed') }}</label>
        </div>
        <div class="mt-4">
          <div class="input-label flex items-center gap-1">{{ t('intentRouter.streamPrelude.standard') }} <InfoTip :text="t('intentRouter.streamPrelude.standardHint')" :label="t('intentRouter.streamPrelude.standard')" /></div>
          <div class="flex flex-wrap gap-4 text-sm text-gray-700 dark:text-gray-300">
            <label v-for="option in standardOptions" :key="option.value" class="flex items-center gap-2"><input v-model="form.standard" :data-test="`stream-prelude-standard-${option.value || 'off'}`" type="radio" :value="option.value" />{{ t(`intentRouter.streamPrelude.${option.label}`) }}</label>
          </div>
        </div>
        <ScopePicker v-if="form.scope === 'listed'" v-model:users="form.users" v-model:keys="form.keys" test-prefix="stream-prelude" class="mt-3" />
        <div v-else data-test="stream-prelude-exclude" class="mt-4">
          <div data-test="stream-prelude-exclude-title" class="input-label flex items-center gap-1">{{ t(`intentRouter.streamPrelude.${listUse}`) }} <InfoTip :text="t(`intentRouter.streamPrelude.${listUse}Hint`)" :label="t(`intentRouter.streamPrelude.${listUse}`)" /></div>
          <ScopePicker v-model:users="form.excludeUsers" v-model:keys="form.excludeKeys" test-prefix="stream-prelude-exclude" />
          <p v-if="wholeExcluded" data-test="stream-prelude-exclude-whole" class="mt-2 break-words text-xs text-amber-700 dark:text-amber-300">{{ t(`intentRouter.streamPrelude.${listUse}Whole`, { users: wholeExcluded }) }}</p>
        </div>
      </div>
    </fieldset>

    <details v-if="status" data-test="stream-prelude-status" class="text-sm">
      <summary class="flex cursor-pointer select-none items-center justify-between gap-3 text-xs text-gray-500 dark:text-gray-400">
        <span>{{ t('intentRouter.details') }} · {{ t('intentRouter.streamPrelude.today', { n: status.days[0]?.sent ?? 0, failed: status.days[0]?.failed ?? 0 }) }}</span>
        <button type="button" class="text-xs text-primary-600 hover:underline dark:text-primary-400" @click.prevent="loadStatus">{{ t('intentRouter.jev.status.refresh') }}</button>
      </summary>
      <div class="mt-2 space-y-3 rounded-lg bg-gray-50 p-3 dark:bg-dark-800">
      <div class="overflow-x-auto">
        <table class="min-w-full text-xs">
          <thead class="text-left text-gray-500 dark:text-gray-400">
            <tr>
              <th class="py-1 pr-4"></th>
              <th v-for="day in status.days" :key="day.date" class="py-1 pr-4">{{ formatDay(day.date) }}</th>
            </tr>
          </thead>
          <tbody class="text-gray-700 dark:text-gray-300">
            <tr>
              <td class="py-1 pr-4 text-gray-500 dark:text-gray-400">{{ t('intentRouter.streamPrelude.sent') }}</td>
              <td v-for="day in status.days" :key="day.date" :data-test="`stream-prelude-day-${day.date}`" class="py-1 pr-4">{{ day.sent }}</td>
            </tr>
            <tr>
              <td class="py-1 pr-4 text-gray-500 dark:text-gray-400">{{ t('intentRouter.streamPrelude.failed') }}</td>
              <td v-for="day in status.days" :key="day.date" class="py-1 pr-4">{{ day.failed }}</td>
            </tr>
          </tbody>
        </table>
      </div>
      <div v-if="status.recent.length">
        <p class="mb-1 text-xs text-gray-500 dark:text-gray-400">{{ t('intentRouter.streamPrelude.recent', { n: status.recent.length }) }}</p>
        <div class="max-h-64 overflow-auto">
          <table class="min-w-full text-xs">
            <thead class="sticky top-0 bg-gray-50 text-left text-gray-500 dark:bg-dark-800 dark:text-gray-400">
              <tr>
                <th class="py-1 pr-4">{{ t('intentRouter.streamPrelude.time') }}</th>
                <th class="py-1 pr-4">{{ t('intentRouter.streamPrelude.user') }}</th>
                <th class="py-1 pr-4">{{ t('intentRouter.streamPrelude.key') }}</th>
                <th class="py-1 pr-4">{{ t('intentRouter.streamPrelude.model') }}</th>
                <th class="py-1 pr-4">{{ t('intentRouter.streamPrelude.endpoint') }}</th>
                <th class="py-1 pr-4">{{ t('intentRouter.streamPrelude.preludeMs') }}</th>
                <th class="py-1 pr-4">{{ t('intentRouter.streamPrelude.outputMs') }}</th>
                <th class="py-1 pr-4">{{ t('intentRouter.streamPrelude.heartbeats') }}</th>
                <th class="py-1">{{ t('intentRouter.streamPrelude.outcome') }}</th>
              </tr>
            </thead>
            <tbody class="text-gray-700 dark:text-gray-300">
              <tr v-for="(r, i) in status.recent" :key="i" data-test="stream-prelude-record">
                <td class="py-1 pr-4 whitespace-nowrap">{{ formatTime(r.time) }}</td>
                <td class="py-1 pr-4">#{{ r.user_id }}</td>
                <td class="py-1 pr-4">#{{ r.api_key_id }}</td>
                <td class="py-1 pr-4">{{ r.model }}</td>
                <td class="py-1 pr-4">{{ r.endpoint }}</td>
                <td class="py-1 pr-4 whitespace-nowrap">{{ formatMs(r.prelude_ms) }}</td>
                <td class="py-1 pr-4 whitespace-nowrap">{{ r.output_ms == null ? '—' : formatMs(r.output_ms) }}</td>
                <td class="py-1 pr-4">{{ r.heartbeats }}</td>
                <td class="py-1 whitespace-nowrap" :class="{ 'text-red-600 dark:text-red-400': r.outcome === 'failed' }">{{ t(`intentRouter.streamPrelude.outcomes.${r.outcome}`) }}</td>
              </tr>
            </tbody>
          </table>
        </div>
      </div>
      </div>
    </details>
  </div>
</template>

<script setup lang="ts">
import { computed, reactive, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { intentRoutersAPI } from '@/api/admin/intentRouters'
import type { OpenAIStreamPreludeConfig, OpenAIStreamPreludeStatus, OpenAIStreamPreludeView } from '@/api/admin/intentRouters'
import { useAppStore } from '@/stores/app'
import { extractI18nErrorMessage } from '@/utils/apiError'
import InfoTip from './InfoTip.vue'
import ScopePicker from './ScopePicker.vue'
import type { ScopeKey, ScopeUser } from './ScopePicker.vue'

const props = defineProps<{ groupId: number }>()
const emit = defineEmits<{ 'dirty-change': [dirty: boolean] }>()
const { t } = useI18n()
const appStore = useAppStore()

const defaultSizeDelay = 2500
const defaultEvent = 'response.heartbeat'
const form = reactive<{ enabled: boolean; delayMin: number; delayMax: number; sizeDelay: number; event: string; scope: 'all' | 'listed'; users: ScopeUser[]; keys: ScopeKey[]; excludeUsers: ScopeUser[]; excludeKeys: ScopeKey[]; standard: '' | 'listed' | 'all' }>({ enabled: false, delayMin: 800, delayMax: 1800, sizeDelay: defaultSizeDelay, event: defaultEvent, scope: 'all', users: [], keys: [], excludeUsers: [], excludeKeys: [], standard: '' })
const standardOptions = [{ value: '', label: 'standardOff' }, { value: 'listed', label: 'standardListed' }, { value: 'all', label: 'standardAll' }] as const
// What the list shown with scope "all" is for.
const listUse = computed(() => (form.standard === 'listed' ? 'standardUsers' : 'exclude'))
const baseline = ref('')
// Until the current group's setting has arrived, the form holds nothing
// worth saving.
const loading = ref(true)
const saving = ref(false)
const status = ref<OpenAIStreamPreludeStatus | null>(null)

function toConfig(): OpenAIStreamPreludeConfig {
  return { enabled: form.enabled, delay_min_ms: Number(form.delayMin) || 0, delay_max_ms: Number(form.delayMax) || 0, size_delay_max_ms: Number(form.sizeDelay) || 0, responses_event: form.event, scope: form.scope, user_ids: form.users.map((u) => u.id), api_keys: form.keys.map((k) => ({ id: k.id })), exclude_user_ids: form.excludeUsers.map((u) => u.id), exclude_api_keys: form.excludeKeys.map((k) => ({ id: k.id })), standard_opening: form.standard }
}
// An excluded user without a chosen key is excluded with every key, also after
// the last chosen key was removed: say so.
const wholeExcluded = computed(() => form.excludeUsers
  .filter((u) => !form.excludeKeys.some((k) => k.user_id === u.id))
  .map((u) => `#${u.id} ${u.email || t('intentRouter.jev.scopeDeleted')}`)
  .join(', '))
const dirty = computed(() => JSON.stringify(toConfig()) !== baseline.value)
// Nothing typed before this group's setting arrived can be lost.
watch(() => dirty.value && !loading.value, (now) => emit('dirty-change', now), { immediate: true })

type Labels = OpenAIStreamPreludeView['scope_labels']
function named(ids: number[] = [], labels: Labels['users'] = []): ScopeUser[] {
  const emails = new Map(labels.map((u) => [u.id, u.email]))
  return ids.map((id) => ({ id, email: emails.get(id) ?? '' }))
}
function namedKeys(keys: OpenAIStreamPreludeConfig['api_keys'] = [], labels: Labels['api_keys'] = []): ScopeKey[] {
  const names = new Map(labels.map((k) => [k.id, k.name]))
  return keys.map((k) => ({ id: k.id, user_id: k.user_id ?? 0, name: names.get(k.id) ?? '' }))
}

function fill(view: OpenAIStreamPreludeView) {
  form.enabled = view.config.enabled
  form.delayMin = view.config.delay_min_ms
  form.delayMax = view.config.delay_max_ms
  form.sizeDelay = view.config.size_delay_max_ms ?? defaultSizeDelay
  form.event = view.config.responses_event || defaultEvent
  form.scope = view.config.scope
  form.users = named(view.config.user_ids, view.scope_labels.users)
  form.keys = namedKeys(view.config.api_keys, view.scope_labels.api_keys)
  form.excludeUsers = named(view.config.exclude_user_ids, view.exclude_labels?.users)
  form.excludeKeys = namedKeys(view.config.exclude_api_keys, view.exclude_labels?.api_keys)
  form.standard = view.config.standard_opening ?? ''
  baseline.value = JSON.stringify(toConfig())
}

function reset() {
  form.enabled = false
  form.delayMin = 800
  form.delayMax = 1800
  form.sizeDelay = defaultSizeDelay
  form.event = defaultEvent
  form.scope = 'all'
  form.users = []
  form.keys = []
  form.excludeUsers = []
  form.excludeKeys = []
  form.standard = ''
  baseline.value = JSON.stringify(toConfig())
}

// Every load and save belongs to the group it was started for; switching
// groups starts a new generation and anything older is dropped.
let generation = 0
async function load() {
  const gen = ++generation
  const groupId = props.groupId
  loading.value = true
  reset()
  try {
    const view = (await intentRoutersAPI.streamPrelude(groupId)).data
    if (gen !== generation) return
    fill(view)
    loading.value = false
  } catch (err) {
    if (gen === generation) appStore.showError(extractI18nErrorMessage(err, t, 'intentRouter.errors', t('common.error')))
    return
  }
  await loadStatus()
}
let statusSeq = 0
async function loadStatus() {
  const seq = ++statusSeq
  const groupId = props.groupId
  try {
    const result = (await intentRoutersAPI.streamPreludeStatus(groupId)).data
    if (seq === statusSeq && groupId === props.groupId) status.value = result
  } catch {
    if (seq === statusSeq && groupId === props.groupId) status.value = null
  }
}

async function save() {
  if (saving.value || loading.value) return
  const gen = generation
  const groupId = props.groupId
  saving.value = true
  try {
    const view = (await intentRoutersAPI.saveStreamPrelude(groupId, toConfig())).data
    appStore.showSuccess(t('intentRouter.streamPrelude.saved'))
    // The admin has moved on to another group: its form is not this one's.
    if (gen === generation && view.group_id === props.groupId) fill(view)
  } catch (err) {
    appStore.showError(extractI18nErrorMessage(err, t, 'intentRouter.errors', t('common.error')))
  } finally {
    saving.value = false
  }
}

function formatDay(day: string) {
  return day.length === 8 ? `${day.slice(4, 6)}-${day.slice(6, 8)}` : day
}
function formatMs(ms: number) {
  return ms >= 1000 ? `${(ms / 1000).toFixed(1)}s` : `${ms}ms`
}
function formatTime(time: string) {
  const d = new Date(time)
  return Number.isNaN(d.getTime()) ? time : d.toLocaleString()
}

watch(() => props.groupId, () => {
  status.value = null
  void load()
}, { immediate: true })
</script>
