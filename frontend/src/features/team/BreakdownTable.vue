<template>
  <section
    class="bd-table-root mt-4 overflow-hidden rounded-xl border border-gray-200 bg-white dark:border-dark-700 dark:bg-dark-800"
    data-testid="bd-table"
  >
    <div class="flex flex-wrap items-center justify-between gap-3 border-b border-gray-200 px-5 py-3.5 dark:border-dark-700">
      <h3 class="text-sm font-semibold text-gray-900 dark:text-white">{{ t('team.breakdown.table') }}</h3>
      <div class="flex items-center gap-1.5 text-[11.5px] text-gray-400 dark:text-dark-500">
        {{ t('team.breakdown.heatLow') }}
        <span class="bd-heat-scale block h-2 w-24 rounded-full"></span>
        {{ t('team.breakdown.heatHigh') }}
      </div>
    </div>

    <div ref="scrollRef" class="overflow-x-auto">
      <table class="min-w-full border-separate border-spacing-0 text-[12.5px]">
        <thead>
          <tr>
            <th
              class="sticky left-0 z-[3] h-[38px] min-w-[150px] whitespace-nowrap border-b border-r border-gray-200 bg-gray-50 px-2.5 text-left text-xs font-medium text-gray-500 dark:border-dark-700 dark:bg-dark-900 dark:text-dark-400 sm:min-w-[260px]"
            >
              {{ dim === 'key' ? t('team.breakdown.colKey') : t('team.breakdown.colModel') }}
              <small class="font-normal text-gray-400 dark:text-dark-500">
                · {{ dim === 'key' ? t('team.breakdown.expandModel') : t('team.breakdown.expandKey') }}
              </small>
            </th>
            <th
              v-for="(l, i) in labels"
              :key="i"
              :data-col="i"
              class="h-[38px] whitespace-nowrap border-b border-gray-200 bg-gray-50 px-2.5 text-right text-xs font-medium dark:border-dark-700 dark:bg-dark-900"
              :class="[
                incomplete[i] ? 'text-amber-700 dark:text-amber-400' : 'text-gray-500 dark:text-dark-400',
                hoverCol === i ? 'outline outline-[1.5px] -outline-offset-[1.5px] outline-primary-500' : '',
              ]"
              :title="titles[i]"
            >
              {{ l }}
            </th>
            <th :class="[totCls, 'h-[38px] border-b bg-gray-50 text-xs font-medium text-gray-500 dark:bg-dark-900 dark:text-dark-400']">
              {{ t('team.breakdown.total') }}
            </th>
          </tr>
        </thead>

        <tbody>
          <template v-for="r in rows" :key="r.id">
            <tr
              class="group cursor-pointer"
              :class="seriesOf(r) !== null && focus !== null && focus !== seriesOf(r) ? 'opacity-35' : ''"
              :data-row="r.id"
              :data-focused="focus !== null && focus === seriesOf(r)"
              @click="emit('toggle-focus', seriesOf(r))"
            >
              <td
                class="sticky left-0 z-[2] h-10 min-w-[150px] whitespace-nowrap border-b border-r border-gray-200 bg-white px-2.5 text-left group-hover:bg-gray-50 dark:border-dark-700 dark:bg-dark-800 dark:group-hover:bg-dark-900 sm:min-w-[260px]"
                :class="focus !== null && focus === seriesOf(r) ? 'shadow-[inset_3px_0_0_#14b8a6]' : ''"
              >
                <div class="flex items-center gap-2">
                  <button
                    v-if="r.subs.length"
                    type="button"
                    class="grid h-[18px] w-[18px] flex-none place-items-center rounded-[5px] text-gray-400 transition-transform hover:bg-gray-100 hover:text-gray-900 dark:text-dark-500 dark:hover:bg-dark-700 dark:hover:text-white"
                    :class="expanded.has(r.id) ? 'rotate-90' : ''"
                    :aria-expanded="expanded.has(r.id)"
                    :aria-label="t('team.breakdown.expand')"
                    data-testid="bd-expand"
                    @click.stop="emit('toggle-expand', r.id)"
                  >
                    <Icon name="chevronRight" size="xs" />
                  </button>
                  <span v-else class="w-[18px] flex-none"></span>
                  <i class="block h-2 w-2 flex-none rounded-sm" :style="{ background: colorOf(r) }"></i>
                  <b
                    class="truncate font-medium text-gray-900 dark:text-white"
                    :class="dim === 'key' ? 'max-w-[80px] sm:max-w-[120px]' : 'max-w-[120px] sm:max-w-[170px]'"
                    :title="r.name"
                  >{{ r.name }}</b>
                  <template v-if="dim === 'key'">
                    <small class="hidden text-[11.5px] tabular-nums text-gray-400 dark:text-dark-500 sm:inline">#{{ r.keyId }}</small>
                    <span
                      v-if="r.deleted"
                      class="rounded-full bg-gray-100 px-1.5 py-px text-[11px] text-gray-500 dark:bg-dark-700 dark:text-dark-400"
                    >{{ t('team.deleted') }}</span>
                    <small v-else-if="r.maskedKey" class="hidden font-mono text-[11.5px] text-gray-400 dark:text-dark-500 sm:inline">{{ r.maskedKey }}</small>
                  </template>
                  <span class="ml-auto flex gap-0.5 pl-2" data-testid="bd-dots">
                    <i
                      v-for="s in r.subs.slice(0, 3)"
                      :key="s.id"
                      class="block h-[7px] w-[7px] rounded-sm"
                      :style="{ background: subColorOf(s) }"
                      :title="s.name"
                    ></i>
                  </span>
                </div>
              </td>
              <td
                v-for="(c, i) in r.cells"
                :key="i"
                class="h-10 min-w-[64px] whitespace-nowrap border-b border-gray-200 px-2.5 text-right tabular-nums dark:border-dark-700"
                :class="c[metric] === 0 ? 'text-gray-400 dark:text-dark-500' : 'text-gray-900 dark:text-gray-100'"
                :style="heatStyle(c[metric])"
                data-testid="bd-cell"
                @mouseenter="hoverCol = i"
                @mouseleave="hoverCol = null"
              >
                {{ formatMetric(c[metric], metric) }}
              </td>
              <td :class="[totCls, 'h-10 bg-white font-semibold text-gray-900 group-hover:bg-gray-50 dark:bg-dark-800 dark:text-white dark:group-hover:bg-dark-900']">
                <div class="flex items-center justify-end gap-2">
                  {{ formatMetric(r.total[metric], metric) }}
                  <div class="hidden h-[5px] w-[52px] overflow-hidden rounded-full bg-gray-100 dark:bg-dark-700 sm:block">
                    <div class="h-full bg-primary-500" :style="{ width: barPct(r.total[metric]) + '%' }"></div>
                  </div>
                </div>
              </td>
            </tr>

            <template v-if="expanded.has(r.id)">
              <tr
                v-for="s in r.subs"
                :key="r.id + '/' + s.id"
                :class="focus !== null && focus !== seriesOf(r) ? 'opacity-35' : ''"
                data-testid="bd-subrow"
              >
                <td
                  class="sticky left-0 z-[2] h-[34px] whitespace-nowrap border-b border-r border-gray-200 bg-gray-50 pl-11 pr-2.5 text-left text-xs text-gray-700 dark:border-dark-700 dark:bg-dark-900 dark:text-dark-200"
                >
                  <div class="flex items-center gap-2">
                    <i class="block h-2 w-2 flex-none rounded-sm" :style="{ background: subColorOf(s) }"></i>
                    <span class="max-w-[160px] truncate" :title="s.name">{{ s.name }}</span>
                    <small v-if="s.keyId !== undefined" class="tabular-nums text-gray-400 dark:text-dark-500">#{{ s.keyId }}</small>
                  </div>
                </td>
                <td
                  v-for="(c, i) in s.cells"
                  :key="i"
                  class="h-[34px] whitespace-nowrap border-b border-gray-200 px-2.5 text-right text-xs tabular-nums dark:border-dark-700"
                  :class="c[metric] === 0 ? 'text-gray-400 dark:text-dark-500' : 'text-gray-700 dark:text-dark-200'"
                >
                  {{ formatMetric(c[metric], metric) }}
                </td>
                <td :class="[totCls, 'h-[34px] bg-white text-xs font-medium text-gray-700 dark:bg-dark-800 dark:text-dark-200']">
                  {{ formatMetric(s.total[metric], metric) }}
                </td>
              </tr>
            </template>
          </template>
        </tbody>

        <tfoot>
          <tr data-testid="bd-foot">
            <td class="sticky left-0 z-[2] h-[42px] border-r border-gray-200 bg-gray-50 px-2.5 text-left font-semibold text-gray-900 dark:border-dark-700 dark:bg-dark-900 dark:text-white">
              {{ t('team.breakdown.total') }}
            </td>
            <td
              v-for="(c, i) in colTotals"
              :key="i"
              class="h-[42px] whitespace-nowrap bg-gray-50 px-2.5 text-right font-semibold tabular-nums text-gray-900 dark:bg-dark-900 dark:text-white"
            >
              {{ formatMetric(c[metric], metric) }}
            </td>
            <td :class="[totCls, 'h-[42px] border-t-0 bg-gray-50 font-semibold text-gray-900 dark:bg-dark-900 dark:text-white']" data-testid="bd-grand">
              {{ formatMetric(grandTotal[metric], metric, { zeroAsDash: false }) }}
            </td>
          </tr>
        </tfoot>
      </table>
    </div>

    <div class="flex flex-wrap items-center gap-2 px-5 py-2.5 text-xs text-gray-400 dark:text-dark-500">
      <span v-if="metric === 'requests'" data-testid="bd-requests-note">{{ t('team.breakdown.requestsNote') }}</span>
      <button
        type="button"
        class="ml-auto grid h-5 w-5 place-items-center rounded-full border border-gray-200 text-[11px] font-semibold text-gray-400 hover:text-gray-700 dark:border-dark-700 dark:text-dark-500 dark:hover:text-dark-200"
        :aria-expanded="showNote"
        :title="t('team.breakdown.roundingNote')"
        data-testid="bd-note-toggle"
        @click="showNote = !showNote"
      >?</button>
      <p v-if="showNote" class="w-full leading-relaxed" data-testid="bd-rounding-note">{{ t('team.breakdown.roundingNote') }}</p>
    </div>
  </section>
</template>

<script setup lang="ts">
import { computed, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import Icon from '@/components/icons/Icon.vue'
import type { TeamBreakdownMetrics } from './types'
import { HEAT_DARK_TEXT, formatMetric, heatAlpha, type BdRow, type BdSubRow, type BreakdownDim, type BreakdownMetric } from './breakdownModel'

const props = defineProps<{
  dim: BreakdownDim
  metric: BreakdownMetric
  rows: BdRow[]
  labels: string[]
  titles: string[]
  incomplete: boolean[]
  colTotals: TeamBreakdownMetrics[]
  grandTotal: TeamBreakdownMetrics
  focus: string | null
  expanded: ReadonlySet<string>
  colorOf: (r: BdRow) => string
  subColorOf: (s: BdSubRow) => string
  seriesOf: (r: BdRow) => string
}>()

const emit = defineEmits<{
  (e: 'toggle-focus', id: string): void
  (e: 'toggle-expand', id: string): void
}>()

const { t } = useI18n()
const hoverCol = ref<number | null>(null)
const showNote = ref(false)
const scrollRef = ref<HTMLElement | null>(null)

// 合计列：桌面端固定在右侧；窄屏取消固定
const totCls =
  'min-w-0 whitespace-nowrap border-b border-l border-gray-200 px-2.5 text-right tabular-nums dark:border-dark-700 sm:sticky sm:right-0 sm:z-[2] sm:min-w-[150px]'

const cellMax = computed(() => {
  let max = 0
  for (const r of props.rows) for (const c of r.cells) if (c[props.metric] > max) max = c[props.metric]
  return max
})

const rowMax = computed(() => Math.max(1, ...props.rows.map((r) => r.total[props.metric])))

function barPct(v: number): number {
  return v > 0 ? Math.min(100, (v / rowMax.value) * 100) : 0
}

function heatStyle(v: number): Record<string, string> | undefined {
  const a = heatAlpha(v, cellMax.value)
  if (!a) return undefined
  const style: Record<string, string> = { background: `rgba(var(--bd-heat), ${a.toFixed(3)})` }
  if (a > HEAT_DARK_TEXT) style.color = '#fff'
  return style
}

/** 点柱子时把该列横向滚到可见区域中间 */
function scrollToColumn(i: number) {
  const th = scrollRef.value?.querySelector<HTMLElement>(`th[data-col="${i}"]`)
  th?.scrollIntoView?.({ block: 'nearest', inline: 'center', behavior: 'smooth' })
  hoverCol.value = i
}

defineExpose({ scrollToColumn })
</script>

<style>
/* 非 scoped：暗色模式要匹配 <html class="dark">；类名带 bd- 前缀避免外溢 */
.bd-table-root {
  --bd-heat: 13, 148, 136;
}
.dark .bd-table-root {
  --bd-heat: 45, 212, 191;
}
.bd-heat-scale {
  background: linear-gradient(90deg, rgba(var(--bd-heat), 0.04), rgba(var(--bd-heat), 0.85));
}
</style>
