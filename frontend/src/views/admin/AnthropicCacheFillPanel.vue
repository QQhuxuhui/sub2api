<template>
  <div class="space-y-6" data-test="cache-fill-panel">
    <div v-if="!rows" class="card p-6 text-sm text-gray-500">{{ loading ? t('common.loading') : loadError }}</div>
    <section v-else class="card space-y-4 p-5">
      <div class="flex flex-wrap items-center justify-between gap-3">
        <h2 class="flex items-center gap-2 text-base font-semibold text-gray-900 dark:text-white">
          {{ t('admin.anthropicFailover.cacheFill.title') }}
          <span class="text-gray-400" :title="t('admin.anthropicFailover.cacheFill.hint')" :aria-label="t('admin.anthropicFailover.cacheFill.hint')">
            <Icon name="infoCircle" size="sm" />
          </span>
        </h2>
        <div class="flex items-center gap-3">
          <button type="button" class="btn btn-primary" data-test="cache-fill-save" :disabled="saving" @click="save">{{ t('common.save') }}</button>
          <button type="button" class="btn btn-secondary" :disabled="loading" :title="t('common.refresh')" :aria-label="t('common.refresh')" @click="load">
            <Icon name="refresh" size="sm" />
          </button>
        </div>
      </div>

      <p v-if="rows.length === 0" class="text-sm text-gray-500">{{ t('admin.anthropicFailover.cacheFill.empty') }}</p>
      <ul v-else class="divide-y divide-gray-100 dark:divide-dark-700">
        <li v-for="row in rows" :key="row.group_id" class="py-3" :data-test="`cache-fill-group-${row.group_id}`">
          <div class="flex flex-wrap items-center gap-3">
            <span class="min-w-0 flex-1 truncate text-sm text-gray-900 dark:text-gray-100" :title="row.name">{{ row.name }}</span>
            <button
              type="button"
              class="inline-flex items-center gap-1 rounded-lg px-2 py-1 text-xs text-gray-500 hover:text-gray-900 dark:hover:text-white"
              :aria-expanded="row.open"
              :data-test="`cache-fill-filters-${row.group_id}`"
              @click="row.open = !row.open"
            >
              <Icon name="filter" size="xs" />
              {{ t('admin.anthropicFailover.cacheFill.filters') }}
              <span v-if="filterCount(row) > 0" class="badge badge-primary">{{ filterCount(row) }}</span>
            </button>
            <div class="tabs inline-flex" role="radiogroup" :aria-label="`${row.name} ${t('admin.anthropicFailover.cacheFill.mode')}`">
              <button
                v-for="mode in modes"
                :key="mode"
                type="button"
                role="radio"
                class="tab px-3 py-1"
                :class="[row.mode === mode ? 'tab-active' : '', row.mode === mode && mode === 'apply' ? 'text-emerald-600 dark:text-emerald-400' : '']"
                :aria-checked="row.mode === mode"
                :data-test="`cache-fill-mode-${row.group_id}-${mode}`"
                @click="row.mode = mode"
              >
                {{ t(`admin.anthropicFailover.cacheFill.modes.${mode}`) }}
              </button>
            </div>
          </div>
          <div v-if="row.open" class="mt-3 grid gap-3 sm:grid-cols-2">
            <label class="space-y-1 text-xs text-gray-500">
              <span>{{ t('admin.anthropicFailover.cacheFill.userIds') }}</span>
              <textarea
                v-model="row.userText"
                rows="2"
                class="input font-mono text-xs"
                :placeholder="t('admin.anthropicFailover.cacheFill.idsPlaceholder')"
                :data-test="`cache-fill-users-${row.group_id}`"
              />
            </label>
            <label class="space-y-1 text-xs text-gray-500">
              <span>{{ t('admin.anthropicFailover.cacheFill.apiKeyIds') }}</span>
              <textarea
                v-model="row.keyText"
                rows="2"
                class="input font-mono text-xs"
                :placeholder="t('admin.anthropicFailover.cacheFill.idsPlaceholder')"
                :data-test="`cache-fill-keys-${row.group_id}`"
              />
            </label>
          </div>
        </li>
      </ul>
    </section>
  </div>
</template>

<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import Icon from '@/components/icons/Icon.vue'
import { adminAPI } from '@/api/admin'
import type { AnthropicCacheFillConfig, AnthropicCacheFillMode } from '@/api/admin/anthropicFailover'
import { useAppStore } from '@/stores/app'

interface Row {
  group_id: number
  name: string
  mode: AnthropicCacheFillMode
  userText: string
  keyText: string
  open: boolean
}

const { t } = useI18n()
const appStore = useAppStore()

const modes: AnthropicCacheFillMode[] = ['off', 'observe', 'apply']
const rows = ref<Row[] | null>(null)
const loading = ref(true)
const saving = ref(false)
const loadError = ref('')

function errorText(err: unknown): string {
  const failure = err as { message?: string; response?: { data?: { message?: string } } }
  return failure.response?.data?.message || failure.message || t('admin.anthropicFailover.failed')
}

function toRows(config: AnthropicCacheFillConfig, groups: { id: number; name: string }[]): Row[] {
  const byGroup = new Map((config.groups || []).map((rule) => [rule.group_id, rule]))
  const list = groups.map((group) => ({ id: group.id, name: group.name }))
  // A saved group that is no longer listed keeps its setting visible.
  for (const id of byGroup.keys()) {
    if (!list.some((group) => group.id === id)) list.push({ id, name: String(id) })
  }
  return list.map((group) => {
    const rule = byGroup.get(group.id)
    const userText = (rule?.user_ids || []).join(', ')
    const keyText = (rule?.api_key_ids || []).join(', ')
    return { group_id: group.id, name: group.name, mode: rule?.mode || 'off', userText, keyText, open: false }
  })
}

// Returns null when the text holds anything but positive integers.
function parseIDs(text: string): number[] | null {
  const parts = text.split(/[\s,，]+/).filter(Boolean)
  const ids: number[] = []
  for (const part of parts) {
    if (!/^\d+$/.test(part) || Number(part) <= 0) return null
    ids.push(Number(part))
  }
  return ids
}

function filterCount(row: Row): number {
  return (parseIDs(row.userText)?.length || 0) + (parseIDs(row.keyText)?.length || 0)
}

async function load() {
  loading.value = true
  loadError.value = ''
  try {
    const [config, groups] = await Promise.all([adminAPI.anthropicFailover.getCacheFill(), adminAPI.groups.getAll('anthropic')])
    rows.value = toRows(config, groups)
  } catch (err) {
    loadError.value = errorText(err)
    appStore.showError(loadError.value)
  } finally {
    loading.value = false
  }
}

async function save() {
  if (!rows.value) return
  const groups: AnthropicCacheFillConfig['groups'] = []
  for (const row of rows.value) {
    const userIDs = parseIDs(row.userText)
    const keyIDs = parseIDs(row.keyText)
    if (!userIDs || !keyIDs) {
      row.open = true
      appStore.showError(t('admin.anthropicFailover.cacheFill.invalidIds'))
      return
    }
    // Off groups without filters are not stored.
    if (row.mode === 'off' && userIDs.length === 0 && keyIDs.length === 0) continue
    groups.push({ group_id: row.group_id, mode: row.mode, user_ids: userIDs, api_key_ids: keyIDs })
  }
  saving.value = true
  try {
    const saved = await adminAPI.anthropicFailover.updateCacheFill({ groups })
    const names = rows.value.map((row) => ({ id: row.group_id, name: row.name }))
    rows.value = toRows(saved, names)
    appStore.showSuccess(t('admin.anthropicFailover.saved'))
  } catch (err) {
    appStore.showError(errorText(err))
  } finally {
    saving.value = false
  }
}

onMounted(load)
</script>
