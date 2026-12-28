import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { mount } from '@vue/test-utils'
import { defineComponent, nextTick, reactive, ref, shallowRef } from 'vue'

import type { NiuScene } from '../engine/scene'
import { formProgress, useFormReactions } from '../useFormReactions'

const stores = vi.hoisted(() => ({ app: null as any, auth: null as any }))
vi.mock('@/stores', () => ({ useAppStore: () => stores.app, useAuthStore: () => stores.auth }))

const SIGNUP = `
  <input id="email" type="email" required>
  <input id="password" type="password" required autocomplete="new-password">
  <input id="confirmPassword" type="password" required autocomplete="new-password">
  <input id="promo_code" type="text">`
const LOGIN = `
  <input id="email" type="email" required>
  <input id="password" type="password" required autocomplete="current-password"><button type="button">eye</button>`

const mocked = () => ({ gaze: vi.fn(), light: vi.fn(), shake: vi.fn(), charge: vi.fn(), spark: vi.fn() })
let bull: ReturnType<typeof mocked>
let wrapper: ReturnType<typeof mount>

function render(html: string) {
  const scene = shallowRef<NiuScene | null>(null)
  wrapper = mount(
    defineComponent({
      setup() {
        const panel = ref<HTMLElement | null>(null)
        useFormReactions(panel, scene)
        return { panel }
      },
      template: `<div ref="panel">${html}</div>`
    }),
    { attachTo: document.body }
  )
  scene.value = bull as unknown as NiuScene
  return nextTick()
}

beforeEach(() => {
  bull = mocked()
  stores.app = reactive({ toasts: [] as { type: string }[] })
  stores.auth = reactive({ isAuthenticated: false })
})
afterEach(() => wrapper?.unmount())

describe('formProgress', () => {
  it('counts only required fields that are filled in correctly', async () => {
    await render(SIGNUP)
    const root = wrapper.element
    const fill = (id: string, value: string) => ((root.querySelector(`#${id}`) as HTMLInputElement).value = value)
    expect(formProgress(root)).toBe(0)
    fill('email', 'niu@example.com')
    expect(formProgress(root)).toBeCloseTo(1 / 3)
    fill('password', '12345')
    expect(formProgress(root)).toBeCloseTo(1 / 3)
    fill('password', '123456')
    fill('confirmPassword', '1234567')
    expect(formProgress(root)).toBeCloseTo(2 / 3)
    fill('confirmPassword', '123456')
    expect(formProgress(root)).toBe(1)
  })
})

describe('useFormReactions', () => {
  it('reads along with the email, covers its eyes for the password and peeks once it is shown', async () => {
    await render(LOGIN)
    const password = wrapper.get('#password').element as HTMLInputElement
    ;(wrapper.get('#email').element as HTMLInputElement).focus()
    expect(bull.gaze).toHaveBeenLastCalledWith('read', 0)
    password.focus()
    expect(bull.gaze).toHaveBeenLastCalledWith('hide', 0)
    password.type = 'text'
    await wrapper.get('button').trigger('click')
    await vi.waitFor(() => expect(bull.gaze).toHaveBeenLastCalledWith('peek', 0))
    password.blur()
    expect(bull.gaze).toHaveBeenLastCalledWith('you')
  })

  it('stays fully lit on login and lights up step by step on sign-up', async () => {
    await render(LOGIN)
    expect(bull.light).toHaveBeenLastCalledWith(1)
    wrapper.unmount()
    await render(SIGNUP)
    expect(bull.light).toHaveBeenLastCalledWith(0)
    await wrapper.get('#email').setValue('niu@example.com')
    expect(bull.light.mock.lastCall?.[0]).toBeCloseTo(1 / 3)
    expect(bull.spark).toHaveBeenCalledTimes(1)
  })

  it('shakes on errors and celebrates a successful login', async () => {
    await render(LOGIN)
    stores.app.toasts.push({ type: 'success' })
    await nextTick()
    expect(bull.shake).not.toHaveBeenCalled()
    stores.app.toasts.push({ type: 'error' })
    await nextTick()
    expect(bull.shake).toHaveBeenCalledTimes(1)
    wrapper.get('#email').element.dispatchEvent(new Event('invalid'))
    expect(bull.shake).toHaveBeenCalledTimes(2)
    stores.auth.isAuthenticated = true
    await nextTick()
    expect(bull.charge).toHaveBeenCalledTimes(1)
  })
})
