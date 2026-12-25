<template>
  <div class="space-y-6">
    <div class="flex flex-wrap items-center gap-2">
      <button
        v-for="h in IQ_HEALTHS"
        :key="h"
        type="button"
        :data-test="`iq-health-${h}`"
        :aria-pressed="filter === h"
        :class="[
          'inline-flex h-10 items-center gap-2 rounded-lg border px-3 text-sm transition-colors',
          filter === h
            ? 'border-primary-500 bg-primary-50 text-primary-700 dark:bg-primary-900/30 dark:text-primary-200'
            : 'border-gray-200 bg-white text-gray-600 hover:border-gray-300 dark:border-dark-600 dark:bg-dark-900 dark:text-gray-300',
        ]"
        @click="filter = filter === h ? null : h"
      >
        <IQStatusLight :status="{ tone: h, label: t(`iqProbe.health.${h}`) }" />
        <span class="font-semibold tabular-nums">{{ counts[h] }}</span>
      </button>
      <button type="button" class="btn btn-secondary ml-auto h-10 w-10 !p-0" data-test="iq-overview-refresh" :aria-label="t('common.refresh')" :disabled="loading" @click="refresh">
        <Icon name="refresh" size="md" :class="loading ? 'animate-spin' : ''" />
      </button>
    </div>

    <div v-if="firstLoad" class="flex justify-center py-16"><div class="h-8 w-8 animate-spin rounded-full border-b-2 border-primary-600"></div></div>
    <template v-else>
      <section class="space-y-3">
        <h2 class="text-base font-semibold text-gray-900 dark:text-white">{{ t('iqProbe.scope.group') }}</h2>
        <div v-if="items.length === 0" class="card flex flex-col items-center gap-3 py-10">
          <p class="text-sm text-gray-500 dark:text-gray-400">{{ t('iqShowcase.admin.empty') }}</p>
          <button type="button" class="btn btn-primary text-sm" data-test="iq-overview-add" @click="emit('add')">{{ t('iqShowcase.admin.add') }}</button>
        </div>
        <p v-else-if="shownItems.length === 0" class="py-4 text-sm text-gray-500 dark:text-gray-400">{{ t('iqProbe.overview.noMatch') }}</p>
        <article v-for="it in shownItems" :key="it.id" :data-test="`iq-overview-item-${it.id}`" class="rounded-2xl border border-gray-200 bg-white px-4 py-5 dark:border-dark-700 dark:bg-dark-900 sm:px-6">
          <header class="mb-4 flex flex-wrap items-center gap-x-3 gap-y-1">
            <h3 class="font-semibold text-gray-900 dark:text-white">{{ it.group_name || `#${it.group_id}` }}</h3>
            <span class="font-mono text-xs text-gray-500 dark:text-gray-400">{{ it.model }}</span>
            <span v-if="it.title !== it.model" class="text-xs text-gray-500 dark:text-gray-400">{{ it.title }}</span>
            <IQStatusLight :status="{ tone: healthOf(it), label: t(`iqProbe.health.${healthOf(it)}`) }" />
            <span v-if="!it.enabled" class="text-xs text-gray-400">{{ t('iqProbe.overview.stopped') }}</span>
            <span v-if="!it.public" class="rounded bg-gray-100 px-1.5 text-xs text-gray-500 dark:bg-dark-700 dark:text-gray-400" data-role="private">{{ t('iqProbe.overview.private') }}</span>
            <button type="button" class="ml-auto text-sm text-primary-600 hover:underline dark:text-primary-400" :data-test="`iq-overview-runs-${it.id}`" @click="emit('runs', it.id)">{{ t('iqProbe.overview.answers') }}</button>
          </header>
          <p v-if="noteOf(it)" class="mb-4 break-words rounded-lg bg-amber-50 px-3 py-2 text-xs text-amber-800 dark:bg-amber-900/20 dark:text-amber-300" data-role="note">{{ noteOf(it) }}</p>
          <IQResultRow
            :label="it.title"
            :score="it.score"
            :score-at="it.score_at"
            :trend="it.trend"
            :threshold="iqThreshold(it)"
            :logic="iqLogicStatus(t, it)"
            :svg="iqSVGStatus(t, it)"
            :cards="cardsOf(it)"
            :images="images"
            @zoom="(card) => (preview = { title: `${it.group_name} · ${it.title}`, card })"
          />
          <ul v-if="it.routes?.length" class="mt-4 flex flex-wrap gap-2 border-t border-gray-100 pt-3 dark:border-dark-700" :aria-label="t('iqProbe.route.label')" data-role="routes">
            <li v-for="(r, i) in it.routes" :key="i" class="text-xs text-gray-500 dark:text-gray-400">{{ routeText(t, r) }} <span class="tabular-nums">×{{ r.count }}</span></li>
          </ul>
        </article>
      </section>

      <section v-if="shownMonitors.length" class="space-y-3">
        <h2 class="text-base font-semibold text-gray-900 dark:text-white">{{ t('iqProbe.scope.account') }}</h2>
        <div class="grid gap-3 [grid-template-columns:repeat(auto-fill,minmax(230px,1fr))]">
          <button
            v-for="m in shownMonitors"
            :key="m.id"
            type="button"
            :data-test="`iq-overview-account-${m.id}`"
            class="min-w-0 rounded-xl border border-gray-200 bg-white p-4 text-left transition-colors hover:border-primary-400 dark:border-dark-700 dark:bg-dark-900"
            @click="emit('account', m)"
          >
            <span class="flex items-center justify-between gap-2">
              <span class="truncate text-sm font-medium text-gray-900 dark:text-white">{{ m.account_name || `#${m.account_id}` }}</span>
              <IQStatusLight class="shrink-0" :status="{ tone: iqAccountHealth(m), label: t(`iqProbe.health.${iqAccountHealth(m)}`) }" />
            </span>
            <span class="block truncate font-mono text-xs text-gray-500 dark:text-gray-400">{{ m.model }}</span>
            <span class="mt-2 flex items-end gap-3">
              <span class="w-10 text-2xl font-semibold tabular-nums text-gray-900 dark:text-white">{{ m.last_score === null ? '—' : iqPoints(m.last_score) }}</span>
              <IQScoreBars class="min-w-0 flex-1" compact hourly :trend="m.trend ?? []" :threshold="m.alert_enabled ? m.alert_threshold : undefined" />
            </span>
          </button>
        </div>
      </section>
    </template>

    <IQCardPreview :card="preview?.card ?? null" :title="preview?.title ?? ''" :images="images" @close="preview = null" />
  </div>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import Icon from '@/components/icons/Icon.vue'
import IQCardPreview from '@/components/iq/IQCardPreview.vue'
import IQResultRow from '@/components/iq/IQResultRow.vue'
import IQScoreBars from '@/components/iq/IQScoreBars.vue'
import IQStatusLight from '@/components/iq/IQStatusLight.vue'
import { IQ_HEALTHS, iqAccountHealth, iqGroupHealth, iqPoints, iqThreshold } from '@/components/iq/iqStatus'
import type { IQCard, IQHealth } from '@/components/iq/iqStatus'
import { iqLogicStatus, iqSVGStatus } from './iqItemStatus'
import { routeText } from './iqRunDetail'
import { iqShowcaseAdminAPI } from '@/api/admin/iqShowcase'
import type { IQShowcaseItem } from '@/api/admin/iqShowcase'
import type { IQProbeMonitor } from '@/api/admin/iqProbe'
import { useIQCards } from '@/composables/useIQCards'
import { useAppStore } from '@/stores/app'
import { extractI18nErrorMessage } from '@/utils/apiError'

const POLL_MS = 60_000
const props = defineProps<{ monitors: IQProbeMonitor[] }>()
const emit = defineEmits<{
  add: []
  runs: [itemId: number]
  account: [monitor: IQProbeMonitor]
  /** The account monitors are the page's; it reloads them along with this tab. */
  refresh: []
}>()

const { t } = useI18n()
const appStore = useAppStore()
const { images, show } = useIQCards(iqShowcaseAdminAPI.cards)
const items = ref<IQShowcaseItem[]>([])
const filter = ref<IQHealth | null>(null)
const loading = ref(false)
const firstLoad = ref(true)
const preview = ref<{ title: string; card: IQCard } | null>(null)
let timer: ReturnType<typeof setInterval> | null = null
let seq = 0

const healthOf = (it: IQShowcaseItem) => iqGroupHealth(it)
const shownItems = computed(() => items.value.filter((it) => !filter.value || healthOf(it) === filter.value))
const shownMonitors = computed(() => props.monitors.filter((m) => !filter.value || iqAccountHealth(m) === filter.value))
const counts = computed(() => {
  const out: Record<IQHealth, number> = { good: 0, low: 0, bad: 0, idle: 0 }
  for (const it of items.value) out[healthOf(it)]++
  for (const m of props.monitors) out[iqAccountHealth(m)]++
  return out
})

function cardsOf(it: IQShowcaseItem): IQCard[] {
  return (it.cards ?? []).map((c) => ({
    id: c.id,
    model: c.model,
    created_at: c.created_at,
    error: c.success ? undefined : c.error || t('iqShowcase.admin.failed'),
    note: routeText(t, { account_name: c.account_name, rule: c.intent_rule, state: c.route_state }),
  }))
}

/** What needs the administrator, if anything. */
function noteOf(it: IQShowcaseItem): string {
  if (!it.enabled) return ''
  if (it.key_problem) return t(`iqShowcase.admin.keyProblem.${it.key_problem}`)
  return it.logic_enabled && it.logic_status !== 'scored' ? it.logic_message : ''
}

async function load() {
  const mine = ++seq
  loading.value = true
  try {
    const { data } = await iqShowcaseAdminAPI.overview()
    if (mine !== seq) return
    items.value = data ?? []
    void show(items.value.flatMap((it) => (it.cards ?? []).filter((c) => c.success).map((c) => c.id)))
  } catch (err) {
    if (mine === seq) appStore.showError(extractI18nErrorMessage(err, t, 'iqShowcase.errors', t('common.error')))
  } finally {
    if (mine === seq) {
      loading.value = false
      firstLoad.value = false
    }
  }
}

function refresh() {
  emit('refresh')
  void load()
}

function refreshIfVisible() {
  if (!document.hidden) refresh()
}

onMounted(() => {
  void load()
  timer = setInterval(refreshIfVisible, POLL_MS)
  document.addEventListener('visibilitychange', refreshIfVisible)
})
onBeforeUnmount(() => {
  seq++
  if (timer) clearInterval(timer)
  document.removeEventListener('visibilitychange', refreshIfVisible)
})
</script>
