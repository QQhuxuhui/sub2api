<template>
  <BaseDialog :show="card !== null" :title="title" width="wide" :close-on-click-outside="true" @close="emit('close')">
    <div v-if="card" class="space-y-3">
      <div class="flex aspect-[4/3] max-h-[64vh] w-full items-center justify-center rounded-xl bg-white p-2">
        <IQCardImage :id="card.id" :images="images" :alt="title" />
      </div>
      <p class="text-center text-sm tabular-nums text-gray-500 dark:text-gray-400">{{ card.model }} · {{ formatDateTimeToMinute(card.created_at) }}</p>
    </div>
  </BaseDialog>
</template>

<script setup lang="ts">
import BaseDialog from '@/components/common/BaseDialog.vue'
import type { IQCardImages } from '@/composables/useIQCards'
import { formatDateTimeToMinute } from '@/utils/format'
import IQCardImage from './IQCardImage.vue'
import type { IQCard } from './iqStatus'

defineProps<{ card: IQCard | null; title: string; images: IQCardImages }>()
const emit = defineEmits<{ close: [] }>()
</script>
