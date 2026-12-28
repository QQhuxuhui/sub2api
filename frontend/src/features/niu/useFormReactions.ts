import { onBeforeUnmount, onMounted, watch, type Ref } from 'vue'
import { useAppStore, useAuthStore } from '@/stores'
import type { NiuScene } from './engine/scene'

const MIN_PASSWORD = 6
const CHARS_ACROSS = 26 // 输入框大约容纳的字符数，用来估算光标位置
const TEXT_TYPES = new Set(['text', 'email', 'password', 'tel', 'url', 'number', 'search'])

const isTextField = (el: EventTarget | null): el is HTMLInputElement =>
  el instanceof HTMLInputElement && TEXT_TYPES.has(el.type)

const isSecret = (el: HTMLInputElement) => el.type === 'password' || /password/i.test(`${el.id} ${el.autocomplete}`)

/** 必填项里已经填对的比例；没有必填项时算全部完成 */
export function formProgress(root: ParentNode): number {
  const fields = [...root.querySelectorAll<HTMLInputElement>('input[required]')].filter(isTextField)
  if (!fields.length) return 1
  const secrets = fields.filter(isSecret)
  const done = fields.filter((el) => {
    if (!el.value.trim() || !el.validity.valid) return false
    if (!isSecret(el)) return true
    return el.value.length >= MIN_PASSWORD && el.value === secrets[0].value
  })
  return done.length / fields.length
}

/**
 * 把表单上的动作告诉牛。只监听事件、不改表单，所以登录、注册、找回密码等页面都能共用。
 */
export function useFormReactions(panel: Ref<HTMLElement | null>, scene: Ref<NiuScene | null>) {
  const appStore = useAppStore()
  const authStore = useAuthStore()
  const events = new AbortController()

  // 注册类表单（含确认密码）随填写点亮，其余页面牛一直是亮的
  const light = () => {
    const root = panel.value
    if (!root || !scene.value) return
    const isSignup = root.querySelectorAll('input[required][autocomplete="new-password"]').length > 1
    scene.value.light(isSignup ? formProgress(root) : 1)
  }
  const look = (el: HTMLInputElement) => {
    const kind = isSecret(el) ? (el.type === 'password' ? 'hide' : 'peek') : 'read'
    scene.value?.gaze(kind, Math.min(1, el.value.length / CHARS_ACROSS))
  }
  const lookAtFocused = () => {
    if (isTextField(document.activeElement) && panel.value?.contains(document.activeElement)) look(document.activeElement)
  }

  onMounted(() => {
    const root = panel.value
    if (!root) return
    const on = (type: string, fn: (e: Event) => void, capture = false) =>
      root.addEventListener(type, fn, { signal: events.signal, capture })

    on('focusin', (e) => isTextField(e.target) && look(e.target))
    on('focusout', (e) => {
      const next = (e as FocusEvent).relatedTarget
      if (!isTextField(next)) scene.value?.gaze('you')
    })
    on('input', (e) => {
      if (!isTextField(e.target)) return
      const box = e.target.getBoundingClientRect()
      look(e.target)
      light()
      scene.value?.spark(Math.min(box.right - 50, box.left + 44 + e.target.value.length * 9), box.top + box.height / 2)
    })
    // 点「显示密码」后输入框类型才变，等 Vue 更新完再看
    on('click', () => requestAnimationFrame(lookAtFocused))
    // 浏览器自带校验没通过；同一次提交会对每个字段各触发一次
    on('invalid', () => scene.value?.shake(), true)
  })

  watch(scene, (s) => {
    if (!s) return
    light()
    lookAtFocused()
  })
  watch(
    () => appStore.toasts?.at(-1),
    (toast) => toast?.type === 'error' && scene.value?.shake()
  )
  watch(
    () => authStore.isAuthenticated,
    (ok) => ok && scene.value?.charge()
  )

  onBeforeUnmount(() => events.abort())
}
