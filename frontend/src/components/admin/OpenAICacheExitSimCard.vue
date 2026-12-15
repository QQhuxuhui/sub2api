<template>
  <div class="card p-4" data-testid="openai-cache-exit-card">
    <div class="flex flex-wrap items-center gap-4">
      <div class="flex items-center gap-3" :title="t('admin.openaiCacheExit.hint')">
        <span class="text-sm font-semibold text-gray-900 dark:text-white">{{ t('admin.openaiCacheExit.title') }}</span>
        <button
          type="button"
          role="switch"
          data-testid="openai-cache-exit-toggle"
          :aria-checked="form.enabled"
          :class="[
            'relative inline-flex h-6 w-11 flex-shrink-0 cursor-pointer rounded-full border-2 border-transparent transition-colors duration-200 ease-in-out focus:outline-none focus:ring-2 focus:ring-primary-500 focus:ring-offset-2',
            form.enabled ? 'bg-primary-600' : 'bg-gray-200 dark:bg-dark-600'
          ]"
          @click="form.enabled = !form.enabled"
        >
          <span
            :class="[
              'pointer-events-none inline-block h-5 w-5 transform rounded-full bg-white shadow ring-0 transition duration-200 ease-in-out',
              form.enabled ? 'translate-x-5' : 'translate-x-0'
            ]"
          />
        </button>
      </div>
      <span class="badge badge-gray" data-testid="openai-cache-exit-scope">
        {{ form.group_ids.length ? t('admin.openaiCacheExit.groupsN', { n: form.group_ids.length }) : t('admin.openaiCacheExit.allGroups') }}
      </span>
      <div class="flex items-center gap-2" :title="t('admin.openaiCacheExit.floorHint')">
        <span class="text-sm text-gray-600 dark:text-gray-300">{{ t('admin.openaiCacheExit.floor') }}</span>
        <button
          type="button"
          role="switch"
          data-testid="openai-cache-exit-floor"
          :aria-checked="form.upstream_floor"
          :class="[
            'relative inline-flex h-6 w-11 flex-shrink-0 cursor-pointer rounded-full border-2 border-transparent transition-colors duration-200 ease-in-out focus:outline-none focus:ring-2 focus:ring-primary-500 focus:ring-offset-2',
            form.upstream_floor ? 'bg-primary-600' : 'bg-gray-200 dark:bg-dark-600'
          ]"
          @click="form.upstream_floor = !form.upstream_floor"
        >
          <span
            :class="[
              'pointer-events-none inline-block h-5 w-5 transform rounded-full bg-white shadow ring-0 transition duration-200 ease-in-out',
              form.upstream_floor ? 'translate-x-5' : 'translate-x-0'
            ]"
          />
        </button>
      </div>
      <button
        type="button"
        class="btn btn-secondary btn-sm"
        data-testid="openai-cache-exit-expand"
        :aria-expanded="expanded"
        @click="expanded = !expanded"
      >
        {{ expanded ? t('admin.openaiCacheExit.collapse') : t('admin.openaiCacheExit.expand') }}
      </button>
      <button
        v-if="!loaded && !loading"
        type="button"
        class="btn btn-secondary btn-sm ml-auto"
        data-testid="openai-cache-exit-reload"
        @click="load"
      >
        {{ t('common.refresh') }}
      </button>
      <button
        v-else
        type="button"
        class="btn btn-primary btn-sm ml-auto"
        :disabled="saving || loading || !loaded"
        data-testid="openai-cache-exit-save"
        @click="save"
      >
        {{ t('admin.openaiCache.simModal.save') }}
      </button>
    </div>

    <div v-if="expanded" class="mt-4 grid gap-4 lg:grid-cols-[minmax(0,1fr)_minmax(0,1fr)]" data-testid="openai-cache-exit-panel">
      <GroupSelector v-model="form.group_ids" :groups="groups" platform="openai" />
      <div>
        <div class="grid grid-cols-2 gap-2 sm:grid-cols-4">
          <label
            v-for="(row, i) in form.gap_ratios"
            :key="i"
            class="flex flex-col gap-1 text-xs text-gray-500 dark:text-gray-400"
          >
            <span class="flex items-center gap-1">
              <template v-if="i < form.gap_ratios.length - 1">
                &lt;
                <input
                  v-model.number="row.max_seconds"
                  type="number"
                  min="1"
                  step="1"
                  class="input w-16 px-1 py-0.5 text-xs"
                  :data-testid="`openai-cache-exit-gap-${i}`"
                />
                s
              </template>
              <template v-else>{{ t('admin.openaiCacheExit.longer') }}</template>
            </span>
            <span class="flex items-center gap-1">
              <input
                v-model.number="row.ratio"
                type="number"
                min="0"
                max="100"
                step="0.1"
                class="input w-20"
                :data-testid="`openai-cache-exit-ratio-${i}`"
              />
              %
            </span>
          </label>
          <label class="flex flex-col gap-1 text-xs text-gray-500 dark:text-gray-400" :title="t('admin.openaiCacheExit.unknownHint')">
            <span>{{ t('admin.openaiCacheExit.unknown') }}</span>
            <span class="flex items-center gap-1">
              <input
                v-model.number="form.unknown_ratio"
                type="number"
                min="0"
                max="100"
                step="0.1"
                class="input w-20"
                data-testid="openai-cache-exit-unknown"
              />
              %
            </span>
          </label>
        </div>
      </div>
    </div>
  </div>
</template>

<script setup lang="ts">
import { onMounted, reactive, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { useAppStore } from '@/stores/app'
import { adminAPI } from '@/api/admin'
import { openaiCacheAPI, type OpenAICacheExitSimConfig } from '@/api/admin/openaiCache'
import GroupSelector from '@/components/common/GroupSelector.vue'
import type { AdminGroup } from '@/types'

// 出口缓存模拟：Responses 请求的展示/计费缓存只由请求本身与会话间隔决定，与上游账号无关。
const emit = defineEmits<{
  (e: 'loaded', enabled: boolean): void
}>()

const { t } = useI18n()
const appStore = useAppStore()
const loading = ref(false)
// 首次读取成功前不允许保存，避免用表单默认值覆盖已有配置。
const loaded = ref(false)
const saving = ref(false)
const expanded = ref(false)
const groups = ref<AdminGroup[]>([])
const form = reactive<OpenAICacheExitSimConfig & { upstream_floor: boolean }>({
  enabled: false,
  group_ids: [],
  gap_ratios: [],
  unknown_ratio: 95,
  upstream_floor: false
})

const apply = (cfg: OpenAICacheExitSimConfig) => {
  form.enabled = cfg.enabled
  form.group_ids = [...(cfg.group_ids ?? [])]
  form.gap_ratios = (cfg.gap_ratios ?? []).map((row) => ({ ...row }))
  form.unknown_ratio = cfg.unknown_ratio
  form.upstream_floor = cfg.upstream_floor ?? false
  emit('loaded', cfg.enabled)
}

const load = async () => {
  loading.value = true
  try {
    const res = await openaiCacheAPI.getExitSimulation()
    apply(res.config)
    loaded.value = true
  } catch (error) {
    console.error('Failed to load exit cache simulation:', error)
    appStore.showError(t('admin.openaiCache.loadFailed'))
  } finally {
    loading.value = false
  }
}

const loadGroups = async () => {
  try {
    groups.value = await adminAPI.groups.getAll('openai')
  } catch (error) {
    console.error('Failed to load groups:', error)
  }
}

const valid = () => {
  const rows = form.gap_ratios
  if (!rows.length) return false
  const ratioOK = (v: number) => Number.isFinite(v) && v >= 0 && v <= 100
  let prev = 0
  for (let i = 0; i < rows.length; i++) {
    if (!ratioOK(rows[i].ratio)) return false
    if (i === rows.length - 1) {
      if (rows[i].max_seconds !== 0) return false
      continue
    }
    if (!Number.isInteger(rows[i].max_seconds) || rows[i].max_seconds <= prev) return false
    prev = rows[i].max_seconds
  }
  return ratioOK(form.unknown_ratio)
}

const save = async () => {
  if (!loaded.value) return
  if (!valid()) {
    appStore.showError(t('admin.openaiCacheExit.invalid'))
    return
  }
  saving.value = true
  try {
    const res = await openaiCacheAPI.updateExitSimulation({
      enabled: form.enabled,
      group_ids: [...form.group_ids],
      gap_ratios: form.gap_ratios.map((row) => ({ ...row })),
      unknown_ratio: form.unknown_ratio,
      upstream_floor: form.upstream_floor
    })
    apply(res.config)
    appStore.showSuccess(t('admin.openaiCache.simModal.saved'))
  } catch (error) {
    console.error('Failed to save exit cache simulation:', error)
    appStore.showError(t('admin.openaiCache.simModal.saveFailed'))
  } finally {
    saving.value = false
  }
}

defineExpose({ load })
onMounted(() => {
  load()
  loadGroups()
})
</script>
