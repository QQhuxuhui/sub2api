<template>
  <section class="card flex min-w-0 flex-col p-5">
    <header class="mb-3 flex flex-wrap items-center gap-2">
      <h3 class="text-sm font-semibold text-gray-900 dark:text-white">{{ title }}</h3>
      <slot name="badges" />
    </header>
    <div class="bb-bar-area">
      <Bar v-if="hasPositive" :data="chartData" :options="options" />
      <div v-else class="flex h-full items-center justify-center text-sm text-gray-400 dark:text-dark-400">
        <span v-if="loading && !hasValues" class="animate-pulse">{{ t('common.loading') }}</span>
        <!-- 有数据但全是 0：直接说没有，不画一张空坐标轴。 -->
        <span v-else-if="hasValues" data-test="body-buffer-bar-zero">{{ zeroText }}</span>
        <span v-else>{{ t('admin.bodyBuffer.empty') }}</span>
      </div>
    </div>
  </section>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { BarElement, CategoryScale, Chart as ChartJS, LinearScale, Tooltip } from 'chart.js'
import { Bar } from 'vue-chartjs'
import type { SeriesValue } from './bodyBufferSeries'

ChartJS.register(Tooltip, BarElement, LinearScale, CategoryScale)

interface Props {
  title: string
  labels: string[]
  data: SeriesValue[]
  color: string
  /** 所有时段都是 0 时显示的一句话 */
  zeroText: string
  loading?: boolean
}

const props = withDefaults(defineProps<Props>(), { loading: false })

const { t } = useI18n()

const isDarkMode = computed(() => document.documentElement.classList.contains('dark'))
const colors = computed(() => ({
  surface: isDarkMode.value ? '#1f2937' : '#ffffff',
  grid: isDarkMode.value ? '#374151' : '#f3f4f6',
  text: isDarkMode.value ? '#9ca3af' : '#6b7280'
}))

const hasValues = computed(() => props.data.some((v) => v !== null))
const hasPositive = computed(() => props.data.some((v) => v !== null && v > 0))

const chartData = computed(() => ({
  labels: props.labels,
  datasets: [
    {
      label: props.title,
      data: props.data,
      backgroundColor: props.color,
      borderRadius: 2,
      maxBarThickness: 18,
      // 数量为 0 的时段也留一条细线，和「没有数据」区分开。
      minBarLength: 1
    }
  ]
}))

const options = computed(() => {
  const c = colors.value
  return {
    responsive: true,
    maintainAspectRatio: false,
    animation: false as const,
    interaction: { intersect: false, mode: 'index' as const },
    plugins: {
      legend: { display: false },
      tooltip: {
        backgroundColor: c.surface,
        titleColor: isDarkMode.value ? '#f3f4f6' : '#111827',
        bodyColor: isDarkMode.value ? '#d1d5db' : '#4b5563',
        borderColor: c.grid,
        borderWidth: 1,
        padding: 10,
        displayColors: false,
        callbacks: {
          label: (context: { parsed: { y: number | null } }) => {
            const y = context.parsed.y
            return y === null ? '—' : Math.round(y).toLocaleString('en-US')
          }
        }
      }
    },
    scales: {
      x: { grid: { display: false }, ticks: { color: c.text, maxTicksLimit: 8, font: { size: 10 } } },
      y: {
        beginAtZero: true,
        grid: { color: c.grid },
        ticks: { color: c.text, precision: 0, font: { size: 10 } }
      }
    }
  }
})
</script>

<style scoped>
.bb-bar-area {
  position: relative;
  height: 15rem;
  min-height: 0;
}
</style>
