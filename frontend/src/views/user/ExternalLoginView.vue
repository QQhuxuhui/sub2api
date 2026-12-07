<template>
  <div class="min-h-screen bg-gray-50 px-4 py-10 dark:bg-dark-900">
    <div class="mx-auto max-w-md">
      <div class="card p-6 text-center" data-testid="external-login-card">
        <template v-if="state === 'loading'">
          <div
            class="mx-auto h-8 w-8 animate-spin rounded-full border-2 border-primary-500 border-t-transparent"
          ></div>
          <h1 class="mt-4 text-lg font-semibold text-gray-900 dark:text-white">
            {{ t('externalLogin.title') }}
          </h1>
          <p class="mt-2 text-sm text-gray-600 dark:text-gray-400">
            {{ t('externalLogin.redirecting') }}
          </p>
        </template>

        <template v-else>
          <div
            class="mx-auto flex h-10 w-10 items-center justify-center rounded-full"
            :class="
              state === 'error'
                ? 'bg-red-100 text-red-600 dark:bg-red-900/30 dark:text-red-400'
                : 'bg-amber-100 text-amber-600 dark:bg-amber-900/30 dark:text-amber-400'
            "
          >
            <Icon name="exclamationTriangle" size="md" />
          </div>
          <h1 class="mt-4 text-lg font-semibold text-gray-900 dark:text-white">
            {{ t('externalLogin.title') }}
          </h1>
          <p class="mt-2 text-sm text-gray-600 dark:text-gray-400" data-testid="external-login-message">
            {{ message }}
          </p>
          <div class="mt-6 flex justify-center gap-3">
            <button
              v-if="state === 'error'"
              type="button"
              class="btn btn-primary"
              data-testid="external-login-retry"
              @click="issue"
            >
              {{ t('externalLogin.retry') }}
            </button>
            <router-link to="/dashboard" class="btn btn-secondary">
              {{ t('externalLogin.backToDashboard') }}
            </router-link>
          </div>
        </template>
      </div>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { useI18n } from 'vue-i18n'
import Icon from '@/components/icons/Icon.vue'
import { EXTERNAL_LOGIN_DISABLED_REASON, issueExternalLoginTicket } from '@/api/externalLogin'
import { readPersistedAuthUserId, useAuthStore } from '@/stores/auth'
import { buildExternalLoginLoginRedirect, readExternalLoginNonce } from '@/utils/safeRedirect'

type ViewState = 'loading' | 'invalid' | 'disabled' | 'accountChanged' | 'error'

const { t } = useI18n()
const route = useRoute()
const router = useRouter()
const authStore = useAuthStore()

const state = ref<ViewState>('loading')

// A repeated `?nonce=a&nonce=b` arrives as an array and is rejected.
const nonce = readExternalLoginNonce(route.query.nonce)

const message = computed(() => {
  switch (state.value) {
    case 'invalid':
      return t('externalLogin.invalidNonce')
    case 'disabled':
      return t('externalLogin.disabled')
    case 'accountChanged':
      return t('externalLogin.accountChanged')
    case 'error':
      return t('externalLogin.failed')
    default:
      return ''
  }
})

let inFlight = false
let challengeOwnerId: number | null | undefined

async function issue(): Promise<void> {
  if (!nonce) {
    state.value = 'invalid'
    return
  }
  if (inFlight) return
  inFlight = true
  state.value = 'loading'

  // Ownership: the monitor challenge (nonce) belongs to the account that first requested a
  // ticket on this page. Retries must not hand it to another account a different tab signed
  // in as meanwhile.
  const sentUserId = readPersistedAuthUserId()
  if (challengeOwnerId === undefined) {
    challengeOwnerId = sentUserId
  } else if (sentUserId === null || sentUserId !== challengeOwnerId) {
    state.value = 'accountChanged'
    inFlight = false
    return
  }

  try {
    const { redirect_url: redirectUrl } = await issueExternalLoginTicket(nonce)
    const currentUserId = readPersistedAuthUserId()
    if (currentUserId === null || currentUserId !== sentUserId) {
      // Logged out or switched to another account in another tab while issuing.
      state.value = 'accountChanged'
      return
    }
    if (typeof redirectUrl !== 'string' || redirectUrl === '') {
      state.value = 'error'
      return
    }
    // The request carries whatever token is persisted right now, which another tab may have
    // replaced before publishing its user. Only redirect when the ticket was issued for the
    // account this tab believes is signed in.
    const ticketUid = readTicketUid(redirectUrl)
    if (ticketUid === null) {
      state.value = 'error'
      return
    }
    if (ticketUid !== currentUserId) {
      state.value = 'accountChanged'
      return
    }
    window.location.replace(redirectUrl)
  } catch (error) {
    handleError(error, sentUserId)
  } finally {
    inFlight = false
  }
}

/** Reads `uid` from the unsigned payload of `<return_url>#ticket=<payload>.<sig>`. */
function readTicketUid(redirectUrl: string): number | null {
  try {
    const hash = new URL(redirectUrl).hash
    const params = new URLSearchParams(hash.startsWith('#') ? hash.slice(1) : hash)
    const ticket = params.get('ticket')
    const payload = ticket?.split('.')[0]
    if (!payload) return null
    const b64 = payload.replace(/-/g, '+').replace(/_/g, '/')
    const json = atob(b64 + '='.repeat((4 - (b64.length % 4)) % 4))
    const uid = (JSON.parse(json) as { uid?: unknown }).uid
    return typeof uid === 'number' && Number.isSafeInteger(uid) ? uid : null
  } catch {
    return null
  }
}

function handleError(error: unknown, sentUserId: number | null): void {
  const err = (error ?? {}) as { status?: number; code?: unknown; reason?: unknown }

  if (err.code === 'AUTH_SESSION_CHANGED') {
    state.value = 'accountChanged'
    return
  }

  if (err.status === 401) {
    const currentUserId = readPersistedAuthUserId()
    if (currentUserId !== null && currentUserId !== sentUserId) {
      // The 401 belongs to a session that another tab already replaced: keep the new one.
      state.value = 'accountChanged'
      return
    }
    // Final 401 (token revoked, user inactive, refresh failed...): end the session here and
    // come back to this page with the same nonce after signing in again.
    authStore.clearSession()
    void router.replace(buildExternalLoginLoginRedirect(nonce as string))
    return
  }

  if (err.reason === EXTERNAL_LOGIN_DISABLED_REASON) {
    state.value = 'disabled'
    return
  }

  if (err.status === 400) {
    state.value = 'invalid'
    return
  }

  // Rate limit, network, 5xx and any other error (including a plain 404 from an older
  // backend without this route): retryable in place; never retried automatically.
  state.value = 'error'
}

onMounted(() => {
  void issue()
})
</script>
