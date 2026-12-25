<template>
  <span v-if="images.broken.has(id)" data-role="unavailable" class="px-2 text-center text-xs text-gray-400">{{ t('iqShowcase.unavailable') }}</span>
  <img v-else-if="images.svgs[id]" :src="images.svgs[id]" :alt="alt" class="h-full w-full object-contain" loading="lazy" decoding="async" @error="images.broken.add(id)" />
  <span v-else class="h-full w-full animate-pulse bg-gray-100 motion-reduce:animate-none"></span>
</template>

<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import type { IQCardImages } from '@/composables/useIQCards'

withDefaults(defineProps<{ id: number; images: IQCardImages; alt?: string }>(), { alt: '' })
const { t } = useI18n()
</script>
