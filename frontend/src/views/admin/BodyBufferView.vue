<template>
  <AppLayout>
    <div class="space-y-6">
      <!-- 现在有没有事 + 看哪段时间、哪个分组 -->
      <div class="flex flex-wrap items-center gap-3">
        <div class="bb-status mr-auto" :class="`bb-status-${status}`" data-test="body-buffer-status" :data-status="status">
          <span class="bb-status-dot" aria-hidden="true" />
          <span>{{ t(`admin.bodyBuffer.status.${status}`) }}</span>
        </div>
        <Select
          :model-value="timeRange"
          :options="timeRangeOptions"
          class="w-full sm:w-[130px]"
          data-test="body-buffer-range"
          @update:model-value="handleRangeChange"
        />
        <Select
          :model-value="groupId"
          :options="groupOptions"
          class="w-full sm:w-[180px]"
          data-test="body-buffer-group"
          @update:model-value="handleGroupChange"
        />
      </div>

      <!-- 两个数字 -->
      <div class="grid grid-cols-1 gap-4 md:grid-cols-2">
        <section class="card p-5" data-test="body-buffer-rejected">
          <h3 class="text-sm text-gray-500 dark:text-dark-400">{{ t('admin.bodyBuffer.rejected.title') }}</h3>
          <div class="mt-2 flex items-baseline gap-3">
            <span
              class="text-3xl font-semibold tabular-nums"
              :class="rejectedTotal.rejected > 0 ? 'text-red-600 dark:text-red-400' : 'text-gray-900 dark:text-white'"
              data-test="body-buffer-rejected-count"
            >
              {{ metrics ? formatCount(rejectedTotal.rejected) : '—' }}
            </span>
            <span class="text-sm text-gray-500 dark:text-dark-400" data-test="body-buffer-rejected-share">
              {{ rejectedShare }}
            </span>
          </div>
        </section>

        <section class="card p-5" data-test="body-buffer-memory">
          <h3 class="text-sm text-gray-500 dark:text-dark-400">{{ t('admin.bodyBuffer.memory.title') }}</h3>
          <div class="mt-2 flex items-baseline gap-3">
            <span class="text-3xl font-semibold tabular-nums text-gray-900 dark:text-white" data-test="body-buffer-memory-percent">
              {{ formatPercent(memoryRatio, 0) }}
            </span>
            <span class="text-sm text-gray-500 dark:text-dark-400" data-test="body-buffer-memory-detail">
              {{ memoryDetail }}
            </span>
          </div>
          <div
            class="bb-meter mt-3"
            role="progressbar"
            :aria-valuenow="memoryPercent"
            aria-valuemin="0"
            aria-valuemax="100"
            :aria-label="t('admin.bodyBuffer.memory.title')"
          >
            <div class="bb-meter-fill" :class="`bb-meter-${memoryLevel}`" :style="{ width: `${memoryPercent}%` }" />
          </div>
        </section>
      </div>

      <!-- 内存紧张时把等待中的请求原文挪到磁盘 -->
      <BodySpillPanel :groups="groups" />

      <div v-if="showEmpty" class="card" data-test="body-buffer-empty">
        <EmptyState :title="t('admin.bodyBuffer.empty')" />
      </div>

      <template v-else>
        <!-- 两张图 -->
        <div class="grid grid-cols-1 gap-4 xl:grid-cols-2">
          <BodyBufferBarChart
            :title="t('admin.bodyBuffer.rejected.title')"
            :labels="labels"
            :data="series.rejected"
            :color="SERIES_COLORS.red"
            :zero-text="t('admin.bodyBuffer.rejected.none')"
            :loading="loading"
            data-test="body-buffer-chart-rejected"
          />
          <BodyBufferLineChart
            :title="t('admin.bodyBuffer.memory.title')"
            :labels="labels"
            :series="bufferSeries"
            :incomplete="noIncomplete"
            :loading="loading"
            unit="GiB"
            data-test="body-buffer-chart-buffer"
          />
        </div>

        <!-- 谁受影响 -->
        <section v-if="groupId === null" class="card p-5" data-test="body-buffer-groups">
          <h3 class="mb-3 text-sm font-semibold text-gray-900 dark:text-white">{{ t('admin.bodyBuffer.groups.title') }}</h3>
          <p v-if="affectedGroups.length === 0" class="text-sm text-gray-400 dark:text-dark-400" data-test="body-buffer-groups-none">
            {{ t('admin.bodyBuffer.groups.none') }}
          </p>
          <table v-else class="w-full text-sm">
            <thead>
              <tr class="text-left text-xs text-gray-500 dark:text-dark-400">
                <th class="pb-2 font-medium">{{ t('admin.bodyBuffer.groups.group') }}</th>
                <th class="pb-2 text-right font-medium">{{ t('admin.bodyBuffer.groups.requests') }}</th>
                <th class="pb-2 text-right font-medium">{{ t('admin.bodyBuffer.groups.rejected') }}</th>
                <th class="pb-2 text-right font-medium">{{ t('admin.bodyBuffer.groups.share') }}</th>
              </tr>
            </thead>
            <tbody>
              <tr
                v-for="row in affectedGroups"
                :key="row.group_id"
                class="bb-group-row border-t border-gray-100 dark:border-dark-700"
                data-test="body-buffer-group-row"
              >
                <td class="py-2">
                  <button type="button" class="bb-group-link" @click="handleGroupChange(row.group_id)">
                    {{ groupName(row.group_id) }}
                  </button>
                </td>
                <td class="py-2 text-right tabular-nums">{{ formatCount(row.requests) }}</td>
                <td class="py-2 text-right font-medium tabular-nums text-red-600 dark:text-red-400">
                  {{ formatCount(row.rejected) }}
                </td>
                <td class="py-2 text-right tabular-nums">{{ formatPercent(row.requests > 0 ? row.rejected / row.requests : null) }}</td>
              </tr>
            </tbody>
          </table>
        </section>
      </template>

      <!-- 排查问题时才需要的内容，默认收起 -->
      <details class="card" data-test="body-buffer-more" @toggle="handleMoreToggle">
        <summary class="bb-more-summary">{{ t('admin.bodyBuffer.more.title') }}</summary>
        <div v-if="moreOpen" class="space-y-4 border-t border-gray-100 p-5 dark:border-dark-700">
          <label class="flex items-center gap-3 text-sm text-gray-700 dark:text-gray-300">
            <Toggle :model-value="enabled" data-test="body-buffer-toggle" @update:model-value="handleToggle" />
            <span>{{ t('admin.bodyBuffer.more.record') }}</span>
          </label>

          <div class="flex flex-wrap gap-2 text-xs">
            <span class="badge badge-gray" data-test="body-buffer-heap">
              {{ t('admin.bodyBuffer.series.heap') }} {{ formatGiB(summary?.mem?.heap_objects?.peak) }}
            </span>
            <span class="badge badge-gray" data-test="body-buffer-container">
              {{ t('admin.bodyBuffer.series.container') }} {{ formatGiB(summary?.mem?.container?.peak) }}
            </span>
            <span
              class="badge"
              :class="unknownRejected > 0 ? 'badge-warning' : 'badge-gray'"
              data-test="body-buffer-unknown-rejected"
            >
              {{ t('admin.bodyBuffer.badges.unknownSize') }} {{ unknownRejected }}
            </span>
            <span v-if="incompletePoints > 0" class="badge badge-warning" data-test="body-buffer-incomplete">
              {{ t('admin.bodyBuffer.incomplete') }} {{ incompletePoints }}
            </span>
          </div>

          <div class="grid grid-cols-1 gap-4 xl:grid-cols-2">
            <BodyBufferLineChart
              :title="t('admin.bodyBuffer.charts.memory')"
              :labels="labels"
              :series="memorySeries"
              :incomplete="series.incomplete"
              :loading="loading"
              unit="GiB"
              data-test="body-buffer-chart-memory"
            >
              <template #badges>
                <span class="badge badge-gray">{{ t('admin.bodyBuffer.badges.global') }}</span>
              </template>
            </BodyBufferLineChart>

            <BodyBufferLineChart
              :title="t('admin.bodyBuffer.charts.reject')"
              :labels="labels"
              :series="rejectSeries"
              :incomplete="series.incomplete"
              :loading="loading"
              unit="%"
              data-test="body-buffer-chart-reject"
            />

            <BodyBufferLineChart
              :title="t('admin.bodyBuffer.charts.wait')"
              :labels="labels"
              :series="waitSeries"
              :incomplete="series.incomplete"
              :loading="loading"
              unit="s"
              data-test="body-buffer-chart-wait"
            >
              <template #badges>
                <span class="badge badge-gray">{{ t('admin.bodyBuffer.badges.global') }}</span>
                <span class="badge badge-gray" data-test="body-buffer-wait-samples">
                  {{ t('admin.bodyBuffer.badges.samples') }} {{ waitSamples }}
                </span>
                <span
                  class="badge"
                  :class="waitMissing > 0 ? 'badge-warning' : 'badge-gray'"
                  data-test="body-buffer-wait-missing"
                >
                  {{ t('admin.bodyBuffer.badges.missing') }} {{ waitMissing }}
                </span>
              </template>
            </BodyBufferLineChart>

            <BodyBufferLineChart
              v-if="series.spill.hasData"
              :title="t('admin.bodyBuffer.charts.spill')"
              :labels="labels"
              :series="spillSeries"
              :incomplete="series.incomplete"
              :loading="loading"
              :digits="0"
              data-test="body-buffer-chart-spill"
            >
              <template #badges>
                <span class="badge badge-gray">{{ t('admin.bodyBuffer.badges.global') }}</span>
              </template>
            </BodyBufferLineChart>

            <BodyBufferLineChart
              :title="t('admin.bodyBuffer.charts.retry')"
              :labels="labels"
              :series="retrySeries"
              :incomplete="series.incomplete"
              :loading="loading"
              unit="%"
              :digits="1"
              :y-max="100"
              data-test="body-buffer-chart-retry"
            >
              <template #badges>
                <span class="badge badge-gray">{{ t('admin.bodyBuffer.badges.http') }}</span>
              </template>
            </BodyBufferLineChart>
          </div>
        </div>
      </details>
    </div>

    <ConfirmDialog
      :show="confirmStop"
      :title="t('admin.bodyBuffer.more.stopTitle')"
      :message="t('admin.bodyBuffer.more.stopMessage')"
      danger
      @confirm="confirmStopRecording"
      @cancel="confirmStop = false"
    />
  </AppLayout>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { adminAPI } from '@/api/admin'
import type { BodyBufferGroupRow, BodyBufferMetrics, BodyBufferMetricsParams } from '@/api/admin/bodyBuffer'
import { useAppStore } from '@/stores/app'
import AppLayout from '@/components/layout/AppLayout.vue'
import ConfirmDialog from '@/components/common/ConfirmDialog.vue'
import EmptyState from '@/components/common/EmptyState.vue'
import Select from '@/components/common/Select.vue'
import Toggle from '@/components/common/Toggle.vue'
import BodyBufferBarChart from '@/components/admin/bodyBuffer/BodyBufferBarChart.vue'
import BodyBufferLineChart from '@/components/admin/bodyBuffer/BodyBufferLineChart.vue'
import BodySpillPanel from '@/components/admin/bodyBuffer/BodySpillPanel.vue'
import type { BodyBufferChartSeries } from '@/components/admin/bodyBuffer/BodyBufferLineChart.vue'
import {
  BUFFER_TIGHT_RATIO,
  bufferStatus,
  buildBodyBufferSeries,
  formatBucketLabel,
  formatCount,
  formatGiB,
  formatPercent,
  recentUsageRatio,
  sizesTotal,
  waitMissingCount
} from '@/components/admin/bodyBuffer/bodyBufferSeries'

type RangeKey = '1h' | '6h' | '24h' | '7d'

const RANGE_MINUTES: Record<RangeKey, number> = { '1h': 60, '6h': 360, '24h': 1440, '7d': 10080 }
const REFRESH_INTERVAL_MS = 60_000
// 「受影响的分组」最多列出几行。
const AFFECTED_GROUPS_LIMIT = 8
const SERIES_COLORS = {
  blue: '#3b82f6',
  green: '#10b981',
  purple: '#8b5cf6',
  amber: '#f59e0b',
  red: '#ef4444',
  gray: '#9ca3af'
}

const { t } = useI18n()
const appStore = useAppStore()

const enabled = ref(false)
const togglePending = ref(false)
const confirmStop = ref(false)
const moreOpen = ref(false)
const timeRange = ref<RangeKey>('1h')
const groupId = ref<number | null>(null)
const groups = ref<Array<{ id: number; name: string }>>([])
const metrics = ref<BodyBufferMetrics | null>(null)
const groupRows = ref<BodyBufferGroupRow[]>([])
const loading = ref(false)

let fetchController: AbortController | null = null
let fetchSeq = 0
// 每次用户切换开关就加一；设置读取开始之后发生过切换，读取结果作废。
let settingsVersion = 0
let refreshTimer: ReturnType<typeof setInterval> | null = null

const timeRangeOptions = computed(() =>
  (Object.keys(RANGE_MINUTES) as RangeKey[]).map((key) => ({ value: key, label: t(`admin.bodyBuffer.ranges.${key}`) }))
)

const groupOptions = computed(() => [
  { value: null, label: t('admin.bodyBuffer.allGroups') },
  ...groups.value.map((g) => ({ value: g.id, label: g.name }))
])

const series = computed(() => buildBodyBufferSeries(metrics.value?.points))
const labels = computed(() => series.value.buckets.map((b) => formatBucketLabel(b, RANGE_MINUTES[timeRange.value])))
// 首屏的图不标「不完整」，那是排查时才关心的细节。
const noIncomplete = computed(() => series.value.buckets.map(() => false))
// 没有可画的数据：结果为空，或筛选变更后加载失败（结果已清空且不在加载中）。
const showEmpty = computed(() => !series.value.hasData && (metrics.value !== null || !loading.value))

const summary = computed(() => metrics.value?.summary ?? null)
const recent = computed(() => metrics.value?.recent ?? null)
const incompletePoints = computed(() => summary.value?.incomplete_points ?? 0)
const unknownRejected = computed(() => summary.value?.unknown_size_rejected ?? 0)
const waitSamples = computed(() => summary.value?.wait?.paired ?? 0)
const waitMissing = computed(() => waitMissingCount(summary.value))

// 顶部状态：关着的时候明确说「未记录」，不要显示成正常。
const status = computed(() => {
  if (!metrics.value) return 'unknown'
  const current = bufferStatus(recent.value)
  return current === 'unknown' && !enabled.value ? 'off' : current
})

const rejectedTotal = computed(() => sizesTotal(summary.value?.sizes))
const rejectedShare = computed(() => {
  const { requests, rejected } = rejectedTotal.value
  if (!metrics.value || requests <= 0) return ''
  const total = `${t('admin.bodyBuffer.rejected.of')} ${formatCount(requests)}`
  if (rejected <= 0) return total
  return `${formatPercent(rejected / requests, rejected / requests < 0.001 ? 2 : 1)} · ${total}`
})

const memoryRatio = computed(() => recentUsageRatio(recent.value))
const memoryPercent = computed(() => {
  const ratio = memoryRatio.value
  return ratio === null ? 0 : Math.max(0, Math.min(100, Math.round(ratio * 100)))
})
const memoryLevel = computed(() => {
  const ratio = memoryRatio.value
  if (ratio === null) return 'ok'
  if (ratio >= 0.95) return 'full'
  return ratio >= BUFFER_TIGHT_RATIO ? 'tight' : 'ok'
})
const memoryDetail = computed(() => {
  const r = recent.value
  if (!r || r.budget_used === null || r.budget_limit === null) return ''
  return `${formatGiB(r.budget_used, 1)} / ${formatGiB(r.budget_limit, 1)}`
})

const affectedGroups = computed(() => groupRows.value.filter((row) => row.rejected > 0).slice(0, AFFECTED_GROUPS_LIMIT))

function groupName(id: number): string {
  if (id === 0) return t('admin.bodyBuffer.groups.unknown')
  return groups.value.find((g) => g.id === id)?.name ?? `#${id}`
}

// 有落盘数据时在首屏的内存图上多画一条「省下」，开没开、省了多少一眼能看到。
const bufferSeries = computed<BodyBufferChartSeries[]>(() => {
  const list: BodyBufferChartSeries[] = [
    { label: t('admin.bodyBuffer.memory.used'), color: SERIES_COLORS.blue, data: series.value.memory.budget },
    { label: t('admin.bodyBuffer.memory.limit'), color: SERIES_COLORS.gray, data: series.value.memory.limit, dashed: true }
  ]
  if (series.value.spill.saved.some((v) => v !== null && v > 0)) {
    list.push({ label: t('admin.bodyBuffer.spill.saved'), color: SERIES_COLORS.green, data: series.value.spill.saved })
  }
  return list
})

const spillSeries = computed<BodyBufferChartSeries[]>(() => [
  { label: t('admin.bodyBuffer.series.released'), color: SERIES_COLORS.green, data: series.value.spill.released },
  { label: t('admin.bodyBuffer.series.readbacks'), color: SERIES_COLORS.blue, data: series.value.spill.readbacks },
  { label: t('admin.bodyBuffer.series.faults'), color: SERIES_COLORS.red, data: series.value.spill.faults }
])

const memorySeries = computed<BodyBufferChartSeries[]>(() => [
  { label: t('admin.bodyBuffer.series.budget'), color: SERIES_COLORS.blue, data: series.value.memory.budget },
  { label: t('admin.bodyBuffer.series.heap'), color: SERIES_COLORS.green, data: series.value.memory.heap },
  { label: t('admin.bodyBuffer.series.container'), color: SERIES_COLORS.purple, data: series.value.memory.container }
])

const rejectSeries = computed<BodyBufferChartSeries[]>(() => [
  { label: t('admin.bodyBuffer.series.le1m'), color: SERIES_COLORS.green, data: series.value.reject.le1m },
  { label: t('admin.bodyBuffer.series.le5m'), color: SERIES_COLORS.amber, data: series.value.reject.le5m },
  { label: t('admin.bodyBuffer.series.gt5m'), color: SERIES_COLORS.red, data: series.value.reject.gt5m }
])

const waitSeries = computed<BodyBufferChartSeries[]>(() => [
  { label: t('admin.bodyBuffer.series.p50'), color: SERIES_COLORS.blue, data: series.value.wait.p50 },
  { label: t('admin.bodyBuffer.series.p90'), color: SERIES_COLORS.amber, data: series.value.wait.p90 }
])

const retrySeries = computed<BodyBufferChartSeries[]>(() => [
  { label: t('admin.bodyBuffer.charts.retry'), color: SERIES_COLORS.green, data: series.value.retry }
])

function errorText(err: unknown): string {
  const failure = err as { message?: string; response?: { data?: { message?: string } } }
  return failure?.response?.data?.message || failure?.message || t('common.error')
}

function isCanceledRequest(err: unknown): boolean {
  if (!err || typeof err !== 'object') return false
  const failure = err as { code?: unknown; name?: unknown }
  return failure.code === 'ERR_CANCELED' || failure.name === 'CanceledError' || failure.name === 'AbortError'
}

// silent：定时刷新失败不弹提示，避免每分钟重复打扰。
async function loadMetrics(silent = false) {
  fetchController?.abort()
  const controller = new AbortController()
  fetchController = controller
  const seq = ++fetchSeq

  const end = new Date()
  const start = new Date(end.getTime() - RANGE_MINUTES[timeRange.value] * 60_000)
  const window = { start_time: start.toISOString(), end_time: end.toISOString() }
  const params: BodyBufferMetricsParams = { ...window }
  if (groupId.value !== null) params.group_id = groupId.value

  loading.value = true
  try {
    const options = { signal: controller.signal }
    // 「受影响的分组」只在看全部分组时展示；它加载失败不影响主体。
    const groupsRequest =
      groupId.value === null
        ? adminAPI.bodyBuffer.getGroups(window, options).catch((err: unknown) => {
            if (!isCanceledRequest(err)) console.error('[BodyBufferView] Failed to load groups breakdown', err)
            return null
          })
        : Promise.resolve(null)
    const [data, breakdown] = await Promise.all([adminAPI.bodyBuffer.getMetrics(params, options), groupsRequest])
    if (seq !== fetchSeq) return
    metrics.value = data
    groupRows.value = breakdown?.groups ?? []
  } catch (err) {
    if (seq !== fetchSeq || isCanceledRequest(err)) return
    if (!silent) appStore.showError(errorText(err))
  } finally {
    if (seq === fetchSeq) {
      loading.value = false
      fetchController = null
    }
  }
}

async function loadSettings() {
  const version = settingsVersion
  try {
    const settings = await adminAPI.bodyBuffer.getSettings()
    // 读取期间用户切换过开关（不论保存是否已经返回），以切换结果为准。
    if (version === settingsVersion && !togglePending.value) enabled.value = settings.enabled === true
  } catch (err) {
    appStore.showError(errorText(err))
  }
}

async function loadGroups() {
  try {
    const list = await adminAPI.groups.getAll()
    groups.value = (list || []).map((g) => ({ id: g.id, name: g.name }))
  } catch (err) {
    console.error('[BodyBufferView] Failed to load groups', err)
    groups.value = []
  }
}

async function saveEnabled(next: boolean) {
  if (togglePending.value) return
  const previous = enabled.value
  settingsVersion++
  togglePending.value = true
  enabled.value = next
  try {
    const saved = await adminAPI.bodyBuffer.updateSettings({ enabled: next })
    enabled.value = saved?.enabled === true
  } catch (err) {
    enabled.value = previous
    appStore.showError(errorText(err))
  } finally {
    togglePending.value = false
  }
}

// 打开直接生效；关闭会让页面不再有新数据，先确认一次。
function handleToggle(next: boolean) {
  if (togglePending.value) return
  if (next) {
    void saveEnabled(true)
    return
  }
  confirmStop.value = true
}

function confirmStopRecording() {
  confirmStop.value = false
  void saveEnabled(false)
}

function handleMoreToggle(event: Event) {
  moreOpen.value = (event.target as HTMLDetailsElement).open
}

function handleRangeChange(value: string | number | boolean | null) {
  const key = String(value ?? '') as RangeKey
  if (!(key in RANGE_MINUTES) || key === timeRange.value) return
  timeRange.value = key
  // 筛选条件变了，旧结果不再对应新条件：先清空，加载失败时显示空态而不是旧数据。
  metrics.value = null
  groupRows.value = []
  void loadMetrics()
}

function handleGroupChange(value: string | number | boolean | null) {
  const id = typeof value === 'number' ? value : Number(value)
  const next = value !== null && value !== '' && Number.isFinite(id) && id > 0 ? id : null
  if (next === groupId.value) return
  groupId.value = next
  metrics.value = null
  groupRows.value = []
  void loadMetrics()
}

onMounted(() => {
  void loadSettings()
  void loadGroups()
  void loadMetrics()
  refreshTimer = setInterval(() => void loadMetrics(true), REFRESH_INTERVAL_MS)
})

onBeforeUnmount(() => {
  if (refreshTimer !== null) {
    clearInterval(refreshTimer)
    refreshTimer = null
  }
  fetchController?.abort()
  fetchController = null
})
</script>

<style scoped>
.bb-status {
  display: inline-flex;
  align-items: center;
  gap: 0.625rem;
  font-size: 1.125rem;
  font-weight: 600;
  line-height: 1.75rem;
}

.bb-status-dot {
  width: 0.75rem;
  height: 0.75rem;
  border-radius: 9999px;
  background-color: currentColor;
  box-shadow: 0 0 0 4px color-mix(in srgb, currentColor 18%, transparent);
}

.bb-status-ok {
  color: #059669;
}

.bb-status-tight {
  color: #d97706;
}

.bb-status-rejecting {
  color: #dc2626;
}

.bb-status-unknown,
.bb-status-off {
  color: #6b7280;
}

.bb-meter {
  height: 0.5rem;
  overflow: hidden;
  border-radius: 9999px;
  background-color: rgb(229 231 235);
}

:global(.dark) .bb-meter {
  background-color: rgb(55 65 81);
}

.bb-meter-fill {
  height: 100%;
  border-radius: 9999px;
  transition: width 0.3s ease;
}

.bb-meter-ok {
  background-color: #3b82f6;
}

.bb-meter-tight {
  background-color: #f59e0b;
}

.bb-meter-full {
  background-color: #ef4444;
}

.bb-group-link {
  color: inherit;
  text-align: left;
  text-decoration: underline;
  text-decoration-color: transparent;
  text-underline-offset: 3px;
}

.bb-group-link:hover,
.bb-group-link:focus-visible {
  text-decoration-color: currentColor;
}

.bb-more-summary {
  cursor: pointer;
  padding: 0.875rem 1.25rem;
  font-size: 0.875rem;
  color: rgb(107 114 128);
  user-select: none;
}

.bb-more-summary:hover {
  color: rgb(55 65 81);
}

:global(.dark) .bb-more-summary:hover {
  color: rgb(229 231 235);
}
</style>
