import * as T from 'three'
import { Bull, galaxy, sky } from './bull.js'
import { Model } from './models.js'
import { at, Trail, Track } from './orbit.js'
import { Sparks } from './sparks.js'

const mix = (a, b, k) => a + (b - a) * k
const clamp01 = (k) => Math.max(0, Math.min(1, k))
const smooth = (k) => k * k * (3 - 2 * k)

const INTRO = 2.8 // 散星聚成牛的时长（秒）
const RUN_SPEED = 0.62 // 每秒步数
const ORBIT_SECONDS = 21 // 三个模型绕 8 字一圈的时长
const STEP_PHASE = { L: 0.25, R: 0.75 } // 左右脚落地的时刻
const MODELS = [
  { form: 'burst', a: '#ff6a3c', b: '#ff9a63', size: 0.34 },
  { form: 'knot', a: '#5ff0c4', b: '#a9ffe4', size: 0.32 },
  { form: 'spark', a: '#6fa2ff', b: '#d9b8ff', size: 0.37 }
]
// 登录页的镜头：w 横屏 / n 竖屏
const AUTH_VIEW = {
  w: { D: 6.2, an: -0.02, el: 0.08, x: -0.05, y: 1.22, z: 0.2, ox: -0.19, oy: 0.015 },
  n: { D: 12, an: -0.05, el: 0.08, x: 0, y: 1.22, z: 0.2, ox: 0, oy: 0.268 }
}
// 视线：[左右转头, 点头, 眼睛睁开程度]
const GAZE = { read: [-0.42, 0.05, 1.1], hide: [0.04, -0.1, 0], peek: [-0.1, -0.02, 1.05] }

/**
 * 牛站的 3D 场景。首页（mode=home）牛在星系上小跑，登录注册（mode=auth）停下来看着用户。
 * 画布可以在页面之间搬动（attach / detach），所以从首页到登录页镜头是连续推近的。
 */
export function createScene(data, { onTooSlow, neverDegrade = false } = {}) {
  const canvas = document.createElement('canvas')
  canvas.setAttribute('aria-hidden', 'true')
  const renderer = new T.WebGLRenderer({ canvas, antialias: true, powerPreference: 'high-performance' })
  renderer.outputColorSpace = T.LinearSRGBColorSpace
  const scene = new T.Scene()
  const cam = new T.PerspectiveCamera(32, 1, 0.1, 200)
  const reduced = matchMedia('(prefers-reduced-motion: reduce)')

  const backdrop = sky({ ground: '#05050f', a: '#5a1f9e', b: '#0f5fb0' })
  const disk = galaxy({ core: '#ffb25a', mid: '#ff5a3c', out: '#5b6cff' })
  const bull = new Bull(data, { a: '#ff7418', b: '#ffe3b5', rim: '#6f7bff', solid: '#160805' })
  const sparks = new Sparks()
  const track = new Track()
  const planets = new T.Group()
  const sats = MODELS.map((c) => {
    const model = new Model(c)
    const trail = new Trail(model)
    planets.add(model, model.flow, trail)
    return { model, trail, u: 0 }
  })
  planets.add(track)
  scene.add(backdrop, disk, bull, planets, sparks)
  bull.scale.setScalar(data.meta.scale)
  bull.position.y = 0.03
  bull.u.uLine.value = 0.72
  const sized = [bull.u, disk.u, sparks.u, ...sats.map((s) => s.model.u)]

  let host = null
  let labels = []
  let w = 1
  let h = 1
  let wide = true
  let dpr = 1
  let quality = 1
  let raf = 0
  let visible = true
  let dead = false
  let last = 0
  let t = 0
  let cycle = 0
  const pointer = { x: 0, y: 0, sx: 0, sy: 0 }
  const steps = {}
  const box = [0, 0, 0, 0, 0, 0]
  const center = new T.Vector3()
  const v = new T.Vector3()
  const look = new T.Vector3()
  const slow = { warmup: 4, frames: 0, sum: 0 }
  // 当前值逐帧趋近目标值；fresh 表示还没画过第一帧，直接到位
  const s = {
    home: true,
    m: 0,
    lit: 1,
    litTo: 1,
    gaze: 'you',
    read: 0,
    look: 0,
    dip: 0,
    eye: 1,
    run: 1,
    shake: -9,
    charge: -9,
    cheer: 0,
    wave: 0,
    gx: 0,
    gy: 0,
    mood: 0.5,
    fresh: true
  }
  const arm = { L: 0, R: 0 }

  const resize = () => {
    if (!host) return
    const r = host.getBoundingClientRect()
    w = Math.max(1, r.width)
    h = Math.max(1, r.height)
    dpr = Math.min(window.devicePixelRatio || 1, w < 700 ? 2 : 1.6) * quality
    renderer.setPixelRatio(dpr)
    renderer.setSize(w, h, false)
    cam.aspect = w / h
    cam.updateProjectionMatrix()
    wide = w / h > 1.05
    for (const u of sized) {
      if (u.uPx) u.uPx.value = (dpr * h) / 760
      if (u.uRes) u.uRes.value.set(w, h)
    }
    wake()
  }

  const update = (dt) => {
    const still = reduced.matches
    const ease = (k) => (s.fresh || still ? 1 : 1 - Math.exp(-dt * k))
    const go = s.home ? 0 : 1
    s.m = s.fresh || still ? go : s.m + Math.max(-dt / 1.5, Math.min(dt / 1.5, go - s.m))
    const m = smooth(s.m)
    const view = wide ? AUTH_VIEW.w : AUTH_VIEW.n

    // 登录成功：举手欢呼着冲一段
    const rush = t - s.charge
    const charging = rush >= 0 && rush < 3.2 && !still
    const dash = charging ? smooth(Math.min(1, rush / 0.5)) * smooth(Math.min(1, (3.2 - rush) / 0.9)) : 0
    s.run += ((s.home || charging ? 1 : 0) - s.run) * ease(4)
    cycle += dt * RUN_SPEED * (1 + dash * 0.55)

    const gaze = s.home || charging ? 'you' : s.gaze
    const g = gaze === 'you' ? [pointer.sx * 0.3 + 0.02, 0, 1.1] : GAZE[gaze]
    s.look += (g[0] + (gaze === 'read' ? s.read * 0.24 : 0) - s.look) * ease(6)
    s.dip += (g[1] - s.dip) * ease(6)
    s.eye += ((charging ? 1.9 : g[2]) - s.eye) * ease(9)
    const no = t - s.shake
    const wag = no < 1 && !still ? Math.sin(no * 19) * 0.34 * (1 - no) : 0
    s.lit += ((s.home ? 1 : s.litTo) - s.lit) * ease(1.9)

    const e = ease(7)
    arm.L += ((gaze === 'hide' || gaze === 'peek' ? 1 : 0) - arm.L) * e
    arm.R += ((gaze === 'hide' ? 1 : 0) - arm.R) * e
    s.cheer += ((charging ? 1 : 0) - s.cheer) * e
    s.wave += ((!s.home && gaze === 'you' && !charging && !still ? 1 : 0) - s.wave) * ease(3)
    s.gx += ((gaze === 'read' ? -0.8 + s.read * 0.7 : gaze === 'peek' ? -0.7 : pointer.sx * 0.9) - s.gx) * e
    s.gy += ((gaze === 'read' ? -0.2 : -pointer.sy * 0.7) - s.gy) * e
    s.mood += ((no < 1.4 ? -1.1 : charging ? 1.1 : gaze === 'read' ? -0.15 : 0.5) - s.mood) * e

    const intro = still ? 1 : Math.min(1, t / INTRO)
    bull.rotation.y = Math.PI + mix(data.meta.yaw[0], data.meta.yaw[1], m)
    bull.updateMatrixWorld()
    bull.set(still ? 0.3 : cycle, {
      run: still && !s.home ? 0 : s.run,
      nod: s.dip,
      look: mix(pointer.sx * 0.3 - 0.05, s.look, m) + wag,
      tilt: -pointer.sx * 0.06 * m,
      cover: arm,
      cheer: s.cheer,
      wave: s.wave
    })
    bull.face.update(t, bull.M, {
      open: mix(1, s.eye, m),
      gx: s.gx,
      gy: s.gy,
      mood: s.mood,
      dim: mix(0.55, 1, clamp01((s.lit - 0.5) * 3)),
      show: clamp01((intro - 0.9) * 10)
    })
    bull.u.uForm.value = intro
    bull.u.uLit.value = s.lit
    bull.u.uTime.value = disk.u.uTime.value = sparks.u.uTime.value = backdrop.u.uTime.value = t
    backdrop.rotation.y = t * 0.006

    // 落脚处荡起星尘
    if (intro === 1 && !still) {
      for (const k in STEP_PHASE) {
        const n = Math.floor(cycle - STEP_PHASE[k])
        if (n === steps[k]) continue
        steps[k] = n
        if (s.run < 0.5) continue
        bull.foot(k, v).applyMatrix4(bull.matrixWorld)
        disk.hit(v.x, v.z, t, 1)
      }
    }

    const D = mix(wide ? 8.4 : 15.2, view.D, m) - dash * 0.7
    const an = mix(pointer.sx * 0.16 + Math.sin(t * 0.11) * 0.07, view.an + pointer.sx * 0.05, m)
    const el = mix(0.29, view.el, m) - pointer.sy * 0.05
    look.set(view.x * m, mix(1.2, view.y, m), view.z * m)
    cam.position.set(
      look.x + Math.sin(an) * D * Math.cos(el),
      look.y + D * Math.sin(el),
      look.z + Math.cos(an) * D * Math.cos(el)
    )
    cam.lookAt(look)
    cam.setViewOffset(w, h, w * mix(wide ? -0.17 : 0, view.ox, m), h * mix(wide ? -0.055 : -0.185, view.oy, m), w, h)
    cam.updateMatrixWorld()

    const a = wide ? [1.95, 2.78, 0.6, 2.6, 0, 0] : [1.22, 3.15, 0.7, 1.7, 0, 0]
    const b = wide ? [1.75, 2.9, 0.5, 1.2, 0.35, -3.2] : a
    a.forEach((x, i) => (box[i] = mix(x, b[i], m)))
    center.set(box[4], box[1], box[5])
    const on = (intro === 1 ? 1 : Math.max(0, intro * 4 - 3)) * (wide ? 1 - m * 0.25 : Math.max(0, 1 - m * 2))
    planets.visible = on > 0
    if (planets.visible) {
      track.fit(box)
      track.material.opacity = 0.15 * on
      sats.forEach((x, i) => {
        x.u = t / ORBIT_SECONDS + i / 3 + 0.04
        at(x.u, box, x.model.position)
      })
      sats.forEach((x, i) => {
        x.model.update(t, i, cam, sats[(i + 1) % 3].model, center, on)
        x.trail.update(x.u, box, cam)
      })
    }
    labels.forEach((node, i) => {
      if (!node || !sats[i]) return
      v.copy(sats[i].model.position)
      const front = v.z > 0
      const near = (8.4 / v.distanceTo(cam.position)) * (wide ? 1 : 1.55)
      node.style.opacity = on * Math.max(0, 1 - m * 2.5) * Math.min(1, Math.abs(v.z) * 6) * (front ? 1 : 0.85)
      v.y += front ? 0.5 : -0.47
      v.project(cam)
      node.style.transform = `translate(${((v.x + 1) / 2) * w}px,${((1 - v.y) / 2) * h}px) scale(${near})`
    })
    s.fresh = false
  }

  // 太卡先降分辨率，降到底仍然很卡、或一上来就几乎不动，就交给静态图。
  // 开头几帧要编译着色器，不算数。
  const watchSpeed = (ms) => {
    if (neverDegrade || ms > 2000 || document.hidden) return
    if (slow.warmup > 0) return void slow.warmup--
    slow.sum += ms
    slow.frames++
    if (slow.frames < 45 && (slow.sum < 1500 || slow.frames < 5)) return
    const avg = slow.sum / slow.frames
    slow.frames = slow.sum = 0
    if (avg < 30) return
    if (avg > 160 || (quality <= 0.5 && avg > 90)) onTooSlow?.()
    else if (quality > 0.5) {
      quality = Math.max(0.5, quality * 0.75)
      resize()
    }
  }

  const frame = (now) => {
    raf = 0
    if (dead || !host || !visible) return
    const ms = now - last
    last = now
    const dt = Math.min(neverDegrade ? 0.6 : 0.1, ms / 1000)
    if (!reduced.matches) t += dt
    pointer.sx += (pointer.x - pointer.sx) * 0.05
    pointer.sy += (pointer.y - pointer.sy) * 0.05
    update(dt)
    renderer.render(scene, cam)
    if (reduced.matches || dead) return
    watchSpeed(ms)
    if (!dead) raf = requestAnimationFrame(frame)
  }
  function wake() {
    if (raf || dead || !host) return
    last = performance.now()
    raf = requestAnimationFrame(frame)
  }

  const events = new AbortController()
  const passive = { signal: events.signal, passive: true }
  addEventListener(
    'pointermove',
    (e) => {
      if (e.pointerType === 'touch') return
      pointer.x = (e.clientX / innerWidth) * 2 - 1
      pointer.y = (e.clientY / innerHeight) * 2 - 1
    },
    passive
  )
  reduced.addEventListener('change', wake, passive)
  canvas.addEventListener(
    'webglcontextlost',
    () => {
      if (!dead) onTooSlow?.()
    },
    passive
  )
  const sizes = new ResizeObserver(resize)
  const sight = new IntersectionObserver((list) => {
    visible = list[list.length - 1].isIntersecting
    if (visible) wake()
  })
  sight.observe(canvas)

  return {
    canvas,
    attach(node, nodes = []) {
      if (host) sizes.unobserve(host)
      host = node
      labels = nodes
      host.appendChild(canvas)
      sizes.observe(host)
      resize()
    },
    detach(node) {
      if (host !== node) return
      sizes.unobserve(host)
      host = null
      labels = []
      cancelAnimationFrame(raf)
      raf = 0
      canvas.remove()
    },
    setMode(mode) {
      s.home = mode === 'home'
      s.gaze = 'you'
      s.shake = -9
      wake()
    },
    gaze(kind, progress = 0) {
      s.gaze = kind
      s.read = progress
      wake()
    },
    light(k) {
      s.litTo = clamp01(k)
      wake()
    },
    shake() {
      s.shake = t
    },
    charge() {
      s.litTo = 1
      s.charge = t
    },
    spark(x, y) {
      if (reduced.matches || !host || !bull.M) return
      const r = canvas.getBoundingClientRect()
      v.set(((x - r.left) / r.width) * 2 - 1, 1 - ((y - r.top) / r.height) * 2, 0.5).unproject(cam)
      v.sub(cam.position).normalize().multiplyScalar(4).add(cam.position)
      const n = [8, 9, 10, 0][sparks.i % 4]
      look.fromArray(data.nodes.p, n * 3).multiplyScalar(0.001)
      look.applyMatrix4(bull.M[data.nodes.b[n * 2]]).applyMatrix4(bull.matrixWorld)
      sparks.fire(v, look, t)
    },
    dispose() {
      if (dead) return
      dead = true
      cancelAnimationFrame(raf)
      events.abort()
      sizes.disconnect()
      sight.disconnect()
      canvas.remove()
      scene.traverse((o) => {
        o.geometry?.dispose()
        o.material?.dispose()
      })
      renderer.dispose()
      renderer.forceContextLoss()
    }
  }
}
