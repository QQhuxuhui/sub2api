<template>
  <!-- class="dark"：页面固定深色，让内部表单沿用已有的深色样式 -->
  <div class="niu niu-auth dark" data-testid="niu-auth">
    <div ref="stage" class="niu-stage">
      <picture v-if="unsupported">
        <source :srcset="posterTall" media="(max-aspect-ratio: 21/20)" />
        <img :src="posterWide" alt="" />
      </picture>
    </div>
    <nav class="niu-wrap nav"><NiuBrand /></nav>
    <main class="niu-wrap body">
      <div ref="panel" class="panel">
        <slot />
        <div class="more"><slot name="footer" /></div>
      </div>
    </main>
  </div>
</template>

<script setup lang="ts">
import { ref } from 'vue'
import NiuBrand from './NiuBrand.vue'
import { useFormReactions } from './useFormReactions'
import { useNiuScene } from './useNiuScene'
import posterTall from './posters/auth-tall.webp'
import posterWide from './posters/auth-wide.webp'
import './niu.css'

const stage = ref<HTMLElement | null>(null)
const panel = ref<HTMLElement | null>(null)
const { scene, unsupported } = useNiuScene(stage, 'auth')
useFormReactions(panel, scene)
</script>

<style scoped>
.niu-auth {
  display: flex;
  min-height: max(100svh, 640px);
  flex-direction: column;
}
.nav {
  position: relative;
  z-index: 3;
  display: flex;
  padding-block: 23px 0;
}
.body {
  position: relative;
  z-index: 2;
  display: flex;
  flex: 1;
  align-items: center;
  pointer-events: none;
}
.panel {
  width: min(100%, 410px);
  padding-block: 20px 48px;
  pointer-events: auto;
}
.more {
  margin-top: 18px;
}

/* 只改外观：表单的结构和逻辑仍由各页面自己负责 */
.panel :deep(.text-center:has(> h2)) {
  text-align: left;
}
.panel :deep(h2) {
  margin-left: -0.03em;
  color: #fff;
  font: 400 clamp(46px, 5.4vw, 76px) / 1.05 var(--niu-display);
}
.panel :deep(h2 + p) {
  color: var(--niu-dim);
  font-size: 16px;
}
.panel :deep(.input-label) {
  color: var(--niu-ink);
  font-size: 15px;
  font-weight: 700;
}
.panel :deep(.input) {
  height: 52px;
  border: 1.5px solid #5f5a94;
  border-radius: 16px;
  background: #0b0a1c;
  color: #fff;
  font-size: 16px;
}
.panel :deep(.input::placeholder) {
  color: #a29ec4;
}
.panel :deep(.input:focus) {
  border-color: var(--niu-hot);
  outline: none;
  box-shadow: 0 0 0 3px #ff7a1f4d, 0 0 34px #ff7a1f40;
}
.panel :deep(.input.input-error) {
  border-color: #ff8d8d;
}
.panel :deep(.input:-webkit-autofill) {
  -webkit-text-fill-color: #fff;
  box-shadow: 0 0 0 60px #0b0a1c inset;
}
.panel :deep(.relative > .absolute) {
  color: #bdb8de;
}
.panel :deep(.btn) {
  min-height: 52px;
  border-radius: 99px;
  font-size: 16px;
  font-weight: 700;
}
.panel :deep(.btn-primary) {
  background: var(--niu-hot);
  box-shadow: none;
  color: var(--niu-on-hot);
}
.panel :deep(.btn-primary svg) {
  color: inherit;
}
.panel :deep(.btn-secondary) {
  border: 1.5px solid #5f5a94;
  background: #0b0a1c;
  color: var(--niu-ink);
}
.panel :deep(a) {
  color: #ffa35f;
  font-weight: 700;
}
.panel :deep(a:hover) {
  color: #ffc08f;
}
.more :deep(p) {
  color: #d5d2ea;
}

@media (max-aspect-ratio: 21/20) {
  .body {
    align-items: flex-end;
  }
  .panel {
    width: min(100%, 480px);
    margin-inline: auto;
    padding-block: clamp(210px, 32svh, 300px) 28px;
  }
  .panel :deep(h2) {
    font-size: 46px;
  }
}
</style>
