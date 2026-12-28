import { onBeforeUnmount, onMounted, ref, type Ref } from 'vue'
import modelUrl from './engine/niu.json?url'
import type { NiuMode, NiuScene } from './engine/scene'

// 全站只有一个场景。首页切到登录页时画布直接搬过去，镜头才能连续推近；
// 离开这些页面稍等片刻再销毁，避免切换途中重建。
const KEEP_ALIVE_MS = 1500

let loading: Promise<NiuScene> | null = null
let live: NiuScene | null = null
let host: HTMLElement | null = null
let disposeTimer: ReturnType<typeof setTimeout> | undefined
const unsupported = ref(false)

function canRender(): boolean {
  if (typeof WebGL2RenderingContext === 'undefined') return false
  const connection = (navigator as Navigator & { connection?: { saveData?: boolean } }).connection
  return !connection?.saveData
}

function giveUp() {
  unsupported.value = true
  live?.dispose()
  live = null
  loading = null
}

function load(): Promise<NiuScene> {
  loading ??= (async () => {
    const [{ createScene }, response] = await Promise.all([import('./engine/scene.js'), fetch(modelUrl)])
    if (!response.ok) throw new Error(`niu model: HTTP ${response.status}`)
    live = createScene(await response.json(), {
      onTooSlow: giveUp,
      neverDegrade: import.meta.env.VITE_NIU_NEVER_DEGRADE === '1'
    })
    return live
  })()
  return loading
}

export function useNiuScene(el: Ref<HTMLElement | null>, mode: NiuMode, labels?: Ref<HTMLElement[]>) {
  const scene = ref<NiuScene | null>(null) as Ref<NiuScene | null>
  let mine: HTMLElement | null = null

  onMounted(async () => {
    mine = el.value
    if (!mine) return
    host = mine
    clearTimeout(disposeTimer)
    if (unsupported.value || !canRender()) {
      unsupported.value = true
      return
    }
    try {
      const loaded = await load()
      if (host !== mine || live !== loaded) return
      loaded.setMode(mode)
      loaded.attach(mine, labels?.value ?? [])
      scene.value = loaded
    } catch (error) {
      console.warn('[niu] 3D scene unavailable, using the still image', error)
      giveUp()
    }
  })

  onBeforeUnmount(() => {
    scene.value = null
    if (!mine) return
    live?.detach(mine)
    if (host !== mine) return
    host = null
    disposeTimer = setTimeout(() => {
      if (host) return
      const pending = loading
      loading = null
      live = null
      pending?.then((s) => s.dispose()).catch(() => {})
    }, KEEP_ALIVE_MS)
  })

  return { scene, unsupported }
}
