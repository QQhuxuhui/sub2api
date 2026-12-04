<template>
  <div class="space-y-6" data-test="session-merge-panel">
    <div v-if="!rows" class="card p-6 text-sm text-gray-500">{{ loading ? t('common.loading') : loadError }}</div>
    <section v-else class="card space-y-4 p-5">
      <div class="flex flex-wrap items-center justify-between gap-3">
        <h2 class="flex items-center gap-2 text-base font-semibold text-gray-900 dark:text-white">
          {{ t('admin.anthropicFailover.sessionMerge.title') }}
          <span class="text-gray-400" :title="t('admin.anthropicFailover.sessionMerge.hint')" :aria-label="t('admin.anthropicFailover.sessionMerge.hint')">
            <Icon name="infoCircle" size="sm" />
          </span>
        </h2>
        <div class="flex items-center gap-3">
          <span
            v-if="stats"
            class="font-mono text-xs text-gray-400"
            :title="t('admin.anthropicFailover.sessionMerge.instanceHint')"
            data-test="session-merge-instance"
          >{{ stats.instance }} · {{ stats.config_id }}<template v-if="stats.inflight_apply > 0"> · {{ t('admin.anthropicFailover.sessionMerge.inflight') }} {{ stats.inflight_apply }}</template></span>
          <span
            v-if="savedConfigID && stats && savedConfigID !== stats.config_id"
            class="badge badge-warning font-mono"
            :title="t('admin.anthropicFailover.sessionMerge.pendingHint')"
            data-test="session-merge-pending"
          >→ {{ savedConfigID }}</span>
          <button type="button" class="btn btn-primary" data-test="session-merge-save" :disabled="saving" @click="save">{{ t('common.save') }}</button>
          <button type="button" class="btn btn-secondary" :disabled="loading" :title="t('common.refresh')" :aria-label="t('common.refresh')" @click="load">
            <Icon name="refresh" size="sm" />
          </button>
        </div>
      </div>

      <p v-if="groupsError" class="text-xs text-amber-600 dark:text-amber-400" data-test="session-merge-groups-error">
        {{ t('admin.anthropicFailover.sessionMerge.groupsUnavailable') }}: {{ groupsError }}
      </p>
      <p v-if="statsError" class="text-xs text-amber-600 dark:text-amber-400" data-test="session-merge-stats-error">
        {{ t('admin.anthropicFailover.sessionMerge.statsUnavailable') }}: {{ statsError }}
      </p>
      <p v-if="rows.length === 0" class="text-sm text-gray-500">{{ t('admin.anthropicFailover.sessionMerge.empty') }}</p>
      <ul v-else class="divide-y divide-gray-100 dark:divide-dark-700">
        <li v-for="row in rows" :key="row.group_id" class="py-3" :data-test="`session-merge-group-${row.group_id}`">
          <div class="flex flex-wrap items-center gap-3">
            <span class="min-w-0 flex-1 truncate text-sm text-gray-900 dark:text-gray-100" :title="row.name">{{ row.name }}</span>
            <span
              v-if="windowOf(row.group_id)"
              class="flex items-center gap-2 font-mono text-xs text-gray-500"
              :data-test="`session-merge-summary-${row.group_id}`"
            >
              <span :title="t('admin.anthropicFailover.sessionMerge.stats.eligible')">{{ windowOf(row.group_id)!.eligible }}</span>
              <Icon name="arrowRight" size="xs" />
              <span :title="t('admin.anthropicFailover.sessionMerge.stats.sessions')">{{ windowOf(row.group_id)!.distinct_sessions }}</span>
            </span>
            <button
              type="button"
              class="inline-flex items-center gap-1 rounded-lg px-2 py-1 text-xs text-gray-500 hover:text-gray-900 dark:hover:text-white"
              :aria-expanded="row.open"
              :data-test="`session-merge-filters-${row.group_id}`"
              @click="row.open = !row.open"
            >
              <Icon name="filter" size="xs" />
              {{ t('admin.anthropicFailover.sessionMerge.filters') }}
              <span v-if="filterCount(row) > 0" class="badge badge-primary">{{ filterCount(row) }}</span>
            </button>
            <div class="tabs inline-flex" role="radiogroup" :aria-label="`${row.name} ${t('admin.anthropicFailover.sessionMerge.mode')}`">
              <button
                v-for="mode in modes"
                :key="mode"
                type="button"
                role="radio"
                class="tab px-3 py-1"
                :class="[row.mode === mode ? 'tab-active' : '', row.mode === mode && mode === 'apply' ? 'text-emerald-600 dark:text-emerald-400' : '']"
                :aria-checked="row.mode === mode"
                :data-test="`session-merge-mode-${row.group_id}-${mode}`"
                @click="row.mode = mode"
              >
                {{ t(`admin.anthropicFailover.sessionMerge.modes.${mode}`) }}
              </button>
            </div>
          </div>
          <div v-if="row.open" class="mt-3 space-y-3">
            <div class="grid gap-3 sm:grid-cols-3">
              <label class="space-y-1 text-xs text-gray-500">
                <span>{{ t('admin.anthropicFailover.sessionMerge.apiKeyIds') }}</span>
                <textarea
                  v-model="row.keyText"
                  rows="2"
                  class="input font-mono text-xs"
                  :placeholder="t('admin.anthropicFailover.sessionMerge.idsPlaceholder')"
                  :data-test="`session-merge-keys-${row.group_id}`"
                />
              </label>
              <label class="space-y-1 text-xs text-gray-500">
                <span>{{ t('admin.anthropicFailover.sessionMerge.uaPrefixes') }}</span>
                <textarea
                  v-model="row.uaText"
                  rows="2"
                  class="input font-mono text-xs"
                  :class="row.uaInvalid ? 'border-red-500' : ''"
                  :placeholder="t('admin.anthropicFailover.sessionMerge.uaPlaceholder')"
                  :data-test="`session-merge-ua-${row.group_id}`"
                />
              </label>
              <label class="space-y-1 text-xs text-gray-500">
                <span>{{ t('admin.anthropicFailover.sessionMerge.userIds') }}</span>
                <textarea
                  v-model="row.userText"
                  rows="2"
                  class="input font-mono text-xs"
                  :placeholder="t('admin.anthropicFailover.sessionMerge.idsPlaceholder')"
                  :data-test="`session-merge-users-${row.group_id}`"
                />
              </label>
            </div>
            <div class="flex flex-wrap gap-3">
              <label class="flex items-center gap-2 text-xs text-gray-500">
                <span>{{ t('admin.anthropicFailover.sessionMerge.windowMinutes') }}</span>
                <input v-model.number="row.window_minutes" type="number" min="5" max="240" class="input w-20" :data-test="`session-merge-window-${row.group_id}`" />
              </label>
              <label class="flex items-center gap-2 text-xs text-gray-500">
                <span>{{ t('admin.anthropicFailover.sessionMerge.buckets') }}</span>
                <input v-model.number="row.buckets" type="number" min="1" max="32" class="input w-20" :data-test="`session-merge-buckets-${row.group_id}`" />
              </label>
            </div>
            <dl
              v-if="windowOf(row.group_id)"
              class="grid grid-cols-2 gap-2 rounded-lg bg-gray-50 p-3 text-xs sm:grid-cols-4 dark:bg-dark-800"
              :data-test="`session-merge-stats-${row.group_id}`"
            >
              <div v-for="item in statItems(windowOf(row.group_id)!)" :key="item.key" class="space-y-0.5">
                <dt class="text-gray-500">{{ t(`admin.anthropicFailover.sessionMerge.stats.${item.key}`) }}</dt>
                <dd class="font-mono text-gray-900 dark:text-gray-100">{{ item.value }}</dd>
              </div>
            </dl>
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
import type {
  AnthropicSessionMergeConfig,
  AnthropicSessionMergeMode,
  AnthropicSessionMergeStats,
  AnthropicSessionMergeWindowStats
} from '@/api/admin/anthropicFailover'
import { useAppStore } from '@/stores/app'

interface Row {
  group_id: number
  name: string
  mode: AnthropicSessionMergeMode
  userText: string
  keyText: string
  uaText: string
  uaInvalid: boolean
  window_minutes: number
  buckets: number
  open: boolean
}

const { t } = useI18n()
const appStore = useAppStore()

const modes: AnthropicSessionMergeMode[] = ['off', 'observe', 'apply']
const rows = ref<Row[] | null>(null)
const stats = ref<AnthropicSessionMergeStats | null>(null)
const savedConfigID = ref('')
const statsError = ref('')
const groupsError = ref('')
// config_id of the setting the rows were loaded from; sent with a save so a
// stale view cannot overwrite a newer change (such as a rollback).
const loadedConfigID = ref('')
const loading = ref(true)
const saving = ref(false)
const loadError = ref('')

function errorText(err: unknown): string {
  const failure = err as { message?: string; response?: { data?: { message?: string } } }
  return failure.response?.data?.message || failure.message || t('admin.anthropicFailover.failed')
}

function toRows(config: AnthropicSessionMergeConfig, groups: { id: number; name: string }[]): Row[] {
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
      keyText: (rule?.api_key_ids || []).join(', '),
      uaText: (rule?.ua_prefixes || []).join('\n'),
      uaInvalid: false,
      window_minutes: rule?.window_minutes || 30,
      buckets: rule?.buckets || 4,
      open: false
    }
  })
}

// Returns null when the text holds anything but positive integers. Only a
// blank box means "no restriction": separators alone (",，") are an error,
// since saving them as an empty list would widen the scope.
function parseIDs(text: string): number[] | null {
  if (text.trim() === '') return []
  const parts = text.split(/[\s,，]+/).filter(Boolean)
  if (parts.length === 0) return null
  const ids: number[] = []
  for (const part of parts) {
    if (!/^\d+$/.test(part) || Number(part) <= 0) return null
    ids.push(Number(part))
  }
  return ids
}

// One prefix per line. Only a truly empty box means "every UA": a box holding
// only whitespace, or a blank line between prefixes, is an error, because an
// empty prefix would match every User-Agent.
function parsePrefixes(text: string): string[] | null {
  if (text === '') return []
  if (text.trim() === '') return null
  const lines = text.split('\n')
  while (lines.length > 0 && lines[lines.length - 1].trim() === '') lines.pop()
  while (lines.length > 0 && lines[0].trim() === '') lines.shift()
  const prefixes = lines.map((line) => line.trim())
  return prefixes.some((p) => p === '') ? null : prefixes
}

function filterCount(row: Row): number {
  return (parseIDs(row.userText)?.length || 0) + (parseIDs(row.keyText)?.length || 0) + (parsePrefixes(row.uaText)?.length || 0)
}

function windowOf(groupID: number): AnthropicSessionMergeWindowStats | null {
  const group = stats.value?.groups.find((g) => g.group_id === groupID)
  return group?.windows[0] || null
}

function percent(part: number, whole: number): string {
  return whole > 0 ? `${Math.round((part / whole) * 100)}%` : '—'
}

function clock(iso: string): string {
  const d = new Date(iso)
  return Number.isNaN(d.getTime()) ? '—' : d.toTimeString().slice(0, 5)
}

function statItems(w: AnthropicSessionMergeWindowStats): { key: string; value: string }[] {
  const skipped = Object.values(w.skipped || {}).reduce((sum, n) => sum + n, 0)
  return [
    { key: 'window', value: `${clock(w.window_start)}–${clock(w.window_end)}` },
    { key: 'eligible', value: String(w.eligible) },
    { key: 'skipped', value: String(skipped) },
    { key: 'outbound', value: String(w.outbound) },
    { key: 'applied', value: String(w.applied) },
    { key: 'seeds', value: `${w.distinct_seeds}${w.seeds_truncated ? '+' : ''}` },
    { key: 'sessions', value: `${w.distinct_sessions}${w.sessions_truncated ? '+' : ''}` },
    { key: 'failRate', value: percent(w.disabled_after_failure, w.applied) },
    { key: 'okRate', value: `${percent(w.final_ok, w.finished)} (${w.applied - w.finished})` }
  ]
}

async function loadStats() {
  statsError.value = ''
  try {
    stats.value = await adminAPI.anthropicFailover.getSessionMergeStats()
  } catch (err) {
    stats.value = null
    statsError.value = errorText(err)
  }
}

async function load() {
  loading.value = true
  loadError.value = ''
  try {
    // Statistics load on their own: a failing stats call must not keep the
    // admin from editing, and above all from rolling a group back.
    const statsLoad = loadStats()
    // The group list only supplies names and groups without a rule: when it
    // fails, saved rules still show (by group ID) and can be rolled back.
    const groupsLoad = adminAPI.groups.getAll('anthropic').then(
      (list) => list,
      (err) => {
        groupsError.value = errorText(err)
        return [] as { id: number; name: string }[]
      }
    )
    groupsError.value = ''
    const config = await adminAPI.anthropicFailover.getSessionMerge()
    const groups = await groupsLoad
    rows.value = toRows(config, groups)
    loadedConfigID.value = config.config_id || ''
    await statsLoad
  } catch (err) {
    loadError.value = errorText(err)
    appStore.showError(loadError.value)
  } finally {
    loading.value = false
  }
}

async function save() {
  if (!rows.value) return
  const groups: AnthropicSessionMergeConfig['groups'] = []
  for (const row of rows.value) {
    const userIDs = parseIDs(row.userText)
    const keyIDs = parseIDs(row.keyText)
    const prefixes = parsePrefixes(row.uaText)
    row.uaInvalid = prefixes === null
    if (!userIDs || !keyIDs) {
      row.open = true
      appStore.showError(t('admin.anthropicFailover.sessionMerge.invalidIds'))
      return
    }
    if (!prefixes) {
      row.open = true
      appStore.showError(t('admin.anthropicFailover.sessionMerge.invalidPrefixes'))
      return
    }
    // Off groups without filters are not stored.
    if (row.mode === 'off' && userIDs.length === 0 && keyIDs.length === 0 && prefixes.length === 0) continue
    groups.push({
      group_id: row.group_id,
      mode: row.mode,
      user_ids: userIDs,
      api_key_ids: keyIDs,
      ua_prefixes: prefixes,
      window_minutes: row.window_minutes,
      buckets: row.buckets
    })
  }
  saving.value = true
  try {
    const saved = await adminAPI.anthropicFailover.updateSessionMerge({ groups }, loadedConfigID.value)
    loadedConfigID.value = saved.config_id || ''
    const names = rows.value.map((row) => ({ id: row.group_id, name: row.name }))
    rows.value = toRows(saved, names)
    savedConfigID.value = saved.config_id || ''
    appStore.showSuccess(t('admin.anthropicFailover.saved'))
    // Instance, effective config id and in-flight count always come from one
    // stats response; the saved id is shown apart as the target.
    await loadStats()
  } catch (err) {
    appStore.showError(errorText(err))
  } finally {
    saving.value = false
  }
}

onMounted(load)
</script>
