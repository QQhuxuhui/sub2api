<template>
  <ol :class="['flex items-stretch gap-[3px]', compact ? 'h-7' : 'h-12']" :aria-label="hourly ? t('iqShowcase.last24Hours') : t('iqShowcase.recentRounds', { n: ran })">
    <template v-for="(b, i) in bars" :key="i">
      <li v-if="!b" class="flex-1 rounded-sm bg-gray-100 dark:bg-dark-800" aria-hidden="true"></li>
      <li v-else class="relative flex flex-1 items-end rounded-sm bg-gray-100 dark:bg-dark-800" data-role="round" :data-tone="tone(b)" :title="label(b)">
        <span :class="['block w-full rounded-sm', colors[tone(b)]]" :style="{ height: b.score === null ? '4px' : `max(4px, ${b.score * 100}%)` }"></span>
        <span class="sr-only">{{ label(b) }}</span>
      </li>
    </template>
  </ol>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { formatDateTimeToMinute } from '@/utils/format'
import { iqHourlyBars, iqPoints, iqScoreTone } from './iqStatus'
import type { IQBar, IQShowcaseTrendPoint } from './iqStatus'

const ROUNDS = 24
/** hourly: the last 24 hours instead of the last 24 rounds. */
const props = defineProps<{ trend: IQShowcaseTrendPoint[]; threshold?: number; compact?: boolean; hourly?: boolean }>()
const { t } = useI18n()

const bars = computed<(IQBar | null)[]>(() => {
  if (props.hourly) return iqHourlyBars(props.trend, Date.now())
  const recent = props.trend.slice(-ROUNDS).map((p) => ({ ...p, rounds: 1, invalid: p.score === null ? 1 : 0 }))
  // Missing rounds are blank on the left, so the newest is always on the right.
  return [...Array<null>(ROUNDS - recent.length).fill(null), ...recent]
})
const ran = computed(() => bars.value.filter(Boolean).length)
const colors = { good: 'bg-green-500', low: 'bg-red-500', idle: 'bg-gray-300 dark:bg-dark-500' }

/** An hour with an invalid round is never plain green. */
function tone(b: IQBar) {
  const byScore = iqScoreTone(b.score, props.threshold)
  return byScore === 'good' && b.invalid > 0 ? 'idle' : byScore
}

function label(b: IQBar) {
  const time = formatDateTimeToMinute(b.at)
  if (b.rounds === 1) return b.score === null ? t('iqShowcase.roundInvalid', { time }) : t('iqShowcase.roundScore', { time, score: iqPoints(b.score) })
  return t('iqShowcase.hourScore', { time: formatDateTimeToMinute(b.from ?? b.at), rounds: b.rounds, invalid: b.invalid, score: b.score === null ? '—' : iqPoints(b.score) })
}
</script>
