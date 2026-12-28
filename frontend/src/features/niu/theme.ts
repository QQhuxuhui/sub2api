import { computed } from 'vue'
import { useAppStore } from '@/stores'

/**
 * 牛站主题的开关：后台「首页内容」填这个值即启用，清空即恢复默认首页和登录页。
 * 复用已有设置项，不需要后端改动。
 */
export const NIU_HOME_CONTENT = 'builtin:niu'

export function isNiuHomeContent(content: string | null | undefined): boolean {
  return (content ?? '').trim() === NIU_HOME_CONTENT
}

export function useNiuTheme() {
  const appStore = useAppStore()
  return computed(() => isNiuHomeContent(appStore.cachedPublicSettings?.home_content))
}
