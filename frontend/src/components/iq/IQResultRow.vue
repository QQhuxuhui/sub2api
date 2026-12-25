<template>
  <div class="grid gap-6 min-[900px]:grid-cols-[260px_minmax(0,1fr)] min-[900px]:gap-8">
    <section :aria-label="t('iqShowcase.logic')" class="min-w-0">
      <div class="flex min-h-6 items-center justify-between gap-2">
        <h4 class="text-sm font-medium text-gray-600 dark:text-gray-300">{{ t('iqShowcase.logic') }}</h4>
        <IQStatusLight :status="logic" data-role="logic-state" />
      </div>
      <div class="mt-2 flex items-baseline gap-1.5">
        <span :class="['text-[40px] font-semibold leading-none tabular-nums', scoreColor]" data-role="score">{{ score === null ? '—' : iqPoints(score) }}</span>
        <span v-if="score !== null" class="text-xs text-gray-500 dark:text-gray-400">{{ t('iqShowcase.outOf') }}</span>
        <span class="ml-auto text-xs text-gray-500 dark:text-gray-400" :title="scoreAt ? formatDateTimeToMinute(scoreAt) : ''">
          {{ scoreAt ? formatRelativeTime(scoreAt) : t('iqShowcase.noScore') }}
        </span>
      </div>
      <IQScoreBars class="mt-4" :trend="trend" :threshold="threshold" />
    </section>

    <section :aria-label="t('iqShowcase.drawing')" class="min-w-0">
      <div class="mb-3 flex min-h-6 items-center justify-between gap-2">
        <h4 class="text-sm font-medium text-gray-600 dark:text-gray-300">{{ t('iqShowcase.drawing') }}</h4>
        <IQStatusLight :status="svg" data-role="svg-state" />
      </div>
      <p v-if="cards.length === 0" class="py-3 text-sm text-gray-500 dark:text-gray-400">{{ t('iqShowcase.noCards') }}</p>
      <div v-else class="grid gap-3 [grid-template-columns:repeat(auto-fill,minmax(132px,1fr))]" data-role="cards">
        <template v-for="card in cards" :key="card.id">
          <div v-if="card.error" class="min-w-0" :data-test="`iq-showcase-failure-${card.id}`">
            <div class="aspect-[4/3] overflow-hidden break-words rounded-lg bg-red-50 p-2.5 text-xs leading-4 text-red-700 dark:bg-red-900/20 dark:text-red-300" :title="card.error">{{ card.error }}</div>
            <p class="mt-1 truncate text-xs text-gray-500 dark:text-gray-400">{{ shortTime(card.created_at) }}<template v-if="card.note"> · {{ card.note }}</template></p>
          </div>
          <button
            v-else
            type="button"
            :data-test="`iq-showcase-card-${card.id}`"
            :aria-label="t('iqShowcase.zoom', { title: label, time: formatDateTimeToMinute(card.created_at) })"
            :class="['min-w-0 cursor-zoom-in rounded-lg text-left focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-primary-500', images.fresh.has(card.id) ? 'iq-card-enter' : '']"
            @click="emit('zoom', card)"
            @animationend="images.fresh.delete(card.id)"
          >
            <span class="flex aspect-[4/3] items-center justify-center overflow-hidden rounded-lg border border-gray-200 bg-white transition-colors hover:border-primary-400 dark:border-dark-600">
              <IQCardImage :id="card.id" :images="images" />
            </span>
            <span class="mt-1 block truncate text-xs tabular-nums text-gray-500 dark:text-gray-400" :title="card.note">{{ shortTime(card.created_at) }}<template v-if="card.note"> · {{ card.note }}</template></span>
          </button>
        </template>
      </div>
    </section>
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import type { IQCardImages } from '@/composables/useIQCards'
import { formatDateTime, formatDateTimeToMinute, formatRelativeTime } from '@/utils/format'
import IQCardImage from './IQCardImage.vue'
import IQScoreBars from './IQScoreBars.vue'
import IQStatusLight from './IQStatusLight.vue'
import { iqPoints, iqScoreTone } from './iqStatus'
import type { IQCard, IQShowcaseTrendPoint, IQStatus } from './iqStatus'

/** Result of one monitored model: score and rounds on the left, drawings on the right. */
const props = defineProps<{
  label: string
  score: number | null
  scoreAt: string | null
  trend: IQShowcaseTrendPoint[]
  threshold?: number
  logic: IQStatus
  svg: IQStatus
  cards: IQCard[]
  images: IQCardImages
}>()
const emit = defineEmits<{ zoom: [card: IQCard] }>()
const { t } = useI18n()

const scoreColor = computed(
  () => ({ good: 'text-green-600 dark:text-green-400', low: 'text-red-600 dark:text-red-400', idle: 'text-gray-400 dark:text-gray-500' })[iqScoreTone(props.score, props.threshold)],
)

function shortTime(at: string) {
  return formatDateTime(at, { month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit', hour12: false })
}
</script>

<style scoped>
.iq-card-enter {
  animation: iq-card-in 0.55s cubic-bezier(0.2, 0.8, 0.2, 1) both;
}
@keyframes iq-card-in {
  from {
    opacity: 0;
    transform: scale(0.94);
  }
}
@media (prefers-reduced-motion: reduce) {
  .iq-card-enter {
    animation: none;
  }
}
</style>
