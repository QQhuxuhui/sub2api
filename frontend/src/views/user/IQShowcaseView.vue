<template>
  <AppLayout>
    <div class="space-y-6">
      <div class="flex flex-wrap items-start justify-between gap-3">
        <div class="min-w-0 max-w-3xl">
          <!-- The header shows the title on wide screens. -->
          <h1 class="mb-1 text-2xl font-semibold text-gray-900 dark:text-white lg:hidden">{{ t('iqShowcase.title') }}</h1>
          <p class="text-sm text-gray-500 dark:text-gray-400">{{ t('iqShowcase.subtitle') }}</p>
        </div>
        <div class="flex items-center gap-2">
          <select
            v-if="revs.length > 1"
            v-model="selectedRev"
            class="input h-10 w-auto"
            data-test="iq-showcase-rev"
            :aria-label="t('iqShowcase.promptVersion')"
            @change="refresh"
          >
            <option v-for="rev in revs" :key="rev" :value="rev">{{ t(rev === currentRev ? 'iqShowcase.versionCurrent' : 'iqShowcase.version', { n: rev }) }}</option>
          </select>
          <button type="button" class="btn btn-secondary h-10 w-10 !p-0" data-test="iq-showcase-refresh" :aria-label="t('common.refresh')" :disabled="loading" @click="refresh">
            <Icon name="refresh" size="md" :class="loading ? 'animate-spin' : ''" />
          </button>
        </div>
      </div>

      <div v-if="firstLoad" class="flex items-center justify-center py-16">
        <div class="h-8 w-8 animate-spin rounded-full border-b-2 border-primary-600"></div>
      </div>
      <EmptyState v-else-if="disabled" data-test="iq-showcase-disabled" :title="t('iqShowcase.disabledTitle')" :description="t('iqShowcase.disabledDescription')" />
      <EmptyState v-else-if="groups.length === 0" data-test="iq-showcase-empty" :title="t('iqShowcase.emptyTitle')" :description="t('iqShowcase.emptyDescription')" />

      <section
        v-for="group in groups"
        v-else
        :key="group.group_id"
        :data-test="`iq-showcase-group-${group.group_id}`"
        class="rounded-2xl border border-gray-200 bg-white dark:border-dark-700 dark:bg-dark-900"
      >
        <h2 class="border-b border-gray-100 px-4 py-3 text-base font-semibold text-gray-900 dark:border-dark-700 dark:text-white sm:px-6">{{ group.group_name }}</h2>
        <div class="divide-y divide-gray-100 dark:divide-dark-700">
          <article v-for="item in group.items" :key="item.id" :data-test="`iq-showcase-item-${item.id}`" class="px-4 py-5 sm:px-6">
            <h3 class="mb-3 flex flex-wrap items-baseline gap-x-2 text-sm font-semibold text-gray-800 dark:text-gray-100">
              {{ item.title }}
              <span v-if="item.model !== item.title" class="min-w-0 truncate font-mono text-xs font-normal text-gray-500 dark:text-gray-400">{{ item.model }}</span>
            </h3>
            <IQResultRow
              :label="item.title"
              :score="item.score"
              :score-at="item.score_at"
              :trend="item.trend"
              :logic="stateOf(item.logic_state)"
              :svg="stateOf(item.svg_state)"
              :cards="item.cards"
              :images="images"
              @zoom="(card) => (preview = { title: item.title, card })"
            />
          </article>
        </div>
      </section>
    </div>

    <IQCardPreview :card="preview?.card ?? null" :title="preview?.title ?? ''" :images="images" @close="preview = null" />
  </AppLayout>
</template>

<script setup lang="ts">
import { onBeforeUnmount, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import AppLayout from '@/components/layout/AppLayout.vue'
import EmptyState from '@/components/common/EmptyState.vue'
import Icon from '@/components/icons/Icon.vue'
import IQCardPreview from '@/components/iq/IQCardPreview.vue'
import IQResultRow from '@/components/iq/IQResultRow.vue'
import type { IQCard, IQStatus } from '@/components/iq/iqStatus'
import { iqShowcaseAPI } from '@/api/iqShowcase'
import type { IQShowcaseState, IQShowcaseUserGroup } from '@/api/iqShowcase'
import { useIQCards } from '@/composables/useIQCards'
import { extractApiErrorCode, extractI18nErrorMessage } from '@/utils/apiError'
import { useAppStore } from '@/stores/app'

const POLL_MS = 60_000

const { t } = useI18n()
const appStore = useAppStore()
const { images, show } = useIQCards(iqShowcaseAPI.cards)

const groups = ref<IQShowcaseUserGroup[]>([])
const revs = ref<number[]>([])
const currentRev = ref(0)
/** 0 until the first answer; the server then says which version it shows. */
const selectedRev = ref(0)
const loading = ref(false)
const firstLoad = ref(true)
const disabled = ref(false)
const preview = ref<{ title: string; card: IQCard } | null>(null)
let timer: ReturnType<typeof setInterval> | null = null
let seq = 0

function stateOf(state: IQShowcaseState): IQStatus {
  return { tone: { normal: 'good', abnormal: 'bad', idle: 'idle' }[state] as IQStatus['tone'], label: t(`iqShowcase.state.${state}`) }
}

async function refresh() {
  const mine = ++seq
  loading.value = true
  try {
    // Someone on the current version moves along when a new one is published.
    const wanted = selectedRev.value === currentRev.value ? undefined : selectedRev.value
    const { data } = await iqShowcaseAPI.view(wanted)
    if (mine !== seq) return
    disabled.value = false
    groups.value = data.groups ?? []
    revs.value = data.prompt_revs ?? []
    currentRev.value = data.current_prompt_rev
    selectedRev.value = data.prompt_rev
    void show(groups.value.flatMap((g) => g.items.flatMap((it) => it.cards.map((c) => c.id))))
  } catch (err) {
    if (mine !== seq) return
    if (extractApiErrorCode(err) === 'IQ_SHOWCASE_DISABLED') {
      disabled.value = true
      groups.value = []
      preview.value = null
      void show([])
    } else if (firstLoad.value || !document.hidden) {
      appStore.showError(extractI18nErrorMessage(err, t, 'iqShowcase.errors', t('common.error')))
    }
  } finally {
    if (mine === seq) {
      loading.value = false
      firstLoad.value = false
    }
  }
}

function refreshIfVisible() {
  if (!document.hidden) void refresh()
}

onMounted(() => {
  void refresh()
  timer = setInterval(refreshIfVisible, POLL_MS)
  document.addEventListener('visibilitychange', refreshIfVisible)
})

onBeforeUnmount(() => {
  seq++
  if (timer) clearInterval(timer)
  document.removeEventListener('visibilitychange', refreshIfVisible)
})
</script>
