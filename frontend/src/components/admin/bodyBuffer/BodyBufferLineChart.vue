<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { Chart as ChartJS, CategoryScale, Legend, LineElement, LinearScale, PointElement, Tooltip } from 'chart.js'
import { Line } from 'vue-chartjs'
import type { SeriesValue } from './bodyBufferSeries'

ChartJS.register(Tooltip, Legend, LineElement, LinearScale, PointElement, CategoryScale)

export interface BodyBufferChartSeries {
  label: string
  color: string
  data: SeriesValue[]
  /** 画成细虚线（用于上限这类参考线） */
  dashed?: boolean
}

interface Props {
  title: string
  labels: string[]
  series: BodyBufferChartSeries[]
  /** 与 labels 等长；true 的点画成空心 */
  incomplete: boolean[]
  loading?: boolean
  /** 数值后缀，如 GiB、%、s */
  unit?: string
  digits?: number
  /** 纵轴固定上限（百分比图用 100） */
  yMax?: number
}

const props = withDefaults(defineProps<Props>(), {
  loading: false,
  unit: '',
  digits: 2,
  yMax: undefined
})

const { t } = useI18n()

const isDarkMode = computed(() => document.documentElement.classList.contains('dark'))
const colors = computed(() => ({
  surface: isDarkMode.value ? '#1f2937' : '#ffffff',
  grid: isDarkMode.value ? '#374151' : '#f3f4f6',
  text: isDarkMode.value ? '#9ca3af' : '#6b7280'
}))

const hasValues = computed(() => props.series.some((s) => s.data.some((v) => v !== null)))

function formatValue(value: number): string {
  const text = value.toFixed(props.digits)
  if (!props.unit) return text
  return props.unit === '%' ? `${text}%` : `${text} ${props.unit}`
}

// 两侧都缺测的孤立点没有线段可画，必须显示成点，否则整个点会消失。
function isIsolated(data: SeriesValue[], index: number): boolean {
  const prev = index > 0 ? data[index - 1] : null
  const next = index < data.length - 1 ? data[index + 1] : null
  return prev === null && next === null
}

const chartData = computed(() => {
  const c = colors.value
  return {
    labels: props.labels,
    datasets: props.series.map((s) => ({
      label: s.label,
      data: s.data,
      borderColor: s.color,
      backgroundColor: s.color,
      borderWidth: s.dashed ? 1.5 : 2,
      borderDash: s.dashed ? [6, 4] : [],
      tension: s.dashed ? 0 : 0.25,
      fill: false,
      spanGaps: false,
      pointRadius: s.data.map((v, i) => {
        if (v === null) return 0
        if (props.incomplete[i]) return 3
        return isIsolated(s.data, i) ? 2 : 0
      }),
      pointHoverRadius: 4,
      pointHitRadius: 10,
      pointBorderWidth: 1.5,
      pointBorderColor: s.color,
      pointBackgroundColor: s.data.map((_, i) => (props.incomplete[i] ? c.surface : s.color))
    }))
  }
})

const options = computed(() => {
  const c = colors.value
  return {
    responsive: true,
    maintainAspectRatio: false,
    animation: false as const,
    interaction: { intersect: false, mode: 'index' as const },
    plugins: {
      legend: {
        position: 'top' as const,
        align: 'end' as const,
        labels: { color: c.text, usePointStyle: true, boxWidth: 6, boxHeight: 6, font: { size: 10 } }
      },
      tooltip: {
        backgroundColor: c.surface,
        titleColor: isDarkMode.value ? '#f3f4f6' : '#111827',
        bodyColor: isDarkMode.value ? '#d1d5db' : '#4b5563',
        borderColor: c.grid,
        borderWidth: 1,
        padding: 10,
        callbacks: {
          title: (items: Array<{ dataIndex: number; label: string }>) => {
            const item = items[0]
            if (!item) return ''
            return props.incomplete[item.dataIndex] ? `${item.label} · ${t('admin.bodyBuffer.incomplete')}` : item.label
          },
          label: (context: { dataset: { label?: string }; parsed: { y: number | null } }) => {
            const y = context.parsed.y
            return `${context.dataset.label || ''}: ${y === null ? '—' : formatValue(y)}`
          }
        }
      }
    },
    scales: {
      x: {
        type: 'category' as const,
        grid: { display: false },
        ticks: { color: c.text, font: { size: 10 }, maxTicksLimit: 8, autoSkip: true, autoSkipPadding: 10, maxRotation: 0 }
      },
      y: {
        type: 'linear' as const,
        beginAtZero: true,
        max: props.yMax,
        grid: { color: c.grid },
        ticks: {
          color: c.text,
          font: { size: 10 },
          maxTicksLimit: 6,
          callback: (value: string | number) => (props.unit === '%' ? `${value}%` : value)
        }
      }
    }
  }
})
</script>

<template>
  <section class="card flex min-w-0 flex-col p-5">
    <header class="mb-3 flex flex-wrap items-center gap-2">
      <h3 class="text-sm font-semibold text-gray-900 dark:text-white">{{ title }}</h3>
      <span v-if="unit" class="text-xs text-gray-400 dark:text-dark-400">{{ unit }}</span>
      <slot name="badges" />
    </header>
    <div class="bb-chart-area">
      <Line v-if="hasValues" :data="chartData" :options="options" />
      <div v-else class="flex h-full items-center justify-center text-sm text-gray-400 dark:text-dark-400">
        <span v-if="loading" class="animate-pulse">{{ t('common.loading') }}</span>
        <span v-else>{{ t('admin.bodyBuffer.empty') }}</span>
      </div>
    </div>
  </section>
</template>

<style scoped>
.bb-chart-area {
  position: relative;
  height: 15rem;
  min-height: 0;
}
</style>
