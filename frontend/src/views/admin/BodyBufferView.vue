<template>
  <AppLayout>
    <div class="space-y-6">
      <!-- 采集开关、时间范围、分组 -->
      <div class="flex flex-wrap items-center justify-end gap-3">
        <span
          v-if="incompletePoints > 0"
          class="badge badge-warning mr-auto"
          data-test="body-buffer-incomplete"
        >
          {{ t('admin.bodyBuffer.incomplete') }} {{ incompletePoints }}
        </span>
        <label class="flex items-center gap-2 text-sm text-gray-700 dark:text-gray-300">
          <span>{{ t('admin.bodyBuffer.toggle') }}</span>
          <Toggle :model-value="enabled" data-test="body-buffer-toggle" @update:model-value="handleToggle" />
        </label>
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

      <!-- 指示块 -->
      <div class="grid grid-cols-1 gap-4 sm:grid-cols-2 xl:grid-cols-4">
        <StatCard
          v-for="tile in tiles"
          :key="tile.key"
          :title="tile.title"
          :value="tile.value"
          :icon="tile.icon"
          :icon-variant="tile.variant"
          :data-test="`body-buffer-tile-${tile.key}`"
        />
      </div>

      <div v-if="showEmpty" class="card" data-test="body-buffer-empty">
        <EmptyState :title="t('admin.bodyBuffer.empty')" />
      </div>

      <!-- 图表 -->
      <div v-else class="grid grid-cols-1 gap-4 xl:grid-cols-2">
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
        >
          <template #badges>
            <span
              class="badge"
              :class="unknownRejected > 0 ? 'badge-warning' : 'badge-gray'"
              data-test="body-buffer-unknown-rejected"
            >
              {{ t('admin.bodyBuffer.badges.unknownSize') }} {{ unknownRejected }}
            </span>
          </template>
        </BodyBufferLineChart>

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
  </AppLayout>
</template>

<script setup lang="ts">
import { computed, h, onBeforeUnmount, onMounted, ref } from 'vue'
import type { Component } from 'vue'
import { useI18n } from 'vue-i18n'
import { adminAPI } from '@/api/admin'
import type { BodyBufferMetrics, BodyBufferMetricsParams } from '@/api/admin/bodyBuffer'
import { useAppStore } from '@/stores/app'
import AppLayout from '@/components/layout/AppLayout.vue'
import EmptyState from '@/components/common/EmptyState.vue'
import Select from '@/components/common/Select.vue'
import StatCard from '@/components/common/StatCard.vue'
import Toggle from '@/components/common/Toggle.vue'
import Icon from '@/components/icons/Icon.vue'
import BodyBufferLineChart from '@/components/admin/bodyBuffer/BodyBufferLineChart.vue'
import type { BodyBufferChartSeries } from '@/components/admin/bodyBuffer/BodyBufferLineChart.vue'
import {
  budgetUsageRatio,
  buildBodyBufferSeries,
  cellRejected,
  formatBucketLabel,
  formatGiB,
  formatPercent,
  waitMissingCount
} from '@/components/admin/bodyBuffer/bodyBufferSeries'

type RangeKey = '1h' | '6h' | '24h' | '7d'
type TileVariant = 'primary' | 'success' | 'warning' | 'danger'

const RANGE_MINUTES: Record<RangeKey, number> = { '1h': 60, '6h': 360, '24h': 1440, '7d': 10080 }
const REFRESH_INTERVAL_MS = 60_000
const SERIES_COLORS = {
  blue: '#3b82f6',
  green: '#10b981',
  purple: '#8b5cf6',
  amber: '#f59e0b',
  red: '#ef4444'
}

const { t } = useI18n()
const appStore = useAppStore()

const enabled = ref(false)
const togglePending = ref(false)
const timeRange = ref<RangeKey>('1h')
const groupId = ref<number | null>(null)
const groups = ref<Array<{ id: number; name: string }>>([])
const metrics = ref<BodyBufferMetrics | null>(null)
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
// 没有可画的数据：结果为空，或筛选变更后加载失败（结果已清空且不在加载中）。
const showEmpty = computed(() => !series.value.hasData && (metrics.value !== null || !loading.value))

const summary = computed(() => metrics.value?.summary ?? null)
const incompletePoints = computed(() => summary.value?.incomplete_points ?? 0)
const unknownRejected = computed(() => summary.value?.unknown_size_rejected ?? 0)
const waitSamples = computed(() => summary.value?.wait?.paired ?? 0)
const waitMissing = computed(() => waitMissingCount(summary.value))

function icon(name: 'database' | 'cpu' | 'server' | 'ban'): Component {
  return { render: () => h(Icon, { name }) }
}
const tileIcons = { budget: icon('database'), heap: icon('cpu'), container: icon('server'), reject: icon('ban') }

function withDetail(label: string, detail: string): string {
  return detail ? `${label} · ${detail}` : label
}

const tiles = computed(() => {
  const s = summary.value
  const usage = budgetUsageRatio(s)
  const large = s?.sizes?.gt_5m
  const largeRejected = cellRejected(large)
  const usageVariant: TileVariant = usage === null ? 'primary' : usage >= 0.9 ? 'danger' : usage >= 0.7 ? 'warning' : 'primary'
  const rejectVariant: TileVariant = largeRejected > 0 ? 'danger' : 'success'
  return [
    {
      key: 'budget',
      title: withDetail(
        t('admin.bodyBuffer.tiles.budget'),
        s ? `${formatGiB(s.mem?.budget_used?.peak)} / ${formatGiB(s.mem?.budget_limit?.peak)}` : ''
      ),
      value: formatPercent(usage),
      icon: tileIcons.budget,
      variant: usageVariant
    },
    {
      key: 'heap',
      title: t('admin.bodyBuffer.tiles.heap'),
      value: formatGiB(s?.mem?.heap_objects?.peak),
      icon: tileIcons.heap,
      variant: 'primary' as TileVariant
    },
    {
      key: 'container',
      title: t('admin.bodyBuffer.tiles.container'),
      value: formatGiB(s?.mem?.container?.peak),
      icon: tileIcons.container,
      variant: 'primary' as TileVariant
    },
    {
      key: 'reject',
      title: withDetail(t('admin.bodyBuffer.tiles.largeReject'), large ? `${largeRejected} / ${large.n}` : ''),
      value: formatPercent(s?.large_reject_rate),
      icon: tileIcons.reject,
      variant: rejectVariant
    }
  ]
})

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
  const params: BodyBufferMetricsParams = { start_time: start.toISOString(), end_time: end.toISOString() }
  if (groupId.value !== null) params.group_id = groupId.value

  loading.value = true
  try {
    const data = await adminAPI.bodyBuffer.getMetrics(params, { signal: controller.signal })
    if (seq !== fetchSeq) return
    metrics.value = data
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

async function handleToggle(next: boolean) {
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

function handleRangeChange(value: string | number | boolean | null) {
  const key = String(value ?? '') as RangeKey
  if (!(key in RANGE_MINUTES) || key === timeRange.value) return
  timeRange.value = key
  // 筛选条件变了，旧结果不再对应新条件：先清空，加载失败时显示空态而不是旧数据。
  metrics.value = null
  void loadMetrics()
}

function handleGroupChange(value: string | number | boolean | null) {
  const id = typeof value === 'number' ? value : Number(value)
  const next = value !== null && value !== '' && Number.isFinite(id) && id > 0 ? id : null
  if (next === groupId.value) return
  groupId.value = next
  metrics.value = null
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
  fetchSeq++
  fetchController?.abort()
  fetchController = null
})
</script>
