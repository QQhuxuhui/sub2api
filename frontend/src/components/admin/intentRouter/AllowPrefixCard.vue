<template>
  <div class="card p-5" data-test="allow-prefix">
    <div class="flex flex-wrap items-center justify-between gap-3">
      <div class="flex flex-wrap items-center gap-2">
        <h2 class="flex items-center gap-1 text-base font-semibold text-gray-900 dark:text-white">
          {{ t('intentRouter.allow.title') }}
          <InfoTip :text="t('intentRouter.allow.hint')" :label="t('intentRouter.allow.title')" />
        </h2>
        <span class="whitespace-nowrap rounded-full bg-primary-50 px-2 py-0.5 text-xs text-primary-700 dark:bg-primary-900/30 dark:text-primary-300">{{ t('intentRouter.templates.scopeBadge') }}</span>
        <span v-if="loaded" data-test="allow-prefix-count" class="text-xs tabular-nums text-gray-500 dark:text-gray-400">{{ items.length }}/{{ limit }}</span>
      </div>
      <button type="button" data-test="allow-prefix-refresh" class="btn btn-secondary text-sm" :disabled="loading" @click="load">{{ t('intentRouter.templates.refresh') }}</button>
    </div>
    <p class="mt-2 text-xs leading-5 text-gray-500 dark:text-gray-400">{{ t('intentRouter.allow.help') }}</p>

    <div class="mt-3 flex flex-col gap-2 sm:flex-row sm:items-start">
      <textarea v-model="draft" data-test="allow-prefix-input" rows="2" class="input flex-1 font-mono text-xs" :placeholder="t('intentRouter.allow.placeholder')"></textarea>
      <div class="flex items-center gap-2 sm:w-28 sm:flex-col sm:items-stretch">
        <button type="button" data-test="allow-prefix-add" class="btn btn-primary text-sm" :disabled="adding || !acceptable || full" @click="add">
          {{ adding ? t('intentRouter.allow.adding') : t('intentRouter.allow.add') }}
        </button>
        <span data-test="allow-prefix-chars" :class="['text-center text-xs tabular-nums', draft && !acceptable ? 'text-amber-700 dark:text-amber-300' : 'text-gray-400 dark:text-gray-500']">
          {{ t('intentRouter.allow.chars', { n: chars, min: MIN }) }}
        </span>
      </div>
    </div>

    <p v-if="loadError" data-test="allow-prefix-error" class="mt-3 text-sm text-red-600 dark:text-red-400">{{ loadError }}</p>
    <p v-else-if="loaded && items.length === 0" data-test="allow-prefix-empty" class="mt-3 text-sm text-gray-500 dark:text-gray-400">{{ t('intentRouter.allow.empty') }}</p>
    <div v-else-if="items.length" class="mt-3 overflow-x-auto" :class="{ 'opacity-60': loading }">
      <table class="min-w-full text-left text-sm">
        <thead class="text-xs text-gray-500 dark:text-gray-400">
          <tr>
            <th class="py-2 pr-4 font-medium">{{ t('intentRouter.allow.prefix') }}</th>
            <th class="whitespace-nowrap py-2 pr-4 text-right font-medium">{{ t('intentRouter.allow.hits') }}</th>
            <th class="whitespace-nowrap py-2 pr-4 font-medium">{{ t('intentRouter.allow.enabled') }}</th>
            <th class="py-2 font-medium"><span class="sr-only">{{ t('intentRouter.templates.actions') }}</span></th>
          </tr>
        </thead>
        <tbody class="divide-y divide-gray-100 dark:divide-dark-700">
          <tr v-for="item in items" :key="item.id" :data-test="`allow-prefix-row-${item.id}`" class="align-top text-gray-700 dark:text-gray-300">
            <td class="min-w-[16rem] max-w-2xl py-2 pr-4">
              <div :class="['whitespace-pre-wrap break-words font-mono text-xs', item.enabled ? '' : 'text-gray-400 dark:text-gray-500']">{{ item.prefix }}</div>
            </td>
            <td class="py-2 pr-4 text-right tabular-nums" :data-test="`allow-prefix-hits-${item.id}`">{{ item.hit_count.toLocaleString() }}</td>
            <td class="py-2 pr-4">
              <Toggle :model-value="item.enabled" :data-test="`allow-prefix-toggle-${item.id}`" :aria-label="t('intentRouter.allow.enabled')" :disabled="busy[item.id]" @update:model-value="setEnabled(item, $event)" />
            </td>
            <td class="whitespace-nowrap py-2 text-right">
              <button type="button" :data-test="`allow-prefix-delete-${item.id}`" class="text-xs text-red-600 hover:underline disabled:opacity-50 dark:text-red-400" :disabled="busy[item.id]" @click="pendingDelete = item">{{ t('common.delete') }}</button>
            </td>
          </tr>
        </tbody>
      </table>
    </div>

    <ConfirmDialog
      :show="pendingDelete !== null"
      :title="t('intentRouter.allow.deleteTitle')"
      :message="t('intentRouter.allow.deleteConfirm')"
      :confirm-text="t('common.delete')"
      :cancel-text="t('common.cancel')"
      danger
      @confirm="confirmDelete"
      @cancel="pendingDelete = null"
    />
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, reactive, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import ConfirmDialog from '@/components/common/ConfirmDialog.vue'
import Toggle from '@/components/common/Toggle.vue'
import { intentRoutersAPI } from '@/api/admin/intentRouters'
import type { IntentAllowPrefix } from '@/api/admin/intentRouters'
import { useAppStore } from '@/stores/app'
import { extractApiErrorCode, extractI18nErrorMessage } from '@/utils/apiError'
import InfoTip from './InfoTip.vue'
import { ALLOW_PREFIX_MIN_CHARS, allowPrefixAcceptable, allowPrefixChars } from './allowPrefix'

/** The number of enabled entries after every successful load, for the route flow. */
const emit = defineEmits<{ (e: 'enabled-count', count: number): void }>()

const MIN = ALLOW_PREFIX_MIN_CHARS
const { t } = useI18n()
const appStore = useAppStore()

const items = ref<IntentAllowPrefix[]>([])
const limit = ref(200)
const loaded = ref(false)
const loading = ref(false)
const loadError = ref('')
const draft = ref('')
const adding = ref(false)
const busy = reactive<Record<number, boolean>>({})
const pendingDelete = ref<IntentAllowPrefix | null>(null)
let seq = 0

const chars = computed(() => allowPrefixChars(draft.value))
const acceptable = computed(() => allowPrefixAcceptable(draft.value))
const full = computed(() => loaded.value && items.value.length >= limit.value)

function errorText(err: unknown, fallback: string) {
  return extractI18nErrorMessage(err, t, 'intentRouter.errors', fallback)
}

async function load() {
  const mine = ++seq
  loading.value = true
  try {
    const { data } = await intentRoutersAPI.listAllowPrefixes()
    if (mine !== seq) return
    items.value = data.items ?? []
    limit.value = data.limit || 200
    loaded.value = true
    loadError.value = ''
    emit('enabled-count', items.value.filter((x) => x.enabled).length)
  } catch (err) {
    if (mine !== seq) return
    loadError.value = errorText(err, t('intentRouter.allow.loadFailed'))
  } finally {
    if (mine === seq) loading.value = false
  }
}

// Every change is followed by a fresh read: the list is the server's.
async function change(run: () => Promise<unknown>, okText: string): Promise<boolean> {
  let ok = false
  try {
    await run()
    appStore.showSuccess(okText)
    ok = true
  } catch (err) {
    if (extractApiErrorCode(err) === 'INTENT_ALLOW_PREFIX_SAVED_NOT_APPLIED') {
      // Stored, only this instance has not picked it up yet.
      appStore.showError(t('intentRouter.errors.INTENT_ALLOW_PREFIX_SAVED_NOT_APPLIED'))
      ok = true
    } else {
      appStore.showError(errorText(err, t('common.error')))
    }
  }
  await load()
  return ok
}

async function add() {
  if (adding.value || !acceptable.value || full.value) return
  adding.value = true
  try {
    if (await change(() => intentRoutersAPI.createAllowPrefix(draft.value), t('intentRouter.allow.added'))) draft.value = ''
  } finally {
    adding.value = false
  }
}

async function setEnabled(item: IntentAllowPrefix, enabled: boolean) {
  busy[item.id] = true
  try {
    await change(() => intentRoutersAPI.setAllowPrefixEnabled(item.id, enabled), t(enabled ? 'intentRouter.allow.switchedOn' : 'intentRouter.allow.switchedOff'))
  } finally {
    busy[item.id] = false
  }
}

async function confirmDelete() {
  const item = pendingDelete.value
  pendingDelete.value = null
  if (!item) return
  busy[item.id] = true
  try {
    await change(() => intentRoutersAPI.deleteAllowPrefix(item.id), t('intentRouter.allow.deleted'))
  } finally {
    busy[item.id] = false
  }
}

onMounted(() => {
  void load()
})
</script>
