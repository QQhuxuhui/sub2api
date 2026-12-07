<template>
  <div class="space-y-6" data-test="sticky-magnet-panel">
    <div v-if="!rows" class="card p-6 text-sm text-gray-500">{{ loading ? t('common.loading') : loadError }}</div>
    <section v-else class="card space-y-4 p-5">
      <div class="flex flex-wrap items-center justify-between gap-3">
        <h2 class="flex items-center gap-2 text-base font-semibold text-gray-900 dark:text-white">
          {{ t('admin.anthropicFailover.stickyMagnet.title') }}
          <span class="text-gray-400" :title="t('admin.anthropicFailover.stickyMagnet.hint')" :aria-label="t('admin.anthropicFailover.stickyMagnet.hint')">
            <Icon name="infoCircle" size="sm" />
          </span>
        </h2>
        <div class="flex items-center gap-3">
          <button type="button" class="btn btn-primary" data-test="sticky-magnet-save" :disabled="saving" @click="save">{{ t('common.save') }}</button>
          <button type="button" class="btn btn-secondary" :disabled="loading" :title="t('common.refresh')" :aria-label="t('common.refresh')" @click="load">
            <Icon name="refresh" size="sm" />
          </button>
        </div>
      </div>

      <p v-if="rows.length === 0" class="text-sm text-gray-500">{{ t('admin.anthropicFailover.stickyMagnet.empty') }}</p>
      <ul v-else class="divide-y divide-gray-100 dark:divide-dark-700">
        <li v-for="row in rows" :key="row.group_id" class="py-3" :data-test="`sticky-magnet-group-${row.group_id}`">
          <div class="flex flex-wrap items-center gap-3">
            <span class="min-w-0 flex-1 truncate text-sm text-gray-900 dark:text-gray-100" :title="row.name">{{ row.name }}</span>
            <button
              type="button"
              class="inline-flex items-center gap-1 rounded-lg px-2 py-1 text-xs text-gray-500 hover:text-gray-900 dark:hover:text-white"
              :aria-expanded="row.open"
              :data-test="`sticky-magnet-filters-${row.group_id}`"
              @click="row.open = !row.open"
            >
              <Icon name="filter" size="xs" />
              {{ t('admin.anthropicFailover.stickyMagnet.filters') }}
              <span v-if="userCount(row) > 0" class="badge badge-primary">{{ userCount(row) }}</span>
            </button>
            <div class="tabs inline-flex" role="radiogroup" :aria-label="`${row.name} ${t('admin.anthropicFailover.stickyMagnet.mode')}`">
              <button
                v-for="mode in modes"
                :key="mode"
                type="button"
                role="radio"
                class="tab px-3 py-1"
                :class="[row.mode === mode ? 'tab-active' : '', row.mode === mode && mode === 'apply' ? 'text-emerald-600 dark:text-emerald-400' : '']"
                :aria-checked="row.mode === mode"
                :data-test="`sticky-magnet-mode-${row.group_id}-${mode}`"
                @click="row.mode = mode"
              >
                {{ t(`admin.anthropicFailover.stickyMagnet.modes.${mode}`) }}
              </button>
            </div>
          </div>
          <div v-if="row.open" class="mt-3 grid gap-3 sm:grid-cols-[2fr_1fr_1fr]">
            <label class="space-y-1 text-xs text-gray-500">
              <span>{{ t('admin.anthropicFailover.stickyMagnet.userIds') }}</span>
              <textarea
                v-model="row.userText"
                rows="2"
                class="input font-mono text-xs"
                :placeholder="t('admin.anthropicFailover.stickyMagnet.idsPlaceholder')"
                :data-test="`sticky-magnet-users-${row.group_id}`"
              />
            </label>
            <label class="space-y-1 text-xs text-gray-500">
              <span>{{ t('admin.anthropicFailover.stickyMagnet.cooldown') }}</span>
              <input
                v-model.number="row.cooldown"
                type="number"
                min="1"
                max="240"
                class="input font-mono text-xs"
                :data-test="`sticky-magnet-cooldown-${row.group_id}`"
              />
            </label>
            <label class="space-y-1 text-xs text-gray-500">
              <span>{{ t('admin.anthropicFailover.stickyMagnet.threshold') }}</span>
              <input
                v-model.number="row.threshold"
                type="number"
                min="1"
                max="100"
                class="input font-mono text-xs"
                :data-test="`sticky-magnet-threshold-${row.group_id}`"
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
import type { AnthropicStickyMagnetConfig, AnthropicStickyMagnetMode } from '@/api/admin/anthropicFailover'
import { useAppStore } from '@/stores/app'

interface Row {
  group_id: number
  name: string
  mode: AnthropicStickyMagnetMode
  userText: string
  cooldown: number
  threshold: number
  open: boolean
}

const DEFAULT_COOLDOWN = 10
const DEFAULT_THRESHOLD = 100

const { t } = useI18n()
const appStore = useAppStore()

const modes: AnthropicStickyMagnetMode[] = ['off', 'observe', 'apply']
const rows = ref<Row[] | null>(null)
const loading = ref(true)
const saving = ref(false)
const loadError = ref('')

function errorText(err: unknown): string {
  const failure = err as { message?: string; response?: { data?: { message?: string } } }
  return failure.response?.data?.message || failure.message || t('admin.anthropicFailover.failed')
}

function toRows(config: AnthropicStickyMagnetConfig, groups: { id: number; name: string }[]): Row[] {
  const byGroup = new Map((config.groups || []).map((rule) => [rule.group_id, rule]))
  const list = groups.map((group) => ({ id: group.id, name: group.name }))
  // A saved group that is no longer listed keeps its setting visible.
  for (const id of byGroup.keys()) {
    if (!list.some((group) => group.id === id)) list.push({ id, name: String(id) })
  }
  return list.map((group) => {
    const rule = byGroup.get(group.id)
    return {
      group_id: group.id,
      name: group.name,
      mode: rule?.mode || 'off',
      userText: (rule?.user_ids || []).join(', '),
      cooldown: rule?.cooldown_minutes || DEFAULT_COOLDOWN,
      threshold: rule?.load_threshold || DEFAULT_THRESHOLD,
      open: false
    }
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

function inRange(value: number, min: number, max: number): boolean {
  return Number.isInteger(value) && value >= min && value <= max
}

function userCount(row: Row): number {
  return parseIDs(row.userText)?.length || 0
}

async function load() {
  loading.value = true
  loadError.value = ''
  try {
    const [config, groups] = await Promise.all([adminAPI.anthropicFailover.getStickyMagnet(), adminAPI.groups.getAll('anthropic')])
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
  const groups: AnthropicStickyMagnetConfig['groups'] = []
  for (const row of rows.value) {
    const userIDs = parseIDs(row.userText)
    if (!userIDs) {
      row.open = true
      appStore.showError(t('admin.anthropicFailover.stickyMagnet.invalidIds'))
      return
    }
    if (!inRange(row.cooldown, 1, 240) || !inRange(row.threshold, 1, 100)) {
      row.open = true
      appStore.showError(t('admin.anthropicFailover.stickyMagnet.invalidNumber'))
      return
    }
    const isDefault = userIDs.length === 0 && row.cooldown === DEFAULT_COOLDOWN && row.threshold === DEFAULT_THRESHOLD
    // Off groups with default settings are not stored.
    if (row.mode === 'off' && isDefault) continue
    groups.push({ group_id: row.group_id, mode: row.mode, user_ids: userIDs, cooldown_minutes: row.cooldown, load_threshold: row.threshold })
  }
  saving.value = true
  try {
    const saved = await adminAPI.anthropicFailover.updateStickyMagnet({ groups })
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
