<template>
  <div class="space-y-4">
    <div class="flex flex-wrap items-center gap-3">
      <div class="inline-flex rounded-lg bg-gray-100 p-1 dark:bg-dark-800" role="group">
        <button
          v-for="s in scopes"
          :key="s"
          type="button"
          :data-test="`iq-runs-scope-${s}`"
          :aria-pressed="scope === s"
          :class="['rounded-md px-3 py-1.5 text-sm', scope === s ? 'bg-white font-medium text-gray-900 shadow-sm dark:bg-dark-600 dark:text-white' : 'text-gray-500 dark:text-gray-400']"
          @click="setScope(s)"
        >
          {{ t(`iqProbe.scope.${s}`) }}
        </button>
      </div>
      <select v-model="status" class="input w-40" @change="reload(1)">
        <option value="">{{ t('iqProbe.runs.allStatus') }}</option>
        <option v-for="s in statuses" :key="s" :value="s">{{ t(`iqProbe.status.${s}`) }}</option>
      </select>
      <select v-model="targetId" class="input w-72 max-w-full" data-test="iq-runs-target" @change="reload(1)">
        <option :value="0">{{ t('iqProbe.runs.allMonitors') }}</option>
        <option v-for="o in targets" :key="o.id" :value="o.id">{{ o.label }}</option>
      </select>
      <button type="button" class="btn btn-secondary text-sm" @click="reload(page)">{{ t('common.refresh') }}</button>
    </div>

    <div class="card overflow-x-auto">
      <table class="min-w-full text-sm">
        <thead class="bg-gray-50 text-left text-xs text-gray-500 dark:bg-dark-800 dark:text-gray-400">
          <tr>
            <th class="px-3 py-2">{{ t('iqProbe.runs.time') }}</th>
            <th class="px-3 py-2">{{ t(`iqProbe.scope.${scope}`) }}</th>
            <th class="px-3 py-2">{{ t('iqProbe.columns.model') }}</th>
            <th class="px-3 py-2">{{ t('iqProbe.columns.set') }}</th>
            <th class="px-3 py-2">{{ t('iqProbe.columns.score') }}</th>
            <th class="px-3 py-2">{{ t('iqProbe.runs.breakdown') }}</th>
            <th class="px-3 py-2 text-right">{{ t('iqProbe.detail.tokens') }}</th>
            <th v-if="scope === 'account'" class="px-3 py-2 text-right">{{ t('iqProbe.detail.cost') }}</th>
            <th class="px-3 py-2">{{ t('iqProbe.runs.message') }}</th>
          </tr>
        </thead>
        <tbody class="divide-y divide-gray-100 dark:divide-dark-700">
          <tr v-if="!loading && runs.length === 0">
            <td colspan="9" class="px-3 py-6 text-center text-gray-500">{{ t('iqProbe.runs.empty') }}</td>
          </tr>
          <tr
            v-for="r in runs"
            :key="r.id"
            :data-test="`iq-run-row-${r.id}`"
            class="cursor-pointer hover:bg-gray-50 dark:hover:bg-dark-800"
            :title="t('iqProbe.runs.clickHint')"
            tabindex="0"
            @click="selectedRun = r"
            @keydown.enter="selectedRun = r"
          >
            <td class="whitespace-nowrap px-3 py-2">
              {{ formatDateTime(r.started_at) }}
              <span v-if="r.trigger === 'manual'" class="ml-1 text-xs text-gray-400">{{ t('iqProbe.detail.manual') }}</span>
            </td>
            <td class="px-3 py-2">{{ r.target }}</td>
            <td class="px-3 py-2 font-mono text-xs">{{ r.model }}</td>
            <td class="px-3 py-2">{{ r.set_name }}</td>
            <td class="px-3 py-2"><IQProbeScoreBadge :status="r.status" :score="r.score" :message="r.message" /></td>
            <td class="whitespace-nowrap px-3 py-2 text-xs text-gray-600 dark:text-gray-300">
              {{ t('iqProbe.runs.breakdownValue', { c: r.correct_count, w: r.wrong_count, f: r.format_error_count, e: r.error_count }) }}
            </td>
            <td class="whitespace-nowrap px-3 py-2 text-right text-xs">{{ r.input_tokens }} / {{ r.output_tokens }}</td>
            <td v-if="r.cost_usd !== null" class="whitespace-nowrap px-3 py-2 text-right text-xs">${{ r.cost_usd.toFixed(4) }}</td>
            <td class="max-w-xs truncate px-3 py-2 text-xs text-gray-500" :title="r.message">{{ r.message }}</td>
          </tr>
        </tbody>
      </table>
    </div>
    <Pagination v-if="total > pageSize" :page="page" :total="total" :page-size="pageSize" :show-page-size-selector="false" @update:page="reload" />
    <IQProbeRunDialog :show="selectedRun !== null" :run="selectedRun" :load-answers="loadAnswers" @close="selectedRun = null" />
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import Pagination from '@/components/common/Pagination.vue'
import IQProbeScoreBadge from './IQProbeScoreBadge.vue'
import IQProbeRunDialog from './IQProbeRunDialog.vue'
import { accountAnswerDetail, accountRunDetail, groupAnswerDetail, groupRunDetail } from './iqRunDetail'
import type { IQAnswerDetail, IQRunDetail } from './iqRunDetail'
import { iqProbeAPI } from '@/api/admin/iqProbe'
import type { IQProbeMonitor, IQProbeRunStatus } from '@/api/admin/iqProbe'
import { iqShowcaseAdminAPI } from '@/api/admin/iqShowcase'
import type { IQShowcaseItem } from '@/api/admin/iqShowcase'
import { useAppStore } from '@/stores/app'
import { extractI18nErrorMessage } from '@/utils/apiError'
import { formatDateTime } from '@/utils/format'

type Scope = 'group' | 'account'
const props = defineProps<{ monitors: IQProbeMonitor[]; items: IQShowcaseItem[]; initialItemId?: number }>()

const { t } = useI18n()
const appStore = useAppStore()
const scopes: Scope[] = ['group', 'account']
const statuses: IQProbeRunStatus[] = ['scored', 'invalid', 'skipped', 'running']
const pageSize = 50

const scope = ref<Scope>('group')
const runs = ref<IQRunDetail[]>([])
const total = ref(0)
const page = ref(1)
const status = ref('')
const targetId = ref(props.initialItemId ?? 0)
const loading = ref(false)
const selectedRun = ref<IQRunDetail | null>(null)
let seq = 0

const targets = computed(() =>
  scope.value === 'group'
    ? props.items.map((it) => ({ id: it.id, label: `${it.group_name} / ${it.title}` }))
    : props.monitors.map((m) => ({ id: m.id, label: `${m.account_name} / ${m.model} / ${m.set_name}` })),
)

function setScope(s: Scope) {
  if (scope.value === s) return
  scope.value = s
  targetId.value = 0
  runs.value = []
  total.value = 0
  void reload(1)
}

async function fetchRuns(p: number): Promise<{ rows: IQRunDetail[]; total: number }> {
  const query = { page: p, page_size: pageSize, status: status.value || undefined }
  const id = targetId.value || undefined
  if (scope.value === 'group') {
    const { data } = await iqShowcaseAdminAPI.listRuns({ ...query, item_id: id })
    return { rows: (data.items ?? []).map(groupRunDetail), total: data.total ?? 0 }
  }
  const { data } = await iqProbeAPI.listRuns({ ...query, monitor_id: id })
  return { rows: (data.items ?? []).map(accountRunDetail), total: data.total ?? 0 }
}

async function reload(p: number) {
  const mine = ++seq
  page.value = p
  loading.value = true
  try {
    const res = await fetchRuns(p)
    if (mine !== seq) return
    runs.value = res.rows
    total.value = res.total
  } catch (err) {
    if (mine === seq) appStore.showError(extractI18nErrorMessage(err, t, 'iqProbe.errors', t('common.error')))
  } finally {
    if (mine === seq) loading.value = false
  }
}

async function loadAnswers(runId: number): Promise<IQAnswerDetail[]> {
  return scope.value === 'group'
    ? ((await iqShowcaseAdminAPI.listAnswers(runId)).data ?? []).map(groupAnswerDetail)
    : ((await iqProbeAPI.listRunAnswers(runId)).data ?? []).map(accountAnswerDetail)
}

onMounted(() => void reload(1))
</script>
