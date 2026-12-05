<template>
  <div data-testid="breakdown-panel">
    <!-- 工具条：维度 / 粒度 / 指标 / 模型筛选 / 导出 -->
    <div class="my-4 flex flex-wrap items-center gap-3">
      <div
        class="order-first inline-flex w-full gap-0.5 rounded-[10px] bg-gray-100 p-[3px] dark:bg-dark-700 sm:order-none sm:w-auto"
        role="group"
        :aria-label="t('team.breakdown.dimLabel')"
        data-testid="bd-dim"
      >
        <button
          v-for="o in dimOptions"
          :key="o.v"
          type="button"
          :class="[segCls(dim === o.v), 'flex-1 justify-center sm:flex-none']"
          :aria-pressed="dim === o.v"
          :data-v="o.v"
          @click="setDim(o.v)"
        >
          <Icon :name="o.icon" size="sm" />{{ o.label }}
        </button>
      </div>
      <span class="hidden h-[22px] w-px bg-gray-200 dark:bg-dark-700 sm:block"></span>
      <div class="inline-flex gap-0.5 rounded-[10px] bg-gray-100 p-[3px] dark:bg-dark-700" role="group" :aria-label="t('team.breakdown.granLabel')" data-testid="bd-gran">
        <button
          v-for="o in granOptions"
          :key="o.v"
          type="button"
          :class="segCls(granularity === o.v)"
          :aria-pressed="granularity === o.v"
          :data-v="o.v"
          @click="granularity = o.v"
        >
          {{ o.label }}
        </button>
      </div>
      <span class="hidden h-[22px] w-px bg-gray-200 dark:bg-dark-700 sm:block"></span>
      <div class="inline-flex gap-0.5 rounded-[10px] bg-gray-100 p-[3px] dark:bg-dark-700" role="group" :aria-label="t('team.breakdown.metricLabel')" data-testid="bd-metric">
        <button
          v-for="o in metricOptions"
          :key="o.v"
          type="button"
          :class="segCls(metric === o.v)"
          :aria-pressed="metric === o.v"
          :data-v="o.v"
          @click="metric = o.v"
        >
          <Icon :name="o.icon" size="sm" />{{ o.label }}
        </button>
      </div>

      <!-- 模型多选 -->
      <div ref="menuRoot" class="relative">
        <button
          type="button"
          :class="[btnCls, filtering ? '!border-primary-500 !bg-primary-50 !text-primary-600 dark:!bg-primary-900/25 dark:!text-primary-400' : '']"
          :aria-expanded="menuOpen"
          aria-haspopup="true"
          :disabled="status !== 'ok' || availableModels.length === 0"
          data-testid="bd-model-btn"
          @click="menuOpen = !menuOpen"
        >
          <Icon name="filter" size="sm" />
          <span class="max-w-[180px] truncate">{{ modelBtnText }}</span>
          <Icon name="chevronDown" size="sm" class="text-gray-400 dark:text-dark-500" />
        </button>
        <div
          v-if="menuOpen"
          class="absolute left-0 top-10 z-[15] min-w-[240px] rounded-xl border border-gray-200 bg-white p-1.5 shadow-lg dark:border-dark-700 dark:bg-dark-800"
          data-testid="bd-model-menu"
        >
          <div class="max-h-72 overflow-y-auto">
            <label
              v-for="m in availableModels"
              :key="m"
              class="flex cursor-pointer items-center gap-2.5 rounded-lg px-2.5 py-1.5 text-[13px] text-gray-800 hover:bg-gray-50 dark:text-dark-100 dark:hover:bg-dark-900"
            >
              <input
                type="checkbox"
                class="h-[15px] w-[15px] accent-primary-600"
                :checked="isSelected(m)"
                :data-model="m"
                @change="toggleModel(m, $event)"
              />
              <i class="block h-[9px] w-[9px] rounded-[3px]" :style="{ background: modelColor(m) }"></i>
              <span class="flex-1">{{ m }}</span>
            </label>
          </div>
          <div class="mt-1 flex justify-between border-t border-gray-200 px-1 pb-0.5 pt-1.5 dark:border-dark-700">
            <button type="button" class="rounded-md px-1.5 py-1 text-xs text-primary-600 dark:text-primary-400" data-testid="bd-model-all" @click="selectAll">
              {{ t('team.breakdown.selectAll') }}
            </button>
            <button type="button" class="rounded-md px-1.5 py-1 text-xs text-primary-600 dark:text-primary-400" data-testid="bd-model-done" @click="menuOpen = false">
              {{ t('team.breakdown.done') }}
            </button>
          </div>
        </div>
      </div>

      <div class="flex-1"></div>
      <button type="button" :class="btnCls" :disabled="!canExport" data-testid="bd-export" @click="exportCsv">
        <Icon name="download" size="sm" />{{ t('team.breakdown.exportCsv') }}
      </button>
    </div>

    <!-- 提示条 -->
    <div
      v-if="status === 'error'"
      class="mb-4 flex items-center justify-between gap-2 rounded-[10px] bg-red-50 px-3.5 py-2 text-[12.5px] text-red-700 dark:bg-red-900/30 dark:text-red-400"
      data-testid="bd-error"
    >
      <span>{{ requestError ?? t('team.breakdown.loadFailed') }}</span>
      <button v-if="!requestError" type="button" :class="[btnCls, '!h-7']" data-testid="bd-retry" @click="load">{{ t('team.retry') }}</button>
    </div>
    <div
      v-if="status === 'ok' && retentionText"
      class="mb-4 flex flex-wrap items-center gap-2 rounded-[10px] bg-amber-50 px-3.5 py-2 text-[12.5px] text-amber-700 dark:bg-amber-900/30 dark:text-amber-400"
      data-testid="bd-retention"
    >
      <Icon name="exclamationTriangle" size="sm" />
      <span>{{ retentionText }}</span>
      <button type="button" class="font-medium underline underline-offset-2" @click="jumpToRecent">{{ t('team.gotoRecent') }}</button>
    </div>

    <!-- 加载骨架 -->
    <div v-if="status === 'loading'" data-testid="bd-skeleton">
      <div class="grid grid-cols-2 rounded-xl border border-gray-200 bg-white dark:border-dark-700 dark:bg-dark-800 lg:grid-cols-4">
        <div v-for="n in 4" :key="n" class="px-5 py-4">
          <div class="h-3 w-16 animate-pulse rounded-lg bg-gray-100 dark:bg-dark-700"></div>
          <div class="mt-2.5 h-6 w-28 animate-pulse rounded-lg bg-gray-100 dark:bg-dark-700"></div>
        </div>
      </div>
      <div class="mt-4 grid gap-4 lg:grid-cols-[minmax(0,1fr)_320px]">
        <div class="rounded-xl border border-gray-200 bg-white p-5 dark:border-dark-700 dark:bg-dark-800"><div class="h-60 animate-pulse rounded-lg bg-gray-100 dark:bg-dark-700"></div></div>
        <div class="rounded-xl border border-gray-200 bg-white p-5 dark:border-dark-700 dark:bg-dark-800"><div class="h-60 animate-pulse rounded-lg bg-gray-100 dark:bg-dark-700"></div></div>
      </div>
      <div class="mt-4 rounded-xl border border-gray-200 bg-white px-5 py-4 dark:border-dark-700 dark:bg-dark-800">
        <div v-for="n in 6" :key="n" class="my-2 h-7 animate-pulse rounded-lg bg-gray-100 dark:bg-dark-700"></div>
      </div>
    </div>

    <!-- 空态：一把可显示的令牌都没有 -->
    <div
      v-else-if="status === 'ok' && view && view.keys.length === 0"
      class="rounded-xl border border-gray-200 bg-white px-5 py-14 text-center text-gray-500 dark:border-dark-700 dark:bg-dark-800 dark:text-dark-400"
      data-testid="bd-empty"
    >
      <div class="mx-auto mb-3 grid h-11 w-11 place-items-center rounded-xl bg-gray-100 text-gray-400 dark:bg-dark-700 dark:text-dark-500">
        <Icon name="key" size="md" />
      </div>
      <div class="font-medium text-gray-900 dark:text-white">{{ t('team.breakdown.empty') }}</div>
      <RouterLink
        to="/keys"
        class="mt-3.5 inline-flex h-[34px] items-center rounded-[10px] bg-primary-600 px-3.5 text-[13px] font-medium text-white hover:bg-primary-700"
      >
        {{ t('team.breakdown.gotoKeys') }}
      </RouterLink>
    </div>

    <template v-else-if="status === 'ok' && view">
      <!-- 关键数字 -->
      <section
        class="grid grid-cols-2 rounded-xl border border-gray-200 bg-white dark:border-dark-700 dark:bg-dark-800 lg:grid-cols-4"
        data-testid="bd-kpis"
      >
        <div class="px-5 py-4" data-testid="bd-kpi-total">
          <div class="mb-1.5 truncate text-xs font-medium text-gray-500 dark:text-dark-400">
            <template v-if="focusName"><span class="text-primary-600 dark:text-primary-400">{{ focusName }}</span> · </template>
            <template v-else>{{ t('team.breakdown.kpiTotal') }} · </template>{{ metricName }}
          </div>
          <div class="text-[22px] font-semibold tabular-nums tracking-tight text-gray-900 dark:text-white">
            {{ formatMetric(k.focusTotal, metric, { zeroAsDash: false }) }}
          </div>
          <div v-if="focusName && k.total" class="mt-0.5 text-xs text-gray-500 dark:text-dark-400">
            {{ t('team.breakdown.kpiShare', { p: ((k.focusTotal / k.total) * 100).toFixed(1) + '%' }) }}
          </div>
          <TrendSparkline class="mt-2" :daily="k.focusCols" :width="150" :height="26" />
        </div>
        <div class="border-l border-gray-200 px-5 py-4 dark:border-dark-700" data-testid="bd-kpi-avg">
          <div class="mb-1.5 text-xs font-medium text-gray-500 dark:text-dark-400">{{ avgLabel }}</div>
          <div class="text-[22px] font-semibold tabular-nums tracking-tight text-gray-900 dark:text-white">
            {{ formatMetric(metric === 'cost_cents' ? k.avg : Math.round(k.avg), metric) }}
          </div>
          <div class="mt-0.5 text-xs tabular-nums text-gray-500 dark:text-dark-400">
            {{ t('team.breakdown.peak', {
              v: formatMetric(k.peakValue, metric),
              p: k.peakIndex >= 0 ? fullLabels[k.peakIndex] : '—',
            }) }}
          </div>
        </div>
        <div
          class="border-t border-gray-200 px-5 py-4 dark:border-dark-700 lg:border-l lg:border-t-0"
          data-testid="bd-kpi-model"
        >
          <div class="mb-1.5 text-xs font-medium text-gray-500 dark:text-dark-400">{{ t('team.breakdown.topModel') }}</div>
          <div v-if="k.topModel" class="flex min-w-0 items-center gap-1.5 py-1 text-[17px] font-semibold text-gray-900 dark:text-white">
            <i class="block h-2.5 w-2.5 flex-none rounded-sm" :style="{ background: modelColor(k.topModel.model) }"></i>
            <span class="truncate" :title="k.topModel.model">{{ k.topModel.model }}</span>
          </div>
          <div v-else class="py-1 text-[17px] font-semibold text-gray-400">—</div>
          <div v-if="k.topModel" class="mt-0.5 text-xs text-gray-500 dark:text-dark-400">
            {{ t('team.breakdown.topModelSub', {
              p: k.topModel.share === null ? '—' : k.topModel.share.toFixed(0) + '%',
              n: k.topModel.count,
            }) }}
          </div>
        </div>
        <div class="border-l border-t border-gray-200 px-5 py-4 dark:border-dark-700 lg:border-t-0" data-testid="bd-kpi-active">
          <div class="mb-1.5 text-xs font-medium text-gray-500 dark:text-dark-400">{{ t('team.breakdown.activeKeys') }}</div>
          <div class="text-[22px] font-semibold tabular-nums tracking-tight text-gray-900 dark:text-white">
            {{ k.activeKeys }}<span class="text-sm font-medium text-gray-400 dark:text-dark-500"> / {{ k.totalKeys }}</span>
          </div>
          <div class="mt-0.5 text-xs text-gray-500 dark:text-dark-400">{{ t('team.breakdown.activeKeysSub') }}</div>
        </div>
      </section>

      <!-- 趋势 + 占比 -->
      <div class="mt-4 grid gap-4 lg:grid-cols-[minmax(0,1fr)_320px]">
        <BreakdownTrendChart
          :title="t('team.breakdown.trend')"
          :total-label="t('team.breakdown.total')"
          :labels="shortLabels"
          :full-labels="fullLabels"
          :incomplete="incomplete"
          :series="chartSeries"
          :focus="focus"
          :metric="metric"
          @toggle-focus="toggleFocus"
          @select-column="(i: number) => tableRef?.scrollToColumn(i)"
        />
        <section class="rounded-xl border border-gray-200 bg-white px-5 py-4 dark:border-dark-700 dark:bg-dark-800" data-testid="bd-rank">
          <h3 class="mb-3 text-sm font-semibold text-gray-900 dark:text-white">
            {{ dim === 'key' ? t('team.breakdown.rankKey') : t('team.breakdown.rankModel') }}
          </h3>
          <button
            v-for="(r, idx) in rows"
            :key="r.id"
            type="button"
            class="-mx-2 block w-[calc(100%+1rem)] rounded-lg px-2 py-[7px] text-left hover:bg-gray-50 dark:hover:bg-dark-900"
            :class="[
              idx >= 5 ? 'hidden sm:block' : '',
              focus !== null && focus === seriesOf(r) ? 'bg-gray-100 dark:bg-dark-700' : '',
              focus !== null && focus !== seriesOf(r) ? 'opacity-35' : '',
            ]"
            :data-rank="r.id"
            @click="toggleFocus(seriesOf(r))"
          >
            <div class="flex justify-between gap-2 text-[12.5px]">
              <b class="flex min-w-0 items-center gap-1.5 font-medium text-gray-900 dark:text-white">
                <span class="truncate">{{ r.name }}</span>
                <span v-if="r.deleted" class="flex-none rounded-full bg-gray-100 px-1.5 text-[11px] font-normal text-gray-500 dark:bg-dark-700 dark:text-dark-400">{{ t('team.deleted') }}</span>
              </b>
              <span class="flex-none tabular-nums text-gray-500 dark:text-dark-400">
                {{ formatMetric(r.total[metric], metric) }} · {{ pctText(r.total[metric], k.total) }}
              </span>
            </div>
            <div class="mt-[5px] h-1.5 overflow-hidden rounded-full bg-gray-100 dark:bg-dark-700">
              <div class="h-full rounded-full" :style="{ width: rankWidth(r) + '%', background: colorOf(r) }"></div>
            </div>
            <div
              v-if="r.subs.length && r.total[metric] > 0"
              class="mt-[3px] flex h-1 overflow-hidden rounded-full opacity-85"
              :style="{ width: rankWidth(r) + '%' }"
              data-testid="bd-mix"
            >
              <div
                v-for="s in r.subs"
                :key="s.id"
                :style="{ width: Math.max(0, (s.total[metric] / r.total[metric]) * 100) + '%', background: subColorOf(s) }"
                :title="s.name + ' ' + pctText(s.total[metric], r.total[metric])"
              ></div>
            </div>
          </button>
        </section>
      </div>

      <BreakdownTable
        ref="tableRef"
        :dim="dim"
        :metric="metric"
        :rows="rows"
        :labels="headerLabels"
        :titles="titles"
        :incomplete="incomplete"
        :col-totals="colTotals"
        :grand-total="grandTotal"
        :focus="focus"
        :expanded="expanded"
        :color-of="colorOf"
        :sub-color-of="subColorOf"
        :series-of="seriesOf"
        @toggle-focus="toggleFocus"
        @toggle-expand="toggleExpand"
      />
    </template>
  </div>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, shallowRef, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { RouterLink } from 'vue-router'
import Icon from '@/components/icons/Icon.vue'
import TrendSparkline from './TrendSparkline.vue'
import BreakdownTrendChart from './BreakdownTrendChart.vue'
import BreakdownTable from './BreakdownTable.vue'
import { getTeamPeriodBreakdown } from './api'
import { localDate } from './format'
import { breakdownCsvFilename, buildBreakdownCsv } from './breakdownCsv'
import {
  KEY_COLORS,
  KEY_REST_COLOR,
  MODEL_COLORS,
  REST_SERIES_ID,
  allModels,
  crossesYear,
  filterByModels,
  formatMetric,
  incompletePeriods,
  kpis,
  periodLabel,
  pivotByModel,
  rankKeys,
  series,
  seriesIdOf,
  sumColumns,
  sumMetrics,
  type BdRow,
  type BdSubRow,
  type BreakdownDim,
  type BreakdownMetric,
} from './breakdownModel'
import type { TeamBreakdownResponse, TeamGranularity } from './types'

// active=false 时面板被隐藏（概览模式）：不发请求，只记下参数变了，重新显示时再加载。
const props = withDefaults(defineProps<{ startDate: string; endDate: string; active?: boolean }>(), { active: true })
const emit = defineEmits<{
  (e: 'update:startDate', v: string): void
  (e: 'update:endDate', v: string): void
}>()

const { t } = useI18n()

// ---------- 控件状态（只有日期与粒度会发请求） ----------
const dim = ref<BreakdownDim>('key')
const granularity = ref<TeamGranularity>('day')
const metric = ref<BreakdownMetric>('cost_cents')
/** null = 全部模型 */
const selected = ref<Set<string> | null>(null)
const focus = ref<string | null>(null)
const expanded = ref<Set<string>>(new Set())
const menuOpen = ref(false)
const menuRoot = ref<HTMLElement | null>(null)
const tableRef = ref<InstanceType<typeof BreakdownTable> | null>(null)

const dimOptions = computed(() => [
  { v: 'key' as const, label: t('team.breakdown.dimKey'), icon: 'key' as const },
  { v: 'model' as const, label: t('team.breakdown.dimModel'), icon: 'cube' as const },
])
const granOptions = computed(() => [
  { v: 'day' as const, label: t('team.breakdown.granDay') },
  { v: 'week' as const, label: t('team.breakdown.granWeek') },
  { v: 'month' as const, label: t('team.breakdown.granMonth') },
])
const metricOptions = computed(() => [
  { v: 'cost_cents' as const, label: t('team.breakdown.metricCost'), icon: 'dollar' as const },
  { v: 'requests' as const, label: t('team.breakdown.metricRequests'), icon: 'bolt' as const },
  { v: 'total_tokens' as const, label: t('team.breakdown.metricTokens'), icon: 'chartBar' as const },
])
const metricName = computed(() => metricOptions.value.find((o) => o.v === metric.value)?.label ?? '')

const segCls = (on: boolean) =>
  [
    'inline-flex h-8 items-center gap-1.5 rounded-lg px-3.5 text-[13px] font-medium transition-colors',
    on
      ? 'bg-white text-gray-900 shadow-sm dark:bg-dark-600 dark:text-white'
      : 'text-gray-500 hover:text-gray-900 dark:text-dark-400 dark:hover:text-white',
  ].join(' ')
const btnCls =
  'inline-flex h-[34px] items-center gap-[7px] rounded-[10px] border border-gray-200 bg-white px-3.5 text-[13px] font-medium text-gray-700 hover:border-gray-300 hover:bg-gray-50 disabled:cursor-not-allowed disabled:opacity-45 disabled:hover:bg-white dark:border-dark-700 dark:bg-dark-800 dark:text-dark-200 dark:hover:border-dark-600 dark:hover:bg-dark-900'

// ---------- 请求 ----------
// 以请求序号判断「最近一次发出的请求」：旧响应（即便没来得及取消）一律丢弃，不覆盖新响应。
type Status = 'loading' | 'ok' | 'error'
const status = ref<Status>('loading')
const data = shallowRef<TeamBreakdownResponse | null>(null)
// 参数错误（400，如超过 92 天）时后端给出的可操作提示；此时重试无意义，不显示重试按钮。
const requestError = ref<string | null>(null)
let seq = 0
let controller: AbortController | null = null

async function load() {
  controller?.abort()
  const ac = new AbortController()
  controller = ac
  const my = ++seq
  status.value = 'loading'
  requestError.value = null
  // 加载期间模型列表还是旧区间的，不能让人在旧列表上改勾选
  menuOpen.value = false
  try {
    const resp = await getTeamPeriodBreakdown(
      { start_date: props.startDate, end_date: props.endDate, granularity: granularity.value },
      ac.signal,
    )
    if (my !== seq) return
    data.value = resp
    onNewData()
    status.value = 'ok'
  } catch (e) {
    if (my !== seq) return
    if (ac.signal.aborted || (e as { code?: string })?.code === 'ERR_CANCELED') return
    const err = e as { status?: number; message?: string }
    requestError.value = err?.status === 400 && err.message ? err.message : null
    status.value = 'error'
  }
}

let stale = false
watch(
  () => [props.startDate, props.endDate, granularity.value],
  () => {
    if (props.active) void load()
    else stale = true
  },
  { immediate: true },
)
watch(
  () => props.active,
  (on) => {
    if (on && stale) {
      stale = false
      void load()
    }
  },
)

function onNewData() {
  focus.value = null
  // 模型筛选不在这里改写：selected 保存用户的原始勾选，换区间时只按交集生效（见 effectiveSelected），
  // 这样切到只有部分模型的区间再切回来，原来的筛选原样恢复，合计与 CSV 不会悄悄扩大到全部模型。
}

const canExport = computed(() => status.value === 'ok' && data.value !== null)

function exportCsv() {
  const resp = data.value
  if (!canExport.value || !resp) return
  const csv = buildBreakdownCsv(resp, effectiveSelected.value)
  const blob = new Blob([csv], { type: 'text/csv;charset=utf-8;' })
  const url = URL.createObjectURL(blob)
  const a = document.createElement('a')
  a.href = url
  a.download = breakdownCsvFilename(resp)
  a.click()
  URL.revokeObjectURL(url)
}

// ---------- 模型筛选 ----------
const availableModels = computed(() => (data.value ? allModels(data.value) : []))
// 当前区间里实际生效的筛选：用户勾选 ∩ 本区间出现的模型。交集为空时就是空集（全部为零），
// 不能退回「全部模型」——那会把用户没勾的模型算进合计与 CSV。用户的勾选原样保留在 selected 里。
const effectiveSelected = computed<Set<string> | null>(() => {
  const s = selected.value
  if (!s) return null
  return new Set(availableModels.value.filter((m) => s.has(m)))
})
const filtering = computed(() => effectiveSelected.value !== null)
const isSelected = (m: string) => !effectiveSelected.value || effectiveSelected.value.has(m)

// 按钮文字取用户的原始勾选：在没有这些模型的区间里也要看得出正在筛选什么
const modelBtnText = computed(() => {
  const s = selected.value
  if (!s) return t('team.breakdown.allModels')
  if (s.size === 1) return [...s][0]
  return t('team.breakdown.nModels', { n: s.size })
})

function toggleModel(m: string, ev: Event) {
  const input = ev.target as HTMLInputElement
  if (status.value !== 'ok') {
    input.checked = !input.checked
    return
  }
  // 勾选只在用户的原始勾选上增删，不会因「本区间全勾上了」而自动变成「全部模型」：
  // 那会把用户在别的区间排除过的模型重新算进来。回到「全部模型」只能点「全选」。
  const next = new Set(selected.value ?? availableModels.value)
  if (input.checked) next.add(m)
  else if ((effectiveSelected.value ?? new Set(availableModels.value)).size > 1) next.delete(m)
  else {
    // 至少保留一个模型
    input.checked = true
    return
  }
  selected.value = next
  focus.value = null
}

function selectAll() {
  selected.value = null
  focus.value = null
}

function onDocClick(e: MouseEvent) {
  if (menuOpen.value && menuRoot.value && !menuRoot.value.contains(e.target as Node)) menuOpen.value = false
}
onMounted(() => document.addEventListener('click', onDocClick))
onBeforeUnmount(() => {
  document.removeEventListener('click', onDocClick)
  controller?.abort()
})

// ---------- 视图数据 ----------
const view = computed(() => (data.value ? filterByModels(data.value, effectiveSelected.value) : null))
const width = computed(() => view.value?.periods.length ?? 0)
const rankedKeys = computed(() => (view.value ? rankKeys(view.value.keys) : []))
const modelRows = computed(() => (view.value ? pivotByModel(view.value.keys, width.value) : []))
const rows = computed<BdRow[]>(() => (dim.value === 'key' ? rankedKeys.value : modelRows.value))

// 列合计 / 全表合计：密钥维度直接用 filterByModels 的结果（未筛选时即后端值）；
// 模型维度按模型行整数相加，结果与密钥维度一致。
const colTotals = computed(() =>
  dim.value === 'key' ? view.value?.periodTotals ?? [] : sumColumns(modelRows.value.map((r) => r.cells), width.value),
)
const grandTotal = computed(() =>
  dim.value === 'key'
    ? view.value?.grandTotal ?? sumMetrics([])
    : sumMetrics(modelRows.value.map((r) => r.total)),
)

// 配色：密钥按费用名次取前 5 色，其余灰；模型按未筛选时的费用名次固定配色，筛选不变色
const keyColorMap = computed(() => {
  const map = new Map<string, string>()
  rankedKeys.value.forEach((r, i) => map.set(r.id, i < KEY_COLORS.length ? KEY_COLORS[i] : KEY_REST_COLOR))
  return map
})
const modelColorMap = computed(() => {
  const map = new Map<string, string>()
  if (!data.value) return map
  const full = filterByModels(data.value, null)
  pivotByModel(full.keys, full.periods.length).forEach((r, i) => map.set(r.name, MODEL_COLORS[i % MODEL_COLORS.length]))
  return map
})
const modelColor = (m: string) => modelColorMap.value.get(m) ?? MODEL_COLORS[0]
const keyColor = (id: string) => keyColorMap.value.get(id) ?? KEY_REST_COLOR
const colorOf = (r: BdRow) => (r.kind === 'key' ? keyColor(r.id) : modelColor(r.name))
const subColorOf = (s: BdSubRow) => (s.id.startsWith('k:') ? keyColor(s.id) : modelColor(s.name))
const seriesOf = (r: BdRow) => seriesIdOf(rows.value, r, dim.value)

const seriesList = computed(() => series(rows.value, dim.value, width.value))
const seriesName = (id: string) => {
  const s = seriesList.value.find((x) => x.id === id)
  if (!s) return ''
  return s.id === REST_SERIES_ID ? t('team.breakdown.rest', { n: s.restCount }) : s.name
}
const chartSeries = computed(() =>
  seriesList.value.map((s) => ({
    id: s.id,
    name: seriesName(s.id),
    color: s.id === REST_SERIES_ID ? KEY_REST_COLOR : colorOf(s.rows[0]),
    data: s.cells.map((c) => c[metric.value]),
  })),
)

const focusName = computed(() => (focus.value === null ? '' : seriesName(focus.value)))
const focusRows = computed(() => {
  if (focus.value === null) return rows.value
  return seriesList.value.find((s) => s.id === focus.value)?.rows ?? []
})

const k = computed(() =>
  kpis({
    rows: rows.value,
    focusRows: focusRows.value,
    keys: view.value?.keys ?? [],
    dim: dim.value,
    metric: metric.value,
    width: width.value,
  }),
)

const avgLabel = computed(
  () => ({ day: t('team.breakdown.avgDay'), week: t('team.breakdown.avgWeek'), month: t('team.breakdown.avgMonth') })[
    data.value?.granularity ?? granularity.value
  ],
)

// ---------- 周期标签 ----------
const incomplete = computed(() =>
  data.value ? incompletePeriods(data.value.periods, data.value.retention_warning, data.value.period.end_date) : [],
)
const labelOpts = computed(() => ({
  crossYear: data.value ? crossesYear(data.value.periods) : false,
  monthFmt: (y: string, m: number) => t('team.breakdown.monthLabel', { y, m }),
}))
const star = (i: number) => (incomplete.value[i] ? '*' : '')
const headerLabels = computed(() =>
  (data.value?.periods ?? []).map((p, i) => periodLabel(p, data.value!.granularity, labelOpts.value) + star(i)),
)
const shortLabels = computed(() =>
  (data.value?.periods ?? []).map(
    (p, i) => periodLabel(p, data.value!.granularity, { ...labelOpts.value, short: true }) + star(i),
  ),
)
const fullLabels = computed(() =>
  (data.value?.periods ?? []).map((p, i) => periodLabel(p, data.value!.granularity, labelOpts.value) + (star(i) ? ' *' : '')),
)
const titles = computed(() => (data.value?.periods ?? []).map((p) => `${p.start_date} ~ ${p.end_date}`))

const retentionText = computed(() => {
  const resp = data.value
  const w = resp?.retention_warning
  if (!resp || !w) return ''
  const base = w.cut_date > resp.period.end_date ? t('team.retentionOutOfRange') : t('team.retentionWarning')
  return `${base} · ${t('team.breakdown.incompleteHint')}`
})

// ---------- 交互 ----------
function setDim(v: BreakdownDim) {
  if (dim.value === v) return
  dim.value = v
  focus.value = null
}

function toggleFocus(id: string) {
  focus.value = focus.value === id ? null : id
}

function toggleExpand(id: string) {
  const next = new Set(expanded.value)
  if (next.has(id)) next.delete(id)
  else next.add(id)
  expanded.value = next
}

function jumpToRecent() {
  const now = new Date()
  emit('update:startDate', localDate(new Date(now.getFullYear(), now.getMonth(), now.getDate() - 29)))
  emit('update:endDate', localDate(now))
}

const rankMax = computed(() => Math.max(1, ...rows.value.map((r) => r.total[metric.value])))
const rankWidth = (r: BdRow) => Math.max(0, Math.min(100, (r.total[metric.value] / rankMax.value) * 100))

function pctText(v: number, total: number): string {
  if (!total) return '0%'
  const p = (v / total) * 100
  return p.toFixed(p > 0 && p < 1 ? 1 : 0) + '%'
}
</script>
