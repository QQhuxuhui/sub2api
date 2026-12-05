<template>
  <div class="flex flex-wrap gap-1.5" role="group" :aria-label="t('team.breakdown.quickLabel')" data-testid="bd-quick">
    <button
      v-for="q in items"
      :key="q.id"
      type="button"
      class="h-[30px] rounded-full border px-3 text-[12.5px] transition-colors"
      :class="q.on
        ? 'border-primary-500 bg-primary-50 text-primary-600 dark:bg-primary-900/25 dark:text-primary-400'
        : 'border-gray-200 text-gray-700 hover:border-gray-300 dark:border-dark-700 dark:text-dark-200 dark:hover:border-dark-600'"
      :aria-pressed="q.on"
      :data-quick="q.id"
      @click="pick(q.start, q.end)"
    >
      {{ q.label }}
    </button>
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { quickRanges } from './breakdownModel'

// 团队页自有的日期快捷按钮（不改共享的 DateRangePicker）。当前区间与某项相同时该项高亮。
const props = defineProps<{ startDate: string; endDate: string; now?: Date }>()
const emit = defineEmits<{
  (e: 'update:startDate', v: string): void
  (e: 'update:endDate', v: string): void
}>()
const { t } = useI18n()

const LABEL = { month: 'team.breakdown.quickMonth', last30: 'team.breakdown.quickLast30', last3m: 'team.breakdown.quickLast3m' } as const

const items = computed(() =>
  quickRanges(props.now ?? new Date()).map((q) => ({
    ...q,
    label: t(LABEL[q.id]),
    on: props.startDate === q.start && props.endDate === q.end,
  })),
)

function pick(start: string, end: string) {
  emit('update:startDate', start)
  emit('update:endDate', end)
}
</script>
