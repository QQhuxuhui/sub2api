<template>
  <ol :class="['flex items-stretch gap-[3px]', compact ? 'h-7' : 'h-12']" :aria-label="t('iqShowcase.recentRounds', { n: recent.length })">
    <li v-for="n in blanks" :key="`blank-${n}`" class="flex-1 rounded-sm bg-gray-100 dark:bg-dark-800" aria-hidden="true"></li>
    <li
      v-for="(p, i) in recent"
      :key="`${p.at}-${i}`"
      class="relative flex flex-1 items-end rounded-sm bg-gray-100 dark:bg-dark-800"
      data-role="round"
      :title="label(p)"
    >
      <span :class="['block w-full rounded-sm', colors[iqScoreTone(p.score, threshold)]]" :style="{ height: p.score === null ? '4px' : `max(4px, ${p.score * 100}%)` }"></span>
      <span class="sr-only">{{ label(p) }}</span>
    </li>
  </ol>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { formatDateTimeToMinute } from '@/utils/format'
import { iqPoints, iqScoreTone } from './iqStatus'
import type { IQShowcaseTrendPoint } from './iqStatus'

const ROUNDS = 24
const props = defineProps<{ trend: IQShowcaseTrendPoint[]; threshold?: number; compact?: boolean }>()
const { t } = useI18n()

const recent = computed(() => props.trend.slice(-ROUNDS))
// Missing rounds are blank on the left, so the newest is always on the right.
const blanks = computed(() => ROUNDS - recent.value.length)
const colors = { good: 'bg-green-500', low: 'bg-red-500', idle: 'bg-gray-300 dark:bg-dark-500' }

function label(p: IQShowcaseTrendPoint) {
  const time = formatDateTimeToMinute(p.at)
  return p.score === null ? t('iqShowcase.roundInvalid', { time }) : t('iqShowcase.roundScore', { time, score: iqPoints(p.score) })
}
</script>
