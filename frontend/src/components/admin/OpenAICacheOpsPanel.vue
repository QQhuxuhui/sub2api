<template>
  <div class="space-y-4" data-testid="openai-cache-ops">
    <!-- 标题与时间范围 -->
    <div class="flex flex-wrap items-center gap-3">
      <h2 class="text-lg font-bold text-gray-900 dark:text-white">{{ t('admin.openaiCacheOps.title') }}</h2>
      <span class="text-sm text-gray-500 dark:text-gray-400">{{ t('admin.openaiCacheOps.subtitle') }}</span>
      <div class="ml-auto flex gap-1.5">
        <button
          v-for="h in hourOptions"
          :key="h"
          type="button"
          :class="['btn btn-sm', hours === h ? 'btn-primary' : 'btn-secondary']"
          :data-testid="`openai-cache-ops-hours-${h}`"
          @click="setHours(h)"
        >
          {{ t(`admin.openaiCacheOps.hours.${h}`) }}
        </button>
      </div>
    </div>

    <div v-if="loading && !overview" class="card flex h-40 items-center justify-center"><LoadingSpinner /></div>

    <template v-else-if="overview">
      <!-- 分组卡片 -->
      <div class="grid gap-3" style="grid-template-columns: repeat(auto-fill, minmax(240px, 1fr))">
        <button
          v-for="g in overview.groups"
          :key="g.group_id"
          type="button"
          :class="[
            'card flex flex-col gap-3 p-4 text-left transition',
            selectedId === g.group_id ? 'ring-2 ring-primary-500' : 'hover:ring-1 hover:ring-gray-300 dark:hover:ring-dark-500'
          ]"
          :data-testid="`openai-cache-ops-group-${g.group_id}`"
          @click="selectedId = g.group_id"
        >
          <div class="flex w-full items-center gap-2">
            <span class="h-2.5 w-2.5 flex-shrink-0 rounded-full" :class="dotClass(g)" />
            <span class="flex-1 truncate text-sm font-semibold text-gray-900 dark:text-white">{{ g.name || `#${g.group_id}` }}</span>
            <span :class="['badge', draftOf(g.group_id).enabled ? 'badge-primary' : 'badge-gray']">
              {{ draftOf(g.group_id).enabled ? t('admin.openaiCacheOps.on') : t('admin.openaiCacheOps.off') }}
            </span>
          </div>
          <div class="flex w-full items-end gap-2">
            <span class="text-3xl font-bold leading-none text-gray-900 dark:text-white">{{ fmtPct(g.rate) }}</span>
            <svg v-if="sparkPoints(g)" class="ml-auto" width="100" height="32" viewBox="0 0 100 32" aria-hidden="true">
              <polyline :points="sparkPoints(g)" fill="none" :stroke="sparkColor(g)" stroke-width="2" stroke-linejoin="round" stroke-linecap="round" />
            </svg>
          </div>
          <div class="flex w-full text-xs text-gray-500 dark:text-gray-400">
            <span>{{ t('admin.openaiCacheOps.strength') }} {{ draftOf(g.group_id).enabled ? levelLabel(draftOf(g.group_id).level) : '—' }}</span>
            <span class="ml-auto">{{ g.requests ? t('admin.openaiCacheOps.perDay', { n: fmtCount(g.requests) }) : t('admin.openaiCacheOps.noTraffic') }}</span>
          </div>
        </button>
      </div>

      <div v-if="selected && selectedDraft" class="flex flex-wrap items-start gap-4">
        <!-- 编辑区 -->
        <div class="card flex min-w-0 flex-col gap-5 p-5" style="flex: 999 1 560px">
          <div class="flex flex-wrap items-center gap-3">
            <h3 class="text-base font-bold text-gray-900 dark:text-white">{{ selected.name || `#${selected.group_id}` }}</h3>
            <button
              type="button"
              role="switch"
              :aria-checked="selectedDraft.enabled"
              data-testid="openai-cache-ops-toggle"
              :class="[
                'relative inline-flex h-6 w-11 flex-shrink-0 cursor-pointer rounded-full border-2 border-transparent transition-colors duration-200 ease-in-out focus:outline-none focus:ring-2 focus:ring-primary-500 focus:ring-offset-2',
                selectedDraft.enabled ? 'bg-primary-600' : 'bg-gray-200 dark:bg-dark-600'
              ]"
              @click="selectedDraft.enabled = !selectedDraft.enabled"
            >
              <span
                :class="[
                  'pointer-events-none inline-block h-5 w-5 transform rounded-full bg-white shadow ring-0 transition duration-200 ease-in-out',
                  selectedDraft.enabled ? 'translate-x-5' : 'translate-x-0'
                ]"
              />
            </button>
            <span class="text-sm text-gray-500 dark:text-gray-400">
              {{ selectedDraft.enabled ? t('admin.openaiCacheOps.enabledHint') : t('admin.openaiCacheOps.disabledHint') }}
            </span>
          </div>

          <div :class="['flex flex-col gap-5', !selectedDraft.enabled && 'pointer-events-none opacity-40']">
            <!-- 强度 -->
            <div class="flex flex-col gap-2">
              <div class="flex flex-wrap items-center gap-2">
                <span class="text-sm font-semibold text-gray-900 dark:text-white">{{ t('admin.openaiCacheOps.strengthTitle') }}</span>
                <div class="ml-auto flex gap-1.5">
                  <button
                    v-for="p in presets"
                    :key="p.key"
                    type="button"
                    :class="['btn btn-sm', selectedDraft.level === p.level ? 'btn-primary' : 'btn-secondary']"
                    :data-testid="`openai-cache-ops-preset-${p.key}`"
                    @click="selectedDraft.level = p.level"
                  >
                    {{ t(`admin.openaiCacheOps.levels.${p.key}`) }}
                  </button>
                </div>
              </div>
              <div class="flex items-center gap-3">
                <span class="text-xs text-gray-500">{{ t('admin.openaiCacheOps.lowEnd') }}</span>
                <input
                  v-model.number="selectedDraft.level"
                  type="range"
                  min="0"
                  max="100"
                  step="5"
                  class="h-7 flex-1 accent-primary-600"
                  :aria-label="t('admin.openaiCacheOps.strengthTitle')"
                  data-testid="openai-cache-ops-level"
                />
                <span class="text-xs text-gray-500">{{ t('admin.openaiCacheOps.highEnd') }}</span>
                <span class="w-10 text-right text-sm font-bold text-gray-900 dark:text-white">{{ selectedDraft.level }}</span>
              </div>
            </div>

            <!-- 保底可命中 -->
            <div class="flex flex-col gap-2">
              <span class="text-sm font-semibold text-gray-900 dark:text-white">{{ t('admin.openaiCacheOps.reachFloorTitle') }}</span>
              <div class="flex items-center gap-3">
                <span class="text-xs text-gray-500">{{ t('admin.openaiCacheOps.reachFloorOff') }}</span>
                <input
                  v-model.number="selectedDraft.reachFloor"
                  type="range"
                  min="0"
                  max="100"
                  step="1"
                  class="h-7 flex-1 accent-primary-600"
                  :aria-label="t('admin.openaiCacheOps.reachFloorTitle')"
                  data-testid="openai-cache-ops-reach-floor"
                />
                <span class="w-10 text-right text-sm font-bold text-gray-900 dark:text-white">
                  {{ selectedDraft.reachFloor > 0 ? `${selectedDraft.reachFloor}%` : t('admin.openaiCacheOps.reachFloorOff') }}
                </span>
              </div>
            </div>

            <!-- 间隔柱状图 -->
            <div class="flex flex-col gap-2">
              <div class="flex flex-wrap items-center gap-2">
                <span class="text-sm font-semibold text-gray-900 dark:text-white">{{ t('admin.openaiCacheOps.curveTitle') }}</span>
                <span v-if="selectedDraft.custom" class="badge badge-warning">{{ t('admin.openaiCacheOps.tuned') }}</span>
                <button
                  v-if="selectedDraft.custom"
                  type="button"
                  class="btn btn-secondary btn-sm"
                  data-testid="openai-cache-ops-reset-tune"
                  @click="selectedDraft.custom = null"
                >
                  {{ t('admin.openaiCacheOps.resetTune') }}
                </button>
                <button type="button" class="btn btn-secondary btn-sm ml-auto" data-testid="openai-cache-ops-tune" @click="tuning = !tuning">
                  {{ tuning ? t('admin.openaiCacheOps.tuneDone') : t('admin.openaiCacheOps.tune') }}
                </button>
              </div>
              <div
                class="grid items-end gap-2 border-b border-gray-200 px-1 pt-2 dark:border-dark-600"
                :style="{ gridTemplateColumns: `repeat(${bars.length || 1}, minmax(0, 1fr))`, height: '180px' }"
                data-testid="openai-cache-ops-bars"
              >
                <div v-for="(b, i) in bars" :key="i" class="flex h-full flex-col items-center justify-end gap-1">
                  <span class="text-xs font-semibold text-gray-900 dark:text-white">{{ Math.round(b.ratio) }}%</span>
                  <div
                    class="w-full max-w-[52px] rounded-t-md transition-all duration-200"
                    :class="b.unknown ? 'bg-primary-200 dark:bg-primary-800' : 'bg-primary-600'"
                    :style="{ height: `${Math.max(3, b.ratio * 1.4)}px` }"
                  />
                </div>
              </div>
              <div class="grid gap-2 px-1" :style="{ gridTemplateColumns: `repeat(${bars.length || 1}, minmax(0, 1fr))` }">
                <div v-for="(b, i) in bars" :key="i" class="flex flex-col items-center gap-1.5">
                  <span class="text-xs text-gray-500 dark:text-gray-400">{{ b.label }}</span>
                  <div v-if="tuning && !b.unknown" class="flex gap-0.5">
                    <button type="button" class="btn btn-secondary btn-sm px-2.5" :aria-label="`-1 ${b.label}`" :data-testid="`openai-cache-ops-dec-${i}`" @click="bump(i, -1)">−</button>
                    <button type="button" class="btn btn-secondary btn-sm px-2.5" :aria-label="`+1 ${b.label}`" :data-testid="`openai-cache-ops-inc-${i}`" @click="bump(i, 1)">+</button>
                  </div>
                </div>
              </div>
            </div>
          </div>
        </div>

        <!-- 预计 + 体验 -->
        <div class="flex min-w-[280px] flex-col gap-4" style="flex: 1 1 300px">
          <div class="card flex flex-col gap-4 p-5" data-testid="openai-cache-ops-estimate">
            <span class="text-sm font-semibold text-gray-900 dark:text-white">{{ t('admin.openaiCacheOps.estimateTitle') }}</span>
            <template v-if="estimate && estimate.est_rate != null">
              <div class="flex flex-col gap-1">
                <span class="text-xs text-gray-500">{{ t('admin.openaiCacheOps.rate') }}</span>
                <div class="flex items-baseline gap-2">
                  <span class="text-3xl font-bold leading-none text-gray-900 dark:text-white">{{ fmtPct(estimate.est_rate) }}</span>
                  <span :class="['badge', deltaClass(rateDelta, true)]">{{ fmtSigned(rateDelta, 1) }} {{ t('admin.openaiCacheOps.points') }}</span>
                </div>
                <div class="mt-1.5 h-2 overflow-hidden rounded bg-gray-200 dark:bg-dark-600">
                  <div class="h-full rounded bg-primary-600 transition-all" :style="{ width: `${estimate.est_rate}%` }" />
                </div>
              </div>
              <div class="flex flex-col gap-1">
                <span class="text-xs text-gray-500">{{ t('admin.openaiCacheOps.revenue') }} · {{ t('admin.openaiCacheOps.revenueWindow', { h: hours }) }}</span>
                <div class="flex items-baseline gap-2">
                  <span class="text-2xl font-bold leading-none text-gray-900 dark:text-white">{{ fmtMoney(estimate.est_revenue) }}</span>
                  <span :class="['badge', deltaClass(revenueDelta, true)]">{{ fmtSignedMoney(revenueDelta) }}</span>
                </div>
              </div>
              <span v-if="estimate.basis === 'reach'" class="text-xs text-gray-400">{{ t('admin.openaiCacheOps.estimateReach') }}</span>
            </template>
            <span v-else-if="estimate" class="text-sm text-gray-500">
              {{ estimate.basis === 'off' ? t('admin.openaiCacheOps.estimateOff') : t('admin.openaiCacheOps.estimateNone') }}
            </span>
            <div v-else class="flex h-16 items-center justify-center"><LoadingSpinner /></div>
          </div>

          <div class="card flex flex-col gap-3 p-5" data-testid="openai-cache-ops-health">
            <div class="flex items-center">
              <span class="text-sm font-semibold text-gray-900 dark:text-white">{{ t('admin.openaiCacheOps.healthTitle') }}</span>
              <span v-if="health" class="ml-auto text-xs text-gray-400">{{ t('admin.openaiCacheOps.healthPairs', { n: fmtCount(health.pairs) }) }}</span>
            </div>
            <div v-for="h in healthRows" :key="h.key" class="flex items-center gap-2">
              <span class="h-2.5 w-2.5 rounded-full" :class="h.value == null ? 'bg-gray-300' : h.value <= h.good ? 'bg-primary-600' : 'bg-amber-500'" />
              <span class="flex-1 text-sm text-gray-700 dark:text-gray-300">{{ t(`admin.openaiCacheOps.${h.key}`) }}</span>
              <span class="text-sm font-semibold text-gray-900 dark:text-white">{{ fmtPct(h.value) }}</span>
            </div>
          </div>
        </div>
      </div>

      <!-- 单独设置 -->
      <div class="card flex flex-col gap-3 p-5" data-testid="openai-cache-ops-exceptions">
        <div class="flex flex-wrap items-center gap-2">
          <span class="text-sm font-semibold text-gray-900 dark:text-white">{{ t('admin.openaiCacheOps.exceptionsTitle') }}</span>
          <span class="badge badge-primary">{{ overrides.length }}</span>
          <span class="text-xs text-gray-400">{{ t('admin.openaiCacheOps.exceptionsHint') }}</span>
        </div>
        <div v-for="(o, i) in overrides" :key="`${o.kind}-${o.id}`" class="flex flex-wrap items-center gap-3 rounded-lg bg-gray-50 px-3 py-2 dark:bg-dark-800">
          <span class="w-10 text-xs text-gray-500">{{ t(`admin.openaiCacheOps.kinds.${o.kind}`) }}</span>
          <span class="flex-1 text-sm font-medium text-gray-900 dark:text-white">#{{ o.id }} {{ names[`${o.kind}:${o.id}`] || '' }}</span>
          <div class="flex gap-1">
            <button
              v-for="m in modes"
              :key="m"
              type="button"
              :class="['btn btn-sm', o.mode === m ? 'btn-primary' : 'btn-secondary']"
              :data-testid="`openai-cache-ops-override-${i}-${m}`"
              @click="o.mode = m"
            >
              {{ t(`admin.openaiCacheOps.modes.${m}`) }}
            </button>
          </div>
          <button type="button" class="btn btn-secondary btn-sm" :aria-label="t('admin.openaiCacheOps.remove')" @click="overrides.splice(i, 1)">✕</button>
        </div>
        <div class="flex flex-wrap items-center gap-2">
          <div class="w-28"><Select v-model="addKind" :options="kindOptions" /></div>
          <input
            v-model.number="addId"
            type="number"
            min="1"
            class="input w-28"
            :placeholder="t('admin.openaiCacheOps.idPlaceholder')"
            data-testid="openai-cache-ops-add-id"
            @keydown.enter="addOverride"
          />
          <button type="button" class="btn btn-secondary btn-sm" :disabled="!canAdd" data-testid="openai-cache-ops-add" @click="addOverride">
            + {{ t('admin.openaiCacheOps.add') }}
          </button>
        </div>
      </div>

      <!-- 保存栏 -->
      <div class="sticky bottom-3 z-10 flex justify-end">
        <div v-if="dirty" class="card flex items-center gap-3 px-4 py-2 shadow-lg">
          <span class="text-sm text-amber-600 dark:text-amber-400">{{ t('admin.openaiCacheOps.unsaved') }}</span>
          <button type="button" class="btn btn-secondary btn-sm" data-testid="openai-cache-ops-undo" @click="initDrafts">{{ t('admin.openaiCacheOps.undo') }}</button>
          <button type="button" class="btn btn-primary btn-sm" :disabled="saving" data-testid="openai-cache-ops-save" @click="save">
            {{ t('admin.openaiCacheOps.save') }}
          </button>
        </div>
      </div>
    </template>
  </div>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, reactive, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { useAppStore } from '@/stores/app'
import LoadingSpinner from '@/components/common/LoadingSpinner.vue'
import Select from '@/components/common/Select.vue'
import {
  openaiCacheAPI,
  type OpenAICacheExitOverrideKind,
  type OpenAICacheExitOverrideMode,
  type OpenAICacheExitSimConfig,
  type OpenAICacheExitSimGap,
  type OpenAICacheExitSimOverride,
  type OpenAICacheOpsEstimate,
  type OpenAICacheOpsGroup,
  type OpenAICacheOpsHealth,
  type OpenAICacheOpsOverview
} from '@/api/admin/openaiCache'

// 运营用缓存命中设置：按分组开关 + 强度 + 间隔微调，用户/账号单独设置；
// 保存写入出口模拟配置（PUT /exit-sim），预计与体验为只读统计。

interface GroupDraft {
  enabled: boolean
  level: number
  /** 该组自己的间隔表；null = 全局表 */
  custom: OpenAICacheExitSimGap[] | null
  /** 保底可命中比例（%），0 = 关 */
  reachFloor: number
}

const emit = defineEmits<{ (e: 'saved'): void }>()

const { t } = useI18n()
const appStore = useAppStore()

const STANDARD = 50
const GOOD_RATE = 85
const hourOptions = [24, 168] as const
const presets = [
  { key: 'low', level: 20 },
  { key: 'standard', level: STANDARD },
  { key: 'high', level: 80 }
] as const
const modes: OpenAICacheExitOverrideMode[] = ['lower', 'higher', 'off']

const hours = ref<number>(24)
const loading = ref(false)
const saving = ref(false)
const overview = ref<OpenAICacheOpsOverview | null>(null)
const drafts = reactive<Record<number, GroupDraft>>({})
const overrides = ref<OpenAICacheExitSimOverride[]>([])
const names = ref<Record<string, string>>({})
const baseline = ref('')
const selectedId = ref<number | null>(null)
const tuning = ref(false)
const estimate = ref<OpenAICacheOpsEstimate | null>(null)
const health = ref<OpenAICacheOpsHealth | null>(null)
const addKind = ref<OpenAICacheExitOverrideKind>('user')
const addId = ref<number | null>(null)

const kindOptions = computed(() => [
  { value: 'user', label: t('admin.openaiCacheOps.kinds.user') },
  { value: 'account', label: t('admin.openaiCacheOps.kinds.account') }
])

const draftOf = (id: number): GroupDraft => drafts[id] ?? { enabled: false, level: STANDARD, custom: null, reachFloor: 0 }
const selected = computed(() => overview.value?.groups.find((g) => g.group_id === selectedId.value) ?? null)
const selectedDraft = computed(() => (selectedId.value != null ? drafts[selectedId.value] : undefined))

const snapshot = () =>
  JSON.stringify({
    d: Object.keys(drafts)
      .sort()
      .map((k) => [k, drafts[Number(k)]]),
    o: overrides.value
  })
const dirty = computed(() => baseline.value !== '' && snapshot() !== baseline.value)

const initDrafts = () => {
  const ov = overview.value
  if (!ov) return
  for (const k of Object.keys(drafts)) delete drafts[Number(k)]
  for (const g of ov.groups) {
    drafts[g.group_id] = {
      enabled: g.enabled,
      level: g.level,
      custom: g.custom_gap_ratios?.length ? g.custom_gap_ratios.map((r) => ({ ...r })) : null,
      reachFloor: g.reach_floor ?? 0
    }
  }
  overrides.value = ov.overrides.map((o) => ({ kind: o.kind, id: o.id, mode: o.mode }))
  names.value = Object.fromEntries(ov.overrides.map((o) => [`${o.kind}:${o.id}`, o.name]))
  baseline.value = snapshot()
}

const load = async () => {
  loading.value = true
  try {
    const keep = dirty.value
    overview.value = await openaiCacheAPI.getOpsOverview(hours.value)
    if (!keep) initDrafts()
    if (selectedId.value == null || !overview.value.groups.some((g) => g.group_id === selectedId.value)) {
      selectedId.value = overview.value.groups[0]?.group_id ?? null
    }
  } catch (error) {
    console.error('Failed to load cache ops overview:', error)
    appStore.showError(t('admin.openaiCacheOps.loadFailed'))
  } finally {
    loading.value = false
  }
}

const setHours = (h: number) => {
  if (hours.value === h) return
  hours.value = h
  load()
}

// ---- 预计（防抖，丢弃过期结果） ----
let estimateSeq = 0
let estimateTimer: ReturnType<typeof setTimeout> | null = null
const runEstimate = () => {
  const id = selectedId.value
  const d = selectedDraft.value
  if (id == null || !d) return
  const seq = ++estimateSeq
  openaiCacheAPI
    .estimateOps({
      group_id: id,
      enabled: d.enabled,
      level: d.level,
      gap_ratios: d.custom ?? undefined,
      reach_floor: d.reachFloor > 0 ? d.reachFloor : undefined,
      hours: hours.value
    })
    .then((res) => {
      if (seq === estimateSeq) estimate.value = res
    })
    .catch((error) => console.error('Failed to estimate cache ops:', error))
}
watch(
  // 兜底开关在高级设置里保存后面板会重新加载：即使草稿保留，也按新口径重算。
  () => [selectedId.value, hours.value, JSON.stringify(selectedDraft.value ?? null), overview.value?.config.upstream_floor ?? false],
  ([id, , , floor], old) => {
    if (estimateTimer) clearTimeout(estimateTimer)
    // 作废在途请求：防抖期间返回的旧结果不再写回。
    estimateSeq++
    if (!old || id !== old[0] || floor !== old[3]) estimate.value = null
    estimateTimer = setTimeout(runEstimate, 250)
  }
)

let healthSeq = 0
watch([selectedId, hours], ([id]) => {
  health.value = null
  if (id == null) return
  const seq = ++healthSeq
  openaiCacheAPI
    .getOpsHealth(id, hours.value)
    .then((res) => {
      if (seq === healthSeq) health.value = res
    })
    .catch((error) => console.error('Failed to load cache ops health:', error))
})

// ---- 柱状图与微调 ----
const gapLabel = (sec: number) => {
  if (sec === 0) return t('admin.openaiCacheOps.gapLonger')
  if (sec < 60) return t('admin.openaiCacheOps.gapSeconds', { n: sec })
  if (sec < 3600) return t('admin.openaiCacheOps.gapMinutes', { n: Math.round(sec / 60) })
  return t('admin.openaiCacheOps.gapHours', { n: Math.round(sec / 3600) })
}

const bars = computed(() => {
  const est = estimate.value
  if (!est) return []
  const rows = est.curve.map((r) => ({ ratio: r.ratio, label: gapLabel(r.max_seconds), unknown: false }))
  rows.push({ ratio: est.unknown_ratio, label: t('admin.openaiCacheOps.gapUnknown'), unknown: true })
  return rows
})

const bump = (i: number, delta: number) => {
  const d = selectedDraft.value
  const base = d?.custom ?? overview.value?.config.gap_ratios
  if (!d || !base || i >= base.length) return
  const next = base.map((r) => ({ ...r }))
  next[i].ratio = Math.min(100, Math.max(0, Math.round((next[i].ratio + delta) * 10) / 10))
  d.custom = next
}

// ---- 单独设置 ----
const canAdd = computed(
  () =>
    Number.isInteger(addId.value) &&
    (addId.value ?? 0) > 0 &&
    !overrides.value.some((o) => o.kind === addKind.value && o.id === addId.value)
)
const addOverride = () => {
  if (!canAdd.value || addId.value == null) return
  overrides.value.push({ kind: addKind.value, id: addId.value, mode: 'higher' })
  addId.value = null
}

// ---- 保存 ----
const buildConfig = (): OpenAICacheExitSimConfig | null => {
  const ov = overview.value
  if (!ov) return null
  const shown = new Set(ov.groups.map((g) => g.group_id))
  const cfg = ov.config
  // 页面不显示的分组（停用等）保持原样。
  const hiddenIds = (cfg.group_ids ?? []).filter((id) => !shown.has(id))
  const enabledIds = ov.groups.filter((g) => drafts[g.group_id]?.enabled).map((g) => g.group_id)
  const groupIds = [...enabledIds, ...hiddenIds]
  const groups = (cfg.groups ?? []).filter((g) => !shown.has(g.group_id))
  for (const g of ov.groups) {
    const d = drafts[g.group_id]
    if (!d) continue
    if (d.level !== STANDARD || d.custom || d.reachFloor > 0) {
      groups.push({
        group_id: g.group_id,
        level: d.level,
        ...(d.custom ? { gap_ratios: d.custom } : {}),
        ...(d.reachFloor > 0 ? { reach_floor: d.reachFloor } : {})
      })
    }
  }
  return {
    enabled: groupIds.length > 0,
    group_ids: groupIds,
    gap_ratios: cfg.gap_ratios,
    unknown_ratio: cfg.unknown_ratio,
    groups,
    overrides: overrides.value.map((o) => ({ ...o }))
    // upstream_floor 不在本页编辑，也不带：页面快照可能比高级设置里刚保存的旧，后端保留已存值。
  }
}

const save = async () => {
  const payload = buildConfig()
  if (!payload) return
  saving.value = true
  try {
    await openaiCacheAPI.updateExitSimulation(payload)
    baseline.value = ''
    await load()
    appStore.showSuccess(t('admin.openaiCacheOps.saved'))
    emit('saved')
  } catch (error) {
    console.error('Failed to save cache ops:', error)
    appStore.showError(t('admin.openaiCacheOps.saveFailed'))
  } finally {
    saving.value = false
  }
}

// ---- 展示 ----
const levelLabel = (level: number) =>
  t(`admin.openaiCacheOps.levels.${level <= 30 ? 'low' : level >= 70 ? 'high' : 'standard'}`)
const fmtPct = (v: number | null | undefined) => (v == null ? '—' : `${v.toFixed(1)}%`)
const fmtCount = (n: number) => (n >= 10000 ? `${(n / 10000).toFixed(1)}万` : n.toLocaleString())
const fmtMoney = (v: number | null | undefined) => (v == null ? '—' : `$${Math.round(v).toLocaleString()}`)
const fmtSigned = (v: number, digits: number) => `${v > 0 ? '+' : v < 0 ? '−' : '±'}${Math.abs(v).toFixed(digits)}`
const fmtSignedMoney = (v: number) => `${v > 0 ? '+' : v < 0 ? '−' : '±'}$${Math.abs(Math.round(v)).toLocaleString()}`
const deltaClass = (v: number, higherIsGood: boolean) =>
  Math.abs(v) < 0.05 ? 'badge-gray' : v > 0 === higherIsGood ? 'badge-success' : 'badge-warning'

const rateDelta = computed(() => (estimate.value?.est_rate ?? 0) - (estimate.value?.rate ?? 0))
const revenueDelta = computed(() => (estimate.value?.est_revenue ?? 0) - (estimate.value?.revenue ?? 0))

const healthRows = computed(() => {
  const h = health.value
  const pct = (n: number) => (h && h.pairs > 0 ? Math.round((n * 1000) / h.pairs) / 10 : null)
  return [
    { key: 'healthCliff', value: h ? pct(h.cliff) : null, good: 1 },
    { key: 'healthDrop', value: h ? pct(h.drop) : null, good: 3 },
    { key: 'healthZeroBig', value: selected.value?.zero_big_pct ?? null, good: 5 }
  ]
})

const dotClass = (g: OpenAICacheOpsGroup) =>
  g.rate == null || !draftOf(g.group_id).enabled ? 'bg-gray-300 dark:bg-dark-500' : g.rate >= GOOD_RATE ? 'bg-primary-600' : 'bg-amber-500'
const sparkColor = (g: OpenAICacheOpsGroup) =>
  g.rate == null ? '#9CA3AF' : g.rate >= GOOD_RATE ? '#0d9488' : '#d97706'
const sparkPoints = (g: OpenAICacheOpsGroup) => {
  const pts = g.spark.map((v, i) => [i, v] as const).filter((p): p is readonly [number, number] => p[1] != null)
  if (pts.length < 2) return ''
  const n = Math.max(g.spark.length - 1, 1)
  const vals = pts.map((p) => p[1])
  const lo = Math.min(...vals, 50)
  const hi = Math.max(...vals, lo + 1)
  return pts.map(([i, v]) => `${((i / n) * 100).toFixed(1)},${(30 - ((v - lo) / (hi - lo)) * 28).toFixed(1)}`).join(' ')
}

defineExpose({ load })
onMounted(load)
onBeforeUnmount(() => {
  if (estimateTimer) clearTimeout(estimateTimer)
})
</script>
