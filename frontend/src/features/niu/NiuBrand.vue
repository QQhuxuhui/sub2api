<template>
  <router-link to="/home" class="niu-brand">
    <svg viewBox="0 0 40 40" fill="none" stroke="currentColor" stroke-width="2" stroke-linejoin="round" aria-hidden="true">
      <path d="M4 7l6 9 10-3 10 3 6-9M10 16l3 12 7 7 7-7 3-12M13 28h14M10 16l10 6 10-6" />
      <g fill="var(--niu-hot)" stroke="none">
        <circle cx="4" cy="7" r="3" />
        <circle cx="36" cy="7" r="3" />
        <circle cx="20" cy="22" r="3" />
        <circle cx="20" cy="35" r="3" />
      </g>
    </svg>
    <span>{{ siteName }}</span>
  </router-link>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useAppStore } from '@/stores'

const appStore = useAppStore()
const siteName = computed(() => appStore.cachedPublicSettings?.site_name || appStore.siteName)
</script>

<style scoped>
.niu-brand {
  display: inline-flex;
  min-width: 0;
  align-items: center;
  gap: 10px;
  color: inherit;
  font-size: 22px;
  font-weight: 900;
}
.niu-brand span {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.niu-brand svg {
  width: 34px;
  height: 34px;
  flex: none;
}
</style>
