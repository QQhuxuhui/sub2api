<template>
  <div class="niu dark" data-testid="niu-home">
    <header class="hero">
      <div ref="stage" class="niu-stage">
        <picture v-if="unsupported">
          <source :srcset="posterTall" media="(max-aspect-ratio: 21/20)" />
          <img :src="posterWide" alt="" data-testid="niu-poster" />
        </picture>
      </div>
      <template v-if="!unsupported">
        <span v-for="name in MODELS" :key="name" ref="labels" class="star" aria-hidden="true"><b>{{ name }}</b></span>
      </template>

      <nav class="niu-wrap nav">
        <NiuBrand class="brand" />
        <a v-if="apiBaseUrl" class="link wide" href="#niu-access" @click.prevent="scrollToSection('niu-access')">{{ t('niu.navAccess') }}</a>
        <a class="link wide" href="#niu-compare" @click.prevent="scrollToSection('niu-compare')">{{ t('niu.navCompare') }}</a>
        <router-link v-if="showModelPlaza" class="link wide" to="/model-plaza">{{ t('nav.modelPlaza') }}</router-link>
        <a v-if="docUrl" class="link wide" :href="docUrl" target="_blank" rel="noopener noreferrer">{{ t('home.docs') }}</a>
        <a v-if="telegramUrl" class="link wide" :href="telegramUrl" target="_blank" rel="noopener noreferrer" data-test="home-telegram">Telegram</a>
        <LocaleSwitcher class="locale" />
        <router-link class="link enter" :to="isAuthenticated ? dashboardPath : '/login'">
          {{ isAuthenticated ? t('home.dashboard') : t('home.login') }}
        </router-link>
      </nav>

      <div class="niu-wrap copy">
        <h1>{{ siteName }}</h1>
        <p>{{ t('niu.tagline') }}</p>
        <div class="row">
          <router-link class="cta" :to="startPath">{{ isAuthenticated ? t('home.goToDashboard') : t('home.getStarted') }}</router-link>
          <a v-if="apiBaseUrl" class="cta ghost" href="#niu-access" @click.prevent="scrollToSection('niu-access')">{{ t('niu.howToConnect') }}</a>
        </div>
      </div>
    </header>

    <main>
      <section class="band">
        <div class="niu-wrap">
          <h2>{{ t('niu.featuresTitle') }}</h2>
          <ul class="features">
            <li v-for="key in FEATURES" :key="key">
              <h3>{{ t(`home.features.${key}`) }}</h3>
              <p>{{ t(`home.features.${key}Desc`) }}</p>
            </li>
          </ul>
        </div>
      </section>

      <section v-if="apiBaseUrl" id="niu-access" class="band raised">
        <div class="niu-wrap">
          <h2>{{ t('niu.accessTitle') }}</h2>
          <div class="url">
            <code>{{ apiBaseUrl }}</code>
            <button type="button" @click="copyToClipboard(apiBaseUrl)">{{ copied ? t('niu.copied') : t('niu.copy') }}</button>
          </div>
        </div>
      </section>

      <section id="niu-compare" class="band">
        <div class="niu-wrap">
          <h2>{{ t('niu.compareTitle') }}</h2>
          <table class="versus">
            <thead>
              <tr>
                <th scope="col">{{ t('home.comparison.headers.feature') }}</th>
                <th scope="col">{{ t('home.comparison.headers.official') }}</th>
                <th scope="col">{{ siteName }}</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="key in COMPARISONS" :key="key">
                <th scope="row">{{ t(`home.comparison.items.${key}.feature`) }}</th>
                <td>{{ t(`home.comparison.items.${key}.official`) }}</td>
                <td class="us">{{ t(`home.comparison.items.${key}.us`) }}</td>
              </tr>
            </tbody>
          </table>
        </div>
      </section>

      <section class="band">
        <div class="niu-wrap closing">
          <h2>{{ t('niu.closingTitle') }}</h2>
          <div class="row">
            <router-link class="cta" :to="startPath">{{ isAuthenticated ? t('home.goToDashboard') : t('home.getStarted') }}</router-link>
            <a v-if="telegramUrl" class="cta ghost" :href="telegramUrl" target="_blank" rel="noopener noreferrer">{{ t('home.contactTelegram') }}</a>
          </div>
        </div>
      </section>
    </main>

    <footer class="niu-wrap foot">&copy; {{ year }} {{ siteName }}</footer>
  </div>
</template>

<script setup lang="ts">
import { computed, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { useAppStore, useAuthStore } from '@/stores'
import LocaleSwitcher from '@/components/common/LocaleSwitcher.vue'
import { useClipboard } from '@/composables/useClipboard'
import { FeatureFlags, isFeatureFlagEnabled } from '@/utils/featureFlags'
import { sanitizeUrl } from '@/utils/url'
import NiuBrand from './NiuBrand.vue'
import { useNiuScene } from './useNiuScene'
import posterTall from './posters/home-tall.webp'
import posterWide from './posters/home-wide.webp'
import './niu.css'

// 顺序与场景里的三颗星一致
const MODELS = ['Claude', 'GPT', 'Gemini']
const FEATURES = ['unifiedGateway', 'multiAccount', 'balanceQuota']
const COMPARISONS = ['pricing', 'models', 'management', 'stability', 'control']

const { t } = useI18n()
const appStore = useAppStore()
const authStore = useAuthStore()
const { copied, copyToClipboard } = useClipboard()

const stage = ref<HTMLElement | null>(null)
const labels = ref<HTMLElement[]>([])
const { unsupported } = useNiuScene(stage, 'home', labels)

const settings = computed(() => appStore.cachedPublicSettings)
const siteName = computed(() => settings.value?.site_name || appStore.siteName)
const apiBaseUrl = computed(() => sanitizeUrl(settings.value?.api_base_url || '').replace(/\/+$/, ''))
const docUrl = computed(() => sanitizeUrl(settings.value?.doc_url || ''))
const telegramUrl = computed(() => sanitizeUrl(settings.value?.telegram_url || ''))
const isAuthenticated = computed(() => authStore.isAuthenticated)
const dashboardPath = computed(() => (authStore.isAdmin ? '/admin/dashboard' : '/dashboard'))
const startPath = computed(() => {
  if (isAuthenticated.value) return dashboardPath.value
  return settings.value?.registration_enabled ? '/register' : '/login'
})
const showModelPlaza = computed(
  () => isFeatureFlagEnabled(FeatureFlags.modelPlaza) && (isAuthenticated.value || settings.value?.model_plaza_require_auth !== true)
)
const year = new Date().getFullYear()

// 不走地址栏的 #：站点路由会把 hash 变化当成换页，直接回到顶部
function scrollToSection(id: string) {
  const still = window.matchMedia('(prefers-reduced-motion: reduce)').matches
  document.getElementById(id)?.scrollIntoView({ behavior: still ? 'auto' : 'smooth' })
}
</script>

<style scoped>
.hero {
  position: relative;
  height: 100vh;
  height: 100svh;
  min-height: 640px;
  overflow: hidden;
}
.nav {
  position: relative;
  z-index: 5;
  display: flex;
  align-items: center;
  gap: 4px;
  padding-block: 18px;
}
.brand {
  margin-right: auto;
}
.link {
  display: inline-flex;
  min-height: 44px;
  flex: none;
  align-items: center;
  padding: 0 14px;
  font-weight: 500;
}
.link:hover {
  color: #ffb27a;
}
.enter {
  margin-left: 6px;
  padding: 0 20px;
  border: 1.5px solid currentColor;
  border-radius: 99px;
}
.copy {
  position: absolute;
  inset: 0;
  z-index: 2;
  display: flex;
  flex-direction: column;
  align-items: flex-start;
  justify-content: center;
  pointer-events: none;
}
.copy a {
  pointer-events: auto;
}
.copy h1 {
  max-width: 100%;
  margin-left: -0.04em;
  color: #fff;
  font: 400 clamp(84px, 15vw, 216px) / 0.92 var(--niu-display);
  letter-spacing: -0.02em;
  overflow-wrap: anywhere;
}
.copy p {
  margin: 20px 0 30px;
  font-size: clamp(20px, 2.1vw, 29px);
  font-weight: 500;
  line-height: 1.4;
  white-space: pre-line;
}
.row {
  display: flex;
  flex-wrap: wrap;
  gap: 12px;
}
.cta {
  display: inline-flex;
  min-height: 52px;
  align-items: center;
  justify-content: center;
  padding: 0 30px;
  border: 1.5px solid var(--niu-hot);
  border-radius: 99px;
  background: var(--niu-hot);
  color: var(--niu-on-hot);
  font-size: 17px;
  font-weight: 700;
  transition: transform 0.2s;
}
.cta:hover {
  transform: translateY(-2px);
}
.cta.ghost {
  border-color: currentColor;
  background: none;
  color: var(--niu-ink);
}
.star {
  position: absolute;
  top: 0;
  left: 0;
  z-index: 2;
  opacity: 0;
  pointer-events: none;
}
.star b {
  position: absolute;
  font: 600 19px / 1 'Niu Latin', sans-serif;
  text-shadow: 0 0 14px var(--niu-ground), 0 0 4px var(--niu-ground);
  transform: translateX(-50%);
  white-space: nowrap;
}

.band {
  padding-block: clamp(64px, 9vw, 120px);
  scroll-margin-top: 0;
}
.raised {
  background: #0d0b24;
}
h2 {
  font: 400 clamp(36px, 5.4vw, 72px) / 1.12 var(--niu-display);
  text-wrap: balance;
}
.features {
  display: grid;
  grid-template-columns: repeat(3, minmax(0, 1fr));
  gap: clamp(20px, 3vw, 44px);
  margin-top: 44px;
}
.features li {
  position: relative;
  padding-top: 46px;
}
.features li::before {
  position: absolute;
  top: 6px;
  left: 0;
  width: 16px;
  height: 16px;
  border-radius: 50%;
  background: var(--niu-hot);
  box-shadow: 0 0 24px 6px #ff7a1f88;
  content: '';
}
.features li:not(:last-child)::after {
  position: absolute;
  top: 13px;
  right: calc(-1 * clamp(20px, 3vw, 44px) + 10px);
  left: 26px;
  height: 2px;
  background: linear-gradient(90deg, #ff7a1f, #6f7bff);
  content: '';
}
.features h3 {
  margin-bottom: 10px;
  font-size: 25px;
  font-weight: 700;
  line-height: 1.3;
}
.features p {
  color: var(--niu-dim);
}
.url {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 14px;
  margin-top: 28px;
  padding: 16px 18px 16px 26px;
  border: 1.5px solid var(--niu-line);
  border-radius: 18px;
  background: var(--niu-panel);
}
.url code {
  flex: 1 1 260px;
  min-width: 0;
  font: 600 clamp(17px, 2.6vw, 30px) / 1.3 ui-monospace, Consolas, monospace;
  overflow-wrap: anywhere;
}
.url button {
  min-height: 44px;
  padding: 0 22px;
  border-radius: 99px;
  background: var(--niu-ink);
  color: var(--niu-ground);
  font-weight: 700;
}
.versus {
  width: 100%;
  margin-top: 40px;
  border-collapse: collapse;
  text-align: left;
}
.versus tr {
  border-bottom: 1.5px solid var(--niu-line);
}
.versus th,
.versus td {
  padding: 18px 16px 18px 0;
  vertical-align: baseline;
}
.versus thead th {
  color: var(--niu-dim);
  font-size: 15px;
  font-weight: 500;
}
.versus tbody th {
  font-weight: 700;
}
.versus td {
  color: var(--niu-dim);
}
.versus .us {
  padding-left: 21px;
  color: var(--niu-ink);
  font-size: 19px;
  font-weight: 700;
  text-indent: -21px;
}
.versus .us::before {
  display: inline-block;
  width: 11px;
  height: 11px;
  margin-right: 10px;
  border-radius: 50%;
  background: var(--niu-hot);
  content: '';
}
.closing {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 28px;
}
.foot {
  padding-block: 26px 40px;
  color: var(--niu-dim);
  font-size: 15px;
}
.niu :deep(.locale button:first-child) {
  min-height: 44px;
  color: var(--niu-ink);
}
.niu :deep(.locale button:first-child:hover) {
  background: #ffffff1f;
}

@media (max-width: 1023px) {
  .wide {
    display: none;
  }
}
@media (max-width: 860px) {
  .copy {
    justify-content: flex-start;
    padding-top: 92px;
  }
  .copy h1 {
    font-size: clamp(84px, 25vw, 128px);
  }
  .copy p {
    margin: 10px 0 18px;
    font-size: 20px;
  }
  .cta {
    padding: 0 26px;
  }
  .features {
    grid-template-columns: 1fr;
  }
  .features li:not(:last-child)::after {
    display: none;
  }
  .versus thead {
    display: none;
  }
  .versus tr {
    display: grid;
    grid-template-columns: 1fr 1fr;
    gap: 4px 14px;
    padding: 16px 0;
  }
  .versus th,
  .versus td {
    padding: 0;
  }
  .versus tbody th {
    grid-column: 1 / -1;
  }
  .versus .us {
    padding-left: 21px;
    font-size: 17px;
  }
}
@media (prefers-reduced-motion: reduce) {
  .cta {
    transition: none;
  }
}
</style>
