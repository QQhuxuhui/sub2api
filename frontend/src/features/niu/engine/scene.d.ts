export type NiuMode = 'home' | 'auth'
export type NiuGaze = 'you' | 'read' | 'hide' | 'peek'

export interface NiuScene {
  readonly canvas: HTMLCanvasElement
  attach(host: HTMLElement, labels?: HTMLElement[]): void
  detach(host: HTMLElement): void
  setMode(mode: NiuMode): void
  /** 看向：you 用户，read 输入框（progress 0..1 为光标位置），hide 捂眼，peek 露一只眼 */
  gaze(kind: NiuGaze, progress?: number): void
  /** 从脚到头点亮的比例 0..1 */
  light(progress: number): void
  shake(): void
  charge(): void
  /** 从屏幕坐标飞一颗星到牛身上 */
  spark(clientX: number, clientY: number): void
  dispose(): void
}

export function createScene(
  data: unknown,
  options?: { onTooSlow?: () => void; neverDegrade?: boolean }
): NiuScene
