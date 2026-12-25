<template>
  <span :class="['inline-flex items-center gap-1.5 text-xs', text]" :data-tone="status.tone">
    <span :class="['h-2 w-2 shrink-0 rounded-full', dot]" aria-hidden="true"></span>{{ status.label }}
  </span>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import type { IQStatus, IQTone } from './iqStatus'

const props = defineProps<{ status: IQStatus }>()

const styles: Record<IQTone, [string, string]> = {
  good: ['bg-green-500', 'text-green-700 dark:text-green-400'],
  low: ['bg-red-500', 'text-red-600 dark:text-red-400'],
  bad: ['bg-amber-500', 'text-amber-700 dark:text-amber-400'],
  running: ['animate-pulse bg-primary-500 motion-reduce:animate-none', 'text-primary-700 dark:text-primary-300'],
  idle: ['bg-gray-300 dark:bg-dark-500', 'text-gray-500 dark:text-gray-400'],
}
const dot = computed(() => styles[props.status.tone][0])
const text = computed(() => styles[props.status.tone][1])
</script>
