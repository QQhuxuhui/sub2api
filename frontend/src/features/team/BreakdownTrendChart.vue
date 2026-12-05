<template>
  <section
    class="flex min-w-0 flex-col rounded-xl border border-gray-200 bg-white px-5 pb-3 pt-4 dark:border-dark-700 dark:bg-dark-800"
    data-testid="bd-chart"
  >
    <div class="mb-2 flex flex-wrap items-center justify-between gap-3">
      <h3 class="whitespace-nowrap text-sm font-semibold text-gray-900 dark:text-white">{{ title }}</h3>
      <div class="flex flex-wrap gap-1.5" data-testid="bd-legend">
        <button
          v-for="s in series"
          :key="s.id"
          type="button"
          class="inline-flex h-[26px] items-center gap-1.5 rounded-full border px-2.5 text-xs text-gray-700 transition hover:bg-gray-100 dark:text-dark-200 dark:hover:bg-dark-700"
          :class="[
            focus === s.id ? 'border-gray-300 bg-gray-100 dark:border-dark-600 dark:bg-dark-700' : 'border-transparent',
            focus !== null && focus !== s.id ? 'opacity-35' : '',
          ]"
          :aria-pressed="focus === s.id"
          :data-series="s.id"
          @click="emit('toggle-focus', s.id)"
        >
          <i class="block h-[9px] w-[9px] rounded-[3px]" :style="{ background: s.color }"></i>{{ s.name }}
        </button>
      </div>
    </div>
    <div class="relative h-[260px] min-h-[240px] flex-1">
      <Bar :data="chartData" :options="chartOptions" />
    </div>
  </section>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import {
  BarElement,
  CategoryScale,
  Chart as ChartJS,
  LinearScale,
  Tooltip,
  type ActiveElement,
  type ChartEvent,
  type ChartOptions,
  type TooltipItem,
} from 'chart.js'
import { Bar } from 'vue-chartjs'
import { formatMetric, formatMetricAxis, type BreakdownMetric } from './breakdownModel'

ChartJS.register(CategoryScale, LinearScale, BarElement, Tooltip)

export interface ChartSeries {
  id: string
  name: string
  color: string
  data: number[]
}

const props = defineProps<{
  title: string
  totalLabel: string
  /** 横轴短标签（已带「*」） */
  labels: string[]
  /** 悬停提示标题（已带「*」） */
  fullLabels: string[]
  incomplete: boolean[]
  series: ChartSeries[]
  focus: string | null
  metric: BreakdownMetric
}>()

const emit = defineEmits<{
  (e: 'toggle-focus', id: string): void
  (e: 'select-column', index: number): void
}>()

// 暗色模式靠 <html class="dark">：监听 class 变化，让坐标轴与提示框配色跟着切
const isDark = ref(false)
let observer: MutationObserver | null = null
onMounted(() => {
  const el = document.documentElement
  isDark.value = el.classList.contains('dark')
  if (typeof MutationObserver !== 'undefined') {
    observer = new MutationObserver(() => (isDark.value = el.classList.contains('dark')))
    observer.observe(el, { attributes: true, attributeFilter: ['class'] })
  }
})
onBeforeUnmount(() => observer?.disconnect())

const shown = computed(() => props.series.filter((s) => props.focus === null || props.focus === s.id))

const chartData = computed(() => ({
  labels: props.labels,
  datasets: shown.value.map((s) => ({
    label: s.name,
    data: s.data,
    backgroundColor: s.color,
    hoverBackgroundColor: s.color,
    stack: 'total',
    borderWidth: 0,
    maxBarThickness: 64,
    categoryPercentage: 0.82,
    barPercentage: 0.92,
  })),
}))

const chartOptions = computed<ChartOptions<'bar'>>(() => {
  const dark = isDark.value
  const axis = dark ? '#64748b' : '#9ca3af'
  const grid = dark ? '#334155' : '#e5e7eb'
  const warn = dark ? '#fbbf24' : '#b45309'
  const m = props.metric
  return {
    responsive: true,
    maintainAspectRatio: false,
    animation: { duration: 200 },
    interaction: { mode: 'index', intersect: false },
    onClick: (_e: ChartEvent, els: ActiveElement[]) => {
      if (els.length) emit('select-column', els[0].index)
    },
    plugins: {
      legend: { display: false },
      tooltip: {
        backgroundColor: dark ? '#1e293b' : '#ffffff',
        titleColor: dark ? '#f3f4f6' : '#111827',
        bodyColor: dark ? '#d1d5db' : '#374151',
        footerColor: dark ? '#f3f4f6' : '#111827',
        borderColor: grid,
        borderWidth: 1,
        padding: 10,
        boxWidth: 8,
        boxHeight: 8,
        usePointStyle: false,
        filter: (item: TooltipItem<'bar'>) => Number(item.raw) !== 0,
        callbacks: {
          title: (items: TooltipItem<'bar'>[]) => (items.length ? props.fullLabels[items[0].dataIndex] ?? '' : ''),
          label: (item: TooltipItem<'bar'>) => ` ${item.dataset.label}  ${formatMetric(Number(item.raw), m)}`,
          footer: (items: TooltipItem<'bar'>[]) => {
            if (!items.length) return ''
            const i = items[0].dataIndex
            const sum = shown.value.reduce((a, s) => a + (s.data[i] ?? 0), 0)
            return `${props.totalLabel}  ${formatMetric(sum, m, { zeroAsDash: false })}`
          },
        },
      },
    },
    scales: {
      x: {
        stacked: true,
        grid: { display: false },
        border: { color: grid },
        ticks: {
          maxRotation: 0,
          autoSkip: true,
          autoSkipPadding: 12,
          font: { size: 11 },
          color: (ctx) => (props.incomplete[ctx.index] ? warn : axis),
        },
      },
      y: {
        stacked: true,
        beginAtZero: true,
        border: { display: false },
        grid: { color: grid },
        ticks: { maxTicksLimit: 5, font: { size: 11 }, color: axis, callback: (v) => formatMetricAxis(Number(v), m) },
      },
    },
  }
})
</script>
