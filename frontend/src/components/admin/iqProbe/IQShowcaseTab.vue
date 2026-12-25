<template>
  <section class="space-y-3">
    <div class="flex flex-wrap items-center justify-between gap-3">
      <h2 class="text-base font-semibold text-gray-900 dark:text-white">{{ t('iqProbe.scope.group') }}</h2>
      <button type="button" class="btn btn-primary text-sm" data-test="iq-showcase-add" @click="openDialog(null)">{{ t('iqShowcase.admin.add') }}</button>
    </div>
    <div class="card overflow-x-auto">
      <table class="min-w-full text-sm">
        <thead class="bg-gray-50 text-left text-xs text-gray-500 dark:bg-dark-800 dark:text-gray-400">
          <tr>
            <th v-for="c in columns" :key="c" class="whitespace-nowrap px-3 py-2">{{ t(`iqShowcase.admin.columns.${c}`) }}</th>
            <th class="px-3 py-2 text-right">{{ t('common.actions') }}</th>
          </tr>
        </thead>
        <tbody class="divide-y divide-gray-100 dark:divide-dark-700">
          <tr v-if="items.length === 0">
            <td :colspan="columns.length + 1" class="px-3 py-8 text-center text-gray-500">{{ t('iqShowcase.admin.empty') }}</td>
          </tr>
          <tr v-for="it in items" :key="it.id" :data-test="`iq-showcase-row-${it.id}`" class="hover:bg-gray-50 dark:hover:bg-dark-800">
            <td class="whitespace-nowrap px-3 py-2">
              <span class="block font-medium text-gray-900 dark:text-white">{{ it.group_name || `#${it.group_id}` }}</span>
              <span class="block font-mono text-xs text-gray-500 dark:text-gray-400">{{ it.model }}</span>
              <span v-if="it.title !== it.model" class="block text-xs text-gray-500 dark:text-gray-400">{{ it.title }}</span>
            </td>
            <td class="px-3 py-2"><Toggle :model-value="it.public" :data-test="`iq-showcase-public-${it.id}`" :aria-label="t('iqShowcase.admin.columns.public')" @update:model-value="(v: boolean) => update(it, iqShowcaseAdminAPI.setPublic(it.id, v))" /></td>
            <td class="whitespace-nowrap px-3 py-2 text-xs">
              <template v-if="it.key_problem">
                <IQStatusLight :status="{ tone: 'bad', label: t(`iqShowcase.admin.keyProblem.${it.key_problem}`) }" />
                <button type="button" :data-test="`iq-showcase-rebind-${it.id}`" class="mt-1 block text-primary-600 hover:underline disabled:opacity-50 dark:text-primary-400" :disabled="busy.has(it.id)" @click="update(it, iqShowcaseAdminAPI.rebindKey(it.id))">{{ t('iqShowcase.admin.rebindKey') }}</button>
              </template>
              <span v-else class="font-mono text-gray-500 dark:text-gray-400" :title="it.api_key_name">{{ it.api_key_masked }}</span>
            </td>
            <td class="px-3 py-2">
              <div v-if="it.logic_enabled" class="w-36">
                <div class="mb-1 flex items-center justify-between gap-2">
                  <span class="font-semibold tabular-nums text-gray-900 dark:text-white">{{ it.score === null ? '—' : iqPoints(it.score) }}</span>
                  <IQStatusLight :status="logicStatus(it)" :title="it.logic_message" :data-test="`iq-showcase-logic-${it.id}`" />
                </div>
                <IQScoreBars compact :trend="it.trend" :threshold="iqThreshold(it)" />
              </div>
              <span v-else class="text-xs text-gray-400">{{ t('iqShowcase.admin.off') }}</span>
            </td>
            <td class="whitespace-nowrap px-3 py-2">
              <IQStatusLight :status="svgStatus(it)" :title="it.last_success === false ? it.last_error : ''" :data-test="`iq-showcase-status-${it.id}`" />
              <span v-if="it.last_result_at && it.svg_enabled" class="mt-0.5 block text-xs text-gray-500 dark:text-gray-400">{{ formatRelativeTime(it.last_result_at) }}</span>
            </td>
            <td class="whitespace-nowrap px-3 py-2 text-xs">
              <template v-if="it.logic_enabled">
                <IQStatusLight v-if="it.alert_low_enabled || it.alert_invalid_enabled" :status="alertStatus(it)" />
                <span v-else class="text-gray-400">{{ t('iqProbe.alertState.off') }}</span>
                <span v-if="it.alert_low_enabled" class="mt-0.5 block text-gray-500 dark:text-gray-400">{{ t('iqShowcase.admin.lowLine', { n: iqPoints(it.alert_threshold) }) }}</span>
                <button
                  v-else-if="it.suggestion.threshold !== null"
                  type="button"
                  :data-test="`iq-showcase-adopt-${it.id}`"
                  class="mt-0.5 block text-primary-600 hover:underline disabled:opacity-50 dark:text-primary-400"
                  :disabled="busy.has(it.id)"
                  @click="update(it, iqShowcaseAdminAPI.adoptThreshold(it))"
                >
                  {{ t('iqShowcase.admin.adopt', { n: iqPoints(it.suggestion.threshold) }) }}
                </button>
                <span v-else class="mt-0.5 block text-gray-400">{{ it.suggestion.note === 'baseline_too_low' ? t('iqShowcase.admin.baselineLow') : t('iqShowcase.admin.collecting', { n: it.suggestion.rounds, total: it.suggestion.needed }) }}</span>
              </template>
              <span v-else class="text-gray-400">—</span>
            </td>
            <td class="px-3 py-2"><Toggle :model-value="it.enabled" :data-test="`iq-showcase-enabled-${it.id}`" :aria-label="t('iqShowcase.admin.columns.enabled')" @update:model-value="(v: boolean) => update(it, iqShowcaseAdminAPI.setEnabled(it.id, v))" /></td>
            <td class="whitespace-nowrap px-3 py-2 text-right">
              <div class="flex justify-end gap-3">
                <button v-if="it.logic_enabled" type="button" :data-test="`iq-showcase-run-logic-${it.id}`" :class="link" :disabled="it.running_check !== ''" @click="runNow(it, 'logic')">{{ t('iqShowcase.admin.runLogic') }}</button>
                <button v-if="it.svg_enabled" type="button" :data-test="`iq-showcase-run-svg-${it.id}`" :class="link" :disabled="it.running_check !== ''" @click="runNow(it, 'svg')">{{ t('iqShowcase.admin.runSvg') }}</button>
                <button type="button" :class="link" @click="results = it">{{ t('iqShowcase.admin.results') }}</button>
                <button type="button" :data-test="`iq-showcase-edit-${it.id}`" :class="link" @click="openDialog(it)">{{ t('common.edit') }}</button>
                <button type="button" class="text-red-600 hover:underline dark:text-red-400" @click="remove(it)">{{ t('common.delete') }}</button>
              </div>
            </td>
          </tr>
        </tbody>
      </table>
    </div>

    <IQShowcaseItemDialog :show="dialog.show" :editing="dialog.editing" :groups="groups" :sets="sets" @close="dialog.show = false" @saved="onSaved" />
    <IQShowcaseResultsDialog :show="results !== null" :item="results" @close="results = null" />
  </section>
</template>

<script setup lang="ts">
import { onBeforeUnmount, reactive, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import Toggle from '@/components/common/Toggle.vue'
import IQScoreBars from '@/components/iq/IQScoreBars.vue'
import IQStatusLight from '@/components/iq/IQStatusLight.vue'
import { iqPoints, iqThreshold } from '@/components/iq/iqStatus'
import type { IQStatus } from '@/components/iq/iqStatus'
import IQShowcaseItemDialog from './IQShowcaseItemDialog.vue'
import IQShowcaseResultsDialog from './IQShowcaseResultsDialog.vue'
import { iqLogicStatus, iqSVGStatus } from './iqItemStatus'
import { iqShowcaseAdminAPI } from '@/api/admin/iqShowcase'
import type { IQShowcaseCheck, IQShowcaseItem } from '@/api/admin/iqShowcase'
import type { IQProbeQuestionSet } from '@/api/admin/iqProbe'
import { useAppStore } from '@/stores/app'
import { extractI18nErrorMessage } from '@/utils/apiError'
import { formatRelativeTime } from '@/utils/format'

const props = defineProps<{
  items: IQShowcaseItem[]
  groups: Array<{ id: number; name: string; platform: string }>
  sets: IQProbeQuestionSet[]
}>()
/** Asks the page to load the items again. */
const emit = defineEmits<{ changed: [] }>()

const { t } = useI18n()
const appStore = useAppStore()
const columns = ['target', 'public', 'key', 'score', 'drawing', 'alert', 'enabled']
const link = 'text-primary-600 hover:underline disabled:opacity-50 dark:text-primary-400'
const dialog = reactive<{ show: boolean; editing: IQShowcaseItem | null }>({ show: false, editing: null })
const results = ref<IQShowcaseItem | null>(null)
const busy = reactive(new Set<number>())
let pollTimer: ReturnType<typeof setInterval> | null = null

const logicStatus = (it: IQShowcaseItem) => iqLogicStatus(t, it)
const svgStatus = (it: IQShowcaseItem) => iqSVGStatus(t, it)

function alertStatus(it: IQShowcaseItem): IQStatus {
  return { tone: { ok: 'good', low: 'low', invalid: 'bad' }[it.alert_state] as IQStatus['tone'], label: t(`iqProbe.alertState.${it.alert_state}`) }
}

function showError(err: unknown) {
  appStore.showError(extractI18nErrorMessage(err, t, 'iqShowcase.errors', t('common.error')))
}

/** Every change ends with a reload, because it can also change scores and alerts. */
async function update(it: IQShowcaseItem, request: Promise<unknown>) {
  busy.add(it.id)
  try {
    await request
  } catch (err) {
    showError(err)
  } finally {
    busy.delete(it.id)
    emit('changed')
  }
}

async function runNow(it: IQShowcaseItem, check: IQShowcaseCheck) {
  try {
    await iqShowcaseAdminAPI.runItem(it.id, check)
    appStore.showSuccess(t('iqShowcase.admin.runStarted'))
  } catch (err) {
    showError(err)
  } finally {
    emit('changed')
  }
}

async function remove(it: IQShowcaseItem) {
  if (!confirm(t('iqShowcase.admin.confirmDelete', { title: `${it.group_name} / ${it.title}` }))) return
  await update(it, iqShowcaseAdminAPI.removeItem(it.id))
}

function openDialog(it: IQShowcaseItem | null) {
  dialog.editing = it
  dialog.show = true
}

function onSaved() {
  dialog.show = false
  emit('changed')
}

function stopPolling() {
  if (pollTimer) clearInterval(pollTimer)
  pollTimer = null
}

watch(
  () => props.items.some((it) => it.running_check !== ''),
  (running) => {
    if (!running) stopPolling()
    else if (!pollTimer) pollTimer = setInterval(() => emit('changed'), 5000)
  },
  { immediate: true },
)
onBeforeUnmount(stopPolling)

defineExpose({ add: () => openDialog(null) })
</script>
