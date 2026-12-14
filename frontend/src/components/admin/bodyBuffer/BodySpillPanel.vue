<template>
  <section class="card p-5" data-test="body-spill-panel">
    <div class="flex flex-wrap items-center gap-x-4 gap-y-3">
      <div class="bs-status order-1" :class="`bs-status-${state}`" data-test="body-spill-status" :data-status="state">
        <span class="bs-status-dot" aria-hidden="true" />
        <span class="text-sm font-semibold text-gray-900 dark:text-white">{{ t('admin.bodyBuffer.spill.title') }}</span>
        <span class="text-sm">{{ t(`admin.bodyBuffer.spill.status.${state}`) }}</span>
      </div>

      <div
        v-if="showSaved"
        class="order-3 w-full text-sm text-gray-500 dark:text-dark-400 sm:order-2 sm:w-auto"
        data-test="body-spill-saved"
      >
        {{ t('admin.bodyBuffer.spill.saved') }}
        <span class="ml-1 font-semibold tabular-nums text-gray-900 dark:text-white">{{ savedText }}</span>
        <span class="ml-2 tabular-nums">{{ liveText }}</span>
      </div>

      <div class="order-2 ml-auto flex items-center gap-3 sm:order-3">
        <button
          v-if="state === 'tripped'"
          type="button"
          class="btn btn-secondary btn-sm"
          :disabled="pending"
          data-test="body-spill-reset"
          @click="handleReset"
        >
          {{ t('admin.bodyBuffer.spill.reset') }}
        </button>
        <Toggle
          :model-value="enabled"
          :class="{ 'pointer-events-none opacity-50': toggleDisabled }"
          :aria-disabled="toggleDisabled"
          :aria-label="t('admin.bodyBuffer.spill.title')"
          data-test="body-spill-toggle"
          @update:model-value="handleToggle"
        />
      </div>
    </div>

    <div v-if="state !== 'unavailable'" class="mt-4 flex flex-wrap items-center gap-2" data-test="body-spill-groups">
      <span
        v-for="id in groupIds"
        :key="id"
        class="badge badge-primary inline-flex items-center gap-1"
        data-test="body-spill-group"
      >
        {{ groupName(id) }}
        <button
          type="button"
          class="bs-chip-remove"
          :disabled="pending"
          :aria-label="`${t('common.delete')} ${groupName(id)}`"
          data-test="body-spill-group-remove"
          @click="removeGroup(id)"
        >
          ×
        </button>
      </span>
      <Select
        v-if="addOptions.length > 0"
        :model-value="null"
        :options="addOptions"
        :placeholder="t('admin.bodyBuffer.spill.addGroup')"
        :disabled="pending"
        :class="['w-full sm:w-[180px]', { 'bs-add-attention': state === 'nogroup' }]"
        data-test="body-spill-add"
        @update:model-value="addGroup"
      />
    </div>
  </section>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { adminAPI } from '@/api/admin'
import type { BodySpillStatus } from '@/api/admin/bodyBuffer'
import { useAppStore } from '@/stores/app'
import Select from '@/components/common/Select.vue'
import Toggle from '@/components/common/Toggle.vue'
import { formatCount, formatGiB, spillStatus } from './bodyBufferSeries'

// 落盘面板：开关、灰度分组、当前状态与「恢复」。状态每 15 秒刷新一次；所有修改
// 立即保存，保存失败回到保存前的样子。
const props = defineProps<{ groups: Array<{ id: number; name: string }> }>()

const REFRESH_INTERVAL_MS = 15_000

const { t } = useI18n()
const appStore = useAppStore()

const status = ref<BodySpillStatus | null>(null)
const pending = ref(false)
// 每次保存加一；读取开始之后发生过保存，读取结果作废。
let version = 0
let timer: ReturnType<typeof setInterval> | null = null

const state = computed(() => spillStatus(status.value))
const enabled = computed(() => status.value?.enabled === true)
const groupIds = computed(() => status.value?.group_ids ?? [])
const toggleDisabled = computed(() => state.value === 'unavailable' || pending.value)
// 没在起作用的状态（没开、没选分组、不可用）不摆数字。
const showSaved = computed(() => !['unavailable', 'off', 'nogroup'].includes(state.value))
const savedText = computed(() => formatGiB(status.value?.state.live_bytes ?? 0, 2))
const liveText = computed(() => `${formatCount(status.value?.state.live ?? 0)} ${t('admin.bodyBuffer.spill.requests')}`)

const addOptions = computed(() =>
  props.groups.filter((g) => !groupIds.value.includes(g.id)).map((g) => ({ value: g.id, label: g.name }))
)

function groupName(id: number): string {
  return props.groups.find((g) => g.id === id)?.name ?? `#${id}`
}

function errorText(err: unknown): string {
  const failure = err as { message?: string; response?: { data?: { message?: string } } }
  return failure?.response?.data?.message || failure?.message || t('common.error')
}

async function load(silent = false) {
  if (pending.value) return
  const started = version
  try {
    const next = await adminAPI.bodyBuffer.getSpillStatus()
    if (started === version && !pending.value) status.value = next
  } catch (err) {
    if (!silent) appStore.showError(errorText(err))
  }
}

async function run(action: () => Promise<BodySpillStatus>) {
  if (pending.value) return
  version++
  pending.value = true
  try {
    status.value = await action()
  } catch (err) {
    appStore.showError(errorText(err))
  } finally {
    pending.value = false
  }
}

function save(nextEnabled: boolean, nextGroups: number[]) {
  return run(() => adminAPI.bodyBuffer.updateSpillSettings({ enabled: nextEnabled, group_ids: nextGroups }))
}

function handleToggle(next: boolean) {
  if (toggleDisabled.value) return
  void save(next, groupIds.value)
}

function addGroup(value: string | number | boolean | null) {
  const id = Number(value)
  if (value === null || !Number.isInteger(id) || id <= 0 || groupIds.value.includes(id)) return
  void save(enabled.value, [...groupIds.value, id])
}

function removeGroup(id: number) {
  void save(
    enabled.value,
    groupIds.value.filter((g) => g !== id)
  )
}

function handleReset() {
  void run(() => adminAPI.bodyBuffer.resetSpillBreaker())
}

onMounted(() => {
  void load()
  timer = setInterval(() => void load(true), REFRESH_INTERVAL_MS)
})

onBeforeUnmount(() => {
  if (timer !== null) {
    clearInterval(timer)
    timer = null
  }
})
</script>

<style scoped>
.bs-status {
  display: inline-flex;
  align-items: center;
  gap: 0.5rem;
}

.bs-status-dot {
  width: 0.625rem;
  height: 0.625rem;
  border-radius: 9999px;
  background-color: currentColor;
  box-shadow: 0 0 0 3px color-mix(in srgb, currentColor 18%, transparent);
}

.bs-status-active {
  color: #2563eb;
}

.bs-status-standby {
  color: #059669;
}

.bs-status-slow,
.bs-status-nogroup {
  color: #d97706;
}

.bs-status-tripped {
  color: #dc2626;
}

.bs-status-off,
.bs-status-unavailable {
  color: #6b7280;
}

.bs-chip-remove {
  line-height: 1;
  opacity: 0.6;
}

.bs-chip-remove:hover,
.bs-chip-remove:focus-visible {
  opacity: 1;
}

.bs-add-attention {
  border-radius: 0.5rem;
  box-shadow: 0 0 0 2px color-mix(in srgb, #d97706 55%, transparent);
}
</style>
