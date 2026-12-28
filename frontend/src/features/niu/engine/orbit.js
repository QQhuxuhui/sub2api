import * as T from 'three'
// 三体问题的 8 字周期解（Chenciner–Montgomery）：三颗等质量的星沿同一条轨道互相追逐
export const PERIOD = 6.32591398
const N = 900,
  path = (() => {
    const x = [0.97000436, -0.24308753, -0.97000436, 0.24308753, 0, 0],
      a = 0.466203685,
      b = 0.43236573,
      v = [a, b, a, b, -2 * a, -2 * b],
      sub = 12,
      h = PERIOD / N / sub,
      out = []
    const acc = () => {
      const f = [0, 0, 0, 0, 0, 0]
      for (let i = 0; i < 3; i++)
        for (let j = 0; j < 3; j++)
          if (i !== j) {
            const dx = x[j * 2] - x[i * 2],
              dy = x[j * 2 + 1] - x[i * 2 + 1],
              r = Math.hypot(dx, dy) ** 3
            f[i * 2] += dx / r
            f[i * 2 + 1] += dy / r
          }
      return f
    }
    let f = acc()
    for (let n = 0; n < N; n++) {
      out.push([x[0], x[1]])
      for (let s = 0; s < sub; s++) {
        for (let i = 0; i < 6; i++) {
          v[i] += (f[i] * h) / 2
          x[i] += v[i] * h
        }
        f = acc()
        for (let i = 0; i < 6; i++) v[i] += (f[i] * h) / 2
      }
    }
    return out
  })()
// u：0..1 一整圈。box：[横向, 高度, 高度起伏, 纵深]
export const at = (u, box, o) => {
  const k = (((u % 1) + 1) % 1) * N,
    i = Math.floor(k),
    f = k - i,
    a = path[i % N],
    b = path[(i + 1) % N],
    x = a[0] + (b[0] - a[0]) * f,
    y = a[1] + (b[1] - a[1]) * f
  return o.set(x * box[0] + (box[4] || 0), box[1] + y * box[2], -y * box[3] + (box[5] || 0))
}

const mat = (vs, fs, u) =>
  new T.ShaderMaterial({
    transparent: true,
    depthWrite: false,
    side: T.DoubleSide,
    blending: T.AdditiveBlending,
    uniforms: u,
    vertexShader: vs,
    fragmentShader: fs
  })
const L = 90,
  p = new T.Vector3(),
  q = new T.Vector3(),
  d = new T.Vector3(),
  e = new T.Vector3()
// 光尾：面向镜头、向后收窄的光带，外加散落的星屑
export class Trail extends T.Group {
  constructor(m, len = 0.3) {
    super()
    this.len = len
    this.u = { ...m.u, uSize: { value: 1 } }
    const g = (this.g = new T.BufferGeometry())
    g.setAttribute('position', new T.BufferAttribute(new Float32Array(L * 6), 3))
    const uv = new Float32Array(L * 4),
      ix = []
    for (let i = 0; i < L; i++) {
      uv.set([i / (L - 1), -1, i / (L - 1), 1], i * 4)
      if (i) ix.push(i * 2 - 2, i * 2 - 1, i * 2, i * 2, i * 2 - 1, i * 2 + 1)
    }
    g.setAttribute('uv', new T.BufferAttribute(uv, 2))
    g.setIndex(ix)
    const r = new T.Mesh(
      g,
      mat(
        'varying vec2 w; void main(){ w=uv; gl_Position=projectionMatrix*modelViewMatrix*vec4(position,1.); }',
        'uniform vec3 a,b; uniform float uOn; varying vec2 w; void main(){ float k=1.-w.x, s=abs(w.y); vec3 c=mix(a,b,pow(k,3.)); gl_FragColor=vec4(c,(exp(-s*s*5.)*.32+exp(-s*s*70.)*.8)*k*k*uOn*smoothstep(0.,.05,w.x)); }',
        this.u
      )
    )
    const n = (this.n = 170),
      dg = (this.dg = new T.BufferGeometry())
    dg.setAttribute('position', new T.BufferAttribute(new Float32Array(n * 3), 3))
    this.r = Array.from({ length: n }, () => [
      Math.random() ** 1.5,
      ...[0, 0, 0].map(() => (Math.random() + Math.random() - 1) * 0.3),
      Math.random()
    ])
    dg.setAttribute('k', new T.BufferAttribute(new Float32Array(this.r.flatMap((r) => [r[0], r[4]])), 2))
    const s = new T.Points(
      dg,
      mat(
        'attribute vec2 k; uniform float uPx,uOn,uTime; varying float o; void main(){ vec4 m=modelViewMatrix*vec4(position,1.); o=uOn*(1.-k.x)*(.5+.5*sin(uTime*4.+k.y*60.)); gl_PointSize=uPx*(1.6+k.y*k.y*5.5)*5./-m.z; gl_Position=projectionMatrix*m; }',
        'uniform vec3 a; varying float o; void main(){ float r=length(gl_PointCoord-.5)*2.; gl_FragColor=vec4(mix(a,vec3(1.),smoothstep(.5,.0,r)*.8),o*pow(max(0.,1.-r),1.4)); }',
        this.u
      )
    )
    for (const x of [r, s]) {
      x.frustumCulled = false
      x.renderOrder = 6
      this.add(x)
    }
  }
  update(u, box, cam) {
    const a = this.g.attributes.position
    for (let i = 0; i < L; i++) {
      const k = i / (L - 1)
      at(u - k * this.len, box, p)
      at(u - k * this.len - 0.002, box, q)
      d.subVectors(p, q)
      e.subVectors(cam.position, p)
        .cross(d)
        .normalize()
        .multiplyScalar(0.15 * (1 - k) ** 0.8)
      a.setXYZ(i * 2, p.x + e.x, p.y + e.y, p.z + e.z)
      a.setXYZ(i * 2 + 1, p.x - e.x, p.y - e.y, p.z - e.z)
    }
    a.needsUpdate = true
    const b = this.dg.attributes.position
    this.r.forEach((r, i) => {
      at(u - r[0] * this.len * 1.15, box, p)
      const w = 0.35 + r[0]
      b.setXYZ(i, p.x + r[1] * w, p.y + r[2] * w, p.z + r[3] * w)
    })
    b.needsUpdate = true
  }
}
// 整条轨道：极淡的 8 字刻度线
export class Track extends T.LineLoop {
  constructor() {
    super(
      new T.BufferGeometry().setAttribute('position', new T.BufferAttribute(new Float32Array(780), 3)),
      new T.LineBasicMaterial({ color: 0x9fb0ff, transparent: true, opacity: 0, blending: T.AdditiveBlending, depthWrite: false })
    )
    this.frustumCulled = false
    this.renderOrder = 5
  }
  fit(box) {
    const a = this.geometry.attributes.position
    for (let i = 0; i < 260; i++) {
      at(i / 260, box, p)
      a.setXYZ(i, p.x, p.y, p.z)
    }
    a.needsUpdate = true
  }
}
