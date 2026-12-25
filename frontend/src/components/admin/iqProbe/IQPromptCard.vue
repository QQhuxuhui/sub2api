<template>
  <section class="card p-4" data-test="iq-prompt-card">
    <div class="flex flex-wrap items-center gap-x-3 gap-y-2">
      <h2 class="text-sm font-medium text-gray-900 dark:text-white">{{ t('iqShowcase.prompt.title') }}</h2>
      <span v-if="current" class="rounded bg-gray-100 px-1.5 py-0.5 text-xs text-gray-600 dark:bg-dark-700 dark:text-gray-300">{{ t('iqShowcase.version', { n: current.rev }) }}</span>
      <div class="ml-auto flex gap-2">
        <button type="button" class="btn btn-secondary text-sm" data-test="iq-prompt-reset" :disabled="!current || busy" @click="reset">{{ t('iqShowcase.prompt.reset') }}</button>
        <button type="button" class="btn btn-secondary text-sm" data-test="iq-prompt-edit" :disabled="!current" @click="edit">{{ t('common.edit') }}</button>
      </div>
    </div>
    <p v-if="current" class="mt-2 line-clamp-2 text-sm text-gray-500 dark:text-gray-400">{{ current.prompt }}</p>
    <p v-else-if="loaded" class="mt-2 text-sm text-gray-500 dark:text-gray-400">{{ t('iqShowcase.prompt.unavailable') }}</p>

    <BaseDialog :show="draft !== null" :title="t('iqShowcase.prompt.title')" width="wide" @close="draft = null">
      <textarea v-if="draft !== null" v-model="draft" rows="8" class="input text-sm" data-test="iq-prompt-text" :aria-label="t('iqShowcase.prompt.title')"></textarea>
      <p class="input-hint">{{ t('iqShowcase.prompt.hint') }}</p>
      <details v-if="prompts.length > 1" class="mt-4">
        <summary class="cursor-pointer text-sm text-gray-600 dark:text-gray-300">{{ t('iqShowcase.prompt.history') }}</summary>
        <ul class="mt-2 max-h-56 space-y-2 overflow-y-auto">
          <li v-for="p in prompts.slice(1)" :key="p.rev" class="flex items-start gap-3 text-xs text-gray-500 dark:text-gray-400">
            <span class="shrink-0 tabular-nums">{{ t('iqShowcase.version', { n: p.rev }) }}</span>
            <span class="line-clamp-2 min-w-0 flex-1">{{ p.prompt }}</span>
            <button type="button" class="shrink-0 text-primary-600 hover:underline dark:text-primary-400" @click="draft = p.prompt">{{ t('iqShowcase.prompt.use') }}</button>
          </li>
        </ul>
      </details>
      <template #footer>
        <div class="flex justify-end gap-3">
          <button type="button" class="btn btn-secondary" @click="draft = null">{{ t('common.cancel') }}</button>
          <button type="button" class="btn btn-primary" data-test="iq-prompt-save" :disabled="busy || !draft?.trim() || draft === current?.prompt" @click="save">{{ t('iqShowcase.prompt.publish') }}</button>
        </div>
      </template>
    </BaseDialog>
  </section>
</template>

<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import BaseDialog from '@/components/common/BaseDialog.vue'
import { iqShowcaseAdminAPI } from '@/api/admin/iqShowcase'
import type { IQShowcasePrompt } from '@/api/admin/iqShowcase'
import { useAppStore } from '@/stores/app'
import { extractI18nErrorMessage } from '@/utils/apiError'

/** The drawing prompt every group monitor follows unless it has its own. */
const { t } = useI18n()
const appStore = useAppStore()
/** Newest first. */
const prompts = ref<IQShowcasePrompt[]>([])
const loaded = ref(false)
const draft = ref<string | null>(null)
const busy = ref(false)
const current = computed(() => prompts.value[0] ?? null)

function showError(err: unknown) {
  appStore.showError(extractI18nErrorMessage(err, t, 'iqShowcase.errors', t('common.error')))
}

async function load() {
  try {
    prompts.value = (await iqShowcaseAdminAPI.listPrompts()).data ?? []
  } catch (err) {
    showError(err)
  } finally {
    loaded.value = true
  }
}

function edit() {
  draft.value = current.value?.prompt ?? ''
}

async function publish(send: () => Promise<unknown>) {
  busy.value = true
  try {
    await send()
    draft.value = null
    appStore.showSuccess(t('iqShowcase.prompt.published'))
    await load()
  } catch (err) {
    showError(err)
  } finally {
    busy.value = false
  }
}

function save() {
  const text = draft.value
  if (text) void publish(() => iqShowcaseAdminAPI.savePrompt(text))
}

function reset() {
  if (confirm(t('iqShowcase.prompt.confirmReset'))) void publish(() => iqShowcaseAdminAPI.resetPrompt())
}

onMounted(load)
</script>
